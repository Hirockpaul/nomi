package guest

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestValidateInput(t *testing.T) {
	long := strings.Repeat("a", MaxInputText+1)
	many := make([]InputEvent, MaxInputEvents+1)
	for i := range many {
		many[i] = InputEvent{Type: InputMove}
	}
	cases := []struct {
		name string
		ev   []InputEvent
		ok   bool
	}{
		{"click", []InputEvent{{Type: InputClick, X: 10, Y: 20}}, true},
		{"right click", []InputEvent{{Type: InputClick, X: 1, Y: 1, Button: 3}}, true},
		{"scroll down", []InputEvent{{Type: InputScroll, X: 1, Y: 1, Steps: 3}}, true},
		{"scroll up", []InputEvent{{Type: InputScroll, X: 1, Y: 1, Steps: -3}}, true},
		{"text", []InputEvent{{Type: InputText, Text: "hunter2 é中"}}, true},
		{"text starting with dash", []InputEvent{{Type: InputText, Text: "--version"}}, true},
		{"key return", []InputEvent{{Type: InputKey, Key: "Return"}}, true},
		{"key combo", []InputEvent{{Type: InputKey, Key: "ctrl+shift+Left"}}, true},
		{"key letter", []InputEvent{{Type: InputKey, Key: "a"}}, true},
		{"no events", nil, false},
		{"too many events", many, false},
		{"unknown type", []InputEvent{{Type: "exec"}}, false},
		{"negative x", []InputEvent{{Type: InputMove, X: -1}}, false},
		{"huge y", []InputEvent{{Type: InputMove, Y: MaxInputCoord + 1}}, false},
		{"bad button", []InputEvent{{Type: InputClick, Button: 4}}, false},
		{"scroll zero", []InputEvent{{Type: InputScroll}}, false},
		{"scroll too far", []InputEvent{{Type: InputScroll, Steps: MaxScrollSteps + 1}}, false},
		{"empty text", []InputEvent{{Type: InputText}}, false},
		{"long text", []InputEvent{{Type: InputText, Text: long}}, false},
		{"newline in text", []InputEvent{{Type: InputText, Text: "a\nb"}}, false},
		{"escape in text", []InputEvent{{Type: InputText, Text: "a\x1bb"}}, false},
		{"nul in text", []InputEvent{{Type: InputText, Text: "a\x00b"}}, false},
		{"bad utf8", []InputEvent{{Type: InputText, Text: "\xff\xfe"}}, false},
		{"super key", []InputEvent{{Type: InputKey, Key: "super+l"}}, false},
		{"meta modifier", []InputEvent{{Type: InputKey, Key: "ctrl+super+a"}}, false},
		{"xf86 key", []InputEvent{{Type: InputKey, Key: "XF86PowerOff"}}, false},
		{"empty key", []InputEvent{{Type: InputKey}}, false},
		{"key with space", []InputEvent{{Type: InputKey, Key: "a b"}}, false},
		{"trailing plus", []InputEvent{{Type: InputKey, Key: "ctrl+"}}, false},
	}
	for _, c := range cases {
		err := ValidateInput(InputRequest{Events: c.ev})
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", c.name, err, c.ok)
		}
	}
	// an error must never echo what was typed
	err := ValidateInput(InputRequest{Events: []InputEvent{{Type: InputText, Text: "s3cret\n"}}})
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error must not contain typed text: %v", err)
	}
}

func TestXdotoolArgs(t *testing.T) {
	cases := []struct {
		e    InputEvent
		want []string
	}{
		{InputEvent{Type: InputMove, X: 5, Y: 6}, []string{"mousemove", "5", "6"}},
		{InputEvent{Type: InputClick, X: 5, Y: 6}, []string{"mousemove", "5", "6", "click", "1"}},
		{InputEvent{Type: InputClick, X: 5, Y: 6, Button: 3}, []string{"mousemove", "5", "6", "click", "3"}},
		{InputEvent{Type: InputDown, X: 1, Y: 2}, []string{"mousemove", "1", "2", "mousedown", "1"}},
		{InputEvent{Type: InputUp, X: 1, Y: 2}, []string{"mousemove", "1", "2", "mouseup", "1"}},
		{InputEvent{Type: InputScroll, X: 1, Y: 2, Steps: 3}, []string{"mousemove", "1", "2", "click", "--repeat", "3", "5"}},
		{InputEvent{Type: InputScroll, X: 1, Y: 2, Steps: -2}, []string{"mousemove", "1", "2", "click", "--repeat", "2", "4"}},
		{InputEvent{Type: InputText, Text: "-x; rm -rf /"}, []string{"type", "--clearmodifiers", "--delay", "12", "--", "-x; rm -rf /"}},
		{InputEvent{Type: InputKey, Key: "ctrl+a"}, []string{"key", "--clearmodifiers", "ctrl+a"}},
	}
	for _, c := range cases {
		if got := xdotoolArgs(c.e); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: got %v, want %v", c.e, got, c.want)
		}
	}
}

// fakeXdotool records each invocation (one line, arguments joined by a tab).
func fakeXdotool(t *testing.T, s *Server, fail bool) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$(printf '%s\\t' \"$@\")\" >> " + log + "\n"
	if fail {
		script += "echo 'typed: s3cret' >&2\nexit 1\n"
	}
	bin := filepath.Join(dir, "xdotool")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s.xdotool = bin
	return log
}

func postInput(s *Server, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/input", bytes.NewReader(b))
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestInputRunsEachEventInOrder(t *testing.T) {
	s := NewServer(slog.Default(), t.TempDir(), ":99")
	log := fakeXdotool(t, s, false)
	rec := postInput(s, InputRequest{Events: []InputEvent{
		{Type: InputClick, X: 100, Y: 200},
		{Type: InputText, Text: "pa ss"},
		{Type: InputKey, Key: "Return"},
	}})
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp InputResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Done != 3 {
		t.Fatalf("done = %d", resp.Done)
	}
	got, _ := os.ReadFile(log)
	want := "mousemove\t100\t200\tclick\t1\t\ntype\t--clearmodifiers\t--delay\t12\t--\tpa ss\t\nkey\t--clearmodifiers\tReturn\t\n"
	if string(got) != want {
		t.Fatalf("calls:\n%q\nwant:\n%q", got, want)
	}
}

func TestInputRefusesInvalidBeforeTouchingTheDisplay(t *testing.T) {
	s := NewServer(slog.Default(), t.TempDir(), ":99")
	log := fakeXdotool(t, s, false)
	rec := postInput(s, InputRequest{Events: []InputEvent{
		{Type: InputClick, X: 1, Y: 1},
		{Type: InputKey, Key: "super+l"}, // invalid: nothing at all may run
	}})
	if rec.Code != 400 {
		t.Fatalf("status %d", rec.Code)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("an invalid batch must not run any event, even the valid ones before it")
	}
}

func TestInputFailureDoesNotEchoTypedText(t *testing.T) {
	s := NewServer(slog.Default(), t.TempDir(), ":99")
	fakeXdotool(t, s, true)
	rec := postInput(s, InputRequest{Events: []InputEvent{{Type: InputText, Text: "s3cret"}}})
	if rec.Code != 500 {
		t.Fatalf("status %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatalf("response leaked typed text: %s", rec.Body)
	}
}

func TestBrowserServerAlsoServesInput(t *testing.T) {
	s := NewBrowserServer(slog.Default(), ":99", "/nonexistent")
	fakeXdotool(t, s, false)
	if rec := postInput(s, InputRequest{Events: []InputEvent{{Type: InputMove, X: 1, Y: 1}}}); rec.Code != 200 {
		t.Fatalf("browser service must serve /v1/input, got %d", rec.Code)
	}
}
