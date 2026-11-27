package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/audit"
)

func ev(at time.Time, actor, agent, action, result, detail string) audit.Event {
	return audit.Event{Time: at, Actor: actor, Agent: agent, Action: action, Result: result, Detail: detail}
}

func TestClassify(t *testing.T) {
	for want, e := range map[string]audit.Event{
		"agent":   {Actor: "agent", Action: "exec", Result: "allowed"},
		"blocked": {Actor: "agent", Action: "exec", Result: "denied"},
		"admin":   {Actor: "admin", Action: "checkpoint", Result: "allowed"},
		"network": {Actor: "egress", Action: "network", Result: "allowed"},
		"":        {Actor: "agent", Action: "rollback", Result: "approval_requested"},
	} {
		if got := classify(e); got != want {
			t.Errorf("%+v: got %q want %q", e, got, want)
		}
	}
	if classify(audit.Event{Actor: "egress", Action: "network", Result: "denied"}) != "blocked" {
		t.Error("a blocked proxy request counts as blocked")
	}
	if classify(audit.Event{Actor: "admin", Action: "approval_decision", Result: "rejected"}) != "blocked" {
		t.Error("a rejected approval counts as blocked")
	}
	if classify(audit.Event{Actor: "system", Action: "daemon_start", Result: "ok"}) != "admin" {
		t.Error("system events are admin activity")
	}
}

func TestBuildAuditBucketsWindowsGroupingAndLimits(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	window := 900 * time.Second // 30 buckets of 30 s
	start := now.Add(-window)
	evs := []audit.Event{
		ev(start.Add(-time.Second), "agent", "a", "exec", "allowed", "too old"), // outside the window
		ev(start, "agent", "a", "exec", "allowed", "first bucket"),
		ev(start.Add(31*time.Second), "agent", "a", "exec", "denied", "sudo x"),
		ev(start.Add(31*time.Second), "egress", "a", "network", "denied", "CONNECT evil.example:443 | not allowed"),
		ev(start.Add(35*time.Second), "egress", "a", "network", "denied", "GET evil.example:443 | not allowed"), // same host+reason: folds with the CONNECT above
		ev(now.Add(-time.Second), "egress", "a", "network", "allowed", "CONNECT example.com:443"),
		ev(now, "admin", "a", "checkpoint", "allowed", ""), // the newest instant lands in the last bucket
		ev(now.Add(time.Hour), "agent", "a", "exec", "allowed", "from the future (clock skew)"),
	}
	a, sec, tot := buildAudit(evs, now, window)
	if len(a.Times) != 30 || len(a.Agent) != 30 || a.StepSeconds != 30 {
		t.Fatalf("shape %d %d %d", len(a.Times), len(a.Agent), a.StepSeconds)
	}
	if a.Agent[0] != 1 || a.Blocked[1] != 3 || a.Network[29] != 1 || a.Admin[29] != 1 {
		t.Fatalf("buckets: agent0=%d blocked1=%d network29=%d admin29=%d", a.Agent[0], a.Blocked[1], a.Network[29], a.Admin[29])
	}
	sum := func(xs []int) (n int) {
		for _, x := range xs {
			n += x
		}
		return
	}
	if sum(a.Agent) != 1 || sum(a.Blocked) != 3 {
		t.Fatalf("events outside the window must not count: agent=%d blocked=%d", sum(a.Agent), sum(a.Blocked))
	}
	if tot != [3]int{3, 1, 1} {
		t.Fatalf("totals blocked/agent/network = %v", tot)
	}
	// notable events: the sudo denial, and ONE folded network block with Count 2
	var folded *SecurityEvent
	for i := range sec {
		if sec[i].Actor == "egress" {
			folded = &sec[i]
		}
	}
	if len(sec) != 2 || folded == nil || folded.Count != 2 {
		t.Fatalf("repeats must fold into one row with a count: %+v", sec)
	}

	// many distinct notable events: newest first, capped
	var many []audit.Event
	for i := 0; i < 40; i++ {
		many = append(many, ev(start.Add(time.Duration(i)*10*time.Second), "agent", "a", "exec", "denied", fmt.Sprintf("cmd %d", i)))
	}
	_, sec, _ = buildAudit(many, now, window)
	if len(sec) != securityRows || sec[0].Detail != "cmd 39" || !sec[0].Time.After(sec[1].Time) {
		t.Fatalf("%d rows, first %q", len(sec), sec[0].Detail)
	}
	// nothing at all is fine
	a, sec, tot = buildAudit(nil, now, window)
	if len(a.Times) != 30 || len(sec) != 0 || tot != [3]int{} {
		t.Fatalf("%+v %v %v", a, sec, tot)
	}
}
