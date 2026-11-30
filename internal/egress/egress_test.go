package egress

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestIsBlocked(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "172.31.255.255", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1", "::1", "fe80::1", "fc00::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1"} {
		if !IsBlocked(netip.MustParseAddr(s)) {
			t.Errorf("%s must be blocked", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "172.32.0.1", "2606:4700:4700::1111"} {
		if IsBlocked(netip.MustParseAddr(s)) {
			t.Errorf("%s must not be blocked", s)
		}
	}
}

func TestHostAllowed(t *testing.T) {
	allow := []string{"github.com", "*.python.org"}
	for h, want := range map[string]bool{
		"github.com": true, "GitHub.com": true, "github.com.": true, "api.github.com": false,
		// "*.python.org" covers python.org itself and every subdomain, but not look-alikes
		"docs.python.org": true, "a.b.python.org": true, "python.org": true, "PYTHON.org.": true,
		"evilpython.org": false, "python.org.evil.com": false, "xpython.org": false, "x.evil.org": false, "": false,
	} {
		if got := HostAllowed(allow, h); got != want {
			t.Errorf("HostAllowed(%q)=%v want %v", h, got, want)
		}
	}
}

func TestStorePortsAreStableAndFreed(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "rules.json"))
	a, _ := s.Ensure("a")
	b, _ := s.Ensure("b")
	a2, _ := s.Ensure("a")
	if a.Port != BasePort || b.Port != BasePort+1 || a2.Port != a.Port {
		t.Fatalf("%v %v %v", a, b, a2)
	}
	s.SetSubnet("a", "172.20.0.0/24")
	s.Set("a", []string{"x.com"}, []int{443}, nil)
	if a3, _ := s.Ensure("a"); a3.Port != a.Port || len(a3.Allow) != 1 || a3.Subnet != "172.20.0.0/24" {
		t.Fatalf("Set must keep port and subnet: %+v", a3)
	}
	s.Remove("a")
	if c, _ := s.Ensure("c"); c.Port != BasePort {
		t.Fatalf("freed port should be reused, got %d", c.Port)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) events(t *testing.T) []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Event
	for _, l := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		if l == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startProxy runs a proxy with the given rules. If allowLoopback, the IP block
// list is disabled so tests can use local upstreams.
func startProxy(t *testing.T, agent string, allow []string, ports []int, allowLoopback bool) (proxyAddr string, ev *syncBuf) {
	t.Helper()
	port := freePort(t)
	rf := filepath.Join(t.TempDir(), "rules.json")
	b, _ := json.Marshal(Rules{Agents: map[string]AgentRules{agent: {Port: port, Subnet: "127.0.0.0/8", Allow: allow, Ports: ports}}})
	os.WriteFile(rf, b, 0o600)
	ev = &syncBuf{}
	p := New(rf, ev)
	if allowLoopback {
		p.Block = func(netip.Addr) bool { return false }
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Shutdown)
	return fmt.Sprintf("127.0.0.1:%d", port), ev
}

func echoServer(t *testing.T) (host string, port int) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	return "localhost", l.Addr().(*net.TCPAddr).Port
}

func connect(t *testing.T, proxy, target string) (status string, conn net.Conn) {
	c, err := net.Dial("tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(c)
	line, _ := br.ReadString('\n')
	for {
		l, err := br.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	return strings.TrimSpace(line), c
}

func TestConnectAllowedTunnelsData(t *testing.T) {
	host, port := echoServer(t)
	proxy, ev := startProxy(t, "a", []string{host}, []int{port}, true)
	status, c := connect(t, proxy, fmt.Sprintf("%s:%d", host, port))
	defer c.Close()
	if !strings.Contains(status, "200") {
		t.Fatalf("status %q", status)
	}
	fmt.Fprint(c, "ping\n")
	got, _ := bufio.NewReader(c).ReadString('\n')
	if got != "ping\n" {
		t.Fatalf("echo %q", got)
	}
	if es := ev.events(t); len(es) == 0 || !es[0].Allowed || es[0].Agent != "a" || es[0].Host != host {
		t.Fatalf("%+v", es)
	}
}

func TestConnectDeniedCases(t *testing.T) {
	host, port := echoServer(t)
	proxy, ev := startProxy(t, "a", []string{host}, []int{port}, true)
	for name, target := range map[string]string{
		"host not allowed": fmt.Sprintf("evil.example:%d", port),
		"port not allowed": fmt.Sprintf("%s:%d", host, port+1),
		"ip literal":       fmt.Sprintf("127.0.0.1:%d", port),
	} {
		status, c := connect(t, proxy, target)
		c.Close()
		if !strings.Contains(status, "403") {
			t.Errorf("%s: want 403, got %q", name, status)
		}
	}
	for _, e := range ev.events(t) {
		if e.Allowed || e.Reason == "" {
			t.Errorf("denials must be logged with a reason: %+v", e)
		}
	}
}

func TestAllowlistedNameCannotReachPrivateAddresses(t *testing.T) {
	// "localhost" is allowlisted but resolves to loopback: the default block list must stop it.
	_, port := echoServer(t)
	proxy, ev := startProxy(t, "a", []string{"localhost", "127.0.0.1"}, []int{port}, false)
	for _, target := range []string{fmt.Sprintf("localhost:%d", port), fmt.Sprintf("127.0.0.1:%d", port)} {
		status, c := connect(t, proxy, target)
		c.Close()
		if !strings.Contains(status, "403") {
			t.Errorf("%s: SSRF to a private address must be refused, got %q", target, status)
		}
	}
	for _, e := range ev.events(t) {
		if e.Allowed {
			t.Errorf("must be logged as denied: %+v", e)
		}
	}
}

func TestHTTPForwardAndHeaders(t *testing.T) {
	var gotHeaders http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		fmt.Fprint(w, "hello from upstream")
	}))
	defer up.Close()
	u := strings.TrimPrefix(up.URL, "http://")
	host, portStr, _ := net.SplitHostPort(u)
	port, _ := strconv.Atoi(portStr)
	proxy, ev := startProxy(t, "a", []string{host}, []int{port}, true)

	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustURL("http://" + proxy))}}
	req, _ := http.NewRequest("GET", up.URL+"/x", nil)
	req.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello from upstream" {
		t.Fatalf("%q", body)
	}
	if gotHeaders.Get("Proxy-Authorization") != "" {
		t.Fatal("proxy credentials must not be forwarded upstream")
	}
	if es := ev.events(t); len(es) != 1 || !es[0].Allowed || es[0].Method != "GET" {
		t.Fatalf("%+v", es)
	}

	// not allowlisted host through the same proxy
	req, _ = http.NewRequest("GET", "http://not-allowed.example/", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 {
		t.Fatalf("want 403 got %d", resp.StatusCode)
	}
}

func TestEmptyRulesDenyEverythingAndReloadAppliesChanges(t *testing.T) {
	host, port := echoServer(t)
	proxy, _ := startProxy(t, "a", []string{}, nil, true)
	status, c := connect(t, proxy, fmt.Sprintf("%s:%d", host, port))
	c.Close()
	if !strings.Contains(status, "403") {
		t.Fatalf("empty allowlist must deny: %q", status)
	}
}

func TestReloadAddsRemovesAndRetriesListeners(t *testing.T) {
	rf := filepath.Join(t.TempDir(), "rules.json")
	p1, p2 := freePort(t), freePort(t)
	write := func(r Rules) {
		b, _ := json.Marshal(r)
		os.WriteFile(rf, b, 0o600)
	}
	p := New(rf, io.Discard)
	t.Cleanup(p.Shutdown)

	write(Rules{Agents: map[string]AgentRules{"a": {Port: p1, Subnet: "127.0.0.0/8"}}})
	p.Reload()
	if p.Addr("a") == nil || p.Addr("b") != nil {
		t.Fatal("expected only a's listener")
	}
	// b's network is not up yet (no local address in its subnet): no listener, and no crash
	write(Rules{Agents: map[string]AgentRules{"a": {Port: p1, Subnet: "127.0.0.0/8"}, "b": {Port: p2, Subnet: "203.0.113.0/24"}}})
	p.Reload()
	if p.Addr("b") != nil {
		t.Fatal("must not listen when the agent's subnet has no local interface")
	}
	// ...it comes up later: the next reconcile picks it up even though the file did not change
	write(Rules{Agents: map[string]AgentRules{"a": {Port: p1, Subnet: "127.0.0.0/8"}, "b": {Port: p2, Subnet: "127.0.0.0/8"}}})
	p.Reload()
	if p.Addr("b") == nil {
		t.Fatal("b should now listen")
	}
	write(Rules{Agents: map[string]AgentRules{"b": {Port: p2, Subnet: "127.0.0.0/8"}}})
	p.Reload()
	if p.Addr("a") != nil || p.Addr("b") == nil {
		t.Fatal("a must be removed, b kept")
	}
	// a corrupt file keeps the previous rules running
	os.WriteFile(rf, []byte("{not json"), 0o600)
	if err := p.Reload(); err == nil {
		t.Fatal("expected an error for a corrupt rules file")
	}
	if p.Addr("b") == nil {
		t.Fatal("previous rules must stay active after a bad reload")
	}
}

func TestAgentWithoutSubnetGetsNoListener(t *testing.T) {
	rf := filepath.Join(t.TempDir(), "rules.json")
	b, _ := json.Marshal(Rules{Agents: map[string]AgentRules{"a": {Port: freePort(t), Allow: []string{"x.com"}}}})
	os.WriteFile(rf, b, 0o600)
	p := New(rf, io.Discard)
	t.Cleanup(p.Shutdown)
	p.Reload()
	if p.Addr("a") != nil {
		t.Fatal("an agent whose network is unknown must not get a listener")
	}
}

func TestTailOnceNoLossNoReplay(t *testing.T) {
	dir := t.TempDir()
	ev, off := filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "off")
	var got []string
	fn := func(e Event) { got = append(got, e.Host) }
	line := func(h string) string { b, _ := json.Marshal(Event{Host: h}); return string(b) + "\n" }

	if err := TailOnce(ev, off, fn); err != nil || len(got) != 0 {
		t.Fatal("missing file must be a no-op")
	}
	os.WriteFile(ev, []byte(line("a")+line("b")+`{"host":"par`), 0o600) // last line incomplete
	TailOnce(ev, off, fn)
	if strings.Join(got, ",") != "a,b" {
		t.Fatalf("got %v", got)
	}
	TailOnce(ev, off, fn) // nothing new
	f, _ := os.OpenFile(ev, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`tial"}` + "\n" + line("c"))
	f.Close()
	TailOnce(ev, off, fn)
	if strings.Join(got, ",") != "a,b,partial,c" {
		t.Fatalf("got %v", got)
	}
}

func TestServeUnixIdentifiesAgentBySocketAndAppliesItsRules(t *testing.T) {
	host, port := echoServer(t)
	rf := filepath.Join(t.TempDir(), "rules.json")
	b, _ := json.Marshal(Rules{Agents: map[string]AgentRules{
		"a": {Allow: []string{host}, Ports: []int{port}},
		"b": {Allow: []string{}, Ports: []int{port}},
	}})
	os.WriteFile(rf, b, 0o600)
	ev := &syncBuf{}
	p := New(rf, ev)
	p.Block = func(netip.Addr) bool { return false }
	p.Reload()
	t.Cleanup(p.Shutdown)

	dir, _ := os.MkdirTemp("", "nomi-sock") // keep the path short: unix socket paths are limited
	t.Cleanup(func() { os.RemoveAll(dir) })
	sa, sb := filepath.Join(dir, "a.sock"), filepath.Join(dir, "b.sock")
	if err := p.ServeUnix("a", sa); err != nil {
		t.Fatal(err)
	}
	if err := p.ServeUnix("b", sb); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(sa); fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v", fi.Mode().Perm())
	}
	target := fmt.Sprintf("%s:%d", host, port)
	tunnel := func(sock string) string {
		c, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
		line, _ := bufio.NewReader(c).ReadString('\n')
		return strings.TrimSpace(line)
	}
	if got := tunnel(sa); !strings.Contains(got, "200") {
		t.Fatalf("agent a is allowed: %q", got)
	}
	if got := tunnel(sb); !strings.Contains(got, "403") {
		t.Fatalf("agent b has an empty allowlist: %q", got)
	}
	var agents []string
	for _, e := range ev.events(t) {
		agents = append(agents, fmt.Sprintf("%s:%v", e.Agent, e.Allowed))
	}
	if strings.Join(agents, ",") != "a:true,b:false" {
		t.Fatalf("events attributed to the wrong agent: %v", agents)
	}
	p.RemoveUnix("a")
	if _, err := os.Stat(sa); err == nil {
		t.Fatal("RemoveUnix must delete the socket file")
	}
	if _, err := net.Dial("unix", sa); err == nil {
		t.Fatal("removed agent must not be reachable")
	}
}
