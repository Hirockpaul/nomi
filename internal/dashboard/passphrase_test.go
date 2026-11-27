package dashboard

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/auth"
)

type fakeAuthn struct {
	on       bool
	sessions map[string]bool
	fails    int
	limited  bool
}

func (f *fakeAuthn) Configured() bool { return f.on }
func (f *fakeAuthn) Login(p string) (string, time.Time, error) {
	if f.limited {
		return "", time.Time{}, auth.ErrRateLimited
	}
	if p != "correct horse battery" {
		f.fails++
		return "", time.Time{}, auth.ErrBadPassphrase
	}
	f.sessions["nmi_s_abc"] = true
	return "nmi_s_abc", time.Now().Add(time.Hour), nil
}
func (f *fakeAuthn) ValidateSession(t string) bool { return f.sessions[t] }
func (f *fakeAuthn) Logout(t string)               { delete(f.sessions, t) }

func post(h http.Handler, path, body, cookie string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Host = "127.0.0.1:7878"
	r.Header.Set("Origin", "http://127.0.0.1:7878")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestPassphraseModeRefusesTheFileTokenAndSignsInWithThePassphrase(t *testing.T) {
	fa := &fakeAuthn{on: true, sessions: map[string]bool{}}
	api := &fakeAPI{}
	h := Handler(api, tok, port, fa)

	// the old sign-in link no longer works, and so does the old cookie
	if rec := do(h, req{method: "GET", path: "/login?token=" + tok}); rec.Code != 200 || !strings.Contains(rec.Body.String(), `type="password"`) {
		t.Fatalf("login page expected, got %d", rec.Code)
	}
	if rec := do(h, req{method: "GET", path: "/api/v1/agents", cookie: true}); rec.Code != 401 {
		t.Fatalf("file token must not be accepted as a cookie: %d", rec.Code)
	}
	if rec := do(h, req{method: "GET", path: "/"}); rec.Code != 303 || rec.Header().Get("Location") != "/login" {
		t.Fatalf("unauthenticated page should redirect to /login: %d", rec.Code)
	}

	// wrong passphrase: no cookie
	rec := post(h, "/login", url.Values{"passphrase": {"nope nope nope"}}.Encode(), "")
	if rec.Code != 401 || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("wrong passphrase: %d cookies=%v", rec.Code, rec.Result().Cookies())
	}
	// throttling is reported and sets no cookie
	fa.limited = true
	rec = post(h, "/login", url.Values{"passphrase": {"correct horse battery"}}.Encode(), "")
	if rec.Code != 429 || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("rate limited: %d", rec.Code)
	}
	fa.limited = false

	// right passphrase: strict HttpOnly cookie holding the session token
	rec = post(h, "/login", url.Values{"passphrase": {"correct horse battery"}}.Encode(), "")
	cs := rec.Result().Cookies()
	if rec.Code != 303 || len(cs) != 1 || !cs[0].HttpOnly || cs[0].SameSite != http.SameSiteStrictMode || cs[0].Value != "nmi_s_abc" {
		t.Fatalf("login: %d %+v", rec.Code, cs)
	}

	// the session is forwarded to the daemon as a bearer; client-supplied credentials are dropped
	r := httptest.NewRequest("GET", "/api/v1/agents", nil)
	r.Host = "127.0.0.1:7878"
	r.AddCookie(cs[0])
	r.Header.Set("Authorization", "Bearer nmi_a_forged")
	r.Header.Set("X-Nomi-Actor", "admin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || len(api.got) != 1 {
		t.Fatalf("signed-in call: %d", w.Code)
	}
	got := api.got[0]
	if got.Header.Get("Authorization") != "Bearer nmi_s_abc" || got.Header.Get("X-Nomi-Actor") != "" {
		t.Fatalf("forwarded headers wrong: %v", got.Header)
	}

	// logout ends the session server-side
	post(h, "/logout", "", "nmi_s_abc")
	if rec := do(h, req{method: "GET", path: "/api/v1/agents"}); rec.Code != 401 {
		t.Fatalf("after logout: %d", rec.Code)
	}
	if fa.sessions["nmi_s_abc"] {
		t.Fatal("session still valid after logout")
	}
}

func TestPassphraseLoginIsCSRFProtected(t *testing.T) {
	fa := &fakeAuthn{on: true, sessions: map[string]bool{}}
	h := Handler(&fakeAPI{}, tok, port, fa)
	r := httptest.NewRequest("POST", "/login", strings.NewReader("passphrase=correct+horse+battery"))
	r.Host = "127.0.0.1:7878"
	r.Header.Set("Origin", "http://evil.example")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 || len(fa.sessions) != 0 || fa.fails != 0 {
		t.Fatalf("cross-origin login must be refused before reaching auth: %d", w.Code)
	}
}

func TestLinkFlowStillWorksUntilAPassphraseIsSet(t *testing.T) {
	fa := &fakeAuthn{on: false, sessions: map[string]bool{}}
	h := Handler(&fakeAPI{}, tok, port, fa)
	if rec := do(h, req{method: "GET", path: "/login?token=" + tok}); rec.Code != 303 {
		t.Fatalf("legacy link login: %d", rec.Code)
	}
	if rec := post(h, "/login", "passphrase=x", ""); rec.Code != 400 {
		t.Fatalf("passphrase login without a passphrase set: %d", rec.Code)
	}
}
