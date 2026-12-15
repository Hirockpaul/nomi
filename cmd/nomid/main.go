// Command nomid is the Nomi background daemon.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

	"github.com/Hirockpaul/nomi/internal/agent"
	"github.com/Hirockpaul/nomi/internal/api"
	"github.com/Hirockpaul/nomi/internal/approval"
	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/auth"
	"github.com/Hirockpaul/nomi/internal/backup"
	"github.com/Hirockpaul/nomi/internal/config"
	"github.com/Hirockpaul/nomi/internal/dashboard"
	"github.com/Hirockpaul/nomi/internal/egress"
	"github.com/Hirockpaul/nomi/internal/guard"
	"github.com/Hirockpaul/nomi/internal/metrics"
	"github.com/Hirockpaul/nomi/internal/policy"
	"github.com/Hirockpaul/nomi/internal/runtime"
	"github.com/Hirockpaul/nomi/internal/runtime/docker"
	fcrt "github.com/Hirockpaul/nomi/internal/runtime/firecracker"
	"github.com/Hirockpaul/nomi/internal/secrets"
	"github.com/Hirockpaul/nomi/internal/takeover"
	"github.com/Hirockpaul/nomi/internal/version"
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
	mgr.SetCheckpointBrowser(cfg.CheckpointBrowser)
	mgr.SetDefaultNetwork(cfg.DefaultNetwork)
	mgr.SetPolicies(pols)
	secretsDir := filepath.Join(cfg.DataDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return err
	}
	// Decrypted values for the egress proxy live only in RAM (tmpfs).
	secretStore := secrets.NewService(secretsDir, ramStageDir(cfg.DataDir), secrets.SecretTool{Account: keyringAccount(cfg.DataDir)})
	if err := secretStore.Start(); err != nil {
		return fmt.Errorf("secret storage: %w", err)
	}
	defer secretStore.Stop()
	if st := secretStore.Status(); st.Mode == "plaintext" {
		log.Warn("secrets are stored as plaintext files: run `nomi secret init` to encrypt them")
	} else if st.Locked {
		log.Warn("secret vault is locked: credential injection is paused until `nomi unlock`")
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
		store := egress.NewStore(filepath.Join(egressDir, "rules.json"))
		store.AckPath = filepath.Join(logsDir, "rules.applied") // the proxy confirms new rules here
		mgr.EnableEgress(store,
			egress.CAStore{Dir: filepath.Join(egressDir, "ca")},
			runtime.EgressSpec{Image: cfg.GuestImage, RulesDir: egressDir, LogsDir: logsDir, SecretsDir: secretStore.ProxyDir()})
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
	// Take-over: while a person drives a computer's display the agent is paused.
	tk := takeover.New()
	tk.OnEnd = func(sum takeover.Summary) {
		if _, err := al.Append(audit.Event{Actor: "admin", Agent: sum.Agent, Action: "takeover", Result: "ended", Detail: sum.String()}); err != nil {
			log.Error("could not record the end of a take-over", "agent", sum.Agent, "err", err)
		}
	}
	g.Takeover = tk
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				tk.Expire()
			}
		}
	}()
	// Background sampling of host and per-computer resource use for the monitoring page.
	col := metrics.New(cfg.DataDir, rt.Stats)
	go col.Run(ctx)

	authSvc, err := auth.Open(filepath.Join(cfg.DataDir, "auth"))
	if err != nil {
		return fmt.Errorf("open auth state: %w", err)
	}
	if cfg.SocketGroup != "" && !authSvc.Configured() {
		return errors.New("socket_group is set but no administrator passphrase exists: any group member would be a full administrator. Start once without socket_group, run `nomi admin init`, then enable it")
	}
	if !authSvc.Configured() {
		log.Warn("authentication is OFF (legacy mode): anything that can reach the socket is an administrator. Run `nomi admin init`.")
	}

	bk := newBackupService(cfg, mgr, secretStore, al)
	if cfg.BackupIntervalHours > 0 {
		go runBackupSchedule(ctx, log, bk, time.Duration(cfg.BackupIntervalHours)*time.Hour, al)
	}

	srv := api.New(cfg.Socket, log, mgr, api.Deps{Backup: bk, Auth: authSvc, Guard: g, Audit: al, Approvals: g.Approvals, Secrets: secretStore, Policies: pols,
		Metrics: col, Takeover: tk, Info: api.Info{Runtime: cfg.Runtime, Egress: cfg.Egress}})
	srv.SetSocketGroup(cfg.SocketGroup)
	if cfg.DashboardPort != 0 {
		if err := startDashboard(ctx, log, cfg, srv, authSvc); err != nil {
			log.Warn("dashboard disabled", "err", err)
		}
	}
	return srv.Run(ctx)
}

// startDashboard serves the web UI on loopback TCP. Failure (for example the
// port being taken) disables the dashboard but never stops the daemon.
func startDashboard(ctx context.Context, log *slog.Logger, cfg config.Config, srv *api.Server, authn dashboard.Authn) error {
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
		Handler:           dashboard.Handler(srv.Internal(), token, cfg.DashboardPort, authn),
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

// ramStageDir is where decrypted secrets are staged for the egress proxy. It
// must be tmpfs (checked at startup): $XDG_RUNTIME_DIR, else /dev/shm.
func ramStageDir(dataDir string) string {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		base = "/dev/shm"
	}
	return filepath.Join(base, fmt.Sprintf("nomi-%d-%s", os.Getuid(), shortHash(dataDir)), "secrets")
}

func keyringAccount(dataDir string) string { return shortHash(dataDir) }

func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:6])
}

func newBackupService(cfg config.Config, mgr *agent.Manager, sec *secrets.Service, al *audit.Log) *backup.Service {
	dir := cfg.BackupDir
	if dir == "" {
		dir = filepath.Join(cfg.DataDir, "backups")
	}
	return &backup.Service{
		DataDir: cfg.DataDir, Dir: dir, External: cfg.BackupExternal,
		KeepLast: cfg.BackupKeepLast, KeepFor: time.Duration(cfg.BackupKeepDays) * 24 * time.Hour,
		RecipientPath: filepath.Join(cfg.DataDir, "backup", "recipient.pub"),
		Quiesce:       mgr.Quiesce,
		Version:       version.Version,
		AuditHead: func() string {
			_, head, _ := audit.Verify(al.Path())
			return head
		},
		Extras: func() (map[string][]byte, error) {
			ex := map[string][]byte{}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if as, err := mgr.List(ctx); err == nil {
				ex["agents.json"], _ = json.MarshalIndent(as, "", "  ")
			}
			// The vault master key travels INSIDE the encrypted backup, so the
			// backup key alone restores everything; restore re-wraps it under a
			// new passphrase. A locked vault is saved as-is (keys.json) and
			// then needs the old passphrase or recovery key.
			if sec.Vault.Initialized() {
				if k, err := sec.Vault.MasterKey(); err == nil {
					ex["vault-master.key"] = []byte(hex.EncodeToString(k))
				}
			}
			return ex, nil
		},
	}
}

// runBackupSchedule backs up every interval; failures are logged and audited,
// never fatal.
func runBackupSchedule(ctx context.Context, log *slog.Logger, bk *backup.Service, every time.Duration, al *audit.Log) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !bk.Configured() {
				log.Warn("scheduled backup skipped: run `nomi backup init` first")
				continue
			}
			out, err := bk.Create(ctx, true)
			res, detail := "allowed", out.Path
			if err != nil {
				res, detail = "error", err.Error()
				log.Error("scheduled backup failed", "err", err)
			}
			_, _ = al.Append(audit.Event{Actor: "system", Action: "backup_create", Result: res, Detail: detail})
		}
	}
}
