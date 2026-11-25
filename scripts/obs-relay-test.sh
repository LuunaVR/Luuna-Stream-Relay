#!/usr/bin/env sh
# Local Enhanced Broadcasting integration test with the REAL OBS code path.
# Windows only (uses the portable OBS and scripts/obs-capture.ps1).
#
#   portable OBS (Twitch service, server Auto, relay key, --config-url)
#     -> relay GetClientConfiguration proxy -> fake config service (lsr-dev fakeconfig)
#     -> OBS publishes to the relay ingest -> relay outgoing session -> local recorder
#
# Nothing contacts Twitch: the relay runs in local mode, its config upstream
# is the loopback fake, and OBS's --config-url points at the relay.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
D=.local/obsrelay
BIN=.local/bin
FALLBACK=.local/captures/fallback-16s.flv
[ -f "$FALLBACK" ] || { echo "missing $FALLBACK (run scripts/obs-capture.ps1 -Variant fallback -Seconds 16 -Name fallback-16s)"; exit 1; }
rm -rf "$D"
mkdir -p "$D/secrets" "$D/logs"
./scripts/go.sh build -o "$BIN/" ./cmd/...

HASH=$("$BIN/lsr-dev.exe" keygen -out "$D/secrets/ingest.key")
"$BIN/lsr-dev.exe" keygen -out "$D/secrets/admin.token" >/dev/null
echo "synthetic-twitch-key" > "$D/secrets/output.key"
cat > "$D/relay.json" <<EOF
{
  "ingest": {"listen": "127.0.0.1:19361", "public_url": "rtmp://127.0.0.1:19361/app"},
  "control": {"listen": "127.0.0.1:18081", "admin_token_file": "secrets/admin.token"},
  "publishing": {"allow_private_test": false, "public_unlock": false},
  "channels": [{
    "id": "dev", "ingest_key_sha256": "$HASH", "fallback_clip": "../../$FALLBACK",
    "output": {"stream_key_file": "secrets/output.key", "mode": "local",
               "enhanced_broadcasting": true,
               "config_url": "http://127.0.0.1:19370/api/v3/GetClientConfiguration"},
    "delay_ms": 2000, "stall_timeout_ms": 1500, "return_stable_ms": 3000
  }]
}
EOF

PIDS=""
cleanup() { for p in $PIDS; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT INT TERM
"$BIN/lsr-dev.exe" fakeconfig -listen 127.0.0.1:19370 -ingest rtmp://127.0.0.1:19363/app > "$D/logs/fakeconfig.log" 2>&1 & PIDS="$PIDS $!"
"$BIN/lsr-dev.exe" record -listen 127.0.0.1:19363 -out "$D/relay-out.flv" -seconds 15 > "$D/logs/recorder.log" 2>&1 & REC=$!
"$BIN/luuna-relay.exe" -config "$D/relay.json" > "$D/logs/relay.log" 2>&1 & PIDS="$PIDS $!"
sleep 1

FF=$(cygpath -w "$(command -v ffmpeg)")
KEYW=$(cygpath -w "$ROOT/$D/secrets/ingest.key")
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/obs-capture.ps1 -Name obsrelay -Seconds 30 -Ffmpeg "$FF" \
  -RelayConfigUrl "http://127.0.0.1:18081/api/v3/GetClientConfiguration" -RelayKeyFile "$KEYW" > "$D/logs/obs.log" 2>&1 &
OBS=$!

TOK=$(cat "$D/secrets/admin.token")
API=http://127.0.0.1:18081/api/v1/channels/dev
sleep 8
echo "--- status before start (OBS connected, no output expected):"
curl -sf -H "Authorization: Bearer $TOK" "$API/status" | sed -n 's/.*"output":"\([a-z]*\)".*"inputConnected":\([a-z]*\).*/output=\1 inputConnected=\2/p'
curl -sf -X POST -H "Authorization: Bearer $TOK" -H "Content-Type: application/json" -d '{"confirmMode":"local"}' "$API/output"; echo
wait "$REC" || true
curl -sf -H "Authorization: Bearer $TOK" "$API/status" > "$D/status.json" || true
curl -sf -X DELETE -H "Authorization: Bearer $TOK" "$API/output" >/dev/null || true
wait "$OBS" || true
echo "--- fake config service:"; cat "$D/logs/fakeconfig.log"
echo "--- recorder:"; cat "$D/logs/recorder.log"
echo "--- portable OBS:"; tail -4 "$D/logs/obs.log"
"$BIN/lsr-dev.exe" inspect -in "$D/relay-out.flv"
