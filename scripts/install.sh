#!/usr/bin/env bash
# Installs Nomi from this checkout: builds nomi/nomid, builds the guest image,
# puts `nomi` and `nomid` on your PATH, starts the daemon and verifies it.
#
# Safe to run again. It never sets a passphrase, creates keys or turns on
# authentication: those are for the human (see "Next steps" in the output).
#
#   scripts/install.sh --check      look only: report what is missing, change nothing
#   scripts/install.sh              install
#   scripts/install.sh --smoke      install, then create/run/delete a throwaway computer
#   scripts/install.sh --release    no Go needed: download prebuilt binaries and the guest
#                                   image of the latest GitHub release (or --release v0.1.0).
#                                   On a KVM machine (Firecracker) it downloads the self-contained
#                                   Firecracker bundle instead: no Docker and no registry pull.
#   scripts/install.sh --runtime firecracker   microVM computers (needs KVM access)
#   scripts/install.sh --service    also run nomid as a systemd user service (survives reboots)
#
# Runtime: on a FRESH install the default is "auto": Firecracker when /dev/kvm is usable
# (x86_64), otherwise Docker. An existing install keeps its runtime unless you pass --runtime.
#
# Options: --prefix DIR (default ~/.local/bin)  --no-start  --data-dir DIR
#          --runtime auto|docker|firecracker  --service  --require-signature
set -uo pipefail

cd "$(dirname "$0")/.."
ROOT=$PWD
PREFIX="$HOME/.local/bin"
CHECK=0; SMOKE=0; START=1; DATA_DIR=""; MODE=source; REL=""; RUNTIME=auto; SERVICE=0; REQ_SIG=0
REPO="Hirockpaul/nomi"
IMAGE_REPO="ghcr.io/hirockpaul/nomi-guest"
while [ $# -gt 0 ]; do
  case "$1" in
    --check) CHECK=1 ;;
    --smoke) SMOKE=1 ;;
    --no-start) START=0 ;;
    --service) SERVICE=1 ;;
    --require-signature) REQ_SIG=1 ;;
    --runtime) RUNTIME="${2:?--runtime needs auto, docker or firecracker}"; shift ;;
    --release) MODE=release; if [ -n "${2:-}" ] && [ "${2#-}" = "$2" ]; then REL="$2"; shift; fi ;;
    --prefix) PREFIX="${2:?--prefix needs a directory}"; shift ;;
    --data-dir) DATA_DIR="${2:?--data-dir needs a directory}"; shift ;;
    -h|--help) sed -n '2,22p' "$0"; exit 0 ;;
    *) echo "unknown option: $1 (try --help)" >&2; exit 2 ;;
  esac
  shift
done

case "$RUNTIME" in auto|docker|firecracker) ;; *) echo "--runtime must be auto, docker or firecracker" >&2; exit 2 ;; esac

if [ -t 1 ]; then G=$'\033[32m'; R=$'\033[31m'; Y=$'\033[33m'; B=$'\033[1m'; N=$'\033[0m'; else G=; R=; Y=; B=; N=; fi
FAILS=0
ok()   { echo "${G}[ok]${N}   $*"; }
warn() { echo "${Y}[warn]${N} $*"; }
bad()  { echo "${R}[FAIL]${N} $*"; FAILS=$((FAILS+1)); }
step() { echo; echo "${B}== $*${N}"; }

export PATH="$HOME/.local/go/bin:$PATH"
# mke2fs (e2fsprogs) lives in /usr/sbin on Debian and Ubuntu, which a normal user's PATH lacks.
# Searched last, so anything already on PATH wins. nomid looks there too.
export PATH="$PATH:/usr/local/sbin:/usr/sbin:/sbin"
NOMI_ARGS=()
FC_BUNDLED=0
[ -n "$DATA_DIR" ] && NOMI_ARGS=(--data-dir "$DATA_DIR")

# ---------------------------------------------------------------- prerequisites
step "Checking prerequisites"

[ "$(uname -s)" = "Linux" ] && ok "Linux ($(uname -m)$(grep -qi microsoft /proc/version 2>/dev/null && echo ', WSL2'))" \
  || bad "Nomi needs Linux (or WSL2 on Windows). Found $(uname -s)."

kvm_usable() { [ -r /dev/kvm ] && [ -w /dev/kvm ] && [ "$(uname -m)" = "x86_64" ]; }
# A release install that will use Firecracker gets everything from the bundle: Docker is not needed.
WANT_FC=0
if [ "$MODE" = release ]; then
  _D="${DATA_DIR:-$HOME/.nomi}"
  if [ "$RUNTIME" = firecracker ] && kvm_usable; then WANT_FC=1
  elif [ "$RUNTIME" = auto ] && [ ! -f "$_D/config.yaml" ] && kvm_usable; then WANT_FC=1
  # Re-running (to upgrade) an existing Firecracker install must not suddenly need Docker either.
  elif [ "$RUNTIME" = auto ] && [ "$(awk '/^runtime:/{print $2}' "$_D/config.yaml" 2>/dev/null)" = firecracker ] && kvm_usable; then WANT_FC=1; fi
fi

if command -v docker >/dev/null 2>&1; then
  if docker info >/dev/null 2>&1; then
    ok "docker $(docker version --format '{{.Server.Version}}' 2>/dev/null)"
  else
    [ "$WANT_FC" = 1 ] && warn "Docker is installed but not usable (not needed for the Firecracker bundle)" || bad "Docker is installed but not usable. Start Docker, or add your user to the docker group (then log out and in). Try: docker info"
  fi
elif [ "$WANT_FC" = 1 ]; then
  ok "Docker is not installed (not needed: Firecracker comes from the release bundle)"
else
  bad "Docker is not installed. Install Docker Engine (or Docker Desktop with WSL integration), then run this again."
fi

if [ "$MODE" = release ]; then
  if command -v curl >/dev/null 2>&1; then FETCH=curl; elif command -v wget >/dev/null 2>&1; then FETCH=wget; else FETCH=""; bad "need curl or wget to download the release"; fi
  command -v tar >/dev/null 2>&1 && command -v sha256sum >/dev/null 2>&1 && ok "release mode: $FETCH, tar, sha256sum (no Go needed)" || bad "need tar and sha256sum"
elif command -v go >/dev/null 2>&1; then
  GO_NEED=$(awk '/^go /{print $2}' go.mod)
  GO_HAVE=$(go env GOVERSION | sed -E 's/^go([0-9]+(\.[0-9]+)*).*/\1/')
  GO_TC=$(go env GOTOOLCHAIN)
  ver_lt() { [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -1)" = "$1" ]; }
  if ! ver_lt "$GO_HAVE" "$GO_NEED"; then
    ok "go $GO_HAVE (go.mod wants $GO_NEED)"
  elif ver_lt "$GO_HAVE" "1.21"; then
    bad "Go $GO_HAVE is too old to fetch the toolchain Nomi needs ($GO_NEED). Install a current Go from https://go.dev/dl/, or run this again with --release (no Go needed)."
  elif [ "$GO_TC" = "local" ] || [ "${GO_TC#local}" != "$GO_TC" ]; then
    # Some distributions (for example Fedora) ship Go with GOTOOLCHAIN=local, which forbids downloading a newer toolchain.
    bad "Go $GO_HAVE is older than the $GO_NEED that go.mod needs, and your Go is set to GOTOOLCHAIN=$GO_TC, which forbids fetching a newer toolchain. Do one of: (1) install Go $GO_NEED or newer from https://go.dev/dl/, (2) run with GOTOOLCHAIN=auto in front of this script (it then downloads Go $GO_NEED), or (3) use --release (no Go needed)."
  else
    ok "go $GO_HAVE (go.mod wants $GO_NEED; GOTOOLCHAIN=$GO_TC will download it during the build, which needs network access)"
  fi
else
  bad "Go is not installed. Install Go from https://go.dev/dl/ (any recent version; the exact toolchain is fetched automatically), or run this again with --release to use prebuilt binaries instead (to check that path without changing anything: scripts/install.sh --check --release)."
fi

FREE_KB=$(df -Pk "$HOME" 2>/dev/null | awk 'NR==2{print $4}')
if [ -n "${FREE_KB:-}" ] && [ "$FREE_KB" -ge 4194304 ]; then ok "disk: $((FREE_KB/1048576)) GiB free"
else warn "less than 4 GiB free in your home directory; builds and the guest image need space"; fi

if command -v git >/dev/null 2>&1; then ok "git"; else warn "git not found (only needed to update Nomi later)"; fi

if kvm_usable; then ok "KVM is usable: Firecracker microVMs are available (the default on a fresh install)"
elif [ -e /dev/kvm ]; then warn "/dev/kvm exists but you cannot use it. For Firecracker run: sudo usermod -aG kvm \$USER, then log out and in"
else warn "no /dev/kvm: Docker mode will be used (Firecracker needs KVM; it is not available in many VMs and containers)"; fi
if [ "$WANT_FC" = 1 ] || [ "$RUNTIME" = firecracker ]; then
  command -v mke2fs >/dev/null 2>&1 && ok "mke2fs (e2fsprogs, creates the computers' disks)" \
    || bad "mke2fs not found. Firecracker needs e2fsprogs (Debian/Ubuntu: sudo apt install e2fsprogs; Fedora: sudo dnf install e2fsprogs), or use --runtime docker."
fi
if [ "$RUNTIME" = firecracker ] && ! kvm_usable; then bad "--runtime firecracker needs a usable /dev/kvm on x86_64"; fi
if [ "$SERVICE" = 1 ]; then
  if [ -d /run/systemd/system ] && systemctl --user show-environment >/dev/null 2>&1; then ok "systemd user services are available"
  else bad "--service needs systemd user services (not available here; on WSL2 enable systemd in /etc/wsl.conf)"; fi
fi

if [ "$CHECK" = 1 ]; then
  echo
  if [ "$FAILS" -gt 0 ]; then echo "${R}$FAILS problem(s) found. Nothing was changed.${N}"; exit 1; fi
  echo "${G}Ready to install. Nothing was changed.${N} Run scripts/install.sh to install."; exit 0
fi
[ "$FAILS" -gt 0 ] && { echo; echo "${R}Fix the problem(s) above and run this again. Nothing was installed.${N}"; exit 1; }

die() { echo; echo "${R}Install stopped: $*${N}" >&2; exit 1; }

# ------------------------------------------------------------------------ build
if [ "$MODE" = release ]; then
  case "$(uname -m)" in x86_64|amd64) ARCH=amd64 ;; aarch64|arm64) ARCH=arm64 ;; *) die "no prebuilt release for $(uname -m)" ;; esac
  get() { if [ "$FETCH" = curl ]; then curl -fsSL "$1" -o "$2"; else wget -q "$1" -O "$2"; fi; }
  step "Finding the release"
  if [ -z "$REL" ]; then
    TMPJ=$(mktemp); get "https://api.github.com/repos/$REPO/releases/latest" "$TMPJ" 2>/dev/null \
      || die "could not look up the latest release (is there one yet? try --release vX.Y.Z, or build from source without --release)"
    REL=$(sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' "$TMPJ" | head -1); rm -f "$TMPJ"
    [ -n "$REL" ] || die "no release found for $REPO. Build from source instead (run without --release)."
  fi
  case "$REL" in v*) ;; *) REL="v$REL" ;; esac
  ok "release $REL ($ARCH)"

  step "Downloading and verifying binaries"
  WORK=$(mktemp -d); trap 'rm -rf "${WORK:-}"' EXIT
  TAR="nomi_${REL#v}_linux_${ARCH}.tar.gz"
  BASE="${NOMI_RELEASE_URL_BASE:-https://github.com/$REPO/releases/download/$REL}"   # override only for testing
  get "$BASE/$TAR" "$WORK/$TAR" || die "download failed: $BASE/$TAR"
  get "$BASE/SHA256SUMS" "$WORK/SHA256SUMS" || die "download failed: $BASE/SHA256SUMS"
  # SHA256SUMS is signed in CI (sigstore keyless, bound to this repository's release workflow).
  if command -v cosign >/dev/null 2>&1; then
    if get "$BASE/SHA256SUMS.bundle" "$WORK/SHA256SUMS.bundle" 2>/dev/null; then
      cosign verify-blob --bundle "$WORK/SHA256SUMS.bundle" \
        --certificate-identity-regexp "^https://github.com/$REPO/\\.github/workflows/release\\.yml@refs/tags/v" \
        --certificate-oidc-issuer https://token.actions.githubusercontent.com "$WORK/SHA256SUMS" >/dev/null 2>&1 \
        && ok "SHA256SUMS signature verified (sigstore, signed by this repository's release workflow)" \
        || die "the SHA256SUMS signature did NOT verify. Not installing."
    elif [ "$REQ_SIG" = 1 ]; then die "this release has no SHA256SUMS.bundle signature and --require-signature was given"
    else warn "this release has no signature file; only the checksum is checked"; fi
  elif [ "$REQ_SIG" = 1 ]; then die "--require-signature needs cosign (https://docs.sigstore.dev/cosign/installation/)"
  else warn "cosign is not installed, so the SHA256SUMS signature was not checked (install cosign and use --require-signature to enforce it)"; fi
  WANT=$(awk -v f="$TAR" '$2==f || $2=="*"f {print $1}' "$WORK/SHA256SUMS")
  HAVE=$(sha256sum "$WORK/$TAR" | awk '{print $1}')
  [ -n "$WANT" ] && [ "$WANT" = "$HAVE" ] || die "checksum mismatch for $TAR (wanted '$WANT', got '$HAVE'). Not installing."
  ok "checksum matches (this catches corruption; it is not a separate signature)"
  if [ "$WANT_FC" = 1 ]; then
    # Releases published before the Firecracker bundle existed (v0.1.0) do not list it. Say so now,
    # before anything is installed, instead of failing on a 404 halfway through.
    FCNAME="nomi-firecracker_${REL#v}_linux_amd64.tar.gz"
    awk -v f="$FCNAME" '$2==f || $2=="*"f {found=1} END{exit !found}' "$WORK/SHA256SUMS" \
      || die "release $REL has no Firecracker bundle ($FCNAME is not in its SHA256SUMS), so a microVM install from it is not possible. Nothing was installed. Options: (1) build from source: run this script without --release (needs Go and Docker), (2) use a newer release that has the bundle, if there is one: --release vX.Y.Z, (3) --runtime docker, which pulls the guest image and needs that image to be public."
  fi
  tar -xzf "$WORK/$TAR" -C "$WORK" nomi nomid || die "could not unpack $TAR"
  mkdir -p "$PREFIX"
  for b in nomi nomid; do install -m 0755 "$WORK/$b" "$PREFIX/$b.new" && mv -f "$PREFIX/$b.new" "$PREFIX/$b"; done
  ok "installed nomi and nomid into $PREFIX"

  DATA="${DATA_DIR:-$HOME/.nomi}"
  if [ "$WANT_FC" = 1 ]; then
    step "Downloading the Firecracker bundle (VMM, kernel, guest root filesystem)"
    FCTAR="nomi-firecracker_${REL#v}_linux_amd64.tar.gz"
    get "$BASE/$FCTAR" "$WORK/$FCTAR" || die "download failed: $BASE/$FCTAR (this release has no Firecracker bundle; use --runtime docker, or build from source)"
    WANT=$(awk -v f="$FCTAR" '$2==f || $2=="*"f {print $1}' "$WORK/SHA256SUMS")
    HAVE=$(sha256sum "$WORK/$FCTAR" | awk '{print $1}')
    [ -n "$WANT" ] && [ "$WANT" = "$HAVE" ] || die "checksum mismatch for $FCTAR (wanted '$WANT', got '$HAVE'). Not installing."
    ok "checksum matches"
    mkdir -p "$WORK/fc" && tar -xzf "$WORK/$FCTAR" -C "$WORK/fc" || die "could not unpack $FCTAR"
    BASEFILE=$(cd "$WORK/fc/firecracker/base" && ls bundle-*.ext4 | head -1)
    [ -n "$BASEFILE" ] && [ -f "$WORK/fc/firecracker/bin/firecracker" ] && [ -f "$WORK/fc/firecracker/kernel/vmlinux" ] || die "$FCTAR is incomplete"
    mkdir -p "$DATA/firecracker/bin" "$DATA/firecracker/kernel" "$DATA/firecracker/base"
    install -m 0755 "$WORK/fc/firecracker/bin/firecracker" "$DATA/firecracker/bin/firecracker"
    install -m 0644 "$WORK/fc/firecracker/kernel/vmlinux" "$DATA/firecracker/kernel/vmlinux"
    mv -f "$WORK/fc/firecracker/base/$BASEFILE" "$DATA/firecracker/base/$BASEFILE"
    ln -sfn "$BASEFILE" "$DATA/firecracker/base/latest.ext4"
    ok "installed into $DATA/firecracker (base $BASEFILE)"
    FC_BUNDLED=1
  else
    step "Pulling the guest image"
    docker pull "$IMAGE_REPO:$REL" >/dev/null 2>&1 \
      || die "could not pull $IMAGE_REPO:$REL. The package may still be private, or the release has no image. Build from source instead (run without --release)."
    docker tag "$IMAGE_REPO:$REL" nomi-guest:dev && ok "image nomi-guest:dev (from $IMAGE_REPO:$REL)"
  fi
  NOMI="$PREFIX/nomi"; NOMID="$PREFIX/nomid"
else
step "Building nomi and nomid"
  mkdir -p bin
  go build -o bin/ ./cmd/nomi ./cmd/nomid || die "go build failed (see the output above)"
  ok "bin/nomi, bin/nomid"
  
  step "Building the guest image (nomi-guest:dev)"
  ./scripts/build-guest-image.sh >/tmp/nomi-guest-build.$$ 2>&1 \
    || { tail -20 /tmp/nomi-guest-build.$$; rm -f /tmp/nomi-guest-build.$$; die "guest image build failed (output above)"; }
  rm -f /tmp/nomi-guest-build.$$
  ok "image nomi-guest:dev"
  
  NOMI="$ROOT/bin/nomi"; NOMID="$ROOT/bin/nomid"
fi

# ------------------------------------------------------------------ put on PATH
step "Putting nomi and nomid on your PATH"
mkdir -p "$PREFIX"
if [ "$MODE" = source ]; then
  for b in nomi nomid; do ln -sfn "$ROOT/bin/$b" "$PREFIX/$b"; done
  ok "linked into $PREFIX"
else
  ok "installed into $PREFIX"
fi
case ":$PATH:" in
  *":$PREFIX:"*) ;;
  *) warn "$PREFIX is not on your PATH. Add this line to ~/.bashrc or ~/.zshrc, then open a new shell:  export PATH=\"$PREFIX:\$PATH\"" ;;
esac

# ----------------------------------------------------------------------- runtime
step "Runtime"
DATA="${DATA_DIR:-$HOME/.nomi}"; CFG="$DATA/config.yaml"
cfg_runtime() { awk '/^runtime:/{print $2}' "$CFG" 2>/dev/null; }
RT_CHANGED=0
if [ ! -f "$CFG" ]; then
  INIT_OUT=$("$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} init 2>&1) || die "could not create $CFG: $INIT_OUT"
  FRESH=1; CUR=docker
else
  FRESH=0; CUR=$(cfg_runtime); CUR=${CUR:-docker}
fi
TARGET=$RUNTIME
if [ "$RUNTIME" = auto ]; then
  if [ "$FRESH" = 1 ] && kvm_usable; then TARGET=firecracker; else TARGET=$CUR; fi
fi
if [ "$TARGET" = "$CUR" ] && [ "$FRESH" = 0 ]; then
  ok "keeping the existing runtime: $CUR"
elif [ "$TARGET" = firecracker ]; then
  if [ "$FRESH" = 0 ] && [ -n "$(ls -A "$DATA/agents" 2>/dev/null)" ]; then
    warn "you already have computers under $DATA/agents. They run on $CUR and are not migrated, so the runtime is left as $CUR. To use Firecracker, create new computers on a fresh data dir (--data-dir)."
  elif ! kvm_usable; then
    warn "Firecracker needs a usable /dev/kvm on x86_64; staying on Docker"
  else
    if [ "$FC_BUNDLED" = 1 ]; then
      ok "Firecracker, kernel and root filesystem came from the release bundle"
    else
      echo "       installing the Firecracker VMM and guest kernel (pinned and checksum-verified) ..."
      NOMI_DIR="$DATA" "$ROOT/scripts/install-firecracker.sh" 2>&1 | sed 's/^/       /' || die "install-firecracker.sh failed (output above)"
    fi
    if grep -q '^runtime:' "$CFG"; then sed -i 's/^runtime:.*/runtime: firecracker/' "$CFG"; else echo "runtime: firecracker" >> "$CFG"; fi
    RT_CHANGED=1
    ok "runtime set to firecracker in $CFG "
  fi
elif [ "$TARGET" = docker ]; then
  if [ "$FRESH" = 0 ] && [ -n "$(ls -A "$DATA/agents" 2>/dev/null)" ]; then
    warn "you already have computers under $DATA/agents. They run on $CUR and are not migrated, so the runtime is left as $CUR."
  else
    if grep -q '^runtime:' "$CFG"; then sed -i 's/^runtime:.*/runtime: docker/' "$CFG"; fi
    RT_CHANGED=1
    ok "runtime: docker"
  fi
else
  ok "runtime: $TARGET"
fi

# ------------------------------------------------------------------ the daemon
step "Daemon"
if [ "$START" = 0 ]; then
  warn "skipped (--no-start). Start it with: nomid &"
elif [ "$SERVICE" = 1 ]; then
  ok "the daemon is handled by the systemd user service below"
elif "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} status >/dev/null 2>&1; then
  ok "nomid is already running. It keeps running the old build until you restart it (stop it, then start nomid again). Running computers are not touched by this script."
  [ "$RT_CHANGED" = 1 ] && warn "the runtime setting changed: restart nomid to use it"
else
  LOG="${DATA_DIR:-$HOME/.nomi}/nomid.log"
  mkdir -p "$(dirname "$LOG")"
  nohup "$NOMID" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} >"$LOG" 2>&1 &
  for _ in $(seq 1 20); do "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} status >/dev/null 2>&1 && break; sleep 0.5; done
  if "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} status >/dev/null 2>&1; then ok "nomid started (log: $LOG)"
  else tail -15 "$LOG" 2>/dev/null; die "nomid did not come up; see $LOG"; fi
fi

# ---------------------------------------------------------------------- service
if [ "$SERVICE" = 1 ]; then
  step "systemd user service"
  UNIT_DIR="$HOME/.config/systemd/user"; mkdir -p "$UNIT_DIR"
  DATA_ARGS=""; [ -n "$DATA_DIR" ] && DATA_ARGS=" --data-dir $DATA_DIR"
  sed -e "s#@NOMID@#$NOMID#" -e "s#@DATA_ARGS@#$DATA_ARGS#" "$ROOT/deployments/systemd/nomid.user.service" > "$UNIT_DIR/nomid.service" \
    || die "could not write $UNIT_DIR/nomid.service"
  systemctl --user daemon-reload
  systemctl --user enable nomid >/dev/null 2>&1 && ok "enabled nomid.service (starts at login)"
  if systemctl --user is-active --quiet nomid; then
    ok "nomid is already running under systemd"
    [ "$RT_CHANGED" = 1 ] && warn "the runtime setting changed: restart it with: systemctl --user restart nomid"
  elif "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} status >/dev/null 2>&1; then
    warn "a nomid you started by hand is running. Stop it, then run: systemctl --user start nomid   (the service is enabled but not started, so it does not fight over the socket)"
  elif [ "$START" = 1 ]; then
    systemctl --user start nomid && ok "started nomid under systemd (logs: journalctl --user -u nomid)" || warn "could not start the service: journalctl --user -u nomid"
  fi
  if [ "$(loginctl show-user "$USER" -p Linger --value 2>/dev/null)" != "yes" ]; then
    warn "to keep nomid running after you log out and across reboots, run once: loginctl enable-linger $USER"
  fi
fi

# ----------------------------------------------------------------------- verify
step "Verifying"
if [ "$START" = 1 ]; then
  "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} status 2>&1 | sed 's/^/       /'
fi
"$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} doctor 2>&1 | sed 's/^/       /'

if [ "$SMOKE" = 1 ] && [ "$START" = 1 ]; then
  step "Smoke test (creates a throwaway computer, then removes it)"
  S=nomi-smoke
  if "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} agent inspect "$S" >/dev/null 2>&1; then
    warn "a computer named $S already exists; not touching it. Skipping the smoke test."
  else
    cleanup() { "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} agent delete "$S" --purge >/dev/null 2>&1; }
    trap 'cleanup; rm -rf "${WORK:-}"' EXIT
    echo "       The first computer on a Firecracker install builds its root filesystem from the guest image once;"
    echo "       that can take several minutes on a slow disk. Later computers start in seconds."
    SMOKE_ERR=$(mktemp)
    if "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} agent create "$S" >/dev/null 2>"$SMOKE_ERR" \
       && "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} agent start "$S" >/dev/null 2>>"$SMOKE_ERR"; then
      OUT=$("$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} exec "$S" -- echo nomi-works 2>&1)
      if [ "$OUT" = "nomi-works" ]; then ok "created, started and ran a command inside a computer"
      else bad "computer started but exec returned: $OUT"; fi
    else
      bad "could not create/start a computer: $(tr '\n' ' ' < "$SMOKE_ERR" | cut -c1-300). Try: nomi agent create demo && nomi agent start demo, and read the error"
    fi
    rm -f "$SMOKE_ERR"
    cleanup; trap - EXIT
    ok "throwaway computer removed"
  fi
fi

# --------------------------------------------------------------------- summary
echo
if [ "$FAILS" -gt 0 ]; then echo "${R}Installed, but the smoke test failed. See above.${N}"; exit 1; fi
echo "${G}${B}Nomi is installed.${N}"
cat <<EOF

Next steps (not done for you, because they involve passphrases and keys that only you should see):
  1. Create your first computer:   nomi agent create demo && nomi agent start demo
  2. Open the dashboard:           nomi dashboard
  3. Turn authentication on:       nomi admin init        (until then ANY process running as you is an administrator)
  4. Encrypt stored secrets:       nomi secret init
  5. Set up backups:               nomi backup init       (keep the backup key OFF this machine)
  6. Connect an AI agent over MCP: claude mcp add nomi -- nomi mcp demo --start
     (with authentication on, use a per-agent token instead; see README.md)

Docker mode shares the host kernel and is not a strong isolation boundary: use it for trusted agents only.
EOF
