package docker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Hirockpaul/nomi/internal/runtime"
)

// fakeProxyDocker scripts the docker CLI for EnsureEgress. The proxy container
// "exists" once created; startFails makes `docker start` fail while it is
// stopped, like a bind mount whose host directory was wiped and recreated.
type fakeProxyDocker struct {
	calls      [][]string
	exists     bool
	running    bool
	label      string
	startFails bool // every start of a stopped container fails
	stale      bool // only the current (old) container fails to start
}

func (f *fakeProxyDocker) run(_ context.Context, _ []byte, args ...string) ([]byte, []byte, error) {
	f.calls = append(f.calls, args)
	switch args[0] {
	case "image":
		return []byte("sha256:img\n"), nil, nil
	case "inspect":
		if !f.exists {
			return nil, []byte("Error: No such object: nomi-egress"), errors.New("exit 1")
		}
		return []byte(map[bool]string{true: "true ", false: "false "}[f.running] + f.label), nil, nil
	case "create":
		for i, a := range args {
			if a == "--label" && strings.HasPrefix(args[i+1], egressLabel+"=") {
				f.label = strings.TrimPrefix(args[i+1], egressLabel+"=")
			}
		}
		f.exists, f.running, f.stale = true, false, false
	case "start":
		if (f.startFails || f.stale) && f.exists && !f.running {
			return nil, []byte("error mounting /etc/nomi-secrets: no such file or directory"), errors.New("exit 1")
		}
		f.running = true
	case "rm":
		f.exists, f.running = false, false
	}
	return nil, nil, nil
}

func (f *fakeProxyDocker) count(verb string) (n int) {
	for _, c := range f.calls {
		if c[0] == verb {
			n++
		}
	}
	return
}

func TestEnsureEgressReplacesAStoppedProxyThatCannotStart(t *testing.T) {
	spec := runtime.EgressSpec{Image: "i", RulesDir: "/r", LogsDir: "/l", SecretsDir: "/s"}
	f := &fakeProxyDocker{}
	d := &Docker{run: f.run}
	ctx := context.Background()

	if err := d.EnsureEgress(ctx, spec); err != nil { // first run creates it
		t.Fatal(err)
	}
	if f.count("create") != 1 || !f.running {
		t.Fatalf("proxy should be created and running: %v", f.calls)
	}

	// The daemon restarted: the proxy was stopped and its mount is dead.
	f.running, f.stale = false, true
	f.calls = nil
	if err := d.EnsureEgress(ctx, spec); err != nil {
		t.Fatalf("a proxy that cannot start must be replaced, got %v", err)
	}
	if f.count("rm") != 1 || f.count("create") != 1 || !f.running {
		t.Fatalf("expected rm + create + running proxy: %v", f.calls)
	}
}

func TestEnsureEgressKeepsAHealthyStoppedProxy(t *testing.T) {
	spec := runtime.EgressSpec{Image: "i", RulesDir: "/r", LogsDir: "/l", SecretsDir: "/s"}
	f := &fakeProxyDocker{}
	d := &Docker{run: f.run}
	ctx := context.Background()
	if err := d.EnsureEgress(ctx, spec); err != nil {
		t.Fatal(err)
	}
	f.running = false
	f.calls = nil
	if err := d.EnsureEgress(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if f.count("rm") != 0 || f.count("create") != 0 || f.count("start") != 1 {
		t.Fatalf("a stopped proxy that starts fine must just be started: %v", f.calls)
	}
}

func TestEnsureEgressGivesUpWhenAFreshProxyCannotStart(t *testing.T) {
	spec := runtime.EgressSpec{Image: "i", RulesDir: "/r", LogsDir: "/l", SecretsDir: "/s"}
	f := &fakeProxyDocker{startFails: true}
	d := &Docker{run: f.run}
	if err := d.EnsureEgress(context.Background(), spec); err == nil {
		t.Fatal("a freshly created proxy that cannot start must be an error, not a loop")
	}
	if f.count("create") != 1 {
		t.Fatalf("must not retry in a loop: %v", f.calls)
	}
}
