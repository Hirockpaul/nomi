package api

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/metrics"
	"github.com/Hirockpaul/nomi/internal/version"
)

// Windows the monitoring page may ask for, in seconds.
var monitorWindows = map[int]bool{900: true, 3600: true, 21600: true}

const (
	seriesPoints   = 60 // buckets in resource charts
	activityPoints = 30 // buckets in the activity chart
	auditScanLimit = 20000
	securityRows   = 15
)

// ComputerRow is one computer in the monitoring table.
type ComputerRow struct {
	Name      string  `json:"name"`
	State     string  `json:"state"`
	Running   bool    `json:"running"`
	CPU       float64 `json:"cpu"`
	MemBytes  uint64  `json:"mem_bytes"`
	MemLimit  uint64  `json:"mem_limit"`
	DiskBytes int64   `json:"disk_bytes"`
}

// Activity counts audit events per time bucket by kind.
type Activity struct {
	StepSeconds int     `json:"step_seconds"`
	Times       []int64 `json:"times"`
	Agent       []int   `json:"agent"`   // actions an agent performed
	Admin       []int   `json:"admin"`   // actions a human or the system performed
	Network     []int   `json:"network"` // requests the proxy allowed
	Blocked     []int   `json:"blocked"` // policy denials, rejected approvals and blocked requests
}

// SecurityEvent is a notable audit entry (repeats are folded into Count).
type SecurityEvent struct {
	Time   time.Time `json:"time"`
	Actor  string    `json:"actor"`
	Agent  string    `json:"agent,omitempty"`
	Action string    `json:"action"`
	Result string    `json:"result"`
	Detail string    `json:"detail,omitempty"`
	Count  int       `json:"count"`
}

// Monitor is the response of GET /api/v1/monitor.
type Monitor struct {
	GeneratedAt   time.Time `json:"generated_at"`
	WindowSeconds int       `json:"window_seconds"`
	Daemon        struct {
		Version       string `json:"version"`
		UptimeSeconds int64  `json:"uptime_seconds"`
		Runtime       string `json:"runtime"`
		Egress        bool   `json:"egress"`
	} `json:"daemon"`
	Host         metrics.Host    `json:"host"`
	SamplerError string          `json:"sampler_error,omitempty"`
	Computers    []ComputerRow   `json:"computers"`
	Series       metrics.Series  `json:"series"`
	Activity     Activity        `json:"activity"`
	Security     []SecurityEvent `json:"security"`
	Totals       struct {
		PendingApprovals int `json:"pending_approvals"`
		Blocked          int `json:"blocked"`
		AgentActions     int `json:"agent_actions"`
		NetworkAllowed   int `json:"network_allowed"`
	} `json:"totals"`
	Audit struct {
		OK        bool      `json:"ok"`
		Events    uint64    `json:"events"`
		CheckedAt time.Time `json:"checked_at"`
		Error     string    `json:"error,omitempty"`
	} `json:"audit"`
}

// monitorCache keeps the expensive parts (scanning the audit log, verifying its
// hash chain, measuring disks) from being redone on every poll.
type monitorCache struct {
	mu sync.Mutex

	auditAt  map[int]time.Time
	activity map[int]Activity
	security map[int][]SecurityEvent
	totals   map[int][3]int // blocked, agent actions, network allowed

	verifyAt time.Time
	verifyN  uint64
	verifyE  string

	disk map[string]struct {
		bytes int64
		at    time.Time
	}
}

func classify(e audit.Event) string {
	switch {
	case e.Result == "denied" || e.Result == "rejected" || e.Result == "timeout":
		return "blocked"
	case e.Actor == "egress":
		if e.Result == "allowed" {
			return "network"
		}
		return "blocked"
	case e.Actor == "agent":
		if e.Result == "approval_requested" {
			return ""
		}
		return "agent"
	case e.Actor == "admin" || e.Actor == "system":
		return "admin"
	}
	return ""
}

func notable(e audit.Event) bool {
	switch e.Result {
	case "denied", "rejected", "timeout", "approval_requested", "approved":
		return true
	}
	switch e.Action {
	case "policy_set", "secret_set", "secret_delete", "terminal", "daemon_start":
		return true
	}
	return false
}

func hostOf(detail string) string {
	// "CONNECT example.com:443 | reason" -> "example.com:443 | reason"
	if _, rest, ok := strings.Cut(detail, " "); ok && (strings.HasPrefix(detail, "CONNECT ") || strings.HasPrefix(detail, "GET ") || strings.HasPrefix(detail, "POST ")) {
		return rest
	}
	return detail
}

// buildAudit derives activity buckets, notable events and totals from the log.
func buildAudit(evs []audit.Event, now time.Time, window time.Duration) (Activity, []SecurityEvent, [3]int) {
	start := now.Add(-window)
	step := window / activityPoints
	a := Activity{StepSeconds: int(step.Seconds())}
	a.Agent, a.Admin, a.Network, a.Blocked = make([]int, activityPoints), make([]int, activityPoints), make([]int, activityPoints), make([]int, activityPoints)
	for i := 0; i < activityPoints; i++ {
		a.Times = append(a.Times, start.Add(time.Duration(i)*step).UnixMilli())
	}
	var totals [3]int
	type key struct{ agent, action, result, detail string }
	index := map[key]int{}
	var sec []SecurityEvent

	for _, e := range evs {
		if e.Time.Before(start) || e.Time.After(now.Add(time.Minute)) {
			continue
		}
		i := int(e.Time.Sub(start) / step)
		if i >= activityPoints {
			i = activityPoints - 1
		}
		switch classify(e) {
		case "agent":
			a.Agent[i]++
			totals[1]++
		case "admin":
			a.Admin[i]++
		case "network":
			a.Network[i]++
			totals[2]++
		case "blocked":
			a.Blocked[i]++
			totals[0]++
		}
		if notable(e) {
			k := key{e.Agent, e.Action, e.Result, hostOf(e.Detail)}
			if j, ok := index[k]; ok {
				sec[j].Count++
				if e.Time.After(sec[j].Time) {
					sec[j].Time = e.Time
				}
				continue
			}
			index[k] = len(sec)
			sec = append(sec, SecurityEvent{Time: e.Time, Actor: e.Actor, Agent: e.Agent, Action: e.Action, Result: e.Result, Detail: e.Detail, Count: 1})
		}
	}
	sort.SliceStable(sec, func(i, j int) bool { return sec[i].Time.After(sec[j].Time) })
	if len(sec) > securityRows {
		sec = sec[:securityRows]
	}
	return a, sec, totals
}

func (s *Server) monitor(w http.ResponseWriter, r *http.Request) {
	window := 3600
	if v := r.URL.Query().Get("window"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || !monitorWindows[n] {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "window must be 900, 3600 or 21600 seconds"})
			return
		}
		window = n
	}
	now := time.Now()
	dur := time.Duration(window) * time.Second

	var m Monitor
	m.GeneratedAt, m.WindowSeconds = now.UTC(), window
	m.Daemon.Version, m.Daemon.UptimeSeconds = version.Version, int64(now.Sub(s.started).Seconds())
	m.Daemon.Runtime, m.Daemon.Egress = s.deps.Info.Runtime, s.deps.Info.Egress

	var latest metrics.Sample
	if s.deps.Metrics != nil {
		m.Series = s.deps.Metrics.Series(dur, seriesPoints)
		latest, _ = s.deps.Metrics.Latest()
		m.SamplerError = s.deps.Metrics.LastError()
	}
	m.Host = latest.Host

	// computers: state from the manager, live numbers from the latest sample
	m.Computers = []ComputerRow{}
	if agents, err := s.agents.List(r.Context()); err == nil {
		for _, a := range agents {
			row := ComputerRow{Name: a.Name, State: string(a.State), Running: a.State == "running"}
			if cs, ok := latest.Computers[a.Name]; ok && row.Running {
				row.CPU, row.MemBytes, row.MemLimit = cs.CPU, cs.MemBytes, cs.MemLimit
			}
			row.DiskBytes = s.diskBytes(r, a.Name)
			m.Computers = append(m.Computers, row)
		}
		sort.Slice(m.Computers, func(i, j int) bool { return m.Computers[i].Name < m.Computers[j].Name })
	}

	if s.deps.Approvals != nil {
		m.Totals.PendingApprovals = len(s.deps.Approvals.List())
	}
	if s.deps.Audit != nil {
		a, sec, tot := s.auditDerived(window, now, dur)
		m.Activity, m.Security = a, sec
		m.Totals.Blocked, m.Totals.AgentActions, m.Totals.NetworkAllowed = tot[0], tot[1], tot[2]
		m.Audit.Events, m.Audit.CheckedAt, m.Audit.OK, m.Audit.Error = s.verifyCached()
	}
	if m.Security == nil {
		m.Security = []SecurityEvent{}
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) auditDerived(window int, now time.Time, dur time.Duration) (Activity, []SecurityEvent, [3]int) {
	c := &s.mon
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.auditAt == nil {
		c.auditAt, c.activity, c.security, c.totals = map[int]time.Time{}, map[int]Activity{}, map[int][]SecurityEvent{}, map[int][3]int{}
	}
	if at, ok := c.auditAt[window]; ok && now.Sub(at) < 5*time.Second {
		return c.activity[window], c.security[window], c.totals[window]
	}
	evs, _ := audit.Read(s.deps.Audit.Path(), "", auditScanLimit)
	a, sec, tot := buildAudit(evs, now, dur)
	c.auditAt[window], c.activity[window], c.security[window], c.totals[window] = now, a, sec, tot
	return a, sec, tot
}

// verifyCached verifies the audit hash chain at most once a minute.
func (s *Server) verifyCached() (events uint64, at time.Time, ok bool, errText string) {
	c := &s.mon
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.verifyAt) > time.Minute {
		n, err := s.deps.Audit.Verify()
		c.verifyAt, c.verifyN, c.verifyE = time.Now(), n, ""
		if err != nil {
			c.verifyE = err.Error()
		}
	}
	return c.verifyN, c.verifyAt.UTC(), c.verifyE == "", c.verifyE
}

// diskBytes returns a computer's data size, refreshed at most once a minute
// (measuring it can mean walking a directory tree).
func (s *Server) diskBytes(r *http.Request, name string) int64 {
	c := &s.mon
	c.mu.Lock()
	if c.disk == nil {
		c.disk = map[string]struct {
			bytes int64
			at    time.Time
		}{}
	}
	if d, ok := c.disk[name]; ok && time.Since(d.at) < time.Minute {
		c.mu.Unlock()
		return d.bytes
	}
	c.mu.Unlock()
	var n int64
	if a, err := s.agents.Get(r.Context(), name); err == nil && a.DiskBytes != nil {
		n = *a.DiskBytes
	}
	c.mu.Lock()
	c.disk[name] = struct {
		bytes int64
		at    time.Time
	}{n, time.Now()}
	c.mu.Unlock()
	return n
}
