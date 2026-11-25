#!/usr/bin/env sh
# Local end-to-end smoke test. Everything stays on loopback and under
# <workspace>/.local/smoke; no external service is contacted.
#
#   synthetic encoder -> luuna-relay ingest -> fake ingest sink
#
# Steps: input connects (must NOT start output) -> start via control API ->
# encoder disappears (fallback) -> encoder reconnects (return) -> stop.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
D=.local/smoke
BIN=.local/bin
rm -rf "$D"
mkdir -p "$D/secrets" "$D/logs" "$BIN"
./scripts/go.sh build -o "$BIN/" ./cmd/...
EXE=""
[ -f "$BIN/luuna-relay.exe" ] && EXE=".exe"

HASH=$("$BIN/lsr-dev$EXE" keygen -out "$D/secrets/ingest.key")
"$BIN/lsr-dev$EXE" keygen -out "$D/secrets/admin.token" >/dev/null
echo "synthetic-sink-key" > "$D/secrets/output.key"
"$BIN/lsr-dev$EXE" mkclip -out "$D/fallback.flv" -frames 960
cat > "$D/relay.json" <<EOF
{
  "ingest": {"listen": "127.0.0.1:19351"},
  "control": {"listen": "127.0.0.1:18080", "admin_token_file": "secrets/admin.token"},
  "publishing": {"allow_private_test": false, "public_unlock": false},
  "channels": [{
    "id": "dev", "ingest_key_sha256": "$HASH", "fallback_clip": "fallback.flv",
    "output": {"server_url": "rtmp://127.0.0.1:19350/app", "stream_key_file": "secrets/output.key", "mode": "local"},
    "delay_ms": 2000, "stall_timeout_ms": 1500, "return_stable_ms": 3000
  }]
}
EOF

PIDS=""
cleanup() { for p in $PIDS; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT INT TERM

"$BIN/lsr-dev$EXE" sink -listen 127.0.0.1:19350 > "$D/logs/sink.log" 2>&1 & PIDS="$PIDS $!"
"$BIN/luuna-relay$EXE" -config "$D/relay.json" > "$D/logs/relay.log" 2>&1 & PIDS="$PIDS $!"
sleep 1

TOK=$(cat "$D/secrets/admin.token")
API=http://127.0.0.1:18080/api/v1/channels/dev
status() { curl -sf -H "Authorization: Bearer $TOK" "$API/status"; }
# Nested objects (fallback, recording) have keys of their own, such as "source";
# drop them so only the top-level field is read.
field() { status | sed 's/"[a-z]*":{[^{}]*}//g' | sed -n "s/.*\"$1\":\"\([a-z-]*\)\".*/\1/p"; }
fail() { echo "SMOKE FAIL: $*"; echo "--- relay log"; cat "$D/logs/relay.log"; exit 1; }

"$BIN/lsr-dev$EXE" synth -url rtmp://127.0.0.1:19351/app -key-file "$D/secrets/ingest.key" -source 1 -seconds 8 > "$D/logs/synth1.log" 2>&1 & PIDS="$PIDS $!"
sleep 2
[ "$(field output)" = "idle" ] || fail "input connection started the output"
grep -q "session 1" "$D/logs/sink.log" && fail "sink received a session before start"

code=$(curl -s -o /dev/null -w "%{http_code}" -X POST -H "Authorization: Bearer wrong" "$API/output")
[ "$code" = "401" ] || fail "unauthenticated start returned $code"
curl -sf -X POST -H "Authorization: Bearer $TOK" -H "Content-Type: application/json" -d '{"confirmMode":"local"}' "$API/output" >/dev/null || fail "start failed"
sleep 3
[ "$(field source)" = "input" ] || fail "expected source input, got $(field source)"

sleep 6   # synth 1 exits: encoder gone
[ "$(field source)" = "fallback" ] || fail "expected fallback after encoder loss, got $(field source)"
[ "$(field output)" = "live" ] || fail "output must stay live during input outage"

"$BIN/lsr-dev$EXE" synth -url rtmp://127.0.0.1:19351/app -key-file "$D/secrets/ingest.key" -source 2 -seconds 15 > "$D/logs/synth2.log" 2>&1 & PIDS="$PIDS $!"
sleep 9
[ "$(field source)" = "input" ] || fail "expected return to input after reconnect, got $(field source)"

curl -sf -X DELETE -H "Authorization: Bearer $TOK" "$API/output" >/dev/null || fail "stop failed"
sleep 3
[ "$(field output)" = "idle" ] || fail "output did not stop"
summary=$(grep "session 1:" "$D/logs/sink.log" | tail -1)
echo "sink: $summary"
grep -q "VIOLATION" "$D/logs/sink.log" && fail "sink reported violations"
case "$summary" in *"violations=0 ended=true"*) ;; *) fail "unexpected sink summary";; esac
grep -q "session 2" "$D/logs/sink.log" && fail "more than one outgoing session"
echo "SMOKE PASS"
