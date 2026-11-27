// Package client is the CLI's thin client for the nomid API.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"

	"nomi/internal/agent"
	"nomi/internal/api"
	"nomi/internal/approval"
	"nomi/internal/audit"
	"nomi/internal/guest"
)

// ErrNotRunning means the daemon could not be reached.
var ErrNotRunning = errors.New("daemon is not running")

// Client talks to nomid over its unix socket.
type Client struct {
	http  *http.Client
	actor string // "" = admin (human CLI); "agent" = subject to agent policy
}

// AsAgent returns a client whose requests are made as an AI agent: subject to
// the agent's policy, approvals and audit, and refused admin operations.
func (c *Client) AsAgent() *Client {
	cp := *c
	cp.actor = api.ActorAgent
	return &cp
}

// New returns a client for the given socket path.
func New(socket string) *Client {
	return &Client{http: &http.Client{
		Timeout: 6 * time.Minute,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		},
	}}
}

func (c *Client) do(ctx context.Context, method, path string, in any, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://nomid"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.actor != "" {
		req.Header.Set(api.ActorHeader, c.actor)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return ErrNotRunning
		}
		return fmt.Errorf("request %s: %w", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("request %s: unexpected status %s", path, resp.Status)
	}
	if out == nil {
		return nil
	}
	if b, ok := out.(*[]byte); ok {
		*b = raw
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// Health checks the daemon health endpoint.
func (c *Client) Health(ctx context.Context) (api.Health, error) {
	var h api.Health
	return h, c.get(ctx, "/api/v1/health", &h)
}

// Status fetches daemon status.
func (c *Client) Status(ctx context.Context) (api.Status, error) {
	var s api.Status
	return s, c.get(ctx, "/api/v1/status", &s)
}

func agentPath(name, suffix string) string { return "/api/v1/agents/" + url.PathEscape(name) + suffix }

// CreateAgent provisions a new agent computer.
func (c *Client) CreateAgent(ctx context.Context, name string) (agent.Agent, error) {
	var a agent.Agent
	return a, c.do(ctx, http.MethodPost, "/api/v1/agents", api.CreateAgentRequest{Name: name}, &a)
}

// ListAgents lists agents.
func (c *Client) ListAgents(ctx context.Context) ([]agent.Agent, error) {
	var as []agent.Agent
	return as, c.get(ctx, "/api/v1/agents", &as)
}

// GetAgent fetches one agent.
func (c *Client) GetAgent(ctx context.Context, name string) (agent.Agent, error) {
	var a agent.Agent
	return a, c.get(ctx, agentPath(name, ""), &a)
}

// Lifecycle runs start, stop or restart.
func (c *Client) Lifecycle(ctx context.Context, name, action string) (agent.Agent, error) {
	var a agent.Agent
	return a, c.do(ctx, http.MethodPost, agentPath(name, "/"+action), nil, &a)
}

// DeleteAgent removes the computer; purge also removes its files.
func (c *Client) DeleteAgent(ctx context.Context, name string, purge bool) error {
	p := agentPath(name, "")
	if purge {
		p += "?purge=true"
	}
	return c.do(ctx, http.MethodDelete, p, nil, nil)
}

// Exec runs a program in the agent's computer.
func (c *Client) Exec(ctx context.Context, name string, req guest.ExecRequest) (guest.ExecResponse, error) {
	var r guest.ExecResponse
	return r, c.do(ctx, http.MethodPost, agentPath(name, "/exec"), req, &r)
}

// Screenshot returns PNG bytes of the agent's display.
func (c *Client) Screenshot(ctx context.Context, name string) ([]byte, error) {
	var b []byte
	return b, c.do(ctx, http.MethodPost, agentPath(name, "/screenshot"), nil, &b)
}

func (c *Client) ReadFile(ctx context.Context, name string, req guest.FileReadRequest) (r guest.FileReadResponse, err error) {
	err = c.do(ctx, http.MethodPost, agentPath(name, "/files/read"), req, &r)
	return
}

func (c *Client) WriteFile(ctx context.Context, name string, req guest.FileWriteRequest) (r guest.FileWriteResponse, err error) {
	err = c.do(ctx, http.MethodPost, agentPath(name, "/files/write"), req, &r)
	return
}

func (c *Client) ListFiles(ctx context.Context, name string, req guest.FileListRequest) (r guest.FileListResponse, err error) {
	err = c.do(ctx, http.MethodPost, agentPath(name, "/files/list"), req, &r)
	return
}

func (c *Client) Browser(ctx context.Context, name string, req guest.BrowserRequest) (r guest.BrowserResponse, err error) {
	err = c.do(ctx, http.MethodPost, agentPath(name, "/browser"), req, &r)
	return
}

// Checkpoint creates a checkpoint (name may be empty).
func (c *Client) Checkpoint(ctx context.Context, agentName, name, note string) (cp agent.Checkpoint, err error) {
	err = c.do(ctx, http.MethodPost, agentPath(agentName, "/checkpoints"), api.CreateCheckpointRequest{Name: name, Note: note}, &cp)
	return
}

// ListCheckpoints lists an agent's checkpoints.
func (c *Client) ListCheckpoints(ctx context.Context, agentName string) (cps []agent.Checkpoint, err error) {
	err = c.get(ctx, agentPath(agentName, "/checkpoints"), &cps)
	return
}

// DeleteCheckpoint removes a checkpoint.
func (c *Client) DeleteCheckpoint(ctx context.Context, agentName, id string) error {
	return c.do(ctx, http.MethodDelete, agentPath(agentName, "/checkpoints/"+url.PathEscape(id)), nil, nil)
}

// Rollback restores an agent to a checkpoint.
func (c *Client) Rollback(ctx context.Context, agentName, id string, noBackup bool) (res agent.RollbackResult, err error) {
	err = c.do(ctx, http.MethodPost, agentPath(agentName, "/rollback"), api.RollbackRequest{Checkpoint: id, NoBackup: noBackup}, &res)
	return
}

// Approvals lists pending approval requests.
func (c *Client) Approvals(ctx context.Context) (ps []approval.Pending, err error) {
	err = c.get(ctx, "/api/v1/approvals", &ps)
	return
}

// Decide approves or denies a pending request.
func (c *Client) Decide(ctx context.Context, id string, approve bool) error {
	verb := "deny"
	if approve {
		verb = "approve"
	}
	return c.do(ctx, http.MethodPost, "/api/v1/approvals/"+url.PathEscape(id)+"/"+verb, nil, nil)
}

// Audit returns audit events (limit 0 = all).
func (c *Client) Audit(ctx context.Context, agentName string, limit int) (evs []audit.Event, err error) {
	q := url.Values{}
	if agentName != "" {
		q.Set("agent", agentName)
	}
	if limit > 0 {
		q.Set("limit", fmt.Sprint(limit))
	}
	err = c.get(ctx, "/api/v1/audit?"+q.Encode(), &evs)
	return
}

// VerifyAudit checks the audit log's hash chain.
func (c *Client) VerifyAudit(ctx context.Context) (v api.AuditVerify, err error) {
	err = c.get(ctx, "/api/v1/audit/verify", &v)
	return
}

// GetPolicy returns the agent's policy as YAML.
func (c *Client) GetPolicy(ctx context.Context, name string) (string, error) {
	var d api.PolicyDoc
	err := c.get(ctx, agentPath(name, "/policy"), &d)
	return d.Policy, err
}

// SetPolicy validates and stores a policy for the agent.
func (c *Client) SetPolicy(ctx context.Context, name, yaml string) error {
	return c.do(ctx, http.MethodPut, agentPath(name, "/policy"), api.PolicyDoc{Policy: yaml}, nil)
}

// Secrets lists stored secrets (names and metadata only).
func (c *Client) Secrets(ctx context.Context) (out []api.SecretInfo, err error) {
	err = c.get(ctx, "/api/v1/secrets", &out)
	return
}

// SetSecret stores or replaces a secret value.
func (c *Client) SetSecret(ctx context.Context, name, value string) error {
	return c.do(ctx, http.MethodPut, "/api/v1/secrets/"+url.PathEscape(name), api.SecretValue{Value: value}, nil)
}

// DeleteSecret removes a secret.
func (c *Client) DeleteSecret(ctx context.Context, name string, force bool) error {
	p := "/api/v1/secrets/" + url.PathEscape(name)
	if force {
		p += "?force=true"
	}
	return c.do(ctx, http.MethodDelete, p, nil, nil)
}

var (
	errConnRefused error = syscall.ECONNREFUSED
	errNoEnt       error = syscall.ENOENT
)
