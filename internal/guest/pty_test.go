package guest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFrameRoundTripAndLimits(t *testing.T) {
	var buf bytes.Buffer
	WriteFrame(&buf, FrameData, []byte("hello"))
	WriteFrame(&buf, FrameResize, ResizePayload(120, 40))
	WriteFrame(&buf, FrameExit, ExitPayload(-3))
	typ, p, err := ReadFrame(&buf)
	if err != nil || typ != FrameData || string(p) != "hello" {
		t.Fatalf("%v %v %q", typ, err, p)
	}
	typ, p, _ = ReadFrame(&buf)
	if c, r, err := ParseResize(p); typ != FrameResize || err != nil || c != 120 || r != 40 {
		t.Fatalf("resize %d %d %v", c, r, err)
	}
	typ, p, _ = ReadFrame(&buf)
	if code, err := ParseExit(p); typ != FrameExit || err != nil || code != -3 {
		t.Fatalf("exit %d %v", code, err)
	}
	if _, _, err := ReadFrame(&buf); err != io.EOF {
		t.Fatalf("clean end must be io.EOF, got %v", err)
	}
	if err := WriteFrame(io.Discard, FrameData, make([]byte, MaxFramePayload+1)); err == nil {
		t.Fatal("oversize frame must be refused when writing")
	}
	// a hostile peer announcing a huge frame must not make us allocate it
	if _, _, err := ReadFrame(bytes.NewReader([]byte{0, 0xff, 0xff, 0xff, 0xff})); err == nil {
		t.Fatal("oversize frame must be refused when reading")
	}
	if _, _, err := ReadFrame(bytes.NewReader([]byte{0, 0, 0, 0, 5, 'a', 'b'})); err != io.ErrUnexpectedEOF {
		t.Fatalf("truncated frame: %v", err)
	}
	if _, _, err := ParseResize([]byte{1, 2, 3}); err == nil {
		t.Fatal("bad resize")
	}
	if _, err := ParseExit(nil); err == nil {
		t.Fatal("bad exit")
	}
}

// startGuest serves a real guest agent on a unix socket (hijacking needs a real connection).
func startGuest(t *testing.T) (*Server, string) {
	t.Helper()
	dir, _ := os.MkdirTemp("", "nmpty")
	t.Cleanup(func() { os.RemoveAll(dir) })
	work := filepath.Join(dir, "ws")
	os.MkdirAll(work, 0o755)
	s := NewServer(slog.New(slog.NewTextHandler(io.Discard, nil)), work, ":99")
	s.ExtraEnv = []string{"NOMI_TEST_ENV=from-guest-env"}
	sock := filepath.Join(dir, "g.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Serve(ctx, sock)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return s, sock
}

type term struct {
	t    *testing.T
	rw   io.ReadWriteCloser
	out  chan []byte
	exit chan int32
}

func openTerm(t *testing.T, sock string, q url.Values) *term {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	rw, err := OpenStream(c, "pty", q)
	if err != nil {
		c.Close()
		t.Fatal(err)
	}
	tm := &term{t: t, rw: rw, out: make(chan []byte, 256), exit: make(chan int32, 1)}
	t.Cleanup(func() { rw.Close() })
	go func() {
		for {
			typ, p, err := ReadFrame(rw)
			if err != nil {
				close(tm.out)
				return
			}
			switch typ {
			case FrameData:
				tm.out <- p
			case FrameExit:
				code, _ := ParseExit(p)
				tm.exit <- code
			}
		}
	}()
	return tm
}

func (tm *term) send(s string) { WriteFrame(tm.rw, FrameData, []byte(s)) }

// expect reads output until it contains want.
func (tm *term) expect(want string) string {
	tm.t.Helper()
	var got strings.Builder
	deadline := time.After(10 * time.Second)
	for {
		select {
		case p, ok := <-tm.out:
			if !ok {
				tm.t.Fatalf("stream closed while waiting for %q; got %q", want, got.String())
			}
			got.Write(p)
			if strings.Contains(got.String(), want) {
				return got.String()
			}
		case <-deadline:
			tm.t.Fatalf("timed out waiting for %q; got %q", want, got.String())
		}
	}
}

func TestPTYBehavesLikeARealTerminal(t *testing.T) {
	s, sock := startGuest(t)
	tm := openTerm(t, sock, url.Values{"term": {"vt100"}, "cols": {"90"}, "rows": {"20"}})

	tm.send("echo math-$((6*7))\n")
	tm.expect("math-42")
	tm.send("[ -t 0 ] && [ -t 1 ] && echo is-a-tty-$?\n")
	tm.expect("is-a-tty-0")
	tm.send("echo term=$TERM env=$NOMI_TEST_ENV\n")
	tm.expect("term=vt100 env=from-guest-env")
	tm.send("pwd\n")
	tm.expect(s.Workdir)
	tm.send("stty size\n")
	tm.expect("20 90")

	WriteFrame(tm.rw, FrameResize, ResizePayload(132, 43)) // the user resized their window
	time.Sleep(100 * time.Millisecond)
	tm.send("stty size\n")
	tm.expect("43 132")

	tm.send("exit 3\n")
	select {
	case code := <-tm.exit:
		if code != 3 {
			t.Fatalf("exit code %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no exit frame")
	}
}

func TestPTYExitCodeForSignalsAndSuccess(t *testing.T) {
	_, sock := startGuest(t)
	tm := openTerm(t, sock, nil)
	tm.send("exit\n")
	if code := <-tm.exit; code != 0 {
		t.Fatalf("plain exit: %d", code)
	}
	tm = openTerm(t, sock, nil)
	tm.send("kill -9 $$\n")
	select {
	case code := <-tm.exit:
		if code != 137 {
			t.Fatalf("killed by SIGKILL should report 128+9, got %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no exit frame")
	}
}

// alive reports whether pid is a running process (a zombie counts as gone).
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil && strings.Contains(string(b), ") Z ") {
		return false
	}
	return true
}

var pidRe = regexp.MustCompile(`(\w+)pid=(\d+)`)

// pids collects "<label>pid=<n>" markers from terminal output. Digits are required,
// so the terminal's echo of the typed command (which contains a literal $$ or $!) never matches.
func (tm *term) pids(labels ...string) map[string]int {
	tm.t.Helper()
	got := map[string]int{}
	var all strings.Builder
	deadline := time.After(10 * time.Second)
	for len(got) < len(labels) {
		select {
		case p, ok := <-tm.out:
			if !ok {
				tm.t.Fatalf("stream closed; output so far %q", all.String())
			}
			all.Write(p)
			for _, m := range pidRe.FindAllStringSubmatch(all.String(), -1) {
				n, _ := strconv.Atoi(m[2])
				got[m[1]] = n
			}
		case <-deadline:
			tm.t.Fatalf("timed out waiting for %v; output so far %q", labels, all.String())
		}
	}
	return got
}

func TestDisconnectHangsUpTheShellItsForegroundAndBackgroundJobs(t *testing.T) {
	_, sock := startGuest(t)
	tm := openTerm(t, sock, nil)
	// a background job, then a foreground job that replaces itself with sleep (same pid)
	tm.send("sleep 4001 & echo bgpid=$!\n")
	tm.send("echo shellpid=$$\n")
	tm.send("bash -c 'echo fgpid=$$; exec sleep 4002'\n")
	pids := tm.pids("bg", "shell", "fg")
	for name, pid := range pids {
		if !alive(pid) {
			t.Fatalf("test setup: %s (pid %d) is not running", name, pid)
		}
	}
	t.Cleanup(func() { // never leave sleepers behind, by pid only
		for _, pid := range pids {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	tm.rw.Close() // the user's connection drops

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if !alive(pids["shell"]) && !alive(pids["fg"]) && !alive(pids["bg"]) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("after disconnect still running: shell=%v foreground=%v background=%v",
		alive(pids["shell"]), alive(pids["fg"]), alive(pids["bg"]))
}

func TestPTYRequestValidationAndLimits(t *testing.T) {
	s, sock := startGuest(t)
	try := func(q url.Values, upgrade bool) (int, string) {
		c, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if upgrade {
			_, err := OpenStream(c, "pty", q)
			if se, ok := err.(*StreamError); ok {
				return se.Status, se.Msg
			}
			return 101, ""
		}
		resp, err := http.Post("http://guest/v1/pty", "", nil)
		_ = resp
		return 0, err.Error()
	}
	for name, q := range map[string]url.Values{
		"bad term":      {"term": {"x; rm -rf /"}},
		"term spaces":   {"term": {"a b"}},
		"zero cols":     {"cols": {"0"}},
		"huge rows":     {"rows": {"100000"}},
		"non-numeric":   {"cols": {"wide"}},
		"term too long": {"term": {strings.Repeat("a", 40)}},
	} {
		if code, msg := try(q, true); code != 400 {
			t.Errorf("%s: want 400 got %d (%s)", name, code, msg)
		}
	}
	// a plain POST without the upgrade is refused
	c, _ := net.Dial("unix", sock)
	fm := "POST /v1/pty HTTP/1.1\r\nHost: guest\r\nContent-Length: 0\r\n\r\n"
	c.Write([]byte(fm))
	line, _ := io.ReadAll(io.LimitReader(c, 64))
	c.Close()
	if !strings.Contains(string(line), "400") {
		t.Fatalf("a request without Upgrade must be 400, got %q", line)
	}
	// concurrency limit
	var open []*term
	for i := 0; i < MaxPTYSessions; i++ {
		open = append(open, openTerm(t, sock, nil))
	}
	if code, _ := try(nil, true); code != http.StatusTooManyRequests {
		t.Fatalf("session %d must be refused with 429, got %d", MaxPTYSessions+1, code)
	}
	open[0].rw.Close() // freeing one makes room again
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if code, _ := try(nil, true); code == 101 {
			_ = s
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("a slot was not released after a session closed")
}
