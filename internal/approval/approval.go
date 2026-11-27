// Package approval holds pending human approvals. A request blocks the
// caller (an agent's tool call) until a human approves or denies it, the
// timeout passes, or the caller goes away.
package approval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"sync"
	"time"
)

var (
	ErrNotFound = errors.New("approval not found (it may have timed out or already been decided)")
)

// Outcome is how a request ended.
type Outcome string

const (
	Approved Outcome = "approved"
	Rejected Outcome = "rejected"
	TimedOut Outcome = "timeout"
	Canceled Outcome = "canceled"
)

// Pending is a request awaiting a decision.
type Pending struct {
	ID          string    `json:"id"`
	Agent       string    `json:"agent"`
	Action      string    `json:"action"`
	Summary     string    `json:"summary"`
	Reason      string    `json:"reason"`
	RequestedAt time.Time `json:"requested_at"`
	ExpiresAt   time.Time `json:"expires_at"`

	ch chan bool
}

// Manager tracks pending approvals in memory (they do not survive a daemon restart).
type Manager struct {
	mu      sync.Mutex
	pending map[string]*Pending
}

// NewManager returns an empty Manager.
func NewManager() *Manager { return &Manager{pending: map[string]*Pending{}} }

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Open registers a request and returns its id plus a wait function. onOpen
// lets the caller audit the request before anyone can decide it.
func (m *Manager) Open(agent, action, summary, reason string, timeout time.Duration) (id string, wait func(ctx context.Context) Outcome) {
	p := &Pending{ID: newID(), Agent: agent, Action: action, Summary: summary, Reason: reason,
		RequestedAt: time.Now().UTC(), ch: make(chan bool, 1)}
	p.ExpiresAt = p.RequestedAt.Add(timeout)
	m.mu.Lock()
	m.pending[p.ID] = p
	m.mu.Unlock()
	return p.ID, func(ctx context.Context) Outcome {
		defer m.remove(p.ID)
		t := time.NewTimer(timeout)
		defer t.Stop()
		select {
		case ok := <-p.ch:
			if ok {
				return Approved
			}
			return Rejected
		case <-t.C:
			return TimedOut
		case <-ctx.Done():
			return Canceled
		}
	}
}

func (m *Manager) remove(id string) {
	m.mu.Lock()
	delete(m.pending, id)
	m.mu.Unlock()
}

// Decide approves or rejects a pending request.
func (m *Manager) Decide(id string, approve bool) (Pending, error) {
	m.mu.Lock()
	p, ok := m.pending[id]
	if ok {
		delete(m.pending, id) // a request can be decided once
	}
	m.mu.Unlock()
	if !ok {
		return Pending{}, ErrNotFound
	}
	p.ch <- approve // buffered; waiter may already be gone, which is fine
	return *p, nil
}

// List returns pending requests, oldest first.
func (m *Manager) List() []Pending {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Pending, 0, len(m.pending))
	for _, p := range m.pending {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RequestedAt.Before(out[j].RequestedAt) })
	return out
}
