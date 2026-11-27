package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"nomi/internal/client"
	"nomi/internal/config"
)

func newDashboardCmd(load func() (config.Config, error)) *cobra.Command {
	var noOpen bool
	cmd := &cobra.Command{
		Use:   "dashboard",
		Short: "Print (and open) the sign-in link for the web dashboard",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := load()
			if err != nil {
				return err
			}
			if cfg.DashboardPort == 0 {
				return errors.New("the dashboard is disabled (dashboard_port: 0 in config.yaml)")
			}
			if _, err := client.New(cfg.Socket).Status(cmd.Context()); err != nil {
				return daemonErr(err)
			}
			b, err := os.ReadFile(filepath.Join(cfg.DataDir, "dashboard-token"))
			if err != nil {
				return fmt.Errorf("no dashboard token yet (is the dashboard enabled? check the nomid log): %w", err)
			}
			url := fmt.Sprintf("http://127.0.0.1:%d/login?token=%s", cfg.DashboardPort, strings.TrimSpace(string(b)))
			fmt.Fprintln(cmd.OutOrStdout(), "Open this link in your browser (it signs you in; keep it private):")
			fmt.Fprintln(cmd.OutOrStdout(), "  "+url)
			if !noOpen && openBrowser(url) {
				fmt.Fprintln(cmd.OutOrStdout(), "(opened in your default browser)")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "only print the link")
	return cmd
}

// openBrowser tries the usual launchers (including WSL's) and reports success.
func openBrowser(url string) bool {
	for _, c := range [][]string{
		{"wslview", url},
		{"xdg-open", url},
		{"cmd.exe", "/c", "start", "", url},
		{"open", url},
	} {
		if _, err := exec.LookPath(c[0]); err != nil {
			continue
		}
		if exec.Command(c[0], c[1:]...).Start() == nil {
			return true
		}
	}
	return false
}
