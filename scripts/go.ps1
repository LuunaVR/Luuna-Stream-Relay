# Project-scoped Go wrapper (PowerShell). Keeps the Go toolchain download,
# module cache, build cache and temp files under <workspace>/.local/go and
# builds with -trimpath so binaries do not embed local absolute paths.
# Environment changes are scoped to this process only.
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$goBase = Join-Path $root '.local/go'
foreach ($d in 'path', 'mod', 'cache', 'tmp') {
    New-Item -ItemType Directory -Force -Path (Join-Path $goBase $d) | Out-Null
}
$env:GOPATH = Join-Path $goBase 'path'
$env:GOMODCACHE = Join-Path $goBase 'mod'
$env:GOCACHE = Join-Path $goBase 'cache'
$env:GOTMPDIR = Join-Path $goBase 'tmp'
$env:GOFLAGS = '-trimpath -mod=readonly'
$env:GOTOOLCHAIN = 'go1.27.4'
Push-Location $root
try {
    & go @args
    exit $LASTEXITCODE
} finally {
    Pop-Location
}
