package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Hirockpaul/nomi/internal/secrets"
)

const secretValue = "s3cr3t-token-VALUE"

type fixture struct {
	proxyAddr string
	events    *syncBuf
	upstream  *httptest.Server
	seen      *seenReqs
	secretsFS secrets.Store
	cas       CAStore
	proxy     *Proxy
}

type seenReqs struct {
	mu   sync.Mutex
	list []http.Header
	n    int
}

func (s *seenReqs) add(h http.Header) {
	s.mu.Lock()
	s.list = append(s.list, h.Clone())
	s.n++
	s.mu.Unlock()
}
func (s *seenReqs) last() http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.list) == 0 {
		return nil
	}
	return s.list[len(s.list)-1]
}
func (s *seenReqs) count() int { s.mu.Lock(); defer s.mu.Unlock(); return s.n }

// newFixture builds a proxy for agent "a" that intercepts example.com:443
// (injecting Authorization) while other.test:443 is only allowlisted.
func newFixture(t *testing.T, mutate func(h http.ResponseWriter)) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{seen: &seenReqs{}, events: &syncBuf{}}

	f.upstream = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.seen.add(r.Header)
		if mutate != nil {
			mutate(w)
		}
		fmt.Fprint(w, "upstream says hi; path="+r.URL.Path)
	}))
	t.Cleanup(f.upstream.Close)

	f.secretsFS = secrets.Store{Dir: filepath.Join(dir, "secrets")}
	if err := f.secretsFS.Set("TOK", []byte(secretValue)); err != nil {
		t.Fatal(err)
	}
	f.cas = CAStore{Dir: filepath.Join(dir, "ca")}
	for _, a := range []string{"a", "b"} {
		if _, err := f.cas.Ensure(a); err != nil {
			t.Fatal(err)
		}
	}

	port := freePort(t)
	rf := filepath.Join(dir, "rules.json")
	rules := Rules{Agents: map[string]AgentRules{"a": {
		Port: port, Subnet: "127.0.0.0/8", Allow: []string{"example.com", "other.test"}, Ports: []int{443},
		Inject: []InjectRule{{Host: "example.com", Header: "Authorization", Value: "Bearer {{secret:TOK}}"}},
	}}}
	b, _ := json.Marshal(rules)
	os.WriteFile(rf, b, 0o600)

	pool := x509.NewCertPool()
	pool.AddCert(f.upstream.Certificate())
	p := New(rf, f.events)
	p.SecretsDir, p.CADir = f.secretsFS.Dir, f.cas.Dir
	p.UpstreamTLS = &tls.Config{RootCAs: pool}
	p.Block = func(netip.Addr) bool { return false }
	upAddr := strings.TrimPrefix(f.upstream.URL, "https://")
	p.DialHook = func(_ context.Context, addr string) (net.Conn, error) { return net.Dial("tcp", upAddr) }
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Shutdown)
	f.proxy = p
	f.proxyAddr = fmt.Sprintf("127.0.0.1:%d", port)
	return f
}

func caPool(t *testing.T, cas CAStore, agent string) *x509.CertPool {
	b, err := os.ReadFile(cas.CertPath(agent))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		t.Fatal("bad CA pem")
	}
	return pool
}

// client returns an HTTP client that goes through the proxy and trusts pool.
func (f *fixture) client(pool *x509.CertPool) *http.Client {
	pu, _ := url.Parse("http://" + f.proxyAddr)
	return &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(pu),
		TLSClientConfig: &tls.Config{RootCAs: pool},
	}}
}

func TestInjectionReachesUpstreamAndOnlyThere(t *testing.T) {
	f := newFixture(t, nil)
	c := f.client(caPool(t, f.cas, "a"))

	req, _ := http.NewRequest("GET", "https://example.com/v1/user?x=1", nil)
	req.Header.Set("Authorization", "Bearer attacker-supplied") // the agent tries to override it
	req.Header.Set("X-Other", "kept")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	got := f.seen.last()
	if got.Get("Authorization") != "Bearer "+secretValue {
		t.Fatalf("upstream saw Authorization %q", got.Get("Authorization"))
	}
	if got.Get("X-Other") != "kept" {
		t.Fatal("other headers must pass through")
	}
	if string(body) != "upstream says hi; path=/v1/user" {
		t.Fatalf("body %q", body)
	}
	// the agent-side response must not contain the secret anywhere
	dump := fmt.Sprint(resp.Header) + string(body)
	if strings.Contains(dump, secretValue) {
		t.Fatal("secret leaked to the agent in the response")
	}
	// the agent sees a certificate from ITS CA, not the upstream's
	if cert := resp.TLS.PeerCertificates[0]; cert.Issuer.CommonName != "Nomi egress CA (a)" {
		t.Fatalf("issuer %q", cert.Issuer.CommonName)
	}
	// events carry header NAMES only
	evs := f.events.events(t)
	last := evs[len(evs)-1]
	if !last.Allowed || len(last.Injected) != 1 || last.Injected[0] != "Authorization" {
		t.Fatalf("%+v", last)
	}
	if strings.Contains(fmt.Sprintf("%+v", evs), secretValue) || strings.Contains(f.events.b.String(), secretValue) {
		t.Fatal("secret leaked into the proxy event log")
	}
}

func TestAgentMustTrustItsOwnCAAndNobodyElses(t *testing.T) {
	f := newFixture(t, nil)
	// system roots: not trusted
	if _, err := f.client(nil).Get("https://example.com/"); err == nil {
		t.Fatal("a client without the Nomi CA must fail TLS verification")
	}
	// another agent's CA must not validate this agent's interception certificate
	if _, err := f.client(caPool(t, f.cas, "b")).Get("https://example.com/"); err == nil {
		t.Fatal("agent b's CA must not validate agent a's intercepted certificate")
	}
	if f.seen.count() != 0 {
		t.Fatal("no request may reach the upstream when the client rejects the certificate")
	}
}

func TestNonInjectedHostsAreBlindTunnelsNotIntercepted(t *testing.T) {
	f := newFixture(t, nil)
	pool := x509.NewCertPool()
	pool.AddCert(f.upstream.Certificate()) // the REAL upstream certificate
	c := f.client(pool)
	req, _ := http.NewRequest("GET", "https://other.test/", nil)
	req.Header.Set("Authorization", "Bearer mine")
	req.Host = "other.test"
	// the upstream cert is valid for example.com/127.0.0.1, so verify against example.com via ServerName override
	c.Transport.(*http.Transport).TLSClientConfig.ServerName = "example.com"
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("a non-injected host must be a pass-through tunnel showing the real certificate: %v", err)
	}
	resp.Body.Close()
	if resp.TLS.PeerCertificates[0].Issuer.CommonName == "Nomi egress CA (a)" {
		t.Fatal("other.test must not be intercepted")
	}
	if f.seen.last().Get("Authorization") != "Bearer mine" {
		t.Fatalf("headers to non-injected hosts must be untouched, got %q", f.seen.last().Get("Authorization"))
	}
}

func TestReflectedCredentialIsScrubbedFromResponse(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter) {
		w.Header().Set("Authorization", "Bearer "+secretValue)
		w.Header().Set("X-Echo", "you sent: Bearer "+secretValue)
		w.Header().Set("X-Safe", "fine")
	})
	resp, err := f.client(caPool(t, f.cas, "a")).Get("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Authorization") != "" || resp.Header.Get("X-Echo") != "" {
		t.Fatalf("reflected credential reached the agent: %v", resp.Header)
	}
	if resp.Header.Get("X-Safe") != "fine" {
		t.Fatal("unrelated headers must survive")
	}
}

func TestSecretRotationAppliesToTheNextRequest(t *testing.T) {
	f := newFixture(t, nil)
	c := f.client(caPool(t, f.cas, "a"))
	c.Get("https://example.com/")
	if f.seen.last().Get("Authorization") != "Bearer "+secretValue {
		t.Fatal("initial value")
	}
	f.secretsFS.Set("TOK", []byte("rotated-value"))
	c.Get("https://example.com/") // same keep-alive tunnel: resolved per request
	if f.seen.last().Get("Authorization") != "Bearer rotated-value" {
		t.Fatalf("rotation not applied: %q", f.seen.last().Get("Authorization"))
	}
}

func TestMissingOrTaintedSecretFailsClosed(t *testing.T) {
	f := newFixture(t, nil)
	c := f.client(caPool(t, f.cas, "a"))

	before := f.seen.count()
	f.secretsFS.Delete("TOK")
	resp, err := c.Get("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || strings.Contains(string(body), "TOK") {
		t.Fatalf("missing secret: %d %q (must be 502 and not name the secret)", resp.StatusCode, body)
	}
	// a secret file tampered with on disk (CRLF) must never be turned into headers
	os.WriteFile(filepath.Join(f.secretsFS.Dir, "TOK"), []byte("x\r\nX-Injected: yes"), 0o600)
	resp, err = c.Get("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Fatalf("tainted secret: %d", resp.StatusCode)
	}
	if f.seen.count() != before {
		t.Fatal("no request may reach the upstream without a valid credential")
	}
}

func TestHostHeaderMismatchAndUpgradeRefused(t *testing.T) {
	f := newFixture(t, nil)
	c := f.client(caPool(t, f.cas, "a"))
	req, _ := http.NewRequest("GET", "https://example.com/", nil)
	req.Host = "other.test" // try to use the credentialed tunnel for another host
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMisdirectedRequest {
		t.Fatalf("want 421 got %d", resp.StatusCode)
	}
	req, _ = http.NewRequest("GET", "https://example.com/ws", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("want 501 got %d", resp.StatusCode)
	}
	if f.seen.count() != 0 {
		t.Fatal("refused requests must not reach the upstream")
	}
}

func TestMissingCAFailsClosedWithoutTunnelling(t *testing.T) {
	f := newFixture(t, nil)
	f.cas.Remove("a")
	conn, err := net.Dial("tcp", f.proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	line, _ := bufio.NewReader(conn).ReadString('\n')
	if !strings.Contains(line, "502") {
		t.Fatalf("want 502 when the CA is missing, got %q", line)
	}
}

func TestOnlyAllowlistedPortsAreIntercepted(t *testing.T) {
	f := newFixture(t, nil)
	conn, _ := net.Dial("tcp", f.proxyAddr)
	defer conn.Close()
	fmt.Fprint(conn, "CONNECT example.com:8443 HTTP/1.1\r\nHost: example.com:8443\r\n\r\n")
	line, _ := bufio.NewReader(conn).ReadString('\n')
	if !strings.Contains(line, "403") {
		t.Fatalf("got %q", line)
	}
}

func TestCAProperties(t *testing.T) {
	certPEM, keyPEM, err := GenerateCA("a")
	if err != nil || len(certPEM) == 0 || len(keyPEM) == 0 {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cs := CAStore{Dir: dir}
	path, err := cs.Ensure("a")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := cs.Ensure("a"); again != path {
		t.Fatal("Ensure must be idempotent")
	}
	ki, _ := os.Stat(filepath.Join(dir, "a", "ca.key"))
	if ki.Mode().Perm() != 0o600 {
		t.Fatalf("CA key mode %v", ki.Mode().Perm())
	}
	sg, err := LoadSigner(filepath.Join(dir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := sg.Leaf("api.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := sg.Leaf("api.example.com"); again != leaf {
		t.Fatal("leaf certificates must be cached")
	}
	pool := x509.NewCertPool()
	b, _ := os.ReadFile(path)
	pool.AppendCertsFromPEM(b)
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "api.example.com"}); err != nil {
		t.Fatalf("leaf must verify against the CA: %v", err)
	}
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "evil.com"}); err == nil {
		t.Fatal("leaf must be valid only for its host")
	}
	ca, _ := x509.ParseCertificate(mustPEM(b))
	if !ca.IsCA || ca.MaxPathLen != 0 || !ca.MaxPathLenZero {
		t.Fatal("CA must not be able to issue sub-CAs")
	}
	cs.Remove("a")
	if _, err := os.Stat(filepath.Join(dir, "a")); err == nil {
		t.Fatal("Remove must delete the key")
	}
}
