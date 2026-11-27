// Package guard is the single choke point every agent operation passes
// through in the daemon: policy check, optional human approval, audit.
package guard

import (
	"context"
	"fmt"
	"time"

	"github.com/Hirockpaul/nomi/internal/approval"
	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/policy"
)

// Actor says who is making a request.
type Actor string

const (
	// Admin is the human using the CLI. Admin actions are audited but not
	// restricted by agent policy.
	Admin Actor = "admin"
	// Agent is an AI agent acting through the MCP server. Subject to policy.
	Agent Actor = "agent"
)

// DeniedError is returned when an operation is refused.
type DeniedError struct{ Reason string }

func (e *DeniedError) Error() string { return "denied: " + e.Reason }

// Guard enforces policy for agent actions.
type Guard struct {
	Policies  policy.Store
	Audit     *audit.Log
	Approvals *approval.Manager
	// ApprovalTimeout is how long an approval request waits for a human.
	ApprovalTimeout time.Duration
}

func (g *Guard) record(e audit.Event) error {
	if _, err := g.Audit.Append(e); err != nil {
		return fmt.Errorf("audit log write failed, refusing to continue: %w", err)
	}
	return nil
}

// Authorize checks and audits one operation. It fails closed: if the policy
// cannot be loaded or the audit log cannot be written, the operation is refused.
func (g *Guard) Authorize(ctx context.Context, actor Actor, agent, action, arg string) error {
	ev := audit.Event{Actor: string(actor), Agent: agent, Action: action, Detail: arg}
	if actor != Agent {
		// A human watching (the dashboard polls these every couple of seconds)
		// is not an event worth recording; everything else the admin does is.
		if actor == Admin && (action == "screenshot" || action == "list_checkpoints") {
			return nil
		}
		ev.Result = "allowed"
		return g.record(ev)
	}
	pol, err := g.Policies.Load(agent)
	if err != nil {
		ev.Result, ev.Detail = "denied", "policy could not be loaded: "+err.Error()
		_ = g.record(ev)
		return &DeniedError{"the agent's policy is invalid; fix it with `nomi policy set`"}
	}
	d := pol.Evaluate(action, arg)
	switch d.Verdict {
	case policy.Allow:
		ev.Result = "allowed"
		return g.record(ev)
	case policy.Deny:
		ev.Result = "denied"
		ev.Detail = arg + " | " + d.Reason
		if err := g.record(ev); err != nil {
			return err
		}
		return &DeniedError{d.Reason}
	}

	// Approval required.
	id, wait := g.Approvals.Open(agent, action, audit.Redact(arg), d.Reason, g.ApprovalTimeout)
	ev.Result, ev.Approval = "approval_requested", id
	if err := g.record(ev); err != nil {
		g.Approvals.Decide(id, false)
		return err
	}
	outcome := wait(ctx)
	ev.Result = string(outcome)
	if err := g.record(ev); err != nil {
		return err
	}
	if outcome == approval.Approved {
		return nil
	}
	switch outcome {
	case approval.Rejected:
		return &DeniedError{"a human rejected this action"}
	case approval.TimedOut:
		return &DeniedError{fmt.Sprintf("no human approved within %s", g.ApprovalTimeout)}
	}
	return &DeniedError{"request canceled while waiting for approval"}
}
