package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Hirockpaul/nomi/internal/agent"
	"github.com/Hirockpaul/nomi/internal/client"
	"github.com/Hirockpaul/nomi/internal/config"
	"github.com/Hirockpaul/nomi/internal/mcp"
)

func newMCPCmd(load func() (config.Config, error)) *cobra.Command {
	var start bool
	var tokenFile string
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
			token := os.Getenv("NOMI_AGENT_TOKEN")
			if tokenFile != "" {
				b, err := os.ReadFile(tokenFile)
				if err != nil {
					return fmt.Errorf("read token file: %w", err)
				}
				token = strings.TrimSpace(string(b))
			}
			var c *client.Client
			if token != "" {
				// Agent mode: the token IS the identity, scoped to one computer.
				// It cannot read agent metadata or start computers (admin
				// operations), so there is no state check or --start here.
				if start {
					return errors.New("--start needs administrator rights and cannot be combined with an agent token; start the computer with `nomi agent start`")
				}
				c = client.New(cfg.Socket).WithBearer(token)
			} else {
				// No token: only valid against a daemon in legacy mode (no
				// administrator passphrase), where the actor header is honoured.
				admin := client.New(cfg.Socket)
				st, err := admin.AuthStatus(cmd.Context())
				if errors.Is(err, client.ErrNotRunning) {
					return errors.New("daemon is not running (start it with: nomid)")
				}
				if err != nil {
					return err
				}
				if st.Configured {
					return errors.New("this daemon requires authentication: create a token with `nomi agent token create " + args[0] + "` and pass it as NOMI_AGENT_TOKEN or --token-file")
				}
				fmt.Fprintln(os.Stderr, "nomi: WARNING legacy mode (no administrator passphrase): the agent is identified by a header, not a credential. Run `nomi admin init`.")
				c = admin.AsAgent()
				a, err := admin.GetAgent(cmd.Context(), args[0])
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
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			fmt.Fprintf(os.Stderr, "nomi: MCP server for %q ready on stdio\n", args[0])
			return mcp.New(mcp.ClientBackend{C: c, Agent: args[0]}, args[0]).Serve(ctx, os.Stdin, os.Stdout)
		},
	}
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "file holding the agent token (or set NOMI_AGENT_TOKEN)")
	cmd.Flags().BoolVar(&start, "start", false, "start the agent computer if it is not running")
	return cmd
}
