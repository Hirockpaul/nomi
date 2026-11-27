#!/usr/bin/env bash
# Builds the guest agent binary and the nomi-guest Docker image.
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$HOME/.local/go/bin:$PATH"
IMAGE="${1:-nomi-guest:dev}"
CTX=build/guest
mkdir -p "$CTX"
CGO_ENABLED=0 GOOS=linux go build -trimpath -o "$CTX/nomi-guestd" ./cmd/nomi-guestd
CGO_ENABLED=0 GOOS=linux go build -trimpath -o "$CTX/nomi-egress" ./cmd/nomi-egress
docker build -t "$IMAGE" -f deployments/guest/Dockerfile "$CTX"
echo "built $IMAGE"
