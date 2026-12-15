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
	"sync"
	"syscall"
	"time"

	"github.com/Hirockpaul/nomi/internal/agent"
	"github.com/Hirockpaul/nomi/internal/api"
	"github.com/Hirockpaul/nomi/internal/approval"
	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/auth"
	"github.com/Hirockpaul/nomi/internal/backup"
	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/secrets"
)

// ErrNotRunning means the daemon could not be reached.
var ErrNotRunning = errors.New("daemon is not running")

// Client talks to nomid over its unix socket.
type Client struct {
	http  *http.Client
	actor string // legacy mode only: "" = admin (human CLI); "agent" = subject to agent policy
	creds *creds
	// Authenticator is called when the daemon answers 401 with login:true. It
	// returns a bearer credential (typically by prompting for the administrator
	// passphrase and logging in). The request is then retried once.
	Authenticator func(ctx context.Context) (string, error)
}

// creds is the bearer credential, shared by copies of a Client.
type creds struct {
	mu     sync.Mutex
	bearer string
}

func (c *Client) token() string {
	c.creds.mu.Lock()
	defer c.creds.mu.Unlock()
	return c.creds.bearer
}

func (c *Client) setToken(t string) {
	c.creds.mu.Lock()
	c.creds.bearer = t
	c.creds.mu.Unlock()
}

// WithBearer returns a client that presents the given credential (an agent
// token or an administrator session token).
func (c *Client) WithBearer(tok string) *Client {
	cp := *c
	cp.creds = &creds{bearer: tok}
	return &cp
}

// ErrLoginRequired means the daemon wants an administrator login and no
// Authenticator could provide one.
var ErrLoginRequired = errors.New("login required: run `nomi login`")

// AsAgent returns a client whose requests are made as an AI agent: subject to
// the agent's policy, approvals and audit, and refused admin operations.
func (c *Client) AsAgent() *Client {
	cp := *c
	cp.actor = api.ActorAgent
	return &cp
}

// New returns a client for the given socket path.
func New(socket string) *Client {
	return &Client{creds: &creds{}, http: &http.Client{
		// Generous: the first computer on a Firecracker install builds its root filesystem from the
		// guest image, which took longer than 6 minutes on a slow disk (nested Docker, vfs) and made
		// `nomi agent create` and the installer's smoke test give up while the daemon was still working.
		Timeout: 30 * time.Minute,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		},
	}}
}

func (c *Client) do(ctx context.Context, method, path string, in any, out any) error {
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, "http://nomid"+path, body)
		if err != nil {
			return err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.actor != "" {
			req.Header.Set(api.ActorHeader, c.actor)
		}
		if t := c.token(); t != "" {
			req.Header.Set("Authorization", "Bearer "+t)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
				return ErrNotRunning
			}
			return fmt.Errorf("request %s: %w", path, err)
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if rerr != nil {
			return rerr
		}
		if resp.StatusCode/100 != 2 {
			var e struct {
				Error string `json:"error"`
				Login bool   `json:"login"`
			}
			_ = json.Unmarshal(raw, &e)
			if resp.StatusCode == http.StatusUnauthorized && e.Login && attempt == 0 {
				if c.Authenticator == nil {
					return ErrLoginRequired
				}
				tok, aerr := c.Authenticator(ctx)
				if aerr != nil {
					return aerr
				}
				c.setToken(tok)
				continue // retry once with the new credential
			}
			if e.Error != "" {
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
	return c.CreateAgentWithNetwork(ctx, name, "")
}

// CreateAgentWithNetwork creates an agent with a network preset ("" = the daemon's default).
func (c *Client) CreateAgentWithNetwork(ctx context.Context, name, preset string) (agent.Agent, error) {
	var a agent.Agent
	return a, c.do(ctx, http.MethodPost, "/api/v1/agents", api.CreateAgentRequest{Name: name, Network: preset}, &a)
}

// SetNetworkPreset switches an agent to a network preset and applies it live.
func (c *Client) SetNetworkPreset(ctx context.Context, name, preset string) error {
	return c.do(ctx, http.MethodPut, agentPath(name, "/network"), api.NetworkRequest{Preset: preset}, nil)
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

// AuthStatus reports the daemon's authentication mode and who the presented credential is.
func (c *Client) AuthStatus(ctx context.Context) (st api.AuthStatus, err error) {
	err = c.get(ctx, "/api/v1/auth/status", &st)
	return
}

// InitAdmin claims the administrator role (only possible once) and returns a session.
func (c *Client) InitAdmin(ctx context.Context, passphrase string) (r api.SessionResponse, err error) {
	err = c.do(ctx, http.MethodPost, "/api/v1/auth/init", api.PassphraseRequest{Passphrase: passphrase}, &r)
	return
}

// Login exchanges the administrator passphrase for a session token.
func (c *Client) Login(ctx context.Context, passphrase string) (r api.SessionResponse, err error) {
	err = c.do(ctx, http.MethodPost, "/api/v1/auth/login", api.PassphraseRequest{Passphrase: passphrase}, &r)
	return
}

// Logout ends the current session.
func (c *Client) Logout(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/v1/auth/logout", nil, nil)
}

// ChangePassphrase replaces the administrator passphrase.
func (c *Client) ChangePassphrase(ctx context.Context, oldPass, newPass string) error {
	return c.do(ctx, http.MethodPost, "/api/v1/auth/passwd", api.PasswdRequest{Old: oldPass, New: newPass}, nil)
}

// CreateToken issues an agent token (shown once).
func (c *Client) CreateToken(ctx context.Context, agentName, label string) (t api.TokenCreated, err error) {
	err = c.do(ctx, http.MethodPost, agentPath(agentName, "/tokens"), api.TokenRequest{Label: label}, &t)
	return
}

// ListTokens lists token metadata for an agent.
func (c *Client) ListTokens(ctx context.Context, agentName string) (ts []auth.TokenInfo, err error) {
	err = c.get(ctx, agentPath(agentName, "/tokens"), &ts)
	return
}

// RevokeToken deletes a token by id.
func (c *Client) RevokeToken(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/tokens/"+url.PathEscape(id), nil, nil)
}

// VaultStatus reports the secret storage state (no secret material).
func (c *Client) VaultStatus(ctx context.Context) (st secrets.Status, err error) {
	err = c.get(ctx, "/api/v1/secrets/status", &st)
	return
}

// VaultInit creates the encrypted vault, sealing existing plaintext secrets.
func (c *Client) VaultInit(ctx context.Context, passphrase string) (r api.VaultInitResult, err error) {
	err = c.do(ctx, http.MethodPost, "/api/v1/secrets/init", api.VaultInit{Passphrase: passphrase}, &r)
	return
}

// VaultUnlock unlocks with a passphrase or (if non-empty) a recovery key.
func (c *Client) VaultUnlock(ctx context.Context, passphrase, recovery string) (st secrets.Status, err error) {
	err = c.do(ctx, http.MethodPost, "/api/v1/secrets/unlock", api.VaultUnlock{Passphrase: passphrase, RecoveryKey: recovery}, &st)
	return
}

// VaultLock forgets the master key and wipes the staged plaintext.
func (c *Client) VaultLock(ctx context.Context) (st secrets.Status, err error) {
	err = c.do(ctx, http.MethodPost, "/api/v1/secrets/lock", nil, &st)
	return
}

// VaultKeyring stores or removes the master key in the OS keyring.
func (c *Client) VaultKeyring(ctx context.Context, enable bool) (st secrets.Status, err error) {
	err = c.do(ctx, http.MethodPost, "/api/v1/secrets/keyring", map[string]bool{"enable": enable}, &st)
	return
}

// VaultPassphrase changes the unlock passphrase (vault must be unlocked).
func (c *Client) VaultPassphrase(ctx context.Context, passphrase string) error {
	return c.do(ctx, http.MethodPost, "/api/v1/secrets/passphrase", api.VaultInit{Passphrase: passphrase}, nil)
}

// VaultRotateRecovery issues a new recovery key and invalidates the old one.
func (c *Client) VaultRotateRecovery(ctx context.Context) (r api.VaultInitResult, err error) {
	err = c.do(ctx, http.MethodPost, "/api/v1/secrets/recovery", nil, &r)
	return
}

// BackupStatus lists backups and the backup configuration.
func (c *Client) BackupStatus(ctx context.Context) (st backup.Status, err error) {
	err = c.get(ctx, "/api/v1/backups", &st)
	return
}

// BackupInit creates the backup key; the private half is returned once.
func (c *Client) BackupInit(ctx context.Context) (k api.BackupKey, err error) {
	err = c.do(ctx, http.MethodPost, "/api/v1/backups/init", nil, &k)
	return
}

// BackupCreate runs a backup now.
func (c *Client) BackupCreate(ctx context.Context, noFreeze bool) (o backup.Outcome, err error) {
	err = c.do(ctx, http.MethodPost, "/api/v1/backups", api.BackupRequest{NoFreeze: noFreeze}, &o)
	return
}
