// Package agent maps agent identities to runtime computers and validates
// every operation before it reaches the runtime.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hirockpaul/nomi/internal/egress"
	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/policy"
	"github.com/Hirockpaul/nomi/internal/runtime"
	"github.com/Hirockpaul/nomi/internal/secrets"
	"github.com/Hirockpaul/nomi/internal/storage"
)

var (
	ErrInvalid    = errors.New("invalid request")
	ErrNotRunning = errors.New("computer is not running")
	ErrNoImage    = errors.New("guest image not found")

	ErrCheckpointExists   = errors.New("checkpoint already exists")
	ErrCheckpointNotFound = errors.New("checkpoint not found")
)

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Agent is the API view of an agent and its computer.
type Agent struct {
	Name      string        `json:"name"`
	State     runtime.State `json:"state"`
	Runtime   string        `json:"runtime"`
	Image     string        `json:"image"`
	Workspace string        `json:"workspace"`
	CreatedAt time.Time     `json:"created_at"`
	// DiskBytes is workspace + browser profile size (set by Get only).
	DiskBytes *int64 `json:"disk_bytes,omitempty"`
}

// Manager orchestrates agents.
type Manager struct {
	rt          runtime.Runtime
	runtimeName string
	dataDir     string
	image       string
	readyWait   time.Duration
	policies    policy.Store
	egress      *egress.Store
	cas         egress.CAStore
	secrets     secrets.Backend
	egressSpec  runtime.EgressSpec
	locks       sync.Map // agent name -> *sync.Mutex; serializes lifecycle/checkpoint ops
	ckptBrowser string   // what checkpoints keep of the browser profile (see BrowserNoLogins)
	defaultNet  string   // network preset for new computers when none is asked for
}

// SetDefaultNetwork sets the network preset new computers get when the caller
// does not choose one ("none" if unset).
func (m *Manager) SetDefaultNetwork(preset string) { m.defaultNet = preset }

// SetCheckpointBrowser sets what checkpoints keep of the browser profile:
// "full", "no_logins" (the default) or "none".
func (m *Manager) SetCheckpointBrowser(mode string) { m.ckptBrowser = mode }

func (m *Manager) browserMode() string {
	switch m.ckptBrowser {
	case BrowserFull, BrowserNone:
		return m.ckptBrowser
	}
	return BrowserNoLogins
}

// NewManager builds a Manager. image is the guest image to run.
func NewManager(rt runtime.Runtime, runtimeName, dataDir, image string) *Manager {
	return &Manager{rt: rt, runtimeName: runtimeName, dataDir: dataDir, image: image, readyWait: 20 * time.Second}
}

// ValidateName checks an agent name.
func ValidateName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("%w: name must match %s", ErrInvalid, nameRe)
	}
	// "nomi-egress" is the proxy's container name; an agent of that name would collide with it.
	if name == "egress" {
		return fmt.Errorf("%w: %q is reserved", ErrInvalid, name)
	}
	return nil
}

func (m *Manager) dirs(name string) (ws, browser string) {
	base := filepath.Join(m.dataDir, "agents", name)
	return filepath.Join(base, "workspace"), filepath.Join(base, "browser")
}

func (m *Manager) view(c runtime.Computer) Agent {
	ws, _ := m.dirs(c.Name)
	return Agent{Name: c.Name, State: c.State, Runtime: m.runtimeName, Image: c.Image, Workspace: ws, CreatedAt: c.CreatedAt}
}

// Create provisions a computer (stopped) with persistent workspace and browser dirs.
func (m *Manager) Create(ctx context.Context, name string) (Agent, error) {
	return m.CreateWithNetwork(ctx, name, "")
}

// CreateWithNetwork creates a computer and gives it a network preset (see
// policy.Presets). An empty preset means the daemon's default_network, which is
// applied only when the computer has no policy of its own yet (so recreating a
// computer never silently rewrites its policy); an explicit preset always applies.
func (m *Manager) CreateWithNetwork(ctx context.Context, name, preset string) (Agent, error) {
	if err := ValidateName(name); err != nil {
		return Agent{}, err
	}
	explicit := preset != ""
	if !explicit {
		preset = m.defaultNet
	}
	if preset == "" {
		preset = "none"
	}
	if !policy.ValidPreset(preset) {
		return Agent{}, fmt.Errorf("%w: unknown network preset %q (choose from: %s)", ErrInvalid, preset, strings.Join(policy.PresetNames(), ", "))
	}
	ok, err := m.rt.ImageExists(ctx, m.image)
	if err != nil {
		return Agent{}, err
	}
	if !ok {
		return Agent{}, fmt.Errorf("%w: %q (build it with scripts/build-guest-image.sh)", ErrNoImage, m.image)
	}
	ws, br := m.dirs(name)
	if m.rt.Capabilities().HostVolumes {
		for _, d := range []string{ws, br} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				return Agent{}, fmt.Errorf("create %s: %w", d, err)
			}
		}
	}
	if preset != "none" && (explicit || !m.policies.Exists(name)) {
		pol, err := m.policies.Load(name)
		if err != nil {
			return Agent{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if err := pol.ApplyPreset(preset); err != nil {
			return Agent{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		doc, err := policy.Marshal(pol)
		if err != nil {
			return Agent{}, err
		}
		if _, err := m.policies.Set(name, doc); err != nil {
			return Agent{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	port, caFile, err := m.prepareNetwork(ctx, name)
	if err != nil {
		return Agent{}, err
	}
	c, err := m.rt.Create(ctx, runtime.Spec{Name: name, Image: m.image, WorkspaceDir: ws, BrowserDir: br, ProxyPort: port, CAFile: caFile})
	if err != nil {
		return Agent{}, err
	}
	return m.view(c), nil
}

func (m *Manager) Get(ctx context.Context, name string) (Agent, error) {
	if err := ValidateName(name); err != nil {
		return Agent{}, err
	}
	c, err := m.rt.Inspect(ctx, name)
	if err != nil {
		return Agent{}, err
	}
	a := m.view(c)
	total := c.DiskBytes
	if m.rt.Capabilities().HostVolumes {
		ws, br := m.dirs(name)
		for _, d := range []string{ws, br} {
			if n, err := storage.DirSize(d); err == nil {
				total += n
			}
		}
	} else {
		a.Workspace = "/home/agent/workspace (inside the computer)"
	}
	a.DiskBytes = &total
	return a, nil
}

func (m *Manager) List(ctx context.Context) ([]Agent, error) {
	cs, err := m.rt.List(ctx)
	if err != nil {
		return nil, err
	}
	res := make([]Agent, 0, len(cs))
	for _, c := range cs {
		res = append(res, m.view(c))
	}
	return res, nil
}

// lock serializes operations that change an agent's computer or disks.
func (m *Manager) lock(name string) (unlock func()) {
	mu, _ := m.locks.LoadOrStore(name, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// Start starts the computer and waits until the guest agent answers.
func (m *Manager) Start(ctx context.Context, name string) (Agent, error) {
	if err := ValidateName(name); err != nil {
		return Agent{}, err
	}
	defer m.lock(name)()
	return m.startLocked(ctx, name)
}

func (m *Manager) startLocked(ctx context.Context, name string) (Agent, error) {
	if _, _, err := m.prepareNetwork(ctx, name); err != nil {
		return Agent{}, err
	}
	if err := m.rt.Start(ctx, name); err != nil {
		return Agent{}, err
	}
	deadline := time.Now().Add(m.readyWait)
	for {
		_, err := m.rt.Call(ctx, name, "ping", []byte("{}"))
		if err == nil {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return Agent{}, fmt.Errorf("computer started but guest agent did not become ready: %w", err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	return m.Get(ctx, name)
}

func (m *Manager) Stop(ctx context.Context, name string) (Agent, error) {
	if err := ValidateName(name); err != nil {
		return Agent{}, err
	}
	defer m.lock(name)()
	if err := m.rt.Stop(ctx, name); err != nil {
		return Agent{}, err
	}
	return m.Get(ctx, name)
}

func (m *Manager) Restart(ctx context.Context, name string) (Agent, error) {
	if _, err := m.Stop(ctx, name); err != nil {
		return Agent{}, err
	}
	return m.Start(ctx, name)
}

// Delete removes the computer. The workspace and browser profile are KEPT
// unless purge is true, so recreating the agent restores its files.
func (m *Manager) Delete(ctx context.Context, name string, purge bool) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	defer m.lock(name)()
	if err := m.rt.Delete(ctx, name); err != nil && !errors.Is(err, runtime.ErrNotFound) {
		return err
	}
	if m.egress != nil {
		if err := m.egress.Remove(name); err != nil {
			return err
		}
		if err := m.cas.Remove(name); err != nil { // the CA key must not outlive its computer
			return err
		}
	}
	if purge {
		if err := m.rt.Purge(ctx, name); err != nil {
			return err
		}
		if err := m.policies.Remove(name); err != nil {
			return err
		}
		// Checkpoints are part of the agent's data: remove their disk
		// snapshots and archives too.
		cps, _ := m.listCheckpoints(name)
		for _, cp := range cps {
			if err := m.rt.DeleteSnapshot(ctx, name, cp.ID); err != nil && !errors.Is(err, runtime.ErrNoSnapshot) {
				return err
			}
		}
		if err := os.RemoveAll(m.checkpointsDir(name)); err != nil {
			return err
		}
		return os.RemoveAll(filepath.Join(m.dataDir, "agents", name))
	}
	return nil
}

func (m *Manager) requireRunning(ctx context.Context, name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	c, err := m.rt.Inspect(ctx, name)
	if err != nil {
		return err
	}
	if c.State != runtime.StateRunning {
		return ErrNotRunning
	}
	return nil
}

// Exec runs a program (no shell) in the agent's computer.
func (m *Manager) Exec(ctx context.Context, name string, req guest.ExecRequest) (guest.ExecResponse, error) {
	var resp guest.ExecResponse
	if len(req.Argv) == 0 || req.Argv[0] == "" {
		return resp, fmt.Errorf("%w: argv is required", ErrInvalid)
	}
	if err := m.requireRunning(ctx, name); err != nil {
		return resp, err
	}
	body, _ := json.Marshal(req)
	out, err := m.rt.Call(ctx, name, "exec", body)
	if err != nil {
		return resp, err
	}
	return resp, json.Unmarshal(out, &resp)
}

// Screenshot returns a PNG of the agent's display.
func (m *Manager) Screenshot(ctx context.Context, name string) ([]byte, error) {
	if err := m.requireRunning(ctx, name); err != nil {
		return nil, err
	}
	out, err := m.rt.Call(ctx, name, "screenshot", []byte("{}"))
	if err != nil {
		return nil, err
	}
	var resp guest.ScreenshotResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, err
	}
	return resp.PNG, nil
}

// guestCall validates the agent, requires it to be running, and performs one
// typed request against the guest agent.
func (m *Manager) guestCall(ctx context.Context, name, method string, req, resp any) error {
	if err := m.requireRunning(ctx, name); err != nil {
		return err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	out, err := m.rt.Call(ctx, name, method, body)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, resp)
}

func (m *Manager) ReadFile(ctx context.Context, name string, req guest.FileReadRequest) (r guest.FileReadResponse, err error) {
	err = m.guestCall(ctx, name, "files/read", req, &r)
	return
}

func (m *Manager) WriteFile(ctx context.Context, name string, req guest.FileWriteRequest) (r guest.FileWriteResponse, err error) {
	err = m.guestCall(ctx, name, "files/write", req, &r)
	return
}

func (m *Manager) ListFiles(ctx context.Context, name string, req guest.FileListRequest) (r guest.FileListResponse, err error) {
	err = m.guestCall(ctx, name, "files/list", req, &r)
	return
}

// CheckRunning returns an error unless name is a valid, running computer.
func (m *Manager) CheckRunning(ctx context.Context, name string) error {
	return m.requireRunning(ctx, name)
}

// Input applies a person's keyboard and mouse events to the computer's display
// (take-over mode). The caller is responsible for having checked that a
// take-over is active. Events are validated here and again in the guest.
func (m *Manager) Input(ctx context.Context, name string, req guest.InputRequest) (r guest.InputResponse, err error) {
	if err := guest.ValidateInput(req); err != nil {
		return r, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	err = m.guestCall(ctx, name, "input", req, &r)
	return
}

func (m *Manager) Browser(ctx context.Context, name string, req guest.BrowserRequest) (r guest.BrowserResponse, err error) {
	err = m.guestCall(ctx, name, "browser", req, &r)
	return
}

// EnableEgress routes agent network access through the egress proxy.
func (m *Manager) EnableEgress(store *egress.Store, cas egress.CAStore, spec runtime.EgressSpec) {
	m.egress, m.cas, m.egressSpec = store, cas, spec
}

// SetSecrets sets the secret store policies' {{secret:NAME}} references are checked against.
func (m *Manager) SetSecrets(s secrets.Backend) { m.secrets = s }

// SetPolicies sets where per-agent policies are stored.
func (m *Manager) SetPolicies(s policy.Store) { m.policies = s }

// prepareNetwork allocates the agent's proxy port, makes sure the proxy is
// running, and syncs the agent's allowlist. It returns the proxy port, or 0
// when egress is disabled (the computer then has no network).
func (m *Manager) prepareNetwork(ctx context.Context, name string) (port int, caFile string, err error) {
	if m.egress == nil {
		return 0, "", nil
	}
	rules, err := m.egress.Ensure(name)
	if err != nil {
		return 0, "", err
	}
	if caFile, err = m.cas.Ensure(name); err != nil {
		return 0, "", fmt.Errorf("egress CA: %w", err)
	}
	if err := m.SyncEgress(name); err != nil {
		return 0, "", err
	}
	if err := m.rt.EnsureEgress(ctx, m.egressSpec); err != nil {
		return 0, "", fmt.Errorf("egress proxy: %w", err)
	}
	subnet, err := m.rt.AgentNetwork(ctx, name)
	if err != nil {
		return 0, "", fmt.Errorf("agent network: %w", err)
	}
	if err := m.egress.SetSubnet(name, subnet); err != nil {
		return 0, "", err
	}
	return rules.Port, caFile, nil
}

// SyncEgress copies the agent's policy network allowlist into the proxy rules.
func (m *Manager) SyncEgress(name string) error {
	if m.egress == nil {
		return nil
	}
	pol, err := m.policies.Load(name)
	if err != nil {
		// An unreadable policy must not widen access: fall back to no network.
		return m.egress.Set(name, nil, nil, nil)
	}
	inject := make([]egress.InjectRule, 0, len(pol.Network.Inject))
	for _, r := range pol.Network.Inject {
		inject = append(inject, egress.InjectRule{Host: r.Host, Header: r.Header, Value: r.Value})
	}
	return m.egress.SetRules(name, egress.AgentRules{
		Allow:  pol.Network.Allow,
		Ports:  pol.Network.Ports,
		Inject: inject,
		Open:   pol.Network.Mode == policy.NetworkOpen,
	})
}

// SetNetworkPreset replaces a computer's network access with a preset ("none",
// "web-dev", "open"), keeping the rest of its policy, and applies it live.
func (m *Manager) SetNetworkPreset(ctx context.Context, name, preset string) (policy.Policy, error) {
	if err := ValidateName(name); err != nil {
		return policy.Policy{}, err
	}
	if _, err := m.rt.Inspect(ctx, name); err != nil {
		return policy.Policy{}, err
	}
	pol, err := m.policies.Load(name)
	if err != nil {
		return pol, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := pol.ApplyPreset(preset); err != nil {
		return pol, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	doc, err := policy.Marshal(pol)
	if err != nil {
		return pol, err
	}
	return m.SetPolicy(ctx, name, doc)
}

// GetPolicy returns the agent's effective policy document.
func (m *Manager) GetPolicy(ctx context.Context, name string) (policy.Policy, error) {
	if err := ValidateName(name); err != nil {
		return policy.Policy{}, err
	}
	if _, err := m.rt.Inspect(ctx, name); err != nil {
		return policy.Policy{}, err
	}
	return m.policies.Load(name)
}

// SetPolicy validates and stores an agent's policy and applies its network rules.
func (m *Manager) SetPolicy(ctx context.Context, name string, doc []byte) (policy.Policy, error) {
	if err := ValidateName(name); err != nil {
		return policy.Policy{}, err
	}
	if _, err := m.rt.Inspect(ctx, name); err != nil {
		return policy.Policy{}, err
	}
	p, err := policy.Parse(doc)
	if err != nil {
		return p, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	for _, ref := range p.SecretRefs() {
		if !m.secrets.Exists(ref) {
			return p, fmt.Errorf("%w: policy uses secret %s which does not exist (create it with: nomi secret set %s)", ErrInvalid, ref, ref)
		}
	}
	if _, err := m.policies.Set(name, doc); err != nil {
		return p, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return p, m.SyncEgress(name)
}

// SyncAll re-applies network rules for every existing agent (daemon startup).
func (m *Manager) SyncAll(ctx context.Context) error {
	if m.egress == nil {
		return nil
	}
	cs, err := m.rt.List(ctx)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for _, c := range cs {
		live[c.Name] = true
		if err := m.SyncEgress(c.Name); err != nil {
			return err
		}
		// Refresh proxy attachment and subnet (a recreated network or proxy
		// changes them) without touching the computer itself.
		if _, _, err := m.prepareNetwork(ctx, c.Name); err != nil {
			return fmt.Errorf("agent %s: %w", c.Name, err)
		}
	}
	names, err := m.egress.Agents()
	if err != nil {
		return err
	}
	for _, n := range names {
		if !live[n] {
			_ = m.egress.Remove(n)
		}
	}
	return nil
}

var termRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$`)

// OpenTerminal opens an interactive shell in a running computer and returns the
// framed stream (see internal/guest/frames.go). Closing it ends the shell.
func (m *Manager) OpenTerminal(ctx context.Context, name string, cols, rows int, term string) (io.ReadWriteCloser, error) {
	if cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
		return nil, fmt.Errorf("%w: terminal size must be 1..1000 columns and rows", ErrInvalid)
	}
	if term == "" {
		term = "xterm-256color"
	}
	if !termRe.MatchString(term) {
		return nil, fmt.Errorf("%w: invalid TERM", ErrInvalid)
	}
	if err := m.requireRunning(ctx, name); err != nil {
		return nil, err
	}
	return m.rt.Stream(ctx, name, "pty", url.Values{
		"cols": {strconv.Itoa(cols)}, "rows": {strconv.Itoa(rows)}, "term": {term},
	})
}

// OpenScreen opens a live, read-only stream of the computer's display and
// returns the framed stream (guest.FrameImage frames, one JPEG each). Closing
// it ends the capture.
func (m *Manager) OpenScreen(ctx context.Context, name string, fps, quality int) (io.ReadWriteCloser, error) {
	if fps < 1 || fps > guest.MaxScreenFPS {
		return nil, fmt.Errorf("%w: fps must be 1..%d", ErrInvalid, guest.MaxScreenFPS)
	}
	if quality < 10 || quality > 90 {
		return nil, fmt.Errorf("%w: quality must be 10..90", ErrInvalid)
	}
	if err := m.requireRunning(ctx, name); err != nil {
		return nil, err
	}
	return m.rt.Stream(ctx, name, "screen", url.Values{
		"fps": {strconv.Itoa(fps)}, "quality": {strconv.Itoa(quality)},
	})
}
