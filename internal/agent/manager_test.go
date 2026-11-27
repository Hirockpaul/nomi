package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/runtime"
)

type fakeRT struct {
	runtime.Runtime
	state    runtime.State
	hasImage bool
	called   int
}

func (f *fakeRT) ImageExists(context.Context, string) (bool, error) { return f.hasImage, nil }
func (f *fakeRT) Inspect(_ context.Context, n string) (runtime.Computer, error) {
	return runtime.Computer{Name: n, State: f.state}, nil
}
func (f *fakeRT) Call(context.Context, string, string, []byte) ([]byte, error) {
	f.called++
	return []byte(`{"stdout":"hi","exit_code":0}`), nil
}

func TestValidateName(t *testing.T) {
	for _, ok := range []string{"a", "claude", "agent-1"} {
		if err := ValidateName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "A", "1a", "a_b", "../x", "a b", "a/b", "-a", "x;rm", "egress"} {
		if err := ValidateName(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestCreateRequiresImage(t *testing.T) {
	m := NewManager(&fakeRT{}, "fake", t.TempDir(), "img")
	if _, err := m.Create(context.Background(), "a"); !errors.Is(err, ErrNoImage) {
		t.Fatalf("got %v", err)
	}
}

func TestExecRequiresRunningAndValidInput(t *testing.T) {
	f := &fakeRT{state: runtime.StateStopped}
	m := NewManager(f, "fake", t.TempDir(), "img")
	ctx := context.Background()
	if _, err := m.Exec(ctx, "a", guest.ExecRequest{Argv: []string{"ls"}}); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("want ErrNotRunning, got %v", err)
	}
	if _, err := m.Exec(ctx, "../etc", guest.ExecRequest{Argv: []string{"ls"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	if _, err := m.Exec(ctx, "a", guest.ExecRequest{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	if f.called != 0 {
		t.Fatal("guest must not be called for rejected requests")
	}
	f.state = runtime.StateRunning
	r, err := m.Exec(ctx, "a", guest.ExecRequest{Argv: []string{"ls"}})
	if err != nil || r.Stdout != "hi" {
		t.Fatalf("%+v %v", r, err)
	}
}

func (r *fakeRT) Capabilities() runtime.Capabilities  { return runtime.Capabilities{HostVolumes: true} }
func (r *fakeRT) Purge(context.Context, string) error { return nil }
