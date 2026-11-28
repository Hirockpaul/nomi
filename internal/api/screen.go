package api

import (
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/Hirockpaul/nomi/internal/guest"
)

// MaxScreensPerAgent bounds concurrent live views the daemon allows per agent.
const MaxScreensPerAgent = 4

const screenBoundary = "nomiframe"

type screenCounter struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *screenCounter) acquire(agent string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == nil {
		c.n = map[string]int{}
	}
	if c.n[agent] >= MaxScreensPerAgent {
		return false
	}
	c.n[agent]++
	return true
}

func (c *screenCounter) release(agent string) {
	c.mu.Lock()
	c.n[agent]--
	c.mu.Unlock()
}

// screen serves a live, read-only view of the computer's display as an MJPEG
// stream (multipart/x-mixed-replace), which a browser shows in a plain <img>.
// Admin only. Like admin screenshots it is not audited: the dashboard opens it
// every time someone looks at a computer. No input travels back.
func (s *Server) screen(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	fps, err := queryInt(r, "fps", 5)
	if err == nil {
		var quality int
		if quality, err = queryInt(r, "quality", 55); err == nil {
			s.serveScreen(w, r, name, fps, quality)
			return
		}
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

func (s *Server) serveScreen(w http.ResponseWriter, r *http.Request, name string, fps, quality int) {
	if !s.screens.acquire(name) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": fmt.Sprintf("at most %d live views may be open for one agent", MaxScreensPerAgent)})
		return
	}
	defer s.screens.release(name)

	stream, err := s.agents.OpenScreen(r.Context(), name, fps, quality)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	defer stream.Close()
	// Closing the stream is what stops the capture, so make a cancelled request do it.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-r.Context().Done():
			stream.Close()
		case <-stop:
		}
	}()

	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "multipart/x-mixed-replace; boundary="+screenBoundary)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// The boundary that ends a picture is sent together with that picture (not
	// with the next one), so a viewer can show each frame as soon as it arrives
	// instead of one frame late.
	_, _ = fmt.Fprintf(w, "--%s\r\n", screenBoundary)
	_ = rc.Flush()

	for {
		typ, p, err := guest.ReadFrame(stream)
		if err != nil {
			return
		}
		if typ != guest.FrameImage {
			continue
		}
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second)) // a stalled viewer must not hold the stream
		if _, err := fmt.Fprintf(w, "Content-Type: image/jpeg\r\nContent-Length: %s\r\n\r\n", strconv.Itoa(len(p))); err != nil {
			return
		}
		if _, err := w.Write(p); err != nil {
			return
		}
		if _, err := fmt.Fprintf(w, "\r\n--%s\r\n", screenBoundary); err != nil {
			return
		}
		if rc.Flush() != nil {
			return
		}
	}
}
