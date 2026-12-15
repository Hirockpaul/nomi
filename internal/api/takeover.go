package api

import (
	"errors"
	"net/http"
	"sync"
	"unicode/utf8"

	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/takeover"
)

// TakeoverRequest is the body of POST /api/v1/agents/{name}/takeover.
type TakeoverRequest struct {
	Active bool `json:"active"`
}

func (s *Server) takeoverRegistry(w http.ResponseWriter) *takeover.Registry {
	if s.deps.Takeover == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "take-over is not enabled on this daemon"})
	}
	return s.deps.Takeover
}

// endTakeover gives a computer back to the agent (used when it is stopped,
// restarted or deleted). Nothing happens if no take-over is active.
func (s *Server) endTakeover(name, reason string) {
	if s.deps.Takeover != nil {
		defer s.lockTakeover(name)()
		_, _ = s.deps.Takeover.End(name, reason)
	}
}

// lockTakeover serialises a person's input with ending their take-over. Input
// holds it while it is applied and counted, and ending waits for that: so
// nothing the person typed lands after the agent has been given the computer
// back, and the summary counts everything that was typed.
func (s *Server) lockTakeover(name string) (unlock func()) {
	m, _ := s.takeLocks.LoadOrStore(name, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// takeoverStatus reports whether a person has control of the computer.
func (s *Server) takeoverStatus(w http.ResponseWriter, r *http.Request) {
	reg := s.takeoverRegistry(w)
	if reg == nil {
		return
	}
	writeJSON(w, http.StatusOK, reg.Info(r.PathValue("name")))
}

// takeoverSet takes control of a computer (active: true) or gives it back.
// While it is taken, the guard refuses every agent action for it. Starting
// and ending are audited; what is typed never is (only how many characters).
func (s *Server) takeoverSet(w http.ResponseWriter, r *http.Request) {
	reg := s.takeoverRegistry(w)
	if reg == nil {
		return
	}
	var req TakeoverRequest
	if !decode(w, r, &req) {
		return
	}
	name := r.PathValue("name")
	if !req.Active {
		unlock := s.lockTakeover(name)
		_, err := reg.End(name, "released")
		unlock()
		if err != nil && !errors.Is(err, takeover.ErrNotActive) {
			respond(w, 0, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, reg.Info(name))
		return
	}
	if err := s.agents.CheckRunning(r.Context(), name); err != nil {
		respond(w, 0, nil, err)
		return
	}
	if s.deps.Audit != nil { // fail closed: no unrecorded take-over
		if _, err := s.deps.Audit.Append(audit.Event{Actor: "admin", Agent: name, Action: "takeover", Result: "started"}); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "audit log write failed, refusing to continue"})
			return
		}
	}
	info, err := reg.Begin(name)
	if errors.Is(err, takeover.ErrActive) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	respond(w, http.StatusOK, info, err)
}

// input applies a person's keyboard and mouse events to the display. It is
// refused unless a take-over is active for the computer.
func (s *Server) input(w http.ResponseWriter, r *http.Request) {
	reg := s.takeoverRegistry(w)
	if reg == nil {
		return
	}
	name := r.PathValue("name")
	var req guest.InputRequest
	if !decode(w, r, &req) {
		return
	}
	defer s.lockTakeover(name)()
	if !reg.Active(name) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": takeover.ErrNotActive.Error()})
		return
	}
	resp, err := s.agents.Input(r.Context(), name, req)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	chars := 0
	for i, e := range req.Events {
		if i < resp.Done && e.Type == guest.InputText {
			chars += utf8.RuneCountInString(e.Text)
		}
	}
	_ = reg.Touch(name, resp.Done, chars)
	writeJSON(w, http.StatusOK, resp)
}
