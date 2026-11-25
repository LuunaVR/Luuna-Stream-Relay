# EMERGENCY STOP for local and Twitch Inspector tests. Run from a SECOND
# terminal:   powershell -ExecutionPolicy Bypass -File scripts/panic-stop.ps1
#
# 1. Asks the relay to end its outgoing session cleanly (sends the RTMP
#    unpublish, then closes), with a 3 s limit so a hung relay cannot delay
#    step 2.
# 2. Force-kills ONLY this project's processes: the relay, the dev tools, and
#    the portable OBS under .local/obs (never an installed OBS).
#
# This stops OUR connection to Twitch. Twitch may keep a stream "live" for a
# short reconnect window after a connection drops (length not verified). If a
# public broadcast was started, also use Twitch's own controls, for example
# resetting the stream key (Creator Dashboard > Settings > Stream). That is
# not verified to end a live stream instantly (this has not been
# tested). Notifications already sent cannot be undone.
$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot

foreach ($run in '.local/inspector', '.local/obsrelay', '.local/splice', '.local/smoke') {
    $tokenFile = Join-Path $root "$run/secrets/admin.token"
    $cfg = Join-Path $root "$run/relay.json"
    if (-not (Test-Path $tokenFile) -or -not (Test-Path $cfg)) { continue }
    $conf = Get-Content -Raw $cfg | ConvertFrom-Json
    $listen = $conf.control.listen
    $token = (Get-Content -Raw $tokenFile).Trim()
    foreach ($ch in $conf.channels) {
        try {
            $null = Invoke-WebRequest -UseBasicParsing -Method Delete -TimeoutSec 3 `
                -Uri "http://$listen/api/v1/channels/$($ch.id)/output" `
                -Headers @{ Authorization = "Bearer $token" }
            Write-Host "relay ($run): output stop acknowledged"
        } catch {
            Write-Host "relay ($run): not reachable (nothing to stop, or already down)"
        }
    }
}

$portableObs = (Join-Path $root '.local/obs/portable') -replace '/', '\'
$killed = 0
Get-Process -ErrorAction SilentlyContinue | ForEach-Object {
    $path = $null
    try { $path = $_.Path } catch { }
    if (-not $path) { return }
    $isRelay = $_.ProcessName -in @('luuna-relay', 'lsr-dev') -and $path.StartsWith($root, [StringComparison]::OrdinalIgnoreCase)
    $isPortableObs = $_.ProcessName -eq 'obs64' -and $path.StartsWith($portableObs, [StringComparison]::OrdinalIgnoreCase)
    if ($isRelay -or $isPortableObs) {
        Stop-Process -Id $_.Id -Force
        Write-Host "killed $($_.ProcessName) (pid $($_.Id))"
        $killed++
    }
}
if ($killed -eq 0) { Write-Host 'no project processes were running' }
Write-Host 'done. If anything may have gone public, also check your channel and reset the stream key (Creator Dashboard > Settings > Stream).'
