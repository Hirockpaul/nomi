// Command nomi is the Nomi command-line interface.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"nomi/internal/client"
	"nomi/internal/config"
	"nomi/internal/doctor"
	"nomi/internal/version"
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
	var dataDir string
	root := &cobra.Command{
		Use:          "nomi",
		Short:        "Nomi: local, persistent, reversible computers for AI agents",
		SilenceUsage: true,
	}
	root.PersistentFlags().StringVar(&dataDir, "data-dir", "", "data directory (default ~/.nomi)")

	load := func() (config.Config, error) {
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
	root.AddCommand(newOpsCmds(load)...)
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
				fmt.Fprintf(cmd.OutOrStdout(), "nomid %s running, pid %d, up %ds\n", st.Version, st.PID, st.UptimeSec)
				return nil
			},
		},
	)
	return root
}
