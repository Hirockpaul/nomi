package guest

import (
	"bytes"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestImageFramesMayBeLargerThanTerminalFrames(t *testing.T) {
	var buf bytes.Buffer
	img := bytes.Repeat([]byte{7}, 300<<10)
	if err := WriteFrame(&buf, FrameImage, img); err != nil {
		t.Fatalf("a picture frame must be allowed: %v", err)
	}
	typ, p, err := ReadFrame(&buf)
	if err != nil || typ != FrameImage || !bytes.Equal(p, img) {
		t.Fatalf("round trip: %v %v", typ, err)
	}
	if err := WriteFrame(io.Discard, FrameImage, make([]byte, MaxImagePayload+1)); err == nil {
		t.Fatal("an oversize picture must be refused when writing")
	}
	if err := WriteFrame(io.Discard, FrameData, make([]byte, MaxFramePayload+1)); err == nil {
		t.Fatal("the larger limit must apply to pictures only")
	}
	// a hostile peer announcing a huge picture must not make us allocate it
	if _, _, err := ReadFrame(bytes.NewReader([]byte{FrameImage, 0xff, 0xff, 0xff, 0xff})); err == nil {
		t.Fatal("oversize picture must be refused when reading")
	}
	if _, _, err := ReadFrame(bytes.NewReader([]byte{FrameData, 0, 0x10, 0, 0})); err == nil {
		t.Fatal("a 1 MiB terminal frame must still be refused")
	}
}

// fakeScreen makes the guest "capture" by printing the current content of a file.
func fakeScreen(t *testing.T, s *Server) (set func(string), captures *int32) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "screen")
	os.WriteFile(f, []byte("\xff\xd8first"), 0o600)
	var n int32
	s.frameCmd = func(q int) []string {
		atomic.AddInt32(&n, 1)
		return []string{"cat", f}
	}
	return func(v string) { os.WriteFile(f, []byte(v), 0o600) }, &n
}

func openScreen(t *testing.T, sock string, q url.Values) (io.ReadWriteCloser, error) {
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	rw, err := OpenStream(c, "screen", q)
	if err != nil {
		c.Close()
		return nil, err
	}
	t.Cleanup(func() { rw.Close() })
	return rw, nil
}

// pictures reads a stream in one goroutine for its whole life, so a read that
// times out never swallows a later picture.
func pictures(t *testing.T, rw io.Reader) <-chan []byte {
	ch := make(chan []byte, 64)
	go func() {
		defer close(ch)
		for {
			typ, p, err := ReadFrame(rw)
			if err != nil {
				return
			}
			if typ != FrameImage {
				t.Errorf("unexpected frame type %d", typ)
				return
			}
			ch <- p
		}
	}()
	return ch
}

func readImage(ch <-chan []byte, within time.Duration) ([]byte, bool) {
	select {
	case p, ok := <-ch:
		return p, ok
	case <-time.After(within):
		return nil, false
	}
}

func TestScreenStreamSendsChangesSkipsDuplicatesAndStopsWhenViewerLeaves(t *testing.T) {
	s, sock := startGuest(t)
	set, captures := fakeScreen(t, s)
	rw, err := openScreen(t, sock, url.Values{"fps": {"10"}, "quality": {"30"}})
	if err != nil {
		t.Fatal(err)
	}
	ch := pictures(t, rw)
	if p, ok := readImage(ch, 3*time.Second); !ok || string(p) != "\xff\xd8first" {
		t.Fatalf("first picture: %q %v", p, ok)
	}
	// nothing changed: the same picture is not sent again (a keepalive comes only after seconds)
	if p, ok := readImage(ch, 600*time.Millisecond); ok {
		t.Fatalf("an unchanged screen must not be resent, got %q", p)
	}
	// ...and the capture goes on, so a change shows up quickly
	set("\xff\xd8second")
	deadline := time.Now().Add(3 * time.Second)
	for {
		p, ok := readImage(ch, 3*time.Second)
		if !ok {
			t.Fatal("the changed picture never arrived")
		}
		if string(p) == "\xff\xd8second" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
	rw.Close()
	deadline = time.Now().Add(3 * time.Second)
	for atomic.LoadInt32(&s.screenCount) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the stream slot must be released when the viewer leaves")
		}
		time.Sleep(20 * time.Millisecond)
	}
	before := atomic.LoadInt32(captures)
	time.Sleep(400 * time.Millisecond)
	if after := atomic.LoadInt32(captures); after != before {
		t.Fatalf("capturing must stop when the viewer leaves (%d -> %d)", before, after)
	}
}

func TestScreenStreamKeepaliveResendsAnUnchangedPicture(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the keepalive interval")
	}
	s, sock := startGuest(t)
	fakeScreen(t, s)
	rw, err := openScreen(t, sock, url.Values{"fps": {"10"}})
	if err != nil {
		t.Fatal(err)
	}
	ch := pictures(t, rw)
	readImage(ch, 3*time.Second)
	if _, ok := readImage(ch, screenKeepalive+2*time.Second); !ok {
		t.Fatal("a still screen must still produce a picture every few seconds")
	}
}

func TestScreenStreamRefusesBadRequestsBeforeUpgrading(t *testing.T) {
	s, sock := startGuest(t)
	fakeScreen(t, s)
	for _, q := range []string{"fps=0", "fps=11", "fps=abc", "quality=9", "quality=91", "quality=-1"} {
		v, _ := url.ParseQuery(q)
		_, err := openScreen(t, sock, v)
		se, ok := err.(*StreamError)
		if !ok || se.Status != 400 {
			t.Errorf("%s: want a 400 refusal, got %v", q, err)
		}
	}
	// no display: a plain error, not a stream that dies at once
	s.frameCmd = func(int) []string { return []string{"sh", "-c", "echo no display >&2; exit 1"} }
	_, err := openScreen(t, sock, nil)
	if se, ok := err.(*StreamError); !ok || se.Status != 503 || !strings.Contains(se.Msg, "no display") {
		t.Fatalf("capture failure must be a clear 503: %v", err)
	}
	s.frameCmd = func(int) []string { return []string{"true"} } // an empty picture is unusable too
	if _, err := openScreen(t, sock, nil); err == nil {
		t.Fatal("an empty picture must be refused")
	}
}

func TestScreenStreamLimit(t *testing.T) {
	s, sock := startGuest(t)
	fakeScreen(t, s)
	var open []io.ReadWriteCloser
	for i := 0; i < MaxScreenStreams; i++ {
		rw, err := openScreen(t, sock, nil)
		if err != nil {
			t.Fatalf("stream %d: %v", i, err)
		}
		open = append(open, rw)
	}
	_, err := openScreen(t, sock, nil)
	if se, ok := err.(*StreamError); !ok || se.Status != 429 {
		t.Fatalf("an extra stream must be refused with 429: %v", err)
	}
	open[0].Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if rw, err := openScreen(t, sock, nil); err == nil {
			rw.Close()
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("a slot must be released")
}
