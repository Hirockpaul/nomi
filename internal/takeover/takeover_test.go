package takeover

import (
	"errors"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTest() (*Registry, *clock, *[]Summary) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	r := New()
	r.now = c.now
	var ended []Summary
	var mu sync.Mutex
	r.OnEnd = func(s Summary) { mu.Lock(); ended = append(ended, s); mu.Unlock() }
	return r, c, &ended
}

func TestBeginEndAndCounters(t *testing.T) {
	r, c, ended := newTest()
	if r.Active("a") {
		t.Fatal("nothing is active at first")
	}
	if _, err := r.Begin("a"); err != nil {
		t.Fatal(err)
	}
	if !r.Active("a") || r.Active("b") {
		t.Fatal("only a is taken over")
	}
	if _, err := r.Begin("a"); !errors.Is(err, ErrActive) {
		t.Fatalf("second begin: %v", err)
	}
	c.add(10 * time.Second)
	_ = r.Touch("a", 3, 8)
	_ = r.Touch("a", 1, 0)
	sum, err := r.End("a", "released")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Inputs != 4 || sum.Chars != 8 || sum.Duration != 10*time.Second || sum.Reason != "released" {
		t.Fatalf("summary %+v", sum)
	}
	if len(*ended) != 1 || r.Active("a") {
		t.Fatal("end must report once and free the computer")
	}
	if _, err := r.End("a", "released"); !errors.Is(err, ErrNotActive) {
		t.Fatalf("ending twice: %v", err)
	}
	if err := r.Touch("a", 1, 0); !errors.Is(err, ErrNotActive) {
		t.Fatalf("touch after end: %v", err)
	}
}

func TestIdleExpiryIsMeasuredFromTheLastInput(t *testing.T) {
	r, c, ended := newTest()
	_, _ = r.Begin("a")
	c.add(DefaultIdle - time.Second)
	_ = r.Touch("a", 1, 0) // activity restarts the idle timer
	c.add(DefaultIdle - time.Second)
	if !r.Active("a") {
		t.Fatal("still within the idle limit since the last input")
	}
	c.add(2 * time.Second)
	if r.Active("a") {
		t.Fatal("must have expired as idle")
	}
	if len(*ended) != 1 || (*ended)[0].Reason != "idle" {
		t.Fatalf("expected one idle report, got %+v", *ended)
	}
}

func TestMaximumTimeEndsAnActiveSession(t *testing.T) {
	r, c, ended := newTest()
	_, _ = r.Begin("a")
	for i := 0; i < 7; i++ { // keep it busy, 5 min apart is too long, so use 4 min
		c.add(4*time.Minute + 30*time.Second)
		_ = r.Touch("a", 1, 0)
	}
	// 31.5 minutes in, never idle, but past the limit
	if r.Active("a") {
		t.Fatal("must end at the maximum time even while busy")
	}
	if len(*ended) != 1 || (*ended)[0].Reason != "limit" || (*ended)[0].Duration != DefaultMax {
		t.Fatalf("report %+v", *ended)
	}
}

func TestExpireReportsWithoutAnyCaller(t *testing.T) {
	r, c, ended := newTest()
	_, _ = r.Begin("a")
	_, _ = r.Begin("b")
	c.add(DefaultIdle + time.Second)
	r.Expire()
	if len(*ended) != 2 {
		t.Fatalf("the reaper must report both: %+v", *ended)
	}
	r.Expire()
	if len(*ended) != 2 {
		t.Fatal("must not report twice")
	}
}

func TestInfoCountsDown(t *testing.T) {
	r, c, _ := newTest()
	if r.Info("a").Active {
		t.Fatal("inactive")
	}
	_, _ = r.Begin("a")
	c.add(60 * time.Second)
	in := r.Info("a")
	if !in.Active || in.IdleLeft != int((DefaultIdle-time.Minute).Seconds()) || in.LimitLeft != int((DefaultMax-time.Minute).Seconds()) {
		t.Fatalf("info %+v", in)
	}
}
