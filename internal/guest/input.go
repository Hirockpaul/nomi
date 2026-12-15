package guest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits on human input sent to the display (take-over mode).
const (
	MaxInputEvents = 64
	MaxInputText   = 512 // characters in one text event
	MaxInputCoord  = 16383
	MaxScrollSteps = 20
)

// Input event types.
const (
	InputMove   = "move"   // move the pointer to x,y
	InputDown   = "down"   // move to x,y, press a button
	InputUp     = "up"     // move to x,y, release a button
	InputClick  = "click"  // move to x,y, press and release a button
	InputScroll = "scroll" // move to x,y, scroll steps (positive down, negative up)
	InputText   = "text"   // type characters
	InputKey    = "key"    // press a named key, optionally with ctrl/shift/alt
)

// InputEvent is one thing a person does at the keyboard or mouse.
type InputEvent struct {
	Type   string `json:"type"`
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	Button int    `json:"button,omitempty"` // 1 left (default), 2 middle, 3 right
	Steps  int    `json:"steps,omitempty"`
	Text   string `json:"text,omitempty"`
	Key    string `json:"key,omitempty"`
}

// InputRequest is a batch of events, applied in order.
type InputRequest struct {
	Events []InputEvent `json:"events"`
}

// InputResponse says how many events were applied.
type InputResponse struct {
	Done int `json:"done"`
}

var namedKeys = map[string]bool{
	"Return": true, "Tab": true, "BackSpace": true, "Delete": true, "Escape": true,
	"space": true, "Left": true, "Right": true, "Up": true, "Down": true,
	"Home": true, "End": true, "Page_Up": true, "Page_Down": true,
	"F1": true, "F2": true, "F3": true, "F4": true, "F5": true, "F6": true,
	"F7": true, "F8": true, "F9": true, "F10": true, "F11": true, "F12": true,
}

var inputModifiers = map[string]bool{"ctrl": true, "shift": true, "alt": true}

var singleKeyRe = regexp.MustCompile(`^[A-Za-z0-9]$`)

// validKey accepts "Return", "a", "ctrl+a", "ctrl+shift+Left"... : only the
// modifiers ctrl, shift and alt (never super), then one key from a fixed list
// or a single letter or digit.
func validKey(k string) bool {
	parts := strings.Split(k, "+")
	for _, m := range parts[:len(parts)-1] {
		if !inputModifiers[m] {
			return false
		}
	}
	last := parts[len(parts)-1]
	return namedKeys[last] || singleKeyRe.MatchString(last)
}

// ValidateInput checks a request before anything is sent to the display. The
// daemon and the guest both call it. It never includes typed text in errors.
func ValidateInput(req InputRequest) error {
	if len(req.Events) == 0 || len(req.Events) > MaxInputEvents {
		return fmt.Errorf("events must contain 1..%d items", MaxInputEvents)
	}
	for i, e := range req.Events {
		bad := func(msg string) error { return fmt.Errorf("event %d: %s", i, msg) }
		switch e.Type {
		case InputMove, InputDown, InputUp, InputClick, InputScroll:
			if e.X < 0 || e.X > MaxInputCoord || e.Y < 0 || e.Y > MaxInputCoord {
				return bad(fmt.Sprintf("x and y must be 0..%d", MaxInputCoord))
			}
			if e.Button < 0 || e.Button > 3 {
				return bad("button must be 1 (left), 2 (middle) or 3 (right)")
			}
			if e.Type == InputScroll && (e.Steps == 0 || e.Steps > MaxScrollSteps || e.Steps < -MaxScrollSteps) {
				return bad(fmt.Sprintf("steps must be -%d..%d and not 0", MaxScrollSteps, MaxScrollSteps))
			}
		case InputText:
			if e.Text == "" || !utf8.ValidString(e.Text) || utf8.RuneCountInString(e.Text) > MaxInputText {
				return bad(fmt.Sprintf("text must be valid UTF-8 of 1..%d characters", MaxInputText))
			}
			for _, r := range e.Text {
				if unicode.IsControl(r) {
					return bad("text must not contain control characters (use a key event for Return or Tab)")
				}
			}
		case InputKey:
			if !validKey(e.Key) {
				return bad("key is not an allowed key")
			}
		default:
			return bad("unknown event type")
		}
	}
	return nil
}

// xdotoolArgs is the xdotool command line for one validated event.
func xdotoolArgs(e InputEvent) []string {
	btn := strconv.Itoa(max(e.Button, 1))
	at := []string{"mousemove", strconv.Itoa(e.X), strconv.Itoa(e.Y)}
	switch e.Type {
	case InputMove:
		return at
	case InputDown:
		return append(at, "mousedown", btn)
	case InputUp:
		return append(at, "mouseup", btn)
	case InputClick:
		return append(at, "click", btn)
	case InputScroll:
		wheel, n := "5", e.Steps // button 5 scrolls down
		if e.Steps < 0 {
			wheel, n = "4", -e.Steps
		}
		return append(at, "click", "--repeat", strconv.Itoa(n), wheel)
	case InputText:
		return []string{"type", "--clearmodifiers", "--delay", "12", "--", e.Text}
	default: // InputKey
		return []string{"key", "--clearmodifiers", e.Key}
	}
}

// input applies human keyboard and mouse events to the display. It is only
// reachable from the host (which requires an active take-over); typed text is
// never logged and never returned.
func (s *Server) input(w http.ResponseWriter, r *http.Request) {
	var req InputRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	if err := ValidateInput(req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	bin := s.xdotool
	if bin == "" {
		bin = "xdotool"
	}
	done := 0
	for _, e := range req.Events {
		timeout := 5*time.Second + time.Duration(utf8.RuneCountInString(e.Text))*25*time.Millisecond
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		cmd := exec.CommandContext(ctx, bin, xdotoolArgs(e)...)
		cmd.Env = s.env()
		err := cmd.Run()
		cancel()
		if err != nil {
			// The reason is deliberately generic: a tool's own message could echo typed text.
			writeErr(w, 500, fmt.Sprintf("input failed after %d of %d events", done, len(req.Events)))
			return
		}
		done++
	}
	writeJSON(w, 200, InputResponse{Done: done})
}
