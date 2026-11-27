package egress

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"crypto/tls"
	"os"

	"github.com/Hirockpaul/nomi/internal/secrets"
)

// injectFor returns the injection rules that apply to host for this agent.
func (p *Proxy) injectFor(agent, host string) []InjectRule {
	a, ok := p.agentRules(agent)
	if !ok {
		return nil
	}
	var out []InjectRule
	for _, r := range a.Inject {
		if strings.EqualFold(r.Host, host) {
			out = append(out, r)
		}
	}
	return out
}

func (p *Proxy) caDir() string {
	if p.CADir != "" {
		return p.CADir
	}
	return filepath.Join(filepath.Dir(p.RulesPath), "ca")
}

// signerFor loads (and reloads when it changes) the agent's CA signer.
func (p *Proxy) signerFor(agent string) (*Signer, error) {
	dir := filepath.Join(p.caDir(), agent)
	fi, err := os.Stat(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.signers[agent]; ok && e.mod.Equal(fi.ModTime()) {
		return e.s, nil
	}
	s, err := LoadSigner(dir)
	if err != nil {
		return nil, err
	}
	p.signers[agent] = &signerEntry{s: s, mod: fi.ModTime()}
	return s, nil
}

func (p *Proxy) secret(name string) ([]byte, error) {
	return secrets.Store{Dir: p.SecretsDir}.Get(name)
}

func (p *Proxy) interceptTransport() *http.Transport {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.mitmTr == nil {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if p.UpstreamTLS != nil {
			cfg = p.UpstreamTLS.Clone()
		}
		p.mitmTr = &http.Transport{
			Proxy:                 nil,
			DialContext:           func(ctx context.Context, _, addr string) (net.Conn, error) { return p.dialAddr(ctx, addr) },
			TLSClientConfig:       cfg,
			TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{}, // HTTP/1.1 only
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       30 * time.Second,
			MaxIdleConnsPerHost:   4,
		}
	}
	return p.mitmTr
}

// intercept terminates TLS for a host that has injection rules, adds the
// configured headers to each request, and forwards it to the real server over a
// separately verified TLS connection. Only these hosts are intercepted; every
// other CONNECT is a blind tunnel.
func (p *Proxy) intercept(agent string, w http.ResponseWriter, r *http.Request, host string, port int, rules []InjectRule) {
	names := make([]string, 0, len(rules))
	for _, ru := range rules {
		names = append(names, ru.Header)
	}
	signer, err := p.signerFor(agent)
	if err != nil {
		p.log(Event{Agent: agent, Method: "CONNECT", Host: host, Port: port, Allowed: false, Reason: "credential injection unavailable: no CA for this agent"})
		http.Error(w, "nomi: credential injection is not set up for this computer (recreate the agent)", http.StatusBadGateway)
		return
	}
	leaf, err := signer.Leaf(host)
	if err != nil {
		http.Error(w, "nomi: certificate error", http.StatusInternalServerError)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	raw, _, err := hj.Hijack()
	if err != nil {
		return
	}
	_, _ = raw.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

	tc := tls.Server(raw, &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		NextProtos:   []string{"http/1.1"},
		MinVersion:   tls.VersionTLS12,
	})
	_ = tc.SetDeadline(time.Now().Add(15 * time.Second))
	if err := tc.Handshake(); err != nil {
		tc.Close()
		p.log(Event{Agent: agent, Method: "CONNECT", Host: host, Port: port, Allowed: true, Reason: "client did not trust the Nomi CA: " + err.Error()})
		return
	}
	_ = tc.SetDeadline(time.Time{})

	srv := &http.Server{
		Handler:           p.interceptHandler(agent, host, port, rules, names),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	_ = srv.Serve(newOneShotListener(tc))
}

func (p *Proxy) interceptHandler(agent, host string, port int, rules []InjectRule, names []string) http.Handler {
	hostport := host
	if port != 443 {
		hostport = net.JoinHostPort(host, strconv.Itoa(port))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqHost := strings.ToLower(strings.TrimSuffix(r.Host, ":"+strconv.Itoa(port)))
		if reqHost != host {
			// The tunnel was opened for one host; a different Host header
			// would be an attempt to use this credential-bearing channel elsewhere.
			p.log(Event{Agent: agent, Method: r.Method, Host: host, Port: port, Allowed: false, Reason: "Host header does not match the tunnel"})
			http.Error(w, "nomi: Host header does not match the connection", http.StatusMisdirectedRequest)
			return
		}
		if r.Header.Get("Upgrade") != "" || r.Method == http.MethodConnect {
			http.Error(w, "nomi: upgrades are not supported on credential-injected hosts", http.StatusNotImplemented)
			return
		}

		type injected struct{ name, value string }
		var heads []injected
		var used [][]byte
		for _, ru := range rules {
			v, u, err := secrets.Expand(ru.Value, p.secret)
			if err != nil {
				// Deliberately generic: never echo secret names or values to the agent.
				p.log(Event{Agent: agent, Method: r.Method, Host: host, Port: port, Allowed: true, Reason: "credential unavailable for " + ru.Header})
				http.Error(w, "nomi: the credential for this host is unavailable", http.StatusBadGateway)
				return
			}
			heads = append(heads, injected{ru.Header, v})
			used = append(used, u...)
		}

		out := r.Clone(r.Context())
		out.RequestURI = ""
		out.URL = &url.URL{Scheme: "https", Host: hostport, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
		for _, h := range hopHeaders {
			out.Header.Del(h)
		}
		for _, h := range heads {
			out.Header.Del(h.name)
			out.Header.Set(h.name, h.value) // replaces anything the agent sent
		}
		resp, err := p.interceptTransport().RoundTrip(out)
		if err != nil {
			p.log(Event{Agent: agent, Method: r.Method, Host: host, Port: port, Allowed: true, Injected: names, Reason: "upstream error: " + err.Error()})
			http.Error(w, "nomi: upstream request failed", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		p.log(Event{Agent: agent, Method: r.Method, Host: host, Port: port, Allowed: true, Injected: names})

		for _, h := range hopHeaders {
			resp.Header.Del(h)
		}
		// A server that reflects the credential back must not hand it to the agent.
		for k, vs := range resp.Header {
			drop := false
			for _, h := range heads {
				if strings.EqualFold(k, h.name) {
					drop = true
				}
			}
			for _, v := range vs {
				for _, u := range used {
					if len(u) > 0 && strings.Contains(v, string(u)) {
						drop = true
					}
				}
			}
			if drop {
				resp.Header.Del(k)
			}
		}
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
}

// oneShotListener hands a single connection to http.Server.Serve and then
// blocks until that connection closes, so Serve returns when the client is gone.
type oneShotListener struct {
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

type notifyConn struct {
	net.Conn
	l *oneShotListener
}

func (c *notifyConn) Close() error {
	c.l.once.Do(func() { close(c.l.done) })
	return c.Conn.Close()
}

func newOneShotListener(c net.Conn) *oneShotListener {
	l := &oneShotListener{ch: make(chan net.Conn, 1), done: make(chan struct{})}
	l.ch <- &notifyConn{Conn: c, l: l}
	return l
}

func (l *oneShotListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *oneShotListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *oneShotListener) Addr() net.Addr { return &net.TCPAddr{} }
