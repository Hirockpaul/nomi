package guest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

// fakeCDP serves /json/list and a websocket that answers Runtime.evaluate
// and Page.navigate from a script.
func fakeCDP(t *testing.T, eval func(expr string) any) (addr string, methods *[]string) {
	methods = &[]string{}
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode([]map[string]string{{"type": "page", "webSocketDebuggerUrl": "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"}})
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var req struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			json.Unmarshal(data, &req)
			*methods = append(*methods, req.Method)
			var result any = map[string]any{}
			if req.Method == "Runtime.evaluate" {
				expr, _ := req.Params["expression"].(string)
				result = map[string]any{"result": map[string]any{"value": eval(expr)}}
			}
			b, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
			c.Write(context.Background(), websocket.MessageText, b)
		}
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), methods
}

func TestBrowserActionsAgainstFakeCDP(t *testing.T) {
	var exprs []string
	addr, methods := fakeCDP(t, func(expr string) any {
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
	s := newTestServer(t)
	s.cdpAddr = addr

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
	s.cdpAddr = "127.0.0.1:1" // nothing listens; validation must fail first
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
