package egress

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Set must not return before the proxy has the new rules, otherwise the first
// request after `nomi policy set` is still denied by the old rules.
func TestSetWaitsUntilProxyAppliedRules(t *testing.T) {
	dir := t.TempDir()
	rules := filepath.Join(dir, "rules.json")
	ack := filepath.Join(dir, "rules.applied")

	st := NewStore(rules)
	st.AckPath = ack
	if _, err := st.Ensure("a"); err != nil {
		t.Fatal(err)
	}

	p := New(rules, io.Discard)
	p.AppliedPath = ack
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = p.Run(ctx) }()
	// wait for the proxy to acknowledge the initial rules (so the ack file exists)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(ack); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("proxy never acknowledged the initial rules")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := st.Set("a", []string{"example.com"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(ack)
	if strings.TrimSpace(string(got)) != st.last {
		t.Fatalf("Set returned before the proxy applied the new rules: ack %q, saved %q", got, st.last)
	}
	if a, ok := p.agentRules("a"); !ok || len(a.Allow) != 1 || a.Allow[0] != "example.com" {
		t.Fatalf("proxy does not have the new allowlist yet: %+v", a)
	}
}

// With no proxy running (no ack file) Set must not stall.
func TestSetDoesNotWaitWithoutProxy(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(filepath.Join(dir, "rules.json"))
	st.AckPath = filepath.Join(dir, "rules.applied")
	start := time.Now()
	if err := st.Set("a", []string{"example.com"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("Set stalled %v with no proxy", time.Since(start))
	}
}
