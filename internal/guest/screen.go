package guest

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"sync/atomic"
	"time"
)

// MaxScreenStreams bounds concurrent live screen streams per computer.
const MaxScreenStreams = 4

// MaxScreenFPS is the highest frame rate a screen stream may ask for.
const MaxScreenFPS = 10

const (
	defaultScreenFPS     = 5
	defaultScreenQuality = 55
	// A picture identical to the previous one is not resent, but one is sent at
	// least this often so a viewer can tell the stream is alive.
	screenKeepalive = 3 * time.Second
	// A stream ends after this many captures in a row fail (display gone).
	maxScreenFailures = 10
)

// captureJPEG takes one picture of the whole display.
func (s *Server) captureJPEG(ctx context.Context, quality int) ([]byte, error) {
	argv := s.frameCmd(quality)
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, argv[0], argv[1:]...)
	cmd.Env = s.env()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, bytes.TrimSpace(errb.Bytes()))
	}
	if out.Len() == 0 || out.Len() > MaxImagePayload {
		return nil, fmt.Errorf("screen picture has an unusable size (%d bytes)", out.Len())
	}
	return out.Bytes(), nil
}

// screen streams live pictures of the display (read-only: the caller can only
// send nothing meaningful back, and anything it sends is ignored). It uses the
// framed stream protocol with FrameImage frames, one JPEG each. Everything that
// can fail is checked before the upgrade, so errors are ordinary HTTP replies.
func (s *Server) screen(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") != StreamUpgrade {
		writeErr(w, http.StatusBadRequest, "this endpoint requires Upgrade: "+StreamUpgrade)
		return
	}
	q := r.URL.Query()
	fps, err := parseDim(q.Get("fps"), defaultScreenFPS, MaxScreenFPS)
	if err != nil {
		writeErr(w, 400, "fps "+err.Error())
		return
	}
	quality, err := parseDim(q.Get("quality"), defaultScreenQuality, 90)
	if err != nil || quality < 10 {
		writeErr(w, 400, "quality must be between 10 and 90")
		return
	}
	if n := atomic.AddInt32(&s.screenCount, 1); n > MaxScreenStreams {
		atomic.AddInt32(&s.screenCount, -1)
		writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("at most %d screen streams may be open at once", MaxScreenStreams))
		return
	}
	defer atomic.AddInt32(&s.screenCount, -1)

	first, err := s.captureJPEG(r.Context(), int(quality))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "cannot capture the screen: "+err.Error())
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeErr(w, 500, "connection cannot be upgraded")
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + StreamUpgrade + "\r\n\r\n"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { // the viewer going away ends the stream
		defer cancel()
		for {
			if _, _, err := ReadFrame(brw); err != nil {
				return
			}
		}
	}()

	send := func(p []byte) bool {
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return WriteFrame(conn, FrameImage, p) == nil
	}
	if !send(first) {
		return
	}
	last, lastSent, failures := first, time.Now(), 0
	tick := time.NewTicker(time.Second / time.Duration(fps))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		img, err := s.captureJPEG(ctx, int(quality))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if failures++; failures >= maxScreenFailures {
				return
			}
			continue
		}
		failures = 0
		if bytes.Equal(img, last) && time.Since(lastSent) < screenKeepalive {
			continue
		}
		if !send(img) {
			return
		}
		last, lastSent = img, time.Now()
	}
}
