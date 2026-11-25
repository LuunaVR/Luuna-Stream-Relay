#!/usr/bin/env sh
# Real-codec splice test (local only). Replays a real OBS Enhanced
# Broadcasting capture into the relay, simulates an encoder crash, lets the
# relay run on a fallback clip captured through OBS, reconnects, and records
# the relay's output for decoding/analysis.
#
# Prerequisites (see scripts/obs-capture.ps1):
#   .local/captures/eb-1440p60.flv   live capture (>= 20 s)
#   .local/captures/fallback-16s.flv fallback capture (same encoder settings)
#
#   scripts/real-splice-test.sh
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
D=.local/splice
BIN=.local/bin
LIVE=.local/captures/eb-1440p60.flv
FALLBACK=.local/captures/fallback-16s.flv
for f in "$LIVE" "$FALLBACK"; do [ -f "$f" ] || { echo "missing $f (run scripts/obs-capture.ps1)"; exit 1; }; done
rm -rf "$D"
mkdir -p "$D/secrets" "$D/logs"
./scripts/go.sh build -o "$BIN/" ./cmd/...
EXE=""
[ -f "$BIN/luuna-relay.exe" ] && EXE=".exe"

HASH=$("$BIN/lsr-dev$EXE" keygen -out "$D/secrets/ingest.key")
"$BIN/lsr-dev$EXE" keygen -out "$D/secrets/admin.token" >/dev/null
echo "synthetic-recorder-key" > "$D/secrets/output.key"
cat > "$D/relay.json" <<EOF
{
  "ingest": {"listen": "127.0.0.1:19361"},
  "control": {"listen": "127.0.0.1:18081", "admin_token_file": "secrets/admin.token"},
  "publishing": {"allow_private_test": false, "public_unlock": false},
  "channels": [{
    "id": "dev", "ingest_key_sha256": "$HASH", "fallback_clip": "../../$FALLBACK",
    "output": {"server_url": "rtmp://127.0.0.1:19363/app", "stream_key_file": "secrets/output.key", "mode": "local"},
    "delay_ms": 2000, "stall_timeout_ms": 1500, "return_stable_ms": 3000
  }]
}
EOF

PIDS=""
cleanup() { for p in $PIDS; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT INT TERM

"$BIN/lsr-dev$EXE" record -listen 127.0.0.1:19363 -out "$D/relay-out.flv" -seconds 32 > "$D/logs/recorder.log" 2>&1 & REC=$!
"$BIN/luuna-relay$EXE" -config "$D/relay.json" > "$D/logs/relay.log" 2>&1 & PIDS="$PIDS $!"
sleep 1
TOK=$(cat "$D/secrets/admin.token")
API=http://127.0.0.1:18081/api/v1/channels/dev

echo "t=0   OBS (replay) connects"
"$BIN/lsr-dev$EXE" replay -in "$LIVE" -url rtmp://127.0.0.1:19361/app -key-file "$D/secrets/ingest.key" -seconds 10 -crash > "$D/logs/replay1.log" 2>&1 & PIDS="$PIDS $!"
sleep 2
echo "t=2   start outgoing session"
curl -sf -X POST -H "Authorization: Bearer $TOK" -H "Content-Type: application/json" -d '{"confirmMode":"local"}' "$API/output" >/dev/null
sleep 16
echo "t=18  OBS reconnects (crashed at t=10)"
"$BIN/lsr-dev$EXE" replay -in "$LIVE" -url rtmp://127.0.0.1:19361/app -key-file "$D/secrets/ingest.key" > "$D/logs/replay2.log" 2>&1 & PIDS="$PIDS $!"
wait "$REC" || true
curl -sf -H "Authorization: Bearer $TOK" "$API/status" > "$D/status.json" || true
curl -sf -X DELETE -H "Authorization: Bearer $TOK" "$API/output" >/dev/null || true
cat "$D/logs/recorder.log"
"$BIN/lsr-dev$EXE" inspect -in "$D/relay-out.flv"
