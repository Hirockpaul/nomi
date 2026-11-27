package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/Hirockpaul/nomi/internal/api"
	"github.com/Hirockpaul/nomi/internal/auth"
)

const adminPass = "correct horse battery staple"

type cred struct{ admin, agentA, agentB string }

// setup returns an env in required mode with an admin session and tokens for agents "a" and "b".
func setup(t *testing.T) (*env, cred) {
	e := newEnvAuth(t, true)
	rec := e.do("POST", "/api/v1/auth/init", "", api.PassphraseRequest{Passphrase: adminPass})
	if rec.Code != 200 {
		t.Fatalf("init: %d %s", rec.Code, rec.Body)
	}
	var sess api.SessionResponse
	json.Unmarshal(rec.Body.Bytes(), &sess)
	c := cred{admin: sess.Token}
	for _, n := range []string{"a", "b"} {
		rec := e.doAuth("POST", "/api/v1/agents/"+n+"/tokens", "", c.admin, api.TokenRequest{Label: "t-" + n})
		if rec.Code != 201 {
			t.Fatalf("token %s: %d %s", n, rec.Code, rec.Body)
		}
		var tc api.TokenCreated
		json.Unmarshal(rec.Body.Bytes(), &tc)
		if n == "a" {
			c.agentA = tc.Token
		} else {
			c.agentB = tc.Token
		}
	}
	return e, c
}

func TestLegacyModeUntilAnAdministratorExists(t *testing.T) {
	e := newEnvAuth(t, true)
	if rec := e.do("GET", "/api/v1/agents", "", nil); rec.Code != 200 {
		t.Fatalf("legacy mode keeps the old behaviour: %d", rec.Code)
	}
	var st api.Status
	json.Unmarshal(e.do("GET", "/api/v1/status", "", nil).Body.Bytes(), &st)
	if st.Auth != "legacy" {
		t.Fatalf("status must say so: %q", st.Auth)
	}
	// a credential that is presented must be valid even in legacy mode
	if rec := e.doAuth("GET", "/api/v1/agents", "", "nmi_s_notarealsession0000000000000000", nil); rec.Code != 401 {
		t.Fatalf("a bad credential must not silently fall back to admin: %d", rec.Code)
	}
	// claiming the admin role works exactly once, and flips the daemon to required mode
	if rec := e.do("POST", "/api/v1/auth/init", "", api.PassphraseRequest{Passphrase: "short"}); rec.Code != 400 {
		t.Fatalf("weak passphrase: %d", rec.Code)
	}
	if rec := e.do("POST", "/api/v1/auth/init", "", api.PassphraseRequest{Passphrase: adminPass}); rec.Code != 200 {
		t.Fatalf("init: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/api/v1/auth/init", "", api.PassphraseRequest{Passphrase: "another passphrase entirely"}); rec.Code != 409 {
		t.Fatalf("a second init must be refused: %d", rec.Code)
	}
	if rec := e.do("GET", "/api/v1/agents", "", nil); rec.Code != 401 {
		t.Fatalf("after init, unauthenticated requests must be refused: %d", rec.Code)
	}
	json.Unmarshal(e.do("GET", "/api/v1/status", "", nil).Body.Bytes(), &st)
	if st.Auth != "required" {
		t.Fatalf("status: %q", st.Auth)
	}
}

func TestRequiredModeRefusesAnonymousAndIgnoresTheActorHeader(t *testing.T) {
	e, c := setup(t)
	for _, p := range []string{"/api/v1/agents", "/api/v1/audit", "/api/v1/secrets", "/api/v1/monitor", "/api/v1/approvals"} {
		rec := e.do("GET", p, "", nil)
		if rec.Code != 401 || !strings.Contains(rec.Body.String(), `"login":true`) {
			t.Errorf("anonymous GET %s: %d %s", p, rec.Code, rec.Body)
		}
	}
	// the old header must carry no authority at all
	for _, actor := range []string{"admin", "agent", ""} {
		if rec := e.do("GET", "/api/v1/agents", actor, nil); rec.Code != 401 {
			t.Errorf("header %q must not authenticate: %d", actor, rec.Code)
		}
	}
	if rec := e.do("POST", "/api/v1/agents/a/exec", "admin", map[string]any{"argv": []string{"id"}}); rec.Code != 401 {
		t.Fatalf("X-Nomi-Actor: admin must not authenticate an exec: %d", rec.Code)
	}
	// ...and with a real credential the header cannot DOWNGRADE or confuse it either
	if rec := e.doAuth("GET", "/api/v1/agents", "agent", c.admin, nil); rec.Code != 200 {
		t.Fatalf("the credential decides, not the header: %d", rec.Code)
	}
	// public endpoints stay public
	for _, p := range []string{"/api/v1/health", "/api/v1/status", "/api/v1/auth/status"} {
		if rec := e.do("GET", p, "", nil); rec.Code != 200 {
			t.Errorf("%s must stay public: %d", p, rec.Code)
		}
	}
	if rec := e.do("POST", "/api/v1/auth/logout", "", nil); rec.Code != 401 {
		t.Fatalf("logout needs a session: %d", rec.Code)
	}
}

func TestAgentTokensAreConfinedToTheirOwnComputerAndAgentOperations(t *testing.T) {
	e, c := setup(t)
	execOn := func(agent, tok, cmd string) *httptest.ResponseRecorder {
		return e.doAuth("POST", "/api/v1/agents/"+agent+"/exec", "", tok, map[string]any{"argv": []string{"sh", "-c", cmd}})
	}
	if rec := execOn("a", c.agentA, "ls"); rec.Code != 200 {
		t.Fatalf("an agent may use its own computer: %d %s", rec.Code, rec.Body)
	}
	if rec := execOn("a", c.agentA, "sudo reboot"); rec.Code != 403 {
		t.Fatalf("policy still applies to agent tokens: %d", rec.Code)
	}
	before := e.rt.execs
	if rec := execOn("b", c.agentA, "ls"); rec.Code != 403 || !strings.Contains(rec.Body.String(), "different computer") {
		t.Fatalf("a's token must not touch b: %d %s", rec.Code, rec.Body)
	}
	if e.rt.execs != before {
		t.Fatal("a refused cross-computer call must never reach the guest")
	}
	// every admin operation is closed to an agent token
	for _, rt := range []struct{ m, p string }{
		{"GET", "/api/v1/agents"}, {"POST", "/api/v1/agents"}, {"DELETE", "/api/v1/agents/a"},
		{"POST", "/api/v1/agents/a/start"}, {"POST", "/api/v1/agents/a/stop"},
		{"PUT", "/api/v1/agents/a/policy"}, {"GET", "/api/v1/agents/a/policy"},
		{"GET", "/api/v1/approvals"}, {"POST", "/api/v1/approvals/deadbeef/approve"},
		{"GET", "/api/v1/audit"}, {"GET", "/api/v1/monitor"}, {"GET", "/api/v1/secrets"},
		{"PUT", "/api/v1/secrets/X"}, {"POST", "/api/v1/agents/a/tokens"}, {"GET", "/api/v1/agents/a/tokens"},
		{"DELETE", "/api/v1/tokens/abc"}, {"POST", "/api/v1/auth/passwd"}, {"POST", "/api/v1/auth/logout"},
		{"DELETE", "/api/v1/agents/a/checkpoints/x"},
	} {
		if rec := e.doAuth(rt.m, rt.p, "", c.agentA, map[string]string{}); rec.Code != 403 {
			t.Errorf("agent token on %s %s: want 403 got %d", rt.m, rt.p, rec.Code)
		}
	}
	// a token cannot mint more authority for itself
	if rec := e.doAuth("POST", "/api/v1/agents/a/tokens", "", c.agentA, api.TokenRequest{}); rec.Code != 403 {
		t.Fatalf("%d", rec.Code)
	}
	if rec := e.doAuth("POST", "/api/v1/auth/login", "", c.agentA, api.PassphraseRequest{Passphrase: "x"}); rec.Code == 200 {
		t.Fatal("an agent token must never produce an admin session")
	}
}

func TestBadAndRevokedCredentialsAreRefused(t *testing.T) {
	e, c := setup(t)
	for name, tok := range map[string]string{
		"garbage":          "hello",
		"truncated agent":  c.agentA[:len(c.agentA)-2],
		"agent as session": "nmi_s_" + strings.TrimPrefix(c.agentA, "nmi_a_"),
		"session as agent": "nmi_a_" + strings.TrimPrefix(c.admin, "nmi_s_"),
	} {
		if rec := e.doAuth("POST", "/api/v1/agents/a/exec", "", tok, map[string]any{"argv": []string{"ls"}}); rec.Code != 401 {
			t.Errorf("%s: want 401 got %d", name, rec.Code)
		}
	}
	// revoke a's token: it stops working at once, b's keeps working
	var list []auth.TokenInfo
	json.Unmarshal(e.doAuth("GET", "/api/v1/agents/a/tokens", "", c.admin, nil).Body.Bytes(), &list)
	if len(list) != 1 || strings.Contains(e.doAuth("GET", "/api/v1/agents/a/tokens", "", c.admin, nil).Body.String(), "nmi_a_") {
		t.Fatalf("listing must show metadata only, never the token: %+v", list)
	}
	if rec := e.doAuth("DELETE", "/api/v1/tokens/"+list[0].ID, "", c.admin, nil); rec.Code != 200 {
		t.Fatalf("revoke: %d", rec.Code)
	}
	if rec := e.doAuth("POST", "/api/v1/agents/a/exec", "", c.agentA, map[string]any{"argv": []string{"ls"}}); rec.Code != 401 {
		t.Fatalf("a revoked token must stop working immediately: %d", rec.Code)
	}
	if rec := e.doAuth("POST", "/api/v1/agents/b/exec", "", c.agentB, map[string]any{"argv": []string{"ls"}}); rec.Code != 200 {
		t.Fatalf("other tokens are unaffected: %d", rec.Code)
	}
	// deleting a computer revokes its tokens
	if rec := e.doAuth("DELETE", "/api/v1/agents/b?purge=true", "", c.admin, nil); rec.Code != 200 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := e.doAuth("POST", "/api/v1/agents/b/exec", "", c.agentB, map[string]any{"argv": []string{"ls"}}); rec.Code != 401 {
		t.Fatalf("a deleted computer's token must not outlive it: %d", rec.Code)
	}
}

func TestAgentTokensWorkBeforeAdminInitToo(t *testing.T) {
	e := newEnvAuth(t, true) // legacy mode: anyone is admin, so tokens can be issued ahead of time
	rec := e.do("POST", "/api/v1/agents/a/tokens", "", api.TokenRequest{})
	var tc api.TokenCreated
	json.Unmarshal(rec.Body.Bytes(), &tc)
	if rec.Code != 201 || !strings.HasPrefix(tc.Token, "nmi_a_") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.doAuth("POST", "/api/v1/agents/a/exec", "", tc.Token, map[string]any{"argv": []string{"sudo id"}}); rec.Code != 403 {
		t.Fatalf("a valid agent token is an agent even in legacy mode: %d", rec.Code)
	}
	if rec := e.doAuth("GET", "/api/v1/agents", "", tc.Token, nil); rec.Code != 403 {
		t.Fatalf("and it cannot reach admin routes: %d", rec.Code)
	}
}

func TestLoginLogoutPasswdAndBruteForce(t *testing.T) {
	e, c := setup(t)
	login := func(pass string) *httptest.ResponseRecorder {
		return e.do("POST", "/api/v1/auth/login", "", api.PassphraseRequest{Passphrase: pass})
	}
	rec := login(adminPass)
	var s2 api.SessionResponse
	json.Unmarshal(rec.Body.Bytes(), &s2)
	if rec.Code != 200 || !strings.HasPrefix(s2.Token, "nmi_s_") || s2.ExpiresIn <= 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.doAuth("GET", "/api/v1/auth/status", "", s2.Token, nil); !strings.Contains(rec.Body.String(), `"principal":"admin"`) {
		t.Fatalf("%s", rec.Body)
	}
	if rec := e.doAuth("POST", "/api/v1/auth/logout", "", s2.Token, nil); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	if rec := e.doAuth("GET", "/api/v1/agents", "", s2.Token, nil); rec.Code != 401 {
		t.Fatalf("a logged-out session must stop working: %d", rec.Code)
	}
	// changing the passphrase signs every session out and the old one stops working
	if rec := e.doAuth("POST", "/api/v1/auth/passwd", "", c.admin, api.PasswdRequest{Old: "wrong wrong wrong", New: "a brand new passphrase"}); rec.Code != 401 {
		t.Fatalf("%d", rec.Code)
	}
	if rec := e.doAuth("POST", "/api/v1/auth/passwd", "", c.admin, api.PasswdRequest{Old: adminPass, New: "a brand new passphrase"}); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.doAuth("GET", "/api/v1/agents", "", c.admin, nil); rec.Code != 401 {
		t.Fatalf("passwd must end existing sessions: %d", rec.Code)
	}
	if rec := login(adminPass); rec.Code != 401 {
		t.Fatalf("the old passphrase must stop working: %d", rec.Code)
	}
}

func TestBruteForceIsThrottledEvenForTheCorrectPassphrase(t *testing.T) {
	e, _ := setup(t)
	login := func(pass string) *httptest.ResponseRecorder {
		return e.do("POST", "/api/v1/auth/login", "", api.PassphraseRequest{Passphrase: pass})
	}
	for i := 0; i < 4; i++ {
		if rec := login("guess number " + string(rune('a'+i)) + " xxxxxxx"); rec.Code != 401 {
			t.Fatalf("%d", rec.Code)
		}
	}
	if rec := login(adminPass); rec.Code != 200 {
		t.Fatalf("the correct passphrase resets the count: %d", rec.Code)
	}
	for i := 0; i < 5; i++ {
		login("wrong wrong wrong " + string(rune('a'+i)))
	}
	rec := login(adminPass)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("brute force must be throttled: %d", rec.Code)
	}
}

func TestSecretsNeverReachTheAuditLogFromAuthOperations(t *testing.T) {
	e, c := setup(t)
	e.do("POST", "/api/v1/auth/login", "", api.PassphraseRequest{Passphrase: "wrong passphrase attempt 123"})
	e.doAuth("POST", "/api/v1/auth/passwd", "", c.admin, api.PasswdRequest{Old: adminPass, New: "the next passphrase here"})
	raw, _ := os.ReadFile(e.path)
	log := string(raw)
	for _, secret := range []string{adminPass, "wrong passphrase attempt 123", "the next passphrase here", c.admin, c.agentA, c.agentB, strings.TrimPrefix(c.agentA, "nmi_a_")} {
		if strings.Contains(log, secret) {
			t.Fatalf("a credential reached the audit log: %q", secret[:12])
		}
	}
	for _, want := range []string{"admin_init", "token_create", "login", "passphrase_change"} {
		if !strings.Contains(log, want) {
			t.Errorf("audit log must record %s", want)
		}
	}
}

func TestTerminalNeedsAnAdminSessionInRequiredMode(t *testing.T) {
	e, c := setup(t)
	e.rt.guest = &fakeGuest{}
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	ctx := context.Background()
	dial := func(tok string) (int, error) {
		h := http.Header{}
		if tok != "" {
			h.Set("Authorization", "Bearer "+tok)
		}
		cn, resp, err := websocket.Dial(ctx, wsURL(srv, "/ws/v1/agents/a/terminal"), &websocket.DialOptions{HTTPHeader: h})
		if err == nil {
			cn.CloseNow()
			return 101, nil
		}
		return resp.StatusCode, err
	}
	if code, _ := dial(""); code != 401 {
		t.Fatalf("anonymous terminal: %d", code)
	}
	if code, _ := dial(c.agentA); code != 403 {
		t.Fatalf("an agent token must never open a shell: %d", code)
	}
	if code, err := dial(c.admin); code != 101 {
		t.Fatalf("admin session: %d %v", code, err)
	}
}
