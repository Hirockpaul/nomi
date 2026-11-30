package egress

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Event is one proxy decision, written as a JSON line.
type Event struct {
	Time    time.Time `json:"time"`
	Agent   string    `json:"agent"`
	Method  string    `json:"method"`
	Host    string    `json:"host"`
	Port    int       `json:"port"`
	Allowed bool      `json:"allowed"`
	Reason  string    `json:"reason,omitempty"`
	// Injected lists the names (never values) of headers the proxy added.
	Injected []string `json:"injected,omitempty"`
}

var blockedPrefixes = func() []netip.Prefix {
	var ps []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4",
		"::/96", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8", "64:ff9b::/96",
		// 6to4 and Teredo wrap an IPv4 address (possibly an internal one) in a
		// tunnel address; both are deprecated, so refuse them outright.
		"2002::/16", "2001::/32",
	} {
		ps = append(ps, netip.MustParsePrefix(s))
	}
	return ps
}()

// IsBlocked reports whether an address is in a range agents must never reach:
// loopback, private networks, link-local (including cloud metadata at
// 169.254.169.254), carrier-grade NAT and multicast. This stops an allowed
// hostname from being pointed at internal services (SSRF / DNS rebinding),
// because the check is applied to the resolved address that is dialled.
func IsBlocked(a netip.Addr) bool {
	a = a.WithZone("").Unmap() // a zone ("fe80::1%eth0") would make every prefix test miss
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Proxy is a forward proxy with a per-agent destination allowlist.
type Proxy struct {
	RulesPath string
	// AppliedPath, when set, receives the hash of the rules file each time new
	// rules take effect, so the daemon can wait until a policy change is live.
	AppliedPath string
	ackMu       sync.Mutex // guards acked and serializes writes of AppliedPath
	acked       string
	Events      io.Writer
	// Block decides which resolved addresses are refused. Defaults to IsBlocked.
	Block func(netip.Addr) bool
	// SecretsDir holds the secret files referenced by injection rules.
	SecretsDir string
	// CADir holds one directory per agent with ca.crt and ca.key
	// (default: "ca" next to the rules file).
	CADir string
	// UpstreamTLS configures TLS to real servers for intercepted hosts
	// (nil = system roots; tests supply their own).
	UpstreamTLS *tls.Config
	// DialHook replaces name resolution and dialling (tests only).
	DialHook func(ctx context.Context, addr string) (net.Conn, error)

	mu        sync.Mutex // guards the fields below and Events
	rules     Rules
	stamp     string
	listeners map[string]*listener
	tr        *http.Transport
	mitmTr    *http.Transport
	signers   map[string]*signerEntry
	unix      map[string]*listener // agents served over unix sockets (VM vsock)
}

type signerEntry struct {
	s   *Signer
	mod time.Time
}

type listener struct {
	agent string
	addr  string
	ln    net.Listener
	srv   *http.Server
}

// New returns a Proxy reading rules from path and logging events to w.
func New(rulesPath string, events io.Writer) *Proxy {
	p := &Proxy{RulesPath: rulesPath, Events: events, Block: IsBlocked, listeners: map[string]*listener{}, signers: map[string]*signerEntry{}, unix: map[string]*listener{}}
	p.tr = &http.Transport{
		Proxy:                 nil,
		DialContext:           func(ctx context.Context, _, addr string) (net.Conn, error) { return p.dialAddr(ctx, addr) },
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConnsPerHost:   4,
	}
	return p
}

// ReloadInterval is how often Run rechecks the rules file.
const ReloadInterval = 250 * time.Millisecond

// Run reloads rules and reconciles listeners until ctx ends.
func (p *Proxy) Run(ctx context.Context) error {
	t := time.NewTicker(ReloadInterval)
	defer t.Stop()
	for {
		if err := p.Reload(); err != nil {
			fmt.Fprintln(os.Stderr, "nomi-egress: reload:", err)
		}
		select {
		case <-ctx.Done():
			p.Shutdown()
			return nil
		case <-t.C:
		}
	}
}

// Reload re-reads the rules file if it changed, then reconciles listeners.
// Listeners that failed to start (for example because the agent's network
// interface is not up yet) are retried on every call.
func (p *Proxy) Reload() error {
	b, err := os.ReadFile(p.RulesPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // no rules yet: deny everything, listen on nothing
		}
		return err
	}
	sum := sha256.Sum256(b)
	stamp := hex.EncodeToString(sum[:])
	p.mu.Lock()
	changed := stamp != p.stamp
	p.mu.Unlock()
	if changed {
		var r Rules
		if err := json.Unmarshal(b, &r); err != nil {
			return fmt.Errorf("rules file is invalid, keeping previous rules: %w", err)
		}
		p.mu.Lock()
		p.rules, p.stamp = r, stamp
		p.mu.Unlock()
	}
	p.reconcile()
	p.acknowledge(stamp)
	return nil
}

// acknowledge records that the rules with this hash are live.
func (p *Proxy) acknowledge(stamp string) {
	p.ackMu.Lock()
	defer p.ackMu.Unlock()
	if p.AppliedPath == "" || p.acked == stamp {
		return
	}
	tmp := p.AppliedPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(stamp), 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, p.AppliedPath); err == nil {
		p.acked = stamp
	}
}

// localIPIn returns this machine's address inside the CIDR, if any.
func localIPIn(cidr string) (netip.Addr, bool) {
	pfx, err := netip.ParsePrefix(cidr)
	if err != nil {
		return netip.Addr{}, false
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return netip.Addr{}, false
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok && pfx.Contains(ip.Unmap()) {
				return ip.Unmap(), true
			}
		}
	}
	return netip.Addr{}, false
}

func (p *Proxy) reconcile() {
	p.mu.Lock()
	defer p.mu.Unlock()
	want := map[string]string{} // agent -> listen address
	for agent, a := range p.rules.Agents {
		if a.Port == 0 || a.Subnet == "" {
			continue
		}
		if ip, ok := localIPIn(a.Subnet); ok {
			want[agent] = net.JoinHostPort(ip.String(), strconv.Itoa(a.Port))
		}
	}
	for agent, l := range p.listeners {
		if want[agent] != l.addr {
			l.srv.Close()
			delete(p.listeners, agent)
		}
	}
	for agent, addr := range want {
		if _, ok := p.listeners[agent]; ok {
			continue
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "nomi-egress: listen %s for %s: %v\n", addr, agent, err)
			continue
		}
		l := &listener{agent: agent, addr: addr, ln: ln}
		l.srv = &http.Server{Handler: p.handler(agent), ReadHeaderTimeout: 10 * time.Second}
		p.listeners[agent] = l
		go l.srv.Serve(ln)
	}
}

// ServeUnix serves one agent over a unix socket at path. The agent is
// identified by the socket itself (nothing else can reach it), so no network
// port or subnet is involved. Used for Firecracker computers, whose only
// connection to the outside world is a vsock that the VMM maps to this socket.
// Calling it again for the same agent replaces the listener.
func (p *Proxy) ServeUnix(agent, path string) error {
	p.RemoveUnix(agent)
	_ = os.Remove(path) // a stale socket file from a previous run
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return err
	}
	l := &listener{agent: agent, addr: path, ln: ln}
	l.srv = &http.Server{Handler: p.handler(agent), ReadHeaderTimeout: 10 * time.Second}
	p.mu.Lock()
	p.unix[agent] = l
	p.mu.Unlock()
	go l.srv.Serve(ln)
	return nil
}

// RemoveUnix stops serving an agent's unix socket.
func (p *Proxy) RemoveUnix(agent string) {
	p.mu.Lock()
	l := p.unix[agent]
	delete(p.unix, agent)
	p.mu.Unlock()
	if l != nil {
		l.srv.Close()
		_ = os.Remove(l.addr)
	}
}

// Shutdown stops all listeners.
func (p *Proxy) Shutdown() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for agent, l := range p.listeners {
		l.srv.Close()
		delete(p.listeners, agent)
	}
	for agent, l := range p.unix {
		l.srv.Close()
		_ = os.Remove(l.addr)
		delete(p.unix, agent)
	}
}

// Addr returns the address an agent's listener is bound to (for tests), or nil.
func (p *Proxy) Addr(agent string) net.Addr {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l, ok := p.listeners[agent]; ok {
		return l.ln.Addr()
	}
	return nil
}

func (p *Proxy) log(e Event) {
	e.Time = time.Now().UTC()
	b, _ := json.Marshal(e)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Events != nil {
		_, _ = p.Events.Write(append(b, '\n'))
	}
}

func (p *Proxy) agentRules(agent string) (AgentRules, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, ok := p.rules.Agents[agent]
	return a, ok
}

// HostAllowed reports whether host matches an allow entry. "*.x.com" matches x.com
// itself and every subdomain of it (a.x.com, a.b.x.com); "x.com" matches only x.com.
func HostAllowed(allow []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return false
	}
	for _, pat := range allow {
		pat = strings.ToLower(pat)
		if strings.HasPrefix(pat, "*.") {
			if host == pat[2:] || strings.HasSuffix(host, pat[1:]) {
				return true
			}
		} else if pat == host {
			return true
		}
	}
	return false
}

func (p *Proxy) decide(agent, host string, port int) (bool, string) {
	a, ok := p.agentRules(agent)
	if !ok {
		return false, "agent has no network rules"
	}
	ports := a.Ports
	if len(ports) == 0 {
		ports = []int{80, 443}
	}
	okPort := false
	for _, pp := range ports {
		if pp == port {
			okPort = true
		}
	}
	if !okPort {
		return false, fmt.Sprintf("port %d is not allowed", port)
	}
	if a.Open {
		return true, "" // open-internet mode: any host; private and metadata ranges are still refused after DNS
	}
	if !HostAllowed(a.Allow, host) {
		return false, "host is not in the agent's network allowlist"
	}
	return true, ""
}

// dialAddr resolves host:port and dials only addresses that pass Block.
func (p *Proxy) dialAddr(ctx context.Context, addr string) (net.Conn, error) {
	if p.DialHook != nil {
		return p.DialHook(ctx, addr)
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		addrs, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", host, err)
		}
	}
	var lastErr error = errors.New("no usable address")
	blocked := 0
	for _, a := range addrs {
		if p.Block(a) {
			blocked++
			continue
		}
		d := net.Dialer{Timeout: 10 * time.Second}
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(a.String(), portStr))
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	if blocked == len(addrs) {
		return nil, errBlocked
	}
	return nil, lastErr
}

var errBlocked = errors.New("destination resolves to a blocked address range")

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func (p *Proxy) handler(agent string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			p.connect(agent, w, r)
			return
		}
		p.forward(agent, w, r)
	})
}

func splitHostPort(hostport, defPort string) (string, int, error) {
	h, ps, err := net.SplitHostPort(hostport)
	if err != nil {
		h, ps = hostport, defPort
		if strings.Contains(hostport, ":") && !strings.HasPrefix(hostport, "[") {
			return "", 0, err
		}
		h = strings.Trim(h, "[]")
	}
	port, err := strconv.Atoi(ps)
	return strings.ToLower(h), port, err
}

func (p *Proxy) deny(agent, method, host string, port int, reason string, w http.ResponseWriter) {
	p.log(Event{Agent: agent, Method: method, Host: host, Port: port, Allowed: false, Reason: reason})
	http.Error(w, "nomi: blocked by network policy: "+reason, http.StatusForbidden)
}

func (p *Proxy) connect(agent string, w http.ResponseWriter, r *http.Request) {
	host, port, err := splitHostPort(r.Host, "443")
	if err != nil {
		http.Error(w, "bad CONNECT target", http.StatusBadRequest)
		return
	}
	if ok, reason := p.decide(agent, host, port); !ok {
		p.deny(agent, "CONNECT", host, port, reason, w)
		return
	}
	if rules := p.injectFor(agent, host); len(rules) > 0 {
		p.intercept(agent, w, r, host, port, rules)
		return
	}
	up, err := p.dialAddr(r.Context(), net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		reason := err.Error()
		if errors.Is(err, errBlocked) {
			p.deny(agent, "CONNECT", host, port, reason, w)
			return
		}
		p.log(Event{Agent: agent, Method: "CONNECT", Host: host, Port: port, Allowed: true, Reason: "dial failed: " + reason})
		http.Error(w, "nomi: upstream connection failed", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	c, _, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	p.log(Event{Agent: agent, Method: "CONNECT", Host: host, Port: port, Allowed: true})
	_, _ = c.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	pipe(c, up)
}

func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if tc, ok := dst.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
	a.Close()
	b.Close()
}

func (p *Proxy) forward(agent string, w http.ResponseWriter, r *http.Request) {
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "nomi: this is a forward proxy; send absolute http:// URLs or CONNECT", http.StatusBadRequest)
		return
	}
	host, port, err := splitHostPort(r.URL.Host, "80")
	if err != nil {
		http.Error(w, "bad target", http.StatusBadRequest)
		return
	}
	if ok, reason := p.decide(agent, host, port); !ok {
		p.deny(agent, r.Method, host, port, reason, w)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	resp, err := p.tr.RoundTrip(out)
	if err != nil {
		if errors.Is(err, errBlocked) {
			p.deny(agent, r.Method, host, port, err.Error(), w)
			return
		}
		p.log(Event{Agent: agent, Method: r.Method, Host: host, Port: port, Allowed: true, Reason: "upstream error: " + err.Error()})
		http.Error(w, "nomi: upstream request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	p.log(Event{Agent: agent, Method: r.Method, Host: host, Port: port, Allowed: true})
	for _, h := range hopHeaders {
		resp.Header.Del(h)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
