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
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"strings"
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
// files, browser, rollback, checkpoint creation/deletion, policy, agent
// create/delete.
var allowed = []route{
	{"GET", regexp.MustCompile(`^/api/v1/status$`)},
	{"GET", regexp.MustCompile(`^/api/v1/agents$`)},
	{"GET", regexp.MustCompile(`^/api/v1/agents/[a-z][a-z0-9-]{0,31}$`)},
	{"GET", regexp.MustCompile(`^/api/v1/agents/[a-z][a-z0-9-]{0,31}/checkpoints$`)},
	{"POST", regexp.MustCompile(`^/api/v1/agents/[a-z][a-z0-9-]{0,31}/(start|stop|restart|screenshot)$`)},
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

// Handler returns the dashboard handler. api is the daemon's router; port is
// the TCP port we listen on (for the Host check).
func Handler(api http.Handler, token string, port int) http.Handler {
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
		if !tokenEqual(r.URL.Query().Get("token"), token) {
			http.Error(w, "invalid token. Run `nomi dashboard` to get a fresh link.", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: token, Path: "/",
			HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 30 * 24 * 3600})
		http.Redirect(w, r, "/", http.StatusSeeOther) // drops the token from the address bar
	})
	// A browser-reachable shell is deliberately not offered: the terminal is CLI-only.
	mux.HandleFunc("/ws/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"not available from the dashboard"}`, http.StatusForbidden)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		if !authed(r, token) {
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
		api.ServeHTTP(w, r2)
	})
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The page itself needs no secret (it holds none), but is only served
		// to a signed-in browser so the sign-in hint is clear.
		if !authed(r, token) {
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

func authed(r *http.Request, token string) bool {
	c, err := r.Cookie(CookieName)
	return err == nil && tokenEqual(c.Value, token)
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
