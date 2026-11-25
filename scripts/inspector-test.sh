#!/usr/bin/env sh
# Twitch Inspector test through the relay (Windows, portable OBS).
#
#   REAL:      LSR_CONFIRM_PRIVATE_TEST=yes LSR_TWITCH_KEY_FILE=<file outside the repo> scripts/inspector-test.sh
#   REHEARSAL: LSR_REHEARSAL=yes scripts/inspector-test.sh
#              Same script, same relay and OBS code path, but the Twitch
#              config service and ingest are local fakes and the key is
#              synthetic. Nothing leaves this machine. It FAILS unless the
#              bandwidth-test flag is seen on both the configuration request
#              and the publish connection.
#
# A REAL run contacts Twitch with the owner's stream key. It never uses
# public mode: the relay runs in private-test mode, which forces
# "?bandwidthtest=true" on the GetClientConfiguration request and on the
# ingest publish name (the mechanism OBS's own bandwidth-test option uses).
# A query flag is not by itself a privacy guarantee: watch Twitch Inspector
# and the channel page, and use scripts/panic-stop.ps1 to abort.
#
# Stages (LSR_STAGE):
#   short (default)  ~1.5 min: OBS connects, session runs ~30 s, stops.
#   full             ~2.5 min: also OBS crash -> fallback -> OBS returns.
#
# Content is BLACK VIDEO with SILENT audio (an empty scene in a throwaway
# portable OBS profile; the installed OBS is not used), and the fallback clip
# is black and silent too. No patterns, flashes or tones, so if a stream were
# ever seen by viewers it would be a black screen with no sound.
#
# Fallback (LSR_FALLBACK):
#   file (default)   the OBS-recorded black clip .local/captures/fallback-black-16s.flv
#   generated        NO fallback is configured: the relay learns the encoder
#                    settings from OBS, prepares its own padded black screen
#                    (needs FFmpeg with libx265), and the test only starts the
#                    session once that clip is installed. The "full" stage then
#                    cuts OBS so the relay plays the generated clip to Twitch.
#
# Wording: "output=live" in the status lines below only means the relay's
# connection to Twitch is up. "mode=private-test" means it is a bandwidth-test
# session, not a public broadcast.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
STAGE=${LSR_STAGE:-short}
case "$STAGE" in short|full) ;; *) echo "LSR_STAGE must be short or full"; exit 1;; esac
REHEARSAL=${LSR_REHEARSAL:-no}
FBMODE=${LSR_FALLBACK:-file}
case "$FBMODE" in file|generated) ;; *) echo "LSR_FALLBACK must be file or generated"; exit 1;; esac
D=.local/inspector
BIN=.local/bin
FALLBACK=.local/captures/fallback-black-16s.flv
if [ "$FBMODE" = generated ]; then
  ffmpeg -hide_banner -encoders 2>/dev/null | grep -q libx265 || { echo "generated mode needs FFmpeg with libx265"; exit 1; }
  FALLBACK_JSON=''
  DATADIR_JSON='"data_dir": "data",'
else
  [ -f "$FALLBACK" ] || { echo "missing $FALLBACK"; exit 1; }
  FALLBACK_JSON="\"fallback_clip\": \"../../$FALLBACK\","
  DATADIR_JSON=''
fi
[ -z "${CI:-}" ] || { echo "refusing: never run in CI"; exit 1; }

rm -rf "$D"
mkdir -p "$D/secrets" "$D/logs"
./scripts/go.sh build -o "$BIN/" ./cmd/...
HASH=$("$BIN/lsr-dev.exe" keygen -out "$D/secrets/ingest.key")
"$BIN/lsr-dev.exe" keygen -out "$D/secrets/admin.token" >/dev/null

if [ "$REHEARSAL" = "yes" ]; then
  echo "synthetic-rehearsal-key" > "$D/secrets/output.key"
  KEYW=$(cygpath -m "$ROOT/$D/secrets/output.key")
  CONFIG_URL_JSON='"config_url": "http://127.0.0.1:19370/api/v3/GetClientConfiguration",'
  echo "MODE: REHEARSAL (local fakes only; nothing contacts Twitch)"
else
  [ "${LSR_CONFIRM_PRIVATE_TEST:-}" = "yes" ] || { echo "refusing: set LSR_CONFIRM_PRIVATE_TEST=yes (owner approval required for a real run)"; exit 1; }
  KEYFILE=${LSR_TWITCH_KEY_FILE:?set LSR_TWITCH_KEY_FILE to a key file outside the repository}
  [ -f "$KEYFILE" ] || { echo "refusing: key file not found"; exit 1; }
  KEYABS=$(CDPATH= cd -- "$(dirname -- "$KEYFILE")" && pwd)/$(basename -- "$KEYFILE")
  case "$KEYABS" in "$ROOT"/*) echo "refusing: the key file must be outside the repository"; exit 1;; esac
  # Shape check only; the value is never printed.
  head -n 1 "$KEYFILE" | tr -d '\r\n' | grep -Eq '^live_[0-9]{5,}_[A-Za-z0-9]{20,}$' || { echo "refusing: key file does not look like a plain stream key"; exit 1; }
  KEYW=$(cygpath -m "$KEYABS")
  CONFIG_URL_JSON=''
  echo "MODE: REAL private test (contacts Twitch with the owner's key; stage: $STAGE)"
fi

cat > "$D/relay.json" <<EOF
{
  "ingest": {"listen": "127.0.0.1:19361", "public_url": "rtmp://127.0.0.1:19361/app"},
  "control": {"listen": "127.0.0.1:18081", "admin_token_file": "secrets/admin.token"},
  "publishing": {"allow_private_test": true, "public_unlock": false},
  $DATADIR_JSON
  "channels": [{
    "id": "owner", "ingest_key_sha256": "$HASH", $FALLBACK_JSON
    "output": {$CONFIG_URL_JSON "stream_key_file": "$KEYW", "mode": "private-test", "enhanced_broadcasting": true},
    "delay_ms": 2000, "stall_timeout_ms": 1500, "return_stable_ms": 3000, "max_fallback_s": 120
  }]
}
EOF

TOK=$(cat "$D/secrets/admin.token")
API=http://127.0.0.1:18081/api/v1/channels/owner
PIDS=""
cleanup() {
  curl -s -m 3 -X DELETE -H "Authorization: Bearer $TOK" "$API/output" >/dev/null 2>&1 || true
  for p in $PIDS; do kill "$p" 2>/dev/null || true; done
}
trap cleanup EXIT INT TERM

if [ "$REHEARSAL" = "yes" ]; then
  "$BIN/lsr-dev.exe" fakeconfig -listen 127.0.0.1:19370 -ingest rtmp://127.0.0.1:19363/app > "$D/logs/fakeconfig.log" 2>&1 & PIDS="$PIDS $!"
  "$BIN/lsr-dev.exe" record -listen 127.0.0.1:19363 -out "$D/relay-out.flv" > "$D/logs/recorder.log" 2>&1 & PIDS="$PIDS $!"
fi
"$BIN/luuna-relay.exe" -config "$D/relay.json" > "$D/logs/relay.log" 2>&1 & PIDS="$PIDS $!"
sleep 1

FF=$(cygpath -w "$(command -v ffmpeg)")
RK=$(cygpath -w "$ROOT/$D/secrets/ingest.key")
obs() {
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/obs-capture.ps1 -Variant black -Name "inspector-$1" -Seconds "$2" -Ffmpeg "$FF" \
    -RelayConfigUrl "http://127.0.0.1:18081/api/v3/GetClientConfiguration" -RelayKeyFile "$RK" > "$D/logs/obs-$1.log" 2>&1
}
status() { curl -sf -m 5 -H "Authorization: Bearer $TOK" "$API/status" | sed 's/"[a-z]*":{[^{}]*}//g' | sed -n 's/.*"output":"\([a-z]*\)".*"mode":"\([a-z-]*\)".*"source":"\([a-z]*\)".*/   output=\1 mode=\2 source=\3/p'; }

# Waits until the relay has installed its own fallback (generated mode).
wait_generated() {
  i=0
  while [ "$i" -lt 120 ]; do
    r=$(curl -sf -m 5 -H "Authorization: Bearer $TOK" "$API/status" | python -c "
import sys, json
s = json.load(sys.stdin)
f, g = s['fallback'], s['generation']
print('ready' if f['loaded'] and s['inputConnected'] else 'waiting', f.get('source', '-'), f.get('bytes', 0), g['state'], g.get('reason', ''), g.get('error', ''))" 2>/dev/null || echo "waiting")
    case "$r" in ready*) echo "   generated fallback installed: $r"; return 0;; esac
    i=$((i + 3)); [ $((i % 15)) -eq 0 ] && echo "   waiting for the relay to learn OBS and prepare its fallback ($r)"
    sleep 3
  done
  echo "   FAIL: no generated fallback after 120 s"; return 1
}
# One line of how fast the relay is sending right now.
rate() { curl -sf -m 5 -H "Authorization: Bearer $TOK" "$API/status" | python -c "
import sys, json
s = json.load(sys.stdin)
print('   source=%s out=%.2f Mbps in=%.2f Mbps reconnects/flushes=%s/%s' % (s['source'], s['outputBitrateBps']/1e6, s['inputBitrateBps']/1e6, s['stats']['fallbackActivations'], s['stats']['outputFlushes']))" 2>/dev/null || true; }

echo "[1] portable OBS #1 starting (relay negotiates the configuration)"
if [ "$STAGE" = "short" ]; then OBS1=45; else OBS1=45; fi
if [ "$FBMODE" = generated ]; then OBS1=75; fi
obs 1 "$OBS1" & OBS1P=$!
if [ "$FBMODE" = generated ]; then wait_generated; else sleep 12; fi
echo "[2] starting the PRIVATE TEST (bandwidth-test) connection to Twitch  (watch Twitch Inspector now)"
curl -s -m 10 -X POST -H "Authorization: Bearer $TOK" -H "Content-Type: application/json" -d '{"confirmMode":"private-test"}' "$API/output"; echo
sleep 5; status

if [ "$STAGE" = "short" ]; then
  sleep 20; status
  echo "[3] stopping the outgoing session (~30 s after start)"
  curl -s -m 10 -X DELETE -H "Authorization: Bearer $TOK" "$API/output"; echo
  sleep 2; status
  wait "$OBS1P" || true
else
  wait "$OBS1P" || true
  echo "[3] OBS #1 closed -> relay should be on fallback"
  sleep 5; status; rate
  sleep 15; rate
  echo "[4] portable OBS #2 starting (cached configuration)"
  obs 2 45 & OBS2=$!
  sleep 15; status
  wait "$OBS2" || true
  echo "[5] stopping the outgoing session"
  curl -s -m 10 -X DELETE -H "Authorization: Bearer $TOK" "$API/output"; echo
fi
curl -sf -m 5 -H "Authorization: Bearer $TOK" "$API/status" > "$D/status.json" || true
python -c "import json;s=json.load(open('$D/status.json'));[print('  ',e['time'][11:19],e['message']) for e in s['events']]" || true

if [ "$REHEARSAL" = "yes" ]; then
  sleep 2
  echo "--- rehearsal assertions"
  ok=1
  if [ "$FBMODE" = generated ]; then
    # The whole outgoing stream (OBS frames, the splice, the generated fallback) must decode cleanly.
    "$BIN/lsr-dev.exe" extract -in "$D/relay-out.flv" -dir "$D/out" >/dev/null 2>&1 || true
    errs=$(ffmpeg -nostdin -v error -i "$D/out/video-0.hevc" -f null - 2>&1 | wc -l)
    [ "$errs" = 0 ] && echo "PASS the outgoing video decodes with 0 errors (generated fallback included)" || { echo "FAIL $errs decode complaints in the outgoing video"; ok=0; }
    grep -q "fallback black screen prepared" "$D/status.json" && echo "PASS the relay prepared its own black screen" || { echo "FAIL no generated black screen"; ok=0; }
  fi
  grep -q "bandwidthtest=true" "$D/logs/fakeconfig.log" && echo "PASS config request carried the test flag" || { echo "FAIL config request lacked the test flag"; ok=0; }
  grep -q 'bandwidthtest="true"' "$D/logs/recorder.log" && echo "PASS publish connection carried the test flag" || { echo "FAIL publish lacked the test flag"; ok=0; }
  grep -q "clientConfigId=true" "$D/logs/recorder.log" && echo "PASS publish carried clientConfigId" || { echo "FAIL publish lacked clientConfigId"; ok=0; }
  grep -q "installed OBS configuration unchanged" "$D/logs/obs-1.log" && echo "PASS installed OBS configuration unchanged" || { echo "FAIL installed OBS configuration check"; ok=0; }
  [ "$ok" = 1 ] && echo "REHEARSAL PASS" || { echo "REHEARSAL FAIL"; exit 1; }
else
  tail -n 2 "$D/logs/obs-1.log"
fi
