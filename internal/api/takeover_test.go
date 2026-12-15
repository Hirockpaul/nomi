package api_test

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/guest"
)

func takeAction(e *env, active bool, actor string) int {
	return e.do("POST", "/api/v1/agents/a/takeover", actor, map[string]bool{"active": active}).Code
}

func sendInput(e *env, actor string, events ...guest.InputEvent) int {
	return e.do("POST", "/api/v1/agents/a/input", actor, guest.InputRequest{Events: events}).Code
}

func (e *env) inputCalls() int {
	e.rt.mu.Lock()
	defer e.rt.mu.Unlock()
	return len(e.rt.inputs)
}

func TestInputIsRefusedUntilAPersonTakesOver(t *testing.T) {
	e := newEnv(t)
	if code := sendInput(e, "", guest.InputEvent{Type: guest.InputClick, X: 1, Y: 1}); code != http.StatusConflict {
		t.Fatalf("input without a take-over must be 409, got %d", code)
	}
	if e.inputCalls() != 0 {
		t.Fatal("nothing may reach the guest without a take-over")
	}
}

func TestTakeoverPausesTheAgentAndRecordsOnlyCounts(t *testing.T) {
	e := newEnv(t)
	run := func(actor string) int {
		return e.do("POST", "/api/v1/agents/a/exec", actor, map[string]any{"argv": []string{"ls"}}).Code
	}
	if run("agent") != 200 {
		t.Fatal("the agent works before a take-over")
	}
	if takeAction(e, true, "") != 200 {
		t.Fatal("take-over must start")
	}
	// the agent is paused: every kind of action, including looking at the screen
	if run("agent") != 403 {
		t.Fatal("exec must be refused during a take-over")
	}
	for _, path := range []string{"/api/v1/agents/a/screenshot", "/api/v1/agents/a/files/list", "/api/v1/agents/a/browser"} {
		if code := e.do("POST", path, "agent", map[string]any{"path": ".", "action": "text"}).Code; code != 403 {
			t.Errorf("%s must be refused for the agent during a take-over, got %d", path, code)
		}
	}
	// the person at the keyboard (admin) is not restricted
	if run("") != 200 {
		t.Fatal("the administrator must still be able to act")
	}
	const secret = "correct-horse-battery"
	if code := sendInput(e, "",
		guest.InputEvent{Type: guest.InputClick, X: 10, Y: 20},
		guest.InputEvent{Type: guest.InputText, Text: secret},
		guest.InputEvent{Type: guest.InputKey, Key: "Return"}); code != 200 {
		t.Fatalf("input during a take-over: %d", code)
	}
	if e.inputCalls() != 1 {
		t.Fatalf("guest input calls = %d", e.inputCalls())
	}
	if takeAction(e, false, "") != 200 {
		t.Fatal("giving control back must work")
	}
	if run("agent") != 200 {
		t.Fatal("the agent must work again after control is given back")
	}
	if code := sendInput(e, "", guest.InputEvent{Type: guest.InputMove}); code != http.StatusConflict {
		t.Fatalf("input after giving control back must be refused, got %d", code)
	}

	raw, _ := os.ReadFile(e.path)
	if strings.Contains(string(raw), secret) {
		t.Fatal("typed text must never be written to the audit log")
	}
	evs, _ := audit.Read(e.path, "", 0)
	var started, ended, deniedExec int
	var endDetail string
	for _, ev := range evs {
		switch {
		case ev.Action == "takeover" && ev.Result == "started" && ev.Actor == "admin":
			started++
		case ev.Action == "takeover" && ev.Result == "ended":
			ended++
			endDetail = ev.Detail
		case ev.Actor == "agent" && ev.Action == "exec" && ev.Result == "denied":
			deniedExec++
		}
	}
	if started != 1 || ended != 1 || deniedExec != 1 {
		t.Fatalf("audit: started=%d ended=%d denied exec=%d", started, ended, deniedExec)
	}
	if !strings.Contains(endDetail, "released") || !strings.Contains(endDetail, "3 inputs") || !strings.Contains(endDetail, "21 characters") {
		t.Fatalf("the end record must carry counts and the reason: %q", endDetail)
	}
}

func TestAnAgentCannotTakeOverOrDriveTheDisplay(t *testing.T) {
	e := newEnv(t)
	if takeAction(e, true, "agent") != 403 {
		t.Fatal("an agent must not start a take-over")
	}
	if takeAction(e, true, "") != 200 {
		t.Fatal("setup")
	}
	if code := sendInput(e, "agent", guest.InputEvent{Type: guest.InputClick, X: 1, Y: 1}); code != 403 {
		t.Fatalf("an agent must not send input even during a take-over, got %d", code)
	}
	if takeAction(e, false, "agent") != 403 {
		t.Fatal("an agent must not end a take-over")
	}
	if e.inputCalls() != 0 {
		t.Fatal("no agent input may reach the guest")
	}
}

func TestInvalidInputNeverReachesTheGuest(t *testing.T) {
	e := newEnv(t)
	takeAction(e, true, "")
	for name, ev := range map[string]guest.InputEvent{
		"super key":     {Type: guest.InputKey, Key: "super+l"},
		"control chars": {Type: guest.InputText, Text: "a\nb"},
		"huge coord":    {Type: guest.InputClick, X: 1 << 20},
		"unknown":       {Type: "exec"},
	} {
		if code := sendInput(e, "", ev); code != 400 {
			t.Errorf("%s: want 400, got %d", name, code)
		}
	}
	if e.inputCalls() != 0 {
		t.Fatal("invalid input must be stopped before the guest")
	}
}

func TestOnlyOneTakeoverAtATimeAndOnlyOnARunningComputer(t *testing.T) {
	e := newEnv(t)
	if takeAction(e, true, "") != 200 {
		t.Fatal("first take-over")
	}
	if takeAction(e, true, "") != http.StatusConflict {
		t.Fatal("a second take-over of the same computer must be refused")
	}
	info := e.do("GET", "/api/v1/agents/a/takeover", "", nil)
	if info.Code != 200 || !strings.Contains(info.Body.String(), `"active":true`) {
		t.Fatalf("status: %d %s", info.Code, info.Body)
	}
	takeAction(e, false, "")
	if strings.Contains(e.do("GET", "/api/v1/agents/a/takeover", "", nil).Body.String(), `"active":true`) {
		t.Fatal("must be inactive after release")
	}
	e.rt.notRunning = true
	if takeAction(e, true, "") != http.StatusConflict {
		t.Fatal("a stopped computer cannot be taken over")
	}
}

// Giving control back while a batch is still being applied must wait for that
// batch: it must not land after the agent is paused no more, and it must be counted.
func TestGivingBackControlWaitsForInputInFlight(t *testing.T) {
	e := newEnv(t)
	takeAction(e, true, "")
	e.rt.inputGate = make(chan struct{})

	inputDone := make(chan int)
	go func() {
		inputDone <- sendInput(e, "", guest.InputEvent{Type: guest.InputText, Text: "twelve chars"})
	}()
	time.Sleep(150 * time.Millisecond) // the batch is now stuck inside the guest call

	releaseDone := make(chan int)
	go func() { releaseDone <- takeAction(e, false, "") }()
	select {
	case <-releaseDone:
		t.Fatal("giving control back returned while input was still being applied")
	case <-time.After(200 * time.Millisecond):
	}
	if e.do("POST", "/api/v1/agents/a/exec", "agent", map[string]any{"argv": []string{"ls"}}).Code != 403 {
		t.Fatal("the agent must stay paused until the last input has been applied")
	}

	close(e.rt.inputGate)
	if code := <-inputDone; code != 200 {
		t.Fatalf("the in-flight input must complete, got %d", code)
	}
	if code := <-releaseDone; code != 200 {
		t.Fatalf("release: %d", code)
	}
	evs, _ := audit.Read(e.path, "", 0)
	var end string
	for _, ev := range evs {
		if ev.Action == "takeover" && ev.Result == "ended" {
			end = ev.Detail
		}
	}
	if !strings.Contains(end, "1 inputs") || !strings.Contains(end, "12 characters") {
		t.Fatalf("the summary must count the input that was in flight: %q", end)
	}
	if e.do("POST", "/api/v1/agents/a/exec", "agent", map[string]any{"argv": []string{"ls"}}).Code != 200 {
		t.Fatal("the agent must work again once control is back")
	}
}
