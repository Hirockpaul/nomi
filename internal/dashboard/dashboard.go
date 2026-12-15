// Package dashboard serves the web UI and a locked-down view of the daemon API
// over loopback TCP.
//
// A browser can reach any localhost port, so a malicious web page could try to
// call this API (CSRF) or use DNS rebinding. Defences, all enforced here:
//   - a secret token (cookie, HttpOnly + SameSite=Strict) is required;
//   - the Host header must be the exact loopback address we listen on;
//   - requests with an Origin (or Sec-Fetch-Site) must be same-origin;
//   - only an allowlist of API routes is reachable, so a stolen token cannot
//     exec, read files, roll back, or change policy.
package dashboard

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"html"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Hirockpaul/nomi/internal/auth"
)

//go:embed all:dist
var assets embed.FS

// CookieName is the session cookie.
const CookieName = "nomi_session"

// LoadOrCreateToken returns the dashboard token stored at path, creating a
// new random one (mode 0600) if the file does not exist.
func LoadOrCreateToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		if t := strings.TrimSpace(string(b)); len(t) >= 32 {
			return t, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	t := hex.EncodeToString(raw)
	return t, os.WriteFile(path, []byte(t+"\n"), 0o600)
}

type route struct {
	method string
	re     *regexp.Regexp
}

// allowed is everything the dashboard may do. Deliberately absent: exec,
// files, the agent's browser tools, rollback, checkpoint creation/deletion, policy, agent
// create/delete.
var allowed = []route{
	{"GET", regexp.MustCompile(`^/api/v1/status$`)},
	{"GET", regexp.MustCompile(`^/api/v1/agents$`)},
	{"GET", regexp.MustCompile(`^/api/v1/agents/[a-z][a-z0-9-]{0,31}$`)},
	{"GET", regexp.MustCompile(`^/api/v1/agents/[a-z][a-z0-9-]{0,31}/checkpoints$`)},
	{"POST", regexp.MustCompile(`^/api/v1/agents/[a-z][a-z0-9-]{0,31}/(start|stop|restart|screenshot)$`)},
	{"GET", regexp.MustCompile(`^/api/v1/agents/[a-z][a-z0-9-]{0,31}/screen$`)}, // live view, read-only
	// take-over: a person drives the display (the agent is paused meanwhile). Input
	// reaches only the keyboard and mouse of the display, never a shell or files.
	{"GET", regexp.MustCompile(`^/api/v1/agents/[a-z][a-z0-9-]{0,31}/takeover$`)},
	{"POST", regexp.MustCompile(`^/api/v1/agents/[a-z][a-z0-9-]{0,31}/(takeover|input)$`)},
	{"GET", regexp.MustCompile(`^/api/v1/audit$`)},
	{"GET", regexp.MustCompile(`^/api/v1/monitor$`)},
	{"GET", regexp.MustCompile(`^/api/v1/approvals$`)},
	{"POST", regexp.MustCompile(`^/api/v1/approvals/[0-9a-f]{8}/(approve|deny)$`)},
}

func routeAllowed(method, path string) bool {
	for _, r := range allowed {
		if r.method == method && r.re.MatchString(path) {
			return true
		}
	}
	return false
}

// Authn is the administrator login the daemon provides (satisfied by
// *auth.Service). While Configured() is true the dashboard signs people in with
// the administrator passphrase and the cookie holds a session token; the
// file-based sign-in link is refused, because that file sits next to anything
// running as the same OS user. nil, or Configured() false, keeps the link flow.
type Authn interface {
	Configured() bool
	Login(passphrase string) (token string, expires time.Time, err error)
	ValidateSession(token string) bool
	Logout(token string)
}

// Handler returns the dashboard handler. api is the daemon's router; port is
// the TCP port we listen on (for the Host check). authn may be nil.
func Handler(api http.Handler, token string, port int, authn Authn) http.Handler {
	required := func() bool { return authn != nil && authn.Configured() }
	// session returns the credential in the cookie if it is valid for the current mode.
	session := func(r *http.Request) (string, bool) {
		c, err := r.Cookie(CookieName)
		if err != nil {
			return "", false
		}
		if required() {
			return c.Value, authn.ValidateSession(c.Value)
		}
		return c.Value, tokenEqual(c.Value, token)
	}
	hosts := map[string]bool{
		"127.0.0.1:" + itoa(port): true,
		"localhost:" + itoa(port): true,
	}
	static, _ := fs.Sub(assets, "dist")
	if dir := os.Getenv("NOMI_DASHBOARD_DIR"); dir != "" { // development: serve a live build from disk
		static = os.DirFS(dir)
	}
	files := http.FileServer(http.FS(static))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		if required() {
			if _, ok := session(r); ok {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			writeLoginPage(w, "", http.StatusOK)
			return
		}
		if !tokenEqual(r.URL.Query().Get("token"), token) {
			http.Error(w, "invalid token. Run `nomi dashboard` to get a fresh link.", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: token, Path: "/",
			HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 30 * 24 * 3600})
		http.Redirect(w, r, "/", http.StatusSeeOther) // drops the token from the address bar
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if !required() {
			http.Error(w, "no administrator passphrase is set; use the link from `nomi dashboard`", http.StatusBadRequest)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil {
			writeLoginPage(w, "Bad request.", http.StatusBadRequest)
			return
		}
		tok, exp, err := authn.Login(r.PostFormValue("passphrase"))
		switch {
		case errors.Is(err, auth.ErrRateLimited):
			w.Header().Set("Retry-After", "60")
			writeLoginPage(w, "Too many attempts. Wait a minute and try again.", http.StatusTooManyRequests)
			return
		case err != nil:
			writeLoginPage(w, "Wrong passphrase.", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: tok, Path: "/",
			HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: exp})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("POST /logout", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(CookieName); err == nil && required() {
			authn.Logout(c.Value)
		}
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1,
			HttpOnly: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	// A browser-reachable shell is deliberately not offered: the terminal is CLI-only.
	mux.HandleFunc("/ws/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"not available from the dashboard"}`, http.StatusForbidden)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		cred, ok := session(r)
		if !ok {
			http.Error(w, `{"error":"not signed in"}`, http.StatusUnauthorized)
			return
		}
		if !routeAllowed(r.Method, r.URL.Path) {
			http.Error(w, `{"error":"not available from the dashboard"}`, http.StatusForbidden)
			return
		}
		r2 := r.Clone(r.Context())
		r2.Header.Del("Origin")
		r2.Header.Del("X-Nomi-Actor") // the signed-in human is the admin
		r2.Header.Del("Authorization")
		if required() {
			r2.Header.Set("Authorization", "Bearer "+cred) // the daemon verifies the session itself
		}
		api.ServeHTTP(w, r2)
	})
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The page itself needs no secret (it holds none), but is only served
		// to a signed-in browser so the sign-in hint is clear.
		if _, ok := session(r); !ok {
			if required() {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			http.Error(w, "Not signed in. Run `nomi dashboard` and open the link it prints.", http.StatusUnauthorized)
			return
		}
		// SPA: unknown paths fall back to index.html.
		if _, err := fs.Stat(static, strings.TrimPrefix(r.URL.Path, "/")); err != nil && r.URL.Path != "/" {
			r.URL.Path = "/"
		}
		files.ServeHTTP(w, r)
	}))

	return secure(hosts, port, mux)
}

func tokenEqual(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// secure applies Host/Origin checks and hardening headers to every response.
func secure(hosts map[string]bool, port int, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")

		if !hosts[r.Host] { // DNS rebinding: a rebound name arrives with a foreign Host
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		if sf := r.Header.Get("Sec-Fetch-Site"); sf != "" && sf != "same-origin" && sf != "none" {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") == "" {
			// State-changing requests must prove they came from our page.
			http.Error(w, "missing Origin", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func itoa(n int) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{digits[n%10]}, b...)
	}
	return string(b)
}

func writeLoginPage(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	note := ""
	if msg != "" {
		note = `<p role="alert" style="color:#fca5a5">` + html.EscapeString(msg) + `</p>`
	}
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Nomi: sign in</title>
<meta name="viewport" content="width=device-width,initial-scale=1">
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0a1022;color:#e5e9f5;font:16px system-ui,sans-serif}
form{width:min(22rem,90vw);display:grid;gap:.9rem}input,button{font:inherit;padding:.6rem .7rem;border-radius:.4rem;border:1px solid #3a4568;background:#111a33;color:inherit}
button{background:#3b6cf6;border-color:#3b6cf6;cursor:pointer}h1{font-size:1.2rem;margin:0}small{color:#9aa6c8}</style></head>
<body><form method="post" action="/login"><h1>Nomi administrator sign-in</h1>` + note + `
<label>Passphrase<br><input type="password" name="passphrase" autocomplete="current-password" autofocus required></label>
<button type="submit">Sign in</button><small>The passphrase you set with <code>nomi admin init</code>.</small></form></body></html>`))
}
