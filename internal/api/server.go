// Package api implements the daemon's local HTTP API.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/user"
	"strconv"
	"sync"
	"time"

	"github.com/Hirockpaul/nomi/internal/agent"
	"github.com/Hirockpaul/nomi/internal/approval"
	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/auth"
	"github.com/Hirockpaul/nomi/internal/backup"
	"github.com/Hirockpaul/nomi/internal/guard"
	"github.com/Hirockpaul/nomi/internal/metrics"
	"github.com/Hirockpaul/nomi/internal/policy"
	"github.com/Hirockpaul/nomi/internal/secrets"
	"github.com/Hirockpaul/nomi/internal/takeover"
	"github.com/Hirockpaul/nomi/internal/version"
)

// Health is returned by GET /api/v1/health.
type Health struct {
	OK bool `json:"ok"`
}

// Status is returned by GET /api/v1/status.
type Status struct {
	// Auth is "required" once an administrator passphrase exists, else "legacy".
	Auth      string    `json:"auth"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
	UptimeSec int64     `json:"uptime_seconds"`
	PID       int       `json:"pid"`
}

// Server serves the local API over a unix socket.
type Server struct {
	socket  string
	log     *slog.Logger
	started time.Time
	http    *http.Server
	agents  *agent.Manager
	deps    Deps
	mux     *http.ServeMux
	terms   termCounter
	screens screenCounter
	mon     monitorCache
	group   string
	// takeLocks serialise a person's input with ending their take-over, per computer.
	takeLocks sync.Map
}

// Deps are the daemon services the agent API needs.
type Deps struct {
	Guard     *guard.Guard
	Audit     *audit.Log
	Approvals *approval.Manager
	Secrets   secrets.Backend
	Policies  policy.Store
	Metrics   *metrics.Collector
	Info      Info
	// Auth verifies credentials. nil, or with no administrator passphrase set,
	// means legacy mode (see internal/auth).
	Auth *auth.Service
	// Backup runs backups (nil disables the backup routes).
	Backup *backup.Service
	// Takeover tracks computers a person has taken control of (nil disables take-over).
	Takeover *takeover.Registry
}

// Info describes how the daemon is configured (shown on the monitoring page).
type Info struct {
	Runtime string
	Egress  bool
}

// New builds a Server listening on the given unix socket path. mgr may be nil
// (agent routes are then not registered).
func New(socket string, log *slog.Logger, mgr *agent.Manager, deps Deps) *Server {
	s := &Server{socket: socket, log: log, started: time.Now(), agents: mgr, deps: deps}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.health)
	mux.HandleFunc("GET /api/v1/status", s.status)
	s.registerAuthRoutes(mux)
	s.registerBackupRoutes(mux)
	if mgr != nil {
		s.registerAgentRoutes(mux)
	}
	s.mux = mux
	s.http = &http.Server{
		Handler:           rejectBrowserOrigins(mux),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s
}

// SetSocketGroup makes Run share the socket with an OS group (mode 0660).
func (s *Server) SetSocketGroup(name string) { s.group = name }

// Internal returns the router without the unix-socket Origin check, for
// in-process callers that apply their own access control (the dashboard).
func (s *Server) Internal() http.Handler { return s.mux }

// Handler exposes the HTTP handler (used in tests).
func (s *Server) Handler() http.Handler { return s.http.Handler }

// Run listens until ctx is cancelled, then shuts down gracefully.
func (s *Server) Run(ctx context.Context) error {
	if err := prepareSocket(s.socket); err != nil {
		return err
	}
	ln, err := net.Listen("unix", s.socket)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.socket, err)
	}
	mode := os.FileMode(0o600)
	if s.group != "" {
		g, err := user.LookupGroup(s.group)
		if err != nil {
			ln.Close()
			return fmt.Errorf("socket_group %q: %w", s.group, err)
		}
		gid, _ := strconv.Atoi(g.Gid)
		if err := os.Chown(s.socket, -1, gid); err != nil {
			ln.Close()
			return fmt.Errorf("chown socket to group %q: %w", s.group, err)
		}
		mode = 0o660
	}
	if err := os.Chmod(s.socket, mode); err != nil {
		ln.Close()
		return fmt.Errorf("chmod socket: %w", err)
	}
	defer os.Remove(s.socket)

	errCh := make(chan error, 1)
	go func() { errCh <- s.http.Serve(ln) }()
	s.log.Info("daemon listening", "socket", s.socket)

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.log.Info("shutting down")
		return s.http.Shutdown(sctx)
	}
}

// prepareSocket removes a stale socket but refuses if another daemon is alive.
func prepareSocket(path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return fmt.Errorf("another daemon is already running on %s", path)
	}
	return os.Remove(path)
}

// rejectBrowserOrigins blocks requests carrying an Origin header, which a
// browser attaches to cross-site requests (CSRF / DNS-rebinding defence).
func rejectBrowserOrigins(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "browser-origin requests are not allowed"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Health{OK: true})
}

func (s *Server) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Status{
		Auth:      s.authMode(),
		Version:   version.Version,
		StartedAt: s.started,
		UptimeSec: int64(time.Since(s.started).Seconds()),
		PID:       os.Getpid(),
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
