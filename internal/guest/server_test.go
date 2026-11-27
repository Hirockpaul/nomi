package guest

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) *Server {
	return NewServer(slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir(), ":99")
}

func post(t *testing.T, s *Server, path string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b)))
	return rec
}

func TestExecOutputAndExitCode(t *testing.T) {
	s := newTestServer(t)
	rec := post(t, s, "/v1/exec", ExecRequest{Argv: []string{"sh", "-c", "echo out; echo err >&2; exit 7"}})
	var r ExecResponse
	json.Unmarshal(rec.Body.Bytes(), &r)
	if rec.Code != 200 || r.Stdout != "out\n" || r.Stderr != "err\n" || r.ExitCode != 7 {
		t.Fatalf("got %d %+v", rec.Code, r)
	}
}

func TestExecDoesNotUseShellAndSanitizesEnv(t *testing.T) {
	t.Setenv("NOMI_SECRET", "leak")
	s := newTestServer(t)
	rec := post(t, s, "/v1/exec", ExecRequest{Argv: []string{"echo", "a;", "echo", "b"}})
	var r ExecResponse
	json.Unmarshal(rec.Body.Bytes(), &r)
	if r.Stdout != "a; echo b\n" {
		t.Fatalf("shell metacharacters interpreted: %q", r.Stdout)
	}
	rec = post(t, s, "/v1/exec", ExecRequest{Argv: []string{"env"}})
	json.Unmarshal(rec.Body.Bytes(), &r)
	if strings.Contains(r.Stdout, "NOMI_SECRET") {
		t.Fatal("guest agent environment leaked into exec")
	}
}

func TestExecTimeoutKillsProcessGroup(t *testing.T) {
	s := newTestServer(t)
	start := time.Now()
	rec := post(t, s, "/v1/exec", ExecRequest{Argv: []string{"sh", "-c", "sleep 30 & sleep 30"}, TimeoutSec: 1})
	var r ExecResponse
	json.Unmarshal(rec.Body.Bytes(), &r)
	if !r.TimedOut || r.ExitCode != -1 {
		t.Fatalf("expected timeout, got %+v", r)
	}
	if time.Since(start) > 8*time.Second {
		t.Fatal("timeout did not kill the process group promptly")
	}
}

func TestExecOutputIsCapped(t *testing.T) {
	s := newTestServer(t)
	rec := post(t, s, "/v1/exec", ExecRequest{Argv: []string{"head", "-c", "3000000", "/dev/zero"}})
	var r ExecResponse
	json.Unmarshal(rec.Body.Bytes(), &r)
	if !r.Truncated || len(r.Stdout) != MaxOutputBytes {
		t.Fatalf("truncated=%v len=%d", r.Truncated, len(r.Stdout))
	}
}

func TestExecValidation(t *testing.T) {
	s := newTestServer(t)
	cases := map[string]ExecRequest{
		"empty argv":    {},
		"empty program": {Argv: []string{""}},
		"neg timeout":   {Argv: []string{"true"}, TimeoutSec: -1},
		"huge timeout":  {Argv: []string{"true"}, TimeoutSec: MaxExecTimeoutSec + 1},
	}
	for name, req := range cases {
		if rec := post(t, s, "/v1/exec", req); rec.Code != 400 {
			t.Errorf("%s: want 400 got %d", name, rec.Code)
		}
	}
	if rec := post(t, s, "/v1/exec", ExecRequest{Argv: []string{"definitely-not-a-program"}}); rec.Code != 422 {
		t.Errorf("missing program: want 422 got %d", rec.Code)
	}
}
