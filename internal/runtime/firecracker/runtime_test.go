package firecracker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/egress"
	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/runtime"
)

const fakeFirecracker = `#!/bin/bash
# stands in for the firecracker binary in tests
if [ "$FAKE_FC_FAIL" = 1 ]; then echo "Failed to open /dev/kvm: Permission denied (os error 13)" >&2; exit 1; fi
if [ "$FAKE_FC_BUSY" = 1 ]; then exec -a firecracker-fake bash -c 'while :; do :; done'; fi
exec -a firecracker-fake sleep 300
`

func newRT(t *testing.T) *Runtime {
	t.Helper()
	if _, err := exec.LookPath("mke2fs"); err != nil {
		t.Skip("mke2fs not installed")
	}
	dir, err := os.MkdirTemp("", "nmfc") // short path: unix sockets live here
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	bin := filepath.Join(dir, "fc")
	os.WriteFile(bin, []byte(fakeFirecracker), 0o755)
	kernel := filepath.Join(dir, "vmlinux")
	os.WriteFile(kernel, []byte("kernel"), 0o644)

	base := filepath.Join(dir, "firecracker", "base")
	os.MkdirAll(base, 0o700)
	f, _ := os.Create(filepath.Join(base, "latest.ext4"))
	f.Truncate(8 << 20)
	f.WriteAt([]byte("BASE-ROOTFS"), 4096)
	f.Close()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	rt := New(ctx, Config{Dir: dir, Binary: bin, Kernel: kernel, DataMB: 16, RootfsMB: 8, StopTimeout: 400 * time.Millisecond})
	t.Cleanup(func() {
		des, _ := os.ReadDir(filepath.Join(dir, "vms"))
		for _, de := range des {
			rt.Purge(context.Background(), de.Name())
		}
	})
	return rt
}

func spec(name string) runtime.Spec {
	return runtime.Spec{Name: name, Image: "nomi-guest:dev", ProxyPort: 3200}
}

func readAt(t *testing.T, path string, off int64, n int) string {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, n)
	f.ReadAt(b, off)
	return string(b)
}

func writeAt(t *testing.T, path string, off int64, s string) {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteAt([]byte(s), off)
}

func TestBuildConfigHasNoNetworkAndFixedDriveOrder(t *testing.T) {
	rt := newRT(t)
	p := rt.paths("a")
	b, err := buildConfig(rt.cfg, p, state{Name: "a", CID: 7, Egress: true, MemoryMB: 768, Base: "/shared/base.ext4"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if _, has := m["network-interfaces"]; has {
		t.Fatal("a computer must have no network device")
	}
	var v vmConfig
	json.Unmarshal(b, &v)
	if len(v.Drives) != 3 || v.Drives[0].DriveID != "rootfs" || !v.Drives[0].IsRootDevice || v.Drives[1].DriveID != "data" || v.Drives[2].DriveID != "cfg" {
		t.Fatalf("drives: %+v", v.Drives)
	}
	if v.Drives[0].PathOnHost != "/shared/base.ext4" || !v.Drives[0].IsReadOnly {
		t.Fatalf("the root disk must be the SHARED base, read-only: %+v", v.Drives[0])
	}
	if v.Drives[1].IsReadOnly || v.Drives[1].PathOnHost != p.data || !v.Drives[2].IsReadOnly {
		t.Fatalf("data disk is writable, config disk is read-only: %+v", v.Drives)
	}
	if v.Vsock.GuestCID != 7 || v.Vsock.UDSPath != p.vsock {
		t.Fatalf("vsock: %+v", v.Vsock)
	}
	if v.MachineConfig.MemSizeMiB != 768 || v.MachineConfig.VCPUCount != 2 {
		t.Fatalf("machine: %+v", v.MachineConfig)
	}
	args := v.BootSource.BootArgs
	if !strings.Contains(args, "nomi.egress=1") || !strings.Contains(args, "nomi.hostname=nomi-a") || !strings.Contains(args, "nomi.base=base.ext4") || strings.Contains(args, " rw ") {
		t.Fatalf("boot args: %s", args)
	}
	if _, err := buildConfig(rt.cfg, p, state{Name: "a", CID: 1, Base: "/b"}); err == nil {
		t.Fatal("CIDs below 3 are reserved and must be refused")
	}
	if _, err := buildConfig(rt.cfg, p, state{Name: "a", CID: 3}); err == nil || !strings.Contains(err.Error(), "older Nomi") {
		t.Fatalf("a computer without a base must be refused with an explanation, got %v", err)
	}
}

func TestCreateDeleteKeepsDataPurgeRemovesIt(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	c, err := rt.Create(ctx, spec("a"))
	if err != nil {
		t.Fatal(err)
	}
	if c.State != runtime.StateCreated || c.Image != "nomi-guest:dev" {
		t.Fatalf("%+v", c)
	}
	p := rt.paths("a")
	if _, err := os.Stat(p.rootfs); err == nil {
		t.Fatal("no per-computer root disk copy may be made (the base is shared and read-only)")
	}
	st, _ := rt.loadState("a")
	if st.Base == "" || readAt(t, st.Base, 4096, 11) != "BASE-ROOTFS" {
		t.Fatalf("state must point at the shared base: %+v", st)
	}
	if _, err := rt.Create(ctx, spec("a")); !errors.Is(err, runtime.ErrExists) {
		t.Fatalf("got %v", err)
	}
	writeAt(t, p.data, 8<<20, "WORKSPACE-MARKER") // stand-in for agent files and overlay data

	if err := rt.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Inspect(ctx, "a"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("deleted computer must be gone: %v", err)
	}
	for _, gone := range []string{p.cfg, p.state} {
		if _, err := os.Stat(gone); err == nil {
			t.Fatalf("%s should be removed on delete", gone)
		}
	}
	if readAt(t, p.data, 8<<20, 16) != "WORKSPACE-MARKER" {
		t.Fatal("delete must KEEP the data disk")
	}
	if _, err := rt.Create(ctx, spec("a")); err != nil { // recreating restores the files
		t.Fatal(err)
	}
	if readAt(t, p.data, 8<<20, 16) != "WORKSPACE-MARKER" {
		t.Fatal("recreating must reuse the existing data disk")
	}
	rt.Delete(ctx, "a")
	if err := rt.Purge(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.dir); err == nil {
		t.Fatal("purge must remove everything")
	}
}

func TestDataDiskIsAValidExt4AndConfigDiskCarriesOnlyThePublicCA(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	ca := filepath.Join(t.TempDir(), "ca.crt")
	os.WriteFile(ca, []byte("-----BEGIN CERTIFICATE-----\nPUBLIC\n-----END CERTIFICATE-----\n"), 0o644)
	s := spec("a")
	s.CAFile = ca
	if _, err := rt.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	p := rt.paths("a")
	out, err := exec.Command("sh", "-c", "debugfs -R 'stats' "+p.data+" 2>&1 | head -3").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Filesystem") {
		t.Fatalf("data disk is not a valid ext4: %s", out)
	}
	ls, _ := exec.Command("debugfs", "-R", "ls -l /", p.cfg).CombinedOutput()
	if !strings.Contains(string(ls), "ca.crt") {
		t.Fatalf("config disk must contain ca.crt: %s", ls)
	}
	cat, _ := exec.Command("debugfs", "-R", "cat /ca.crt", p.cfg).Output()
	if !strings.Contains(string(cat), "PUBLIC") {
		t.Fatalf("ca.crt content: %q", cat)
	}
	if allocatedBytes(p.data) > 8<<20 {
		t.Fatalf("the data disk must be sparse, allocated %d", allocatedBytes(p.data))
	}
}

func TestCIDsAreUniqueAndReused(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	cid := func(n string) uint32 { st, _ := rt.loadState(n); return st.CID }
	for _, n := range []string{"a", "b", "c"} {
		if _, err := rt.Create(ctx, spec(n)); err != nil {
			t.Fatal(err)
		}
	}
	if cid("a") != 3 || cid("b") != 4 || cid("c") != 5 {
		t.Fatalf("%d %d %d", cid("a"), cid("b"), cid("c"))
	}
	rt.Delete(ctx, "b")
	rt.Create(ctx, spec("d"))
	if cid("d") != 4 {
		t.Fatalf("a freed CID should be reused, got %d", cid("d"))
	}
}

func TestStartFailureExplainsWhy(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	rt.Create(ctx, spec("a"))
	t.Setenv("FAKE_FC_FAIL", "1")
	err := rt.Start(ctx, "a")
	if err == nil || !strings.Contains(err.Error(), "/dev/kvm") {
		t.Fatalf("the VMM's own error must reach the user, got %v", err)
	}
	if c, _ := rt.Inspect(ctx, "a"); c.State == runtime.StateRunning {
		t.Fatal("a computer whose VMM died must not look running")
	}
}

func TestStartStopLifecycleAndForcedKill(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	rt.Create(ctx, spec("a"))
	if err := rt.Start(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	c, _ := rt.Inspect(ctx, "a")
	if c.State != runtime.StateRunning {
		t.Fatalf("%+v", c)
	}
	cfgJSON, _ := os.ReadFile(rt.paths("a").vmjson)
	if !strings.Contains(string(cfgJSON), "guest_cid") {
		t.Fatal("VM config must be written before starting")
	}
	if err := rt.Start(ctx, "a"); err != nil { // idempotent
		t.Fatal(err)
	}
	pid, _ := rt.pid("a")
	start := time.Now()
	if err := rt.Stop(ctx, "a"); err != nil { // no API server: falls back to kill after the timeout
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("stop took too long")
	}
	if syscall.Kill(pid, 0) == nil {
		if b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); !strings.Contains(string(b), ") Z ") {
			t.Fatal("the VMM process is still running after Stop")
		}
	}
	if c, _ := rt.Inspect(ctx, "a"); c.State != runtime.StateStopped {
		t.Fatalf("%+v", c)
	}
	if err := rt.Stop(ctx, "a"); err != nil {
		t.Fatal("stopping a stopped computer must be a no-op")
	}
	if _, err := rt.Inspect(ctx, "ghost"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatal(err)
	}
}

// serveFakeAPI answers the VMM API on fc.sock and records requests. On
// SendCtrlAltDel it "powers off" by killing the fake VMM, like a real guest would.
func serveFakeAPI(t *testing.T, rt *Runtime, name string) *[]string {
	t.Helper()
	reqs := &[]string{}
	p := rt.paths(name)
	os.Remove(p.api)
	ln, err := net.Listen("unix", p.api)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*reqs = append(*reqs, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(b)))
		if strings.Contains(string(b), "SendCtrlAltDel") {
			if pid, ok := rt.pid(name); ok {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		w.WriteHeader(204)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return reqs
}

func TestGracefulStopSendsCtrlAltDelAndPauseResumeUseTheAPI(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	rt.Create(ctx, spec("a"))
	rt.Start(ctx, "a")
	reqs := serveFakeAPI(t, rt, "a") // after Start: Start removes a stale API socket
	if err := rt.Pause(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := rt.Resume(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := rt.Stop(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("a guest that powers off must not wait for the kill timeout")
	}
	got := strings.Join(*reqs, "\n")
	for _, want := range []string{`PATCH /vm {"state":"Paused"}`, `PATCH /vm {"state":"Resumed"}`, `PUT /actions {"action_type":"SendCtrlAltDel"}`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing API call %q in:\n%s", want, got)
		}
	}
}

// fakeVMM plays the part of Firecracker's vsock proxy: it accepts a unix
// connection, performs the "CONNECT <port>" handshake, then serves the REAL
// guest agent HTTP handler on the stream.
func fakeVMM(t *testing.T, rt *Runtime, name string) {
	t.Helper()
	p := rt.paths(name)
	os.Remove(p.vsock)
	ln, err := net.Listen("unix", p.vsock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	h := guest.NewServer(slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir(), ":99").Handler()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				br := bufio.NewReader(c)
				line, _ := br.ReadString('\n')
				if line != fmt.Sprintf("CONNECT %d\n", guest.VsockControlPort) {
					fmt.Fprintf(c, "NOPE\n")
					c.Close()
					return
				}
				fmt.Fprintf(c, "OK 1073741824\n")
				l := &singleConnListener{ch: make(chan net.Conn, 1), done: make(chan struct{})}
				l.ch <- &bufConn{Conn: c, r: br, l: l}
				(&http.Server{Handler: h}).Serve(l)
			}()
		}
	}()
}

type singleConnListener struct {
	ch   chan net.Conn
	done chan struct{}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *singleConnListener) Close() error   { return nil }
func (l *singleConnListener) Addr() net.Addr { return &net.UnixAddr{} }

type bufConn struct {
	net.Conn
	r *bufio.Reader
	l *singleConnListener
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *bufConn) Close() error               { close(c.l.done); return c.Conn.Close() }

func TestCallSpeaksTheGuestProtocolOverTheVsockHandshake(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	rt.Create(ctx, spec("a"))
	fakeVMM(t, rt, "a")

	out, err := rt.Call(ctx, "a", "exec", []byte(`{"argv":["echo","over vsock"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var resp guest.ExecResponse
	json.Unmarshal(out, &resp)
	if resp.Stdout != "over vsock\n" || resp.ExitCode != 0 {
		t.Fatalf("%+v", resp)
	}
	// guest-side validation errors come back as GuestError (HTTP 4xx)
	_, err = rt.Call(ctx, "a", "exec", []byte(`{"argv":[]}`))
	var ge *runtime.GuestError
	if !errors.As(err, &ge) || !strings.Contains(ge.Msg, "argv") {
		t.Fatalf("want GuestError, got %v", err)
	}
	// concurrent calls each get their own vsock connection
	errc := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() { _, err := rt.Call(ctx, "a", "ping", []byte("{}")); errc <- err }()
	}
	for i := 0; i < 8; i++ {
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
	}
	// no VMM listening: a clear "not running" error, quickly
	start := time.Now()
	_, err = rt.Call(ctx, "ghost", "ping", []byte("{}"))
	if err == nil || !strings.Contains(err.Error(), "not running") || time.Since(start) > 4*time.Second {
		t.Fatalf("got %v after %v", err, time.Since(start))
	}
}

func TestCallRejectsAFailedHandshake(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	rt.Create(ctx, spec("a"))
	p := rt.paths("a")
	ln, _ := net.Listen("unix", p.vsock)
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			bufio.NewReader(c).ReadString('\n')
			c.Close() // the guest agent is not listening yet: the VMM drops the connection
		}
	}()
	if _, err := rt.Call(ctx, "a", "ping", []byte("{}")); err == nil {
		t.Fatal("a refused vsock connection must be an error (the manager retries until ready)")
	}
}

func TestSnapshotRestoreRoundTrip(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	s := spec("a")
	rt.Create(ctx, s)
	p := rt.paths("a")
	writeAt(t, p.data, 9<<20, "DATA-V1")
	if err := rt.Snapshot(ctx, "a", "good"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := rt.SnapshotExists(ctx, "a", "good"); !ok {
		t.Fatal("snapshot must exist")
	}
	entries, _ := os.ReadDir(rt.snapDir("a", "good"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "base,data.ext4" {
		t.Fatalf("a snapshot is the data disk plus a base reference, nothing else: %v", names)
	}
	writeAt(t, p.data, 9<<20, "DATA-V2")
	if err := rt.Restore(ctx, s, "good"); err != nil {
		t.Fatal(err)
	}
	if readAt(t, p.data, 9<<20, 7) != "DATA-V1" {
		t.Fatal("data disk was not restored")
	}
	rt.Start(ctx, "a") // restoring a running computer stops it first
	if err := rt.Restore(ctx, s, "good"); err != nil {
		t.Fatal(err)
	}
	if c, _ := rt.Inspect(ctx, "a"); c.State == runtime.StateRunning {
		t.Fatal("Restore must leave the computer stopped")
	}
	if err := rt.DeleteSnapshot(ctx, "a", "good"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := rt.SnapshotExists(ctx, "a", "good"); ok {
		t.Fatal("snapshot not deleted")
	}
	if err := rt.DeleteSnapshot(ctx, "a", "good"); !errors.Is(err, runtime.ErrNoSnapshot) {
		t.Fatal(err)
	}
	if err := rt.Restore(ctx, s, "good"); !errors.Is(err, runtime.ErrNoSnapshot) {
		t.Fatal(err)
	}
}

func TestSnapshotsSurviveDeleteAndRestoreRebuildsADeletedComputer(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	s := spec("a")
	rt.Create(ctx, s)
	p := rt.paths("a")
	writeAt(t, p.data, 9<<20, "KEEP-ME")
	rt.Snapshot(ctx, "a", "cp")
	rt.Delete(ctx, "a") // keeps snapshots and data
	if err := rt.Restore(ctx, s, "cp"); err != nil {
		t.Fatalf("restore after delete: %v", err)
	}
	if c, err := rt.Inspect(ctx, "a"); err != nil || c.State != runtime.StateCreated {
		t.Fatalf("%+v %v", c, err)
	}
	if readAt(t, p.data, 9<<20, 7) != "KEEP-ME" {
		t.Fatal("data not restored")
	}
}

func TestCopySparseKeepsContentAndHoles(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	f, _ := os.Create(src)
	f.Truncate(16<<20 + 123) // not a multiple of the block size
	f.WriteAt([]byte("head"), 0)
	f.WriteAt([]byte("middle"), 7<<20+5)
	f.WriteAt([]byte("tail!"), 16<<20+118)
	f.Close()
	dst := filepath.Join(dir, "dst")
	if err := copySparse(src, dst); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(src)
	b, _ := os.ReadFile(dst)
	if !bytes.Equal(a, b) {
		t.Fatal("content differs")
	}
	if allocatedBytes(dst) > 4<<20 {
		t.Fatalf("holes not preserved: %d bytes allocated", allocatedBytes(dst))
	}
	if _, err := os.Stat(dst + ".tmp"); err == nil {
		t.Fatal("temporary file left behind")
	}
	if err := copySparse(filepath.Join(dir, "missing"), dst); err == nil {
		t.Fatal("expected an error")
	}
}

func TestEgressOverTheVsockSocket(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	dir := rt.cfg.Dir
	rulesDir, logs := filepath.Join(dir, "egress"), filepath.Join(dir, "egress", "logs")
	os.MkdirAll(logs, 0o700)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	rules, _ := json.Marshal(egress.Rules{Agents: map[string]egress.AgentRules{"a": {Allow: []string{"localhost"}, Ports: []int{port}}}})
	os.WriteFile(filepath.Join(rulesDir, "rules.json"), rules, 0o600)

	if _, err := rt.AgentNetwork(ctx, "a"); err == nil {
		t.Fatal("AgentNetwork before EnsureEgress must fail clearly")
	}
	if err := rt.EnsureEgress(ctx, runtime.EgressSpec{RulesDir: rulesDir, LogsDir: logs, SecretsDir: filepath.Join(dir, "secrets")}); err != nil {
		t.Fatal(err)
	}
	if err := rt.EnsureEgress(ctx, runtime.EgressSpec{RulesDir: rulesDir, LogsDir: logs}); err != nil { // idempotent
		t.Fatal(err)
	}
	subnet, err := rt.AgentNetwork(ctx, "a")
	if err != nil || subnet != "" {
		t.Fatalf("a VM has no subnet: %q %v", subnet, err)
	}
	sock := rt.paths("a").proxySock
	if !strings.HasSuffix(sock, fmt.Sprintf("vsock.sock_%d", guest.VsockProxyPort)) {
		t.Fatalf("the VMM maps guest vsock port %d to <uds>_%d: %s", guest.VsockProxyPort, guest.VsockProxyPort, sock)
	}
	// Unblocking loopback for the test only: the production block list stays on.
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "CONNECT localhost:%d HTTP/1.1\r\nHost: localhost:%d\r\n\r\n", port, port)
	line, _ := bufio.NewReader(c).ReadString('\n')
	c.Close()
	if !strings.Contains(line, "403") { // allowlisted name, but it resolves to loopback => refused by the SSRF block
		t.Fatalf("the proxy's private-address block must apply to VMs too, got %q", line)
	}
	events, _ := os.ReadFile(filepath.Join(logs, "events.jsonl"))
	if !strings.Contains(string(events), `"agent":"a"`) || !strings.Contains(string(events), `"allowed":false`) {
		t.Fatalf("decisions must be logged for the audit tailer: %s", events)
	}
	rt.RemoveEgress("a")
	if _, err := net.Dial("unix", sock); err == nil {
		t.Fatal("a removed computer must not be served")
	}
}

func TestCreateRefusesPathsTooLongForUnixSockets(t *testing.T) {
	rt := newRT(t)
	rt.cfg.Dir = filepath.Join(rt.cfg.Dir, strings.Repeat("d", 90))
	if _, err := rt.Create(context.Background(), spec("a")); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("got %v", err)
	}
}

func TestBuildScriptPreservesOwnershipAndExcludesPseudoFilesystems(t *testing.T) {
	s := buildScript(2560, 1000, 1000)
	for _, want := range []string{"mke2fs", "-d /r", "2560M", "chown 1000:1000", "--exclude='./dev/*'", "--exclude='./proc/*'", "/r/etc/nomi-ca", "chmod 1777 /r/tmp"} {
		if !strings.Contains(s, want) {
			t.Errorf("build script missing %q", want)
		}
	}
}

func TestCapabilitiesAndEmptyList(t *testing.T) {
	rt := newRT(t)
	if rt.Capabilities().HostVolumes {
		t.Fatal("microVM data lives on VM disks, not host directories")
	}
	if cs, err := rt.List(context.Background()); err != nil || len(cs) != 0 {
		t.Fatalf("%v %v", cs, err)
	}
	rt.Create(context.Background(), spec("a"))
	rt.Create(context.Background(), spec("b"))
	if cs, _ := rt.List(context.Background()); len(cs) != 2 {
		t.Fatalf("%+v", cs)
	}
}

// TestBuildBaseFromDockerImage builds a real root filesystem from the guest
// Docker image and inspects it. Opt-in (needs Docker and takes about a minute):
//
//	NOMI_LIVE_DOCKER=1 go test -run TestBuildBaseFromDockerImage -v ./internal/runtime/firecracker
func TestBuildBaseFromDockerImage(t *testing.T) {
	if os.Getenv("NOMI_LIVE_DOCKER") != "1" {
		t.Skip("set NOMI_LIVE_DOCKER=1 to run")
	}
	dir, _ := os.MkdirTemp("", "nmfc")
	t.Cleanup(func() { os.RemoveAll(dir) })
	rt := New(context.Background(), Config{Dir: dir, Docker: "docker", UID: os.Getuid(), GID: os.Getgid()})
	ctx := context.Background()
	start := time.Now()
	path, err := rt.ensureBase(ctx, "nomi-guest:dev")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("built %s in %v (%d MiB allocated)", filepath.Base(path), time.Since(start).Round(time.Second), allocatedBytes(path)>>20)

	dbg := func(cmd string) string {
		out, _ := exec.Command("debugfs", "-R", cmd, path).CombinedOutput()
		return string(out)
	}
	if st := dbg("stat /etc/passwd"); !strings.Contains(st, "User:     0   Group:     0") {
		t.Errorf("/etc/passwd must be owned by root, got:\n%s", firstLines(st, 4))
	}
	if st := dbg("stat /home/agent/workspace"); !strings.Contains(st, "User:  1000   Group:  1000") {
		t.Errorf("/home/agent/workspace must be owned by the agent user:\n%s", firstLines(st, 4))
	}
	for _, f := range []string{"/usr/local/bin/nomi-guestd", "/usr/bin/chromium", "/usr/bin/Xvfb", "/usr/bin/certutil", "/etc/nomi-ca", "/mnt/data"} {
		if out := dbg("stat " + f); strings.Contains(out, "File not found") {
			t.Errorf("%s missing from the root filesystem", f)
		}
	}
	if out := dbg("ls /dev"); strings.Count(out, "\n") > 6 {
		t.Errorf("/dev should be empty (devtmpfs is mounted at boot):\n%s", out)
	}
	if st := dbg("stat /tmp"); !strings.Contains(st, "Mode:  01777") {
		t.Errorf("/tmp must be 1777:\n%s", firstLines(st, 3))
	}
	if _, err := os.Readlink(filepath.Join(rt.baseDir(), "latest.ext4")); err != nil {
		t.Errorf("latest.ext4 link missing: %v", err)
	}
	// second call is a cache hit
	t0 := time.Now()
	if p2, err := rt.ensureBase(ctx, "nomi-guest:dev"); err != nil || p2 != path || time.Since(t0) > 5*time.Second {
		t.Errorf("cache miss: %v %v", err, time.Since(t0))
	}
	// and a computer created from it boots from a copy, leaving the base alone
	rt.cfg.DataMB = 16
	if _, err := rt.Create(ctx, runtime.Spec{Name: "a", Image: "nomi-guest:dev", ProxyPort: 3200}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Purge(ctx, "a") })
}

func firstLines(s string, n int) string {
	l := strings.Split(s, "\n")
	if len(l) > n {
		l = l[:n]
	}
	return strings.Join(l, "\n")
}

func TestComputersShareOneReadOnlyBaseAndCreationCopiesNothing(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	start := time.Now()
	for _, n := range []string{"a", "b", "c"} {
		if _, err := rt.Create(ctx, spec(n)); err != nil {
			t.Fatal(err)
		}
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("creating computers must be near-instant, took %v", time.Since(start))
	}
	var bases []string
	for _, n := range []string{"a", "b", "c"} {
		st, _ := rt.loadState(n)
		bases = append(bases, st.Base)
		cfgJSON, _ := buildConfig(rt.cfg, rt.paths(n), st)
		var v vmConfig
		json.Unmarshal(cfgJSON, &v)
		if v.Drives[0].PathOnHost != st.Base || !v.Drives[0].IsReadOnly {
			t.Fatalf("%s: root drive %+v", n, v.Drives[0])
		}
		if _, err := os.Stat(rt.paths(n).rootfs); err == nil {
			t.Fatalf("%s has its own root disk copy", n)
		}
		if allocatedBytes(rt.paths(n).dir+"/data.ext4") > 8<<20 {
			t.Fatalf("%s: new computers must start tiny", n)
		}
	}
	if bases[0] != bases[1] || bases[1] != bases[2] {
		t.Fatalf("all computers must share one base image: %v", bases)
	}
}

func TestPruneKeepsBasesUsedByComputersOrSnapshotsAndRemovesTheRest(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	dir := rt.baseDir()
	mk := func(n string) string {
		p := filepath.Join(dir, n)
		os.WriteFile(p, []byte("x"), 0o600)
		return p
	}
	rt.Create(ctx, spec("a")) // Create itself prunes, so make the files after it
	used, snapOnly, orphan := mk("used.ext4"), mk("snaponly.ext4"), mk("orphan.ext4")
	st, _ := rt.loadState("a")
	st.Base = used
	rt.saveState(st)
	// a snapshot (of a computer that may since have moved to another base) pins its base
	os.MkdirAll(rt.snapDir("a", "old"), 0o700)
	os.WriteFile(filepath.Join(rt.snapDir("a", "old"), "base"), []byte(snapOnly), 0o600)

	rt.baseMu.Lock()
	rt.pruneBasesLocked()
	rt.baseMu.Unlock()
	for name, want := range map[string]bool{used: true, snapOnly: true, orphan: false} {
		if _, err := os.Stat(name); (err == nil) != want {
			t.Errorf("%s: exists=%v, want %v", filepath.Base(name), err == nil, want)
		}
	}
	// once the snapshot is deleted its base is released
	if err := rt.DeleteSnapshot(ctx, "a", "old"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(snapOnly); err == nil {
		t.Fatal("a base no longer referenced by anything must be pruned")
	}
	if _, err := os.Stat(used); err != nil {
		t.Fatal("a base used by a computer must never be pruned")
	}
}

// The release bundle ships one prebuilt base and no Docker to rebuild it. Deleting the last
// computer must not remove it, or no further computer can be created.
func TestPruneKeepsTheCurrentBaseWhenNoComputerUsesIt(t *testing.T) {
	rt := newRT(t)
	dir := rt.baseDir()
	bundle := filepath.Join(dir, "bundle-1.2.3.ext4")
	older := filepath.Join(dir, "bundle-1.0.0.ext4")
	for _, p := range []string{bundle, older} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Remove(filepath.Join(dir, "latest.ext4")) // the test runtime starts with one
	if err := os.Symlink("bundle-1.2.3.ext4", filepath.Join(dir, "latest.ext4")); err != nil {
		t.Fatal(err)
	}
	rt.baseMu.Lock()
	rt.pruneBasesLocked()
	rt.baseMu.Unlock()
	if _, err := os.Stat(bundle); err != nil {
		t.Fatal("the base latest.ext4 points to must not be pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "latest.ext4")); err != nil {
		t.Fatal("latest.ext4 must still resolve")
	}
	if _, err := os.Stat(older); err == nil {
		t.Fatal("an older base that nothing uses is still pruned")
	}
}

func TestRestoreReturnsToTheBaseTheSnapshotWasTakenOn(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	s := spec("a")
	rt.Create(ctx, s)
	baseA := filepath.Join(rt.baseDir(), "A.ext4")
	baseB := filepath.Join(rt.baseDir(), "B.ext4")
	os.WriteFile(baseA, []byte("a"), 0o600)
	os.WriteFile(baseB, []byte("b"), 0o600)
	st, _ := rt.loadState("a")
	st.Base = baseA
	rt.saveState(st)
	if err := rt.Snapshot(ctx, "a", "cp"); err != nil {
		t.Fatal(err)
	}
	st.Base = baseB // the guest image was rebuilt and the computer moved to the new base
	rt.saveState(st)

	if err := rt.Restore(ctx, s, "cp"); err != nil {
		t.Fatal(err)
	}
	if got, _ := rt.loadState("a"); got.Base != baseA {
		t.Fatalf("an overlay is only valid on the base it was made against: restored base %s", got.Base)
	}
	// if that base is gone the snapshot cannot be used, and the computer is left alone
	os.Remove(baseA)
	st.Base = baseB
	rt.saveState(st)
	if err := rt.Restore(ctx, s, "cp"); !errors.Is(err, runtime.ErrNoSnapshot) {
		t.Fatalf("got %v", err)
	}
	if got, _ := rt.loadState("a"); got.Base != baseB {
		t.Fatal("a failed restore must not change the computer")
	}
}

func TestStartRefusesComputersFromBeforeSharedBases(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	rt.Create(ctx, spec("a"))
	st, _ := rt.loadState("a")
	st.Base = ""
	rt.saveState(st)
	if err := rt.Start(ctx, "a"); err == nil || !strings.Contains(err.Error(), "older Nomi") {
		t.Fatalf("got %v", err)
	}
	st.Base = filepath.Join(rt.baseDir(), "vanished.ext4")
	rt.saveState(st)
	if err := rt.Start(ctx, "a"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("a missing base must be reported, got %v", err)
	}
}

func TestStreamOpensARealShellOverTheVsockHandshake(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	rt.Create(ctx, spec("a"))
	fakeVMM(t, rt, "a") // serves the REAL guest agent handler behind the CONNECT handshake

	rwc, err := rt.Stream(ctx, "a", "pty", url.Values{"cols": {"100"}, "rows": {"30"}, "term": {"xterm"}})
	if err != nil {
		t.Fatal(err)
	}
	defer rwc.Close()
	guest.WriteFrame(rwc, guest.FrameData, []byte("echo via-$((20+22)); stty size; exit 7\n"))
	var out strings.Builder
	code := int32(-1)
	for {
		typ, p, err := guest.ReadFrame(rwc)
		if err != nil {
			break
		}
		if typ == guest.FrameData {
			out.Write(p)
		}
		if typ == guest.FrameExit {
			code, _ = guest.ParseExit(p)
			break
		}
	}
	if !strings.Contains(out.String(), "via-42") || !strings.Contains(out.String(), "30 100") || code != 7 {
		t.Fatalf("exit=%d output=%q", code, out.String())
	}

	// the guest's refusals arrive as GuestError
	_, err = rt.Stream(ctx, "a", "pty", url.Values{"term": {"bad term!"}})
	var ge *runtime.GuestError
	if !errors.As(err, &ge) || !strings.Contains(ge.Msg, "term") {
		t.Fatalf("want GuestError about term, got %v", err)
	}
	// and a computer that is not running is reported as such, quickly
	if _, err := rt.Stream(ctx, "ghost", "pty", nil); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("got %v", err)
	}
}

func TestParseProcStat(t *testing.T) {
	// fields after the command name: state ppid pgrp session tty tpgid flags minflt cminflt majflt cmajflt utime stime
	line := "123 (firecracker-fake) S 1 123 123 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 1 0 5000 1000000 100 18446744073709551615"
	if got, err := parseProcStat([]byte(line)); err != nil || got != 300 {
		t.Fatalf("%d %v", got, err)
	}
	// a command name containing spaces and parentheses must not shift the fields
	tricky := "9 (evil) name (x)) R 1 9 9 0 -1 0 0 0 0 0 7 3 0 0 20 0 1 0 1 1 1 1"
	if got, err := parseProcStat([]byte(tricky)); err != nil || got != 10 {
		t.Fatalf("%d %v", got, err)
	}
	for _, bad := range []string{"", "no parens", "1 (x) S 1 2", "1 (x) S 1 1 1 0 -1 0 0 0 0 0 a b"} {
		if _, err := parseProcStat([]byte(bad)); err == nil {
			t.Errorf("%q must be an error", bad)
		}
	}
}

func TestStatsMeasuresARealProcess(t *testing.T) {
	rt := newRT(t)
	ctx := context.Background()
	t.Setenv("FAKE_FC_BUSY", "1") // the fake VMM burns one core
	s := spec("busy")
	s.MemoryMB = 512
	rt.Create(ctx, s)
	rt.Create(ctx, spec("idle"))
	if st, _ := rt.Stats(ctx); len(st) != 0 {
		t.Fatalf("computers that are not running have no stats: %+v", st)
	}
	if err := rt.Start(ctx, "busy"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_FC_BUSY", "")
	if err := rt.Start(ctx, "idle"); err != nil {
		t.Fatal(err)
	}
	first, err := rt.Stats(ctx)
	if err != nil || len(first) != 2 {
		t.Fatalf("%v %+v", err, first)
	}
	time.Sleep(700 * time.Millisecond)
	second, _ := rt.Stats(ctx)
	by := map[string]runtime.ComputerStats{}
	for _, c := range second {
		by[c.Name] = c
	}
	if c := by["busy"]; c.CPUPercent < 50 || c.CPUPercent > 130 {
		t.Fatalf("a process spinning one core should read about 100%%, got %.1f", c.CPUPercent)
	}
	if c := by["idle"]; c.CPUPercent > 20 {
		t.Fatalf("a sleeping process should read near 0%%, got %.1f", c.CPUPercent)
	}
	if by["busy"].MemBytes == 0 || by["busy"].MemLimit != 512<<20 || by["idle"].MemLimit != uint64(rt.cfg.MemoryMB)<<20 {
		t.Fatalf("memory fields: %+v %+v", by["busy"], by["idle"])
	}
	rt.Stop(ctx, "busy")
	rt.Stop(ctx, "idle")
	if st, _ := rt.Stats(ctx); len(st) != 0 {
		t.Fatalf("stopped computers must disappear: %+v", st)
	}
	rt.cpuMu.Lock()
	n := len(rt.cpuLast)
	rt.cpuMu.Unlock()
	if n != 0 {
		t.Fatal("readings for gone computers must be forgotten")
	}
}

// Without Docker (a release-bundle install) the base is "latest.ext4", a link
// that a later install moves. A computer must pin the real file instead.
func TestComputerPinsTheRealBaseNotTheMovingLatestLink(t *testing.T) {
	rt := newRT(t)
	dir := rt.baseDir()
	v1 := filepath.Join(dir, "bundle-1.ext4")
	if err := os.Rename(filepath.Join(dir, "latest.ext4"), v1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bundle-1.ext4", filepath.Join(dir, "latest.ext4")); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Create(context.Background(), spec("a")); err != nil {
		t.Fatal(err)
	}
	st, err := rt.loadState("a")
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.EvalSymlinks(v1); st.Base != want {
		t.Fatalf("computer pinned %q, want the real file %q", st.Base, want)
	}
}

// fakeVMMPorts is fakeVMM with a handler per vsock port; ports without one are refused.
func fakeVMMPorts(t *testing.T, rt *Runtime, name string, hs map[uint32]http.Handler) {
	t.Helper()
	p := rt.paths(name)
	os.Remove(p.vsock)
	ln, err := net.Listen("unix", p.vsock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				br := bufio.NewReader(c)
				line, _ := br.ReadString('\n')
				var port uint32
				fmt.Sscanf(line, "CONNECT %d\n", &port)
				h, ok := hs[port]
				if !ok {
					fmt.Fprintf(c, "NOPE\n")
					c.Close()
					return
				}
				fmt.Fprintf(c, "OK 1073741824\n")
				l := &singleConnListener{ch: make(chan net.Conn, 1), done: make(chan struct{})}
				l.ch <- &bufConn{Conn: c, r: br, l: l}
				(&http.Server{Handler: h}).Serve(l)
			}()
		}
	}()
}

func TestBrowserRequestsUseTheBrowserServiceWhenTheGuestHasOne(t *testing.T) {
	rt := newRT(t)
	who := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, `{"served_by":%q}`, name) })
	}
	ctx := context.Background()
	rt.Create(ctx, spec("a"))
	fakeVMMPorts(t, rt, "a", map[uint32]http.Handler{guest.VsockControlPort: who("agent"), guest.VsockBrowserPort: who("browser-service")})
	for method, want := range map[string]string{"browser": "browser-service", "screenshot": "browser-service", "exec": "agent", "files/read": "agent"} {
		out, err := rt.Call(ctx, "a", method, []byte("{}"))
		if err != nil || !strings.Contains(string(out), want) {
			t.Errorf("%s: got %s, %v; want it served by %s", method, out, err, want)
		}
	}
}

func TestBrowserRequestsFallBackToTheAgentOnOlderGuestImages(t *testing.T) {
	rt := newRT(t)
	rt.Create(context.Background(), spec("a"))
	fakeVMMPorts(t, rt, "a", map[uint32]http.Handler{guest.VsockControlPort: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"served_by":"agent"}`) })})
	out, err := rt.Call(context.Background(), "a", "browser", []byte("{}"))
	if err != nil || !strings.Contains(string(out), "agent") {
		t.Fatalf("an image without a browser service must still work: %s %v", out, err)
	}
}
