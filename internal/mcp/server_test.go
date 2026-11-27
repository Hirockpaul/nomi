package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Hirockpaul/nomi/internal/agent"
	"github.com/Hirockpaul/nomi/internal/guest"
)

type fake struct{ lastExec guest.ExecRequest }

func (f *fake) Exec(_ context.Context, r guest.ExecRequest) (guest.ExecResponse, error) {
	f.lastExec = r
	if r.Argv[0] == "boom" {
		return guest.ExecResponse{}, errors.New("computer is not running")
	}
	return guest.ExecResponse{Stdout: "hi\n", ExitCode: 3}, nil
}
func (f *fake) ReadFile(context.Context, guest.FileReadRequest) (guest.FileReadResponse, error) {
	return guest.FileReadResponse{Content: "data"}, nil
}
func (f *fake) WriteFile(_ context.Context, r guest.FileWriteRequest) (guest.FileWriteResponse, error) {
	return guest.FileWriteResponse{Bytes: len(r.Content)}, nil
}
func (f *fake) ListFiles(context.Context, guest.FileListRequest) (guest.FileListResponse, error) {
	return guest.FileListResponse{Entries: []guest.FileEntry{{Name: "d", IsDir: true}, {Name: "f", Size: 2}}}, nil
}
func (f *fake) Browser(_ context.Context, r guest.BrowserRequest) (guest.BrowserResponse, error) {
	return guest.BrowserResponse{Result: r.Action, Title: "T", URL: "u"}, nil
}
func (f *fake) Checkpoint(_ context.Context, name, note string) (agent.Checkpoint, error) {
	return agent.Checkpoint{ID: "cp1", Agent: "demo"}, nil
}
func (f *fake) ListCheckpoints(context.Context) ([]agent.Checkpoint, error) { return nil, nil }
func (f *fake) Rollback(context.Context, string) (agent.RollbackResult, error) {
	return agent.RollbackResult{Backup: &agent.Checkpoint{ID: "pre-rollback-x"}}, nil
}
func (f *fake) Screenshot(context.Context) ([]byte, error) { return []byte{0x89, 'P', 'N', 'G'}, nil }

// run feeds lines to a server and returns the decoded responses keyed by id.
func run(t *testing.T, f *fake, lines ...string) map[string]map[string]any {
	t.Helper()
	var out bytes.Buffer
	err := New(f, "demo").Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out)
	if err != nil {
		t.Fatal(err)
	}
	res := map[string]map[string]any{}
	dec := json.NewDecoder(&out)
	for {
		var m map[string]any
		if err := dec.Decode(&m); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		res[string(mustJSON(m["id"]))] = m
	}
	return res
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestHandshakeAndToolList(t *testing.T) {
	res := run(t, &fake{},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"t"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"nope"}`,
		`not json`,
	)
	if len(res) != 5 { // 4 replies + parse error (id null); the notification gets none
		t.Fatalf("got %d responses: %v", len(res), res)
	}
	init := res["1"]["result"].(map[string]any)
	if init["protocolVersion"] != "2024-11-05" || init["serverInfo"].(map[string]any)["name"] != "nomi" {
		t.Fatalf("init: %v", init)
	}
	tools := res["3"]["result"].(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, tl := range tools {
		m := tl.(map[string]any)
		names[m["name"].(string)] = true
		if m["inputSchema"] == nil || m["description"] == "" {
			t.Errorf("tool %v incomplete", m["name"])
		}
	}
	for _, want := range []string{"exec", "read_file", "write_file", "list_files", "screenshot", "browser_navigate", "browser_text", "browser_click", "browser_type"} {
		if !names[want] {
			t.Errorf("missing tool %s", want)
		}
	}
	if res["4"]["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("unknown method: %v", res["4"])
	}
	if res["null"]["error"].(map[string]any)["code"].(float64) != -32700 {
		t.Fatalf("parse error: %v", res["null"])
	}
}

func TestUnknownProtocolVersionFallsBack(t *testing.T) {
	res := run(t, &fake{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	if res["1"]["result"].(map[string]any)["protocolVersion"] != protocolVersions[0] {
		t.Fatalf("%v", res["1"])
	}
}

func call(name, args string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
}

func first(res map[string]map[string]any) (text string, isErr bool, kind string) {
	r := res["1"]["result"].(map[string]any)
	c := r["content"].([]any)[0].(map[string]any)
	e, _ := r["isError"].(bool)
	s, _ := c["text"].(string)
	return s, e, c["type"].(string)
}

func TestExecToolShellVsArgv(t *testing.T) {
	f := &fake{}
	txt, isErr, _ := first(run(t, f, call("exec", `{"command":"echo hi | cat"}`)))
	if got := strings.Join(f.lastExec.Argv, "|"); got != "sh|-c|echo hi | cat" {
		t.Fatalf("argv: %s", got)
	}
	if !isErr || !strings.Contains(txt, "exit code: 3") || !strings.Contains(txt, "hi") {
		t.Fatalf("nonzero exit must be flagged: %q err=%v", txt, isErr)
	}
	run(t, f, call("exec", `{"argv":["ls","-l"],"timeout_sec":5}`))
	if strings.Join(f.lastExec.Argv, "|") != "ls|-l" || f.lastExec.TimeoutSec != 5 {
		t.Fatalf("%+v", f.lastExec)
	}
	for _, bad := range []string{`{}`, `{"command":"x","argv":["y"]}`, `{"bogus":1}`} {
		if _, isErr, _ := first(run(t, f, call("exec", bad))); !isErr {
			t.Errorf("%s should be an error result", bad)
		}
	}
	if txt, isErr, _ := first(run(t, f, call("exec", `{"argv":["boom"]}`))); !isErr || !strings.Contains(txt, "not running") {
		t.Fatalf("backend error must become an error result: %q", txt)
	}
}

func TestOtherTools(t *testing.T) {
	f := &fake{}
	if txt, _, _ := first(run(t, f, call("read_file", `{"path":"a"}`))); txt != "data" {
		t.Fatal(txt)
	}
	if txt, _, _ := first(run(t, f, call("write_file", `{"path":"a","content":"abc"}`))); !strings.Contains(txt, "3 bytes") {
		t.Fatal(txt)
	}
	if txt, _, _ := first(run(t, f, call("list_files", `{}`))); !strings.Contains(txt, "d/") || !strings.Contains(txt, "f\t2 bytes") {
		t.Fatal(txt)
	}
	if _, _, kind := first(run(t, f, call("screenshot", `{}`))); kind != "image" {
		t.Fatal(kind)
	}
	if txt, _, _ := first(run(t, f, call("browser_click", `{"selector":"#a"}`))); !strings.HasPrefix(txt, "click.") {
		t.Fatal(txt)
	}
	if _, isErr, _ := first(run(t, f, call("nope", `{}`))); !isErr {
		t.Fatal("unknown tool must be an error result")
	}
}
