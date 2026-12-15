// Package takeover tracks which computers a human has taken control of.
//
// While a take-over is active the agent is paused: the guard refuses every
// agent action for that computer (so the agent cannot watch or race the person
// typing, for example a password). A take-over ends when the person gives
// control back, after a period without input, or after a maximum time.
package takeover

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// DefaultIdle ends a take-over after this long without any input.
	DefaultIdle = 5 * time.Minute
	// DefaultMax ends a take-over this long after it started, however active.
	DefaultMax = 30 * time.Minute
)

var (
	// ErrActive is returned by Begin when the computer is already taken over.
	ErrActive = errors.New("a take-over is already active for this computer")
	// ErrNotActive is returned when no take-over is active.
	ErrNotActive = errors.New("no take-over is active for this computer: start one first")
)

// Summary describes a finished take-over. It never contains what was typed.
type Summary struct {
	Agent    string
	Started  time.Time
	Ended    time.Time
	Inputs   int    // input events applied
	Chars    int    // characters typed (the count only)
	Reason   string // "released", "idle", "limit" or "stopped"
	Duration time.Duration
}

func (s Summary) String() string {
	return fmt.Sprintf("%s after %s (%d inputs, %d characters typed)", s.Reason, s.Duration.Round(time.Second), s.Inputs, s.Chars)
}

// Info is the state of an active take-over.
type Info struct {
	Active    bool       `json:"active"`
	Since     *time.Time `json:"since,omitempty"`
	IdleLeft  int        `json:"idle_seconds_left,omitempty"`
	LimitLeft int        `json:"limit_seconds_left,omitempty"`
}

type session struct {
	started, last time.Time
	inputs, chars int
}

// Registry is safe for concurrent use.
type Registry struct {
	mu   sync.Mutex
	now  func() time.Time
	idle time.Duration
	max  time.Duration
	live map[string]*session
	// OnEnd, if set, is called (without the lock held) whenever a take-over ends.
	OnEnd func(Summary)
}

// New returns a Registry with the default limits.
func New() *Registry {
	return &Registry{now: time.Now, idle: DefaultIdle, max: DefaultMax, live: map[string]*session{}}
}

// Begin starts a take-over of agent.
func (r *Registry) Begin(agent string) (Info, error) {
	ended := r.expire()
	r.report(ended)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.live[agent]; ok {
		return Info{}, ErrActive
	}
	now := r.now()
	r.live[agent] = &session{started: now, last: now}
	return r.infoLocked(agent), nil
}

// Active reports whether agent is currently taken over (expiring old sessions first).
func (r *Registry) Active(agent string) bool {
	r.report(r.expire())
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.live[agent]
	return ok
}

// Info returns the state of agent's take-over.
func (r *Registry) Info(agent string) Info {
	r.report(r.expire())
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.infoLocked(agent)
}

func (r *Registry) infoLocked(agent string) Info {
	s, ok := r.live[agent]
	if !ok {
		return Info{}
	}
	now := r.now()
	started := s.started
	return Info{
		Active:    true,
		Since:     &started,
		IdleLeft:  max(0, int((r.idle - now.Sub(s.last)).Seconds())),
		LimitLeft: max(0, int((r.max - now.Sub(s.started)).Seconds())),
	}
}

// Touch records input (events applied, characters typed) and keeps the take-over alive.
func (r *Registry) Touch(agent string, inputs, chars int) error {
	r.report(r.expire())
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.live[agent]
	if !ok {
		return ErrNotActive
	}
	s.last = r.now()
	s.inputs += inputs
	s.chars += chars
	return nil
}

// End gives control back to the agent. reason is recorded in the summary.
func (r *Registry) End(agent, reason string) (Summary, error) {
	r.report(r.expire())
	r.mu.Lock()
	s, ok := r.live[agent]
	if !ok {
		r.mu.Unlock()
		return Summary{}, ErrNotActive
	}
	delete(r.live, agent)
	sum := r.summary(agent, s, reason, r.now())
	r.mu.Unlock()
	r.callOnEnd(sum)
	return sum, nil
}

// Expire ends every take-over that has been idle or open too long and reports each.
// The daemon calls it every few seconds.
func (r *Registry) Expire() { r.report(r.expire()) }

func (r *Registry) expire() []Summary {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Summary
	now := r.now()
	for agent, s := range r.live {
		switch {
		case now.Sub(s.started) >= r.max:
			out = append(out, r.summary(agent, s, "limit", s.started.Add(r.max)))
		case now.Sub(s.last) >= r.idle:
			out = append(out, r.summary(agent, s, "idle", s.last.Add(r.idle)))
		default:
			continue
		}
		delete(r.live, agent)
	}
	return out
}

func (r *Registry) summary(agent string, s *session, reason string, end time.Time) Summary {
	return Summary{Agent: agent, Started: s.started, Ended: end, Inputs: s.inputs, Chars: s.chars, Reason: reason, Duration: end.Sub(s.started)}
}

func (r *Registry) report(ended []Summary) {
	for _, s := range ended {
		r.callOnEnd(s)
	}
}

func (r *Registry) callOnEnd(s Summary) {
	if r.OnEnd != nil {
		r.OnEnd(s)
	}
}
