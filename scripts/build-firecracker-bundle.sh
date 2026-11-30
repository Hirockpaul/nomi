#!/usr/bin/env bash
# Builds the self-contained Firecracker bundle used by `install.sh --release`:
#   firecracker/bin/firecracker        pinned VMM (checksum-verified)
#   firecracker/kernel/vmlinux         pinned guest kernel (checksum-verified)
#   firecracker/base/bundle-<ver>.ext4 prebuilt guest root filesystem
# so a KVM machine needs neither Docker nor a registry pull. x86_64 only.
# Needs: docker, go, curl, tar, sha256sum. Run from anywhere:
#   scripts/build-firecracker-bundle.sh OUTDIR VERSION      (VERSION like 0.1.0)
set -euo pipefail
OUT="${1:?usage: build-firecracker-bundle.sh OUTDIR VERSION}"; VER="${2:?usage: build-firecracker-bundle.sh OUTDIR VERSION}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
[ "$(uname -m)" = "x86_64" ] || { echo "the Firecracker bundle is x86_64 only" >&2; exit 1; }
ROOTFS_MB="${NOMI_ROOTFS_MB:-2560}"   # keep equal to firecracker.Config.RootfsMB's default
OUT="$(mkdir -p "$OUT" && cd "$OUT" && pwd)"
STAGE="$(mktemp -d)"; CTX="$(mktemp -d)"
trap 'rm -rf "$STAGE" "$CTX"; docker rm -f "nomi-bundle-$$" >/dev/null 2>&1 || true' EXIT

echo "== VMM and kernel (pinned)"
NOMI_DIR="$STAGE" "$ROOT/scripts/install-firecracker.sh"

echo "== guest image"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$CTX/nomi-guestd" ./cmd/nomi-guestd \
  && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$CTX/nomi-egress" ./cmd/nomi-egress)
IMG="nomi-bundle:$$"
docker build -q -t "$IMG" -f "$ROOT/deployments/guest/Dockerfile" "$CTX" >/dev/null

echo "== root filesystem (same steps as the daemon's own build, internal/runtime/firecracker/disks.go buildScript)"
mkdir -p "$STAGE/firecracker/base" "$CTX/out"
docker create --name "nomi-bundle-$$" "$IMG" >/dev/null
docker export "nomi-bundle-$$" | docker run -i --rm --user 0 -v "$CTX/out:/out" --entrypoint sh "$IMG" -c "set -e
mkdir /r
tar -x -C /r --exclude='./dev/*' --exclude='./proc/*' --exclude='./sys/*' --exclude='./.dockerenv' \\
    --exclude='./etc/hostname' --exclude='./etc/hosts' --exclude='./etc/resolv.conf'
mkdir -p /r/dev /r/proc /r/sys /r/tmp /r/run /r/mnt/data /r/.oldroot /r/etc/nomi-ca /r/home/agent/workspace /r/home/agent/browser
chmod 1777 /r/tmp
mke2fs -t ext4 -F -q -m 0 -L nomiroot -d /r /out/rootfs.ext4 ${ROOTFS_MB}M
chown $(id -u):$(id -g) /out/rootfs.ext4"
mv "$CTX/out/rootfs.ext4" "$STAGE/firecracker/base/bundle-$VER.ext4"
docker rmi -f "$IMG" >/dev/null 2>&1 || true

echo "== package"
TAR="$OUT/nomi-firecracker_${VER}_linux_amd64.tar.gz"
tar -C "$STAGE" -S -czf "$TAR" firecracker/bin/firecracker firecracker/kernel/vmlinux "firecracker/base/bundle-$VER.ext4"
ls -l "$TAR"
