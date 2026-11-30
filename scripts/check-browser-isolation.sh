#!/usr/bin/env bash
# Checks, from inside a RUNNING Firecracker computer (as its agent shell), that the
# browser is out of reach. Every probe must fail. See docs/BROWSER_ISOLATION.md.
#   scripts/check-browser-isolation.sh <agent> [--data-dir DIR]
set -uo pipefail
A="${1:?usage: check-browser-isolation.sh <agent> [--data-dir DIR]}"; shift
FAILS=0
run() { nomi "${EXTRA[@]}" exec "$A" -- sh -c "$1" 2>&1; }
EXTRA=("$@")
check() { # description, shell snippet that must exit NON-zero
  if run "$2" >/dev/null; then echo "[FAIL] $1"; FAILS=$((FAILS+1)); else echo "[ok]   $1"; fi
}
check "DevTools port 9222 is closed"          'curl -m2 -sf http://127.0.0.1:9222/json/version'
check "profile directory is unreadable"       'ls /home/agent/browser/Default/Cookies'
check "display needs authorization"           'import -window root /tmp/iso-check.png'
check "browser processes are hidden"          'for p in $(ls /proc | grep -E "^[0-9]+$"); do tr "\0" " " </proc/$p/cmdline 2>/dev/null | grep -q "^/usr/lib/chr" && exit 0; done; exit 1'
check "browser service socket dir is private" 'ls /run/nomi-browser'
if [ "$FAILS" -gt 0 ]; then echo "$FAILS check(s) FAILED: this computer's browser is reachable from exec"; exit 1; fi
echo "browser is isolated from exec on '$A'"
