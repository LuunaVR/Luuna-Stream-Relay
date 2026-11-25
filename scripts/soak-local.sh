#!/usr/bin/env sh
# Soak test: the real relay as its own process, fed a production-rate (about
# 9 Mbps) synthetic stream through a simulated bad internet link into a fake
# Twitch (also behind a bad link), with random trouble for the whole run.
# Everything is loopback; nothing contacts Twitch or any external service.
#
#   scripts/soak-local.sh [duration]      default 10m; e.g. 1h, 6h
#   SOAK_CALM=1 scripts/soak-local.sh 5m  baseline run with no trouble
#   SOAK_SEED=7 ...                       different trouble schedule
#
# Writes .local/soak/soak.csv (one row per 5 s) and prints a summary.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
DURATION=${1:-10m}
D=.local/soak
BIN=.local/bin
rm -rf "$D"
mkdir -p "$D/secrets" "$D/logs"
./scripts/go.sh build -o "$BIN/" ./cmd/...
EXE=""
[ -f "$BIN/luuna-relay.exe" ] && EXE=".exe"

HASH=$("$BIN/lsr-dev$EXE" keygen -out "$D/secrets/ingest.key")
"$BIN/lsr-dev$EXE" keygen -out "$D/secrets/admin.token" >/dev/null
echo "synthetic-soak-sink-key" > "$D/secrets/output.key"
"$BIN/lsr-dev$EXE" mkclip -out "$D/fallback.flv" -frames 1920   # 32 s at 60 fps
cat > "$D/relay.json" <<EOT
{
  "ingest": {"listen": "127.0.0.1:19381"},
  "control": {"listen": "127.0.0.1:18082", "admin_token_file": "secrets/admin.token"},
  "publishing": {"allow_private_test": false, "public_unlock": false},
  "channels": [{
    "id": "dev", "ingest_key_sha256": "$HASH", "fallback_clip": "fallback.flv",
    "output": {"server_url": "rtmp://127.0.0.1:19391/app", "stream_key_file": "secrets/output.key", "mode": "local"},
    "delay_ms": 2000, "stall_timeout_ms": 1500, "return_stable_ms": 3000
  }]
}
EOT

PIDS=""
cleanup() { for p in $PIDS; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT INT TERM
"$BIN/luuna-relay$EXE" -config "$D/relay.json" > "$D/logs/relay.log" 2>&1 & PIDS="$PIDS $!"
sleep 1
EXTRA=""
[ "${SOAK_CALM:-}" = "1" ] && EXTRA="-calm"
"$BIN/lsr-dev$EXE" soak -duration "$DURATION" -token-file "$D/secrets/admin.token" -ingest-key-file "$D/secrets/ingest.key" \
  -csv "$D/soak.csv" -seed "${SOAK_SEED:-1}" $EXTRA
