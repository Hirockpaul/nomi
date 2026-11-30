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
#
# Options: --prefix DIR (default ~/.local/bin)  --no-start  --data-dir DIR
set -uo pipefail

cd "$(dirname "$0")/.."
ROOT=$PWD
PREFIX="$HOME/.local/bin"
CHECK=0; SMOKE=0; START=1; DATA_DIR=""
while [ $# -gt 0 ]; do
  case "$1" in
    --check) CHECK=1 ;;
    --smoke) SMOKE=1 ;;
    --no-start) START=0 ;;
    --prefix) PREFIX="${2:?--prefix needs a directory}"; shift ;;
    --data-dir) DATA_DIR="${2:?--data-dir needs a directory}"; shift ;;
    -h|--help) sed -n '2,13p' "$0"; exit 0 ;;
    *) echo "unknown option: $1 (try --help)" >&2; exit 2 ;;
  esac
  shift
done

if [ -t 1 ]; then G=$'\033[32m'; R=$'\033[31m'; Y=$'\033[33m'; B=$'\033[1m'; N=$'\033[0m'; else G=; R=; Y=; B=; N=; fi
FAILS=0
ok()   { echo "${G}[ok]${N}   $*"; }
warn() { echo "${Y}[warn]${N} $*"; }
bad()  { echo "${R}[FAIL]${N} $*"; FAILS=$((FAILS+1)); }
step() { echo; echo "${B}== $*${N}"; }

export PATH="$HOME/.local/go/bin:$PATH"
NOMI_ARGS=()
[ -n "$DATA_DIR" ] && NOMI_ARGS=(--data-dir "$DATA_DIR")

# ---------------------------------------------------------------- prerequisites
step "Checking prerequisites"

[ "$(uname -s)" = "Linux" ] && ok "Linux ($(uname -m)$(grep -qi microsoft /proc/version 2>/dev/null && echo ', WSL2'))" \
  || bad "Nomi needs Linux (or WSL2 on Windows). Found $(uname -s)."

if command -v docker >/dev/null 2>&1; then
  if docker info >/dev/null 2>&1; then
    ok "docker $(docker version --format '{{.Server.Version}}' 2>/dev/null)"
  else
    bad "Docker is installed but not usable. Start Docker, or add your user to the docker group (then log out and in). Try: docker info"
  fi
else
  bad "Docker is not installed. Install Docker Engine (or Docker Desktop with WSL integration), then run this again."
fi

if command -v go >/dev/null 2>&1; then
  ok "go $(go version | awk '{print $3}') (go.mod wants $(awk '/^go /{print $2}' go.mod); newer toolchains are fetched automatically)"
else
  bad "Go is not installed. Install Go from https://go.dev/dl/ (any recent version; the exact toolchain is fetched automatically), then run this again."
fi

FREE_KB=$(df -Pk "$HOME" 2>/dev/null | awk 'NR==2{print $4}')
if [ -n "${FREE_KB:-}" ] && [ "$FREE_KB" -ge 4194304 ]; then ok "disk: $((FREE_KB/1048576)) GiB free"
else warn "less than 4 GiB free in your home directory; builds and the guest image need space"; fi

if command -v git >/dev/null 2>&1; then ok "git"; else warn "git not found (only needed to update Nomi later)"; fi

if [ "$CHECK" = 1 ]; then
  echo
  if [ "$FAILS" -gt 0 ]; then echo "${R}$FAILS problem(s) found. Nothing was changed.${N}"; exit 1; fi
  echo "${G}Ready to install. Nothing was changed.${N} Run scripts/install.sh to install."; exit 0
fi
[ "$FAILS" -gt 0 ] && { echo; echo "${R}Fix the problem(s) above and run this again. Nothing was installed.${N}"; exit 1; }

die() { echo; echo "${R}Install stopped: $*${N}" >&2; exit 1; }

# ------------------------------------------------------------------------ build
step "Building nomi and nomid"
mkdir -p bin
go build -o bin/ ./cmd/nomi ./cmd/nomid || die "go build failed (see the output above)"
ok "bin/nomi, bin/nomid"

step "Building the guest image (nomi-guest:dev)"
./scripts/build-guest-image.sh >/tmp/nomi-guest-build.$$ 2>&1 \
  || { tail -20 /tmp/nomi-guest-build.$$; rm -f /tmp/nomi-guest-build.$$; die "guest image build failed (output above)"; }
rm -f /tmp/nomi-guest-build.$$
ok "image nomi-guest:dev"

# ------------------------------------------------------------------ put on PATH
step "Putting nomi and nomid on your PATH"
mkdir -p "$PREFIX"
for b in nomi nomid; do ln -sfn "$ROOT/bin/$b" "$PREFIX/$b"; done
ok "linked into $PREFIX"
case ":$PATH:" in
  *":$PREFIX:"*) ;;
  *) warn "$PREFIX is not on your PATH. Add this line to ~/.bashrc or ~/.zshrc, then open a new shell:  export PATH=\"$PREFIX:\$PATH\"" ;;
esac
NOMI="$ROOT/bin/nomi"

# ------------------------------------------------------------------ the daemon
step "Daemon"
if [ "$START" = 0 ]; then
  warn "skipped (--no-start). Start it with: nomid &"
elif "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} status >/dev/null 2>&1; then
  ok "nomid is already running. It keeps running the old build until you restart it (stop it, then start ./bin/nomid again). Running computers are not touched by this script."
else
  LOG="${DATA_DIR:-$HOME/.nomi}/nomid.log"
  mkdir -p "$(dirname "$LOG")"
  nohup "$ROOT/bin/nomid" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} >"$LOG" 2>&1 &
  for _ in $(seq 1 20); do "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} status >/dev/null 2>&1 && break; sleep 0.5; done
  if "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} status >/dev/null 2>&1; then ok "nomid started (log: $LOG)"
  else tail -15 "$LOG" 2>/dev/null; die "nomid did not come up; see $LOG"; fi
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
    trap cleanup EXIT
    if "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} agent create "$S" >/dev/null 2>&1 \
       && "$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} agent start "$S" >/dev/null 2>&1; then
      OUT=$("$NOMI" ${NOMI_ARGS[@]+"${NOMI_ARGS[@]}"} exec "$S" -- echo nomi-works 2>&1)
      if [ "$OUT" = "nomi-works" ]; then ok "created, started and ran a command inside a computer"
      else bad "computer started but exec returned: $OUT"; fi
    else
      bad "could not create/start a computer. Try: nomi agent create demo && nomi agent start demo, and read the error"
    fi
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
