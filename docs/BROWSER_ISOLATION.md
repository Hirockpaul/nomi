# Browser isolation

Status: **implemented for Firecracker** (this document began as the design and was
then built; sections still say "design" where they describe the reasoning). Docker
mode cannot do it and keeps the existing warning. Defaults chosen for the open
questions below: the agent's own `exec` loses the display (1), downloads are off (3),
and isolation is detected by the guest image having the `browser` user (4). Question
2 was answered live: a guest process cannot reach the browser port (vsock to its own
CID returns "no such device", to CID 1 it times out; the host-only check drops any
other peer).

Verified live in a microVM: DevTools port refused, profile and cookies "Permission
denied", display "Authorization required", browser processes invisible, structured
tools (navigate, text, type, click), screenshots and the live stream work through the
browser service, and they still work after checkpoint and rollback. **Not verified:**
migrating a computer created before this change (the recursive re-owning is unit
tested only), credential injection through the browser (CA import into the browser
user's NSS database), `scripts/check-browser-isolation.sh` itself, and Docker mode
(unchanged by design).

## Problem

Inside a Firecracker computer, `init` (PID 1, root) starts `nomi-guestd serve` as the
`agent` user (uid 1000). That one process starts Xvfb and Chromium, so these all share
one uid with the agent's shell (`exec`, `terminal`):

| Reachable from `exec` today | How |
|---|---|
| Chromium DevTools | `127.0.0.1:9222` (can run any CDP command, read cookies, bypass `browser_*` policy) |
| Browser profile | `/home/agent/browser` (cookies, saved logins) |
| The display | Xvfb on `:99`; `import`, `xdotool` etc. read the screen and send input |
| The browser process | `/proc/<pid>` (same uid: environ, memory) |

So `browser_*` policy and approvals only govern the structured tools while `exec` is
allowed. Closing only the DevTools port would leave the other three open, so this is
one change, not four.

## Key constraint

Anything the guest agent can do, an `exec` shell can do too, because they are the same
uid. So the policy-checked path to the browser must not go through the guest agent or
any unix socket the agent uid can open. It must be reachable **only from the host**.

## Design

1. **New user** `browser` (uid 1001) in the guest image. `init` starts a new process,
   `nomi-guestd browser` (the **broker**), as uid 1001, next to `serve` (uid 1000).
2. **Broker owns Xvfb and Chromium.** It starts both, supervises them (the code now in
   `serve()`), and is the only process that talks to Chromium.
3. **No DevTools port.** Chromium runs with `--remote-debugging-pipe` (file
   descriptors 3 and 4, NUL-framed JSON) instead of `--remote-debugging-port`. The
   CDP client in `internal/guest/browser.go` becomes transport-agnostic: it uses
   `Target.createTarget` / `Target.attachToTarget` with `flatten: true` and a
   `sessionId`, not `/json/list` and a per-page WebSocket.
4. **Host-only channel.** The broker listens on its own vsock port
   (`VsockBrowserPort`) and **accepts only peer CID 2 (the host)**. The Firecracker
   runtime dials that port (through the same VMM unix socket mapping as the control
   port) for `browser_*` and screen requests. The guest agent is out of the path.
   `validateURL` and the action limits move into the broker.
5. **X access by cookie.** Xvfb starts with an auth file (no `-ac`), readable only by
   uid 1001, `-nolisten tcp`. The agent uid cannot connect, so `import`/`xdotool` fail.
   The broker captures screenshots and the live MJPEG stream itself; `/v1/screen` and
   `Runtime.Screenshot` are served by the broker over the same host-only channel.
6. **Profile ownership.** `/home/agent/browser` becomes `browser:browser` mode 0700.
   On boot, `init` re-owns it once (marker file) so existing computers and old
   checkpoints migrate; ownership then rides along in VM snapshots.
7. **Hide the process.** Mount `/proc` with `hidepid=2` so the agent uid cannot list or
   read Chromium's processes.
8. **Policy warning.** `Runtime.Capabilities()` gains `BrowserIsolated`; `nomi policy
   set` stops warning about `exec` next to `browser_*` limits when it is true.

## What this does not fix

- A guest kernel exploit (same as any Firecracker guest boundary).
- **GUI programs started from `exec`** lose the display: `DISPLAY=:99` is no longer
  usable by the agent. This is a behaviour change (open question 1).
- Docker mode: unchanged and still warned about.
- Browser content is still untrusted (prompt injection through pages is a separate
  problem).

## Open questions (need a decision before building)

1. Is it acceptable that the agent's own `exec` can no longer draw on the display? The
   alternative is a second, agent-owned Xvfb, which is more moving parts.
2. Does the guest kernel allow a guest process to connect to its own vsock listener
   (`VMADDR_CID_LOCAL`)? The CID-2 check handles it either way, but the live test must
   confirm the agent uid cannot reach the broker port.
3. Downloads: Chromium (uid 1001) cannot write to the agent's workspace. Either
   downloads are disabled (current tools do not use them) or a one-way `downloads/` dir
   is added.
4. Image change: needs the `browser` user and `xauth` in `deployments/guest/Dockerfile`;
   old guest images keep the old behaviour, so `BrowserIsolated` must be decided at
   runtime from the guest, not assumed.

## Plan (one PR each, each testable)

1. **(Done, PR "CDP over a pipe")** **CDP over a pipe**, still one user. Caveat found while building it: because the guest agent shares the `agent` uid with `exec`, a shell can still open the pipe through `/proc/<pid>/fd`; only the separate user and `hidepid` (steps 2 and 4) close that. Refactor `browser.go` to a pluggable transport,
   switch Chromium to `--remote-debugging-pipe`, keep all current tests passing. This
   alone removes the TCP port but not the file or display access.
2. **Broker + `browser` user + host-only vsock port.** Move Chromium and the browser
   actions into the broker; Firecracker runtime routes `browser_*` to it. Unit tests:
   CID check, framing, action limits.
3. **X auth and screen through the broker.** Move screenshots and the live stream.
4. **Ownership migration, `hidepid`, capability flag, warning change**, docs.
5. **Acceptance script** run inside a real microVM.

## Acceptance check (inside a Firecracker computer, as `exec`)

Each must fail or return nothing; the structured browser tools must still work:

```text
curl -m2 http://127.0.0.1:9222/json/version      # connection refused
ls /home/agent/browser                           # permission denied
ls /home/agent/browser/Default/Cookies           # permission denied
import -window root /tmp/x.png                   # cannot open display
ps aux | grep -i chrom                           # no browser processes shown
# a vsock connect to the broker port from the guest                      # refused
```

And from the host: `browser_navigate`, `browser_text`, `browser_click`, `browser_type`,
screenshot and the live stream work; a logged-in cookie survives checkpoint and
rollback; an old computer (browser dir owned by `agent`) boots and is migrated.
