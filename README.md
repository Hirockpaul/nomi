# Nomi

Local-first runtime that gives AI agents isolated, persistent Debian computers.
Persistent, reversible (checkpoint/rollback), approval-gated, and
credential-blind for the agent. Nomi is infrastructure, not an AI model.

Runtimes: Docker (dev, trusted agents only) and Firecracker microVMs (needs KVM).
Agents connect over MCP (`nomi mcp`). Humans use the CLI, a loopback web
dashboard and an interactive terminal.

## Easy install

```bash
git clone https://github.com/Hirockpaul/nomi.git && cd nomi
scripts/install.sh --check     # look only; changes nothing
scripts/install.sh --smoke     # install, then prove it works with a throwaway computer
```

Needs Linux or WSL2 and Docker, plus Go unless you use a release:

```bash
scripts/install.sh --release     # no Go: prebuilt binaries + guest image of the latest release
```

The script never turns on authentication or creates keys; it prints those steps
for you. `--release` checks the download against the release's `SHA256SUMS` (this
catches corruption; it is not a separate signature) and pulls the guest image from
`ghcr.io/hirockpaul/nomi-guest`.

**Cutting a release (maintainers).** Pushing a tag such as `v0.1.0` runs
`.github/workflows/release.yml`: tests, linux amd64/arm64 binaries, the guest image
on ghcr.io, and a GitHub release with `SHA256SUMS`. After the first release, set
the `nomi-guest` package to **public** in GitHub (Packages settings), otherwise
`docker pull` fails for everyone else. Nothing is published until a tag is pushed.

**Using an AI agent?** Point it at `skills/install-nomi/SKILL.md` (or copy that folder
into `~/.claude/skills/`) and ask it to install Nomi. It runs the same script and
reports the real output.

## Quick start (manual)

```bash
go build -o bin/ ./cmd/nomi ./cmd/nomid
./scripts/build-guest-image.sh        # once: builds nomi-guest:dev
./bin/nomid &                         # the daemon
./bin/nomi admin init                 # turn authentication on (recommended)
./bin/nomi agent create demo && ./bin/nomi agent start demo
./bin/nomi agent token create demo    # token for the MCP client
./bin/nomi secret init                # encrypt stored secrets
./bin/nomi backup init                # backup key: store it OFF this machine
```

Use with Claude Code: `NOMI_AGENT_TOKEN=... claude mcp add nomi -- nomi mcp demo`.

## Read before relying on it

- `docs/THREAT_MODEL.md`: what is and is not protected, and known limits.
- `docs/PRODUCTION_READINESS.md`: what is verified and what is not.
- `docs/FIRECRACKER.md`: microVM runtime.
- `AGENTS.md`: architecture rules and the full command list.

Docker mode shares the host kernel and is not a strong isolation boundary.
Until `nomi admin init` is run the daemon is in legacy mode: any process
running as your user is an administrator.

## Licence

Not chosen yet.
