package guest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// maxCDPMessage bounds one DevTools message (a page's text can be large).
const maxCDPMessage = 8 << 20

// cdpPipe is a DevTools connection over the pipe Chromium opens with
// --remote-debugging-pipe: JSON messages, each ended by a NUL byte. There is no
// TCP port, so nothing has to be listening for a process to reach the browser.
type cdpPipe struct {
	w       io.WriteCloser
	r       io.Closer
	replies chan json.RawMessage
	done    chan struct{}
	once    sync.Once
	wmu     sync.Mutex
	nextID  int
}

func newCDPPipe(r io.ReadCloser, w io.WriteCloser) *cdpPipe {
	p := &cdpPipe{w: w, r: r, replies: make(chan json.RawMessage, 64), done: make(chan struct{})}
	go p.readLoop(r)
	return p
}

func (p *cdpPipe) readLoop(r io.Reader) {
	defer p.close()
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		msg, err := readNUL(br, maxCDPMessage)
		if err != nil {
			return
		}
		var head struct {
			ID *int `json:"id"`
		}
		if json.Unmarshal(msg, &head) != nil || head.ID == nil {
			continue // an event: nothing here listens for them
		}
		select {
		case p.replies <- msg:
		case <-p.done:
			return
		}
	}
}

func readNUL(br *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice(0)
		buf = append(buf, chunk...)
		if len(buf) > limit {
			return nil, errors.New("devtools message too large")
		}
		if err == nil {
			return buf[:len(buf)-1], nil
		}
		if err != bufio.ErrBufferFull {
			return nil, err
		}
	}
}

func (p *cdpPipe) close() {
	p.once.Do(func() {
		close(p.done)
		_ = p.w.Close()
		_ = p.r.Close()
	})
}

func (p *cdpPipe) closed() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// call sends one command (to the browser, or to a session when sessionID is set)
// and waits for its reply. Callers are serialized by the browser link.
func (p *cdpPipe) call(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	p.nextID++
	id := p.nextID
	req := map[string]any{"id": id, "method": method, "params": params}
	if sessionID != "" {
		req["sessionId"] = sessionID
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	p.wmu.Lock()
	_, err = p.w.Write(append(b, 0))
	p.wmu.Unlock()
	if err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.done:
			return nil, errors.New("browser connection closed")
		case data := <-p.replies:
			var r struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(data, &r) != nil || r.ID != id {
				continue // a late reply to an earlier, timed-out command
			}
			if r.Error != nil {
				return nil, fmt.Errorf("browser error: %s", r.Error.Message)
			}
			return r.Result, nil
		}
	}
}

// cdp is a DevTools session attached to one page.
type cdp struct {
	p       *cdpPipe
	session string
}

func (c *cdp) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return c.p.call(ctx, c.session, method, params)
}

// AttachBrowser gives the server the pipe of a freshly started Chromium
// (r: what the browser writes, w: what it reads). The supervisor calls it on
// every start; DetachBrowser when the browser exits.
func (s *Server) AttachBrowser(r io.ReadCloser, w io.WriteCloser) {
	s.browserMu.Lock()
	old := s.pipe
	s.pipe = newCDPPipe(r, w)
	s.browserMu.Unlock()
	if old != nil {
		old.close()
	}
}

// DetachBrowser drops the current browser connection.
func (s *Server) DetachBrowser() {
	s.browserMu.Lock()
	old := s.pipe
	s.pipe = nil
	s.browserMu.Unlock()
	if old != nil {
		old.close()
	}
}

// cdpConnect attaches to the first page (creating one if none exists). One
// browser action runs at a time; release detaches and lets the next one in.
func (s *Server) cdpConnect(ctx context.Context) (*cdp, func(), error) {
	select {
	case s.actionSem <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	free := func() { <-s.actionSem }
	s.browserMu.Lock()
	p := s.pipe
	s.browserMu.Unlock()
	if p == nil || p.closed() {
		free()
		return nil, nil, errors.New("the browser is not running")
	}
	target, err := pageTarget(ctx, p)
	if err != nil {
		free()
		return nil, nil, err
	}
	raw, err := p.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true})
	if err != nil {
		free()
		return nil, nil, err
	}
	var at struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(raw, &at) != nil || at.SessionID == "" {
		free()
		return nil, nil, errors.New("could not attach to the browser page")
	}
	c := &cdp{p: p, session: at.SessionID}
	return c, func() {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = p.call(dctx, "", "Target.detachFromTarget", map[string]any{"sessionId": at.SessionID})
		free()
	}, nil
}

func pageTarget(ctx context.Context, p *cdpPipe) (string, error) {
	raw, err := p.call(ctx, "", "Target.getTargets", map[string]any{})
	if err != nil {
		return "", err
	}
	var ts struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfos"`
	}
	if err := json.Unmarshal(raw, &ts); err != nil {
		return "", err
	}
	for _, t := range ts.TargetInfos {
		if t.Type == "page" {
			return t.TargetID, nil
		}
	}
	raw, err = p.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"})
	if err != nil {
		return "", err
	}
	var nt struct {
		TargetID string `json:"targetId"`
	}
	if json.Unmarshal(raw, &nt) != nil || nt.TargetID == "" {
		return "", errors.New("no browser page available")
	}
	return nt.TargetID, nil
}
