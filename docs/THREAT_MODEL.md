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
- **Secrets at rest are plaintext files** protected by OS permissions, not
  encrypted, and the proxy container can read the whole secrets directory. Anyone
  with your OS account can read them. (A keyring-backed store is future work.)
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
checkpoints, start/stop/restart computers, and approve/deny requests. It cannot
exec, read or write files, drive the browser, roll back, change policy, or
create/delete agents. Residual risk: anyone holding the token (it is in
`~/.nomi/dashboard-token` and in the link `nomi dashboard` prints) can approve
pending requests, so treat the link like a password, and do not share screenshots
of it. Approval decisions are audited as `admin`.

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

## Known limits (read these)

- **No authentication of the actor.** By decision, single-computer Docker mode
  has no agent tokens. `X-Nomi-Actor: agent` is set by `nomi mcp`; it is not a
  credential. Any process running as the same OS user can reach the socket and
  call the API *as admin* (which skips agent policy). Do not run untrusted code
  as your user on the host. Real separation needs per-agent credentials (needed
  for multi-agent, TCP, or remote use).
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

Direct internet is unreachable; empty allowlist denies everything; allowlist
changes apply live; wrong port and non-listed hosts are blocked; 169.254.169.254
and `host.docker.internal` are blocked even when allowlisted; agent A cannot reach
agent B's proxy port or resolve B; agents get 403 on every admin endpoint; denied
commands never reach the guest; approvals can be approved or denied exactly once;
secrets are absent from the log; a modified, deleted or reordered audit event
stops the daemon; malicious checkpoint archives cannot write outside the
workspace.
