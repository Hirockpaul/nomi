// Package metrics samples host and per-computer resource use in the
// background and keeps a few hours of history in memory, for the monitoring page.
package metrics

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Hirockpaul/nomi/internal/runtime"
)

// Retention is how long samples are kept.
const Retention = 6 * time.Hour

// Host is one reading of the machine running the daemon.
type Host struct {
	CPU       float64 `json:"cpu"` // percent busy, 0-100, across all cores
	MemTotal  uint64  `json:"mem_total"`
	MemUsed   uint64  `json:"mem_used"` // total minus available
	Load1     float64 `json:"load1"`
	DiskTotal uint64  `json:"disk_total"` // filesystem holding the data directory
	DiskFree  uint64  `json:"disk_free"`
}

// CompSample is one computer's resource use.
type CompSample struct {
	CPU      float64 `json:"cpu"` // percent of one core
	MemBytes uint64  `json:"mem_bytes"`
	MemLimit uint64  `json:"mem_limit"`
}

// Sample is one pass of the sampler.
type Sample struct {
	T         time.Time
	Host      Host
	Computers map[string]CompSample
}

// StatsFunc reports running computers' resource use (a runtime's Stats).
type StatsFunc func(ctx context.Context) ([]runtime.ComputerStats, error)

// Collector samples periodically and answers history queries.
type Collector struct {
	// Interval between samples (default 5 s).
	Interval time.Duration

	dataDir string
	stats   StatsFunc
	procDir string           // /proc (overridable for tests)
	now     func() time.Time // overridable for tests

	mu      sync.Mutex
	samples []Sample
	prevCPU struct {
		busy, total uint64
		ok          bool
	}
	lastErr string
}

// New returns a Collector for the machine holding dataDir. stats may be nil.
func New(dataDir string, stats StatsFunc) *Collector {
	return &Collector{Interval: 5 * time.Second, dataDir: dataDir, stats: stats, procDir: "/proc", now: time.Now}
}

// Run samples until ctx ends.
func (c *Collector) Run(ctx context.Context) {
	c.Sample(ctx)
	t := time.NewTicker(c.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.Sample(ctx)
		}
	}
}

// ParseCPU extracts busy and total jiffies from the aggregate "cpu" line of /proc/stat.
func ParseCPU(stat string) (busy, total uint64, err error) {
	for _, line := range strings.Split(stat, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[0] != "cpu" {
			continue
		}
		var v []uint64
		for _, x := range f[1:] {
			n, perr := strconv.ParseUint(x, 10, 64)
			if perr != nil {
				return 0, 0, fmt.Errorf("bad cpu field %q", x)
			}
			v = append(v, n)
		}
		for _, n := range v {
			total += n
		}
		idle := v[3]
		if len(v) > 4 {
			idle += v[4] // iowait counts as idle
		}
		if idle > total {
			return 0, 0, errors.New("inconsistent cpu line")
		}
		return total - idle, total, nil
	}
	return 0, 0, errors.New("no aggregate cpu line")
}

// ParseMem extracts total and available memory (bytes) from /proc/meminfo.
func ParseMem(meminfo string) (total, avail uint64, err error) {
	var haveT, haveA bool
	for _, line := range strings.Split(meminfo, "\n") {
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		n, perr := strconv.ParseUint(f[0], 10, 64)
		if perr != nil {
			continue
		}
		switch k {
		case "MemTotal":
			total, haveT = n*1024, true
		case "MemAvailable":
			avail, haveA = n*1024, true
		}
	}
	if !haveT || !haveA {
		return 0, 0, errors.New("meminfo lacks MemTotal/MemAvailable")
	}
	if avail > total {
		avail = total
	}
	return total, avail, nil
}

func (c *Collector) readHost() (Host, error) {
	var h Host
	stat, err := os.ReadFile(filepath.Join(c.procDir, "stat"))
	if err != nil {
		return h, err
	}
	busy, total, err := ParseCPU(string(stat))
	if err != nil {
		return h, err
	}
	c.mu.Lock()
	if c.prevCPU.ok && total > c.prevCPU.total {
		h.CPU = float64(busy-c.prevCPU.busy) / float64(total-c.prevCPU.total) * 100
		if busy < c.prevCPU.busy {
			h.CPU = 0
		}
	}
	c.prevCPU.busy, c.prevCPU.total, c.prevCPU.ok = busy, total, true
	c.mu.Unlock()

	mem, err := os.ReadFile(filepath.Join(c.procDir, "meminfo"))
	if err != nil {
		return h, err
	}
	t, a, err := ParseMem(string(mem))
	if err != nil {
		return h, err
	}
	h.MemTotal, h.MemUsed = t, t-a
	if b, err := os.ReadFile(filepath.Join(c.procDir, "loadavg")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			h.Load1, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(c.dataDir, &fs); err == nil {
		h.DiskTotal = fs.Blocks * uint64(fs.Bsize)
		h.DiskFree = fs.Bavail * uint64(fs.Bsize)
	}
	return h, nil
}

// Sample takes one reading and stores it. Failures (for example Docker being
// briefly unavailable) are remembered, not fatal: the sample is stored without
// per-computer data.
func (c *Collector) Sample(ctx context.Context) {
	s := Sample{T: c.now(), Computers: map[string]CompSample{}}
	var errs []string
	if h, err := c.readHost(); err != nil {
		errs = append(errs, "host: "+err.Error())
	} else {
		s.Host = h
	}
	if c.stats != nil {
		sctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		st, err := c.stats(sctx)
		cancel()
		if err != nil {
			errs = append(errs, "computers: "+err.Error())
		}
		for _, x := range st {
			s.Computers[x.Name] = CompSample{CPU: x.CPUPercent, MemBytes: x.MemBytes, MemLimit: x.MemLimit}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastErr = strings.Join(errs, "; ")
	c.add(s)
}

// Record stores an externally produced sample (used by tests).
func (c *Collector) Record(s Sample) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.add(s)
}

// add stores a sample and drops those older than Retention. Caller holds mu
// (or is single-threaded in tests).
func (c *Collector) add(s Sample) {
	c.samples = append(c.samples, s)
	cut := s.T.Add(-Retention)
	i := 0
	for i < len(c.samples) && c.samples[i].T.Before(cut) {
		i++
	}
	if i > 0 {
		c.samples = append([]Sample(nil), c.samples[i:]...)
	}
}

// Latest returns the newest sample.
func (c *Collector) Latest() (Sample, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.samples) == 0 {
		return Sample{}, false
	}
	return c.samples[len(c.samples)-1], true
}

// LastError describes the most recent sampling problem ("" when healthy).
func (c *Collector) LastError() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

// CompSeries is one computer's history, aligned with Series.Times. Entries are
// nil where the computer was not running.
type CompSeries struct {
	CPU      []*float64 `json:"cpu"`
	MemBytes []*float64 `json:"mem_bytes"`
	MemLimit uint64     `json:"mem_limit"`
}

// Series is history downsampled into equal time buckets.
type Series struct {
	Times     []int64               `json:"times"` // bucket start, unix milliseconds
	StepSec   int                   `json:"step_seconds"`
	HostCPU   []*float64            `json:"host_cpu"`
	HostMem   []*float64            `json:"host_mem"` // percent used
	Computers map[string]CompSeries `json:"computers"`
}

type acc struct {
	sum float64
	n   int
}

func (a *acc) add(v float64) { a.sum += v; a.n++ }
func (a *acc) val() *float64 {
	if a.n == 0 {
		return nil
	}
	v := a.sum / float64(a.n)
	return &v
}

// Series returns up to points buckets covering the last window, each the
// average of the samples inside it.
func (c *Collector) Series(window time.Duration, points int) Series {
	if points < 2 {
		points = 2
	}
	if window <= 0 || window > Retention {
		window = Retention
	}
	end := c.now()
	start := end.Add(-window)
	step := window / time.Duration(points)
	out := Series{StepSec: int(step.Seconds()), Computers: map[string]CompSeries{}}

	hostCPU := make([]acc, points)
	hostMem := make([]acc, points)
	cpu := map[string][]acc{}
	mem := map[string][]acc{}
	limits := map[string]uint64{}

	c.mu.Lock()
	for _, s := range c.samples {
		if s.T.Before(start) || s.T.After(end) {
			continue
		}
		i := int(s.T.Sub(start) / step)
		if i >= points {
			i = points - 1
		}
		if s.Host.MemTotal > 0 { // a sample whose host read failed carries no host data
			hostCPU[i].add(s.Host.CPU)
			hostMem[i].add(float64(s.Host.MemUsed) / float64(s.Host.MemTotal) * 100)
		}
		for name, cs := range s.Computers {
			if cpu[name] == nil {
				cpu[name], mem[name] = make([]acc, points), make([]acc, points)
			}
			cpu[name][i].add(cs.CPU)
			mem[name][i].add(float64(cs.MemBytes))
			if cs.MemLimit > 0 {
				limits[name] = cs.MemLimit
			}
		}
	}
	c.mu.Unlock()

	for i := 0; i < points; i++ {
		out.Times = append(out.Times, start.Add(time.Duration(i)*step).UnixMilli())
		out.HostCPU = append(out.HostCPU, hostCPU[i].val())
		out.HostMem = append(out.HostMem, hostMem[i].val())
	}
	names := make([]string, 0, len(cpu))
	for n := range cpu {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		cs := CompSeries{MemLimit: limits[n]}
		for i := 0; i < points; i++ {
			cs.CPU = append(cs.CPU, cpu[n][i].val())
			cs.MemBytes = append(cs.MemBytes, mem[n][i].val())
		}
		out.Computers[n] = cs
	}
	return out
}
