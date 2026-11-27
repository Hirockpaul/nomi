#!/usr/bin/env bash
# Builds the dashboard (web/) and copies it into the Go embed directory.
# Rebuild nomid afterwards: go build -o bin/ ./cmd/nomid
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$HOME/.nvm/versions/node/$(ls "$HOME/.nvm/versions/node" 2>/dev/null | tail -1)/bin:$PATH"
cd web
[ -d node_modules ] || npm ci
npm run build
cd ..
rm -rf internal/dashboard/dist
mkdir -p internal/dashboard/dist
cp -r web/dist/. internal/dashboard/dist/
echo "dashboard copied to internal/dashboard/dist ($(du -sh internal/dashboard/dist | cut -f1))"
