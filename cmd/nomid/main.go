// Command nomid is the Nomi background daemon.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"nomi/internal/agent"
	"nomi/internal/api"
	"nomi/internal/approval"
	"nomi/internal/audit"
	"nomi/internal/config"
	"nomi/internal/dashboard"
	"nomi/internal/egress"
	"nomi/internal/guard"
	"nomi/internal/metrics"
	"nomi/internal/policy"
	"nomi/internal/runtime"
	"nomi/internal/runtime/docker"
	fcrt "nomi/internal/runtime/firecracker"
	"nomi/internal/secrets"
	"nomi/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "nomid:", err)
		os.Exit(1)
	}
}

func run() error {
	dir := flag.String("data-dir", "", "data directory (default ~/.nomi)")
	flag.Parse()

	if *dir == "" {
		d, err := config.DefaultDir()
		if err != nil {
			return err
		}
		*dir = d
	}
	cfg, err := config.Load(*dir)
	if err != nil {
		return err
	}
	if _, err := config.Init(cfg.DataDir); err != nil {
		return err
	}

	var lvl slog.Level
	_ = lvl.UnmarshalText([]byte(cfg.LogLevel))
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Audit first: a log that fails verification stops the daemon, so
	// tampering is never silently extended.
	al, err := audit.Open(filepath.Join(cfg.DataDir, "audit.log"))
	if err != nil {
		return err
	}
	defer al.Close()
	_, _ = al.Append(audit.Event{Actor: "system", Action: "daemon_start", Result: "ok", Detail: "nomid " + version.Version})

	pols := policy.Store{Dir: filepath.Join(cfg.DataDir, "policies")}
	rt, err := newRuntime(ctx, cfg)
	if err != nil {
		return err
	}
	mgr := agent.NewManager(rt, cfg.Runtime, cfg.DataDir, cfg.GuestImage)
	mgr.SetPolicies(pols)
	secretStore := secrets.Store{Dir: filepath.Join(cfg.DataDir, "secrets")}
	if err := os.MkdirAll(secretStore.Dir, 0o700); err != nil {
		return err
	}
	mgr.SetSecrets(secretStore)

	if cfg.Egress {
		egressDir := filepath.Join(cfg.DataDir, "egress")
		logsDir := filepath.Join(egressDir, "logs")
		for _, d := range []string{egressDir, logsDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				return err
			}
		}
		mgr.EnableEgress(egress.NewStore(filepath.Join(egressDir, "rules.json")),
			egress.CAStore{Dir: filepath.Join(egressDir, "ca")},
			runtime.EgressSpec{Image: cfg.GuestImage, RulesDir: egressDir, LogsDir: logsDir, SecretsDir: secretStore.Dir})
		// Proxy decisions flow into the same tamper-evident audit log.
		go egress.Tail(ctx, filepath.Join(logsDir, "events.jsonl"), filepath.Join(logsDir, ".offset"), func(e egress.Event) {
			res, detail := "allowed", fmt.Sprintf("%s %s:%d", e.Method, e.Host, e.Port)
			if !e.Allowed {
				res = "denied"
			}
			if len(e.Injected) > 0 {
				detail += " | injected: " + strings.Join(e.Injected, ", ") // names only
			}
			if e.Reason != "" {
				detail += " | " + e.Reason
			}
			_, _ = al.Append(audit.Event{Time: e.Time, Actor: "egress", Agent: e.Agent, Action: "network", Result: res, Detail: detail})
		})
	}
	// Re-apply network rules in the background: it makes several Docker calls
	// and must not delay the API. Create/Start prepare their own network, so
	// nothing depends on this finishing first.
	go func() {
		if err := mgr.SyncAll(ctx); err != nil {
			log.Warn("could not sync network rules (is Docker running?)", "err", err)
		}
	}()

	g := &guard.Guard{
		Policies:        pols,
		Audit:           al,
		Approvals:       approval.NewManager(),
		ApprovalTimeout: time.Duration(cfg.ApprovalTimeoutSec) * time.Second,
	}
	// Background sampling of host and per-computer resource use for the monitoring page.
	col := metrics.New(cfg.DataDir, rt.Stats)
	go col.Run(ctx)

	srv := api.New(cfg.Socket, log, mgr, api.Deps{Guard: g, Audit: al, Approvals: g.Approvals, Secrets: secretStore, Policies: pols,
		Metrics: col, Info: api.Info{Runtime: cfg.Runtime, Egress: cfg.Egress}})
	if cfg.DashboardPort != 0 {
		if err := startDashboard(ctx, log, cfg, srv); err != nil {
			log.Warn("dashboard disabled", "err", err)
		}
	}
	return srv.Run(ctx)
}

// startDashboard serves the web UI on loopback TCP. Failure (for example the
// port being taken) disables the dashboard but never stops the daemon.
func startDashboard(ctx context.Context, log *slog.Logger, cfg config.Config, srv *api.Server) error {
	token, err := dashboard.LoadOrCreateToken(filepath.Join(cfg.DataDir, "dashboard-token"))
	if err != nil {
		return err
	}
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.DashboardPort)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	hs := &http.Server{
		Handler:           dashboard.Handler(srv.Internal(), token, cfg.DashboardPort),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	go func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("dashboard stopped", "err", err)
		}
	}()
	log.Info("dashboard listening", "addr", addr, "hint", "run `nomi dashboard` for the sign-in link")
	return nil
}

// newRuntime builds the configured runtime. A configured microVM runtime that
// cannot run is a startup error: silently falling back to Docker would give the
// user weaker isolation than they asked for.
func newRuntime(ctx context.Context, cfg config.Config) (runtime.Runtime, error) {
	if cfg.Runtime != "firecracker" {
		return docker.New(), nil
	}
	fc := fcrt.Config{
		Dir: cfg.DataDir, Docker: "docker", UID: os.Getuid(), GID: os.Getgid(),
		MemoryMB: cfg.FirecrackerMemoryMB, VCPUs: cfg.FirecrackerVCPUs, DataMB: cfg.FirecrackerDataMB,
	}
	if err := fcrt.Preflight(fc); err != nil {
		return nil, fmt.Errorf("runtime is firecracker but it cannot run: %w", err)
	}
	return fcrt.New(ctx, fc), nil
}
