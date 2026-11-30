// Command nomi-egress is Nomi's egress proxy. It runs in its own container
// attached to the internal agent network and the outside network, and is the
// only way agent computers reach the internet.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Hirockpaul/nomi/internal/egress"
)

func main() {
	rules := env("NOMI_EGRESS_RULES", "/etc/nomi-egress/rules.json")
	events := env("NOMI_EGRESS_EVENTS", "/var/log/nomi-egress/events.jsonl")
	f, err := os.OpenFile(events, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nomi-egress:", err)
		os.Exit(1)
	}
	defer f.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintln(os.Stderr, "nomi-egress: started, rules:", rules)
	p := egress.New(rules, f)
	p.SecretsDir = env("NOMI_EGRESS_SECRETS", "/etc/nomi-secrets")
	p.AppliedPath = env("NOMI_EGRESS_APPLIED", "/var/log/nomi-egress/rules.applied")
	_ = p.Run(ctx)
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
