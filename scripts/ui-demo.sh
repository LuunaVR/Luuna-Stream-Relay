#!/usr/bin/env sh
# Local demo of the control page: the relay, a fake Twitch ingest, a fake Twitch
# login (synthetic accounts), and, with LSR_DEMO_FAKE_OBS=1, a stand-in OBS replaying
# a real OBS capture in a loop (otherwise connect your own OBS). Everything is loopback; nothing here contacts Twitch or any external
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
# What the demo saves (data: uploaded fallback picture and video, the Twitch login, the
# approval list; the key that locks the Twitch login; the demo token) is kept between runs,
# like on a real server. LSR_DEMO_FRESH=1 starts from nothing.
KEEP=$(mktemp -d)
if [ -z "${LSR_DEMO_FRESH:-}" ]; then
  for k in data outside; do [ -d "$D/$k" ] && mv "$D/$k" "$KEEP/$k"; done
  if [ -f "$D/secrets/admin.token" ]; then mkdir -p "$KEEP/secrets" && mv "$D/secrets/admin.token" "$KEEP/secrets/admin.token"; fi
fi
rm -rf "$D"
mkdir -p "$D/secrets" "$D/logs"
for k in data outside secrets; do
  if [ -d "$KEEP/$k" ]; then mkdir -p "$D/$k" && cp -R "$KEEP/$k/." "$D/$k/"; fi
done
rm -rf "$KEEP"
./scripts/go.sh build -o "$BIN/" ./cmd/...
EXE=""
[ -f "$BIN/luuna-relay.exe" ] && EXE=".exe"

HASH=$("$BIN/lsr-dev$EXE" keygen -out "$D/secrets/ingest.key")
[ -f "$D/secrets/admin.token" ] || "$BIN/lsr-dev$EXE" keygen -out "$D/secrets/admin.token" >/dev/null
echo "synthetic-demo-sink-key" > "$D/secrets/output.key"
"$BIN/lsr-dev$EXE" keygen -out "$D/secrets/twitch-client-secret" >/dev/null
mkdir -p "$D/outside"
[ -f "$D/outside/account-encryption.key" ] || "$BIN/lsr-dev$EXE" keygen -out "$D/outside/account-encryption.key" >/dev/null
# The demo starts with no fallback, like a real relay: it learns the encoder
# settings from OBS and prepares a black screen itself, which is
# the default (needs FFmpeg with libx265). LSR_DEMO_FALLBACK_FILE=1 installs a
# pre-recorded fallback file instead, to look at that case.
# LSR_DEMO_ACCESS=1 turns on the approval list (anyone can sign in, only approved people
# can use the relay): sign in as a stranger with LSR_DEMO_LOGIN_AS=1003 to see the page
# that asks for access, and approve from an admin account in the Admin tab.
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
  OUTPUT='{"server_url": "rtmps://live.twitch.tv/app", "stream_key_source": "twitch", "mode": "public", "enhanced_broadcasting": true}'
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
ACCESS=""
if [ -n "${LSR_DEMO_ACCESS:-}" ]; then
  # The approval list: only admins and the channel's owner get in; anyone else asks for
  # access (try LSR_DEMO_LOGIN_AS=1003 for a stranger) and an admin approves in Admin.
  if [ -n "$REAL" ]; then
    TEMPLATE_OUT='{"server_url": "rtmps://live.twitch.tv/app", "stream_key_source": "twitch", "mode": "public", "enhanced_broadcasting": true}'
  else
    TEMPLATE_OUT='{"server_url": "rtmp://127.0.0.1:19410/app", "stream_key_source": "twitch", "mode": "local"}'
  fi
  ACCESS="\"access\": {\"enabled\": true, \"channel\": {\"output\": $TEMPLATE_OUT, \"delay_ms\": 2000, \"stall_timeout_ms\": 1500, \"return_stable_ms\": 3000}},"
fi
FBCFG=""
[ -n "${LSR_DEMO_FALLBACK_FILE:-}" ] && FBCFG='"fallback_clip": "../captures/fallback-16s.flv",'
cat > "$D/relay.json" <<EOT
{
  "ingest": {"listen": "127.0.0.1:19401"},
  "control": {"listen": "$HOST:18090", "admin_token_file": "secrets/admin.token"},
  "publishing": $PUBLISH,
  "data_dir": "data",
  $ACCESS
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
# The stand-in OBS is opt-in (LSR_DEMO_FAKE_OBS=1). By default nothing publishes: connect a
# real OBS with the address and relay key on the Connections tab (the address is
# rtmp://127.0.0.1:19401/app on this PC). A second input is refused while one is publishing.
if [ -n "${LSR_DEMO_FAKE_OBS:-}" ]; then
  ( while true; do
      "$BIN/lsr-dev$EXE" replay -in "$CAP" -url rtmp://127.0.0.1:19401/app -key-file "$D/secrets/ingest.key" > /dev/null 2>&1 || true
      sleep 1
    done ) & PIDS="$PIDS $!"
else
  echo "No stand-in OBS: connect your own OBS (Connections tab), or LSR_DEMO_FAKE_OBS=1 for the replay"
fi
if [ -n "$REAL" ] && [ -n "${LSR_DEMO_ALLOW_LIVE:-}" ]; then
  echo "REAL TWITCH: sign-in and connect go to Twitch. Test Broadcast is on (private); turning it off in Advanced lets Start go live for real"
elif [ -n "$REAL" ]; then
  echo "REAL TWITCH: sign-in and connect go to Twitch; only a private Test Broadcast can be sent (going live is locked)"
fi
echo "control page: $PAGE   (demo token: $D/secrets/admin.token)"
echo "Ctrl+C to stop."
wait
