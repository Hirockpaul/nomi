# Nomi — Local Agent Computer

## Project Specification, Architecture, and Roadmap (v2)

**Name:** Nomi (formerly the working name LAC)
**Type:** Local-first agent computer runtime and management platform
**Languages:** Go (CLI, daemon), TypeScript + React (dashboard)
**Guest OS:** Debian Linux
**Initial target:** a developer's local Linux machine (including WSL2)
**Status:** Specification. No code exists yet.
**Supersedes:** `LAC_Project_Specification.md` (kept unchanged as reference). Changes are based on `LAC_Improved_Idea.md`.

---

## 1. Overview and positioning

Nomi gives AI agents their own isolated, persistent Linux computers, managed locally.

> **Nomi is a local-first, persistent, reversible computer for AI agents. Each agent gets its own Debian machine with checkpoint/rollback, human approval gates, and credentials the agent can never see.**

Nomi is not an AI model. It is the computer infrastructure and control plane that agents use.

### Differentiators

| Differentiator | Purpose |
|---|---|
| Checkpoint / rollback | Undo agent mistakes; makes autonomy safe |
| Credential-blind agents | Egress proxy injects secrets; prompt injection cannot exfiltrate what the agent never holds |
| Session replay | Timeline of actions, screenshots, approvals |
| Local-first single binary | `nomi up`, no cloud account |
| MCP-native | Any MCP-capable agent works without a custom adapter |

### Who it is for first

Developers running coding and research agents who want safe, resettable sandboxes locally. (Open decision: confirm this, since it determines whether a full desktop is needed.)

## 2. Goals and non-goals

### Goals

- Isolated Linux environments per agent; create, start, stop, restart, inspect, delete.
- Persistent files and installed state across restarts.
- Terminal, structured browser, and screenshot/GUI access.
- Checkpoint and rollback of a computer's state.
- Policy-enforced actions and human approvals.
- Real-time status, logs, metrics, and audit events.
- Local operation, replaceable runtime and provider integrations.

### Non-goals (first release)

- Building or training a model.
- Replacing a cloud provider or Kubernetes.
- Running untrusted workloads on Docker-mode isolation.
- Hosted multi-user SaaS.
- Auto-approving high-impact actions (payments, password changes, destructive operations).

## 3. Technology stack

| Area | Choice | Notes |
|---|---|---|
| Core language | Go | CLI, daemon, orchestration |
| CLI | Cobra | |
| Config | YAML (small loader or Viper) | |
| Database | SQLite via `modernc.org/sqlite` | Pure Go, no cgo |
| Agent interface | MCP server (primary) | Provider adapters only where native loops are needed |
| Local API | Go HTTP, versioned `/api/v1` | Unix socket or loopback + token |
| Realtime | WebSocket (`coder/websocket` or verified-maintained alternative) | |
| Dev runtime | Docker | Dev mode, trusted agents only |
| Target runtime | Firecracker microVM | Needs KVM |
| Guest | Debian, non-root user | |
| Guest control | `nomi-guestd` over vsock / unix socket | No SSH |
| Browser | Chromium via CDP (Playwright-compatible) | |
| Display | Xvfb; Xfce only if a use case requires it | |
| PTY | `creack/pty` | |
| Frontend | React, TypeScript, Vite, Tailwind, shadcn/ui | Later milestone |
| Secrets | OS keyring or encrypted store | |
| Logging | Go `log/slog` | |

Verify maintenance, licence, and security status of every dependency before adoption. Prefer the standard library.

## 4. Architecture

```text
        AI AGENTS (any MCP client, custom agents, provider loops)
                          |
                    Nomi Gateway
         MCP server | Auth | Sessions | Rate limits
                          |
                      nomid (Go daemon)
     +--------------------+----------------------+
     |                    |                      |
 Agent Manager      Runtime Manager        Policy Engine
 Session Store      Docker | Firecracker   Approvals | Audit
     |                    |                      |
     +--------------------+----------------------+
                          |
                  Computer Controller
          exec | files | browser | screenshot | input
                          |  (vsock / unix socket)
                     nomi-guestd
                          |
                  Isolated Debian guest
                          |
                 Persistent storage layers

 Guest egress ---> Nomi egress proxy (default-deny, allowlist,
                   credential injection, audit) ---> Internet

 nomid <--- REST / WebSocket ---> React dashboard
```

### Architecture rules

1. Agents never control the host. Every request passes the gateway: authenticate, authorize, validate, then execute.
2. The daemon is the control plane; the guest is the workload environment.
3. The CLI is a thin client of the daemon API.
4. Runtime-specific code lives in `internal/runtime/<name>`; provider-specific code in `internal/provider/<name>`. Neither may bypass policy.
5. Agent identity and computer are separate. A computer can be recreated without losing the agent.
6. Policy and approval enforcement live outside the model and outside the guest.

## 5. Core components

### 5.1 CLI (`nomi`)

```bash
nomi init
nomi doctor            # reports KVM, Docker, disk, versions
nomi version
nomi status
nomi up / nomi down    # start/stop the daemon

nomi agent create|list|inspect|start|stop|restart|delete <name>

nomi terminal <agent>
nomi exec <agent> -- <cmd>
nomi screenshot <agent>

nomi checkpoint <agent> [name]
nomi checkpoints <agent>
nomi rollback <agent> <checkpoint>

nomi approvals list|approve|deny <id>
nomi logs <agent> [--follow]
nomi dashboard
```

These are proposed names. Implement only commands for completed features.

### 5.2 Daemon (`nomid`)

Loads config, manages agent computers and runtimes, exposes the API, tracks sessions, collects logs and metrics, enforces policy, coordinates storage, checkpoints, and egress proxy, shuts down cleanly, reaps idle computers, and recovers from failure.

### 5.3 Agent manager

Agent record: ID, name, integration type, computer ID, volume IDs, policy ID, created/last-seen times, state.

### 5.4 Runtime manager

```go
type Runtime interface {
    Create(ctx context.Context, spec ComputerSpec) (Computer, error)
    Start(ctx context.Context, id string) error
    Stop(ctx context.Context, id string) error
    Delete(ctx context.Context, id string) error
    Inspect(ctx context.Context, id string) (ComputerStatus, error)
    Checkpoint(ctx context.Context, id, name string) (CheckpointRef, error)
    Rollback(ctx context.Context, id string, ref CheckpointRef) error
}
```

Illustrative; refine around real needs. Implementations: `docker` (dev), `firecracker` (target). QEMU is deferred.

### 5.5 Guest agent (`nomi-guestd`)

Small Go binary in the guest. Receives validated requests from the daemon over vsock (Firecracker) or unix socket/exec (Docker). Performs exec, file operations, PTY, browser control, screenshot, and input. Never exposed to the network. Same protocol for both runtimes.

### 5.6 Computer controller and action surface

Tiered action surface, in order of preference:

1. **Shell and files:** PTY, `exec`, read/write files. Cheap and deterministic.
2. **Structured browser:** Chromium over CDP; DOM, accessibility tree, text extraction, navigation.
3. **Pixel GUI:** screenshot, click, double-click, type, keypress, scroll, drag, wait. Fallback only.

Small explicit action vocabulary; every action validated against policy and computer state.

### 5.7 Gateway and MCP

Primary interface is an MCP server exposing tools such as `exec`, `read_file`, `write_file`, `browser_*`, `screenshot`, `computer_action`, `checkpoint`, `rollback`. A thin provider adapter (one first) supports native computer-use loops. Gateway authenticates agents, authorizes operations, manages sessions, routes to the assigned computer, applies limits and timeouts, streams events, and records audit metadata.

### 5.8 Policy engine

Declarative per-agent policy:

```yaml
agent: researcher
actions: [screenshot, click, type, browser_*, exec]
exec:
  allow: ["git *", "python *", "npm *"]
  deny:  ["sudo *"]
network:
  allow: ["*.python.org", "github.com"]
approval_required: [form_submit, file_delete, purchase]
limits: {cpu: 2, mem: 4GiB, disk: 20GiB, session: 2h}
```

Default is deny. Approval prompts show the action and the content the agent saw that led to it.

### 5.9 Egress proxy

The only network path from the guest. Default-deny, allowlist, controlled DNS, blocks host management endpoints and cloud-metadata ranges, injects credentials into permitted requests, and emits audit events.

## 6. Computer Use workflow

Observe, act, observe loop:

1. Agent requests an action (via MCP or provider loop).
2. Gateway authenticates.
3. Policy engine validates; approval requested if required.
4. Controller executes through `nomi-guestd`.
5. Result and, when relevant, a screenshot or DOM/text snapshot return to the agent.
6. Agent decides the next step.

Rules: the model proposes, Nomi executes. Validate dimensions, coordinates, types, timeouts. No arbitrary host commands. Provider-specific code stays in adapter packages. Consult current official provider docs before integrating.

## 7. Runtimes and Linux environment

### Docker (dev mode)

Fast prototype. Shares the host kernel, so it is **not a strong isolation boundary**. Use for trusted agents and development only; the CLI should say so.

### Firecracker (target)

Separate guest kernel; stronger isolation; supports fast snapshot/restore. Requires Linux and KVM.

Verify on the host:

```bash
uname -a
ls -l /dev/kvm
lsmod | grep kvm
```

WSL2 on recent Windows 11 may support nested virtualization; check before assuming otherwise. If unavailable, stay on Docker for development and test Firecracker on a supported Linux host.

### Debian guest

Official cloud image or reproducibly built rootfs. Non-root agent user, Chromium, Xvfb, PTY support, `nomi-guestd`. Add Xfce only if justified. First prove: boot, run a controlled command, return a screenshot.

## 8. Persistent storage and checkpoints

| Data | Persistence |
|---|---|
| VM process, memory | Temporary |
| Base image | Read-only, shared, versioned |
| Per-agent writable layer | Persistent |
| Workspace | Persistent |
| Browser profile | Persistent, per agent |
| Agent config | Persistent |
| Logs and audit | Persistent, retention-controlled |
| Screenshots | Configurable retention |

Layout:

```text
~/.nomi/
├── config.yaml
├── nomi.db
├── secrets/
├── images/            # read-only base images
├── agents/<id>/{layer, workspace, browser, logs}/
├── checkpoints/
└── screenshots/
```

Rules: no shared disks by default; quotas and free-space checks; explicit checkpoint/restore; atomic metadata updates; documented deletion behavior. Checkpoints start as disk-level (copy or copy-on-write); Firecracker memory snapshots come with that runtime.

## 9. Dashboard (later milestone)

React + TypeScript + Vite + Tailwind + shadcn/ui, talking only to the daemon API.

Pages: Overview, Agents, Live Computer (screenshot viewer, action timeline, approve/deny), Terminal, Logs and Activity (filterable), Storage and Checkpoints, Secrets (metadata only, masked), Permissions and Security, Settings.

Minimal first version (Milestone 6): live screenshot, action timeline, approvals.

## 10. Security design

### 10.1 Threat model (written before Milestone 3)

Attackers to cover: malicious web content (prompt injection), compromised or misbehaving agent, buggy provider adapter, other local users or browser pages hitting the local API.

### 10.2 Controls

- **Isolation:** no unrestricted host access; microVM for stronger isolation; non-root guest; privileged runtime sockets unreachable by agents.
- **AuthN/AuthZ:** unique scoped, revocable credential per agent; authorize every operation; per-agent limits; separate admin and agent privileges.
- **Local API:** unix socket or loopback with random token; reject browser-origin requests (CSRF / DNS rebinding).
- **Secrets:** never in logs; keyring or encrypted store; injected by the egress proxy, not given to the agent; masked in UI; access metadata recorded; rotation and revocation.
- **Human approval:** payments, account or password changes, external messages or form submission, important deletions, security setting changes, sensitive credential access.
- **Network:** default deny, allowlist, DNS control, block host and metadata endpoints.
- **Trust labeling:** web and file content is untrusted; enforcement happens outside the model.
- **Audit:** who, agent, computer, action, time, result, approval reference. Hash-chained so tampering is detectable. No secrets. Screenshots treated as sensitive with retention controls.

## 11. API design

Versioned `/api/v1` (schemas in `api/openapi.yaml` before stabilizing).

```text
GET    /api/v1/health
GET    /api/v1/status
POST   /api/v1/agents
GET    /api/v1/agents
GET    /api/v1/agents/{id}
DELETE /api/v1/agents/{id}
POST   /api/v1/agents/{id}/{start|stop|restart}
POST   /api/v1/computers/{id}/screenshot
POST   /api/v1/computers/{id}/actions
GET    /api/v1/computers/{id}/checkpoints
POST   /api/v1/computers/{id}/checkpoints
POST   /api/v1/computers/{id}/rollback
GET    /api/v1/agents/{id}/logs
POST   /api/v1/approvals/{id}/{approve|deny}
```

WebSocket: `/ws/v1/events`, `/ws/v1/agents/{id}/terminal`, `/ws/v1/computers/{id}/stream`.

Event example:

```json
{
  "id": "event_123",
  "type": "computer.status.changed",
  "agent_id": "agent_001",
  "computer_id": "computer_001",
  "timestamp": "2026-11-27T10:00:00Z",
  "data": { "status": "running" }
}
```

## 12. Database (SQLite)

Tables: `agents`, `computers`, `volumes`, `checkpoints` (id, computer_id, name, path, created_at), `sessions`, `policies`, `audit_events` (with hash-chain field), `approvals`, `secrets_metadata` (references only).

## 13. Repository structure

```text
nomi/
├── cmd/{nomi,nomid,nomi-guestd}/main.go
├── internal/
│   ├── agent/ approval/ audit/ auth/ computer/ config/
│   ├── gateway/ mcp/ policy/ proxy/ logging/ metrics/
│   ├── provider/        # only adapters actually built
│   ├── runtime/{docker,firecracker}/
│   ├── secrets/ storage/ database/
├── api/openapi.yaml
├── web/                 # added at the dashboard milestone
├── configs/ deployments/ scripts/ docs/
├── go.mod
└── README.md
```

Do not create empty packages for future ideas.

## 14. Roadmap (demo-driven)

| # | Milestone | Demo / acceptance |
|---|---|---|
| 0 | **Spike (1–2 days):** Docker + Xvfb + Chromium; screenshot via `docker exec`; check `/dev/kvm` | "It sees a screen." |
| 1 | CLI + daemon + SQLite + health + `doctor` | CLI queries daemon health; config errors are clear; unit tests |
| 2 | One Debian computer (Docker), `nomi-guestd`, `exec`, `terminal` | Shell into an agent machine; host not exposed |
| 3 | MCP server: exec, files, screenshot, browser | An MCP client works inside the box |
| 4 | Persistence + checkpoint/rollback | Agent breaks things; one-command rollback restores; file survives restart |
| 5 | Policy engine, approvals (CLI), egress proxy, threat model done | Blocked domain denied; destructive action asks first; audit recorded |
| 6 | Minimal dashboard | Live screenshot, action timeline, approve/deny |
| 7 | Firecracker runtime behind the interface | Same demos on microVM; failures reported cleanly |
| 8 | Multi-agent, quotas, idle reaping, remaining dashboard pages | Two agents, separate storage and permissions; unauthorized ops rejected |
| 9 | Hardening, packaging, docs | Fresh install reproducible; recovery tests pass; no secrets in logs |

Each milestone ships with unit tests, and integration/security tests where relevant.

## 15. MVP scope

**One agent + one Debian computer + terminal + screenshot + persistent workspace + rollback.**

- [ ] `nomi init`, `nomi doctor`
- [ ] Start local daemon
- [ ] Create, start, stop one Debian computer
- [ ] `nomi terminal` / `nomi exec`
- [ ] MCP server (exec, files, screenshot, browser)
- [ ] Chromium reachable via CDP; screenshot works
- [ ] Checkpoint and rollback
- [ ] Default-deny network with allowlist
- [ ] One action gated by CLI approval
- [ ] Restart; workspace survives; rollback restores
- [ ] Action log viewable with `nomi logs --follow`

No multi-agent work until this is reliable.

## 16. Testing strategy

- **Unit:** config, state transitions, permission checks, action validation, API validation, storage metadata, errors.
- **Integration:** CLI to daemon, daemon to runtime, start/stop, screenshot, PTY, volumes, checkpoints, DB persistence.
- **End to end:** init, create agent, start, connect via MCP, approved browser action, screenshot, stop/restart, verify persistence, rollback, confirm denied actions stay denied.
- **Security:** agent isolation, host filesystem restrictions, unauthorized and browser-origin API requests, secret redaction, approval enforcement, network restrictions, resource exhaustion, malformed payloads, audit-log tamper detection.

## 17. Risks

| Risk | Mitigation |
|---|---|
| KVM unavailable locally | Check early; Docker dev mode; test Firecracker on supported host |
| Docker mistaken for strong isolation | Label as dev mode; warn in CLI |
| MicroVM complexity | One guest first; runtime interface from day one |
| Provider API churn | MCP first; thin adapters; internal action schema |
| Pixel GUI unreliability/cost | Tiered surface; shell and CDP preferred |
| Secret exposure | Egress-proxy injection, redaction, scoped access, approvals |
| Prompt injection | Untrusted-content labeling; policy outside the model; approvals |
| Local API attacks | Socket/token, origin checks |
| Resource exhaustion | Limits, quotas, idle reaping |
| Disk corruption | Checkpoints, backups, recovery tests |
| Audit tampering | Hash-chained log |

Firecracker is not a desktop virtualization product; a graphical desktop needs extra guest setup. Prove display/control early and keep it minimal.

## 18. Definition of success

1. User installs Nomi on a supported local Linux machine.
2. User creates two agent identities, each with a separate Debian computer and persistent workspace.
3. Agents connect through MCP (or a supported adapter) and use their computers.
4. Dashboard shows status, screenshots, logs, storage, activity, and approvals.
5. Sensitive operations are gated by policy and human approval; agents never see credentials.
6. User can checkpoint, roll back, stop, and restart without unintended data loss.
7. Runtime failures are recoverable without weakening security.

## 19. Open decisions

1. First user: developers running coding agents (recommended) vs general desktop users.
2. Open source or not (licence, dependency constraints).
3. Whether `/dev/kvm` is available on the dev machine.
4. Which single provider adapter to build first, if any beyond MCP.

## 20. References

- Go https://go.dev/ · Cobra https://github.com/spf13/cobra
- Firecracker https://github.com/firecracker-microvm/firecracker · Go SDK https://github.com/firecracker-microvm/firecracker-go-sdk
- Model Context Protocol https://modelcontextprotocol.io/
- Chrome DevTools Protocol https://chromedevtools.github.io/devtools-protocol/
- Debian cloud images https://cloud.debian.org/images/cloud/
- OpenAI Computer Use https://platform.openai.com/docs/guides/tools-computer-use
- React https://react.dev/ · Vite https://vite.dev/ · Tailwind https://tailwindcss.com/ · shadcn/ui https://ui.shadcn.com/

*Architecture, API contracts, runtime capabilities, policies, and dependencies must be validated during implementation.*
