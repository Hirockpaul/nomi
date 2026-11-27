package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/Hirockpaul/nomi/internal/client"

	"github.com/Hirockpaul/nomi/internal/config"
)

func printRecovery(w io.Writer, rk string) {
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "  RECOVERY KEY (shown once, not stored anywhere):")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "    "+rk)
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "  Write it down or put it in your password manager, and keep it OFF this")
	fmt.Fprintln(w, "  machine and OUT of backups. It is the only way to read your secrets (and")
	fmt.Fprintln(w, "  restore a backup on a new machine) if you forget the passphrase.")
	fmt.Fprintln(w, "")
}

func newVaultCmds(load func() (config.Config, error)) (secretSubs []*cobra.Command, top []*cobra.Command) {
	api := func() (*client.Client, error) {
		cfg, err := load()
		if err != nil {
			return nil, err
		}
		return newClient(cfg), nil
	}
	newPass := func(prompt string) (string, error) {
		p1, err := readSecret(prompt + " (12+ characters): ")
		if err != nil {
			return "", err
		}
		p2, err := readSecret("Repeat: ")
		if err != nil {
			return "", err
		}
		if p1 != p2 {
			return "", errors.New("the passphrases do not match")
		}
		return p1, nil
	}

	initCmd := &cobra.Command{
		Use: "init", Short: "Encrypt secret storage (seals existing secrets, makes a recovery key)", Args: cobra.NoArgs,
		Long: `Creates a random master key, encrypts every secret with AES-256-GCM, and
removes the old plaintext files. The master key is protected by a passphrase
(asked now) and by a recovery key (printed once). The unlocked key lives only in
the daemon's memory; decrypted values for the egress proxy are kept in RAM
(tmpfs) and are wiped when the vault locks or the daemon stops.

After a daemon restart the vault is locked until you run ` + "`nomi unlock`" + `, unless
you enable the OS keyring (` + "`nomi secret keyring on`" + `).`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			p, err := newPass("Secrets passphrase")
			if err != nil {
				return err
			}
			r, err := c.VaultInit(cmd.Context(), p)
			if err != nil {
				return daemonErr(err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Secret storage is now encrypted. %d existing secret(s) were sealed and the plaintext removed.\n", len(r.Migrated))
			printRecovery(out, r.RecoveryKey)
			return nil
		},
	}
	status := &cobra.Command{
		Use: "status", Short: "Show whether secrets are encrypted and unlocked", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			st, err := c.VaultStatus(cmd.Context())
			if err != nil {
				return daemonErr(err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "storage:  %s\n", st.Mode)
			if st.Mode == "sealed" {
				state := "unlocked"
				if st.Locked {
					state = "LOCKED (run `nomi unlock`)"
				}
				fmt.Fprintf(out, "state:    %s\n", state)
			} else {
				fmt.Fprintln(out, "WARNING:  secrets are stored as plaintext files. Run `nomi secret init` to encrypt them.")
			}
			kr := "not available on this machine"
			if st.KeyringAvailable {
				kr = "available, not used"
				if st.KeyringEnabled {
					kr = "in use (the daemon unlocks itself)"
				}
			}
			fmt.Fprintf(out, "keyring:  %s\nsecrets:  %d\n", kr, st.Count)
			return nil
		},
	}
	keyring := &cobra.Command{
		Use: "keyring on|off", Short: "Keep the master key in the OS keyring so the daemon can unlock itself", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "on" && args[0] != "off" {
				return errors.New(`say "on" or "off"`)
			}
			c, err := api()
			if err != nil {
				return err
			}
			if _, err := c.VaultKeyring(cmd.Context(), args[0] == "on"); err != nil {
				return daemonErr(err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "keyring "+args[0])
			return nil
		},
	}
	passwd := &cobra.Command{
		Use: "passwd", Short: "Change the secrets passphrase (vault must be unlocked)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			p, err := newPass("New secrets passphrase")
			if err != nil {
				return err
			}
			if err := c.VaultPassphrase(cmd.Context(), p); err != nil {
				return daemonErr(err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "passphrase changed")
			return nil
		},
	}
	recovery := &cobra.Command{
		Use: "recovery-rotate", Short: "Issue a new recovery key (the old one stops working)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			r, err := c.VaultRotateRecovery(cmd.Context())
			if err != nil {
				return daemonErr(err)
			}
			printRecovery(cmd.OutOrStdout(), r.RecoveryKey)
			return nil
		},
	}

	var useRecovery bool
	unlock := &cobra.Command{
		Use: "unlock", Short: "Unlock encrypted secrets with the passphrase (or --recovery)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			var pass, rk string
			if useRecovery {
				rk, err = readSecret("Recovery key: ")
			} else {
				pass, err = readSecret("Secrets passphrase: ")
			}
			if err != nil {
				return err
			}
			if _, err := c.VaultUnlock(cmd.Context(), pass, rk); err != nil {
				return daemonErr(err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "secrets unlocked")
			return nil
		},
	}
	unlock.Flags().BoolVar(&useRecovery, "recovery", false, "use the recovery key instead of the passphrase")
	lock := &cobra.Command{
		Use: "lock", Short: "Lock encrypted secrets now (forgets the key, wipes the RAM copy)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			if _, err := c.VaultLock(cmd.Context()); err != nil {
				return daemonErr(err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "secrets locked; credential injection is paused until `nomi unlock`")
			return nil
		},
	}
	return []*cobra.Command{initCmd, status, keyring, passwd, recovery}, []*cobra.Command{unlock, lock}
}
