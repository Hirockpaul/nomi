package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"nomi/internal/client"
	"nomi/internal/config"
)

var termNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$`)

func newTerminalCmd(load func() (config.Config, error)) *cobra.Command {
	return &cobra.Command{
		Use:   "terminal <agent>",
		Short: "Open an interactive shell in an agent's computer",
		Long: `Opens an interactive shell (bash, as the agent's unprivileged user, in its
workspace) inside a running agent computer. For humans only: agents cannot open
terminals. Each session is recorded in the audit log (opened/closed and how long);
what you type and see is not recorded. Leave with exit or Ctrl-D.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in, out := int(os.Stdin.Fd()), int(os.Stdout.Fd())
			if !term.IsTerminal(in) || !term.IsTerminal(out) {
				return errors.New("nomi terminal needs an interactive terminal (stdin and stdout must be a TTY); use `nomi exec` for scripts")
			}
			cfg, err := load()
			if err != nil {
				return err
			}
			cols, rows, err := term.GetSize(out)
			if err != nil || cols < 1 || rows < 1 {
				cols, rows = 80, 24
			}
			tn := os.Getenv("TERM")
			if !termNameRe.MatchString(tn) {
				tn = "xterm-256color"
			}

			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			t, err := client.New(cfg.Socket).OpenTerminal(ctx, args[0], cols, rows, tn)
			if err != nil {
				return daemonErr(err)
			}
			defer t.Close()

			old, err := term.MakeRaw(in)
			if err != nil {
				return fmt.Errorf("cannot switch the terminal to raw mode: %w", err)
			}
			restore := func() { _ = term.Restore(in, old) }
			defer restore()

			resize := make(chan [2]int, 4)
			winch := make(chan os.Signal, 1)
			signal.Notify(winch, syscall.SIGWINCH)
			defer signal.Stop(winch)
			go func() {
				for range winch {
					if c, r, err := term.GetSize(out); err == nil {
						select {
						case resize <- [2]int{c, r}:
						default:
						}
					}
				}
			}()

			code, err := t.Run(ctx, os.Stdin, os.Stdout, resize)
			restore()
			fmt.Fprint(os.Stderr, "\r\n")
			if err != nil {
				return err
			}
			if code != 0 {
				return exitError{code}
			}
			return nil
		},
	}
}
