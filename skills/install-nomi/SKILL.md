---
name: install-nomi
description: Install and verify Nomi (local, persistent, reversible Debian computers for AI agents) from a checkout of its repository. Use when the user asks to install, set up, update or repair Nomi, or says "give my agent a computer". Runs scripts/install.sh; never sets passphrases or keys for the user.
---

# Install Nomi

Nomi is infrastructure that gives AI agents isolated Debian computers. This skill
installs it from the repository using one script. Follow the steps in order and
report what actually happened; do not claim success without the verification output.

## Before you start

You need the Nomi repository on disk. If you do not have it:

```bash
git clone https://github.com/Hirockpaul/nomi.git
cd nomi
```

Everything below runs from the repository root.

## Steps

1. **Look first (changes nothing).**
   ```bash
   scripts/install.sh --check
   ```
   Read every line. `[FAIL]` lines must be fixed before installing (see "If it
   fails"). `[warn]` lines are informational.

2. **Tell the user what you are about to do, then install.** If `--check` showed that
   Go is missing and a published release exists, use `--release` (below) instead. The install builds two
   Go binaries, builds a Docker image called `nomi-guest:dev`, links `nomi` and
   `nomid` into `~/.local/bin`, and starts the `nomid` daemon in the background.
   If the user asked you to install Nomi, that request is the go-ahead; ask first if
   they only asked a question about it.
   ```bash
   scripts/install.sh --smoke
   ```
   For a no-Go install of the latest published release, run
   `scripts/install.sh --release --smoke` (it downloads the prebuilt `nomi`/`nomid`,
   verifies their checksum and pulls the guest image).
   `--smoke` also creates a throwaway computer named `nomi-smoke`, runs one command
   in it and removes it, which proves the whole path works.

3. **Check the result.** A good run ends with `Nomi is installed.`, shows
   `nomid ... running` and an `[ok  ] docker` line, and (with `--smoke`)
   `created, started and ran a command inside a computer`. Quote those lines to the
   user. If anything else happened, say so.

4. **Show the user the next steps** the script printed. Do not run them for the
   user, see the rules below.

## Choosing the runtime and a service (only if the user asks)

- `scripts/install.sh --runtime firecracker` (or `auto`, the default on a **fresh**
  install) uses microVMs when `/dev/kvm` is usable. An existing install keeps its
  runtime, and existing computers are never migrated. If the check says KVM is not
  usable, tell the user the fix (`sudo usermod -aG kvm $USER`, log out and in); do not
  run `sudo` yourself.
- On a KVM machine, `scripts/install.sh --release` installs Firecracker from a self-contained bundle (no Docker, no registry pull) but needs `e2fsprogs` (`mke2fs`). Report that Docker is not required in that case. No release is published yet, so say so if it fails to find one.
- `scripts/install.sh --service` installs a systemd user service so the daemon survives
  crashes and logins. Tell the user about `loginctl enable-linger $USER` if the script
  prints it; do not run it for them.
- Once installed, new computers have no network. `nomi network presets` lists the ways
  to open it (`web-dev`, `open`); choosing `open` is the user's call, not yours.

## Rules

- **Never run `nomi admin init`, `nomi secret init`, `nomi backup init`,
  `nomi login`, or anything that asks for a passphrase or prints a key.** Those
  secrets must be seen and held by the human. Offer them, explain why, and let the
  user run them. Without `nomi admin init`, the daemon is in *legacy mode*: any
  process running as the user is an administrator. Say this plainly.
- Do not use `sudo`, edit system files, or pipe downloads into a shell. The script
  needs none of that. If something seems to need it, stop and tell the user.
- Do not delete or recreate existing computers, images or `~/.nomi`. If a daemon is
  already running, the script leaves it alone; tell the user it keeps the old build
  until they restart it.
- Do not describe Docker mode as a strong security boundary. It shares the host
  kernel and is for trusted agents only. Firecracker (needs KVM) is optional:
  `scripts/install-firecracker.sh`, see `docs/FIRECRACKER.md`.
- Report failures with the real error text. Do not retry in a loop or work around a
  failing check by editing the script.

## If it fails

| Output | Meaning and fix |
|---|---|
| `Docker is not installed` | Ask the user to install Docker Engine (or Docker Desktop with WSL integration). |
| `Docker is installed but not usable` | Docker is stopped, or the user is not in the `docker` group. Run `docker info` and show the error. |
| `Go is not installed` | Either ask the user to install Go from https://go.dev/dl/ (any recent version works), or, if a release exists, offer `scripts/install.sh --release`, which needs no Go. |
| `could not look up the latest release` / `no release found` | No release has been published yet. Use the source install (no `--release`). |
| `checksum mismatch` | Stop. Do not install or retry around it; tell the user the download did not match its published checksum. |
| `could not pull ghcr.io/...` | The image package may still be private, or the release has no image. Use the source install. |
| `go build failed` | Show the compiler output. Do not guess. |
| `guest image build failed` | Show the tail of the output (often network or disk space). |
| `nomid did not come up` | Read the log path printed (default `~/.nomi/nomid.log`) and show the last lines. |
| `... is not on your PATH` | Tell the user the `export PATH=...` line to add to their shell profile. |
| `secret storage: chmod ...nomi-<uid>-<hash>/secrets: operation not permitted` | An older build left a root-owned stage directory (Docker created it). Current builds move it aside as `<path>.foreign-<time>` and carry on; update first. Do not `sudo rm` it yourself, tell the user it can be removed later. |
| `network sandbox ... not found` when starting a computer | A stale `nomi-egress` container after Docker/WSL restarted. Tell the user; removing it (`docker rm -f nomi-egress`) is safe because the daemon recreates it, but ask first. |

## Connect an agent afterwards (only if the user asks)

```bash
nomi agent create demo && nomi agent start demo
claude mcp add nomi -- nomi mcp demo --start
```

With authentication on (`nomi admin init`, done by the user), the MCP client needs a
per-agent token instead: the user runs `nomi agent token create demo` and sets
`NOMI_AGENT_TOKEN`. See `README.md` and `docs/THREAT_MODEL.md`.

## Update later

Update from `main` in the user's checkout. Check `git branch --show-current` first:
if it is not `main`, ask before switching, and never discard local changes.

```bash
git pull --ff-only
scripts/install.sh
```
The script rebuilds and relinks the binaries and starts a daemon only if none is
running, so a running `nomid` keeps the old build until it is restarted (stop it with
SIGTERM, then run `scripts/install.sh` or `nomid &`). Ask before stopping it.

- Rebuild the guest image (`./scripts/build-guest-image.sh`) when `cmd/nomi-guestd`
  changed. Computers created before that change may need recreating
  (`nomi agent delete` then `create`; files are kept unless `--purge`).
- A running `nomi-egress` container keeps its old settings until it is recreated
  (`docker rm -f nomi-egress`; the daemon recreates it when a computer starts). Ask
  first, since running computers lose their network briefly.
- Verify with `nomi version` and `nomi status`, and quote them.
