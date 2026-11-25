#!/usr/bin/env sh
# Local demo of the control page: the relay, a fake Twitch ingest, a fake Twitch
# login (synthetic accounts), and a stand-in OBS replaying a real OBS capture in
# a loop. Everything is loopback; nothing here contacts Twitch or any external
# service. Stop with Ctrl+C.
#
#   scripts/ui-demo.sh
#
# Then open the printed address. The demo admin token is synthetic and is in
# .local/ui-demo/secrets/admin.token. "Connect Twitch" on the sign-in page works against the
# fake login and signs in as the synthetic account 1001 (the channel's owner).
# LSR_DEMO_LOGIN_AS=1002 signs in as a synthetic admin (shows the Admin tab);
# LSR_DEMO_OWNER=1002 makes that account the channel owner too;
# 1003 is not allowed at all and shows the refusal.
#
# REAL TWITCH (optional, contacts Twitch): LSR_DEMO_REAL_TWITCH=1 uses the real
# Twitch sign-in, the real "connect Twitch" and the real Twitch ingest instead of
# the fakes, so you can run the Test Broadcast (a private Twitch bandwidth test
# that nobody can watch) from the dashboard. It needs, from you:
#   LSR_TWITCH_CLIENT_ID           your Twitch application's client id
#   LSR_TWITCH_CLIENT_SECRET_FILE  a file (outside the repository) holding its secret
#   LSR_ACCOUNT_KEY_FILE           a file (outside the repository) with a random key
#                                  that encrypts the saved Twitch login
#   LSR_TWITCH_USER_ID             your numeric Twitch user id (owner and admin)
# Open the page as http://localhost:18090/ (the redirect address registered with
# Twitch), not 127.0.0.1. Going live stays locked unless you also set
#   LSR_DEMO_ALLOW_LIVE=1
# which unlocks it for this run, so that Advanced, Test Broadcast lets you choose
# between a private test (the default; only Twitch's inspector sees it) and a real
# broadcast. Start still asks first, and the real one needs Test Broadcast turned off.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
D=.local/ui-demo
BIN=.local/bin
CAP=${LSR_DEMO_CAPTURE:-.local/captures/eb-1440p60.flv}
FB=.local/captures/fallback-16s.flv
[ -f "$CAP" ] && [ -f "$FB" ] || { echo "needs $CAP and $FB (see scripts/obs-capture.ps1)"; exit 1; }
# Real Twitch mode needs its inputs: check them before anything is touched.
if [ -n "${LSR_DEMO_REAL_TWITCH:-}" ]; then
  : "${LSR_TWITCH_CLIENT_ID:?set LSR_TWITCH_CLIENT_ID}"
  : "${LSR_TWITCH_CLIENT_SECRET_FILE:?set LSR_TWITCH_CLIENT_SECRET_FILE (a file outside the repository)}"
  : "${LSR_ACCOUNT_KEY_FILE:?set LSR_ACCOUNT_KEY_FILE (a file outside the repository)}"
  : "${LSR_TWITCH_USER_ID:?set LSR_TWITCH_USER_ID (your numeric Twitch user id)}"
  [ -f "$LSR_TWITCH_CLIENT_SECRET_FILE" ] && [ -f "$LSR_ACCOUNT_KEY_FILE" ] || { echo "the secret and key files must exist"; exit 1; }
fi
rm -rf "$D"
mkdir -p "$D/secrets" "$D/logs"
./scripts/go.sh build -o "$BIN/" ./cmd/...
EXE=""
[ -f "$BIN/luuna-relay.exe" ] && EXE=".exe"

HASH=$("$BIN/lsr-dev$EXE" keygen -out "$D/secrets/ingest.key")
"$BIN/lsr-dev$EXE" keygen -out "$D/secrets/admin.token" >/dev/null
echo "synthetic-demo-sink-key" > "$D/secrets/output.key"
"$BIN/lsr-dev$EXE" keygen -out "$D/secrets/twitch-client-secret" >/dev/null
mkdir -p "$D/outside"
"$BIN/lsr-dev$EXE" keygen -out "$D/outside/account-encryption.key" >/dev/null
# LSR_DEMO_NO_FALLBACK=1 starts with no fallback at all: the relay learns the
# encoder settings from the stand-in OBS and prepares a black screen itself
# (needs FFmpeg with libx265).
# LSR_DEMO_LAN=1 lets other devices on your network open the dashboard (for a
# phone): it then listens on all addresses instead of this PC only. The fake
# Twitch login cannot work from another device, so open the page with the
# operator token: http://<this PC>:18090/#token=<contents of secrets/admin.token>
HOST=127.0.0.1
[ -n "${LSR_DEMO_LAN:-}" ] && HOST=0.0.0.0
REAL=${LSR_DEMO_REAL_TWITCH:-}
if [ -n "$REAL" ]; then
  : "${LSR_TWITCH_CLIENT_ID:?set LSR_TWITCH_CLIENT_ID}"
  : "${LSR_TWITCH_CLIENT_SECRET_FILE:?set LSR_TWITCH_CLIENT_SECRET_FILE (a file outside the repository)}"
  : "${LSR_ACCOUNT_KEY_FILE:?set LSR_ACCOUNT_KEY_FILE (a file outside the repository)}"
  : "${LSR_TWITCH_USER_ID:?set LSR_TWITCH_USER_ID (your numeric Twitch user id)}"
  [ -f "$LSR_TWITCH_CLIENT_SECRET_FILE" ] && [ -f "$LSR_ACCOUNT_KEY_FILE" ] || { echo "the secret and key files must exist"; exit 1; }
  OWNER=$LSR_TWITCH_USER_ID
  PUBLISH='{"allow_private_test": true, "public_unlock": false}'
  if [ -n "${LSR_DEMO_ALLOW_LIVE:-}" ]; then
    PUBLISH='{"allow_private_test": true, "public_unlock": true}'
    export LSR_PUBLIC_PUBLISH_UNLOCK=i-understand-this-goes-live
  fi
  TWITCH_JSON="\"client_id\": \"$LSR_TWITCH_CLIENT_ID\", \"client_secret_file\": \"$LSR_TWITCH_CLIENT_SECRET_FILE\",
    \"redirect_url\": \"http://localhost:18090/auth/twitch/callback\",
    \"encryption_key_file\": \"$LSR_ACCOUNT_KEY_FILE\",
    \"admin_user_ids\": [\"$OWNER\"]"
  OUTPUT='{"server_url": "rtmps://live.twitch.tv/app", "stream_key_source": "twitch", "mode": "public"}'
  PAGE=http://localhost:18090/
else
  OWNER=${LSR_DEMO_OWNER:-1001}
  PUBLISH='{"allow_private_test": false, "public_unlock": false}'
  TWITCH_JSON='"client_id": "demo-client-id", "client_secret_file": "secrets/twitch-client-secret",
    "redirect_url": "http://127.0.0.1:18090/auth/twitch/callback",
    "encryption_key_file": "outside/account-encryption.key",
    "admin_user_ids": ["1002"],
    "test_base_url": "http://127.0.0.1:19420"'
  OUTPUT='{"server_url": "rtmp://127.0.0.1:19410/app", "stream_key_source": "twitch", "mode": "local"}'
  PAGE=http://127.0.0.1:18090/
fi
FBCFG='"fallback_clip": "../captures/fallback-16s.flv",'
[ -n "${LSR_DEMO_NO_FALLBACK:-}" ] && FBCFG=""
cat > "$D/relay.json" <<EOT
{
  "ingest": {"listen": "127.0.0.1:19401"},
  "control": {"listen": "$HOST:18090", "admin_token_file": "secrets/admin.token"},
  "publishing": $PUBLISH,
  "data_dir": "data",
  "twitch": {
    $TWITCH_JSON
  },
  "channels": [{
    "id": "dev", "twitch_user_id": "$OWNER", "ingest_key_sha256": "$HASH", $FBCFG
    "output": $OUTPUT,
    "delay_ms": 2000, "stall_timeout_ms": 1500, "return_stable_ms": 3000
  }]
}
EOT
PIDS=""
cleanup() { for p in $PIDS; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT INT TERM
if [ -z "$REAL" ]; then
  "$BIN/lsr-dev$EXE" sink -listen 127.0.0.1:19410 > "$D/logs/sink.log" 2>&1 & PIDS="$PIDS $!"
  "$BIN/lsr-dev$EXE" faketwitch -listen 127.0.0.1:19420 -client-id demo-client-id -client-secret-file "$D/secrets/twitch-client-secret" -redirect-url http://127.0.0.1:18090/auth/twitch/callback -login-as "${LSR_DEMO_LOGIN_AS:-1001}" > "$D/logs/faketwitch.log" 2>&1 & PIDS="$PIDS $!"
fi
"$BIN/luuna-relay$EXE" -config "$D/relay.json" > "$D/logs/relay.log" 2>&1 & PIDS="$PIDS $!"
sleep 1
( while true; do
    "$BIN/lsr-dev$EXE" replay -in "$CAP" -url rtmp://127.0.0.1:19401/app -key-file "$D/secrets/ingest.key" > /dev/null 2>&1 || true
    sleep 1
  done ) & PIDS="$PIDS $!"
if [ -n "$REAL" ] && [ -n "${LSR_DEMO_ALLOW_LIVE:-}" ]; then
  echo "REAL TWITCH: sign-in and connect go to Twitch. Test Broadcast is on (private); turning it off in Advanced lets Start go live for real"
elif [ -n "$REAL" ]; then
  echo "REAL TWITCH: sign-in and connect go to Twitch; only a private Test Broadcast can be sent (going live is locked)"
fi
echo "control page: $PAGE   (demo token: $D/secrets/admin.token)"
echo "Ctrl+C to stop."
wait
