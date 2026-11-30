package guest

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeCDP plays Chromium on the other end of the DevTools pipe: it answers
// Target.* and, for the attached session, Runtime.evaluate and Page.navigate
// from a script. It returns what the page methods saw.
func fakeCDP(t *testing.T, s *Server, eval func(expr string) any) (methods *[]string) {
	methods = &[]string{}
	toBrowserR, toBrowserW := io.Pipe()     // guest writes, "chromium" reads
	fromBrowserR, fromBrowserW := io.Pipe() // "chromium" writes, guest reads
	s.AttachBrowser(fromBrowserR, toBrowserW)
	t.Cleanup(s.DetachBrowser)
	go func() {
		br := bufio.NewReader(toBrowserR)
		for {
			msg, err := br.ReadBytes(0)
			if err != nil {
				return
			}
			var req struct {
				ID        int            `json:"id"`
				Method    string         `json:"method"`
				Params    map[string]any `json:"params"`
				SessionID string         `json:"sessionId"`
			}
			json.Unmarshal(msg[:len(msg)-1], &req)
			var result any = map[string]any{}
			switch req.Method {
			case "Target.getTargets":
				result = map[string]any{"targetInfos": []map[string]string{{"targetId": "T1", "type": "page"}}}
			case "Target.attachToTarget":
				result = map[string]any{"sessionId": "S1"}
			case "Runtime.evaluate":
				if req.SessionID != "S1" {
					result = nil
				} else {
					expr, _ := req.Params["expression"].(string)
					result = map[string]any{"result": map[string]any{"value": eval(expr)}}
				}
			}
			if req.SessionID != "" || strings.HasPrefix(req.Method, "Page.") {
				*methods = append(*methods, req.Method)
			}
			b, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
			fromBrowserW.Write(append(b, 0))
		}
	}()
	return methods
}

func TestBrowserActionsAgainstFakeCDP(t *testing.T) {
	var exprs []string
	s := newTestServer(t)
	methods := fakeCDP(t, s, func(expr string) any {
		exprs = append(exprs, expr)
		switch {
		case expr == "document.readyState":
			return "complete"
		case expr == "document.title":
			return "Demo"
		case expr == "location.href":
			return "https://x.test/"
		case strings.Contains(expr, "innerText"):
			return "visible text"
		case strings.Contains(expr, "querySelector(\"#missing\")"):
			return "not found"
		case strings.Contains(expr, ".click()"):
			return "clicked"
		}
		return "typed"
	})

	call := func(req BrowserRequest) (*httptest.ResponseRecorder, BrowserResponse) {
		rec := post(t, s, "/v1/browser", req)
		var r BrowserResponse
		json.Unmarshal(rec.Body.Bytes(), &r)
		return rec, r
	}
	if rec, r := call(BrowserRequest{Action: "navigate", URL: "https://x.test/"}); rec.Code != 200 || r.Result != "navigated" || r.Title != "Demo" || r.URL != "https://x.test/" {
		t.Fatalf("navigate: %d %+v", rec.Code, r)
	}
	if !contains(*methods, "Page.navigate") {
		t.Fatalf("methods: %v", *methods)
	}
	if _, r := call(BrowserRequest{Action: "text"}); r.Result != "visible text" {
		t.Fatalf("text: %+v", r)
	}
	if _, r := call(BrowserRequest{Action: "click", Selector: "#go"}); r.Result != "clicked" {
		t.Fatalf("click: %+v", r)
	}
	if rec, _ := call(BrowserRequest{Action: "click", Selector: "#missing"}); rec.Code != 404 {
		t.Fatalf("missing element: %d", rec.Code)
	}
	// Selector and text are JSON-encoded into the script, so quotes cannot break out.
	evil := `"]);alert(1);//`
	call(BrowserRequest{Action: "type", Selector: evil, Text: evil})
	last := exprs[len(exprs)-3] // type script precedes title/href lookups
	if !strings.Contains(last, `querySelector("\"]);alert(1);//")`) {
		t.Fatalf("selector not safely encoded: %s", last)
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func TestBrowserValidation(t *testing.T) {
	s := newTestServer(t)
	for name, req := range map[string]BrowserRequest{
		"bad scheme": {Action: "navigate", URL: "javascript:alert(1)"},
		"ftp":        {Action: "navigate", URL: "ftp://x/"},
		"no url":     {Action: "navigate"},
		"no sel":     {Action: "click"},
		"bad action": {Action: "eval"},
	} {
		if rec := post(t, s, "/v1/browser", req); rec.Code != 400 {
			t.Errorf("%s: want 400 got %d", name, rec.Code)
		}
	}
	if rec := post(t, s, "/v1/browser", BrowserRequest{Action: "text"}); rec.Code != 503 {
		t.Errorf("browser down: want 503 got %d", rec.Code)
	}
}
