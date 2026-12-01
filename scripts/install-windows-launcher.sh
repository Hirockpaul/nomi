#!/usr/bin/env bash
# Windows (WSL2) only: puts a "Nomi" icon in the Start Menu that starts nomid if
# needed and opens the dashboard. Windows does not allow a script to pin to the
# taskbar, so after running this: Start Menu > Nomi > right-click > Pin to taskbar.
#   scripts/install-windows-launcher.sh [--desktop] [--uninstall]
set -euo pipefail
cd "$(dirname "$0")/.."
command -v powershell.exe >/dev/null 2>&1 && command -v wslpath >/dev/null 2>&1 \
  || { echo "this needs WSL2 with Windows interop (powershell.exe not found)" >&2; exit 1; }
DESKTOP=0; UNINSTALL=0
for a in "$@"; do case "$a" in --desktop) DESKTOP=1 ;; --uninstall) UNINSTALL=1 ;; -h|--help) sed -n '2,6p' "$0"; exit 0 ;; *) echo "unknown option: $a" >&2; exit 2 ;; esac; done

ps() { powershell.exe -NoProfile -NonInteractive -Command - | tr -d '\r'; }
LOCAL=$(echo '[Console]::Out.Write($env:LOCALAPPDATA)' | ps)
PROGRAMS=$(echo '[Console]::Out.Write([Environment]::GetFolderPath("Programs"))' | ps)
DESKTOP_DIR=$(echo '[Console]::Out.Write([Environment]::GetFolderPath("Desktop"))' | ps)
DEST="$LOCAL\\Nomi"
DEST_WSL=$(wslpath -u "$DEST")

if [ "$UNINSTALL" = 1 ]; then
  rm -f "$(wslpath -u "$PROGRAMS")/Nomi.lnk" "$(wslpath -u "$DESKTOP_DIR")/Nomi.lnk"
  rm -rf "$DEST_WSL"
  echo "removed the Nomi shortcut and $DEST (unpin it from the taskbar yourself if you pinned it)"
  exit 0
fi

mkdir -p "$DEST_WSL"
# Windows caches icons by path, so the icon file is named after its content: a new
# logo then shows up without clearing the cache.
ICON="nomi-$(sha256sum deployments/windows/nomi.ico | cut -c1-8).ico"
rm -f "$DEST_WSL"/nomi*.ico
cp deployments/windows/nomi.ico "$DEST_WSL/$ICON"
cp deployments/windows/nomi-launcher.ps1 "$DEST_WSL/"
DISTRO="${WSL_DISTRO_NAME:-}"
mk() { # path of the .lnk to create
  ps <<PS
\$s = (New-Object -ComObject WScript.Shell).CreateShortcut('$1')
\$s.TargetPath = "\$env:SystemRoot\\System32\\WindowsPowerShell\\v1.0\\powershell.exe"
\$s.Arguments = '-NoProfile -ExecutionPolicy Bypass -WindowStyle Hidden -File "$DEST\\nomi-launcher.ps1" -Distro "$DISTRO"'
\$s.IconLocation = '$DEST\\$ICON'
\$s.WindowStyle = 7
\$s.Description = 'Open the Nomi dashboard (starts nomid if needed)'
\$s.Save()
PS
}
mk "$PROGRAMS\\Nomi.lnk"
echo "created Start Menu shortcut: $PROGRAMS\\Nomi.lnk"
if [ "$DESKTOP" = 1 ]; then mk "$DESKTOP_DIR\\Nomi.lnk"; echo "created Desktop shortcut: $DESKTOP_DIR\\Nomi.lnk"; fi
echo "To pin it: Start Menu > Nomi > right-click > Pin to taskbar."
