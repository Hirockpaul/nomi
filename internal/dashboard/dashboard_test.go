package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const port = 7878

// fakeAPI records the requests it receives.
type fakeAPI struct{ got []*http.Request }

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.got = append(f.got, r)
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"ok":true}`))
}

type req struct {
	method, path, host, origin, site string
	cookie                           bool
	headers                          map[string]string
}

func do(h http.Handler, c req) *httptest.ResponseRecorder {
	r := httptest.NewRequest(c.method, c.path, nil)
	r.Host = c.host
	if r.Host == "" {
		r.Host = "127.0.0.1:7878"
	}
	if c.origin != "" {
		r.Header.Set("Origin", c.origin)
	}
	if c.site != "" {
		r.Header.Set("Sec-Fetch-Site", c.site)
	}
	if c.cookie {
		r.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
	}
	for k, v := range c.headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestAuthRequiredEverywhereButLogin(t *testing.T) {
	h := Handler(&fakeAPI{}, tok, port, nil)
	for _, p := range []string{"/", "/assets/x.js", "/api/v1/agents", "/api/v1/audit"} {
		if rec := do(h, req{method: "GET", path: p}); rec.Code != 401 {
			t.Errorf("%s without a session: want 401 got %d", p, rec.Code)
		}
	}
	if rec := do(h, req{method: "GET", path: "/login?token=wrong"}); rec.Code != 401 {
		t.Fatalf("bad token: %d", rec.Code)
	}
	if rec := do(h, req{method: "GET", path: "/login"}); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	// wrong cookie value
	r := httptest.NewRequest("GET", "/api/v1/agents", nil)
	r.Host = "127.0.0.1:7878"
	r.AddCookie(&http.Cookie{Name: CookieName, Value: strings.Repeat("0", len(tok))})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != 401 {
		t.Fatalf("wrong cookie: %d", rec.Code)
	}
}

func TestLoginSetsStrictHttpOnlyCookieAndHidesToken(t *testing.T) {
	h := Handler(&fakeAPI{}, tok, port, nil)
	rec := do(h, req{method: "GET", path: "/login?token=" + tok})
	if rec.Code != 303 || rec.Header().Get("Location") != "/" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Location"))
	}
	c := rec.Result().Cookies()
	if len(c) != 1 || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode || c[0].Value != tok {
		t.Fatalf("cookie: %+v", c)
	}
}

func TestHostHeaderMustBeLoopbackAddress(t *testing.T) {
	h := Handler(&fakeAPI{}, tok, port, nil)
	for _, host := range []string{"evil.example", "evil.example:7878", "127.0.0.1", "127.0.0.1:9999", "attacker.com:7878", "[::1]:7878", "0.0.0.0:7878"} {
		if rec := do(h, req{method: "GET", path: "/api/v1/agents", host: host, cookie: true}); rec.Code != 403 {
			t.Errorf("Host %q (DNS rebinding): want 403 got %d", host, rec.Code)
		}
	}
	for _, host := range []string{"127.0.0.1:7878", "localhost:7878"} {
		if rec := do(h, req{method: "GET", path: "/api/v1/agents", host: host, cookie: true}); rec.Code != 200 {
			t.Errorf("Host %q should work, got %d", host, rec.Code)
		}
	}
}

func TestCrossOriginRequestsRefused(t *testing.T) {
	api := &fakeAPI{}
	h := Handler(api, tok, port, nil)
	cases := map[string]req{
		"foreign origin":   {method: "POST", path: "/api/v1/agents/a/stop", origin: "http://evil.example", cookie: true},
		"cross-site fetch": {method: "GET", path: "/api/v1/agents", site: "cross-site", cookie: true},
		"same-site fetch":  {method: "GET", path: "/api/v1/agents", site: "same-site", cookie: true},
		"POST no origin":   {method: "POST", path: "/api/v1/agents/a/stop", cookie: true},
		"null origin":      {method: "POST", path: "/api/v1/approvals/deadbeef/approve", origin: "null", cookie: true},
	}
	for name, c := range cases {
		if rec := do(h, c); rec.Code != 403 {
			t.Errorf("%s: want 403 got %d", name, rec.Code)
		}
	}
	if len(api.got) != 0 {
		t.Fatal("refused requests must not reach the API")
	}
	if rec := do(h, req{method: "POST", path: "/api/v1/agents/a/stop", origin: "http://127.0.0.1:7878", site: "same-origin", cookie: true}); rec.Code != 200 {
		t.Fatalf("legit same-origin POST: %d", rec.Code)
	}
}

func TestOnlyAllowlistedRoutesReachTheAPI(t *testing.T) {
	api := &fakeAPI{}
	h := Handler(api, tok, port, nil)
	ok := []struct{ m, p string }{
		{"GET", "/api/v1/agents"}, {"GET", "/api/v1/agents/a"}, {"GET", "/api/v1/agents/a/checkpoints"},
		{"POST", "/api/v1/agents/a/start"}, {"POST", "/api/v1/agents/a/screenshot"}, {"GET", "/api/v1/agents/a/screen?fps=5&quality=55"},
		{"GET", "/api/v1/audit?agent=a&limit=50"}, {"GET", "/api/v1/monitor?window=3600"}, {"GET", "/api/v1/approvals"},
		{"POST", "/api/v1/approvals/deadbeef/approve"}, {"POST", "/api/v1/approvals/deadbeef/deny"},
		{"GET", "/api/v1/agents/a/takeover"}, {"POST", "/api/v1/agents/a/takeover"}, {"POST", "/api/v1/agents/a/input"},
	}
	for _, c := range ok {
		if rec := do(h, req{method: c.m, path: c.p, origin: "http://127.0.0.1:7878", cookie: true}); rec.Code != 200 {
			t.Errorf("%s %s should be allowed, got %d", c.m, c.p, rec.Code)
		}
	}
	denied := []struct{ m, p string }{
		{"POST", "/api/v1/agents/a/exec"}, {"POST", "/api/v1/agents/a/files/write"}, {"POST", "/api/v1/agents/a/files/read"},
		{"POST", "/api/v1/agents/a/browser"}, {"POST", "/api/v1/agents/a/rollback"}, {"POST", "/api/v1/agents/a/checkpoints"},
		{"DELETE", "/api/v1/agents/a/checkpoints/x"}, {"PUT", "/api/v1/agents/a/policy"}, {"GET", "/api/v1/agents/a/policy"},
		{"DELETE", "/api/v1/agents/a"}, {"POST", "/api/v1/agents"}, {"GET", "/api/v1/audit/verify"},
		{"GET", "/ws/v1/agents/a/terminal"}, {"POST", "/api/v1/agents/a/screen"}, {"GET", "/api/v1/agents/a/screen/input"},
		{"GET", "/api/v1/agents/a/screen/../exec"}, {"GET", "/api/v1/agents/a/input"}, {"PUT", "/api/v1/agents/a/takeover"},
		{"DELETE", "/api/v1/agents/a/takeover"}, {"POST", "/api/v1/agents/a/takeover/input"}, {"POST", "/api/v1/agents/a/input/exec"},
		{"POST", "/api/v1/approvals/not-hex!/approve"}, {"GET", "/api/v1/agents/../audit"}, {"GET", "/api/v1/agents/A"},
		{"POST", "/api/v1/agents/a/start/../exec"}, {"GET", "/api/v1/unknown"},
	}
	for _, c := range denied {
		if rec := do(h, req{method: c.m, path: c.p, origin: "http://127.0.0.1:7878", cookie: true}); rec.Code == 200 {
			t.Errorf("%s %s must not reach the API", c.m, c.p)
		}
	}
	for _, r := range api.got {
		if strings.Contains(r.URL.Path, "exec") || strings.Contains(r.URL.Path, "files") || strings.Contains(r.URL.Path, "policy") {
			t.Errorf("dangerous route reached the API: %s", r.URL.Path)
		}
	}
}

func TestForwardedRequestsAreAdminWithoutOrigin(t *testing.T) {
	api := &fakeAPI{}
	h := Handler(api, tok, port, nil)
	do(h, req{method: "POST", path: "/api/v1/agents/a/stop", origin: "http://127.0.0.1:7878", cookie: true,
		headers: map[string]string{"X-Nomi-Actor": "agent"}})
	if len(api.got) != 1 {
		t.Fatal("not forwarded")
	}
	if api.got[0].Header.Get("Origin") != "" || api.got[0].Header.Get("X-Nomi-Actor") != "" {
		t.Fatalf("headers not normalised: %v", api.got[0].Header)
	}
}

func TestSecurityHeadersAndSPAFallback(t *testing.T) {
	h := Handler(&fakeAPI{}, tok, port, nil)
	rec := do(h, req{method: "GET", path: "/some/client/route", cookie: true})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("SPA fallback: %d", rec.Code)
	}
	for _, hdr := range []string{"Content-Security-Policy", "X-Frame-Options", "X-Content-Type-Options", "Referrer-Policy"} {
		if rec.Header().Get(hdr) == "" {
			t.Errorf("missing %s", hdr)
		}
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Error("CSP must restrict sources to self")
	}
}

func TestTokenPersistsAndIsPrivate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dashboard-token")
	a, err := LoadOrCreateToken(p)
	if err != nil || len(a) < 32 {
		t.Fatalf("%q %v", a, err)
	}
	b, _ := LoadOrCreateToken(p)
	if a != b {
		t.Fatal("token must be stable across restarts")
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode %v", fi.Mode().Perm())
	}
	os.WriteFile(p, []byte("short"), 0o600)
	if c, _ := LoadOrCreateToken(p); c == "short" {
		t.Fatal("a too-short token must be replaced")
	}
}
