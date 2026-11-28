package api_test

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/api"
	"github.com/Hirockpaul/nomi/internal/audit"
)

func jpegLike(tag byte, n int) []byte {
	b := bytes.Repeat([]byte{tag}, n)
	copy(b, []byte{0xff, 0xd8})
	return b
}

func TestScreenStreamsPicturesAsMultipartJPEG(t *testing.T) {
	e := newEnv(t)
	big := jpegLike('B', 300<<10) // well over the 64 KiB terminal frame limit
	e.rt.guest = &fakeGuest{screen: [][]byte{jpegLike('A', 1000), big, jpegLike('C', 10)}}
	srv := httptest.NewServer(e.h)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/agents/a/screen?fps=7&quality=40")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	mt, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/x-mixed-replace" || params["boundary"] == "" {
		t.Fatalf("content type %q: %v", resp.Header.Get("Content-Type"), err)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("pictures must not be cached")
	}
	mr := multipart.NewReader(resp.Body, params["boundary"])
	for i, want := range [][]byte{jpegLike('A', 1000), big, jpegLike('C', 10)} {
		part, err := mr.NextPart()
		if err != nil {
			t.Fatalf("part %d: %v", i, err)
		}
		if part.Header.Get("Content-Type") != "image/jpeg" {
			t.Fatalf("part %d type %q", i, part.Header.Get("Content-Type"))
		}
		got, _ := io.ReadAll(part)
		if !bytes.Equal(got, want) {
			t.Fatalf("part %d differs (%d bytes, want %d)", i, len(got), len(want))
		}
	}
	if q := e.rt.lastStreamQuery(); q.Get("fps") != "7" || q.Get("quality") != "40" {
		t.Fatalf("parameters must reach the guest: %v", q)
	}
}

func TestScreenIsAdminOnlyValidatedAndLimited(t *testing.T) {
	e := newEnv(t)
	e.rt.guest = &fakeGuest{screen: [][]byte{jpegLike('A', 100)}}
	srv := httptest.NewServer(e.h)
	defer srv.Close()

	get := func(path string, hdr http.Header) int {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		for k, v := range hdr {
			req.Header[k] = v
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := get("/api/v1/agents/a/screen", http.Header{api.ActorHeader: {"agent"}}); c != 403 {
		t.Fatalf("an agent must not get the live view: %d", c)
	}
	for _, q := range []string{"fps=0", "fps=11", "fps=x", "quality=5", "quality=95", "quality=x"} {
		if c := get("/api/v1/agents/a/screen?"+q, nil); c != 400 {
			t.Errorf("%s: want 400 got %d", q, c)
		}
	}
	e.rt.notRunning = true
	if c := get("/api/v1/agents/a/screen", nil); c != 409 {
		t.Fatalf("a stopped computer is a clean 409: %d", c)
	}
	e.rt.notRunning = false
	if c := get("/api/v1/agents/BAD_NAME/screen", nil); c != 400 {
		t.Fatalf("invalid agent name: %d", c)
	}

	// per-agent limit, released when a viewer goes away
	var open []*http.Response
	for i := 0; i < api.MaxScreensPerAgent; i++ {
		r, err := http.Get(srv.URL + "/api/v1/agents/a/screen")
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("view %d: %v %v", i, r, err)
		}
		open = append(open, r)
	}
	if c := get("/api/v1/agents/a/screen", nil); c != http.StatusTooManyRequests {
		t.Fatalf("an extra view must be refused with 429: %d", c)
	}
	if c := get("/api/v1/agents/b/screen", nil); c != 200 {
		t.Fatalf("the limit is per agent: %d", c)
	}
	open[0].Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if get("/api/v1/agents/a/screen", nil) == 200 {
			for _, o := range open[1:] {
				o.Body.Close()
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("a slot must be released when a viewer disconnects")
}

func TestScreenViewerDisconnectHangsUpTheGuestAndIsNotAudited(t *testing.T) {
	e := newEnv(t)
	g := &fakeGuest{screen: [][]byte{jpegLike('A', 100)}}
	e.rt.guest = g
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/agents/a/screen")
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	_, _ = resp.Body.Read(buf)
	resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, closed := g.snapshot(); closed == 1 {
			evs, _ := audit.Read(e.path, "", 0)
			for _, ev := range evs {
				if strings.Contains(ev.Action, "screen") {
					t.Fatalf("live view opens are not audited (like admin screenshots): %+v", ev)
				}
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the guest stream (and so the capture loop) must stop when the viewer leaves")
}
