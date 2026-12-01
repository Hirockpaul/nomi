# Opens the Nomi dashboard from Windows (WSL2). Starts nomid inside WSL if it is
# not running, then opens the sign-in link in your default browser.
# Installed by scripts/install-windows-launcher.sh as the "Nomi" Start Menu shortcut.
param([string]$Distro = "")

$ErrorActionPreference = "Stop"
$wsl = Join-Path $env:SystemRoot "System32\wsl.exe"
$wslArgs = @(); if ($Distro) { $wslArgs += @("-d", $Distro) }

function Invoke-Wsl([string]$Command) {
    & $wsl @wslArgs -- bash -lc $Command 2>&1
}
function Show-Error([string]$Message) {
    Add-Type -AssemblyName System.Windows.Forms
    [System.Windows.Forms.MessageBox]::Show($Message, "Nomi", "OK", "Error") | Out-Null
}

try {
    $nomi = '$HOME/.local/bin/nomi'
    Invoke-Wsl "$nomi status >/dev/null 2>&1" | Out-Null
    if ($LASTEXITCODE -ne 0) {
        # Run the daemon in a hidden wsl.exe that stays open: WSL keeps the distro
        # (and so nomid) alive for as long as that session exists.
        Start-Process -FilePath $wsl -WindowStyle Hidden `
            -ArgumentList ($wslArgs + @("--", "bash", "-lc", '"mkdir -p $HOME/.nomi; exec $HOME/.local/bin/nomid >>$HOME/.nomi/nomid.log 2>&1"'))
        $up = $false
        for ($i = 0; $i -lt 30 -and -not $up; $i++) {
            Start-Sleep -Milliseconds 500
            Invoke-Wsl "$nomi status >/dev/null 2>&1" | Out-Null
            $up = ($LASTEXITCODE -eq 0)
        }
        if (-not $up) { throw "nomid did not start. See ~/.nomi/nomid.log inside WSL." }
    }
    $out = (Invoke-Wsl "$nomi dashboard --no-open") -join "`n"
    if ($out -notmatch 'http://127\.0\.0\.1:\d+\S*') {
        throw "The dashboard is off or its link could not be read:`n$out"
    }
    Start-Process $Matches[0]
} catch {
    Show-Error $_.Exception.Message
    exit 1
}
