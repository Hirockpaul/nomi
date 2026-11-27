package approval

import (
	"context"
	"testing"
	"time"
)

func TestApproveAndReject(t *testing.T) {
	m := NewManager()
	id, wait := m.Open("a", "rollback", "to good", "rule", time.Second)
	if l := m.List(); len(l) != 1 || l[0].ID != id {
		t.Fatalf("%+v", l)
	}
	go func() { time.Sleep(20 * time.Millisecond); m.Decide(id, true) }()
	if o := wait(context.Background()); o != Approved {
		t.Fatalf("got %v", o)
	}
	if len(m.List()) != 0 {
		t.Fatal("decided request still pending")
	}
	id, wait = m.Open("a", "exec", "rm -rf", "rule", time.Second)
	m.Decide(id, false)
	if o := wait(context.Background()); o != Rejected {
		t.Fatalf("got %v", o)
	}
}

func TestDecideOnlyOnceAndUnknown(t *testing.T) {
	m := NewManager()
	id, wait := m.Open("a", "x", "", "", time.Second)
	if _, err := m.Decide(id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Decide(id, false); err != ErrNotFound {
		t.Fatalf("second decision must fail, got %v", err)
	}
	if wait(context.Background()) != Approved {
		t.Fatal("first decision must win")
	}
	if _, err := m.Decide("nope", true); err != ErrNotFound {
		t.Fatal(err)
	}
}

func TestTimeoutAndCancel(t *testing.T) {
	m := NewManager()
	_, wait := m.Open("a", "x", "", "", 30*time.Millisecond)
	if o := wait(context.Background()); o != TimedOut {
		t.Fatalf("got %v", o)
	}
	if len(m.List()) != 0 {
		t.Fatal("timed-out request still listed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, wait = m.Open("a", "x", "", "", time.Minute)
	cancel()
	if o := wait(ctx); o != Canceled {
		t.Fatalf("got %v", o)
	}
}
