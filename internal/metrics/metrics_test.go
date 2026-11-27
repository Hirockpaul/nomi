package metrics

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/runtime"
)

func TestParseCPU(t *testing.T) {
	stat := "cpu  100 10 50 800 40 5 5 0 0 0\ncpu0 50 5 25 400 20 2 3 0 0 0\nintr 1 2 3\n"
	busy, total, err := ParseCPU(stat)
	if err != nil || total != 1010 || busy != 1010-800-40 {
		t.Fatalf("busy=%d total=%d err=%v", busy, total, err)
	}
	for _, bad := range []string{"", "cpu0 1 2 3 4 5\n", "cpu 1 2\n", "cpu 1 2 3 x 5\n", "intr 1 2 3\n"} {
		if _, _, err := ParseCPU(bad); err == nil {
			t.Errorf("%q must be an error", bad)
		}
	}
}

func TestParseMem(t *testing.T) {
	info := "MemTotal:        3914000 kB\nMemFree:          500000 kB\nMemAvailable:    1957000 kB\nBuffers: 1 kB\n"
	total, avail, err := ParseMem(info)
	if err != nil || total != 3914000*1024 || avail != 1957000*1024 {
		t.Fatalf("%d %d %v", total, avail, err)
	}
	if _, _, err := ParseMem("MemTotal: 5 kB\n"); err == nil {
		t.Fatal("missing MemAvailable must be an error")
	}
	if _, a, _ := ParseMem("MemTotal: 5 kB\nMemAvailable: 9 kB\n"); a != 5*1024 {
		t.Fatal("available must be capped at total")
	}
}

func fakeProc(t *testing.T, stat, meminfo, load string) string {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "stat"), []byte(stat), 0o600)
	os.WriteFile(filepath.Join(d, "meminfo"), []byte(meminfo), 0o600)
	os.WriteFile(filepath.Join(d, "loadavg"), []byte(load), 0o600)
	return d
}

func TestSampleComputesHostCPUFromDeltasAndRecordsComputers(t *testing.T) {
	proc := fakeProc(t, "cpu  100 0 100 800 0 0 0 0\n", "MemTotal: 4000 kB\nMemAvailable: 1000 kB\n", "0.52 0.40 0.30 1/200 99\n")
	c := New(t.TempDir(), func(context.Context) ([]runtime.ComputerStats, error) {
		return []runtime.ComputerStats{{Name: "demo", CPUPercent: 12.5, MemBytes: 100 << 20, MemLimit: 1 << 30}}, nil
	})
	c.procDir = proc
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }

	c.Sample(context.Background())
	first, _ := c.Latest()
	if first.Host.CPU != 0 {
		t.Fatalf("the first reading has no delta: %v", first.Host.CPU)
	}
	if first.Host.MemUsed != 3000*1024 || first.Host.MemTotal != 4000*1024 || first.Host.Load1 != 0.52 {
		t.Fatalf("%+v", first.Host)
	}
	if first.Host.DiskTotal == 0 || first.Host.DiskFree == 0 || first.Host.DiskFree > first.Host.DiskTotal {
		t.Fatalf("disk: %+v", first.Host)
	}
	// 100 more busy jiffies out of 400 more total = 25 %
	os.WriteFile(filepath.Join(proc, "stat"), []byte("cpu  150 0 150 1100 0 0 0 0\n"), 0o600)
	now = now.Add(5 * time.Second)
	c.Sample(context.Background())
	second, _ := c.Latest()
	if second.Host.CPU != 25 {
		t.Fatalf("host cpu %v, want 25", second.Host.CPU)
	}
	if cs := second.Computers["demo"]; cs.CPU != 12.5 || cs.MemLimit != 1<<30 {
		t.Fatalf("%+v", second.Computers)
	}
	if c.LastError() != "" {
		t.Fatal(c.LastError())
	}
}

func TestSamplingFailuresAreRecordedNotFatal(t *testing.T) {
	c := New(t.TempDir(), func(context.Context) ([]runtime.ComputerStats, error) { return nil, errors.New("docker is down") })
	c.procDir = filepath.Join(t.TempDir(), "missing")
	c.Sample(context.Background())
	s, ok := c.Latest()
	if !ok || len(s.Computers) != 0 {
		t.Fatalf("a failed sample is still stored, empty: %+v", s)
	}
	if e := c.LastError(); e == "" || !contains(e, "docker is down") || !contains(e, "host") {
		t.Fatalf("error text: %q", e)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func sample(t time.Time, cpu float64, memUsed, memTotal uint64, comps map[string]CompSample) Sample {
	return Sample{T: t, Host: Host{CPU: cpu, MemUsed: memUsed, MemTotal: memTotal}, Computers: comps}
}

func TestSeriesBucketsAverageAndLeaveGapsForStoppedComputers(t *testing.T) {
	c := New(t.TempDir(), nil)
	end := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return end }
	start := end.Add(-100 * time.Second)
	// 10 buckets of 10 s. Two samples in bucket 0; "a" runs only in buckets 5-6.
	c.add(sample(start.Add(1*time.Second), 10, 1000, 4000, nil))
	c.add(sample(start.Add(5*time.Second), 30, 3000, 4000, nil))
	c.add(sample(start.Add(55*time.Second), 50, 2000, 4000, map[string]CompSample{"a": {CPU: 80, MemBytes: 500, MemLimit: 1000}}))
	c.add(sample(start.Add(65*time.Second), 60, 2000, 4000, map[string]CompSample{"a": {CPU: 40, MemBytes: 700, MemLimit: 1000}}))

	s := c.Series(100*time.Second, 10)
	if len(s.Times) != 10 || s.StepSec != 10 || len(s.HostCPU) != 10 {
		t.Fatalf("shape: %d %d %d", len(s.Times), s.StepSec, len(s.HostCPU))
	}
	if v := s.HostCPU[0]; v == nil || *v != 20 {
		t.Fatalf("bucket 0 averages 10 and 30: %v", v)
	}
	if v := s.HostMem[0]; v == nil || *v != 50 { // (25% + 75%) / 2
		t.Fatalf("host mem %% %v", v)
	}
	if s.HostCPU[1] != nil || s.HostCPU[9] != nil {
		t.Fatal("buckets without samples are null, not zero")
	}
	a := s.Computers["a"]
	if a.CPU[5] == nil || *a.CPU[5] != 80 || a.CPU[6] == nil || *a.CPU[6] != 40 || a.MemLimit != 1000 {
		t.Fatalf("%+v", a)
	}
	if a.CPU[0] != nil || a.CPU[4] != nil || a.CPU[7] != nil {
		t.Fatal("a computer that was not running must show a gap")
	}
	if s.Times[1]-s.Times[0] != 10_000 || s.Times[9] != end.Add(-10*time.Second).UnixMilli() {
		t.Fatalf("times: %v", s.Times)
	}
}

func TestRetentionAndWindowClamping(t *testing.T) {
	c := New(t.TempDir(), nil)
	end := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return end }
	c.add(sample(end.Add(-7*time.Hour), 1, 1, 2, nil))
	c.add(sample(end, 2, 1, 2, nil)) // adding a new sample drops the 7 h old one
	if len(c.samples) != 1 {
		t.Fatalf("old samples must be dropped: %d kept", len(c.samples))
	}
	s := c.Series(100*time.Hour, 1) // absurd window and points are clamped
	if len(s.Times) != 2 || s.StepSec != int((Retention/2).Seconds()) {
		t.Fatalf("%d points, step %d", len(s.Times), s.StepSec)
	}
	if _, ok := New(t.TempDir(), nil).Latest(); ok {
		t.Fatal("a new collector has no samples")
	}
	empty := New(t.TempDir(), nil).Series(time.Hour, 5)
	if len(empty.Times) != 5 || len(empty.Computers) != 0 || empty.HostCPU[0] != nil {
		t.Fatalf("empty history: %+v", empty)
	}
}
