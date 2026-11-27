#!/usr/bin/env bash
# Installs nomid as a systemd service running as a dedicated "nomi" user, and
# shares its API socket with a group of administrators.
#
#   sudo ./scripts/install-service.sh [admin-group]     (default group: nomi-admin)
#
# Nothing here is done silently: it prints each step. UNTESTED on a real host.
set -euo pipefail
[ "$(id -u)" = 0 ] || { echo "run as root (sudo)"; exit 1; }
cd "$(dirname "$0")/.."
GROUP="${1:-nomi-admin}"
DATA=/var/lib/nomi

[ -x bin/nomid ] && [ -x bin/nomi ] || { echo "build first: go build -o bin/ ./cmd/nomi ./cmd/nomid"; exit 1; }

id nomi >/dev/null 2>&1 || { echo "creating system user nomi"; useradd --system --home-dir "$DATA" --shell /usr/sbin/nologin nomi; }
getent group "$GROUP" >/dev/null || { echo "creating group $GROUP"; groupadd "$GROUP"; }
for g in docker kvm; do getent group "$g" >/dev/null && usermod -aG "$g" nomi || true; done

install -m 0755 bin/nomid bin/nomi /usr/local/bin/
install -d -o nomi -g nomi -m 0700 "$DATA"
[ -f "$DATA/config.yaml" ] || install -o nomi -g nomi -m 0600 /dev/null "$DATA/config.yaml"
sed "s/^Group=nomi-admin/Group=$GROUP/" deployments/systemd/nomid.service > /etc/systemd/system/nomid.service
chmod 0644 /etc/systemd/system/nomid.service

cat <<MSG

Installed. Two steps remain, in this order:
  1. Start it once WITHOUT the shared socket and set the administrator passphrase:
       sudo systemctl enable --now nomid
       sudo -u nomi nomi --data-dir $DATA admin init
  2. Then share the socket with the '$GROUP' group:
       printf 'socket: /run/nomi/nomid.sock\nsocket_group: %s\n' $GROUP | sudo tee -a $DATA/config.yaml
       sudo systemctl restart nomid
       sudo usermod -aG $GROUP <your-user>      # log out and in again
     and use the CLI with:  nomi --socket /run/nomi/nomid.sock status
     (the data directory is private to the daemon, so administrators talk to it only through the socket)
nomid refuses to share the socket until a passphrase exists.
MSG
