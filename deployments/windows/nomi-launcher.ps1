# Opens the Nomi dashboard from Windows (WSL2). Starts nomid inside WSL if it is
# not running, then opens the sign-in link in your default browser.
# Installed by scripts/install-windows-launcher.sh as the "Nomi" Start Menu shortcut.
# Everything it does is logged to %LOCALAPPDATA%\Nomi\launcher.log.
param([string]$Distro = "")

$ErrorActionPreference = "Stop"
$wsl = Join-Path $env:SystemRoot "System32\wsl.exe"
$wslArgs = @(); if ($Distro) { $wslArgs += @("-d", $Distro) }
$logFile = Join-Path $env:LOCALAPPDATA "Nomi\launcher.log"

function Log([string]$Message) {
    try { Add-Content -Path $logFile -Value ("{0} {1}" -f (Get-Date -Format "s"), $Message) } catch {}
}
# wsl.exe prints its own notices in UTF-16; read as bytes-per-char they contain NULs,
# which cut a message box short. Keep only what is readable.
function Clean([object]$Text) { (($Text | Out-String) -replace "`0", "").Trim() }

# Runs a command in WSL. Returns stdout only (wsl.exe's own notices go to stderr).
function Invoke-Wsl([string]$Command) {
    $err = [System.IO.Path]::GetTempFileName()
    try {
        $out = & $wsl @wslArgs -- bash -lc $Command 2>$err
        $script:wslExit = $LASTEXITCODE
        Log ("wsl: {0} -> exit {1}; stderr: {2}" -f $Command, $script:wslExit, (Clean (Get-Content $err -Raw -ErrorAction SilentlyContinue)))
        return (Clean $out)
    } finally { Remove-Item $err -ErrorAction SilentlyContinue }
}
function Show-Error([string]$Message) {
    Add-Type -AssemblyName System.Windows.Forms
    [System.Windows.Forms.MessageBox]::Show("$Message`n`nLog: $logFile", "Nomi", "OK", "Error") | Out-Null
}

try {
    Log "launcher started (distro '$Distro')"
    $nomi = '$HOME/.local/bin/nomi'
    Invoke-Wsl "$nomi status >/dev/null 2>&1" | Out-Null
    if ($script:wslExit -ne 0) {
        # Run the daemon in a hidden wsl.exe that stays open: WSL keeps the distro
        # (and so nomid) alive for as long as that session exists.
        Log "nomid is not running: starting it"
        Start-Process -FilePath $wsl -WindowStyle Hidden `
            -ArgumentList ($wslArgs + @("--", "bash", "-lc", '"mkdir -p $HOME/.nomi; exec $HOME/.local/bin/nomid >>$HOME/.nomi/nomid.log 2>&1"'))
        $up = $false
        for ($i = 0; $i -lt 40 -and -not $up; $i++) {
            Start-Sleep -Milliseconds 500
            Invoke-Wsl "$nomi status >/dev/null 2>&1" | Out-Null
            $up = ($script:wslExit -eq 0)
        }
        if (-not $up) { throw "nomid did not start. See ~/.nomi/nomid.log inside WSL." }
    }
    # The dashboard may need a moment after the daemon answers.
    $url = $null; $out = ""
    for ($i = 0; $i -lt 20 -and -not $url; $i++) {
        $out = Invoke-Wsl "$nomi dashboard --no-open"
        if ($out -match 'http://127\.0\.0\.1:\d+\S*') { $url = $Matches[0] } else { Start-Sleep -Milliseconds 500 }
    }
    if (-not $url) { throw "The dashboard is off or its link could not be read:`n$out" }
    Log "opening the dashboard"
    Start-Process $url
} catch {
    Log ("error: " + $_.Exception.Message)
    Show-Error $_.Exception.Message
    exit 1
}
