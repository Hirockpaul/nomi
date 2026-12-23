package firecracker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Hirockpaul/nomi/internal/egress"
	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/runtime"
)

// Runtime implements runtime.Runtime with Firecracker microVMs.
type Runtime struct {
	cfg Config
	ctx context.Context // lifetime of the in-process egress proxy

	mu    sync.Mutex
	proxy *egress.Proxy

	// last CPU readings per computer, to turn cumulative ticks into a rate
	cpuMu   sync.Mutex
	cpuLast map[string]cpuReading

	// baseMu serializes building/creating against pruning, so a base that was
	// just built but is not yet referenced by a computer is never deleted.
	baseMu sync.Mutex
}

// New returns a Firecracker runtime. ctx bounds the egress proxy it hosts.
func New(ctx context.Context, cfg Config) *Runtime {
	cfg.defaults()
	return &Runtime{cfg: cfg, ctx: ctx}
}

var _ runtime.Runtime = (*Runtime)(nil)

func (r *Runtime) Capabilities() runtime.Capabilities {
	return runtime.Capabilities{HostVolumes: false}
}

// ---------------------------------------------------------------- images

func (r *Runtime) baseDir() string { return filepath.Join(r.cfg.Dir, "firecracker", "base") }

// baseFor returns the path of the root filesystem built from image, and
// whether the base for that exact image exists. When docker is unavailable it
// falls back to the most recently built base.
func (r *Runtime) baseFor(ctx context.Context, image string) (path string, exact bool) {
	if r.cfg.Docker != "" {
		out, err := exec.CommandContext(ctx, r.cfg.Docker, "image", "inspect", "--format", "{{.Id}}", image).Output()
		if err == nil {
			id := strings.TrimPrefix(strings.TrimSpace(string(out)), "sha256:")
			if len(id) >= 12 {
				p := filepath.Join(r.baseDir(), id[:12]+".ext4")
				_, serr := os.Stat(p)
				return p, serr == nil
			}
		}
	}
	p := filepath.Join(r.baseDir(), "latest.ext4")
	if _, err := os.Stat(p); err != nil {
		return p, false
	}
	// Pin the real file, not the moving link: a computer must keep its own base
	// when a newer one is installed later (the release bundle does exactly that).
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p, true
}

func (r *Runtime) ImageExists(ctx context.Context, image string) (bool, error) {
	if _, ok := r.baseFor(ctx, image); ok {
		return true, nil
	}
	if r.cfg.Docker == "" {
		return false, nil
	}
	return exec.CommandContext(ctx, r.cfg.Docker, "image", "inspect", image).Run() == nil, nil
}

// ensureBase returns a root filesystem image for image, building it from the
// Docker image on first use (about a minute; cached by image ID afterwards).
func (r *Runtime) ensureBase(ctx context.Context, image string) (string, error) {
	path, ok := r.baseFor(ctx, image)
	if ok {
		return path, nil
	}
	if r.cfg.Docker == "" {
		return "", errors.New("no root filesystem image has been built and docker is unavailable")
	}
	if err := os.MkdirAll(r.baseDir(), 0o700); err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp(r.baseDir(), ".build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	cid, err := exec.CommandContext(ctx, r.cfg.Docker, "create", image).Output()
	if err != nil {
		return "", fmt.Errorf("docker create %s: %w", image, err)
	}
	container := strings.TrimSpace(string(cid))
	defer exec.Command(r.cfg.Docker, "rm", "-f", container).Run()

	export := exec.CommandContext(ctx, r.cfg.Docker, "export", container)
	build := exec.CommandContext(ctx, r.cfg.Docker, "run", "-i", "--rm", "--user", "0",
		"-v", tmpDir+":/out", "--entrypoint", "sh", image, "-c", buildScript(r.cfg.RootfsMB, r.cfg.UID, r.cfg.GID))
	pr, pw := io.Pipe()
	export.Stdout, build.Stdin = pw, pr
	var berr bytes.Buffer
	build.Stderr, build.Stdout = &berr, &berr
	if err := build.Start(); err != nil {
		return "", err
	}
	if err := export.Start(); err != nil {
		return "", err
	}
	eerr := export.Wait()
	pw.CloseWithError(eerr)
	if err := build.Wait(); err != nil {
		return "", fmt.Errorf("building root filesystem: %w: %s", err, strings.TrimSpace(berr.String()))
	}
	if eerr != nil {
		return "", fmt.Errorf("docker export: %w", eerr)
	}
	if err := os.Rename(filepath.Join(tmpDir, "rootfs.ext4"), path); err != nil {
		return "", err
	}
	latest := filepath.Join(r.baseDir(), "latest.ext4")
	_ = os.Remove(latest)
	_ = os.Symlink(filepath.Base(path), latest)
	return path, nil
}

// --------------------------------------------------------------- lifecycle

func (r *Runtime) Create(ctx context.Context, spec runtime.Spec) (runtime.Computer, error) {
	r.baseMu.Lock()
	defer r.baseMu.Unlock()
	p := r.paths(spec.Name)
	if len(p.proxySock) > maxSockPath {
		return runtime.Computer{}, fmt.Errorf("data directory path is too long for unix sockets (%d > %d): %s", len(p.proxySock), maxSockPath, p.proxySock)
	}
	if _, err := os.Stat(p.state); err == nil {
		return runtime.Computer{}, runtime.ErrExists
	}
	base, err := r.ensureBase(ctx, spec.Image)
	if err != nil {
		return runtime.Computer{}, err
	}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return runtime.Computer{}, err
	}
	// No root-disk copy: the computer boots from the shared read-only base and
	// keeps its changes on the data disk. An existing data disk (kept when the
	// computer was deleted without --purge) is reused, which restores its files.
	if _, err := os.Stat(p.data); errors.Is(err, os.ErrNotExist) {
		if err := makeDataDisk(ctx, p.data, r.cfg.DataMB); err != nil {
			return runtime.Computer{}, fmt.Errorf("create data disk: %w", err)
		}
	}
	if err := makeConfigDisk(ctx, p.cfg, spec.CAFile); err != nil {
		return runtime.Computer{}, fmt.Errorf("create config disk: %w", err)
	}
	cid, err := r.allocCID()
	if err != nil {
		return runtime.Computer{}, err
	}
	st := state{Name: spec.Name, Image: spec.Image, Base: base, CID: cid, Created: time.Now().UTC(), Egress: spec.ProxyPort > 0,
		MemoryMB: spec.MemoryMB, VCPUs: spec.CPUs}
	if err := r.saveState(st); err != nil {
		return runtime.Computer{}, err
	}
	r.pruneBasesLocked()
	return r.Inspect(ctx, spec.Name)
}

func (r *Runtime) Start(ctx context.Context, name string) error {
	st, err := r.loadState(name)
	if err != nil {
		return err
	}
	if _, alive := r.pid(name); alive {
		return nil
	}
	if st.Base == "" {
		return fmt.Errorf("computer %q was created by an older Nomi (no shared base image): delete and recreate it (its data is kept)", name)
	}
	if _, err := os.Stat(st.Base); err != nil {
		return fmt.Errorf("the base image %s is missing: %w", filepath.Base(st.Base), err)
	}
	p := r.paths(name)
	for _, f := range []string{p.api, p.vsock, p.pid} { // stale from a previous run
		_ = os.Remove(f)
	}
	cfgJSON, err := buildConfig(r.cfg, p, st)
	if err != nil {
		return err
	}
	if err := os.WriteFile(p.vmjson, cfgJSON, 0o600); err != nil {
		return err
	}
	console, err := os.OpenFile(p.console, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer console.Close()
	fmt.Fprintf(console, "\n--- %s starting %s ---\n", time.Now().Format(time.RFC3339), name)

	cmd := exec.Command(r.cfg.Binary, "--api-sock", p.api, "--config-file", p.vmjson, "--id", name)
	cmd.Dir = p.dir
	cmd.Stdout, cmd.Stderr = console, console
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // survives a daemon restart
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start firecracker: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	if err := os.WriteFile(p.pid, []byte(fmt.Sprint(cmd.Process.Pid)), 0o600); err != nil {
		_ = cmd.Process.Kill()
		return err
	}
	// A VMM that cannot start (no KVM access, bad config) exits within moments:
	// report why instead of letting the caller time out waiting for the guest.
	select {
	case <-exited:
		_ = os.Remove(p.pid)
		return fmt.Errorf("firecracker exited immediately: %s", lastLines(p.console, 6))
	case <-time.After(1500 * time.Millisecond):
	case <-ctx.Done():
		return ctx.Err()
	}
	st.Started = true
	return r.saveState(st)
}

func lastLines(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// apiCall sends one request to the VMM's API socket.
func (r *Runtime) apiCall(ctx context.Context, name, method, path string, body any) error {
	p := r.paths(name)
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	hc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", p.api)
		}}}
	req, err := http.NewRequestWithContext(ctx, method, "http://firecracker"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("firecracker %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(b)))
	}
	return nil
}

// syncGuest asks the guest to flush its filesystems (best effort).
func (r *Runtime) syncGuest(ctx context.Context, name string) {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, _ = r.Call(cctx, name, "exec", []byte(`{"argv":["sync"],"timeout_sec":3}`))
}

func (r *Runtime) Stop(ctx context.Context, name string) error {
	if _, err := r.loadState(name); err != nil {
		return err
	}
	pid, alive := r.pid(name)
	if !alive {
		return nil
	}
	r.syncGuest(ctx, name)
	// Ctrl-Alt-Del reaches the guest init as SIGINT: it syncs, unmounts and powers off.
	_ = r.apiCall(ctx, name, http.MethodPut, "/actions", map[string]string{"action_type": "SendCtrlAltDel"})
	if waitExit(pid, r.cfg.StopTimeout) {
		_ = os.Remove(r.paths(name).pid)
		return nil
	}
	_ = syscall.Kill(pid, syscall.SIGKILL) // did not power off in time
	if !waitExit(pid, 3*time.Second) {
		return fmt.Errorf("firecracker process %d would not exit", pid)
	}
	_ = os.Remove(r.paths(name).pid)
	return nil
}

func waitExit(pid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return true
		}
		// a zombie (not yet reaped by the daemon) counts as exited
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil && strings.Contains(string(b), ") Z ") {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// Delete removes the computer but KEEPS its data disk and snapshots, so
// recreating the agent restores its files (use Purge to remove them).
func (r *Runtime) Delete(ctx context.Context, name string) error {
	if _, err := r.loadState(name); err != nil {
		return err
	}
	if err := r.Stop(ctx, name); err != nil {
		return err
	}
	r.RemoveEgress(name)
	p := r.paths(name)
	for _, f := range []string{p.rootfs, p.cfg, p.api, p.vsock, p.pid, p.vmjson, p.console, p.state} { // p.rootfs: legacy per-computer copies
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	r.baseMu.Lock()
	r.pruneBasesLocked()
	r.baseMu.Unlock()
	return nil
}

// Purge deletes everything kept for the computer, including its data.
func (r *Runtime) Purge(ctx context.Context, name string) error {
	p := r.paths(name)
	if pid, alive := r.pid(name); alive {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		waitExit(pid, 3*time.Second)
	}
	r.RemoveEgress(name)
	err := os.RemoveAll(p.dir)
	r.baseMu.Lock()
	r.pruneBasesLocked()
	r.baseMu.Unlock()
	return err
}

func (r *Runtime) Inspect(_ context.Context, name string) (runtime.Computer, error) {
	st, err := r.loadState(name)
	if err != nil {
		return runtime.Computer{}, err
	}
	c := runtime.Computer{Name: name, Image: st.Image, CreatedAt: st.Created, DiskBytes: allocatedBytes(r.paths(name).data)}
	switch _, alive := r.pid(name); {
	case alive:
		c.State = runtime.StateRunning
	case st.Started:
		c.State = runtime.StateStopped
	default:
		c.State = runtime.StateCreated
	}
	return c, nil
}

func (r *Runtime) List(ctx context.Context) ([]runtime.Computer, error) {
	des, err := os.ReadDir(filepath.Join(r.cfg.Dir, "vms"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []runtime.Computer
	for _, de := range des {
		if c, err := r.Inspect(ctx, de.Name()); err == nil {
			out = append(out, c)
		}
	}
	return out, nil
}

// ------------------------------------------------------------ guest calls

// dialGuest opens a vsock connection to the guest agent through the VMM's
// unix socket ("CONNECT <port>" handshake).
func (r *Runtime) dialGuest(ctx context.Context, name string) (net.Conn, error) {
	return r.dialPort(ctx, name, guest.VsockControlPort)
}

// dialFor connects to the guest service that handles a request. Browser,
// screenshot, screen and input requests go to the browser service when the computer
// has one (its own user, host-only); older guest images have none, and the
// guest agent answers on the control port as before.
func (r *Runtime) dialFor(ctx context.Context, name, what string) (net.Conn, error) {
	switch what {
	case "browser", "screenshot", "screen", "input":
		if c, err := r.dialPort(ctx, name, guest.VsockBrowserPort); err == nil {
			return c, nil
		}
	}
	return r.dialGuest(ctx, name)
}

func (r *Runtime) dialPort(ctx context.Context, name string, port uint32) (net.Conn, error) {
	d := net.Dialer{Timeout: 3 * time.Second}
	c, err := d.DialContext(ctx, "unix", r.paths(name).vsock)
	if err != nil {
		return nil, fmt.Errorf("computer is not running or not ready: %w", err)
	}
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := fmt.Fprintf(c, "CONNECT %d\n", port); err != nil {
		c.Close()
		return nil, err
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "OK") {
		c.Close()
		return nil, fmt.Errorf("guest agent is not listening yet (%q)", strings.TrimSpace(line))
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// Call sends one request to the guest agent over vsock.
func (r *Runtime) Call(ctx context.Context, name, method string, req []byte) ([]byte, error) {
	hc := &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return r.dialFor(ctx, name, method) },
		DisableKeepAlives: true,
	}}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://guest/v1/"+method, bytes.NewReader(req))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(hreq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		var e guest.ErrorResponse
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			return nil, &runtime.GuestError{Msg: e.Error}
		}
		return nil, fmt.Errorf("guest agent: %s", resp.Status)
	}
	return body, nil
}

// Stream opens a bidirectional stream to a guest endpoint over vsock.
func (r *Runtime) Stream(ctx context.Context, name, path string, q url.Values) (io.ReadWriteCloser, error) {
	c, err := r.dialFor(ctx, name, path)
	if err != nil {
		return nil, err
	}
	rwc, err := guest.OpenStream(c, path, q)
	if err != nil {
		c.Close()
		var se *guest.StreamError
		if errors.As(err, &se) {
			return nil, &runtime.GuestError{Msg: se.Msg}
		}
		return nil, err
	}
	return rwc, nil
}

// --------------------------------------------------- pause and checkpoints

func (r *Runtime) Pause(ctx context.Context, name string) error {
	r.syncGuest(ctx, name)
	return r.apiCall(ctx, name, http.MethodPatch, "/vm", map[string]string{"state": "Paused"})
}

func (r *Runtime) Resume(ctx context.Context, name string) error {
	return r.apiCall(ctx, name, http.MethodPatch, "/vm", map[string]string{"state": "Resumed"})
}

func (r *Runtime) snapDir(name, id string) string { return filepath.Join(r.paths(name).snaps, id) }

// Snapshot saves the computer's state: its data disk, which holds the
// workspace AND the overlay's writable layer (everything that differs from the
// shared base). That is small, so a checkpoint is quick. The caller has frozen a
// running computer, so the copy is consistent. The snapshot records which base
// it was taken against, because the overlay is only meaningful on top of that base.
func (r *Runtime) Snapshot(_ context.Context, name, id string) error {
	st, err := r.loadState(name)
	if err != nil {
		return err
	}
	if st.Base == "" {
		return errors.New("this computer predates shared base images: delete and recreate it before checkpointing")
	}
	p := r.paths(name)
	final := r.snapDir(name, id)
	tmp := final + ".partial"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	if err := copySparse(p.data, filepath.Join(tmp, "data.ext4")); err != nil {
		os.RemoveAll(tmp)
		return fmt.Errorf("snapshot data disk: %w", err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "base"), []byte(st.Base), 0o600); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	_ = os.RemoveAll(final)
	return os.Rename(tmp, final)
}

// snapshotBase returns the base image a snapshot was taken against.
func (r *Runtime) snapshotBase(name, id string) (string, error) {
	b, err := os.ReadFile(filepath.Join(r.snapDir(name, id), "base"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func (r *Runtime) SnapshotExists(_ context.Context, name, id string) (bool, error) {
	if _, err := os.Stat(filepath.Join(r.snapDir(name, id), "data.ext4")); err != nil {
		return false, nil
	}
	base, err := r.snapshotBase(name, id)
	if err != nil {
		return false, nil
	}
	_, err = os.Stat(base) // a snapshot whose base image is gone cannot be restored
	return err == nil, nil
}

func (r *Runtime) DeleteSnapshot(_ context.Context, name, id string) error {
	dir := r.snapDir(name, id)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return runtime.ErrNoSnapshot
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	r.baseMu.Lock()
	r.pruneBasesLocked()
	r.baseMu.Unlock()
	return nil
}

// Restore puts the computer back to a snapshot: its data disk, and the base
// image it was taken against (which may differ from the current one if the
// guest image has been rebuilt since). The computer is stopped; the caller
// starts it again if it was running.
func (r *Runtime) Restore(ctx context.Context, spec runtime.Spec, id string) error {
	if ok, _ := r.SnapshotExists(ctx, spec.Name, id); !ok {
		return runtime.ErrNoSnapshot
	}
	base, err := r.snapshotBase(spec.Name, id)
	if err != nil {
		return err
	}
	if _, err := r.loadState(spec.Name); errors.Is(err, runtime.ErrNotFound) {
		// the computer was deleted: rebuild it, then overwrite its data
		if _, err := r.Create(ctx, spec); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := r.Stop(ctx, spec.Name); err != nil {
		return err
	}
	p := r.paths(spec.Name)
	if err := copySparse(filepath.Join(r.snapDir(spec.Name, id), "data.ext4"), p.data); err != nil {
		return err
	}
	st, err := r.loadState(spec.Name)
	if err != nil {
		return err
	}
	if st.Base != base {
		st.Base = base
		if err := r.saveState(st); err != nil {
			return err
		}
	}
	// The CA may have been rotated since the snapshot; the config disk is cheap.
	return makeConfigDisk(ctx, p.cfg, spec.CAFile)
}

// pruneBasesLocked deletes base images that no computer and no snapshot
// references. Caller holds baseMu.
func (r *Runtime) pruneBasesLocked() {
	keep := map[string]bool{}
	des, _ := os.ReadDir(filepath.Join(r.cfg.Dir, "vms"))
	for _, de := range des {
		if st, err := r.loadState(de.Name()); err == nil && st.Base != "" {
			keep[st.Base] = true
		}
		snaps, _ := os.ReadDir(r.paths(de.Name()).snaps)
		for _, sn := range snaps {
			if b, err := os.ReadFile(filepath.Join(r.paths(de.Name()).snaps, sn.Name(), "base")); err == nil {
				keep[strings.TrimSpace(string(b))] = true
			}
		}
	}
	// The current base (what latest.ext4 points to) is never pruned, even when no computer uses
	// it. A release install on a machine without Docker has only the bundle's prebuilt base, and
	// pruning it when the last computer was deleted left no way to create another one (and on a
	// Docker machine it made the next computer rebuild the base, which takes minutes).
	if real, err := filepath.EvalSymlinks(filepath.Join(r.baseDir(), "latest.ext4")); err == nil {
		keep[real] = true
		if abs, err := filepath.Abs(real); err == nil {
			keep[abs] = true
		}
	}
	bases, _ := os.ReadDir(r.baseDir())
	for _, de := range bases {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".ext4") || de.Name() == "latest.ext4" {
			continue
		}
		full := filepath.Join(r.baseDir(), de.Name())
		if !keep[full] {
			_ = os.Remove(full)
		}
	}
	// the "latest" convenience link must never dangle
	if _, err := os.Stat(filepath.Join(r.baseDir(), "latest.ext4")); err != nil {
		_ = os.Remove(filepath.Join(r.baseDir(), "latest.ext4"))
	}
}

// ------------------------------------------------------------------ egress

// EnsureEgress starts the egress proxy inside the daemon (once). Firecracker
// computers reach it over vsock, so it needs no container and no network.
func (r *Runtime) EnsureEgress(_ context.Context, spec runtime.EgressSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proxy == nil {
		events, err := os.OpenFile(filepath.Join(spec.LogsDir, "events.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		p := egress.New(filepath.Join(spec.RulesDir, "rules.json"), events)
		p.SecretsDir = spec.SecretsDir
		p.AppliedPath = filepath.Join(spec.LogsDir, "rules.applied")
		p.CADir = filepath.Join(spec.RulesDir, "ca")
		r.proxy = p
		go func() { _ = p.Run(r.ctx); events.Close() }()
	}
	return r.proxy.Reload() // pick up rules written just before this call
}

// AgentNetwork makes the computer's egress socket available: the VMM maps the
// guest's vsock connections to the proxy port onto this unix socket. There is
// no network and so no subnet.
func (r *Runtime) AgentNetwork(_ context.Context, name string) (string, error) {
	r.mu.Lock()
	p := r.proxy
	r.mu.Unlock()
	if p == nil {
		return "", errors.New("egress proxy is not running")
	}
	paths := r.paths(name)
	if err := os.MkdirAll(paths.dir, 0o700); err != nil {
		return "", err
	}
	return "", p.ServeUnix(name, paths.proxySock)
}

// RemoveEgress stops serving the computer's egress socket.
func (r *Runtime) RemoveEgress(name string) {
	r.mu.Lock()
	p := r.proxy
	r.mu.Unlock()
	if p != nil {
		p.RemoveUnix(name)
	}
}

type cpuReading struct {
	ticks uint64
	at    time.Time
}

// clockTicks is the kernel's USER_HZ (100 on every Linux Nomi supports).
const clockTicks = 100

// parseProcStat extracts utime+stime (clock ticks) from /proc/<pid>/stat.
// The command name is parenthesised and may contain spaces, so fields are
// counted from the closing parenthesis.
func parseProcStat(b []byte) (uint64, error) {
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, errors.New("malformed /proc stat")
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 13 { // state is f[0]; utime is field 14 overall => f[11], stime f[12]
		return 0, errors.New("short /proc stat")
	}
	ut, err1 := strconv.ParseUint(f[11], 10, 64)
	st, err2 := strconv.ParseUint(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, errors.New("bad /proc stat numbers")
	}
	return ut + st, nil
}

// Stats reports each running computer's CPU use (from its VMM process) and
// memory (the VMM's resident set, which is what the host actually pays).
func (r *Runtime) Stats(_ context.Context) ([]runtime.ComputerStats, error) {
	des, err := os.ReadDir(filepath.Join(r.cfg.Dir, "vms"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	r.cpuMu.Lock()
	defer r.cpuMu.Unlock()
	if r.cpuLast == nil {
		r.cpuLast = map[string]cpuReading{}
	}
	var res []runtime.ComputerStats
	seen := map[string]bool{}
	for _, de := range des {
		name := de.Name()
		st, err := r.loadState(name)
		if err != nil {
			continue
		}
		pid, alive := r.pid(name)
		if !alive {
			continue
		}
		seen[name] = true
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		ticks, err := parseProcStat(stat)
		if err != nil {
			continue
		}
		cs := runtime.ComputerStats{Name: name}
		if prev, ok := r.cpuLast[name]; ok && now.After(prev.at) && ticks >= prev.ticks {
			cs.CPUPercent = float64(ticks-prev.ticks) / clockTicks / now.Sub(prev.at).Seconds() * 100
		}
		r.cpuLast[name] = cpuReading{ticks: ticks, at: now}
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid)); err == nil {
			if f := strings.Fields(string(b)); len(f) >= 2 {
				if pages, err := strconv.ParseUint(f[1], 10, 64); err == nil {
					cs.MemBytes = pages * uint64(os.Getpagesize())
				}
			}
		}
		mem := r.cfg.MemoryMB
		if st.MemoryMB > 0 {
			mem = st.MemoryMB
		}
		cs.MemLimit = uint64(mem) << 20
		res = append(res, cs)
	}
	for name := range r.cpuLast { // forget computers that are gone
		if !seen[name] {
			delete(r.cpuLast, name)
		}
	}
	return res, nil
}
