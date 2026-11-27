package docker

import (
	"bufio"
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/Hirockpaul/nomi/internal/runtime"
)

func TestCreateArgsAreHardened(t *testing.T) {
	d := &Docker{uid: 1000, gid: 1000}
	args := d.createArgs(runtime.Spec{Name: "a", Image: "img", WorkspaceDir: "/w", BrowserDir: "/b"})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--network none", "--cap-drop ALL", "--security-opt no-new-privileges",
		"--user 1000:1000", "--hostname nomi-a", "--pids-limit 512", "--memory 2048m", "--init",
		"-v /w:/home/agent/workspace", "-v /b:/home/agent/browser", "--name nomi-a",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	for _, bad := range []string{"--privileged", "docker.sock", "--network host", "--pid host"} {
		if strings.Contains(joined, bad) {
			t.Errorf("unexpected %q", bad)
		}
	}
	if args[len(args)-1] != "img" {
		t.Error("image must be last")
	}
}

func fake(stdout, stderr string, err error) runFunc {
	return func(context.Context, []byte, ...string) ([]byte, []byte, error) {
		return []byte(stdout), []byte(stderr), err
	}
}

func TestInspectNotFoundAndState(t *testing.T) {
	d := &Docker{run: fake("", "Error: No such object: nomi-x", errors.New("exit 1"))}
	if _, err := d.Inspect(context.Background(), "x"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	js := `[{"Name":"/nomi-x","Created":"2026-11-27T10:00:00.5Z","State":{"Status":"exited"},"Config":{"Image":"img","Labels":{"nomi.agent":"x"}}}]`
	d = &Docker{run: fake(js, "", nil)}
	c, err := d.Inspect(context.Background(), "x")
	if err != nil || c.Name != "x" || c.State != runtime.StateStopped || c.CreatedAt.IsZero() {
		t.Fatalf("got %+v %v", c, err)
	}
}

func TestCreateExistsMapped(t *testing.T) {
	d := &Docker{run: fake("", `Conflict. The container name "/nomi-a" is already in use`, errors.New("exit 125"))}
	_, err := d.Create(context.Background(), runtime.Spec{Name: "a"})
	if !errors.Is(err, runtime.ErrExists) {
		t.Fatalf("got %v", err)
	}
}

func TestCallPassesMethodAndStdin(t *testing.T) {
	var gotArgs []string
	var gotStdin []byte
	d := &Docker{run: func(_ context.Context, in []byte, args ...string) ([]byte, []byte, error) {
		gotArgs, gotStdin = args, in
		return []byte(`{"ok":true}`), nil, nil
	}}
	out, err := d.Call(context.Background(), "a", "exec", []byte(`{"argv":["ls"]}`))
	if err != nil || string(out) != `{"ok":true}` {
		t.Fatal(out, err)
	}
	if !slices.Equal(gotArgs, []string{"exec", "-i", "nomi-a", "nomi-guestd", "call", "exec"}) || string(gotStdin) != `{"argv":["ls"]}` {
		t.Fatalf("args=%v stdin=%s", gotArgs, gotStdin)
	}
}

func TestSnapshotAndRestoreCommands(t *testing.T) {
	var calls [][]string
	d := &Docker{uid: 1000, gid: 1000, run: func(_ context.Context, _ []byte, args ...string) ([]byte, []byte, error) {
		calls = append(calls, args)
		return nil, nil, nil
	}}
	ctx := context.Background()
	if err := d.Snapshot(ctx, "a", "cp1"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls[0], " "); got != "commit --pause=false nomi-a nomi-ckpt/a:cp1" {
		t.Fatalf("snapshot: %s", got)
	}
	calls = nil
	if err := d.Restore(ctx, runtime.Spec{Name: "a", Image: "base", WorkspaceDir: "/w", BrowserDir: "/b"}, "cp1"); err != nil {
		t.Fatal(err)
	}
	// image check, remove old container, create from the snapshot image (not the base image)
	if len(calls) != 3 || calls[0][0] != "image" || calls[1][0] != "rm" || calls[2][0] != "create" {
		t.Fatalf("calls: %v", calls)
	}
	if last := calls[2][len(calls[2])-1]; last != "nomi-ckpt/a:cp1" {
		t.Fatalf("restored container must use the snapshot image, got %s", last)
	}
}

func TestRestoreMissingSnapshot(t *testing.T) {
	d := &Docker{run: fake("", "Error: No such image: nomi-ckpt/a:x", errors.New("exit 1"))}
	if err := d.Restore(context.Background(), runtime.Spec{Name: "a"}, "x"); !errors.Is(err, runtime.ErrNoSnapshot) {
		t.Fatalf("got %v", err)
	}
}

func TestNetworkArgs(t *testing.T) {
	d := &Docker{uid: 1000, gid: 1000}
	none := strings.Join(d.createArgs(runtime.Spec{Name: "a", Image: "i"}), " ")
	if !strings.Contains(none, "--network none") || strings.Contains(none, "HTTP_PROXY") {
		t.Fatalf("no proxy port must mean no network: %s", none)
	}
	px := strings.Join(d.createArgs(runtime.Spec{Name: "a", Image: "i", ProxyPort: 3205}), " ")
	for _, want := range []string{"--network nomi-net-a", "HTTP_PROXY=http://nomi-egress:3205", "https_proxy=http://nomi-egress:3205", "NO_PROXY=localhost,127.0.0.1"} {
		if !strings.Contains(px, want) {
			t.Errorf("missing %q in %s", want, px)
		}
	}
	if strings.Contains(px, "--network none") || strings.Contains(px, "--network bridge") || strings.Contains(px, "--network host") {
		t.Fatalf("agent must be only on the internal network: %s", px)
	}
}

func TestIsNoSuchHandlesDockerWordingVariants(t *testing.T) {
	for _, msg := range []string{
		"Error: No such object: nomi-a",
		"error: no such object: nomi-egress",
		"Error response from daemon: No such container: nomi-a",
		"Error response from daemon: network nomi-net-a not found",
		"Error: No such image: x",
	} {
		if !isNoSuch([]byte(msg)) {
			t.Errorf("%q must be treated as not-found", msg)
		}
	}
	if isNoSuch([]byte("Cannot connect to the Docker daemon")) {
		t.Error("daemon connection errors are not 'not found'")
	}
}

func TestCAMountIsReadOnlyAndSecretsAreNeverMountedIntoAgents(t *testing.T) {
	d := &Docker{uid: 1000, gid: 1000}
	args := strings.Join(d.createArgs(runtime.Spec{Name: "a", Image: "i", ProxyPort: 3200, CAFile: "/data/egress/ca/a/ca.crt"}), " ")
	if !strings.Contains(args, "-v /data/egress/ca/a/ca.crt:/etc/nomi-ca/ca.crt:ro") {
		t.Fatalf("CA certificate must be mounted read-only: %s", args)
	}
	for _, bad := range []string{"ca.key", "secrets", "nomi-secrets", "egress/rules"} {
		if strings.Contains(args, bad) {
			t.Fatalf("agent computer must never get %q mounted: %s", bad, args)
		}
	}
	if strings.Contains(strings.Join(d.createArgs(runtime.Spec{Name: "a", Image: "i"}), " "), "nomi-ca") {
		t.Fatal("no CA mount without a CA file")
	}
}

func TestStreamArgsAreBinarySafeAndUntty(t *testing.T) {
	args := streamArgs("a", "pty", url.Values{"cols": {"100"}, "rows": {"30"}, "term": {"xterm"}})
	got := strings.Join(args, " ")
	if got != "exec -i nomi-a nomi-guestd stream pty cols=100&rows=30&term=xterm" {
		t.Fatalf("%s", got)
	}
	for _, a := range args {
		if a == "-t" || a == "-it" || a == "-ti" {
			t.Fatal("the stream carries binary frames, so docker exec must not allocate a tty")
		}
	}
}

func TestReadStreamStatus(t *testing.T) {
	rd := func(s string) *bufio.Reader { return bufio.NewReader(strings.NewReader(s)) }
	if err := readStreamStatus(rd("OK\nrest of the stream")); err != nil {
		t.Fatal(err)
	}
	var ge *runtime.GuestError
	err := readStreamStatus(rd("ERR 429 at most 8 terminals may be open at once\n"))
	if !errors.As(err, &ge) || !strings.Contains(ge.Msg, "at most 8 terminals") || strings.Contains(ge.Msg, "429") {
		t.Fatalf("a refusal must become a GuestError with the guest's message: %v", err)
	}
	for _, bad := range []string{"", "garbage\n", "OKAY\n"} {
		if err := readStreamStatus(rd(bad)); err == nil || errors.As(err, &ge) {
			t.Errorf("%q must be a plain error, got %v", bad, err)
		}
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]uint64{
		"0B": 0, "512B": 512, "34.2MiB": 35861299, "2GiB": 2 << 30, "1.5GB": 1500000000,
		"10kB": 10000, "4KiB": 4096, " 7MiB ": 7 << 20, "1TiB": 1 << 40,
	} {
		got, ok := parseSize(in)
		if !ok || got != want {
			t.Errorf("parseSize(%q) = %d,%v want %d", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "MiB", "12", "12 parsecs", "--"} {
		if _, ok := parseSize(bad); ok {
			t.Errorf("parseSize(%q) should fail", bad)
		}
	}
}

func TestParseStatsKeepsOnlyAgentComputers(t *testing.T) {
	out := []byte(`{"Name":"nomi-demo","CPUPerc":"12.50%","MemUsage":"512MiB / 2GiB"}
{"Name":"nomi-egress","CPUPerc":"0.10%","MemUsage":"9MiB / 256MiB"}
{"Name":"nomi-worker","CPUPerc":"0.00%","MemUsage":"34.2MiB / 2GiB"}
{"Name":"someone-elses-container","CPUPerc":"99%","MemUsage":"1GiB / 4GiB"}
{"Name":"nomi-bad","CPUPerc":"n/a","MemUsage":"1MiB / 2GiB"}
not json at all
{"Name":"nomi-nomem","CPUPerc":"1%","MemUsage":"--"}

`)
	got := parseStats(out)
	if len(got) != 2 || got[0].Name != "demo" || got[1].Name != "worker" {
		t.Fatalf("%+v", got)
	}
	if got[0].CPUPercent != 12.5 || got[0].MemBytes != 512<<20 || got[0].MemLimit != 2<<30 {
		t.Fatalf("%+v", got[0])
	}
	if parseStats(nil) != nil || parseStats([]byte("garbage")) != nil {
		t.Fatal("garbage must yield nothing")
	}
}

func TestStatsUsesNoStreamAndSurfacesErrors(t *testing.T) {
	var args []string
	d := &Docker{run: func(_ context.Context, _ []byte, a ...string) ([]byte, []byte, error) {
		args = a
		return []byte(`{"Name":"nomi-a","CPUPerc":"1.0%","MemUsage":"1MiB / 1GiB"}`), nil, nil
	}}
	st, err := d.Stats(context.Background())
	if err != nil || len(st) != 1 || strings.Join(args, " ") != "stats --no-stream --format {{json .}}" {
		t.Fatalf("%v %v %v", st, err, args)
	}
	d = &Docker{run: fake("", "Cannot connect to the Docker daemon", errors.New("exit 1"))}
	if _, err := d.Stats(context.Background()); err == nil {
		t.Fatal("a failing docker must be an error, not an empty result")
	}
}
