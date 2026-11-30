package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/auth"
	"github.com/Hirockpaul/nomi/internal/guard"
)

// ActorHeader is honoured ONLY in legacy mode (no administrator passphrase
// set). Once one exists it is ignored: authority comes from credentials.
const (
	ActorHeader = "X-Nomi-Actor"
	ActorAgent  = "agent"
)

// identity is who a request is from.
type identity struct {
	actor guard.Actor
	// agent is the one computer an agent credential is bound to ("" in legacy mode).
	agent string
	// bound reports that the identity came from a verified agent token.
	bound bool
}

func bearerOf(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func (s *Server) required() bool { return s.deps.Auth != nil && s.deps.Auth.Configured() }

func (s *Server) authMode() string {
	if s.required() {
		return "required"
	}
	return "legacy"
}

// identify resolves a request's identity. A presented bearer credential is
// always verified (and a bad one is refused, even in legacy mode). Without one,
// legacy mode falls back to the old header; required mode refuses.
func (s *Server) identify(r *http.Request) (identity, int, string) {
	if tok := bearerOf(r); tok != "" {
		if s.deps.Auth == nil {
			return identity{}, http.StatusUnauthorized, "invalid credential"
		}
		p, ok := s.deps.Auth.Authenticate(tok)
		if !ok {
			return identity{}, http.StatusUnauthorized, "invalid or expired credential"
		}
		if p.Kind == auth.KindAdmin {
			return identity{actor: guard.Admin}, 0, ""
		}
		return identity{actor: guard.Agent, agent: p.Agent, bound: true}, 0, ""
	}
	if s.required() {
		return identity{}, http.StatusUnauthorized, "authentication required: run `nomi login`"
	}
	switch r.Header.Get(ActorHeader) {
	case "", string(guard.Admin):
		return identity{actor: guard.Admin}, 0, ""
	case string(guard.Agent):
		return identity{actor: guard.Agent}, 0, ""
	}
	return identity{}, http.StatusBadRequest, "invalid " + ActorHeader
}

func unauthorized(w http.ResponseWriter, code int, msg string) {
	body := map[string]any{"error": msg}
	if code == http.StatusUnauthorized {
		body["login"] = true // tells clients they may prompt for a passphrase and retry
	}
	writeJSON(w, code, body)
}

func (s *Server) auditDenied(agent, action, detail string) {
	if s.deps.Audit != nil {
		_, _ = s.deps.Audit.Append(audit.Event{Actor: "agent", Agent: agent, Action: action, Result: "denied", Detail: detail})
	}
}

// admin wraps a handler that only the administrator may call.
func (s *Server) admin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, code, msg := s.identify(r)
		if code != 0 {
			unauthorized(w, code, msg)
			return
		}
		if id.actor == guard.Agent {
			s.auditDenied(id.agent+r.PathValue("name"), "admin:"+r.Method+" "+r.URL.Path, "operation not available to agents")
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "denied: this operation is not available to agents"})
			return
		}
		h(w, r)
	}
}

// authorize runs the guard for an agent-capable operation. It writes the
// response and returns false when the operation must not proceed.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request, action, arg string, show ...guard.Display) bool {
	if s.deps.Guard == nil {
		return true
	}
	id, code, msg := s.identify(r)
	if code != 0 {
		unauthorized(w, code, msg)
		return false
	}
	name := r.PathValue("name")
	if id.bound && id.agent != name {
		// a token for one computer must not touch another
		s.auditDenied(id.agent, action, "credential is bound to a different computer than "+name)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "denied: this credential is for a different computer"})
		return false
	}
	var d guard.Display
	if len(show) > 0 {
		d = show[0]
	}
	err := s.deps.Guard.AuthorizeShown(r.Context(), id.actor, name, action, arg, d)
	if err == nil {
		return true
	}
	var de *guard.DeniedError
	status := http.StatusInternalServerError
	if errors.As(err, &de) {
		status = http.StatusForbidden
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
	return false
}

// ---- auth endpoints

// SessionResponse is returned by login and init.
type SessionResponse struct {
	Token     string `json:"token"`
	ExpiresIn int    `json:"expires_in_seconds"`
}

// PassphraseRequest is the body of init and login.
type PassphraseRequest struct {
	Passphrase string `json:"passphrase"`
}

// PasswdRequest is the body of POST /api/v1/auth/passwd.
type PasswdRequest struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// AuthStatus is returned by GET /api/v1/auth/status.
type AuthStatus struct {
	Configured bool   `json:"configured"`
	Mode       string `json:"mode"`
	Principal  string `json:"principal,omitempty"` // "admin" or "agent:<name>" when a valid credential was presented
}

// TokenRequest is the body of POST /api/v1/agents/{name}/tokens.
type TokenRequest struct {
	Label string `json:"label,omitempty"`
}

// TokenCreated is returned once, when a token is created.
type TokenCreated struct {
	auth.TokenInfo
	Token string `json:"token"`
}

func (s *Server) registerAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/auth/status", s.authStatus)
	mux.HandleFunc("POST /api/v1/auth/init", s.authInit)
	mux.HandleFunc("POST /api/v1/auth/login", s.authLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.admin(s.authLogout))
	mux.HandleFunc("POST /api/v1/auth/passwd", s.admin(s.authPasswd))
}

func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	st := AuthStatus{Configured: s.required(), Mode: s.authMode()}
	if tok := bearerOf(r); tok != "" && s.deps.Auth != nil {
		if p, ok := s.deps.Auth.Authenticate(tok); ok {
			st.Principal = "admin"
			if p.Kind == auth.KindAgent {
				st.Principal = "agent:" + p.Agent
			}
		}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) aud(actor, action, result, detail string) {
	if s.deps.Audit != nil {
		_, _ = s.deps.Audit.Append(audit.Event{Actor: actor, Action: action, Result: result, Detail: detail})
	}
}

func decodeSmall(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return false
	}
	return true
}

func (s *Server) sessionJSON(w http.ResponseWriter, tok string, exp time.Time) {
	writeJSON(w, http.StatusOK, SessionResponse{Token: tok, ExpiresIn: int(time.Until(exp).Seconds())})
}

// authInit claims the administrator role. It works exactly once, while no
// administrator exists; afterwards it is refused for everyone.
func (s *Server) authInit(w http.ResponseWriter, r *http.Request) {
	if s.deps.Auth == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "authentication is not available"})
		return
	}
	var req PassphraseRequest
	if !decodeSmall(w, r, &req) {
		return
	}
	if err := s.deps.Auth.InitAdmin(req.Passphrase); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, auth.ErrAlreadyConfigure) {
			code = http.StatusConflict
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	s.aud("admin", "admin_init", "allowed", "administrator passphrase set; authentication is now required")
	tok, exp, err := s.deps.Auth.StartSession()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.sessionJSON(w, tok, exp)
}

func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	if s.deps.Auth == nil || !s.deps.Auth.Configured() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "no administrator passphrase is set; run `nomi admin init`"})
		return
	}
	var req PassphraseRequest
	if !decodeSmall(w, r, &req) {
		return
	}
	tok, exp, err := s.deps.Auth.Login(req.Passphrase)
	switch {
	case err == nil:
		s.aud("admin", "login", "allowed", "")
		s.sessionJSON(w, tok, exp)
	case errors.Is(err, auth.ErrRateLimited):
		s.aud("admin", "login", "denied", "rate limited")
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
	default:
		s.aud("admin", "login", "denied", "wrong passphrase")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "incorrect passphrase"})
	}
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	if tok := bearerOf(r); tok != "" && s.deps.Auth != nil {
		s.deps.Auth.Logout(tok)
	}
	s.aud("admin", "logout", "allowed", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) authPasswd(w http.ResponseWriter, r *http.Request) {
	var req PasswdRequest
	if !decodeSmall(w, r, &req) {
		return
	}
	if s.deps.Auth == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "authentication is not available"})
		return
	}
	err := s.deps.Auth.ChangePassphrase(req.Old, req.New)
	switch {
	case err == nil:
		s.aud("admin", "passphrase_change", "allowed", "all sessions ended")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case errors.Is(err, auth.ErrRateLimited):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
	case errors.Is(err, auth.ErrBadPassphrase):
		s.aud("admin", "passphrase_change", "denied", "wrong current passphrase")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "incorrect current passphrase"})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req TokenRequest
	if r.ContentLength != 0 && !decodeSmall(w, r, &req) {
		return
	}
	if s.deps.Auth == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "authentication is not available"})
		return
	}
	if _, err := s.agents.Get(r.Context(), name); err != nil {
		respond(w, 0, nil, err)
		return
	}
	if len(req.Label) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "label is limited to 64 characters"})
		return
	}
	tok, info, err := s.deps.Auth.CreateToken(name, req.Label)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// The audit record names the token's id, never the token itself.
	s.aud("admin", "token_create", "allowed", "agent "+name+" token "+info.ID)
	writeJSON(w, http.StatusCreated, TokenCreated{TokenInfo: info, Token: tok})
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	if s.deps.Auth == nil {
		writeJSON(w, http.StatusOK, []auth.TokenInfo{})
		return
	}
	writeJSON(w, http.StatusOK, s.deps.Auth.ListTokens(r.PathValue("name")))
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	if s.deps.Auth == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such token"})
		return
	}
	id := r.PathValue("id")
	if err := s.deps.Auth.RevokeToken(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	s.aud("admin", "token_revoke", "allowed", "token "+id)
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}
