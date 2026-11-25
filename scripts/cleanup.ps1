# Project-scoped cleanup for Luuna Stream Relay (PowerShell).
#
#   scripts/cleanup.ps1 [-Level stop|build|runtime|all] [-Apply]
#
# Default is a DRY RUN. With -Apply you must type the project name to
# confirm. See scripts/cleanup.sh for the meaning of each level. Never touches
# source files, other Docker projects, shared caches, global config or OBS.
param(
    [ValidateSet('stop', 'build', 'runtime', 'all')][string]$Level = 'stop',
    [switch]$Apply
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root
if (-not (Select-String -Path 'go.mod' -Pattern '^module github.com/LuunaVR/Luuna-Stream-Relay$' -Quiet)) {
    throw 'refusing: not the project root'
}
$project = 'luuna-stream-relay'
$rank = @{ stop = 1; build = 2; runtime = 3; all = 4 }[$Level]

$haveDocker = $false
if (Get-Command docker -ErrorAction SilentlyContinue) {
    docker info *> $null
    $haveDocker = ($LASTEXITCODE -eq 0)
}

$plan = @()
if ($haveDocker) {
    $plan += "docker compose -p $project stop"
    if ($rank -ge 4) {
        $plan += "docker compose -p $project down --volumes (this project only)"
        $plan += 'docker image rm luuna-relay:dev (if present)'
    }
} else {
    $plan += '(Docker not available or not running: no Docker actions)'
}
$paths = @()
if ($rank -ge 2) { $paths += '.local/bin', '.local/go', '.local/tools' }
if ($rank -ge 3) { $paths += '.local/smoke', '.local/dev', '.local/logs', '.local/captures', '.local/splice', '.local/scratch', '.local/obs' }
if ($rank -ge 4) { $paths += '.local' }
$paths = $paths | Where-Object { Test-Path $_ }
$plan += $paths | ForEach-Object { "remove $_" }

Write-Host "Cleanup level: $Level"
Write-Host 'Planned actions:'
$plan | ForEach-Object { Write-Host "  - $_" }
if (-not $Apply) {
    Write-Host "`nDry run only. Re-run with -Apply to perform these actions."
    exit 0
}
$answer = Read-Host "Type the project name ($project) to confirm"
if ($answer -ne $project) { Write-Host 'not confirmed; nothing changed'; exit 1 }

if ($haveDocker) {
    docker compose -p $project stop
    if ($rank -ge 4) {
        docker compose -p $project down --volumes
        docker image rm luuna-relay:dev 2>$null
    }
}
foreach ($p in $paths) {
    $full = (Resolve-Path $p).Path
    if (-not $full.StartsWith($root)) { throw "refusing to remove outside the project: $p" }
    Remove-Item -LiteralPath $full -Recurse -Force
    Write-Host "removed $p"
}
Write-Host 'done'
