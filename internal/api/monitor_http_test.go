package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/api"
	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/metrics"
)

func getMonitor(t *testing.T, e *env, query string) (int, api.Monitor) {
	rec := e.do("GET", "/api/v1/monitor"+query, "", nil)
	var m api.Monitor
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, m
}

func TestMonitorEndpoint(t *testing.T) {
	e := newEnv(t)
	e.rt.computers = []string{"demo", "idle"}
	now := time.Now()
	e.met.Record(metrics.Sample{T: now.Add(-20 * time.Second),
		Host:      metrics.Host{CPU: 10, MemTotal: 4 << 30, MemUsed: 1 << 30, DiskTotal: 100 << 30, DiskFree: 60 << 30, Load1: 0.5},
		Computers: map[string]metrics.CompSample{"demo": {CPU: 5, MemBytes: 100 << 20, MemLimit: 1 << 30}}})
	e.met.Record(metrics.Sample{T: now.Add(-5 * time.Second),
		Host:      metrics.Host{CPU: 30, MemTotal: 4 << 30, MemUsed: 2 << 30, DiskTotal: 100 << 30, DiskFree: 60 << 30, Load1: 0.7},
		Computers: map[string]metrics.CompSample{"demo": {CPU: 25, MemBytes: 300 << 20, MemLimit: 1 << 30}}})

	// audit activity
	for _, x := range []audit.Event{
		{Actor: "agent", Agent: "demo", Action: "exec", Result: "allowed", Detail: "ls"},
		{Actor: "agent", Agent: "demo", Action: "exec", Result: "denied", Detail: "sudo id"},
		{Actor: "egress", Agent: "demo", Action: "network", Result: "denied", Detail: "CONNECT evil.example:443 | not allowed"},
		{Actor: "egress", Agent: "demo", Action: "network", Result: "denied", Detail: "CONNECT evil.example:443 | not allowed"},
		{Actor: "egress", Agent: "demo", Action: "network", Result: "allowed", Detail: "CONNECT example.com:443"},
		{Actor: "admin", Agent: "demo", Action: "policy_set", Result: "allowed"},
	} {
		if _, err := e.al.Append(x); err != nil {
			t.Fatal(err)
		}
	}

	code, m := getMonitor(t, e, "?window=900")
	if code != 200 {
		t.Fatalf("%d", code)
	}
	if m.WindowSeconds != 900 || m.Daemon.Runtime != "docker" || !m.Daemon.Egress || m.Daemon.Version == "" {
		t.Fatalf("daemon: %+v window %d", m.Daemon, m.WindowSeconds)
	}
	if m.Host.CPU != 30 || m.Host.MemUsed != 2<<30 || m.Host.DiskFree != 60<<30 {
		t.Fatalf("host must be the latest sample: %+v", m.Host)
	}
	if len(m.Computers) != 2 || m.Computers[0].Name != "demo" || !m.Computers[0].Running || m.Computers[0].CPU != 25 || m.Computers[0].MemLimit != 1<<30 {
		t.Fatalf("computers: %+v", m.Computers)
	}
	if m.Computers[1].Name != "idle" || m.Computers[1].Running || m.Computers[1].CPU != 0 || m.Computers[1].State != "stopped" {
		t.Fatalf("a stopped computer has no live numbers: %+v", m.Computers[1])
	}
	if len(m.Series.Times) != 60 || m.Series.Computers["demo"].MemLimit != 1<<30 {
		t.Fatalf("series: %d points", len(m.Series.Times))
	}
	if m.Totals.Blocked != 3 || m.Totals.AgentActions != 1 || m.Totals.NetworkAllowed != 1 {
		t.Fatalf("totals: %+v", m.Totals)
	}
	if !m.Audit.OK || m.Audit.Events < 6 {
		t.Fatalf("audit chain status: %+v", m.Audit)
	}
	folded := false
	for _, s := range m.Security {
		if s.Actor == "egress" && s.Count == 2 {
			folded = true
		}
	}
	if !folded || len(m.Activity.Times) != 30 {
		t.Fatalf("security events must fold repeats: %+v", m.Security)
	}
}

func TestMonitorWindowsAccessAndEmptyState(t *testing.T) {
	e := newEnv(t)
	if code, m := getMonitor(t, e, ""); code != 200 || m.WindowSeconds != 3600 {
		t.Fatalf("default window: %d %d", code, m.WindowSeconds)
	}
	for _, w := range []string{"900", "3600", "21600"} {
		if code, m := getMonitor(t, e, "?window="+w); code != 200 || len(m.Series.Times) != 60 {
			t.Fatalf("window %s: %d", w, code)
		}
	}
	for _, bad := range []string{"?window=5", "?window=abc", "?window=-1", "?window=86400", "?window="} {
		code, _ := getMonitor(t, e, bad)
		if bad == "?window=" {
			continue // empty means default
		}
		if code != http.StatusBadRequest {
			t.Errorf("%s: want 400 got %d", bad, code)
		}
	}
	// no samples, no computers, no events: an empty page, not an error
	code, m := getMonitor(t, e, "")
	if code != 200 || m.Computers == nil || m.Security == nil || m.Host.MemTotal != 0 {
		t.Fatalf("%d %+v", code, m)
	}
	if rec := e.do("GET", "/api/v1/monitor", "agent", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("an agent must not read monitoring data: %d", rec.Code)
	}
}
