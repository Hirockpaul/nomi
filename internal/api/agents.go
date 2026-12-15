package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/Hirockpaul/nomi/internal/agent"
	"github.com/Hirockpaul/nomi/internal/approval"
	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/guard"
	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/policy"
	"github.com/Hirockpaul/nomi/internal/runtime"
	"github.com/Hirockpaul/nomi/internal/secrets"
)

const maxBody = 1 << 20

// CreateCheckpointRequest is the body of POST /api/v1/agents/{name}/checkpoints.
type CreateCheckpointRequest struct {
	Name string `json:"name,omitempty"`
	Note string `json:"note,omitempty"`
}

// RollbackRequest is the body of POST /api/v1/agents/{name}/rollback.
type RollbackRequest struct {
	Checkpoint string `json:"checkpoint"`
	NoBackup   bool   `json:"no_backup,omitempty"`
}

// CreateAgentRequest is the body of POST /api/v1/agents.
type CreateAgentRequest struct {
	Name string `json:"name"`
	// Network is a network preset ("none", "web-dev", "open"); empty means the
	// daemon's default_network.
	Network string `json:"network,omitempty"`
}

// NetworkRequest is the body of PUT /api/v1/agents/{name}/network.
type NetworkRequest struct {
	Preset string `json:"preset"`
}

// workspaceRoot is where the guest resolves relative file paths.
const workspaceRoot = "/home/agent/workspace"

// policyPath gives a file path one canonical spelling before policy rules are
// matched, so "./.ssh/x", "a/../.ssh/x", "//x" and the absolute workspace path
// cannot dodge a rule written for ".ssh/*". Paths inside the workspace become
// workspace-relative. (It is lexical: a symlink inside the workspace can still
// alias a path; the guest's own confinement check is what keeps files inside.)
func policyPath(p string) string {
	c := path.Clean(strings.ReplaceAll(p, "\\", "/"))
	if c == workspaceRoot {
		return "."
	}
	if rest, ok := strings.CutPrefix(c, workspaceRoot+"/"); ok {
		return rest
	}
	return c
}

// execLine renders argv as the command line policies are matched against.
func execLine(argv []string) string {
	if len(argv) == 3 && (argv[0] == "sh" || argv[0] == "bash") && argv[1] == "-c" {
		return argv[2]
	}
	return strings.Join(argv, " ")
}

func (s *Server) registerAgentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/agents", s.admin(s.createAgent))
	mux.HandleFunc("GET /api/v1/agents", s.admin(s.listAgents))
	mux.HandleFunc("GET /api/v1/agents/{name}", s.admin(s.getAgent))
	mux.HandleFunc("DELETE /api/v1/agents/{name}", s.admin(s.deleteAgent))
	mux.HandleFunc("POST /api/v1/agents/{name}/start", s.admin(s.lifecycle(s.agents.Start)))
	mux.HandleFunc("POST /api/v1/agents/{name}/stop", s.admin(s.lifecycle(s.agents.Stop)))
	mux.HandleFunc("POST /api/v1/agents/{name}/restart", s.admin(s.lifecycle(s.agents.Restart)))

	// Agent-capable operations: policy, approval and audit apply to actor=agent.
	mux.HandleFunc("POST /api/v1/agents/{name}/exec", s.exec)
	mux.HandleFunc("POST /api/v1/agents/{name}/screenshot", s.screenshot)
	mux.HandleFunc("POST /api/v1/agents/{name}/files/read", guestOp(s, s.agents.ReadFile, func(r guest.FileReadRequest) (string, string) { return "read_file", policyPath(r.Path) }))
	mux.HandleFunc("POST /api/v1/agents/{name}/files/write", guestOp(s, s.agents.WriteFile, func(r guest.FileWriteRequest) (string, string) { return "write_file", policyPath(r.Path) }))
	mux.HandleFunc("POST /api/v1/agents/{name}/files/list", guestOp(s, s.agents.ListFiles, func(r guest.FileListRequest) (string, string) { return "list_files", policyPath(r.Path) }))
	mux.HandleFunc("POST /api/v1/agents/{name}/browser", guestOp(s, s.agents.Browser, func(r guest.BrowserRequest) (string, string) {
		arg := r.URL
		if arg == "" {
			arg = r.Selector
		}
		return "browser_" + r.Action, arg
	}, browserDisplay))
	mux.HandleFunc("GET /api/v1/agents/{name}/checkpoints", s.listCheckpoints)
	mux.HandleFunc("POST /api/v1/agents/{name}/checkpoints", s.createCheckpoint)
	mux.HandleFunc("POST /api/v1/agents/{name}/rollback", s.rollback)
	mux.HandleFunc("DELETE /api/v1/agents/{name}/checkpoints/{id}", s.admin(s.deleteCheckpoint))

	mux.HandleFunc("GET /api/v1/agents/{name}/policy", s.admin(s.getPolicy))
	mux.HandleFunc("PUT /api/v1/agents/{name}/policy", s.admin(s.setPolicy))
	mux.HandleFunc("PUT /api/v1/agents/{name}/network", s.admin(s.setNetwork))
	mux.HandleFunc("GET /api/v1/approvals", s.admin(s.listApprovals))
	mux.HandleFunc("POST /api/v1/approvals/{id}/approve", s.admin(s.decideApproval(true)))
	mux.HandleFunc("POST /api/v1/approvals/{id}/deny", s.admin(s.decideApproval(false)))
	mux.HandleFunc("GET /ws/v1/agents/{name}/terminal", s.admin(s.terminal))
	mux.HandleFunc("GET /api/v1/agents/{name}/screen", s.admin(s.screen))
	mux.HandleFunc("GET /api/v1/agents/{name}/takeover", s.admin(s.takeoverStatus))
	mux.HandleFunc("POST /api/v1/agents/{name}/takeover", s.admin(s.takeoverSet))
	mux.HandleFunc("POST /api/v1/agents/{name}/input", s.admin(s.input))
	mux.HandleFunc("POST /api/v1/agents/{name}/tokens", s.admin(s.createToken))
	mux.HandleFunc("GET /api/v1/agents/{name}/tokens", s.admin(s.listTokens))
	mux.HandleFunc("DELETE /api/v1/tokens/{id}", s.admin(s.revokeToken))
	mux.HandleFunc("GET /api/v1/secrets", s.admin(s.listSecrets))
	mux.HandleFunc("PUT /api/v1/secrets/{name}", s.admin(s.setSecret))
	mux.HandleFunc("DELETE /api/v1/secrets/{name}", s.admin(s.deleteSecret))
	s.registerVaultRoutes(mux)
	mux.HandleFunc("GET /api/v1/monitor", s.admin(s.monitor))
	mux.HandleFunc("GET /api/v1/audit", s.admin(s.listAudit))
	mux.HandleFunc("GET /api/v1/audit/verify", s.admin(s.verifyAudit))
}

// guestOp adapts a typed manager method into an authorized HTTP handler.
// meta names the policy action and its main argument for a given request.
func guestOp[Req, Resp any](s *Server, f func(context.Context, string, Req) (Resp, error), meta func(Req) (string, string), show ...func(Req) guard.Display) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if !decode(w, r, &req) {
			return
		}
		action, arg := meta(req)
		var d guard.Display
		if len(show) > 0 {
			d = show[0](req)
		}
		if !s.authorize(w, r, action, arg, d) {
			return
		}
		resp, err := f(r.Context(), r.PathValue("name"), req)
		respond(w, http.StatusOK, resp, err)
	}
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	var req CreateAgentRequest
	if !decode(w, r, &req) {
		return
	}
	a, err := s.agents.CreateWithNetwork(r.Context(), req.Name, req.Network)
	if err == nil && req.Network == "open" && s.deps.Audit != nil {
		_, err = s.deps.Audit.Append(audit.Event{Actor: "admin", Agent: req.Name, Action: "network_mode", Result: "allowed",
			Detail: "created with open internet access (private and metadata ranges stay blocked)"})
	}
	respond(w, http.StatusCreated, a, err)
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	as, err := s.agents.List(r.Context())
	if as == nil {
		as = []agent.Agent{}
	}
	respond(w, http.StatusOK, as, err)
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	a, err := s.agents.Get(r.Context(), r.PathValue("name"))
	respond(w, http.StatusOK, a, err)
}

func (s *Server) deleteAgent(w http.ResponseWriter, r *http.Request) {
	purge := r.URL.Query().Get("purge") == "true"
	name := r.PathValue("name")
	s.endTakeover(name, "stopped")
	err := s.agents.Delete(r.Context(), name, purge)
	if err == nil && s.deps.Auth != nil {
		_ = s.deps.Auth.RevokeAgent(name) // a deleted computer's credentials must not outlive it
	}
	respond(w, http.StatusOK, map[string]bool{"deleted": true, "purged": purge}, err)
}

func (s *Server) lifecycle(f func(ctx context.Context, name string) (agent.Agent, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.endTakeover(r.PathValue("name"), "stopped") // a person at the keyboard must not outlive a restart
		a, err := f(r.Context(), r.PathValue("name"))
		respond(w, http.StatusOK, a, err)
	}
}

func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	var req guest.ExecRequest
	if !decode(w, r, &req) {
		return
	}
	if !s.authorize(w, r, "exec", execLine(req.Argv)) {
		return
	}
	resp, err := s.agents.Exec(r.Context(), r.PathValue("name"), req)
	respond(w, http.StatusOK, resp, err)
}

func (s *Server) screenshot(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r, "screenshot", "") {
		return
	}
	png, err := s.agents.Screenshot(r.Context(), r.PathValue("name"))
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(png)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body: " + err.Error()})
		return false
	}
	return true
}

func respond(w http.ResponseWriter, okCode int, v any, err error) {
	if err == nil {
		writeJSON(w, okCode, v)
		return
	}
	var ge *runtime.GuestError
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, agent.ErrInvalid), errors.As(err, &ge):
		code = http.StatusBadRequest
	case errors.Is(err, runtime.ErrNotFound), errors.Is(err, agent.ErrCheckpointNotFound):
		code = http.StatusNotFound
	case errors.Is(err, secrets.ErrLocked):
		code = http.StatusLocked
	case errors.Is(err, secrets.ErrBadKey):
		code = http.StatusForbidden
	case errors.Is(err, secrets.ErrThrottled):
		code = http.StatusTooManyRequests
	case errors.Is(err, secrets.ErrNotInitialized), errors.Is(err, secrets.ErrAlreadyInitialized):
		code = http.StatusConflict
	case errors.Is(err, secrets.ErrInvalid):
		code = http.StatusBadRequest
	case errors.Is(err, runtime.ErrExists), errors.Is(err, agent.ErrCheckpointExists), errors.Is(err, agent.ErrNotRunning), errors.Is(err, agent.ErrNoImage):
		code = http.StatusConflict
	}
	msg := err.Error()
	if errors.Is(err, runtime.ErrNotFound) {
		msg = "agent not found"
	}
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) listCheckpoints(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r, "list_checkpoints", "") {
		return
	}
	cps, err := s.agents.ListCheckpoints(r.Context(), r.PathValue("name"))
	respond(w, http.StatusOK, cps, err)
}

func (s *Server) createCheckpoint(w http.ResponseWriter, r *http.Request) {
	var req CreateCheckpointRequest
	if r.ContentLength != 0 && !decode(w, r, &req) {
		return
	}
	if !s.authorize(w, r, "checkpoint", req.Name) {
		return
	}
	cp, err := s.agents.Checkpoint(r.Context(), r.PathValue("name"), req.Name, req.Note)
	respond(w, http.StatusCreated, cp, err)
}

func (s *Server) deleteCheckpoint(w http.ResponseWriter, r *http.Request) {
	err := s.agents.DeleteCheckpoint(r.Context(), r.PathValue("name"), r.PathValue("id"))
	respond(w, http.StatusOK, map[string]bool{"deleted": true}, err)
}

func (s *Server) rollback(w http.ResponseWriter, r *http.Request) {
	var req RollbackRequest
	if !decode(w, r, &req) {
		return
	}
	if !s.authorize(w, r, "rollback", req.Checkpoint) {
		return
	}
	res, err := s.agents.Rollback(r.Context(), r.PathValue("name"), req.Checkpoint, req.NoBackup)
	respond(w, http.StatusOK, res, err)
}

// PolicyDoc carries a policy as YAML text.
type PolicyDoc struct {
	Policy string `json:"policy"`
}

func (s *Server) getPolicy(w http.ResponseWriter, r *http.Request) {
	p, err := s.agents.GetPolicy(r.Context(), r.PathValue("name"))
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	b, err := policy.Marshal(p)
	respond(w, http.StatusOK, PolicyDoc{Policy: string(b)}, err)
}

func (s *Server) setPolicy(w http.ResponseWriter, r *http.Request) {
	var doc PolicyDoc
	if !decode(w, r, &doc) {
		return
	}
	_, err := s.agents.SetPolicy(r.Context(), r.PathValue("name"), []byte(doc.Policy))
	if err == nil && s.deps.Audit != nil {
		_, err = s.deps.Audit.Append(audit.Event{Actor: "admin", Agent: r.PathValue("name"), Action: "policy_set", Result: "allowed"})
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
}

// setNetwork switches a computer to a network preset. Choosing "open" is its own
// audit event so it is easy to find later.
func (s *Server) setNetwork(w http.ResponseWriter, r *http.Request) {
	var req NetworkRequest
	if !decode(w, r, &req) {
		return
	}
	name := r.PathValue("name")
	_, err := s.agents.SetNetworkPreset(r.Context(), name, req.Preset)
	if err == nil && s.deps.Audit != nil {
		action, detail := "network_preset", "network preset set to "+req.Preset
		if req.Preset == "open" {
			action, detail = "network_mode", "open internet access enabled (private and metadata ranges stay blocked)"
		}
		_, err = s.deps.Audit.Append(audit.Event{Actor: "admin", Agent: name, Action: action, Result: "allowed", Detail: detail})
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
}

func (s *Server) listApprovals(w http.ResponseWriter, _ *http.Request) {
	if s.deps.Approvals == nil {
		writeJSON(w, http.StatusOK, []approval.Pending{})
		return
	}
	writeJSON(w, http.StatusOK, s.deps.Approvals.List())
}

func (s *Server) decideApproval(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.deps.Approvals.Decide(r.PathValue("id"), approve)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		res := "rejected"
		if approve {
			res = "approved"
		}
		_, _ = s.deps.Audit.Append(audit.Event{Actor: "admin", Agent: p.Agent, Action: "approval_decision", Result: res, Approval: p.ID, Detail: p.Action})
		writeJSON(w, http.StatusOK, map[string]string{"id": p.ID, "result": res})
	}
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	evs, err := audit.Read(s.deps.Audit.Path(), r.URL.Query().Get("agent"), limit)
	if evs == nil {
		evs = []audit.Event{}
	}
	respond(w, http.StatusOK, evs, err)
}

// AuditVerify is returned by GET /api/v1/audit/verify.
type AuditVerify struct {
	OK     bool   `json:"ok"`
	Events uint64 `json:"events"`
	Error  string `json:"error,omitempty"`
}

func (s *Server) verifyAudit(w http.ResponseWriter, _ *http.Request) {
	n, err := s.deps.Audit.Verify()
	v := AuditVerify{OK: err == nil, Events: n}
	if err != nil {
		v.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, v)
}

// SecretInfo describes a secret without its value.
type SecretInfo struct {
	secrets.Meta
	UsedBy []string `json:"used_by"`
}

// SecretValue is the body of PUT /api/v1/secrets/{name}.
type SecretValue struct {
	Value string `json:"value"`
}

func (s *Server) usedBy(name string) []string {
	out := []string{}
	for _, agent := range s.deps.Policies.Agents() {
		if p, err := s.deps.Policies.Load(agent); err == nil {
			for _, ref := range p.SecretRefs() {
				if ref == name {
					out = append(out, agent)
					break
				}
			}
		}
	}
	return out
}

func (s *Server) listSecrets(w http.ResponseWriter, _ *http.Request) {
	metas, err := s.deps.Secrets.List()
	out := make([]SecretInfo, 0, len(metas))
	for _, m := range metas {
		out = append(out, SecretInfo{Meta: m, UsedBy: s.usedBy(m.Name)})
	}
	respond(w, http.StatusOK, out, err)
}

func (s *Server) setSecret(w http.ResponseWriter, r *http.Request) {
	var v SecretValue
	if !decode(w, r, &v) {
		return
	}
	name := r.PathValue("name")
	err := s.deps.Secrets.Set(name, []byte(v.Value))
	if errors.Is(err, secrets.ErrInvalid) {
		err = fmt.Errorf("%w: %v", agent.ErrInvalid, err)
	}
	if err == nil {
		// Name only. The value is never logged.
		_, err = s.deps.Audit.Append(audit.Event{Actor: "admin", Action: "secret_set", Result: "allowed", Detail: name})
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
}

func (s *Server) deleteSecret(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if users := s.usedBy(name); len(users) > 0 && r.URL.Query().Get("force") != "true" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": fmt.Sprintf("secret %s is used by the policy of: %s (pass force to delete anyway; their requests will then fail)", name, strings.Join(users, ", "))})
		return
	}
	err := s.deps.Secrets.Delete(name)
	if errors.Is(err, secrets.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "secret not found"})
		return
	}
	if err == nil {
		_, err = s.deps.Audit.Append(audit.Event{Actor: "admin", Action: "secret_delete", Result: "allowed", Detail: name})
	}
	respond(w, http.StatusOK, map[string]bool{"deleted": true}, err)
}

// browserDisplay says what a person approving a browser action must see. Typing is
// policy-matched on the selector, but the approval shows the text, and the audit
// log records only how much was typed (typed text can be a password).
func browserDisplay(r guest.BrowserRequest) guard.Display {
	switch r.Action {
	case "type":
		text := []rune(r.Text)
		shown := string(text)
		if len(text) > 300 {
			shown = string(text[:300]) + fmt.Sprintf("… (%d more characters)", len(text)-300)
		}
		return guard.Display{
			Approval: fmt.Sprintf("type into %s: %q", r.Selector, shown),
			Audit:    fmt.Sprintf("%s | %d characters typed (text not recorded)", r.Selector, len(text)),
		}
	case "click":
		return guard.Display{Approval: "click " + r.Selector}
	}
	return guard.Display{}
}
