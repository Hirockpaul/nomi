package api_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Hirockpaul/nomi/internal/api"
	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/client"
	"github.com/Hirockpaul/nomi/internal/guest"
)

// fakeGuest is the guest side of a terminal: it upper-cases input, records
// resizes, and answers "exit" with an exit frame (code 5).
type fakeGuest struct {
	mu      sync.Mutex
	resizes [][2]int
	closed  int
	queries []url.Values
	screen  [][]byte // when set, the guest is a screen stream sending these pictures
}

func (g *fakeGuest) serve(c net.Conn) {
	defer func() { g.mu.Lock(); g.closed++; g.mu.Unlock() }()
	defer c.Close()
	if len(g.screen) > 0 {
		for _, img := range g.screen {
			if guest.WriteFrame(c, guest.FrameImage, img) != nil {
				return
			}
		}
		for { // then idle until the daemon hangs up
			if _, _, err := guest.ReadFrame(c); err != nil {
				return
			}
		}
	}
	for {
		typ, p, err := guest.ReadFrame(c)
		if err != nil {
			return
		}
		switch typ {
		case guest.FrameData:
			if strings.TrimSpace(string(p)) == "exit" {
				guest.WriteFrame(c, guest.FrameExit, guest.ExitPayload(5))
				return
			}
			guest.WriteFrame(c, guest.FrameData, bytes.ToUpper(p))
		case guest.FrameResize:
			cols, rows, _ := guest.ParseResize(p)
			g.mu.Lock()
			g.resizes = append(g.resizes, [2]int{int(cols), int(rows)})
			g.mu.Unlock()
		}
	}
}

func (g *fakeGuest) snapshot() (resizes [][2]int, closed int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([][2]int(nil), g.resizes...), g.closed
}

func wsURL(srv *httptest.Server, path string) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http") + path
}

func readText(t *testing.T, c *websocket.Conn) (websocket.MessageType, []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mt, b, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return mt, b
}

func TestTerminalEndToEndOverWebSocket(t *testing.T) {
	e := newEnv(t)
	g := &fakeGuest{}
	e.rt.guest = g
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	ctx := context.Background()

	c, _, err := websocket.Dial(ctx, wsURL(srv, "/ws/v1/agents/a/terminal?cols=100&rows=30&term=vt100"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if err := c.Write(ctx, websocket.MessageBinary, []byte("hello terminal")); err != nil {
		t.Fatal(err)
	}
	if mt, b := readText(t, c); mt != websocket.MessageBinary || string(b) != "HELLO TERMINAL" {
		t.Fatalf("%v %q", mt, b)
	}
	c.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":132,"rows":43}`))
	c.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":0,"rows":43}`))     // invalid: ignored
	c.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":99999,"rows":10}`)) // invalid: ignored
	c.Write(ctx, websocket.MessageText, []byte(`{"type":"nonsense"}`))                      // ignored
	c.Write(ctx, websocket.MessageText, []byte(`not json`))                                 // ignored
	c.Write(ctx, websocket.MessageBinary, []byte("exit\n"))
	mt, b := readText(t, c)
	if mt != websocket.MessageText || !strings.Contains(string(b), `"type":"exit"`) || !strings.Contains(string(b), `"code":5`) {
		t.Fatalf("expected an exit message with code 5, got %v %q", mt, b)
	}
	time.Sleep(100 * time.Millisecond)
	resizes, closed := g.snapshot()
	if len(resizes) != 1 || resizes[0] != [2]int{132, 43} {
		t.Fatalf("only the valid resize may reach the guest: %v", resizes)
	}
	if closed != 1 {
		t.Fatalf("the guest session must be closed when the terminal ends, closed=%d", closed)
	}
	if q := e.rt.lastStreamQuery(); q.Get("cols") != "100" || q.Get("rows") != "30" || q.Get("term") != "vt100" {
		t.Fatalf("parameters must reach the guest: %v", q)
	}
}

func TestTerminalClientDisconnectHangsUpTheGuest(t *testing.T) {
	e := newEnv(t)
	g := &fakeGuest{}
	e.rt.guest = g
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	ctx := context.Background()
	c, _, err := websocket.Dial(ctx, wsURL(srv, "/ws/v1/agents/a/terminal"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Write(ctx, websocket.MessageBinary, []byte("x"))
	readText(t, c)
	c.CloseNow() // the user's connection drops without a goodbye
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, closed := g.snapshot(); closed == 1 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the guest session (and so the shell) must be closed when the user disconnects")
}

func TestTerminalIsAdminOnlyRefusedBeforeUpgradeAndAudited(t *testing.T) {
	e := newEnv(t)
	e.rt.guest = &fakeGuest{}
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	ctx := context.Background()

	dialStatus := func(path string, hdr http.Header) int {
		_, resp, err := websocket.Dial(ctx, wsURL(srv, path), &websocket.DialOptions{HTTPHeader: hdr})
		if err == nil {
			t.Fatalf("%s: dial must fail", path)
		}
		if resp == nil {
			t.Fatalf("%s: expected an HTTP response, got %v", path, err)
		}
		return resp.StatusCode
	}
	if code := dialStatus("/ws/v1/agents/a/terminal", http.Header{api.ActorHeader: {"agent"}}); code != 403 {
		t.Fatalf("an agent must never get a terminal: %d", code)
	}
	if code := dialStatus("/ws/v1/agents/a/terminal", http.Header{"Origin": {"http://evil.example"}}); code != 403 {
		t.Fatalf("a browser-origin request must be refused: %d", code)
	}
	for _, q := range []string{"cols=abc", "cols=0", "rows=100000", "term=bad%20term", "term=a;b"} {
		if code := dialStatus("/ws/v1/agents/a/terminal?"+q, nil); code != 400 {
			t.Errorf("%s: want 400 got %d", q, code)
		}
	}
	e.rt.notRunning = true
	if code := dialStatus("/ws/v1/agents/a/terminal", nil); code != 409 {
		t.Fatalf("a stopped computer must be a clean 409 before the upgrade, got %d", code)
	}
	e.rt.notRunning = false
	if code := dialStatus("/ws/v1/agents/BAD_NAME/terminal", nil); code != 400 {
		t.Fatalf("invalid agent name: %d", code)
	}

	// a successful session is audited, with no content
	c, _, err := websocket.Dial(ctx, wsURL(srv, "/ws/v1/agents/a/terminal"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Write(ctx, websocket.MessageBinary, []byte("my-secret-password-typed-by-the-human"))
	readText(t, c)
	c.Write(ctx, websocket.MessageBinary, []byte("exit\n"))
	readText(t, c)
	c.CloseNow()
	time.Sleep(200 * time.Millisecond)
	evs, _ := audit.Read(e.path, "", 0)
	var got []string
	for _, ev := range evs {
		if ev.Action == "terminal" {
			got = append(got, ev.Actor+":"+ev.Result)
		}
	}
	if strings.Join(got, ",") != "admin:opened,admin:closed" {
		t.Fatalf("audit: %v", got)
	}
	raw, _ := os.ReadFile(e.path)
	if strings.Contains(string(raw), "my-secret-password") || strings.Contains(strings.ToUpper(string(raw)), "MY-SECRET-PASSWORD") {
		t.Fatal("terminal content must never be written to the audit log")
	}
	var denied bool
	for _, ev := range evs {
		if ev.Actor == "agent" && ev.Result == "denied" && strings.Contains(ev.Action, "terminal") {
			denied = true
		}
	}
	if !denied {
		t.Fatal("an agent's attempt to open a terminal must be audited as denied")
	}
}

func TestTerminalPerAgentLimit(t *testing.T) {
	e := newEnv(t)
	e.rt.guest = &fakeGuest{}
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	ctx := context.Background()
	var open []*websocket.Conn
	for i := 0; i < api.MaxTerminalsPerAgent; i++ {
		c, _, err := websocket.Dial(ctx, wsURL(srv, "/ws/v1/agents/a/terminal"), nil)
		if err != nil {
			t.Fatalf("terminal %d: %v", i, err)
		}
		open = append(open, c)
	}
	_, resp, err := websocket.Dial(ctx, wsURL(srv, "/ws/v1/agents/a/terminal"), nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("an extra terminal must be refused with 429: %v %v", resp, err)
	}
	// another agent is unaffected
	if c, _, err := websocket.Dial(ctx, wsURL(srv, "/ws/v1/agents/b/terminal"), nil); err != nil {
		t.Fatalf("the limit is per agent: %v", err)
	} else {
		c.CloseNow()
	}
	open[0].CloseNow()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, _, err := websocket.Dial(ctx, wsURL(srv, "/ws/v1/agents/a/terminal"), nil); err == nil {
			c.CloseNow()
			for _, o := range open[1:] {
				o.CloseNow()
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("a slot must be released when a terminal closes")
}

// TestClientTerminalOverTheRealUnixSocketServer exercises the real daemon
// server, the real client library and the framed protocol end to end.
func TestClientTerminalOverTheRealUnixSocketServer(t *testing.T) {
	e := newEnv(t)
	g := &fakeGuest{}
	e.rt.guest = g
	dir, _ := os.MkdirTemp("", "nmapi")
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "d.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := api.New(sock, quiet(), e.mgr, api.Deps{Guard: e.g, Audit: e.al, Approvals: e.g.Approvals, Secrets: e.sec})
	go srv.Run(ctx)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	cl := client.New(sock)
	term, err := cl.OpenTerminal(ctx, "a", 90, 25, "xterm")
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	pr, pw := io.Pipe()
	var out bytes.Buffer
	resize := make(chan [2]int, 1)
	type result struct {
		code int
		err  error
	}
	res := make(chan result, 1)
	go func() {
		code, err := term.Run(ctx, pr, &out, resize)
		res <- result{code, err}
	}()
	pw.Write([]byte("ping\n"))
	resize <- [2]int{111, 33}
	time.Sleep(300 * time.Millisecond)
	pw.Write([]byte("exit\n"))
	select {
	case r := <-res:
		if r.err != nil || r.code != 5 {
			t.Fatalf("code=%d err=%v", r.code, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the shell exited")
	}
	if !strings.Contains(out.String(), "PING") {
		t.Fatalf("output %q", out.String())
	}
	if rs, _ := g.snapshot(); len(rs) != 1 || rs[0] != [2]int{111, 33} {
		t.Fatalf("resize did not arrive: %v", rs)
	}

	// errors arrive as the daemon's message, not as a generic websocket failure
	e.rt.notRunning = true
	if _, err := cl.OpenTerminal(ctx, "a", 80, 24, ""); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("got %v", err)
	}
	// and a missing daemon is reported as such
	if _, err := client.New(filepath.Join(dir, "nope.sock")).OpenTerminal(ctx, "a", 80, 24, ""); err != client.ErrNotRunning {
		t.Fatalf("got %v", err)
	}
}
