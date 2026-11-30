# AGENTS.md

Guidance for AI coding agents working in this repository.

## Project

**Nomi** (spec working name: LAC, "Local Agent Computer") is a local-first runtime that gives AI agents isolated, persistent Debian computers. Core pitch: persistent, reversible (checkpoint/rollback), approval-gated, and credential-blind for the agent.

Nomi is infrastructure, not an AI model.

Status: **Milestones 1-6 done plus the Security Hardening & Recovery milestone (authenticated mode with admin sessions and per-agent tokens, encrypted secret vault, encrypted backup/restore, adversarial tests, dashboard logic tests, CI) plus credential injection (CLI, daemon, Docker computer, guest agent, MCP server, checkpoint/rollback, policy/approvals/egress proxy/audit, web dashboard). Firecracker runtime works end to end (verified live on a real microVM; see `docs/FIRECRACKER.md` for results, bugs found and limits, notably expensive checkpoints). Interactive terminal (CLI) and web monitoring page done.** Do not describe planned features as implemented.

## Source documents

- `NOMI_Project_Specification.md`: **current spec (v2)**. Source of truth.
- `LAC_Improved_Idea.md`: rationale behind the v2 changes.
- `LAC_Project_Specification.md`: original spec. Reference only; do not edit.
- Name is decided: **Nomi**. Binaries are `nomi`, `nomid`, `nomi-guestd`; data dir `~/.nomi`. (Older docs say LAC/`lac`/`lacd`.)

## Stack

- Go: CLI (`cmd/nomi`), daemon (`cmd/nomid`), guest agent (`cmd/nomi-guestd`), `internal/*` packages.
- CLI: Cobra. Config: small YAML loader or Viper.
- DB: SQLite via pure-Go `modernc.org/sqlite` (no cgo).
- Frontend (later milestone): TypeScript, React, Vite, Tailwind, shadcn/ui, in `web/`.
- Runtimes behind one Go interface: Docker (dev mode, trusted agents only), then Firecracker (needs KVM).
- Guest: Debian, non-root user, guest control service `nomi-guestd` over vsock/unix socket (no SSH).

## Architecture rules (do not violate)

1. Agents never touch the host directly. All agent requests go through the gateway, which authenticates, authorizes, and validates before reaching the computer controller.
2. The daemon is the only orchestrator. The CLI is a thin client of the local API; no orchestration logic in CLI commands.
3. Runtime-specific code stays inside `internal/runtime/<name>`. Provider-specific code stays inside `internal/provider/<name>`. Neither may bypass policy checks.
4. Agent identity and computer are separate concepts; a computer can be recreated without losing the agent.
5. Prefer MCP as the agent interface; action surface tiers: shell/files, then structured browser (CDP), then pixel GUI as fallback.
6. Policy and approval enforcement live outside the model and outside the guest.

## Security requirements

Decision history (user): the original single-Docker-computer API needed **no authentication**, gated only by the owner-only unix socket. That is now **legacy mode**, still the default until `nomi admin init` is run. The user then decided (Security Hardening & Recovery milestone) on: separate administrator identity, a restricted per-agent credential for each MCP agent, `X-Nomi-Actor` never trusted as authentication, approvals via dashboard + CLI, daemon as its own OS user in production, encrypted secrets, encrypted backups with a human-held key, and that authentication, key management and backup recovery must work together (restore on a new machine recovers the encryption key from the backup key alone). All implemented except as noted below.

- Never log secrets, tokens, or passwords. Redact in logs, errors, and audit events.
- Default-deny network; all egress through the controlled proxy.
- Validate every action payload (type, coordinates, size, timeout).
- Local API: unix socket or 127.0.0.1 with token; reject browser-origin requests.
- Treat web content and screenshots as untrusted and potentially sensitive.
- Sensitive actions (payments, account changes, external messages, destructive deletes, security setting changes) require human approval.
- Do not claim Docker mode is a strong isolation boundary.

## Development workflow

- Build milestone by milestone (see roadmap in `NOMI_Project_Specification.md`, section 14). Each step must be demoable and tested before the next.
- Do not start multi-agent, dashboard, or Firecracker work before the single-agent flow works: one agent, one Debian computer, terminal, screenshot, persistent workspace, rollback.
- Do not create empty packages for future ideas.
- Check maintenance, licence, and security status before adding a dependency; prefer the standard library.
- Keep changes small and focused; include tests with behaviour changes.

## Commands

Go is installed at `~/.local/go/bin` (on PATH via `~/.zshrc`). Module path is `github.com/Hirockpaul/nomi`.

```bash
go build -o bin/ ./cmd/nomi ./cmd/nomid
go test ./...
go vet ./...
gofmt -l .
```

Install: `scripts/install.sh [--check|--smoke|--no-start|--prefix DIR|--data-dir DIR|--runtime auto|docker|firecracker|--service|--require-signature]` (a fresh install defaults to Firecracker when /dev/kvm is usable, else Docker; an existing install keeps its runtime; `--service` installs `deployments/systemd/nomid.user.service` as a systemd user unit; it checks the installed Go against go.mod and says what to do under GOTOOLCHAIN=local) (idempotent; builds, links `nomi`/`nomid` into `~/.local/bin`, starts the daemon, verifies; never runs `admin init`, `secret init` or `backup init`). The agent skill that drives it is `skills/install-nomi/SKILL.md` (kept outside `.claude/`, which is git-ignored). `--release [vX.Y.Z]` installs prebuilt binaries (checksum-verified against the release `SHA256SUMS`) and pulls `ghcr.io/hirockpaul/nomi-guest:<tag>` instead of building; `.github/workflows/release.yml` publishes those on a `v*` tag (tests, linux amd64/arm64 binaries with the version injected via `-X .../internal/version.Version`, multi-arch guest image, GitHub release). **No release has been published yet, so `--release` has only been tested against a local fake release (checksum good/bad, missing release) and not the real ghcr pull; the workflow is validated as YAML and its build commands were dry-run locally, but it has never run on GitHub.** `--release` also verifies the sigstore signature of SHA256SUMS when `cosign` is installed (the release workflow signs it keylessly; **never run for real, so the verify path is untested**). Tested on this machine: the runtime choice (fresh/auto, explicit docker, refuses to migrate existing computers) against a stubbed Firecracker installer, the `--service` flow against a fake `systemctl` plus `systemd-analyze --user verify` on the unit (**not started under real systemd**), the Go version matrix with a fake `go`, `--check`, a simulated Docker failure, a full install plus `--smoke` against a running daemon, and an install that starts a fresh daemon. Not tested: a machine without Go or Docker installed, or macOS.

Run: `./bin/nomid &` then `./bin/nomi status`. Use `--data-dir <tmp>` for throwaway state.

Guest image (needed once, and after changing `cmd/nomi-guestd`): `./scripts/build-guest-image.sh` (builds `nomi-guest:dev`).

Implemented:
- M1: `nomi version|init|doctor|status`, `nomid` unix-socket API, config, Origin-header rejection.
- M2: `nomi agent create|list|inspect|start|stop|restart|delete [--purge]`, `nomi exec <agent> -- <prog> [args]` (no shell), `nomi screenshot <agent>`. Runtime interface + Docker runtime (`internal/runtime`), agent manager (`internal/agent`), guest agent over a unix socket inside the container reached via `docker exec` (`internal/guest`, `cmd/nomi-guestd`).
- Containers: `--network none`, `--cap-drop ALL`, `no-new-privileges`, pids/memory/cpu limits, non-root host uid, persistent workspace + browser dirs under `~/.nomi/agents/<name>/`. `delete` keeps files unless `--purge`.

- M3: `nomi mcp <agent> [--start]` is an MCP server over stdio (hand-written JSON-RPC, protocol 2025-06-18 with fallbacks). Tools: `exec` (command via `sh -c`, or `argv`), `read_file`, `write_file`, `list_files`, `screenshot`, `browser_navigate|text|click|type`. Browser uses Chromium DevTools (loopback :9222 in the guest) via `coder/websocket`; URL schemes limited to http/https/file/data/about. File tools are confined to the workspace (lexical + symlink checks). Use with Claude Code: `claude mcp add nomi -- nomi mcp <agent> --start` (daemon must be running).

- M4: `nomi checkpoint <agent> [name] [--note]`, `nomi checkpoints <agent>`, `nomi rollback <agent> <cp> [--no-backup]`, `nomi checkpoint-delete <agent> <cp>`. A checkpoint = Docker image of the computer's own disk (`nomi-ckpt/<agent>:<id>`, via `docker commit`) + gzip tar archives of workspace and browser profile (`~/.nomi/checkpoints/<agent>/<id>/`), taken while the container is paused so they are consistent. Rollback validates and stages everything first (a bad checkpoint changes nothing), takes an automatic `pre-rollback-*` safety checkpoint (so rollback can be undone), then swaps files and recreates the container; a running computer is restarted. `agent delete` keeps checkpoints, `--purge` removes them and their images. `nomi agent inspect` shows disk usage. Per-agent mutex serializes lifecycle/checkpoint/rollback. MCP exposes `checkpoint` and `list_checkpoints` only; rollback is human-only until approvals exist (M5). Code: `internal/storage`, `internal/agent/checkpoint.go`, `Runtime.Snapshot/Restore/Pause/Resume`.
- Containers get a stable hostname (`nomi-<agent>`) and `nomi-guestd` clears stale Chromium profile locks before each browser launch (a restored profile otherwise leaves Chromium with no window).

- M5: **Policy** (`internal/policy`): per-agent YAML in `~/.nomi/policies/<agent>.yaml`, default-deny `actions`, `exec.allow/deny` globs, `network.allow/ports`, `approval_required` (`action` or `action:pattern`); `nomi policy show|set <agent> -f file` (network rules apply live); example in `configs/policy.example.yaml`. **Guard** (`internal/guard`) is the single choke point: policy -> optional human approval -> audit, fail-closed. The MCP server calls the API with `X-Nomi-Actor: agent` (policy applies; admin endpoints refused); the CLI is `admin` (audited, not restricted). **Approvals** (`internal/approval`): `nomi approvals list|watch`, `nomi approve|deny <id>`; calls block until decided or `approval_timeout_sec` (default 120). **Audit** (`internal/audit`): `~/.nomi/audit.log`, hash-chained, redacted; `nomi audit [--agent X] [-n N] [--verify]`; `nomid` refuses to start if the chain is broken. **Egress** (`internal/egress`, `cmd/nomi-egress`): one `--internal` Docker network per agent (`nomi-net-<agent>`), a single `nomi-egress` proxy container attached to each, per-agent listener bound inside the agent's subnet, default 80/443 only, blocks private/loopback/link-local/metadata ranges after DNS, rules in `~/.nomi/egress/rules.json`, events tailed into the audit log. MCP gained `rollback` (needs approval by default). Config: `egress` (default true), `approval_timeout_sec`. Threat model: `docs/THREAT_MODEL.md` (read its Known limits).

- M6: **Dashboard** (`web/` React+TS+Vite+Tailwind v4, plain Tailwind components, no shadcn; Go side `internal/dashboard`). `nomid` serves it on `127.0.0.1:<dashboard_port>` (default 7878, 0 disables); `nomi dashboard` prints/opens the sign-in link (`/login?token=...`, token in `~/.nomi/dashboard-token`, mode 0600, stable across restarts). Shows agent tabs, the live screen (streamed, see **Live screen stream**; falls back to a 2 s screenshot poll), approvals with Approve/Deny buttons (1.5 s poll, tab title shows the count), activity timeline from the audit log (filterable), start/stop/restart, checkpoints, disk usage. Build: `./scripts/build-web.sh` (npm build, copies into `internal/dashboard/dist`, which is `go:embed`ded; a placeholder page is committed so Go builds without Node), then rebuild `nomid`. Dev: `cd web && npm run dev` (watch build) with `NOMI_DASHBOARD_DIR=$PWD/dist nomid` to serve from disk. **Security** (the earlier "no auth" decision covered the unix socket only; a browser-reachable TCP port needs more): secret-token session cookie (HttpOnly, SameSite=Strict), exact `Host` allowlist (DNS rebinding), same-origin `Origin`/`Sec-Fetch-Site` checks (CSRF), CSP + no-store headers, and a route allowlist so the dashboard can NOT exec, touch files, roll back, edit policy, or create/delete agents. Admin screenshot/list_checkpoints calls are not audited (the dashboard polls them); agent calls still are.

- **Credential injection**: `nomi secret set|list|delete` (value via hidden prompt/pipe/`--from-file`; stored in `~/.nomi/secrets/`, 0600, never returned by the API; `delete` refuses if a policy uses it unless `--force`). Policy `network.inject: [{host, header, value: "Bearer {{secret:NAME}}"}]` (host must be listed exactly in `allow`; `nomi policy set` refuses unknown secrets). For those hosts only, `nomi-egress` terminates TLS with a leaf cert from a per-agent CA (`~/.nomi/egress/ca/<agent>/ca.{crt,key}`; only `ca.crt` is mounted into the guest at `/etc/nomi-ca/ca.crt`), sets the header (overriding the agent's), re-encrypts to the real server with normal verification, scrubs reflected credentials from response headers, refuses Host mismatch (421) and `Upgrade` (501), fails closed with a generic 502 if a secret is missing/tainted. `nomi-guestd` builds a CA bundle + env vars (`SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`, `GIT_SSL_CAINFO`, `PIP_CERT`, `NODE_EXTRA_CA_CERTS`) and imports the CA into Chromium's NSS db (needs `libnss3-tools`, in the image). Code: `internal/secrets`, `internal/egress/{ca,intercept}.go`, `internal/guest/ca.go`. Rebuild the guest image after pulling this. Agents created before this feature must be recreated. See `docs/THREAT_MODEL.md` for limits (plaintext at rest, header-echo in bodies, agent can still *use* the credential).

- **Firecracker runtime** (`runtime: firecracker`, `internal/runtime/firecracker`, `docs/FIRECRACKER.md`): microVM per computer, no network device, vsock only; the egress proxy runs inside `nomid` and is reached over a unix socket the VMM maps from the guest's vsock port. Data on VM disks (`Runtime.Capabilities().HostVolumes == false`, so the manager skips host dir archives); `Runtime.Purge` exists for this. `nomi-guestd init` is PID 1 in the VM. Install with `scripts/install-firecracker.sh`. Verified live: boot 1.5 s, exec/files/screenshot/Chromium/MCP, egress + credential injection over vsock, graceful stop, checkpoint/rollback, delete/recreate/purge. Root disk is ONE shared read-only base per guest image + a per-computer overlay layer on the data disk (init does a two-stage overlay root with pivot_root), so creating a computer is instant and a checkpoint is just its small data disk (0.3 s, ~12 MB). Snapshots pin their base; unreferenced bases are pruned; the overlay layer is discarded if the computer boots on a different base. Setup: `scripts/install-firecracker.sh`, KVM group, `runtime: firecracker`.

- **Interactive terminal**: `nomi terminal <agent>` (humans only; needs a real TTY; exit code of the shell becomes nomi's exit code; Ctrl-C/resize/UTF-8 work). Path: CLI -> daemon WebSocket `GET /ws/v1/agents/{name}/terminal?cols&rows&term` on the unix socket (binary messages = terminal bytes, text JSON = `{"type":"resize"|"exit"}`; admin-only, refused for `X-Nomi-Actor: agent` and browser origins, all errors returned as plain HTTP before the upgrade; max 4 per agent) -> `Runtime.Stream` -> guest `POST /v1/pty` (HTTP Upgrade `nomi-stream`, then frames `[type:1][len:4][payload]`: data/resize/exit; max 8 per computer, bash on a PTY via `creack/pty` as the agent user in the workspace, same env as exec incl. proxy vars). Docker reaches it via `docker exec -i ... nomi-guestd stream pty <query>` (prints `OK`/`ERR <status> <msg>` then raw frames; no `-t`), Firecracker via the vsock connection. Closing the stream (or killing the user's `nomi`) hangs up the shell and its jobs. Each session is audited as `terminal` opened/closed with the duration; keystrokes/output are never recorded. The dashboard refuses `/ws/` (no browser shell). Code: `internal/guest/{frames,stream,pty}.go`, `internal/api/terminal.go`, `internal/client/terminal.go`, `cmd/nomi/terminal.go`.

- **Live screen stream**: the dashboard shows the computer's whole display (Xvfb, so browser tabs and chrome included) as an MJPEG stream, about 5 fps by default (`fps` 1-10, `quality` 10-90, about 25 KB per frame). Path: `GET /api/v1/agents/{name}/screen` (admin-only, refused for `X-Nomi-Actor: agent`; `multipart/x-mixed-replace`, shown by a plain `<img>`; the boundary is sent after each picture so every frame appears at once; max 4 per agent; errors are plain HTTP before the stream starts) -> `Runtime.Stream(.., "screen")` -> guest `POST /v1/screen` (HTTP Upgrade `nomi-stream`, then `FrameImage` frames, max 4 MiB each vs 64 KiB for terminal frames; max 4 per computer). The guest runs `import -window root -quality Q jpeg:-` (about 90 ms) per tick, skips pictures identical to the last one (a keepalive picture goes out every 3 s) and stops when the viewer leaves or 10 captures in a row fail. Read-only: nothing the viewer sends is acted on. Like admin screenshots, live views are not audited. The dashboard allows only `GET .../screen`; `web/src/components/Screen.tsx` uses it first and falls back to polling on error, and pauses it while the tab is hidden. It is the whole display, not the CDP screencast (that would show one tab only). Code: `internal/guest/screen.go`, `internal/api/screen.go`, `Manager.OpenScreen`. Verified live in a real Chromium (5.0 fps at fps=5, 8.8 fps at fps=10 with a ticking page); rebuild the guest image and restart `nomid`, and recreate existing computers (`agent delete` then `create`, files are kept) to get it.
- **Monitoring page** (dashboard tab "Monitor", `#monitor`): window filter (15 min / 1 h / 6 h) above everything; KPI tiles (computers running, approvals waiting, blocked, host memory, disk free, audit chain); host CPU and memory lines; per-computer CPU and memory lines (a computer keeps its series color for as long as it exists; max 4 charted); stacked activity columns (agent / admin / network) and a Blocked column chart (status color + icon + label); per-computer table with memory meters; folded table of blocked actions and decisions. Every chart has a Table view, a crosshair/tooltip and arrow-key focus; refetch keeps the previous frame (opacity) instead of flashing. Backend: `internal/metrics` (5 s sampler of /proc host CPU/memory/load + disk of the data dir + `Runtime.Stats` per computer, 6 h in-memory ring, server-side downsampling to buckets), `GET /api/v1/monitor?window=900|3600|21600` (admin-only; on the dashboard route allowlist), `Runtime.Stats` (Docker: `docker stats --no-stream`; Firecracker: the VMM process's /proc CPU ticks and RSS). Audit-derived parts (activity buckets, notable events, totals) are cached 5 s, chain verification 60 s, per-computer disk 60 s. Colors: categorical slots 1-4 dark steps validated with the data-viz validator against the real card surface (#0a1022): worst adjacent CVD 8.4, normal vision 19.8, contrast >= 3:1; status colors always have an icon + label. Agent name `egress` is reserved (it is the proxy container's name).

- **Security Hardening & Recovery** (read `docs/THREAT_MODEL.md` sections "Identity and authority", "Secret storage", "Backups" first):
  - **Auth** (`internal/auth`, `internal/api/identity.go`, `cmd/nomi/{auth,session}.go`): `nomi admin init|passwd`, `nomi login|logout|whoami`, `nomi agent token create|list|revoke <agent>`. Modes: *legacy* (no `auth/admin.json`; header honoured; daemon logs a warning, `nomi status` prints WARNING) and *required* (every request needs `Authorization: Bearer`; `X-Nomi-Actor` ignored). Admin sessions `nmi_s_...` (in memory; 15 min idle / 8 h absolute; argon2id passphrase; 5 failures/min lockout). Agent tokens `nmi_a_...` (sha256 stored in `auth/tokens.json`; one computer; shown once). CLI stores its session in `$XDG_RUNTIME_DIR/nomi/session-<hash>` (or `NOMI_SESSION`) and prompts for the passphrase when the daemon asks (`newClient(cfg)` in `cmd/nomi/session.go`; use it for every admin command). `nomi mcp <agent>` takes `NOMI_AGENT_TOKEN` or `--token-file` (no `--start`; refuses to run header-only against an authenticated daemon). Dashboard: in authenticated mode sign in with the passphrase at `/login` (cookie = session token, forwarded as Bearer; the file link is refused); legacy mode keeps the `nomi dashboard` link flow. `--socket`/`NOMI_SOCKET` lets the CLI reach a daemon owned by another OS user. Config `socket_group` (0660 + chgrp; daemon refuses without an admin passphrase). `deployments/systemd/nomid.service` + `scripts/install-service.sh` run the daemon as its own `nomi` user: **written, not tested on a real systemd host**.
  - **Secrets vault** (`internal/secrets/{vault,service,keyring,ramdir_linux}.go`): `nomi secret init|status|keyring on|off|passwd|recovery-rotate`, `nomi unlock [--recovery]`, `nomi lock`. AES-256-GCM sealed files `secrets/vault/NAME.sealed` (name authenticated), master key wrapped by passphrase slot (argon2id) + recovery slot in `secrets/keys.json`; unlocked key in daemon memory only (optional OS keyring via `secret-tool`: **untested on this machine, fake-keyring test only**). Decrypted copies for the egress proxy are staged on tmpfs (`$XDG_RUNTIME_DIR/nomi-<uid>-<hash>/secrets`, startup refuses non-RAM), wiped on lock/stop; the proxy always mounts that directory (`Service.ProxyDir()`). Locked => injection fails closed. `secret init` migrates plaintext files.
  - **Backups** (`internal/backup`, `internal/api/backup.go`, `cmd/nomi/backup.go`): `nomi backup init|create|list|verify <file>|restore <file> [--to DIR] [--dry-run]`. Encrypted to a public key on the machine; the private backup key (`NBK-...`) is shown once and must be kept off-machine. Config: `backup_dir`, `backup_external`, `backup_keep_last` (7), `backup_keep_days` (30), `backup_interval_hours` (0 = manual). Running computers are frozen (`Manager.Quiesce`) while files are read. The vault master key rides inside the encrypted archive so the backup key alone restores everything (restore, which is offline and CLI-only by design, asks for a new secrets passphrase and prints a new recovery key). Live-verified end to end (create, external copy, corruption and wrong-key detection, restore into a new data dir with a second daemon, vault unlock with the new passphrase, workspace and audit chain intact).
  - **Tests**: `internal/*/adversarial_test.go` (policy bypass catalogue, internal-address spellings, 20k generated paths vs workspace confinement), `web/` logic tests with Node's built-in runner (`cd web && npm test`; no component tests, no browser tests), CI in `.github/workflows/ci.yml` (not yet run on GitHub). See `docs/PRODUCTION_READINESS.md` for what is and is not production-ready.

Known gaps / notes:
- Files are text-only (UTF-8, 1 MiB). MCP is stdio only; no HTTP transport yet. The terminal is CLI-only by design (no browser terminal in the dashboard).
- Browser tools act on the first page tab; no tab management, no pixel click/type tools yet (add `computer_action` if a provider loop needs it).
- State still lives in Docker labels plus files under `~/.nomi` (no SQLite yet; audit is a JSONL file).
- Checkpoints are not size-limited and there is no retention policy or free-space check yet; archives use disk proportional to workspace size, and each checkpoint also keeps a Docker image layer.
- Chromium needs a few seconds after `start`; an immediate screenshot can be black.
- Chromium runs with `--no-sandbox` (Docker dev mode only).
- Guest network: with `egress: true` (default) each agent has an isolated internal network and only the egress proxy as a route out; with `egress: false` there is no network. Credential injection is implemented (see M7 above); secrets at rest are plaintext 0600 files until `nomi secret init` seals them.
- Dashboard UI: rendered and inspected in a real Chromium (inside a container, replaying captured real API output), server side verified with curl and Go tests. No automated tests for the React code yet.
- MCP-to-daemon authentication exists (agent tokens) but is opt-in: until `nomi admin init` the daemon is in legacy mode (see docs/THREAT_MODEL.md).

Frontend (in `web/`): `npm install`, `npm run dev`, `npm run build`, `npm test`, `npm run typecheck`.

## Conventions

- Go: standard layout, `context.Context` first parameter, wrap errors with `%w`, structured logging, table-driven tests.
- API: versioned under `/api/v1`, WebSocket under `/ws/v1`; define schemas in `api/openapi.yaml` before treating endpoints as stable.
- Commit messages: short imperative summary; explain why in the body when non-obvious.

## Before you finish a task

- Run the tests and linters that exist; report failures honestly.
- State what was and was not verified.
- Update this file if you change commands, layout, or architecture rules.
