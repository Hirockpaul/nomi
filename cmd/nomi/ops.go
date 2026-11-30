package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Hirockpaul/nomi/internal/approval"
	"github.com/Hirockpaul/nomi/internal/client"
	"github.com/Hirockpaul/nomi/internal/config"
	"github.com/Hirockpaul/nomi/internal/policy"
)

func daemonErr(err error) error {
	if errors.Is(err, client.ErrNotRunning) {
		return errors.New("daemon is not running (start it with: nomid)")
	}
	return err
}

func newOpsCmds(load func() (config.Config, error)) []*cobra.Command {
	api := func() (*client.Client, error) {
		cfg, err := load()
		if err != nil {
			return nil, err
		}
		return newClient(cfg), nil
	}

	approvals := &cobra.Command{Use: "approvals", Short: "Review actions agents are waiting to do"}
	approvals.AddCommand(&cobra.Command{
		Use: "list", Short: "List pending approvals", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			ps, err := c.Approvals(cmd.Context())
			if err != nil {
				return daemonErr(err)
			}
			if len(ps) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no pending approvals")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tAGENT\tACTION\tDETAIL\tEXPIRES IN")
			for _, p := range ps {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.ID, p.Agent, p.Action, p.Summary, time.Until(p.ExpiresAt).Round(time.Second))
			}
			return tw.Flush()
		},
	})
	approvals.AddCommand(&cobra.Command{
		Use: "watch", Short: "Wait for approval requests and decide them interactively", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			return watchApprovals(cmd.Context(), c, os.Stdin, cmd.OutOrStdout())
		},
	})
	decide := func(use, short string, approve bool) *cobra.Command {
		return &cobra.Command{
			Use: use + " <id>", Short: short, Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, err := api()
				if err != nil {
					return err
				}
				if err := c.Decide(cmd.Context(), args[0], approve); err != nil {
					return daemonErr(err)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", args[0], map[bool]string{true: "approved", false: "denied"}[approve])
				return nil
			},
		}
	}

	var agentFilter string
	var tail int
	var verify bool
	auditCmd := &cobra.Command{
		Use: "audit", Short: "Show the tamper-evident audit log", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			if verify {
				v, err := c.VerifyAudit(cmd.Context())
				if err != nil {
					return daemonErr(err)
				}
				if !v.OK {
					return fmt.Errorf("AUDIT LOG FAILED VERIFICATION after %d good events: %s", v.Events, v.Error)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "audit log OK: %d events, hash chain intact\n", v.Events)
				return nil
			}
			evs, err := c.Audit(cmd.Context(), agentFilter, tail)
			if err != nil {
				return daemonErr(err)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "SEQ\tTIME\tACTOR\tAGENT\tACTION\tRESULT\tDETAIL")
			for _, e := range evs {
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Seq, e.Time.Local().Format("15:04:05"), e.Actor, e.Agent, e.Action, e.Result, e.Detail)
			}
			return tw.Flush()
		},
	}
	auditCmd.Flags().StringVar(&agentFilter, "agent", "", "only this agent")
	auditCmd.Flags().IntVarP(&tail, "tail", "n", 50, "show the last N events (0 = all)")
	auditCmd.Flags().BoolVar(&verify, "verify", false, "verify the hash chain instead of listing")

	networkCmd := &cobra.Command{Use: "network", Short: "Network access presets for agent computers"}
	networkCmd.AddCommand(&cobra.Command{
		Use: "presets", Short: "List the built-in network presets", Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			for _, p := range policy.Presets() {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\n    %s\n", p.Name, p.Description)
				if len(p.Allow) > 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "    hosts: %s\n", strings.Join(p.Allow, ", "))
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), "\nSet one with: nomi network set <agent> <preset>   (new computers: nomi agent create <name> --network <preset>, or default_network in config.yaml)")
		},
	})
	networkCmd.AddCommand(&cobra.Command{
		Use: "set <agent> <preset>", Short: "Switch an agent to a network preset (applies immediately; its other policy settings are kept)", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !policy.ValidPreset(args[1]) {
				return fmt.Errorf("unknown preset %q (choose from: %s)", args[1], strings.Join(policy.PresetNames(), ", "))
			}
			c, err := api()
			if err != nil {
				return err
			}
			if err := c.SetNetworkPreset(cmd.Context(), args[0], args[1]); err != nil {
				return daemonErr(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: network preset %s applied\n", args[0], args[1])
			if args[1] == "open" {
				fmt.Fprintln(cmd.OutOrStdout(), "OPEN INTERNET: any website on ports 80/443 through the egress proxy. Private, loopback, link-local and cloud-metadata addresses stay blocked, and every request is in the audit log (nomi audit --agent "+args[0]+").")
			}
			return nil
		},
	})
	policyCmd := &cobra.Command{Use: "policy", Short: "Show or set an agent's policy"}
	policyCmd.AddCommand(&cobra.Command{
		Use: "show <agent>", Short: "Print the agent's effective policy (YAML)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			doc, err := c.GetPolicy(cmd.Context(), args[0])
			if err != nil {
				return daemonErr(err)
			}
			fmt.Fprint(cmd.OutOrStdout(), doc)
			return nil
		},
	})
	var file string
	set := &cobra.Command{
		Use: "set <agent> -f <file|->", Short: "Validate and apply a policy file (network rules apply immediately)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return errors.New("-f <file> is required (use - for stdin)")
			}
			var b []byte
			var err error
			if file == "-" {
				b, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			} else {
				b, err = os.ReadFile(file)
			}
			if err != nil {
				return err
			}
			c, err := api()
			if err != nil {
				return err
			}
			if err := c.SetPolicy(cmd.Context(), args[0], string(b)); err != nil {
				return daemonErr(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "policy applied to %s\n", args[0])
			if p, perr := policy.Parse(b); perr == nil {
				for _, w := range p.Warnings() {
					fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
				}
			}
			return nil
		},
	}
	set.Flags().StringVarP(&file, "file", "f", "", "policy YAML file (- for stdin)")
	policyCmd.AddCommand(set)

	secretCmd := &cobra.Command{Use: "secret", Short: "Manage secrets that the egress proxy injects into agents' requests"}
	var fromFile string
	secretSet := &cobra.Command{
		Use:   "set <NAME>",
		Short: "Store a secret (value read from a hidden prompt, a pipe, or --from-file)",
		Long: `Stores a secret for use in a policy's network.inject rules, e.g.
  value: "Bearer {{secret:GITHUB_TOKEN}}"
The value is read from a hidden prompt (terminal), a pipe, or --from-file, never
from the command line, so it does not end up in shell history or process lists.
The agent never sees the value: the egress proxy adds it to requests.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			val, err := readSecretValue(cmd, fromFile)
			if err != nil {
				return err
			}
			if err := c.SetSecret(cmd.Context(), args[0], val); err != nil {
				return daemonErr(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "secret %s stored (%d bytes)\n", args[0], len(val))
			return nil
		},
	}
	secretSet.Flags().StringVar(&fromFile, "from-file", "", "read the value from this file")
	secretList := &cobra.Command{
		Use: "list", Short: "List secrets (names only; values are never shown)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			ss, err := c.Secrets(cmd.Context())
			if err != nil {
				return daemonErr(err)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tUPDATED\tUSED BY")
			for _, s := range ss {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Name, s.UpdatedAt.Local().Format("2006-01-02 15:04"), strings.Join(s.UsedBy, ", "))
			}
			return tw.Flush()
		},
	}
	var force bool
	secretDelete := &cobra.Command{
		Use: "delete <NAME>", Short: "Delete a secret", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := api()
			if err != nil {
				return err
			}
			if err := c.DeleteSecret(cmd.Context(), args[0], force); err != nil {
				return daemonErr(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "secret %s deleted\n", args[0])
			return nil
		},
	}
	secretDelete.Flags().BoolVar(&force, "force", false, "delete even if a policy still uses it")
	secretCmd.AddCommand(secretSet, secretList, secretDelete)

	return []*cobra.Command{secretCmd, approvals, decide("approve", "Approve a pending request", true), decide("deny", "Deny a pending request", false), auditCmd, policyCmd, networkCmd}
}

// watchApprovals polls for pending approvals and asks the human about each.
func watchApprovals(ctx context.Context, c *client.Client, in io.Reader, out io.Writer) error {
	fmt.Fprintln(out, "waiting for approval requests (Ctrl-C to stop)...")
	rd := bufio.NewReader(in)
	seen := map[string]bool{}
	for ctx.Err() == nil {
		ps, err := c.Approvals(ctx)
		if err != nil {
			return daemonErr(err)
		}
		for _, p := range ps {
			if seen[p.ID] {
				continue
			}
			seen[p.ID] = true
			fmt.Fprintf(out, "\n[%s] agent %q wants to run %s\n  %s\n  %s (expires in %s)\n  approve? [y/N] ",
				p.ID, p.Agent, p.Action, p.Summary, p.Reason, time.Until(p.ExpiresAt).Round(time.Second))
			line, _ := rd.ReadString('\n')
			ans := strings.ToLower(strings.TrimSpace(line))
			approve := ans == "y" || ans == "yes"
			if err := c.Decide(ctx, p.ID, approve); err != nil {
				fmt.Fprintln(out, "  (", err, ")")
				continue
			}
			fmt.Fprintln(out, "  ->", map[bool]string{true: "approved", false: "denied"}[approve])
		}
		select {
		case <-ctx.Done():
		case <-time.After(700 * time.Millisecond):
		}
	}
	return nil
}

var _ = approval.ErrNotFound

// readSecretValue reads a secret from a file, a pipe, or a hidden terminal prompt.
func readSecretValue(cmd *cobra.Command, fromFile string) (string, error) {
	var b []byte
	var err error
	switch {
	case fromFile != "":
		b, err = os.ReadFile(fromFile)
	case term.IsTerminal(int(os.Stdin.Fd())):
		fmt.Fprint(cmd.ErrOrStderr(), "Secret value (input hidden): ")
		b, err = term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(cmd.ErrOrStderr())
	default:
		b, err = io.ReadAll(io.LimitReader(os.Stdin, 64<<10))
	}
	if err != nil {
		return "", err
	}
	// One trailing newline (from echo, a file, or a pipe) is not part of the secret.
	v := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if v == "" {
		return "", errors.New("the secret value is empty")
	}
	return v, nil
}
