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
	// Takeover, when set, pauses the agent: while a person has taken control
	// of a computer, every agent action for it is refused.
	Takeover interface{ Active(agent string) bool }
}

func (g *Guard) record(e audit.Event) error {
	if _, err := g.Audit.Append(e); err != nil {
		return fmt.Errorf("audit log write failed, refusing to continue: %w", err)
	}
	return nil
}

// Display says what a human and the audit log see for an operation when that
// differs from the argument the policy is matched against. For example, typing
// into a page is matched on its selector, but the person approving it must see
// the text, and the audit log must not store it.
type Display struct {
	Approval string // shown to the person asked to approve (empty: the redacted arg)
	Audit    string // written to the audit log (empty: the arg)
}

// Authorize checks and audits one operation. It fails closed: if the policy
// cannot be loaded or the audit log cannot be written, the operation is refused.
func (g *Guard) Authorize(ctx context.Context, actor Actor, agent, action, arg string) error {
	return g.AuthorizeShown(ctx, actor, agent, action, arg, Display{})
}

// AuthorizeShown is Authorize with separate text for the approval prompt and the audit log.
func (g *Guard) AuthorizeShown(ctx context.Context, actor Actor, agent, action, arg string, show Display) error {
	auditArg := arg
	if show.Audit != "" {
		auditArg = show.Audit
	}
	ev := audit.Event{Actor: string(actor), Agent: agent, Action: action, Detail: auditArg}
	if actor != Agent {
		// A human watching (the dashboard polls these every couple of seconds)
		// is not an event worth recording; everything else the admin does is.
		if actor == Admin && (action == "screenshot" || action == "list_checkpoints") {
			return nil
		}
		ev.Result = "allowed"
		return g.record(ev)
	}
	if g.Takeover != nil && g.Takeover.Active(agent) {
		ev.Result = "denied"
		ev.Detail = auditArg + " | a person has taken control of this computer"
		if err := g.record(ev); err != nil {
			return err
		}
		return &DeniedError{"a person has taken control of this computer; the agent is paused until they give it back"}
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
		ev.Detail = auditArg + " | " + d.Reason
		if err := g.record(ev); err != nil {
			return err
		}
		return &DeniedError{d.Reason}
	}

	// Approval required.
	summary := audit.Redact(arg)
	if show.Approval != "" {
		summary = show.Approval // the human decides on what will really happen: not redacted, but truncated by the caller
	}
	id, wait := g.Approvals.Open(agent, action, summary, d.Reason, g.ApprovalTimeout)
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
