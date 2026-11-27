package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/guest"
)

// MaxTerminalsPerAgent bounds concurrent interactive terminals the daemon
// allows for one agent (the guest enforces its own, larger, limit too).
const MaxTerminalsPerAgent = 4

// TerminalControl is a text message on the terminal WebSocket. Terminal bytes
// travel as binary messages; control travels as JSON text.
type TerminalControl struct {
	Type string `json:"type"`           // client -> server: "resize"; server -> client: "exit"
	Cols int    `json:"cols,omitempty"` // resize
	Rows int    `json:"rows,omitempty"` // resize
	Code int    `json:"code,omitempty"` // exit
}

type termCounter struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *termCounter) acquire(agent string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == nil {
		c.n = map[string]int{}
	}
	if c.n[agent] >= MaxTerminalsPerAgent {
		return false
	}
	c.n[agent]++
	return true
}

func (c *termCounter) release(agent string) {
	c.mu.Lock()
	c.n[agent]--
	c.mu.Unlock()
}

func queryInt(r *http.Request, key string, def int) (int, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s must be a number", key)
	}
	return n, nil
}

// terminal serves an interactive shell over a WebSocket (admin only: this is
// shell access into the agent's computer). Everything that can fail is
// checked BEFORE the upgrade, so errors come back as ordinary HTTP responses.
// The session is audited (opened/closed with its duration); keystrokes and
// output are never recorded.
func (s *Server) terminal(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := url.ParseQuery(r.URL.RawQuery); err != nil { // malformed input is refused, not silently dropped
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "malformed query string"})
		return
	}
	cols, err := queryInt(r, "cols", 80)
	if err == nil {
		var rows int
		if rows, err = queryInt(r, "rows", 24); err == nil {
			s.serveTerminal(w, r, name, cols, rows)
			return
		}
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

func (s *Server) serveTerminal(w http.ResponseWriter, r *http.Request, name string, cols, rows int) {
	if !s.terms.acquire(name) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": fmt.Sprintf("at most %d terminals may be open for one agent", MaxTerminalsPerAgent)})
		return
	}
	defer s.terms.release(name)

	stream, err := s.agents.OpenTerminal(r.Context(), name, cols, rows, r.URL.Query().Get("term"))
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	defer stream.Close()

	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has already replied
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)

	start := time.Now()
	s.auditTerminal(name, "opened", "")
	defer func() { s.auditTerminal(name, "closed", fmt.Sprintf("after %s", time.Since(start).Round(time.Second))) }()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	done := make(chan struct{}, 2)

	// guest -> user
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			typ, p, err := guest.ReadFrame(stream)
			if err != nil {
				return
			}
			switch typ {
			case guest.FrameData:
				if c.Write(ctx, websocket.MessageBinary, p) != nil {
					return
				}
			case guest.FrameExit:
				code, _ := guest.ParseExit(p)
				b, _ := json.Marshal(TerminalControl{Type: "exit", Code: int(code)})
				_ = c.Write(ctx, websocket.MessageText, b)
				return
			}
		}
	}()

	// user -> guest
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			mt, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			switch mt {
			case websocket.MessageBinary:
				for len(data) > 0 {
					n := len(data)
					if n > guest.MaxFramePayload {
						n = guest.MaxFramePayload
					}
					if guest.WriteFrame(stream, guest.FrameData, data[:n]) != nil {
						return
					}
					data = data[n:]
				}
			case websocket.MessageText:
				var ctl TerminalControl
				if json.Unmarshal(data, &ctl) == nil && ctl.Type == "resize" &&
					ctl.Cols > 0 && ctl.Rows > 0 && ctl.Cols <= 1000 && ctl.Rows <= 1000 {
					_ = guest.WriteFrame(stream, guest.FrameResize, guest.ResizePayload(uint16(ctl.Cols), uint16(ctl.Rows)))
				}
			}
		}
	}()

	<-done // either side ended
	cancel()
	_ = stream.Close()
	_ = c.Close(websocket.StatusNormalClosure, "")
}

func (s *Server) auditTerminal(agent, result, detail string) {
	if s.deps.Audit == nil {
		return
	}
	_, _ = s.deps.Audit.Append(audit.Event{Actor: "admin", Agent: agent, Action: "terminal", Result: result, Detail: detail})
}

var _ io.Closer = (io.ReadWriteCloser)(nil)
