# LAC — Improved Idea (review of LAC_Project_Specification.md)

The original spec is solid on structure and security instincts. The main problems are **positioning, scope, and a few technical choices**. This document keeps the vision and sharpens it.

---

## 1. Sharper positioning

**Original:** "Infrastructure and control plane for agent computers."
That describes a category that already has players (E2B, Daytona, Docker sandboxes, Fly Machines, Anthropic/OpenAI reference computer-use environments). "Isolated Linux box for agents" alone is not a reason to choose LAC.

**Improved pitch:**

> **LAC is a local-first, persistent, *reversible* computer for AI agents. Every agent gets its own Debian machine with a checkpoint/rollback button, a human-approval gate, and credentials the agent can never see.**

Differentiators to build the product around:

| Differentiator | Why it matters |
|---|---|
| **Checkpoint / rollback** ("undo the agent") | Agents make mistakes; instant restore makes autonomy safe. Firecracker snapshots (and Docker commit / btrfs/qcow2 snapshots earlier) make this cheap. |
| **Credential-blind agents** | An egress proxy injects API keys/cookies into outbound requests. The agent never holds the secret, so prompt injection can't exfiltrate it. |
| **Session replay** | Timeline of screenshots + actions + approvals, exportable. Debugging and trust. |
| **Local-first, one binary** | `lac up` and it works. No cloud account. |
| **MCP-native** | Works with any MCP-capable agent on day one. |

## 2. Change the agent interface: MCP first, not provider adapters

The spec plans per-provider adapters (OpenAI, Claude, Gemini). Those APIs change often and each costs maintenance.

- Expose LAC as an **MCP server** (tools: `exec`, `read_file`, `write_file`, `browser_*`, `screenshot`, `computer_action`, `checkpoint`, `rollback`). Claude, Cursor, many OpenAI/Gemini clients and custom agents can connect with no adapter.
- Keep a thin **computer-use adapter** only for providers whose native computer-use loop you want (start with one).
- Keep the internal action schema and policy engine as the single choke point, as the spec already says.

## 3. Don't make pixels the primary surface

The spec centers on screenshot → click → screenshot. That is the slowest, most expensive, least reliable way for an agent to work. Use a **tiered action surface**:

1. **Shell + files** (PTY, `exec`, file read/write): cheap, deterministic. Covers most coding/ops tasks.
2. **Structured browser** (Chromium via CDP/Playwright: DOM, accessibility tree, text extraction, navigation): far more reliable than clicking coordinates.
3. **Pixel GUI** (screenshot, click, type): fallback for apps with no better interface.

This also lets the MVP drop Xfce entirely: Xvfb + Chromium is enough for tiers 2 and 3.

## 4. Technical corrections and upgrades

| Spec says | Suggest | Reason |
|---|---|---|
| `mattn/go-sqlite3` | `modernc.org/sqlite` (pure Go) | No cgo; easy cross-compiling and a truly single static binary. |
| Gorilla WebSocket | `coder/websocket` (or gorilla, verify maintenance status) | Verify maintenance before committing, as the spec itself advises. |
| "Docker as dev runtime" | Label it **dev mode: trusted agents only** | A container shares the host kernel. Do not market it as isolation. |
| Guest control mechanism unspecified | **`lac-guestd`** inside the guest, reached over **vsock** (Firecracker) or a unix socket/exec (Docker) | No SSH, no network path to the guest control plane. One protocol (gRPC or JSON-RPC) for both runtimes. |
| "KVM unavailable in WSL" | **Check first**: `ls -l /dev/kvm`. Recent WSL2 kernels on Windows 11 often support nested virtualization. | Might allow Firecracker locally and remove a whole risk row. |
| Persistence = rootfs files | Treat **rootfs read-only base + per-agent writable layer** | Cheap provisioning, cheap reset, clean upgrade path for the base image. |
| Screenshots only | Add **idle reaping** (auto-pause idle computers) | Local machines have limited RAM; this keeps multi-agent usable. |

## 5. Security additions

The spec's security section is good. Add:

- **A written threat model before Milestone 3**, not in hardening. Define attackers: malicious web page (prompt injection), compromised agent, buggy provider adapter, local non-admin user.
- **Egress proxy as the only network path** (default-deny, allowlist, DNS controlled, cloud-metadata and host ranges blocked). Doubles as the credential injector and as an audit source.
- **Declarative policy file** per agent, e.g.:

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
- **Trust labeling**: content from the web or files is untrusted. Approval prompts show *what the agent saw* that led to the action.
- **Local API hardening**: bind to unix socket or 127.0.0.1 with a random token; reject browser-origin requests (DNS-rebinding/CSRF against the local dashboard is a real risk).
- **Tamper-evident audit log** (hash-chained) so an agent that gains guest access cannot rewrite history.

## 6. Re-scoped roadmap (demo-driven)

The original has 8 milestones and the dashboard is 7th. Reorder so each step is a demo you can show.

| # | Milestone | Demo |
|---|---|---|
| 0 | **Spike (1–2 days)**: Docker container with Xvfb + Chromium, a script takes a screenshot via `docker exec`. Run `ls /dev/kvm`. | "It sees a screen." |
| 1 | CLI + daemon + SQLite + health | `lac doctor`, `lac status` |
| 2 | One Debian computer (Docker runtime) + `lac-guestd` + `lac exec` / `lac terminal` | Shell into an agent machine |
| 3 | **MCP server** with `exec`, files, `screenshot`, browser tools | Claude/another MCP client works inside the box |
| 4 | **Persistence + checkpoint/rollback** | Agent breaks things, you rollback in one command |
| 5 | **Policy engine + approvals + egress proxy** (CLI approvals first) | Agent blocked from a domain; asks before deleting |
| 6 | Minimal web UI: live screenshot, action timeline, approve/deny buttons | The replay/approval experience |
| 7 | Firecracker runtime behind the existing interface | Same demos, stronger isolation |
| 8 | Multi-agent, quotas, remaining dashboard pages | Two agents side by side |
| 9 | Hardening, packaging, docs | v1 RC |

Key change: **security features (policy, approvals, proxy) and the unique feature (rollback) land before the full dashboard and before multi-agent.** Firecracker comes after the product already works.

## 7. Revised MVP checklist

One agent + one Debian computer, with the differentiators already visible:

- [ ] `lac init` / `lac doctor` (reports KVM, Docker, disk)
- [ ] `lac agent create` provisions Debian computer + persistent workspace
- [ ] `lac terminal` / `lac exec`
- [ ] MCP server exposing exec, files, screenshot, browser
- [ ] Chromium reachable via CDP; screenshot works
- [ ] `lac checkpoint` and `lac rollback`
- [ ] Default-deny network with allowlist
- [ ] One action requires CLI approval
- [ ] Stop/restart; workspace survives; rollback restores it
- [ ] Action log with screenshots, viewable via `lac logs --follow`

## 8. Cut or defer from the original

- Provider adapters for Gemini/Claude/custom (MCP covers them).
- Xfce desktop (add only if a real use case needs it).
- Bubble Tea TUI, OCR, video streaming, QEMU runtime.
- Secrets dashboard page: do CLI + proxy injection first.
- Learning plan section: move to a separate `docs/` note; it is not spec.

## 9. Open questions to decide

1. **Who is the first user?** A developer running coding agents safely (recommended), or a general "agent desktop" user? This decides Xfce vs shell-first.
2. **Name:** folder is `Nomi`, spec says `LAC`. Pick one before creating the Go module path.
3. **Open source?** Affects dependency licenses and how much polish the install story needs.
4. **Does `/dev/kvm` exist on this machine?** Answer determines whether Firecracker can be developed locally.
