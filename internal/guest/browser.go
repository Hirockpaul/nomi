package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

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

	c, release, err := s.cdpConnect(ctx)
	if err != nil {
		return resp, 503, fmt.Errorf("browser unavailable: %w", err)
	}
	defer release()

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
