#!/usr/bin/env bash
# DEV ONLY: swap nomi-guestd inside an existing (stopped) Firecracker computer's
# root disk without rebuilding the base image (which takes minutes).
# usage: scripts/fc-dev-patch-guestd.sh <data-dir> <agent>
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$HOME/.local/go/bin:$PATH"
D="$1"; A="$2"; IMG="$D/vms/$A/rootfs.ext4"
[ -f "$IMG" ] || { echo "no such disk: $IMG"; exit 1; }
PIDF="$D/vms/$A/firecracker.pid"
if [ -f "$PIDF" ] && kill -0 "$(cat "$PIDF")" 2>/dev/null; then echo "stop the computer first"; exit 1; fi
# a computer that was not shut down cleanly needs its journal replayed first
e2fsck -fp "$IMG" >/dev/null 2>&1 || true
BIN="$(mktemp -d)/nomi-guestd"
CGO_ENABLED=0 GOOS=linux go build -trimpath -o "$BIN" ./cmd/nomi-guestd
chmod 755 "$BIN"
P=/usr/local/bin/nomi-guestd
debugfs -w -R "rm $P" "$IMG" >/dev/null 2>&1 || true
debugfs -w -R "write $BIN $P" "$IMG" >/dev/null
for f in "uid 0" "gid 0" "mode 0100755"; do debugfs -w -R "set_inode_field $P $f" "$IMG" >/dev/null; done
debugfs -R "stat $P" "$IMG" 2>/dev/null | sed -n '1,3p'
rm -rf "$(dirname "$BIN")"
