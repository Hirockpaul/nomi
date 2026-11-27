# LAC --- Local Agent Computer

## Project Specification, Architecture, and Development Roadmap

**Working name:** LAC (Local Agent Computer)\
**Project type:** Local-first agent computer runtime and management
platform\
**Primary language:** Go\
**Web dashboard:** TypeScript + React\
**Guest operating system:** Debian Linux\
**Initial deployment target:** A developer's local computer\
**Document status:** Initial product and engineering specification

------------------------------------------------------------------------

## 1. Project overview

LAC is a local-first platform that gives AI agents access to isolated,
persistent Linux computers.

Instead of allowing an agent to operate directly on the host operating
system, LAC provides a controlled computer environment that the agent
can use through approved tools. Each agent can have its own computer,
filesystem, browser profile, terminal, and persistent workspace.

LAC is managed through:

1.  A **Go CLI** for installation, configuration, computer lifecycle,
    and diagnostics.
2.  A **Go background daemon** that orchestrates agents, runtimes,
    storage, computer actions, and security.
3.  A **web dashboard** built with React and TypeScript for monitoring
    and administration.
4.  A **runtime layer** that can use Docker during early development and
    Firecracker microVMs when the host supports KVM.
5.  A **computer-control layer** that captures screenshots and executes
    approved mouse, keyboard, and other desktop actions.
6.  An **agent gateway** that lets supported AI agents connect through a
    consistent API.

### Product vision

> Any authorized AI agent can connect to LAC, receive its own isolated
> and persistent computer, perform approved work, and be monitored from
> one local dashboard.

LAC is not an AI model. It is the computer infrastructure and control
plane that AI agents use.

------------------------------------------------------------------------

## 2. Goals and non-goals

### Goals

-   Run isolated Linux environments for agents.
-   Create, start, stop, restart, inspect, and delete agent computers.
-   Preserve files and installed state across computer restarts.
-   Provide terminal and desktop/browser access.
-   Capture screenshots and return them to a vision-capable agent.
-   Support multiple agents through a common gateway.
-   Provide real-time status, logs, resource metrics, and audit events.
-   Protect credentials and sensitive information.
-   Work locally without requiring a hosted LAC service.
-   Keep runtime and AI-provider integrations replaceable.

### Non-goals for the first release

-   Building or training an AI model.
-   Replacing a full cloud provider or Kubernetes.
-   Running untrusted workloads without a properly hardened isolation
    boundary.
-   Supporting every AI provider on day one.
-   Building a multi-user hosted SaaS platform.
-   Automatically approving high-impact actions such as payments,
    password changes, or destructive operations.

------------------------------------------------------------------------

## 3. Recommended technology stack

  -----------------------------------------------------------------------
  Area                    Technology              Responsibility
  ----------------------- ----------------------- -----------------------
  Main language           Go                      CLI, daemon,
                                                  orchestration, APIs

  CLI framework           Cobra                   Commands and flags

  Configuration           Viper or a small YAML   Local configuration
                          loader                  

  Web frontend            TypeScript + React      Dashboard

  Frontend build          Vite                    Development and
                                                  production builds

  Styling                 Tailwind CSS            Layout and visual
                                                  design

  UI components           shadcn/ui               Tables, dialogs, forms,
                                                  menus

  API                     Go HTTP server          Local control API

  Real-time transport     WebSocket               Logs, status, events

  Initial metadata DB     SQLite                  Agents, sessions,
                                                  settings, audit
                                                  metadata

  VM runtime target       Firecracker             MicroVM lifecycle

  Development runtime     Docker or QEMU          Easier early
                                                  prototyping

  Guest OS                Debian                  Agent computer

  Desktop                 Xfce                    Linux graphical desktop

  Virtual display         Xvfb, where needed      Headless display

  Browser                 Chromium                Browser automation

  Terminal                PTY                     Interactive shell
                                                  sessions

  Image capture           Screenshot utility /    PNG screenshots
                          display capture         

  Image processing        Go image packages;      Resize, encode,
                          optional external tools validate

  OCR (later)             Tesseract               Extract visible text

  Secret storage          OS keyring or encrypted Credentials
                          secret store            

  Logging                 Go structured logging   Daemon and audit events

  Packaging               Go build + frontend     Distributable
                          assets                  application
  -----------------------------------------------------------------------

### Why Go for the core?

Go is suitable for a compact local daemon and CLI because it produces a
straightforward native binary, has strong concurrency support, and
includes a mature standard library for HTTP, networking, and process
management.

### Why React + TypeScript for the dashboard?

The dashboard is a browser-based user interface. React and TypeScript
make it practical to build interactive monitoring pages, tables,
settings, live status, and terminal views. Go serves the API; it does
not need to render the dashboard UI.

------------------------------------------------------------------------

## 4. High-level architecture

``` text
                 AI AGENTS / CLIENTS
       OpenAI | Claude | Gemini | Custom Agents
                         |
                LAC Agent Integration
             Provider adapters / MCP adapter
                         |
                 LAC Agent Gateway
       Authentication | Authorization | Sessions
                         |
                  Go Local Daemon
       +-----------------+------------------+
       |                 |                  |
   Agent Manager     Runtime Manager    Security Manager
       |                 |                  |
   Session Store      VM / Container     Policy Checks
       |                 |                  |
       +-----------------+------------------+
                         |
                 Computer Controller
             Screenshot | Input | Terminal
                         |
                 Isolated Linux Guest
                  Debian environment
                         |
          +--------------+---------------+
          |              |               |
        Browser        Desktop         Workspace
          |              |               |
          +--------------+---------------+
                         |
                Persistent Storage
          Root disk | Workspace | Browser data

          Go Daemon <---- REST / WebSocket ----> React Dashboard
```

### Main architectural rule

AI agents must not directly control the host operating system. They
communicate with the LAC gateway. The Go daemon authenticates requests,
checks permissions, validates actions, and sends permitted operations to
the isolated guest.

The daemon is the control plane. The guest computer is the workload
environment.

------------------------------------------------------------------------

## 5. Core components

### 5.1 CLI

The CLI is the main user-facing entry point.

Proposed commands:

``` bash
# Install or initialize local configuration
lac install
lac init

# Check dependencies and host capabilities
lac doctor
lac version
lac status

# Manage agent computers
lac agent create claude
lac agent create gemini
lac agent list
lac agent inspect claude
lac agent start claude
lac agent stop claude
lac agent restart claude
lac agent delete claude

# Interact with a computer
lac terminal claude
lac screenshot claude
lac computer status claude

# Logs and dashboard
lac logs claude
lac logs claude --follow
lac dashboard

# Storage
lac volume list
lac volume inspect claude
lac volume snapshot claude
```

These are proposed command names, not a claim that the commands already
exist. The first release should implement only the commands needed by
its completed features.

### 5.2 Background daemon

The daemon (`lacd`) runs locally and owns the lifecycle of LAC
resources.

Responsibilities:

-   Load and validate configuration.
-   Start and stop agent computers.
-   Manage runtime processes.
-   Expose a local HTTP API.
-   Manage WebSocket connections.
-   Track agent sessions.
-   Collect logs and resource metrics.
-   Enforce security policies.
-   Coordinate storage and snapshots.
-   Shut down cleanly and recover from failures.

The CLI should communicate with the daemon through a local authenticated
API. Avoid duplicating orchestration logic in CLI commands.

### 5.3 Agent manager

The agent manager maintains the relationship between an AI agent and its
computer.

An agent record can contain:

-   Agent ID.
-   Display name.
-   Provider or integration type.
-   Runtime ID.
-   Assigned computer ID.
-   Volume IDs.
-   Permission profile.
-   Creation time.
-   Last-seen time.
-   Current state.

An agent is a logical identity. A computer is a runtime resource.
Keeping these concepts separate makes it possible to replace or recreate
a computer without losing the agent identity.

### 5.4 Runtime manager

Create a runtime interface in Go so the rest of LAC does not depend
directly on Firecracker or Docker.

Illustrative interface:

``` go
type Runtime interface {
    Create(ctx context.Context, spec ComputerSpec) (Computer, error)
    Start(ctx context.Context, id string) error
    Stop(ctx context.Context, id string) error
    Delete(ctx context.Context, id string) error
    Inspect(ctx context.Context, id string) (ComputerStatus, error)
}
```

Possible implementations:

-   `DockerRuntime`: development prototype.
-   `QEMURuntime`: optional development or compatibility runtime.
-   `FirecrackerRuntime`: target microVM runtime.

The exact interface should be refined around the lifecycle and
capabilities actually required. Do not expose runtime-specific details
throughout the application.

### 5.5 Computer controller

The computer controller operates inside or through the guest
environment.

Capabilities:

-   Capture screenshot.
-   Click and double-click.
-   Type text.
-   Send keypresses.
-   Scroll.
-   Drag.
-   Wait.
-   Open a terminal session.
-   Execute a restricted command, if authorized.

The controller should use a small, explicit action vocabulary. Every
action should be validated against the agent's permissions and the
computer's current state.

### 5.6 Agent gateway

The gateway gives agents a stable interface even when their AI providers
differ.

Responsibilities:

-   Authenticate an agent.
-   Authorize requested operations.
-   Create and expire sessions.
-   Route actions to the correct computer.
-   Return action results and screenshots.
-   Stream events.
-   Apply request limits and timeouts.
-   Record audit metadata.

Provider adapters translate between a provider's tool protocol and LAC's
internal computer-action interface. A provider adapter should not be
allowed to bypass LAC security checks.

------------------------------------------------------------------------

## 6. Computer Use workflow

Computer Use is a feedback loop, not a single command.

Example task: an agent is asked to open a browser and visit
documentation.

``` text
1. User gives task to agent
             |
2. Agent requests computer interaction
             |
3. Provider returns proposed action(s)
             |
4. LAC gateway authenticates request
             |
5. Policy engine validates action
             |
6. Go computer controller executes action
             |
7. Guest desktop changes
             |
8. LAC captures screenshot
             |
9. Screenshot/result returns to agent
             |
10. Agent decides next action
```

The agent may need several observe-act-observe cycles to complete a
task.

### Computer driver operations

A first driver can expose operations such as:

``` text
screenshot
click
double_click
type_text
keypress
scroll
drag
wait
```

The exact operation schema must match the selected provider integration.
Do not assume every provider uses the same action names or request
format.

### OpenAI integration

For OpenAI Computer Use, consult the current official documentation:

-   https://platform.openai.com/docs/guides/tools-computer-use

The integration normally involves sending screenshots to a model,
receiving proposed computer actions, executing those actions in the
user's computer environment, and returning updated screenshots/results.

Important:

-   The model proposes actions; LAC executes them.
-   The computer driver is LAC's responsibility.
-   Validate dimensions, coordinates, action types, and timeouts.
-   Do not let an agent execute arbitrary host commands.
-   Require human approval for sensitive or irreversible operations.
-   Keep provider-specific code inside an adapter package.

Other AI providers need their own supported integrations. A generic LAC
agent API can also be used by custom agents.

------------------------------------------------------------------------

## 7. MicroVM and Linux environment

### Why microVMs?

A microVM gives an agent a separate guest kernel and computer
environment. This is a stronger isolation boundary than an ordinary
container, although it is not a substitute for security engineering.

### Firecracker

Firecracker is a lightweight virtual machine monitor designed for
microVM workloads.

Official resources:

-   https://github.com/firecracker-microvm/firecracker
-   https://github.com/firecracker-microvm/firecracker-go-sdk
-   https://github.com/firecracker-microvm/firecracker/blob/main/docs/getting-started.md

Firecracker requires a supported Linux host and KVM access. It is not
automatically available just because LAC is running inside WSL.

### Host requirements to verify

On the intended Linux host:

``` bash
uname -a
ls -l /dev/kvm
lsmod | grep kvm
```

Also verify:

-   CPU virtualization support is enabled.
-   The kernel exposes KVM.
-   The daemon has correctly restricted access to KVM.
-   The host architecture is supported by the selected kernel and root
    filesystem.
-   Firecracker and guest kernel versions are compatible.

If KVM is unavailable in the current Windows/WSL development
environment, begin with Docker or QEMU and keep the runtime interface
replaceable. Later, test Firecracker on a supported Linux host.

### Debian guest

Use an official Debian cloud image or a reproducibly built Debian root
filesystem as the starting point.

Guest environment may include:

-   Debian base system.
-   Non-root agent user.
-   Chromium.
-   Xfce desktop, if graphical interaction is required.
-   Xvfb or another supported display arrangement for headless
    operation.
-   PTY and terminal support.
-   Guest-side control service.
-   Resource and network restrictions.

Do not install every desktop package in the first prototype. First prove
that the guest boots, accepts a controlled command, and returns a
screenshot.

------------------------------------------------------------------------

## 8. Persistent storage design

Persistence is a central product feature.

The VM process and its memory are temporary. Data that must survive a
restart belongs on persistent storage.

### Storage categories

  Data                    Persistence
  ----------------------- ----------------------------
  VM process              Temporary
  VM memory               Temporary
  Guest root disk         Persistent
  Agent workspace         Persistent
  Browser profile         Persistent, per agent
  Agent configuration     Persistent
  Logs and audit events   Persistent, with retention
  Screenshots             Configurable retention
  Temporary downloads     Configurable

### Suggested local layout

``` text
~/.lac/
├── config.yaml
├── lac.db
├── secrets/
├── agents/
│   ├── agent-001/
│   │   ├── rootfs.ext4
│   │   ├── workspace/
│   │   ├── browser/
│   │   └── logs/
│   └── agent-002/
│       ├── rootfs.ext4
│       ├── workspace/
│       ├── browser/
│       └── logs/
├── volumes/
├── snapshots/
└── screenshots/
```

### Storage rules

-   Give each agent its own workspace and browser profile.
-   Do not share disks between agents by default.
-   Provide explicitly authorized shared directories later.
-   Define disk quotas and free-space checks.
-   Make snapshot and restore operations explicit.
-   Use atomic metadata updates where practical.
-   Document what is and is not preserved when a computer is deleted.

A first implementation can use separate disk-image files. A more
advanced implementation can add copy-on-write snapshots and volume
management.

------------------------------------------------------------------------

## 9. Web dashboard

### Frontend stack

-   TypeScript.
-   React.
-   Vite.
-   Tailwind CSS.
-   shadcn/ui.
-   WebSocket client for live events.

The React application communicates with the Go daemon. It should not
connect directly to Firecracker, the guest OS, or host processes.

### Dashboard pages

#### 9.1 Overview

Show:

-   Total agents.
-   Running and stopped computers.
-   Recent activity.
-   Host CPU, memory, and disk usage.
-   Guest resource usage where available.
-   Recent errors and security events.

#### 9.2 Agents

Show:

-   Agent name and ID.
-   Provider/integration.
-   Computer status.
-   Runtime type.
-   Last activity.
-   Assigned storage.
-   Permission profile.

Actions:

-   Create.
-   Start.
-   Stop.
-   Restart.
-   Inspect.
-   Delete, with confirmation.

#### 9.3 Live computer

Show:

-   Latest screenshot or live view.
-   Computer state.
-   Current agent session.
-   Recent computer actions.
-   Start/stop controls.
-   Manual control, if enabled and authorized.

A screenshot viewer is sufficient for the first release. Continuous
video streaming can come later.

#### 9.4 Terminal

Provide an interactive terminal through a controlled PTY/WebSocket
service.

Terminal sessions must be authorized, scoped to a specific computer, and
logged according to the configured audit policy.

#### 9.5 Logs and activity

Show:

-   Daemon logs.
-   Runtime events.
-   Agent session events.
-   Computer actions.
-   Errors.
-   Security and permission events.

Provide filters by agent, time, event type, and severity.

#### 9.6 Storage

Show:

-   Volume list.
-   Size and usage.
-   Agent ownership.
-   Snapshot list.
-   Backup status.
-   Restore operations.

#### 9.7 Secrets

Show secret metadata, not raw values.

Capabilities:

-   Add or rotate a secret.
-   Assign a secret to an authorized agent.
-   Revoke access.
-   Inspect access history.
-   Mask values by default.

#### 9.8 Permissions and security

Show:

-   Agent permissions.
-   Network access policy.
-   Allowed computer actions.
-   Pending human approvals.
-   Recent denied operations.
-   Secret access audit events.

#### 9.9 Settings

Manage:

-   Runtime defaults.
-   Resource limits.
-   Screenshot retention.
-   Log retention.
-   Network settings.
-   Dashboard authentication.
-   Backup location.

------------------------------------------------------------------------

## 10. Security design

Security is a core requirement because agents can operate computers,
browse websites, execute commands, and potentially encounter sensitive
information.

### 10.1 Isolation

-   Do not give agents unrestricted host access.
-   Use a microVM boundary for workloads that need stronger isolation.
-   Run guest workloads as non-root where possible.
-   Restrict guest-to-host communication.
-   Use a minimal host attack surface.
-   Keep runtime sockets and privileged APIs inaccessible to agents.

### 10.2 Authentication and authorization

-   Generate a unique identity for each agent.
-   Authenticate every gateway connection.
-   Use scoped, revocable credentials.
-   Authorize every operation.
-   Apply per-agent resource limits.
-   Separate dashboard administrator privileges from agent privileges.

### 10.3 Secrets

-   Never write plaintext passwords or API keys to ordinary logs.
-   Prefer the host OS keyring or a properly designed encrypted secret
    store.
-   Inject secrets only into the intended agent/session and only when
    needed.
-   Mask secret values in the dashboard.
-   Record access metadata without recording secret contents.
-   Support rotation and revocation.

### 10.4 Human approval

Require approval for sensitive operations, such as:

-   Payments and purchases.
-   Password or account changes.
-   Sending messages or submitting forms with external consequences.
-   Deleting important files.
-   Changing security settings.
-   Accessing especially sensitive credentials.

### 10.5 Network controls

-   Deny network access by default where feasible.
-   Add explicit allowlists for approved destinations.
-   Prevent access to host management endpoints.
-   Protect against access to cloud metadata endpoints.
-   Consider DNS and outbound traffic controls.
-   Do not assume that a VM alone prevents network-based attacks.

### 10.6 Audit events

Record metadata such as:

-   Who initiated an action.
-   Which agent and computer were involved.
-   Action type.
-   Timestamp.
-   Result.
-   Approval reference, if any.

Do not log passwords, tokens, or other secret values. Treat screenshots
as potentially sensitive data and apply configurable retention and
access controls.

------------------------------------------------------------------------

## 11. API design

The Go daemon should expose a versioned local API.

Illustrative REST endpoints:

``` text
GET    /api/v1/health
GET    /api/v1/status

POST   /api/v1/agents
GET    /api/v1/agents
GET    /api/v1/agents/{agentID}
DELETE /api/v1/agents/{agentID}

POST   /api/v1/agents/{agentID}/start
POST   /api/v1/agents/{agentID}/stop
POST   /api/v1/agents/{agentID}/restart

GET    /api/v1/computers/{computerID}
POST   /api/v1/computers/{computerID}/screenshot
POST   /api/v1/computers/{computerID}/actions

GET    /api/v1/volumes
GET    /api/v1/volumes/{volumeID}
POST   /api/v1/volumes/{volumeID}/snapshots

GET    /api/v1/agents/{agentID}/logs
POST   /api/v1/approvals/{approvalID}/approve
POST   /api/v1/approvals/{approvalID}/deny
```

WebSocket endpoint examples:

``` text
/ws/v1/events
/ws/v1/agents/{agentID}/terminal
/ws/v1/computers/{computerID}/stream
```

These are proposed contracts. Define request and response schemas,
authentication, error formats, pagination, and API versioning before
treating them as stable.

### Example event format

``` json
{
  "id": "event_123",
  "type": "computer.status.changed",
  "agent_id": "agent_001",
  "computer_id": "computer_001",
  "timestamp": "2026-11-27T10:00:00Z",
  "data": {
    "status": "running"
  }
}
```

------------------------------------------------------------------------

## 12. Database design

SQLite is sufficient for the initial local deployment.

Suggested tables:

### `agents`

-   `id`
-   `name`
-   `provider`
-   `computer_id`
-   `permission_profile_id`
-   `created_at`
-   `updated_at`

### `computers`

-   `id`
-   `runtime`
-   `runtime_instance_id`
-   `status`
-   `root_volume_id`
-   `created_at`
-   `updated_at`

### `volumes`

-   `id`
-   `computer_id`
-   `kind`
-   `path`
-   `size_bytes`
-   `created_at`

### `sessions`

-   `id`
-   `agent_id`
-   `computer_id`
-   `status`
-   `started_at`
-   `ended_at`

### `audit_events`

-   `id`
-   `agent_id`
-   `computer_id`
-   `event_type`
-   `result`
-   `metadata_json`
-   `created_at`

### `approvals`

-   `id`
-   `agent_id`
-   `action_type`
-   `status`
-   `requested_at`
-   `decided_at`

### `secrets_metadata`

Store references and metadata, not plaintext secret values.

------------------------------------------------------------------------

## 13. Go repository structure

Suggested monorepo:

``` text
lac/
├── cmd/
│   ├── lac/
│   │   └── main.go
│   └── lacd/
│       └── main.go
│
├── internal/
│   ├── agent/
│   ├── approval/
│   ├── audit/
│   ├── auth/
│   ├── computer/
│   ├── config/
│   ├── gateway/
│   ├── logging/
│   ├── metrics/
│   ├── provider/
│   │   ├── openai/
│   │   ├── claude/
│   │   ├── gemini/
│   │   └── custom/
│   ├── runtime/
│   │   ├── docker/
│   │   ├── qemu/
│   │   └── firecracker/
│   ├── secrets/
│   ├── storage/
│   └── database/
│
├── api/
│   └── openapi.yaml
│
├── web/
│   ├── src/
│   │   ├── components/
│   │   ├── features/
│   │   ├── pages/
│   │   ├── hooks/
│   │   ├── services/
│   │   └── types/
│   ├── package.json
│   └── vite.config.ts
│
├── configs/
├── deployments/
├── scripts/
├── docs/
├── go.mod
└── README.md
```

Keep packages small and organized around responsibilities. Avoid
creating empty packages for every future idea before they are needed.

------------------------------------------------------------------------

## 14. Suggested Go dependencies

  -----------------------------------------------------------------------------------------------------------
  Library                 Use                     Reference
  ----------------------- ----------------------- -----------------------------------------------------------
  Cobra                   CLI commands            https://github.com/spf13/cobra

  Viper                   Configuration           https://github.com/spf13/viper

  Bubble Tea              Optional interactive    https://github.com/charmbracelet/bubbletea
                          terminal UI             

  Firecracker Go SDK      Firecracker integration https://github.com/firecracker-microvm/firecracker-go-sdk

  Gorilla WebSocket       WebSocket transport     https://github.com/gorilla/websocket

  `creack/pty`            PTY support             https://github.com/creack/pty

  SQLite driver           Local metadata database https://github.com/mattn/go-sqlite3
  -----------------------------------------------------------------------------------------------------------

Check current maintenance, licensing, platform support, and security
status before selecting dependencies. Prefer the Go standard library
when an additional dependency is not necessary.

------------------------------------------------------------------------

## 15. Development roadmap

Build LAC in milestones. Each milestone should produce a testable
result.

### Milestone 1 --- Go CLI and daemon foundation

Tasks:

-   Create the Go module.
-   Create `cmd/lac`.
-   Create `cmd/lacd`.
-   Add Cobra commands.
-   Add configuration loading.
-   Add structured logging.
-   Add `lac version`.
-   Add `lac doctor`.
-   Start a local daemon.
-   Add a health endpoint.
-   Make the CLI communicate with the daemon.

Acceptance criteria:

-   CLI builds and runs.
-   Daemon starts and stops cleanly.
-   CLI can query daemon health.
-   Configuration errors are understandable.
-   Unit tests cover configuration and command behavior.

**Deliverable:** A working Go CLI and local daemon.

### Milestone 2 --- First Debian computer

Tasks:

-   Choose the development runtime.
-   Build or obtain a Debian guest image.
-   Start one isolated environment.
-   Create a non-root guest user.
-   Install a minimal terminal environment.
-   Install Chromium if browser use is needed.
-   Add a controlled guest command mechanism.
-   Capture a screenshot.
-   Record computer status.

Acceptance criteria:

-   One environment starts successfully.
-   LAC can execute an authorized test command.
-   LAC can capture and retrieve a screenshot.
-   The host is not exposed as the guest's unrestricted shell.

**Deliverable:** One usable Linux computer.

### Milestone 3 --- Runtime abstraction and microVM

Tasks:

-   Define runtime interfaces.
-   Implement runtime inspection and lifecycle operations.
-   Check host KVM support.
-   Prepare a Firecracker-compatible guest kernel and root filesystem.
-   Start a Firecracker microVM on a supported Linux host.
-   Restrict runtime socket access.
-   Add timeout and cleanup handling.
-   Test failure and restart scenarios.

Acceptance criteria:

-   Runtime lifecycle works through the interface.
-   Firecracker can boot the test guest on a supported host.
-   Runtime failures are reported cleanly.
-   Privileged runtime controls are not exposed to agents.

**Deliverable:** A microVM-backed computer.

### Milestone 4 --- Persistent storage

Tasks:

-   Create per-agent root and workspace volumes.
-   Attach volumes to computers.
-   Mount filesystems safely.
-   Persist browser profiles separately.
-   Add disk usage reporting.
-   Add snapshots or backup.
-   Add restore tests.
-   Define deletion and retention behavior.

Acceptance criteria:

-   A file created by an agent survives a computer restart.
-   One agent cannot access another agent's workspace by default.
-   Storage failures are reported.
-   Backup and restore are tested.

**Deliverable:** Persistent agent computers.

### Milestone 5 --- Computer Use integration

Tasks:

-   Define internal computer action types.
-   Implement screenshot capture.
-   Implement click, type, keypress, scroll, drag, and wait.
-   Validate action payloads and coordinates.
-   Add action timeouts and cancellation.
-   Integrate one provider first.
-   Return screenshots and results to the provider.
-   Add human approval for sensitive operations.

Acceptance criteria:

-   An agent can complete a simple browser task.
-   Each action is validated and auditable.
-   The feedback loop returns updated screenshots.
-   The agent cannot bypass the computer controller.

**Deliverable:** One AI agent can use one LAC computer.

### Milestone 6 --- Multi-agent gateway

Tasks:

-   Add agent registration.
-   Add authentication and scoped authorization.
-   Add session management.
-   Route each agent to its assigned computer.
-   Add WebSocket events.
-   Add provider adapters.
-   Add quotas and concurrency limits.
-   Add disconnect and reconnect handling.

Acceptance criteria:

-   Two agents can use separate computers.
-   Each agent has isolated storage and permissions.
-   Disconnecting one agent does not corrupt another's session.
-   Unauthorized operations are rejected.

**Deliverable:** Multiple connected agents.

### Milestone 7 --- React dashboard

Tasks:

-   Create React + TypeScript application with Vite.
-   Add Tailwind CSS and shadcn/ui.
-   Connect to Go REST APIs.
-   Connect to WebSocket events.
-   Build Overview page.
-   Build Agents page.
-   Build Live Computer page.
-   Build Terminal page.
-   Build Logs page.
-   Build Storage page.
-   Build Security and Settings pages.

Acceptance criteria:

-   Dashboard shows real daemon state.
-   Status changes update without manual refresh.
-   Agent lifecycle operations work through authorized APIs.
-   Logs can be filtered.
-   Sensitive values remain masked.

**Deliverable:** Local monitoring and administration dashboard.

### Milestone 8 --- Hardening and distribution

Tasks:

-   Threat-model the host/guest boundary.
-   Test authorization and isolation.
-   Add resource limits.
-   Add network restrictions.
-   Add backup and recovery.
-   Add log and screenshot retention controls.
-   Add secure local dashboard authentication.
-   Package frontend assets.
-   Build and test release binaries.
-   Write installation and recovery documentation.

Acceptance criteria:

-   Fresh installation is documented and reproducible.
-   Security checks and recovery tests pass.
-   Logs do not contain secret values.
-   A user can diagnose common host/runtime issues.

**Deliverable:** LAC v1 release candidate.

------------------------------------------------------------------------

## 16. First MVP scope

Do not implement every feature in the first version.

The first MVP should be:

**One agent + one Debian computer + terminal + screenshot + persistent
workspace.**

Checklist:

-   [ ] `lac init`
-   [ ] `lac doctor`
-   [ ] Start local daemon
-   [ ] Create one Debian computer
-   [ ] Start and stop computer
-   [ ] Connect terminal
-   [ ] Open Chromium
-   [ ] Capture screenshot
-   [ ] Execute a restricted computer action
-   [ ] Connect one AI provider
-   [ ] Complete a simple browser task
-   [ ] Restart computer
-   [ ] Verify workspace files still exist

Do not begin multi-agent orchestration until this flow works reliably.

------------------------------------------------------------------------

## 17. Testing strategy

### Go unit tests

Test:

-   Configuration parsing.
-   Agent state transitions.
-   Permission checks.
-   Action validation.
-   API request validation.
-   Storage metadata.
-   Error handling.

### Integration tests

Test:

-   CLI to daemon communication.
-   Daemon to runtime communication.
-   Computer start and stop.
-   Screenshot capture.
-   PTY sessions.
-   Volume attachment.
-   Database persistence.

### End-to-end tests

Test:

1.  Initialize LAC.
2.  Create an agent.
3.  Start its computer.
4.  Connect an agent.
5.  Perform an approved browser action.
6.  Capture the resulting screenshot.
7.  Stop and restart the computer.
8.  Verify persistent files.
9.  Confirm denied actions remain denied.

### Security tests

Test:

-   Agent-to-agent isolation.
-   Host filesystem access restrictions.
-   Unauthorized API requests.
-   Secret redaction.
-   Approval enforcement.
-   Network restrictions.
-   Resource exhaustion handling.
-   Malformed action payloads.

------------------------------------------------------------------------

## 18. Risks and design decisions

  -----------------------------------------------------------------------
  Risk                                Mitigation
  ----------------------------------- -----------------------------------
  KVM unavailable in WSL              Prototype with Docker/QEMU; test
                                      Firecracker on supported Linux

  MicroVM setup complexity            Implement one guest before
                                      multi-agent support

  Provider APIs differ                Use provider adapters and an
                                      internal action schema

  Desktop screenshot handling         Start with still screenshots; add
                                      streaming later

  Secret exposure                     Use secret references, redaction,
                                      scoped access, and approvals

  VM resource consumption             Add CPU, memory, disk, and
                                      concurrency limits

  Browser prompt injection            Treat web content as untrusted;
                                      enforce action policies outside the
                                      model

  Host compromise                     Minimize privileges and harden the
                                      host/guest boundary

  Persistent disk corruption          Use snapshots, backups, and
                                      recovery tests
  -----------------------------------------------------------------------

### Important technical distinction

Firecracker is a Linux/KVM-based microVM runtime. It is not a
general-purpose desktop virtualization product by itself. A graphical
Debian desktop requires additional guest configuration and a suitable
display/control mechanism. Prove this integration early before
committing to a complex desktop architecture.

------------------------------------------------------------------------

## 19. Learning plan

Learn only what is needed for the next milestone.

### Go

-   Go modules and packages.
-   Structs and interfaces.
-   Errors and context cancellation.
-   Goroutines and channels.
-   HTTP servers and clients.
-   JSON encoding.
-   Process management.
-   File handling.
-   Testing.
-   Cobra CLI development.

Resource: https://go.dev/learn/

### Linux

-   Filesystem and permissions.
-   Processes and signals.
-   Users and groups.
-   systemd services.
-   Networking.
-   Mounts and filesystems.
-   KVM basics.
-   Linux namespaces and cgroups.
-   Debian package management.

Resource: https://linuxjourney.com/

### Virtualization

-   Containers vs virtual machines.
-   Linux KVM.
-   Guest kernels and root filesystems.
-   Virtual block devices.
-   Firecracker lifecycle.
-   VM networking.
-   Resource isolation.

Resource: https://github.com/firecracker-microvm/firecracker

### Frontend

-   TypeScript.
-   React components and hooks.
-   Routing.
-   API clients.
-   WebSockets.
-   Tailwind CSS.
-   shadcn/ui.

Resources:

-   https://www.typescriptlang.org/docs/
-   https://react.dev/learn
-   https://vite.dev/guide/

### Computer Use

-   Screenshot and image formats.
-   Mouse and keyboard control.
-   Display servers.
-   PTY and process control.
-   Vision-capable model APIs.
-   Tool/action feedback loops.

Resource: https://platform.openai.com/docs/guides/tools-computer-use

------------------------------------------------------------------------

## 20. Definition of success

LAC will be successful when the following scenario works:

1.  The user installs LAC on a supported local Linux machine.
2.  The user creates two agent identities.
3.  LAC provisions a separate Debian computer for each agent.
4.  Both computers have separate persistent workspaces.
5.  An authorized agent connects through the LAC gateway.
6.  The agent uses its computer through a supported Computer Use
    integration.
7.  The user sees computer status, screenshots, logs, storage, and
    activity in the dashboard.
8.  Sensitive operations are controlled through permissions and human
    approvals.
9.  The user can stop and restart computers without losing persistent
    data.
10. The system can recover from expected runtime failures without
    silently weakening security.

------------------------------------------------------------------------

## 21. Recommended implementation order

My strongest recommendation is:

``` text
Go CLI
  |
Go daemon
  |
Local API
  |
One Debian environment
  |
Terminal + screenshot
  |
Persistent workspace
  |
One Computer Use provider
  |
Runtime abstraction + Firecracker
  |
Multi-agent gateway
  |
React dashboard
  |
Security hardening and release
```

The runtime abstraction should be designed early, but
Firecracker-specific complexity should not block the first working
prototype.

**Build a reliable single-agent computer first. Then turn it into a
multi-agent computer platform.**

------------------------------------------------------------------------

## 22. Official references

-   Go: https://go.dev/
-   Cobra: https://github.com/spf13/cobra
-   React: https://react.dev/
-   TypeScript: https://www.typescriptlang.org/
-   Vite: https://vite.dev/
-   Tailwind CSS: https://tailwindcss.com/
-   shadcn/ui: https://ui.shadcn.com/
-   Firecracker: https://github.com/firecracker-microvm/firecracker
-   Firecracker Go SDK:
    https://github.com/firecracker-microvm/firecracker-go-sdk
-   Debian cloud images: https://cloud.debian.org/images/cloud/
-   OpenAI Computer Use:
    https://platform.openai.com/docs/guides/tools-computer-use
-   Linux Journey: https://linuxjourney.com/

*This document is the initial project specification. Architecture, API
contracts, runtime capabilities, security policies, and dependencies
should be validated during implementation.*
