package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/agent"
	"github.com/Hirockpaul/nomi/internal/api"
	"github.com/Hirockpaul/nomi/internal/approval"
	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/auth"
	"github.com/Hirockpaul/nomi/internal/guard"
	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/metrics"
	"github.com/Hirockpaul/nomi/internal/policy"
	"github.com/Hirockpaul/nomi/internal/runtime"
	"github.com/Hirockpaul/nomi/internal/secrets"
	"github.com/Hirockpaul/nomi/internal/takeover"
)

type fakeRT struct {
	runtime.Runtime
	execs      int
	notRunning bool
	computers  []string
	guest      *fakeGuest
	mu         sync.Mutex
	streamQ    url.Values
	inputs     []guest.InputRequest // every input call the guest received
	inputGate  chan struct{}        // when set, an input call waits for it to be closed
}

func (f *fakeRT) Stream(_ context.Context, _, _ string, q url.Values) (io.ReadWriteCloser, error) {
	f.mu.Lock()
	f.streamQ = q
	f.mu.Unlock()
	a, b := net.Pipe()
	go f.guest.serve(b)
	return a, nil
}

func (f *fakeRT) Delete(context.Context, string) error { return nil }

func (f *fakeRT) lastStreamQuery() url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streamQ
}

func (f *fakeRT) Inspect(_ context.Context, n string) (runtime.Computer, error) {
	if f.notRunning {
		return runtime.Computer{Name: n, State: runtime.StateStopped}, nil
	}
	return runtime.Computer{Name: n, State: runtime.StateRunning}, nil
}
func (f *fakeRT) Call(_ context.Context, _, method string, body []byte) ([]byte, error) {
	if method == "input" {
		if f.inputGate != nil {
			<-f.inputGate
		}
		var req guest.InputRequest
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		f.inputs = append(f.inputs, req)
		f.mu.Unlock()
		return []byte(fmt.Sprintf(`{"done":%d}`, len(req.Events))), nil
	}
	if method == "exec" {
		f.execs++
	}
	return []byte(`{"stdout":"ok","exit_code":0}`), nil
}
func (f *fakeRT) List(context.Context) ([]runtime.Computer, error) {
	var out []runtime.Computer
	for _, n := range f.computers {
		st := runtime.StateRunning
		if n == "idle" {
			st = runtime.StateStopped
		}
		out = append(out, runtime.Computer{Name: n, State: st})
	}
	return out, nil
}

type env struct {
	h    http.Handler
	rt   *fakeRT
	g    *guard.Guard
	path string
	sec  secrets.Store
	mgr  *agent.Manager
	al   *audit.Log
	met  *metrics.Collector
	auth *auth.Service
	tk   *takeover.Registry
}

func newEnv(t *testing.T) *env { return newEnvAuth(t, false) }

// newEnvAuth builds a test daemon; withAuth attaches a credential store (not
// yet configured: tests call init/login themselves).
func newEnvAuth(t *testing.T, withAuth bool) *env {
	dir := t.TempDir()
	al, err := audit.Open(filepath.Join(dir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { al.Close() })
	pols := policy.Store{Dir: filepath.Join(dir, "policies")}
	rt := &fakeRT{}
	mgr := agent.NewManager(rt, "fake", dir, "img")
	mgr.SetPolicies(pols)
	sec := secrets.Store{Dir: filepath.Join(dir, "secrets")}
	mgr.SetSecrets(sec)
	g := &guard.Guard{Policies: pols, Audit: al, Approvals: approval.NewManager(), ApprovalTimeout: 2 * time.Second}
	met := metrics.New(dir, nil)
	tk := takeover.New()
	tk.OnEnd = func(sum takeover.Summary) {
		al.Append(audit.Event{Actor: "admin", Agent: sum.Agent, Action: "takeover", Result: "ended", Detail: sum.String()})
	}
	g.Takeover = tk
	var as *auth.Service
	if withAuth {
		var err error
		if as, err = auth.Open(filepath.Join(dir, "auth")); err != nil {
			t.Fatal(err)
		}
		as.Time, as.Memory, as.Threads = 1, 8, 1 // light argon2id for tests
	}
	srv := api.New("unused", quiet(), mgr, api.Deps{Guard: g, Audit: al, Approvals: g.Approvals, Secrets: sec, Policies: pols,
		Metrics: met, Takeover: tk, Info: api.Info{Runtime: "docker", Egress: true}, Auth: as})
	return &env{h: srv.Handler(), rt: rt, g: g, path: al.Path(), sec: sec, mgr: mgr, al: al, met: met, auth: as, tk: tk}
}

func (e *env) do(method, path, actor string, body any) *httptest.ResponseRecorder {
	return e.doAuth(method, path, actor, "", body)
}

// doAuth is do with an Authorization bearer credential.
func (e *env) doAuth(method, path, actor, bearer string, body any) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	if actor != "" {
		req.Header.Set(api.ActorHeader, actor)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestAgentCannotCallAdminOperations(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/agents"},
		{"GET", "/api/v1/agents"},
		{"DELETE", "/api/v1/agents/a"},
		{"POST", "/api/v1/agents/a/start"},
		{"POST", "/api/v1/agents/a/stop"},
		{"PUT", "/api/v1/agents/a/policy"},
		{"GET", "/api/v1/agents/a/policy"},
		{"POST", "/api/v1/approvals/abc/approve"},
		{"POST", "/api/v1/approvals/abc/deny"},
		{"GET", "/api/v1/approvals"},
		{"GET", "/api/v1/audit"},
		{"DELETE", "/api/v1/agents/a/checkpoints/x"},
	} {
		if rec := e.do(c.method, c.path, "agent", map[string]string{}); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s as agent: want 403 got %d", c.method, c.path, rec.Code)
		}
	}
	// and each refusal is audited
	evs, _ := audit.Read(e.path, "", 0)
	if len(evs) != 12 || evs[0].Result != "denied" || evs[0].Actor != "agent" {
		t.Fatalf("audit: %d events, first %+v", len(evs), evs[0])
	}
}

func TestAgentPolicyAppliedAdminUnrestricted(t *testing.T) {
	e := newEnv(t)
	exec := func(actor, cmd string) int {
		return e.do("POST", "/api/v1/agents/a/exec", actor, map[string]any{"argv": []string{"sh", "-c", cmd}}).Code
	}
	if exec("agent", "ls") != 200 {
		t.Fatal("allowed command refused")
	}
	if exec("agent", "sudo reboot") != 403 {
		t.Fatal("denied command ran")
	}
	n := e.rt.execs
	if exec("", "sudo reboot") != 200 || e.rt.execs != n+1 {
		t.Fatal("admin must not be restricted by agent policy")
	}
	if exec("agent", "ls") != 200 {
		t.Fatal()
	}
	// denied calls never reach the guest
	before := e.rt.execs
	exec("agent", "sudo x")
	if e.rt.execs != before {
		t.Fatal("a denied command reached the guest")
	}
}

func TestApprovalRoundTripOverHTTP(t *testing.T) {
	e := newEnv(t)
	result := make(chan int, 1)
	go func() {
		result <- e.do("POST", "/api/v1/agents/a/rollback", "agent", api.RollbackRequest{Checkpoint: "good"}).Code
	}()
	var pending []approval.Pending
	for i := 0; i < 200 && len(pending) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
		json.Unmarshal(e.do("GET", "/api/v1/approvals", "", nil).Body.Bytes(), &pending)
	}
	if len(pending) != 1 || pending[0].Action != "rollback" {
		t.Fatalf("pending: %+v", pending)
	}
	if rec := e.do("POST", "/api/v1/approvals/"+pending[0].ID+"/deny", "", nil); rec.Code != 200 {
		t.Fatalf("deny: %d", rec.Code)
	}
	if code := <-result; code != http.StatusForbidden {
		t.Fatalf("denied rollback must be 403, got %d", code)
	}
	if rec := e.do("POST", "/api/v1/approvals/"+pending[0].ID+"/approve", "", nil); rec.Code != 404 {
		t.Fatalf("a decided request cannot be decided again: %d", rec.Code)
	}
	var results []string
	evs, _ := audit.Read(e.path, "", 0)
	for _, ev := range evs {
		results = append(results, ev.Action+":"+ev.Result)
	}
	got := strings.Join(results, " ")
	for _, want := range []string{"rollback:approval_requested", "approval_decision:rejected", "rollback:rejected"} {
		if !strings.Contains(got, want) {
			t.Errorf("audit trail missing %q: %s", want, got)
		}
	}
}

func TestInvalidActorHeaderRejected(t *testing.T) {
	e := newEnv(t)
	for _, actor := range []string{"root", "Agent", "admin2"} {
		if rec := e.do("POST", "/api/v1/agents/a/exec", actor, map[string]any{"argv": []string{"ls"}}); rec.Code != http.StatusBadRequest {
			t.Errorf("actor %q: want 400 got %d", actor, rec.Code)
		}
	}
}

func TestBrowserActionPolicy(t *testing.T) {
	e := newEnv(t)
	doc := "actions: [exec, browser_text]\n"
	if rec := e.do("PUT", "/api/v1/agents/a/policy", "", api.PolicyDoc{Policy: doc}); rec.Code != 200 {
		t.Fatalf("set policy: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/api/v1/agents/a/browser", "agent", map[string]string{"action": "navigate", "url": "https://x"}); rec.Code != 403 {
		t.Fatalf("navigate must be denied by this policy, got %d", rec.Code)
	}
	if rec := e.do("PUT", "/api/v1/agents/a/policy", "", api.PolicyDoc{Policy: "actions: [nope]\n"}); rec.Code != 400 {
		t.Fatalf("invalid policy must be 400, got %d", rec.Code)
	}
}

func TestSecretsNeverLeakAndAgentsCannotTouchThem(t *testing.T) {
	e := newEnv(t)
	const val = "ghp_SUPER_SECRET_VALUE_123"
	if rec := e.do("PUT", "/api/v1/secrets/GITHUB_TOKEN", "", api.SecretValue{Value: val}); rec.Code != 200 {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	// listing shows metadata only
	rec := e.do("GET", "/api/v1/secrets", "", nil)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), val) || !strings.Contains(rec.Body.String(), "GITHUB_TOKEN") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	// nothing returns the value, and the audit log records the name only
	raw, _ := os.ReadFile(e.path)
	if strings.Contains(string(raw), val) {
		t.Fatal("secret value written to the audit log")
	}
	if !strings.Contains(string(raw), "secret_set") {
		t.Fatal("setting a secret must be audited")
	}
	// agents can do none of it
	for _, c := range []struct{ m, p string }{{"GET", "/api/v1/secrets"}, {"PUT", "/api/v1/secrets/X"}, {"DELETE", "/api/v1/secrets/GITHUB_TOKEN"}} {
		if rec := e.do(c.m, c.p, "agent", api.SecretValue{Value: "x"}); rec.Code != 403 {
			t.Errorf("agent %s %s: want 403 got %d", c.m, c.p, rec.Code)
		}
	}
	// invalid values and names are rejected with 400
	for _, c := range []struct{ name, v string }{{"GITHUB_TOKEN", "a\r\nX-Evil: 1"}, {"GITHUB_TOKEN", ""}, {"lower", "v"}} {
		if rec := e.do("PUT", "/api/v1/secrets/"+c.name, "", api.SecretValue{Value: c.v}); rec.Code != 400 {
			t.Errorf("%q=%q: want 400 got %d (%s)", c.name, c.v, rec.Code, rec.Body)
		}
	}
	if b, _ := e.sec.Get("GITHUB_TOKEN"); string(b) != val {
		t.Fatal("a rejected update must not change the stored secret")
	}
}

func TestPolicyMustReferenceExistingSecretsAndInUseSecretsAreProtected(t *testing.T) {
	e := newEnv(t)
	pol := "actions: [exec]\nnetwork:\n  allow: [api.github.com]\n  inject:\n    - {host: api.github.com, header: Authorization, value: \"Bearer {{secret:GITHUB_TOKEN}}\"}\n"
	if rec := e.do("PUT", "/api/v1/agents/a/policy", "", api.PolicyDoc{Policy: pol}); rec.Code != 400 || !strings.Contains(rec.Body.String(), "nomi secret set GITHUB_TOKEN") {
		t.Fatalf("a policy using an unknown secret must be refused with a hint: %d %s", rec.Code, rec.Body)
	}
	e.do("PUT", "/api/v1/secrets/GITHUB_TOKEN", "", api.SecretValue{Value: "tok"})
	if rec := e.do("PUT", "/api/v1/agents/a/policy", "", api.PolicyDoc{Policy: pol}); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.do("DELETE", "/api/v1/secrets/GITHUB_TOKEN", "", nil); rec.Code != 409 || !strings.Contains(rec.Body.String(), "a") {
		t.Fatalf("deleting an in-use secret needs force: %d %s", rec.Code, rec.Body)
	}
	var list []api.SecretInfo
	json.Unmarshal(e.do("GET", "/api/v1/secrets", "", nil).Body.Bytes(), &list)
	if len(list) != 1 || len(list[0].UsedBy) != 1 || list[0].UsedBy[0] != "a" {
		t.Fatalf("used_by: %+v", list)
	}
	if rec := e.do("DELETE", "/api/v1/secrets/GITHUB_TOKEN?force=true", "", nil); rec.Code != 200 {
		t.Fatalf("force delete: %d", rec.Code)
	}
}

func (r *fakeRT) Capabilities() runtime.Capabilities  { return runtime.Capabilities{HostVolumes: true} }
func (r *fakeRT) Purge(context.Context, string) error { return nil }
