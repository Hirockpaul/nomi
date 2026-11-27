#!/usr/bin/env bash
# Installs the Firecracker VMM and a guest kernel into ~/.nomi/firecracker.
# Everything is downloaded over HTTPS into a fresh temp dir, checked against a
# pinned SHA-256, and only then moved into place or executed.
#   Firecracker: official GitHub release (its own published .sha256.txt must also match)
#   Kernel:      the Firecracker team's CI artifact (no vendor-published checksum;
#                the pin below is the hash of the file we reviewed and tested)
set -euo pipefail

FC_VERSION="v1.18.0"
FC_SHA256="1ac8eec866dd5eea14efecf6323e22b23eea24054545338a5b34bc5bca6623cd"
KERNEL_URL="https://s3.amazonaws.com/spec.ccfc.min/firecracker-ci/v1.13/x86_64/vmlinux-6.1.141"
KERNEL_SHA256="b36a4a1b10f33b9cfdcde3d1a787d9c090556a3edb211cd06d1f3f9a6c7e8724"

DEST="${NOMI_DIR:-$HOME/.nomi}/firecracker"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
[ "$(uname -m)" = "x86_64" ] || { echo "only x86_64 is supported by this script"; exit 1; }

check() { echo "$2  $1" | sha256sum -c - >/dev/null || { echo "CHECKSUM MISMATCH for $1; refusing to install" >&2; exit 1; }; }

echo "downloading firecracker $FC_VERSION ..."
curl -fsSL -o "$TMP/fc.tgz" "https://github.com/firecracker-microvm/firecracker/releases/download/$FC_VERSION/firecracker-$FC_VERSION-x86_64.tgz"
curl -fsSL -o "$TMP/fc.sha" "https://github.com/firecracker-microvm/firecracker/releases/download/$FC_VERSION/firecracker-$FC_VERSION-x86_64.tgz.sha256.txt"
check "$TMP/fc.tgz" "$FC_SHA256"
[ "$(awk '{print $1}' "$TMP/fc.sha")" = "$FC_SHA256" ] || { echo "pin differs from the release's published checksum" >&2; exit 1; }

echo "downloading guest kernel ..."
curl -fsSL -o "$TMP/vmlinux" "$KERNEL_URL"
check "$TMP/vmlinux" "$KERNEL_SHA256"

mkdir -p "$TMP/x" "$DEST/bin" "$DEST/kernel"
tar -xzf "$TMP/fc.tgz" -C "$TMP/x"
install -m 0755 "$TMP/x/release-$FC_VERSION-x86_64/firecracker-$FC_VERSION-x86_64" "$DEST/bin/firecracker"
install -m 0644 "$TMP/vmlinux" "$DEST/kernel/vmlinux"
echo "installed:"; "$DEST/bin/firecracker" --version | head -1; ls -l "$DEST/kernel/vmlinux" | awk '{print "  kernel: "$5" bytes"}'
