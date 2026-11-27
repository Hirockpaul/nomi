package guest

import (
	"context"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseCmdline(t *testing.T) {
	o := ParseCmdline("console=ttyS0 root=/dev/vda rw nomi.hostname=nomi-a nomi.egress=1 -- init")
	if o.Hostname != "nomi-a" || !o.Egress {
		t.Fatalf("%+v", o)
	}
	if o := ParseCmdline("nomi.egress=0 quiet"); o.Egress || o.Hostname != "" {
		t.Fatalf("%+v", o)
	}
	if o := ParseCmdline("nomi.egress=yes"); o.Egress {
		t.Fatal("only 1 enables egress")
	}
}

func TestBootArgs(t *testing.T) {
	a := BootArgs("nomi-a", "abc123.ext4", true)
	for _, want := range []string{"root=/dev/vda", "init=/usr/local/bin/nomi-guestd", "nomi.hostname=nomi-a", "nomi.egress=1", "pci=off", "-- init"} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %q in %s", want, a)
		}
	}
	if strings.Contains(BootArgs("x", "b.ext4", false), "nomi.egress") {
		t.Fatal("no egress flag without egress")
	}
	if strings.Contains(a, "ip=") || strings.Contains(a, "eth0") {
		t.Fatalf("the computer must have no network configuration: %s", a)
	}
	if o := ParseCmdline(a); o.Hostname != "nomi-a" || !o.Egress || o.Base != "abc123.ext4" {
		t.Fatalf("round trip: %+v", o)
	}
}

func TestBootArgsMountTheBaseReadOnly(t *testing.T) {
	a := BootArgs("x", "b.ext4", false)
	fields := strings.Fields(a)
	hasRO, hasRW := false, false
	for _, f := range fields {
		hasRO = hasRO || f == "ro"
		hasRW = hasRW || f == "rw"
	}
	if !hasRO || hasRW {
		t.Fatalf("the shared base image must be mounted read-only: %s", a)
	}
}

func TestOverlayOptions(t *testing.T) {
	got := OverlayOptions("/lo", "/up", "/wk")
	if got != "lowerdir=/lo,upperdir=/up,workdir=/wk" {
		t.Fatal(got)
	}
	// the writable layers must live on the data disk, never on the shared base or a tmpfs
	for _, p := range []string{OverlayUp, OverlayWork} {
		if !strings.HasPrefix(p, DataMount+"/") {
			t.Fatalf("%s must be on the data disk", p)
		}
	}
	if !strings.HasPrefix(OverlayUp, OverlayDir) || !strings.HasPrefix(OverlayWork, OverlayDir) {
		t.Fatal("upper and work must share one directory (and so one filesystem)")
	}
	if strings.HasPrefix(NewRoot, DataMount) || !strings.HasPrefix(NewRoot, StageDir) || !strings.HasPrefix(LowerBind, StageDir) {
		t.Fatal("staging paths must be on the tmpfs")
	}
}

func TestStage1BuildsOnlyWhatIsNeededToReachTheDataDisk(t *testing.T) {
	plan := Stage1Plan()
	idx := map[string]int{}
	for i, m := range plan {
		idx[m.Target] = i
	}
	for _, p := range []string{"/proc", "/sys", StageDir, DataMount} {
		if _, ok := idx[p]; !ok {
			t.Fatalf("stage 1 must mount %s", p)
		}
	}
	for _, m := range plan {
		if m.Target == "/tmp" || strings.HasPrefix(m.Target, "/home/") || m.Target == "/etc/nomi-ca" {
			t.Fatalf("%s belongs in stage 2 (the real root)", m.Target)
		}
	}
	if plan[idx[DataMount]].Flags&msNosuid == 0 || plan[idx[DataMount]].FSType != "ext4" {
		t.Fatal("data disk must be ext4 and nosuid")
	}
}

func TestMovedMountsAreTheOnesStage2DependsOn(t *testing.T) {
	moved := map[string]bool{}
	for _, m := range MovedMounts() {
		moved[m] = true
	}
	// everything stage 1 mounted that stage 2 still needs must be carried over, in order
	for _, want := range []string{"/proc", "/sys", "/dev", DataMount} {
		if !moved[want] {
			t.Errorf("%s must be moved into the new root", want)
		}
	}
	if moved[StageDir] {
		t.Fatal("the staging tmpfs must NOT be moved (it contains the new root: that would be a mount into itself)")
	}
	// and no stage 2 mount may be duplicated from the moved set
	for _, m := range Stage2Plan() {
		if moved[m.Target] {
			t.Errorf("stage 2 would re-mount %s", m.Target)
		}
	}
}

func TestStage2PlanOrderAndSafety(t *testing.T) {
	plan := Stage2Plan()
	idx := map[string]int{}
	for i, m := range plan {
		idx[m.Target] = i
	}
	for _, p := range []string{"/dev/pts", "/dev/shm", "/tmp", "/run", "/etc/nomi-ca", "/home/agent/workspace", "/home/agent/browser"} {
		if _, ok := idx[p]; !ok {
			t.Fatalf("missing stage 2 mount %s", p)
		}
	}
	cfg := plan[idx["/etc/nomi-ca"]]
	if cfg.Flags&msRdonly == 0 || cfg.Flags&msNoexec == 0 || !cfg.Optional {
		t.Fatalf("the config disk must be read-only, noexec and optional: %+v", cfg)
	}
	if plan[idx["/tmp"]].Mode != 0o1777 || plan[idx["/dev/shm"]].Mode != 0o1777 {
		t.Fatal("/tmp and /dev/shm must be sticky and world-writable")
	}
	for _, b := range []string{"/home/agent/workspace", "/home/agent/browser"} {
		m := plan[idx[b]]
		if m.Flags&msBind == 0 || !strings.HasPrefix(m.Source, DataMount+"/") {
			t.Fatalf("%s must be a bind mount from the data disk: %+v", b, m)
		}
	}
}

func TestChildEnv(t *testing.T) {
	with := strings.Join(ChildEnv(BootOptions{Egress: true}), "\n")
	for _, want := range []string{"HTTP_PROXY=http://127.0.0.1:3128", "https_proxy=http://127.0.0.1:3128", "NO_PROXY=localhost,127.0.0.1", "NOMI_VSOCK=1", "HOME=/home/agent"} {
		if !strings.Contains(with, want) {
			t.Errorf("missing %s", want)
		}
	}
	without := strings.Join(ChildEnv(BootOptions{}), "\n")
	if strings.Contains(without, "PROXY") {
		t.Fatal("no proxy variables without egress")
	}
}

func TestBridgeProxyCopiesBothWaysAndHandlesDialFailure(t *testing.T) {
	// A fake "host proxy": echoes with a prefix.
	hostSide, guestSide := net.Pipe()
	go func() {
		buf := make([]byte, 64)
		n, _ := hostSide.Read(buf)
		hostSide.Write(append([]byte("host:"), buf[:n]...))
		hostSide.Close()
	}()
	ln, err := net.Listen("tcp", "127.0.0.1:0") // bound once and handed over: no window for the port to be taken
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	go BridgeProxy(ctx, ln, func(context.Context) (net.Conn, error) {
		if calls.Add(1) == 1 {
			return guestSide, nil
		}
		return nil, io.ErrClosedPipe
	})
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("hello"))
	c.(*net.TCPConn).CloseWrite()
	got, _ := io.ReadAll(c)
	if string(got) != "host:hello" {
		t.Fatalf("got %q", got)
	}
	// when the host side is unreachable the client connection is closed, not hung
	c2, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c2.Read(make([]byte, 1)); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("a failed upstream dial must close the connection promptly, got %v", err)
	}
}

func TestOverlayLayerOnlyLivesOnTheBaseItWasBuiltOn(t *testing.T) {
	cases := []struct {
		recorded  string
		haveUpper bool
		want      string
		reset     bool
		why       string
	}{
		{"", false, "B.ext4", false, "first boot: nothing to discard"},
		{"B.ext4", true, "B.ext4", false, "same base: keep the layer"},
		{"A.ext4", true, "B.ext4", true, "different base: stale layer must go"},
		{"", true, "B.ext4", true, "layer of unknown origin must go"},
		{"A.ext4", false, "B.ext4", false, "no layer, nothing to reset"},
	}
	for _, c := range cases {
		if got := OverlayNeedsReset(c.recorded, c.haveUpper, c.want); got != c.reset {
			t.Errorf("%s: got %v want %v", c.why, got, c.reset)
		}
	}
	if !strings.HasPrefix(OverlayBaseFile, OverlayDir+"/") {
		t.Fatal("the marker must live inside the overlay directory so it is reset (and snapshotted) together with the layer")
	}
}
