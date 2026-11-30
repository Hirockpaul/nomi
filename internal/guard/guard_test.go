package guard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/approval"
	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/policy"
)

func newGuard(t *testing.T) (*Guard, string) {
	dir := t.TempDir()
	al, err := audit.Open(filepath.Join(dir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { al.Close() })
	return &Guard{
		Policies:        policy.Store{Dir: filepath.Join(dir, "policies")},
		Audit:           al,
		Approvals:       approval.NewManager(),
		ApprovalTimeout: 2 * time.Second,
	}, al.Path()
}

func events(t *testing.T, path string) []audit.Event {
	evs, err := audit.Read(path, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func TestAgentAllowDenyAudited(t *testing.T) {
	g, path := newGuard(t)
	ctx := context.Background()
	if err := g.Authorize(ctx, Agent, "a", "exec", "ls"); err != nil {
		t.Fatal(err)
	}
	err := g.Authorize(ctx, Agent, "a", "exec", "sudo rm -rf /")
	var de *DeniedError
	if !errors.As(err, &de) || !strings.Contains(de.Reason, "exec.deny") {
		t.Fatalf("got %v", err)
	}
	evs := events(t, path)
	if len(evs) != 2 || evs[0].Result != "allowed" || evs[1].Result != "denied" {
		t.Fatalf("%+v", evs)
	}
	if _, _, err := audit.Verify(path); err != nil {
		t.Fatal(err)
	}
}

func TestAdminIsAuditedButNotRestricted(t *testing.T) {
	g, path := newGuard(t)
	g.Policies.Set("a", []byte("actions: [screenshot]\n"))
	if err := g.Authorize(context.Background(), Admin, "a", "exec", "sudo whatever"); err != nil {
		t.Fatal(err)
	}
	if evs := events(t, path); len(evs) != 1 || evs[0].Actor != "admin" {
		t.Fatalf("%+v", evs)
	}
}

func TestApprovalFlow(t *testing.T) {
	g, path := newGuard(t)
	run := func(approve bool) error {
		done := make(chan error, 1)
		go func() { done <- g.Authorize(context.Background(), Agent, "a", "exec", "rm -rf /tmp/x") }()
		deadline := time.Now().Add(time.Second)
		for len(g.Approvals.List()) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("approval never requested")
			}
			time.Sleep(5 * time.Millisecond)
		}
		p := g.Approvals.List()[0]
		if p.Action != "exec" || p.Agent != "a" || !strings.Contains(p.Summary, "rm -rf") {
			t.Fatalf("%+v", p)
		}
		g.Approvals.Decide(p.ID, approve)
		return <-done
	}
	if err := run(true); err != nil {
		t.Fatalf("approved action refused: %v", err)
	}
	if err := run(false); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("rejected action must be denied, got %v", err)
	}
	var results []string
	for _, e := range events(t, path) {
		results = append(results, e.Result)
	}
	if got := strings.Join(results, ","); got != "approval_requested,approved,approval_requested,rejected" {
		t.Fatalf("audit trail: %s", got)
	}
}

func TestApprovalTimeoutDenies(t *testing.T) {
	g, _ := newGuard(t)
	g.ApprovalTimeout = 50 * time.Millisecond
	err := g.Authorize(context.Background(), Agent, "a", "rollback", "good")
	if err == nil || !strings.Contains(err.Error(), "no human approved") {
		t.Fatalf("got %v", err)
	}
}

func TestFailsClosed(t *testing.T) {
	g, _ := newGuard(t)
	// invalid policy file on disk
	g.Policies.Set("a", []byte("actions: [exec]\n"))
	if err := writeBad(g, "a"); err != nil {
		t.Fatal(err)
	}
	if err := g.Authorize(context.Background(), Agent, "a", "exec", "ls"); err == nil {
		t.Fatal("must refuse when the policy cannot be loaded")
	}
	// audit log closed: even an allowed action is refused
	g2, _ := newGuard(t)
	g2.Audit.Close()
	if err := g2.Authorize(context.Background(), Agent, "a", "exec", "ls"); err == nil {
		t.Fatal("must refuse when the audit log cannot be written")
	}
}

func TestSecretsRedactedInAudit(t *testing.T) {
	g, path := newGuard(t)
	g.Authorize(context.Background(), Agent, "a", "exec", "curl -H 'Authorization: Bearer topsecret123' x")
	evs := events(t, path)
	if strings.Contains(evs[0].Detail, "topsecret123") {
		t.Fatalf("secret leaked into audit log: %s", evs[0].Detail)
	}
}

func TestAdminObservationIsNotAudited(t *testing.T) {
	g, path := newGuard(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		g.Authorize(ctx, Admin, "a", "screenshot", "")
		g.Authorize(ctx, Admin, "a", "list_checkpoints", "")
	}
	if evs := events(t, path); len(evs) != 0 {
		t.Fatalf("polling must not flood the audit log: %d events", len(evs))
	}
	g.Authorize(ctx, Admin, "a", "exec", "ls")     // real admin actions are still recorded
	g.Authorize(ctx, Agent, "a", "screenshot", "") // and so are the agent's screenshots
	if evs := events(t, path); len(evs) != 2 {
		t.Fatalf("got %d events", len(evs))
	}
}

// The person approving "type into a field" must see what will be typed, and the
// audit log must record how much was typed, never the text itself.
func TestApprovalShowsTypedTextButAuditDoesNot(t *testing.T) {
	g, path := newGuard(t)
	if _, err := g.Policies.Set("a", []byte("actions: [browser_type]\napproval_required: [browser_type]\n")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- g.AuthorizeShown(context.Background(), Agent, "a", "browser_type", "input[name=pw]",
			Display{Approval: `type into input[name=pw]: "hunter2-secret"`, Audit: "input[name=pw] | 14 characters typed (text not recorded)"})
	}()
	deadline := time.Now().Add(time.Second)
	for len(g.Approvals.List()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("approval never requested")
		}
		time.Sleep(5 * time.Millisecond)
	}
	p := g.Approvals.List()[0]
	if !strings.Contains(p.Summary, "hunter2-secret") {
		t.Fatalf("the approval must show the text to be typed, got %q", p.Summary)
	}
	g.Approvals.Decide(p.ID, true)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hunter2-secret") {
		t.Fatal("typed text leaked into the audit log")
	}
	if !strings.Contains(string(raw), "14 characters typed") {
		t.Fatalf("audit should record how much was typed: %s", raw)
	}
}
