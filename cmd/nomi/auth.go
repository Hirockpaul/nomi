package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Hirockpaul/nomi/internal/client"
	"github.com/Hirockpaul/nomi/internal/config"
)

func newAuthCmds(load func() (config.Config, error)) []*cobra.Command {
	cl := func() (config.Config, *client.Client, error) {
		cfg, err := load()
		if err != nil {
			return cfg, nil, err
		}
		return cfg, newClient(cfg), nil
	}

	admin := &cobra.Command{Use: "admin", Short: "Set up and manage the administrator passphrase"}
	admin.AddCommand(&cobra.Command{
		Use: "init", Short: "Set the administrator passphrase (turns authentication on)", Args: cobra.NoArgs,
		Long: `Sets the administrator passphrase and switches the daemon from legacy mode to
authenticated mode. From then on every request needs a credential: you log in
with this passphrase, and each agent gets its own token (nomi agent token create).

The passphrase is stored only as an argon2id hash. There is no recovery if you
forget it: with the daemon stopped you can delete <data dir>/auth/admin.json,
which returns the daemon to legacy mode (and so removes the protection).`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := load()
			if err != nil {
				return err
			}
			c := client.New(cfg.Socket)
			if st, err := c.AuthStatus(cmd.Context()); err != nil {
				return daemonErr(err)
			} else if st.Configured {
				return errors.New("an administrator passphrase is already set (change it with `nomi admin passwd`)")
			}
			p1, err := readSecret("New administrator passphrase (12+ characters): ")
			if err != nil {
				return err
			}
			p2, err := readSecret("Repeat passphrase: ")
			if err != nil {
				return err
			}
			if p1 != p2 {
				return errors.New("the passphrases do not match")
			}
			r, err := c.InitAdmin(cmd.Context(), p1)
			if err != nil {
				return err
			}
			_ = saveSession(cfg, r.Token, time.Duration(r.ExpiresIn)*time.Second)
			fmt.Fprintln(cmd.OutOrStdout(), "Authentication is now required. You are logged in.")
			fmt.Fprintln(cmd.OutOrStdout(), "Next: give each agent its own token:  nomi agent token create <agent>")
			return nil
		},
	})
	admin.AddCommand(&cobra.Command{
		Use: "passwd", Short: "Change the administrator passphrase (ends all sessions)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, c, err := cl()
			if err != nil {
				return err
			}
			old, err := readSecret("Current passphrase: ")
			if err != nil {
				return err
			}
			p1, err := readSecret("New passphrase (12+ characters): ")
			if err != nil {
				return err
			}
			p2, err := readSecret("Repeat new passphrase: ")
			if err != nil {
				return err
			}
			if p1 != p2 {
				return errors.New("the passphrases do not match")
			}
			if err := c.ChangePassphrase(cmd.Context(), old, p1); err != nil {
				return daemonErr(err)
			}
			clearSession(cfg)
			fmt.Fprintln(cmd.OutOrStdout(), "Passphrase changed. All sessions were ended; run `nomi login`.")
			return nil
		},
	})

	login := &cobra.Command{
		Use: "login", Short: "Log in as administrator", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := load()
			if err != nil {
				return err
			}
			if st, err := client.New(cfg.Socket).AuthStatus(cmd.Context()); err != nil {
				return daemonErr(err)
			} else if !st.Configured {
				return errors.New("no administrator passphrase is set yet; run `nomi admin init`")
			}
			if _, err := loginInteractive(cmd.Context(), cfg); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "logged in")
			return nil
		},
	}
	logout := &cobra.Command{
		Use: "logout", Short: "End the administrator session", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := load()
			if err != nil {
				return err
			}
			if t := loadSession(cfg); t != "" {
				// best effort: the daemon may be down or the session already expired
				_ = client.New(cfg.Socket).WithBearer(t).Logout(cmd.Context())
			}
			clearSession(cfg)
			fmt.Fprintln(cmd.OutOrStdout(), "logged out")
			return nil
		},
	}
	whoami := &cobra.Command{
		Use: "whoami", Short: "Show the daemon's authentication mode and who you are", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := load()
			if err != nil {
				return err
			}
			c := client.New(cfg.Socket)
			if t := loadSession(cfg); t != "" {
				c = c.WithBearer(t)
			}
			st, err := c.AuthStatus(cmd.Context())
			if err != nil {
				return daemonErr(err)
			}
			who := st.Principal
			if who == "" {
				who = "not logged in"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "mode: %s\nyou:  %s\n", st.Mode, who)
			return nil
		},
	}
	return []*cobra.Command{admin, login, logout, whoami}
}

// newTokenCmd builds `nomi agent token ...`.
func newTokenCmd(load func() (config.Config, error)) *cobra.Command {
	cl := func() (*client.Client, error) {
		cfg, err := load()
		if err != nil {
			return nil, err
		}
		return newClient(cfg), nil
	}
	tok := &cobra.Command{Use: "token", Short: "Manage an agent's access tokens"}
	var label string
	create := &cobra.Command{
		Use: "create <agent>", Short: "Issue a token for one agent (shown once)", Args: cobra.ExactArgs(1),
		Long: `Issues a credential that lets an MCP client act on ONE computer, with that
agent's policy applied. It cannot reach any administrator operation (approvals,
policy, secrets, other computers). The token is shown once and cannot be
recovered; only its hash is stored. Revoke it with: nomi agent token revoke <id>.

Give it to the agent's MCP client through the environment, not the command line:
  NOMI_AGENT_TOKEN=... nomi mcp <agent>      (or --token-file <file>)`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := cl()
			if err != nil {
				return err
			}
			t, err := c.CreateToken(cmd.Context(), args[0], label)
			if err != nil {
				return daemonErr(err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "token id:  %s\ncomputer:  %s\n\n%s\n\n", t.ID, t.Agent, t.Token)
			fmt.Fprintln(os.Stderr, "Store this token now: it will not be shown again.")
			return nil
		},
	}
	create.Flags().StringVar(&label, "label", "", "a note about where the token is used")
	list := &cobra.Command{
		Use: "list <agent>", Short: "List an agent's tokens (metadata only)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := cl()
			if err != nil {
				return err
			}
			ts, err := c.ListTokens(cmd.Context(), args[0])
			if err != nil {
				return daemonErr(err)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tCREATED\tLAST USED\tLABEL")
			for _, t := range ts {
				last := "never (since the daemon started)"
				if !t.LastUsed.IsZero() {
					last = t.LastUsed.Local().Format("2006-01-02 15:04")
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", t.ID, t.Created.Local().Format("2006-01-02 15:04"), last, t.Label)
			}
			return tw.Flush()
		},
	}
	revoke := &cobra.Command{
		Use: "revoke <token id>", Short: "Revoke a token immediately", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := cl()
			if err != nil {
				return err
			}
			if err := c.RevokeToken(cmd.Context(), args[0]); err != nil {
				return daemonErr(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "token %s revoked\n", args[0])
			return nil
		},
	}
	tok.AddCommand(create, list, revoke)
	return tok
}

var _ = context.Background
