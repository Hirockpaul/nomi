// Command nomi is the Nomi command-line interface.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/Hirockpaul/nomi/internal/client"
	"github.com/Hirockpaul/nomi/internal/config"
	"github.com/Hirockpaul/nomi/internal/doctor"
	"github.com/Hirockpaul/nomi/internal/version"
)

func main() {
	root := newRoot()
	root.SilenceErrors = true
	if err := root.Execute(); err != nil {
		var ee exitError
		if errors.As(err, &ee) {
			os.Exit(ee.code)
		}
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func newRoot() *cobra.Command {
	var dataDir, socket string
	root := &cobra.Command{
		Use:          "nomi",
		Short:        "Nomi: local, persistent, reversible computers for AI agents",
		SilenceUsage: true,
	}
	root.PersistentFlags().StringVar(&dataDir, "data-dir", "", "data directory (default ~/.nomi)")

	root.PersistentFlags().StringVar(&socket, "socket", "", "daemon socket (or $NOMI_SOCKET); needed when the daemon runs as another user and its data directory is private")

	load := func() (config.Config, error) {
		if sock := firstNonEmpty(socket, os.Getenv("NOMI_SOCKET")); sock != "" {
			// Talk to a daemon owned by another user: we cannot read its config, so use defaults.
			home, err := os.UserHomeDir()
			if err != nil {
				return config.Config{}, err
			}
			cfg := config.Default(firstNonEmpty(dataDir, filepath.Join(home, ".nomi-client")))
			cfg.Socket = sock
			return cfg, nil
		}
		d := dataDir
		if d == "" {
			var err error
			if d, err = config.DefaultDir(); err != nil {
				return config.Config{}, err
			}
		}
		return config.Load(d)
	}

	root.AddCommand(newCheckpointCmds(load)...)
	root.AddCommand(newAuthCmds(load)...)
	root.AddCommand(newOpsCmds(load)...)
	secretSubs, vaultTop := newVaultCmds(load)
	if sc, _, err := root.Find([]string{"secret"}); err == nil && sc != root {
		sc.AddCommand(secretSubs...)
	}
	root.AddCommand(vaultTop...)
	root.AddCommand(newBackupCmds(load)...)
	root.AddCommand(newDashboardCmd(load), newTerminalCmd(load))
	root.AddCommand(
		newAgentCmd(load), newExecCmd(load), newScreenshotCmd(load), newMCPCmd(load),
		&cobra.Command{
			Use:   "version",
			Short: "Print the Nomi version",
			Run:   func(cmd *cobra.Command, _ []string) { fmt.Fprintln(cmd.OutOrStdout(), "nomi", version.Version) },
		},
		&cobra.Command{
			Use:   "init",
			Short: "Create the data directory and default config",
			RunE: func(cmd *cobra.Command, _ []string) error {
				cfg, err := load()
				if err != nil {
					return err
				}
				created, err := config.Init(cfg.DataDir)
				if err != nil {
					return err
				}
				if created {
					fmt.Fprintf(cmd.OutOrStdout(), "initialized %s\n", cfg.DataDir)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "already initialized: %s\n", cfg.DataDir)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "doctor",
			Short: "Check host capabilities (Docker, KVM, disk)",
			RunE: func(cmd *cobra.Command, _ []string) error {
				cfg, err := load()
				if err != nil {
					return err
				}
				failed := false
				for _, r := range doctor.Run(cfg.DataDir, cfg.Runtime) {
					fmt.Fprintf(cmd.OutOrStdout(), "[%-4s] %-7s %s\n", r.Level, r.Name, r.Detail)
					if r.Hint != "" {
						fmt.Fprintf(cmd.OutOrStdout(), "         hint: %s\n", r.Hint)
					}
					if r.Level == doctor.Fail {
						failed = true
					}
				}
				if failed {
					return errors.New("one or more required checks failed")
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "status",
			Short: "Show daemon status",
			RunE: func(cmd *cobra.Command, _ []string) error {
				cfg, err := load()
				if err != nil {
					return err
				}
				ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
				defer cancel()
				st, err := client.New(cfg.Socket).Status(ctx)
				if errors.Is(err, client.ErrNotRunning) {
					return fmt.Errorf("daemon is not running (start it with: nomid)")
				}
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "nomid %s running, pid %d, up %ds, auth: %s\n", st.Version, st.PID, st.UptimeSec, st.Auth)
				if st.Auth == "legacy" {
					fmt.Fprintln(cmd.OutOrStdout(), "WARNING: no administrator passphrase is set, so any process that can reach the socket is an administrator. Run `nomi admin init`.")
				}
				return nil
			},
		},
	)
	return root
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
