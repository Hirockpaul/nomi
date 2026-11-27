// Package mcp implements a Model Context Protocol server (JSON-RPC 2.0 over
// newline-delimited stdio) that exposes one Nomi agent computer as tools.
//
// Every tool call goes through the nomid API, so the daemon stays the single
// choke point for validation (and, later, policy and approvals).
package mcp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/Hirockpaul/nomi/internal/agent"
	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/version"
)

// Backend is the agent computer the tools operate on.
type Backend interface {
	Exec(ctx context.Context, req guest.ExecRequest) (guest.ExecResponse, error)
	ReadFile(ctx context.Context, req guest.FileReadRequest) (guest.FileReadResponse, error)
	WriteFile(ctx context.Context, req guest.FileWriteRequest) (guest.FileWriteResponse, error)
	ListFiles(ctx context.Context, req guest.FileListRequest) (guest.FileListResponse, error)
	Browser(ctx context.Context, req guest.BrowserRequest) (guest.BrowserResponse, error)
	Screenshot(ctx context.Context) ([]byte, error)
	Checkpoint(ctx context.Context, name, note string) (agent.Checkpoint, error)
	ListCheckpoints(ctx context.Context) ([]agent.Checkpoint, error)
	Rollback(ctx context.Context, checkpoint string) (agent.RollbackResult, error)
}

// Supported protocol versions, newest first.
var protocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Server serves MCP over a reader/writer pair.
type Server struct {
	b     Backend
	agent string
	mu    sync.Mutex // serializes writes
	out   io.Writer
}

// New returns a Server for the given backend. agent is used for display only.
func New(b Backend, agent string) *Server { return &Server{b: b, agent: agent} }

// Serve reads requests until EOF or ctx is cancelled.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.out = out
	br := bufio.NewReaderSize(in, 1<<20)
	var wg sync.WaitGroup
	defer wg.Wait()
	for ctx.Err() == nil {
		line, err := br.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var req request
			if jerr := json.Unmarshal(line, &req); jerr != nil {
				s.write(response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
			} else {
				wg.Add(1)
				go func() { defer wg.Done(); s.handle(ctx, req) }()
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
	return ctx.Err()
}

func (s *Server) write(r response) {
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.out.Write(append(b, '\n'))
}

func (s *Server) handle(ctx context.Context, req request) {
	isNotification := len(req.ID) == 0
	reply := func(result any) {
		if !isNotification {
			s.write(response{JSONRPC: "2.0", ID: req.ID, Result: result})
		}
	}
	fail := func(code int, msg string) {
		if !isNotification {
			s.write(response{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{code, msg}})
		}
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		reply(map[string]any{
			"protocolVersion": negotiate(p.ProtocolVersion),
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "nomi", "version": version.Version},
			"instructions":    fmt.Sprintf("Tools operate inside the isolated Nomi computer %q. File paths are relative to its workspace.", s.agent),
		})
	case "ping":
		reply(map[string]any{})
	case "tools/list":
		reply(map[string]any{"tools": toolDefs})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			fail(-32602, "invalid params")
			return
		}
		reply(s.callTool(ctx, p.Name, p.Arguments))
	default:
		if strings.HasPrefix(req.Method, "notifications/") {
			return
		}
		fail(-32601, "method not found: "+req.Method)
	}
}

func negotiate(client string) string {
	for _, v := range protocolVersions {
		if v == client {
			return v
		}
	}
	return protocolVersions[0]
}

type content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type toolResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

func text(s string) toolResult { return toolResult{Content: []content{{Type: "text", Text: s}}} }
func toolErr(s string) toolResult {
	r := text(s)
	r.IsError = true
	return r
}

func (s *Server) callTool(ctx context.Context, name string, args json.RawMessage) toolResult {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	switch name {
	case "exec":
		var a struct {
			Command    string   `json:"command"`
			Argv       []string `json:"argv"`
			TimeoutSec int      `json:"timeout_sec"`
		}
		if err := strictDecode(args, &a); err != nil {
			return toolErr(err.Error())
		}
		argv := a.Argv
		switch {
		case a.Command != "" && len(argv) > 0:
			return toolErr("provide either command or argv, not both")
		case a.Command != "":
			argv = []string{"sh", "-c", a.Command}
		case len(argv) == 0:
			return toolErr("command or argv is required")
		}
		r, err := s.b.Exec(ctx, guest.ExecRequest{Argv: argv, TimeoutSec: a.TimeoutSec})
		if err != nil {
			return toolErr(err.Error())
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "exit code: %d\n", r.ExitCode)
		if r.TimedOut {
			sb.WriteString("TIMED OUT\n")
		}
		if r.Truncated {
			sb.WriteString("(output truncated)\n")
		}
		if r.Stdout != "" {
			sb.WriteString("--- stdout ---\n" + r.Stdout)
			if !strings.HasSuffix(r.Stdout, "\n") {
				sb.WriteString("\n")
			}
		}
		if r.Stderr != "" {
			sb.WriteString("--- stderr ---\n" + r.Stderr)
		}
		res := text(sb.String())
		res.IsError = r.ExitCode != 0
		return res
	case "read_file":
		var a guest.FileReadRequest
		if err := strictDecode(args, &a); err != nil {
			return toolErr(err.Error())
		}
		r, err := s.b.ReadFile(ctx, a)
		if err != nil {
			return toolErr(err.Error())
		}
		if r.Truncated {
			return text(r.Content + fmt.Sprintf("\n[truncated: file is %d bytes]", r.Size))
		}
		return text(r.Content)
	case "write_file":
		var a guest.FileWriteRequest
		if err := strictDecode(args, &a); err != nil {
			return toolErr(err.Error())
		}
		r, err := s.b.WriteFile(ctx, a)
		if err != nil {
			return toolErr(err.Error())
		}
		return text(fmt.Sprintf("wrote %d bytes to %s", r.Bytes, a.Path))
	case "list_files":
		var a guest.FileListRequest
		if err := strictDecode(args, &a); err != nil {
			return toolErr(err.Error())
		}
		r, err := s.b.ListFiles(ctx, a)
		if err != nil {
			return toolErr(err.Error())
		}
		var sb strings.Builder
		for _, e := range r.Entries {
			if e.IsDir {
				fmt.Fprintf(&sb, "%s/\n", e.Name)
			} else {
				fmt.Fprintf(&sb, "%s\t%d bytes\n", e.Name, e.Size)
			}
		}
		if sb.Len() == 0 {
			return text("(empty directory)")
		}
		if r.Truncated {
			sb.WriteString("[listing truncated]\n")
		}
		return text(sb.String())
	case "checkpoint":
		var a struct {
			Name string `json:"name"`
			Note string `json:"note"`
		}
		if err := strictDecode(args, &a); err != nil {
			return toolErr(err.Error())
		}
		cp, err := s.b.Checkpoint(ctx, a.Name, a.Note)
		if err != nil {
			return toolErr(err.Error())
		}
		return text(fmt.Sprintf("checkpoint %q saved. Restore it with the rollback tool (checkpoint %q).", cp.ID, cp.ID))
	case "rollback":
		var a struct {
			Checkpoint string `json:"checkpoint"`
		}
		if err := strictDecode(args, &a); err != nil {
			return toolErr(err.Error())
		}
		if a.Checkpoint == "" {
			return toolErr("checkpoint is required")
		}
		r, err := s.b.Rollback(ctx, a.Checkpoint)
		if err != nil {
			return toolErr(err.Error())
		}
		msg := fmt.Sprintf("rolled back to checkpoint %q. All processes in the computer were restarted; take a fresh screenshot before continuing.", a.Checkpoint)
		if r.Backup != nil {
			msg += fmt.Sprintf(" The state before the rollback was saved as checkpoint %q.", r.Backup.ID)
		}
		return text(msg)
	case "list_checkpoints":
		cps, err := s.b.ListCheckpoints(ctx)
		if err != nil {
			return toolErr(err.Error())
		}
		if len(cps) == 0 {
			return text("(no checkpoints)")
		}
		var sb strings.Builder
		for _, cp := range cps {
			fmt.Fprintf(&sb, "%s\t%s\t%s\n", cp.ID, cp.CreatedAt.Format("2006-01-02 15:04:05"), cp.Note)
		}
		return text(sb.String())
	case "screenshot":
		png, err := s.b.Screenshot(ctx)
		if err != nil {
			return toolErr(err.Error())
		}
		return toolResult{Content: []content{{Type: "image", Data: base64.StdEncoding.EncodeToString(png), MimeType: "image/png"}}}
	case "browser_navigate", "browser_text", "browser_click", "browser_type":
		var a guest.BrowserRequest
		if err := strictDecode(args, &a); err != nil {
			return toolErr(err.Error())
		}
		a.Action = strings.TrimPrefix(name, "browser_")
		r, err := s.b.Browser(ctx, a)
		if err != nil {
			return toolErr(err.Error())
		}
		if a.Action == "text" {
			return text(fmt.Sprintf("page: %s (%s)\n---\n%s", r.Title, r.URL, r.Result))
		}
		return text(fmt.Sprintf("%s. page: %s (%s)", r.Result, r.Title, r.URL))
	}
	return toolErr("unknown tool: " + name)
}

func strictDecode(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}
