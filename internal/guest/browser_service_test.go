package guest

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mdlayher/vsock"
)

type fakeAddrConn struct {
	net.Conn
	addr    net.Addr
	closed  bool
	closeCh chan struct{}
}

func (c *fakeAddrConn) RemoteAddr() net.Addr { return c.addr }
func (c *fakeAddrConn) Close() error {
	if !c.closed {
		c.closed = true
		close(c.closeCh)
	}
	return nil
}

type fakeListener struct{ conns chan net.Conn }

func (l *fakeListener) Accept() (net.Conn, error) {
	c, ok := <-l.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (l *fakeListener) Close() error   { return nil }
func (l *fakeListener) Addr() net.Addr { return &net.UnixAddr{} }

func TestHostOnlyDropsEveryPeerButTheHost(t *testing.T) {
	guestPeer := &fakeAddrConn{addr: &vsock.Addr{ContextID: 3, Port: 5000}, closeCh: make(chan struct{})}
	loopback := &fakeAddrConn{addr: &vsock.Addr{ContextID: vsock.Local, Port: 5000}, closeCh: make(chan struct{})}
	notVsock := &fakeAddrConn{addr: &net.UnixAddr{Name: "x"}, closeCh: make(chan struct{})}
	host := &fakeAddrConn{addr: &vsock.Addr{ContextID: vsock.Host, Port: 5000}, closeCh: make(chan struct{})}
	l := &fakeListener{conns: make(chan net.Conn, 4)}
	for _, c := range []net.Conn{guestPeer, loopback, notVsock, host} {
		l.conns <- c
	}
	got, err := HostOnly(l, IsVsockHost).Accept()
	if err != nil || got != net.Conn(host) {
		t.Fatalf("Accept returned %v, %v; want the host connection", got, err)
	}
	for name, c := range map[string]*fakeAddrConn{"another guest process": guestPeer, "vsock loopback": loopback, "non-vsock peer": notVsock} {
		select {
		case <-c.closeCh:
		case <-time.After(time.Second):
			t.Errorf("%s must be closed, not served", name)
		}
	}
}

func TestWriteXauthorityIsPrivateAndParses(t *testing.T) {
	p := filepath.Join(t.TempDir(), "Xauthority")
	if err := WriteXauthority(p, "nomi-dev", "99"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	b, _ := os.ReadFile(p)
	fam := binary.BigEndian.Uint16(b)
	b = b[2:]
	field := func() string {
		n := int(binary.BigEndian.Uint16(b))
		v := string(b[2 : 2+n])
		b = b[2+n:]
		return v
	}
	host, num, name, cookie := field(), field(), field(), field()
	if fam != 256 || host != "nomi-dev" || num != "99" || name != "MIT-MAGIC-COOKIE-1" || len(cookie) != 16 || len(b) != 0 {
		t.Fatalf("bad entry: fam=%d host=%q num=%q name=%q cookie=%d left=%d", fam, host, num, name, len(cookie), len(b))
	}
	// a second file gets a different cookie
	p2 := filepath.Join(t.TempDir(), "X2")
	WriteXauthority(p2, "nomi-dev", "99")
	b2, _ := os.ReadFile(p2)
	if string(b2) == string(append([]byte{}, mustRead(t, p)...)) {
		t.Fatal("cookies must be random")
	}
}

func mustRead(t *testing.T, p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBrowserEnvIsSeparateFromTheAgentEnv(t *testing.T) {
	o := BootOptions{Egress: true, Broker: true}
	agent := strings.Join(ChildEnv(o), " ")
	browser := strings.Join(BrowserEnv(o), " ")
	if !strings.Contains(agent, BrokerEnv+"=1") {
		t.Error("the agent must be told the browser service exists")
	}
	if strings.Contains(browser, "HOME=/home/agent") || !strings.Contains(browser, "HOME="+BrowserHome) {
		t.Errorf("browser service needs its own home: %s", browser)
	}
	if strings.Contains(browser, BrokerEnv) || strings.Contains(browser, "NOMI_VSOCK") {
		t.Errorf("browser service must not inherit agent-only variables: %s", browser)
	}
	if !strings.Contains(browser, "HTTP_PROXY=") {
		t.Error("browser traffic must still go through the egress proxy")
	}
	if strings.Contains(strings.Join(ChildEnv(BootOptions{}), " "), BrokerEnv) {
		t.Error("an image without the browser user must not set the broker flag")
	}
}

func TestBrowserServerExposesOnlyBrowserEndpoints(t *testing.T) {
	s := NewBrowserServer(nil, ":99", "/x")
	for _, p := range []string{"/v1/exec", "/v1/files/read", "/v1/files/write", "/v1/files/list", "/v1/pty"} {
		if rec := post(t, s, p, map[string]any{}); rec.Code != 404 && rec.Code != 405 {
			t.Errorf("%s must not exist on the browser service, got %d", p, rec.Code)
		}
	}
	if rec := post(t, s, "/v1/ping", map[string]any{}); rec.Code != 200 {
		t.Errorf("ping: %d", rec.Code)
	}
	if !strings.Contains(strings.Join(s.env(), " "), "XAUTHORITY=/x") {
		t.Error("the browser display needs its authority file")
	}
}
