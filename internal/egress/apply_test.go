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

// Open-internet mode lets any host through the proxy, but only on the allowed
// ports, and never to private, loopback, link-local or metadata addresses.
func TestOpenModeAllowsAnyHostButNotPrivateRanges(t *testing.T) {
	p := New(filepath.Join(t.TempDir(), "rules.json"), io.Discard)
	p.rules = Rules{Agents: map[string]AgentRules{
		"open":   {Port: 3200, Open: true},
		"closed": {Port: 3201, Allow: []string{"example.com"}},
	}}
	if ok, _ := p.decide("open", "anything.example.org", 443); !ok {
		t.Error("open mode must allow any host on an allowed port")
	}
	if ok, _ := p.decide("open", "anything.example.org", 22); ok {
		t.Error("open mode must still enforce ports (default 80 and 443)")
	}
	if ok, _ := p.decide("closed", "anything.example.org", 443); ok {
		t.Error("an allowlist agent must not be affected by another agent being open")
	}
	for _, addr := range []string{"169.254.169.254:80", "127.0.0.1:443", "10.1.2.3:443", "192.168.0.10:80", "[::1]:443", "[fd00::1]:443"} {
		if _, err := p.dialAddr(context.Background(), addr); err == nil || !strings.Contains(err.Error(), "blocked") {
			t.Errorf("%s must stay blocked in open mode, got %v", addr, err)
		}
	}
}
