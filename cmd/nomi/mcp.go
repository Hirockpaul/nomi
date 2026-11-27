package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"nomi/internal/agent"
	"nomi/internal/client"
	"nomi/internal/config"
	"nomi/internal/mcp"
)

func newMCPCmd(load func() (config.Config, error)) *cobra.Command {
	var start bool
	cmd := &cobra.Command{
		Use:   "mcp <agent>",
		Short: "Serve an agent computer to an MCP client over stdio",
		Long: `Runs an MCP server on stdin/stdout exposing the agent's computer as tools
(exec, read_file, write_file, list_files, screenshot, browser_*).

Add it to an MCP client, for example Claude Code:
  claude mcp add nomi -- nomi mcp <agent>

All diagnostics go to stderr; stdout is reserved for the protocol.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := agent.ValidateName(args[0]); err != nil {
				return err
			}
			cfg, err := load()
			if err != nil {
				return err
			}
			admin := client.New(cfg.Socket)
			c := admin.AsAgent()
			a, err := admin.GetAgent(cmd.Context(), args[0])
			if errors.Is(err, client.ErrNotRunning) {
				return errors.New("daemon is not running (start it with: nomid)")
			}
			if err != nil {
				return err
			}
			if a.State != "running" {
				if !start {
					return fmt.Errorf("agent %q is %s; start it with `nomi agent start %s` or pass --start", a.Name, a.State, a.Name)
				}
				fmt.Fprintf(os.Stderr, "nomi: starting %s\n", a.Name)
				if _, err := admin.Lifecycle(cmd.Context(), a.Name, "start"); err != nil {
					return err
				}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			fmt.Fprintf(os.Stderr, "nomi: MCP server for %q ready on stdio\n", a.Name)
			return mcp.New(mcp.ClientBackend{C: c, Agent: a.Name}, a.Name).Serve(ctx, os.Stdin, os.Stdout)
		},
	}
	cmd.Flags().BoolVar(&start, "start", false, "start the agent computer if it is not running")
	return cmd
}
