package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// DefaultCDPAddr is the Chromium remote-debugging address inside the guest.
const DefaultCDPAddr = "127.0.0.1:9222"

func (s *Server) browser(w http.ResponseWriter, r *http.Request) {
	var req BrowserRequest
	if !decodeReq(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	resp, status, err := s.browserAction(ctx, req)
	if err != nil {
		writeErr(w, status, err.Error())
		return
	}
	writeJSON(w, 200, resp)
}

func (s *Server) browserAction(ctx context.Context, req BrowserRequest) (BrowserResponse, int, error) {
	var resp BrowserResponse
	switch req.Action {
	case "navigate":
		if err := validateURL(req.URL); err != nil {
			return resp, 400, err
		}
	case "click", "type":
		if req.Selector == "" {
			return resp, 400, errors.New("selector is required")
		}
	case "text":
	default:
		return resp, 400, fmt.Errorf("unknown browser action %q (navigate, text, click, type)", req.Action)
	}

	c, err := s.cdpConnect(ctx)
	if err != nil {
		return resp, 503, fmt.Errorf("browser unavailable: %w", err)
	}
	defer c.close()

	switch req.Action {
	case "navigate":
		raw, err := c.call(ctx, "Page.navigate", map[string]any{"url": req.URL})
		if err != nil {
			return resp, 502, err
		}
		var nav struct {
			ErrorText string `json:"errorText"`
		}
		_ = json.Unmarshal(raw, &nav)
		if nav.ErrorText != "" {
			return resp, 502, fmt.Errorf("navigation failed: %s", nav.ErrorText)
		}
		deadline := time.Now().Add(BrowserLoadWaitS * time.Second)
		for time.Now().Before(deadline) {
			if st, _ := c.eval(ctx, "document.readyState"); st == "complete" {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		resp.Result = "navigated"
	case "text":
		t, err := c.eval(ctx, "document.body ? document.body.innerText : ''")
		if err != nil {
			return resp, 502, err
		}
		if len(t) > MaxBrowserText {
			t = t[:MaxBrowserText] + "\n[truncated]"
		}
		resp.Result = t
	case "click":
		sel, _ := json.Marshal(req.Selector)
		r, err := c.eval(ctx, fmt.Sprintf(`(()=>{const e=document.querySelector(%s);if(!e)return 'not found';e.click();return 'clicked'})()`, sel))
		if err != nil {
			return resp, 502, err
		}
		if r == "not found" {
			return resp, 404, fmt.Errorf("no element matches %q", req.Selector)
		}
		resp.Result = r
	case "type":
		sel, _ := json.Marshal(req.Selector)
		txt, _ := json.Marshal(req.Text)
		r, err := c.eval(ctx, fmt.Sprintf(`(()=>{const e=document.querySelector(%s);if(!e)return 'not found';e.focus();e.value=%s;e.dispatchEvent(new Event('input',{bubbles:true}));e.dispatchEvent(new Event('change',{bubbles:true}));return 'typed'})()`, sel, txt))
		if err != nil {
			return resp, 502, err
		}
		if r == "not found" {
			return resp, 404, fmt.Errorf("no element matches %q", req.Selector)
		}
		resp.Result = r
	}
	resp.Title, _ = c.eval(ctx, "document.title")
	resp.URL, _ = c.eval(ctx, "location.href")
	return resp, 200, nil
}

// validateURL allows only schemes that cannot reach other local services
// unexpectedly. Network egress itself is controlled outside the guest.
func validateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return errors.New("invalid url")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "file", "data", "about":
		return nil
	}
	return fmt.Errorf("url scheme %q is not allowed (http, https, file, data, about)", u.Scheme)
}

// cdpClient talks only to the loopback DevTools endpoint: no proxies, and a
// short dial timeout so a dead browser fails fast.
var cdpClient = &http.Client{
	Timeout: 20 * time.Second,
	Transport: &http.Transport{
		Proxy:       nil,
		DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
	},
}

// cdp is a minimal DevTools-protocol client for one page target.
type cdp struct {
	conn *websocket.Conn
	id   int
}

func (s *Server) cdpConnect(ctx context.Context) (*cdp, error) {
	base := "http://" + s.cdpAddr
	wsURL, err := s.pageTarget(ctx, base)
	if err != nil {
		return nil, err
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: cdpClient})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(8 << 20)
	return &cdp{conn: conn}, nil
}

func (c *cdp) close() { _ = c.conn.CloseNow() }

func (s *Server) pageTarget(ctx context.Context, base string) (string, error) {
	get := func(method, path string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, base+path, nil)
		if err != nil {
			return nil, err
		}
		resp, err := cdpClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	}
	type target struct {
		Type string `json:"type"`
		WS   string `json:"webSocketDebuggerUrl"`
	}
	b, err := get(http.MethodGet, "/json/list")
	if err != nil {
		return "", err
	}
	var ts []target
	if err := json.Unmarshal(b, &ts); err != nil {
		return "", err
	}
	for _, t := range ts {
		if t.Type == "page" && t.WS != "" {
			return t.WS, nil
		}
	}
	b, err = get(http.MethodPut, "/json/new?about:blank")
	if err != nil {
		return "", err
	}
	var t target
	if err := json.Unmarshal(b, &t); err != nil || t.WS == "" {
		return "", errors.New("no browser page available")
	}
	return t.WS, nil
}

func (c *cdp) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.id++
	id := c.id
	msg, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err := c.conn.Write(ctx, websocket.MessageText, msg); err != nil {
		return nil, err
	}
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			return nil, err
		}
		var r struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &r) != nil || r.ID != id {
			continue // event or unrelated reply
		}
		if r.Error != nil {
			return nil, fmt.Errorf("browser error: %s", r.Error.Message)
		}
		return r.Result, nil
	}
}

// eval runs a JS expression and returns its string value.
func (c *cdp) eval(ctx context.Context, expr string) (string, error) {
	raw, err := c.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
	if err != nil {
		return "", err
	}
	var r struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", err
	}
	if r.ExceptionDetails != nil {
		return "", fmt.Errorf("script error: %s", r.ExceptionDetails.Text)
	}
	if s, ok := r.Result.Value.(string); ok {
		return s, nil
	}
	return fmt.Sprint(r.Result.Value), nil
}
