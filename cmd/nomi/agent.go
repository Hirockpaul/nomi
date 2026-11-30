package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/Hirockpaul/nomi/internal/client"
	"github.com/Hirockpaul/nomi/internal/config"
	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/policy"
)

// exitError makes main exit with a specific code without extra output.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

func newAgentCmd(load func() (config.Config, error)) *cobra.Command {
	api := func(cmd *cobra.Command) (*client.Client, error) {
		cfg, err := load()
		if err != nil {
			return nil, err
		}
		return newClient(cfg), nil
	}
	wrap := func(err error) error {
		if errors.Is(err, client.ErrNotRunning) {
			return errors.New("daemon is not running (start it with: nomid)")
		}
		return err
	}
	// run resolves the client, calls f, and normalizes the "daemon down" error.
	run := func(f func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			c, err := api(cmd)
			if err != nil {
				return err
			}
			return wrap(f(cmd.Context(), c, cmd, args))
		}
	}

	agent := &cobra.Command{Use: "agent", Short: "Manage agent computers"}
	agent.AddCommand(newTokenCmd(load))

	var netPreset string
	createCmd := &cobra.Command{
		Use: "create <name> [--network none|web-dev|open]", Short: "Create an agent computer (stopped)", Args: cobra.ExactArgs(1),
		RunE: run(func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error {
			a, err := c.CreateAgentWithNetwork(ctx, args[0], netPreset)
			if err == nil {
				fmt.Fprintf(cmd.OutOrStdout(), "created %s (%s); workspace: %s\n", a.Name, a.State, a.Workspace)
				if netPreset == "open" {
					fmt.Fprintln(cmd.OutOrStdout(), "network: OPEN INTERNET (any website on ports 80/443; private and metadata addresses stay blocked; every request is audited)")
				}
			}
			return err
		}),
	}
	createCmd.Flags().StringVar(&netPreset, "network", "", "network preset: "+strings.Join(policy.PresetNames(), ", ")+" (default: the daemon's default_network, normally none)")
	agent.AddCommand(createCmd)
	agent.AddCommand(&cobra.Command{
		Use: "list", Short: "List agents",
		RunE: run(func(ctx context.Context, c *client.Client, cmd *cobra.Command, _ []string) error {
			as, err := c.ListAgents(ctx)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tSTATE\tRUNTIME\tIMAGE")
			for _, a := range as {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.Name, a.State, a.Runtime, a.Image)
			}
			return tw.Flush()
		}),
	})
	agent.AddCommand(&cobra.Command{
		Use: "inspect <name>", Short: "Show one agent", Args: cobra.ExactArgs(1),
		RunE: run(func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error {
			a, err := c.GetAgent(ctx, args[0])
			if err == nil {
				fmt.Fprintf(cmd.OutOrStdout(), "name:      %s\nstate:     %s\nruntime:   %s\nimage:     %s\nworkspace: %s\ncreated:   %s\n",
					a.Name, a.State, a.Runtime, a.Image, a.Workspace, a.CreatedAt.Format("2006-01-02 15:04:05"))
				if a.DiskBytes != nil {
					fmt.Fprintf(cmd.OutOrStdout(), "disk:      %s (workspace + browser profile)\n", humanBytes(*a.DiskBytes))
				}
			}
			return err
		}),
	})
	for _, action := range []string{"start", "stop", "restart"} {
		action := action
		agent.AddCommand(&cobra.Command{
			Use: action + " <name>", Short: action + " an agent computer", Args: cobra.ExactArgs(1),
			RunE: run(func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error {
				a, err := c.Lifecycle(ctx, args[0], action)
				if err == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", a.Name, a.State)
				}
				return err
			}),
		})
	}
	var purge bool
	del := &cobra.Command{
		Use: "delete <name>", Short: "Delete the computer (workspace kept unless --purge)", Args: cobra.ExactArgs(1),
		RunE: run(func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error {
			if err := c.DeleteAgent(ctx, args[0], purge); err != nil {
				return err
			}
			if purge {
				fmt.Fprintf(cmd.OutOrStdout(), "deleted %s and its files\n", args[0])
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "deleted %s (workspace kept)\n", args[0])
			}
			return nil
		}),
	}
	del.Flags().BoolVar(&purge, "purge", false, "also delete the workspace and browser profile")
	agent.AddCommand(del)
	return agent
}

func humanBytes(n int64) string {
	const k = 1024
	switch {
	case n < k:
		return fmt.Sprintf("%d B", n)
	case n < k*k:
		return fmt.Sprintf("%.1f KiB", float64(n)/k)
	case n < k*k*k:
		return fmt.Sprintf("%.1f MiB", float64(n)/(k*k))
	}
	return fmt.Sprintf("%.1f GiB", float64(n)/(k*k*k))
}

func newCheckpointCmds(load func() (config.Config, error)) []*cobra.Command {
	run := func(f func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			cfg, err := load()
			if err != nil {
				return err
			}
			err = f(cmd.Context(), newClient(cfg), cmd, args)
			if errors.Is(err, client.ErrNotRunning) {
				return errors.New("daemon is not running (start it with: nomid)")
			}
			return err
		}
	}
	var note string
	create := &cobra.Command{
		Use: "checkpoint <agent> [name]", Short: "Save the agent's computer and files so you can roll back later",
		Args: cobra.RangeArgs(1, 2),
		RunE: run(func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 2 {
				name = args[1]
			}
			cp, err := c.Checkpoint(ctx, args[0], name, note)
			if err == nil {
				if cp.Bytes > 0 { // runtimes that keep data on their own disks archive nothing on the host
					fmt.Fprintf(cmd.OutOrStdout(), "checkpoint %s saved for %s (%s of files)\n", cp.ID, cp.Agent, humanBytes(cp.Bytes))
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "checkpoint %s saved for %s\n", cp.ID, cp.Agent)
				}
			}
			return err
		}),
	}
	create.Flags().StringVar(&note, "note", "", "free-text note")

	list := &cobra.Command{
		Use: "checkpoints <agent>", Short: "List an agent's checkpoints", Args: cobra.ExactArgs(1),
		RunE: run(func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error {
			cps, err := c.ListCheckpoints(ctx, args[0])
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tCREATED\tFILES\tNOTE")
			for _, cp := range cps {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", cp.ID, cp.CreatedAt.Local().Format("2006-01-02 15:04:05"), humanBytes(cp.Bytes), cp.Note)
			}
			return tw.Flush()
		}),
	}

	var noBackup bool
	rollback := &cobra.Command{
		Use: "rollback <agent> <checkpoint>", Short: "Restore the agent to a checkpoint (undo everything since)",
		Args: cobra.ExactArgs(2),
		RunE: run(func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error {
			res, err := c.Rollback(ctx, args[0], args[1], noBackup)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s rolled back to %s (%s)\n", args[0], args[1], res.Agent.State)
			if res.Backup != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "previous state saved as checkpoint %s (undo with: nomi rollback %s %s)\n", res.Backup.ID, args[0], res.Backup.ID)
			}
			return nil
		}),
	}
	rollback.Flags().BoolVar(&noBackup, "no-backup", false, "do not save the current state before rolling back")

	del := &cobra.Command{
		Use: "checkpoint-delete <agent> <checkpoint>", Short: "Delete a checkpoint", Args: cobra.ExactArgs(2),
		RunE: run(func(ctx context.Context, c *client.Client, cmd *cobra.Command, args []string) error {
			if err := c.DeleteCheckpoint(ctx, args[0], args[1]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "deleted checkpoint %s\n", args[1])
			return nil
		}),
	}
	return []*cobra.Command{create, list, rollback, del}
}

func newExecCmd(load func() (config.Config, error)) *cobra.Command {
	var timeout int
	cmd := &cobra.Command{
		Use: "exec <agent> -- <program> [args...]", Short: "Run a program (no shell) in an agent's computer",
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := load()
			if err != nil {
				return err
			}
			resp, err := newClient(cfg).Exec(cmd.Context(), args[0], guest.ExecRequest{Argv: args[1:], TimeoutSec: timeout})
			if errors.Is(err, client.ErrNotRunning) {
				return errors.New("daemon is not running (start it with: nomid)")
			}
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), resp.Stdout)
			fmt.Fprint(cmd.ErrOrStderr(), resp.Stderr)
			if resp.Truncated {
				fmt.Fprintln(cmd.ErrOrStderr(), "nomi: output truncated")
			}
			if resp.TimedOut {
				fmt.Fprintln(cmd.ErrOrStderr(), "nomi: command timed out")
			}
			if resp.ExitCode != 0 {
				return exitError{resp.ExitCode}
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&timeout, "timeout", 0, "timeout in seconds (default 30, max 300)")
	return cmd
}

func newScreenshotCmd(load func() (config.Config, error)) *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use: "screenshot <agent>", Short: "Capture the agent's display to a PNG", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := load()
			if err != nil {
				return err
			}
			png, err := newClient(cfg).Screenshot(cmd.Context(), args[0])
			if errors.Is(err, client.ErrNotRunning) {
				return errors.New("daemon is not running (start it with: nomid)")
			}
			if err != nil {
				return err
			}
			if out == "" {
				out = args[0] + ".png"
			}
			if err := os.WriteFile(out, png, 0o600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "saved %s (%d bytes)\n", out, len(png))
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "output file (default <agent>.png)")
	return cmd
}
