package guest

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestReadNULHandlesLongMessagesAndLimit(t *testing.T) {
	long := strings.Repeat("x", 200<<10) // larger than the reader's buffer
	got, err := readNUL(bufio.NewReaderSize(strings.NewReader(long+"\x00rest\x00"), 4096), 1<<20)
	if err != nil || string(got) != long {
		t.Fatalf("long message: len=%d err=%v", len(got), err)
	}
	if _, err := readNUL(bufio.NewReaderSize(strings.NewReader(long+"\x00"), 4096), 1<<10); err == nil {
		t.Fatal("a message over the limit must be refused")
	}
}

func TestCallSkipsEventsAndStaleRepliesAndStopsWhenBrowserExits(t *testing.T) {
	toR, toW := io.Pipe()
	fromR, fromW := io.Pipe()
	p := newCDPPipe(fromR, toW)
	defer p.close()
	go func() {
		br := bufio.NewReader(toR)
		br.ReadBytes(0)                                                              // command id 1
		fromW.Write([]byte(`{"method":"Page.loadEventFired","params":{}}` + "\x00")) // event
		fromW.Write([]byte(`{"id":99,"result":{}}` + "\x00"))                        // stale reply
		fromW.Write([]byte(`{"id":1,"result":{"ok":true}}` + "\x00"))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := p.call(ctx, "", "X.y", map[string]any{})
	if err != nil || !strings.Contains(string(raw), "ok") {
		t.Fatalf("call: %s %v", raw, err)
	}
	// the browser goes away while a command is waiting
	go func() { time.Sleep(50 * time.Millisecond); fromW.Close() }()
	if _, err := p.call(ctx, "", "X.y", map[string]any{}); err == nil {
		t.Fatal("a call must fail when the browser exits")
	}
	if !p.closed() {
		t.Fatal("the connection must be closed after the browser exits")
	}
}

func TestDetachBrowserMakesActionsFailFast(t *testing.T) {
	s := newTestServer(t)
	fakeCDP(t, s, func(string) any { return "x" })
	s.DetachBrowser()
	rec := post(t, s, "/v1/browser", BrowserRequest{Action: "text"})
	if rec.Code != 503 {
		t.Fatalf("want 503, got %d", rec.Code)
	}
}
