package main

import (
	"crypto/ecdh"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/backup"
	"github.com/Hirockpaul/nomi/internal/client"
	"github.com/Hirockpaul/nomi/internal/config"
	"github.com/Hirockpaul/nomi/internal/secrets"
)

// readBackupKey takes the backup key from a file or a hidden prompt, never from
// the command line or environment (both leak to other processes).
func readBackupKey(keyFile string) (*ecdh.PrivateKey, error) {
	var s string
	if keyFile != "" {
		b, err := os.ReadFile(keyFile)
		if err != nil {
			return nil, fmt.Errorf("read key file: %w", err)
		}
		s = string(b)
	} else {
		var err error
		if s, err = readSecret("Backup key (NBK-...): "); err != nil {
			return nil, err
		}
	}
	return backup.ParsePrivateKey(s)
}

func newBackupCmds(load func() (config.Config, error)) []*cobra.Command {
	api := func() (*client.Client, config.Config, error) {
		cfg, err := load()
		if err != nil {
			return nil, cfg, err
		}
		return newClient(cfg), cfg, nil
	}
	root := &cobra.Command{Use: "backup", Short: "Create, list and verify encrypted backups"}

	root.AddCommand(&cobra.Command{
		Use: "init", Short: "Create the backup key (the private half is shown once)", Args: cobra.NoArgs,
		Long: `Creates a backup keypair. The PUBLIC half stays on this machine so the daemon
can back up unattended; backups cannot be opened with it. The PRIVATE half, the
backup key, is printed once and never stored. Keep it somewhere that is neither
this machine nor next to the backups (a password manager, a printed page in a
safe). Without it a backup cannot be restored; with it, anyone holding a backup
can read everything in it.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, _, err := api()
			if err != nil {
				return err
			}
			k, err := c.BackupInit(cmd.Context())
			if err != nil {
				return daemonErr(err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "\n  BACKUP KEY (shown once, not stored anywhere):\n\n    %s\n\n", k.PrivateKey)
			fmt.Fprintln(out, "  Keep it OFF this machine and away from the backup files.")
			fmt.Fprintln(out, "  Then try a real restore test:  nomi backup create && nomi backup verify <file>")
			return nil
		},
	})

	var noFreeze bool
	create := &cobra.Command{
		Use: "create", Short: "Back up now (workspaces, browser profiles, config, policies, audit log, encrypted secrets, CA keys)", Args: cobra.NoArgs,
		Long: `Writes an encrypted, checksummed backup, copies it to every backup_external
directory, verifies the copies, and removes backups beyond the retention rules.

Running computers are frozen while their files are read, so each one is
captured consistently (use --no-freeze to skip). Docker computers' own system
disk is not included (workspace and browser profile are); Firecracker computers
are included in full.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, _, err := api()
			if err != nil {
				return err
			}
			o, err := c.BackupCreate(cmd.Context(), noFreeze)
			if err != nil {
				return daemonErr(err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "backup written: %s (%d files, %s)\n", o.Path, o.Files, humanBytes(o.Bytes))
			for _, cp := range o.Copies {
				fmt.Fprintf(out, "copied and checked: %s\n", cp)
			}
			for _, p := range o.Pruned {
				fmt.Fprintf(out, "removed by retention: %s\n", p)
			}
			for _, w := range o.Warning {
				fmt.Fprintln(os.Stderr, "warning:", w)
			}
			return nil
		},
	}
	create.Flags().BoolVar(&noFreeze, "no-freeze", false, "do not pause running computers while backing up")
	root.AddCommand(create)

	root.AddCommand(&cobra.Command{
		Use: "list", Short: "List backups and show the backup settings", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, _, err := api()
			if err != nil {
				return err
			}
			st, err := c.BackupStatus(cmd.Context())
			if err != nil {
				return daemonErr(err)
			}
			out := cmd.OutOrStdout()
			if !st.Configured {
				fmt.Fprintln(out, "backups are not set up: run `nomi backup init`")
			}
			fmt.Fprintf(out, "directory: %s\nexternal:  %s\nretention: newest %d, plus anything under %d days\n\n", st.Dir, orNone(st.External), st.KeepLast, st.KeepDays)
			tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "FILE\tSIZE\tCREATED")
			for _, b := range st.Backups {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", filepath.Base(b.Path), humanBytes(b.Bytes), b.ModTime.Local().Format("2006-01-02 15:04"))
			}
			return tw.Flush()
		},
	})

	var keyFile string
	verify := &cobra.Command{
		Use: "verify <backup file>", Short: "Check a backup: checksum, then decrypt and compare every file (offline, needs the backup key)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			if err := backup.CheckFile(args[0]); err != nil {
				return err
			}
			fmt.Fprintln(out, "checksum: ok")
			k, err := readBackupKey(keyFile)
			if err != nil {
				return err
			}
			m, err := backup.Verify(args[0], k)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "decrypt + manifest: ok (%d files, created %s, nomi %s)\n", len(m.Files), m.Created.Local().Format("2006-01-02 15:04"), m.NomiVer)
			return nil
		},
	}
	verify.Flags().StringVar(&keyFile, "key-file", "", "file holding the backup key (otherwise you are prompted)")
	root.AddCommand(verify)

	// restore is offline on purpose: it must work on a machine with no daemon.
	var to string
	var dry bool
	restore := &cobra.Command{
		Use: "restore <backup file>", Short: "Restore a backup into an empty data directory (offline)", Args: cobra.ExactArgs(1),
		Long: `Decrypts and verifies the backup, then extracts it into the data directory
(default: the configured one) which must be new or empty; it never overwrites.
Run it with the daemon stopped, ideally on the new machine.

If the backup carries the secret vault's master key, you choose a NEW secrets
passphrase here and get a NEW recovery key, so the backup key alone is enough to
get everything back. Agent computers are recreated afterwards with
` + "`nomi agent create <name>`" + ` (their workspaces are already in place).`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := load()
			if err != nil {
				return err
			}
			dest := cfg.DataDir
			if to != "" {
				if dest, err = filepath.Abs(to); err != nil {
					return err
				}
			}
			if c, derr := net.DialTimeout("unix", cfg.Socket, time.Second); derr == nil && dest == cfg.DataDir {
				c.Close()
				return errors.New("the daemon is running on this data directory; stop it first (restore never overwrites a live system)")
			}
			if err := backup.CheckFile(args[0]); err != nil {
				fmt.Fprintln(os.Stderr, "warning:", err)
			}
			k, err := readBackupKey(keyFile)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			m, extras, err := backup.Restore(args[0], k, dest, backup.RestoreOptions{DryRun: dry})
			if err != nil {
				return err
			}
			if dry {
				fmt.Fprintf(out, "dry run ok: %d files from %s would be restored to %s\n", len(m.Files), m.Created.Local().Format("2006-01-02 15:04"), dest)
				return nil
			}
			fmt.Fprintf(out, "restored %d files to %s\n", len(m.Files), dest)
			if n, head, aerr := audit.Verify(filepath.Join(dest, "audit.log")); aerr != nil {
				fmt.Fprintln(os.Stderr, "WARNING: the restored audit log fails verification:", aerr)
			} else {
				note := ""
				if m.AuditHead != "" && head != m.AuditHead {
					note = " (the log kept growing while the backup ran; that is normal)"
				}
				fmt.Fprintf(out, "audit log: chain intact, %d events%s\n", n, note)
			}
			if mk, ok := extras["vault-master.key"]; ok {
				if err := rewrapVault(cmd, dest, strings.TrimSpace(string(mk))); err != nil {
					return fmt.Errorf("restored, but the secret vault could not be re-keyed: %w", err)
				}
			} else if _, err := os.Stat(filepath.Join(dest, "secrets", "keys.json")); err == nil {
				fmt.Fprintln(out, "The secret vault was locked when this backup was taken: unlock it with `nomi unlock` using its old passphrase or recovery key.")
			}
			if b, ok := extras["agents.json"]; ok {
				_ = os.MkdirAll(filepath.Join(dest, "restore"), 0o700)
				_ = os.WriteFile(filepath.Join(dest, "restore", "agents.json"), b, 0o600)
				fmt.Fprintln(out, "Computers in this backup are listed in", filepath.Join(dest, "restore", "agents.json")+". After starting nomid, run `nomi agent create <name>` for each.")
			}
			fmt.Fprintln(out, "Next: start `nomid`, then `nomi login` (the administrator passphrase is unchanged) and `nomi status`.")
			return nil
		},
	}
	restore.Flags().StringVar(&keyFile, "key-file", "", "file holding the backup key (otherwise you are prompted)")
	restore.Flags().StringVar(&to, "to", "", "restore into this directory instead of the configured data directory")
	restore.Flags().BoolVar(&dry, "dry-run", false, "decrypt and verify everything, write nothing")
	root.AddCommand(restore)
	return []*cobra.Command{root}
}

// rewrapVault unlocks the restored vault with the master key carried in the
// backup, then sets a fresh passphrase and recovery key.
func rewrapVault(cmd *cobra.Command, dest, masterHex string) error {
	key, err := hex.DecodeString(masterHex)
	if err != nil {
		return err
	}
	v := secrets.OpenVault(filepath.Join(dest, "secrets"))
	if err := v.UnlockWithKey(key); err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "\nThe secret vault came back. Choose a new passphrase for it (the old one stops working).")
	p1, err := readSecret("New secrets passphrase (12+ characters): ")
	if err != nil {
		return err
	}
	p2, err := readSecret("Repeat: ")
	if err != nil {
		return err
	}
	if p1 != p2 {
		return errors.New("the passphrases do not match")
	}
	if err := v.ChangePassphrase(p1); err != nil {
		return err
	}
	rk, err := v.RotateRecovery()
	if err != nil {
		return err
	}
	v.Lock()
	printRecovery(out, rk)
	fmt.Fprintln(out, "The vault starts locked on the new machine: run `nomi unlock` after starting nomid.")
	return nil
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "(none: backups stay on this machine)"
	}
	return strings.Join(l, ", ")
}
