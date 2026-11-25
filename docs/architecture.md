# Architecture

## Overview

```
 Residential PC                              VPS (CPU only)                        Twitch
┌───────────────┐   E-RTMP(S) multitrack   ┌───────────────────────────────┐   E-RTMP(S)   ┌──────────┐
│ OBS (Twitch   │ ───────────────────────▶ │ ingest ─▶ channel engine ─▶   │ ────────────▶ │ ingest   │
│ service, Auto │   relay credential       │          (buffer, switch,     │  one session  │ (IVS     │
│ server,       │                          │           timestamps)  publisher│  per stream  │ multitrack)│
│ --config-url) │ ◀── EB config (planned) ─│ config proxy (planned)        │ ◀── config ── │          │
└──────┬────────┘                          │ control API ◀── dock / phone  │               └──────────┘
       │ browser dock                      │ fallback clips (per user)     │
       └──────────────────────────────────▶└───────────────────────────────┘
```

## Components

| Package | Responsibility | Status |
|---|---|---|
| `internal/rtmp` | Handshake, chunk stream (bounded memory, extended timestamps), publish command flow, client and server | Implemented, fuzzed |
| `internal/amf0` | AMF0 encode/decode with depth/size limits | Implemented, fuzzed |
| `internal/media` | E-RTMP v1/v2 parsing/building (multitrack OneTrack, ModEx), NAL inspection (IDR vs CRA), FLV file I/O | Implemented, fuzzed |
| `internal/relay` | Per-channel engine: ingest buffer, media-clock pacing, stall detection, fallback switching, timestamp rebasing, outgoing publisher with reconnect | Implemented, integration-tested (synthetic) |
| `internal/publish` | Server-side development lock | Implemented, tested |
| `internal/ingest` | RTMP ingest server, relay-key auth (SHA-256, constant time), failure rate limiting, connection cap | Implemented, tested |
| `internal/control` | HTTP control API (admin token, Twitch sessions, dock tokens), dashboard and OBS dock pages | Implemented, tested |
| `internal/config` | JSON config; secrets only via file references | Implemented |
| `internal/fakesink` | Local fake Twitch ingest enforcing IVS-style rules | Test tool |
| `internal/synth` | Synthetic OBS-like EB stream generator | Test tool |
| `internal/privacy`, `cmd/lsr-privacyscan` | Publication gate (project rules + Gitleaks) | Implemented |
| EB config proxy | `--config-url` endpoint, Twitch key substitution, config caching | Planned (needs owner's config sample) |
| Dashboard `/` and OBS browser dock `/dock` | Controls and telemetry | Implemented (preview not built) |
| `obs-luuna-relay` native plugin (GPL) | Optional HEVC preview using OBS's decoder | Planned, separate licence |

## Channel engine

There is one goroutine per channel, so all state is owned by a single loop and
needs no locks:

- the ingest connection pushes parsed packets through a bounded channel,
  which back-pressures OBS over TCP;
- the publisher drains a bounded queue in its own goroutine;
- commands such as start, stop, status and manual fallback run as closures
  on the loop.

**Ingest.** The ingest handle tracks per-connection state:

- 32-bit timestamp unwrapping;
- the NAL length size from each sequence header;
- IDR/CRA classification of every video frame;
- a *generation* number that changes on reconnect or timestamp
  discontinuity.

**Layout.** At the first coded frame, the input's tracks and exact decoder
configuration bytes are frozen. Any later change marks the input
incompatible.

**Output.** The outgoing session starts **only** on an explicit Start command:

1. Start passes the development lock and validates the input layout.
2. It requires a compatible fallback clip; this is configurable and on by
   default.
3. It connects, sends metadata and sequence headers, then begins at the
   oldest due IDR.

**Sources.** Exactly one source feeds the session at a time: `input`,
`fallback` or `none`.

- **Input segment.**
  - Packets are released at `anchor + (outDTS − dtsAnchor)`, which is media
    clock pacing with the configured latency (`Delay`).
  - Drift is corrected by nudging the anchor by at most 2 ms per second
    toward a median queueing delay equal to `Delay`.
  - On stall (no video for `StallTimeout`), disconnect, discontinuity,
    incompatible change or manual fallback, the segment is cut at the last
    received packet, drained, and the fallback starts on the next frame
    slot.
- **Fallback segment.** The clip loops endlessly on a continuous timeline.
  The relay returns to the input only after `ReturnStable` of healthy,
  compatible input, at an aligned IDR that is due within the latency
  budget.

**Invariants** (asserted by the fake sink in tests):

- one outgoing session;
- no sequence-header change;
- strictly increasing video DTS per track;
- a keyframe first on every track;
- frames forwarded byte-identical.

## Fallback recording

The fallback clip must match the live stream byte for byte in its decoder
configuration, so the most reliable clip is one OBS itself produced. The relay
can record it from the live input (`internal/relay/record.go`):

- Armed by `POST /api/v1/channels/{id}/fallback/recording` (`{"seconds": N}`, between
  `min_clip_seconds`, default 15, and 120 s) or the "Record fallback from OBS"
  button. It starts at the next closed-GOP keyframe and ends at the first
  keyframe at or after the requested length.
- The loop only hands copies of frames to a writer goroutine through a bounded
  queue; if the writer falls behind the recording is dropped instead of
  blocking the stream.
- Written to `fallback.recording.tmp` under `<data_dir>/clips/<channel>/`, then
  loaded through the same checks as a configured clip. A recording that is
  incomplete, too short, over the size limit, or does not match the running
  stream is discarded and the previous clip stays in place.
- The recording is discarded if OBS disconnects, stalls or lags while it
  runs. A finished clip is renamed to `fallback.flv`.
- On start-up a recorded clip takes precedence over the configured
  `fallback_clip` file. It is replaced only by a newer recording.
- It never touches the outgoing session: recording works while idle or live.

## Deployment shape (prepared, not yet run on a server)

```
 OBS ──rtmps :1936──────────────▶ relay ──rtmps──▶ Twitch
 browser ──https :443──▶ Caddy ──http (fixed address)──▶ relay (:8080)
```

- **Caddy** obtains and renews the certificate for the domain and reverse
  proxies the dashboard and API. It adds the real client address in
  `X-Forwarded-For`; the relay believes that header only from the proxy's fixed
  address (`control.trusted_proxies`), so login and sign-in rate limits count the
  real client.
- **rtmps ingest** keeps the relay key out of the clear on the internet. The
  relay reads Caddy's certificate from a shared read-only volume
  (`ingest.tls_cert_file` / `tls_key_file`), lazily at the first handshake and
  again when it is renewed (`internal/certreload`), so it can start before the
  certificate exists and survives renewals without a restart. A half-written
  renewal never replaces a working certificate.
- **Container**: Debian slim with FFmpeg and x265 (for fallback preparation),
  non-root user, read-only root file system, one writable volume
  (`/var/lib/luuna-relay`), built-in health check (`luuna-relay -healthcheck`
  asks `/readyz`).
- **Deploy**: `deploy/remote-deploy.sh` pulls the image, restarts the stack,
  waits for the health check and returns to the previous image if the new one
  does not become healthy. Configuration and secrets live on the server only.

## Generated fallbacks (black screen, picture)

Code: `internal/fallbackgen` (the engine), `internal/clipgen` (adapter), and
`internal/relay/generate.go` (state machine). The relay only knows a small
`ClipGenerator` interface, so the engine and FFmpeg stay out of the channel
loop and out of the relay package.

- **Learning.** An observer is fed every OBS message of a connection. After the
  sequence headers, two keyframes and one non-key frame (about 2 s) it yields a
  *reference*: the exact VPS/SPS/PPS and hvcC, the audio configurations, frame
  rate, keyframe interval, and the SEI NAL units OBS attaches to its access
  units. The reference is saved (`reference.bin`, plus `reference.rate`, the
  measured input bitrate) and loaded on the next start, so a picture can be
  prepared with OBS not connected. A new connection re-learns; if the decoder
  configuration changed, a generated clip is prepared again for it (a picture
  from its saved copy `fallback-image.bin`).
- **One real picture per keyframe interval.** x265 encodes it intra-only with
  settings derived from the reference SPS/PPS; the SPS/PPS x265 wrote are parsed
  and every decode-relevant field is compared with the reference. A mismatch is
  an error naming the fields, never a clip. The clip then carries OBS's own
  parameter sets, which makes the existing byte-identical gate pass.
- **Repeat-previous-picture frames in between.** Written by the engine's own
  small HEVC slice writer (CABAC encoder included): P slices with explicit
  reference picture sets, one merge candidate, SAO off, every CU skipped. They
  decode to pixels identical to the keyframe, so there is no drift. Cost: a few
  hundred bytes per frame; a picture's average bitrate is its keyframe size over
  the 2 s interval.
- **Padding.** Filler data NAL units (type 38) raise the average to the stream's
  bitrate, which is what OBS's constant-bitrate encoder produces for a static
  scene. Followed by default from the measured input bitrate (capped at 12000
  kbps) or set by `fallback_pad_kbps`.
- **Self-check.** Before a clip is offered, FFmpeg decodes the engine's own
  pictures (a keyframe, repeat frames, a second keyframe) and every frame must
  match exactly.
- **Install.** The clip is written to a temporary file, validated by the same
  loader as every clip, checked against a running session's layout, renamed to
  `fallback.flv`, and `fallback.json` records its source (`black`, `image`,
  `recorded`). A channel loads its saved clip when it is created, which takes
  precedence over a configured `fallback_clip`. A missing fallback is replaced by
  a black screen only after a grace period (5 s) and only once.
- **Limits.** 8-bit 4:2:0 streams without scaling lists, PCM, tiles, WPP,
  lossless or weighted prediction (others are refused as unsupported).
  Letterbox fit only. A clip carries one static copy of OBS's timing and BPM
  SEI payloads.
- **Video upload** is not built: it would re-encode with x265 low-delay P frames
  and rewrite each P slice header to the reference layout (extra
  `cabac_init_flag` bit, explicit RPS with the extra
  `inter_ref_pic_set_prediction_flag` bit, `num_ref_idx` override), with the
  decode self-check mandatory.

## Control API and pages

Full reference: [openapi.json](openapi.json) (checked against the routes by a
test, including which routes demand a credential and which scope they need).

**Conventions.** Versioned under `/api/v1`; plural resource names; camelCase
fields everywhere (requests, responses, status); lists as `{"items": [...]}`;
actions as resources (`POST` a channel's `output` to start, `DELETE` it to stop;
both idempotent); `PUT .../fallback` for the manual fallback switch;
`POST/DELETE .../fallback/recording`. Errors are RFC 9457
`application/problem+json` with a stable `code` (the pages map codes to words,
never message text) and the request's `requestId`. Every response carries
`X-Request-Id`; 401 carries `WWW-Authenticate: Bearer`; unknown routes and
wrong methods also answer with problem documents (405 with `Allow`). Request
bodies must be `application/json`, are limited to 64 KiB, and unknown fields or
trailing data are refused. Nothing is cached (`no-store`); there is no CORS
because only same-origin pages use the API. The OBS `--config-url` endpoint
`/api/v3/GetClientConfiguration` is defined by OBS and Twitch, not by this API.
Health: `/healthz` (process up) and `/readyz` (every channel answers).

**Credentials and scopes.** Three bearer credentials map to scopes
(`read`, `control`, `manage`, `admin`):

| Credential | Scopes | Reaches |
|---|---|---|
| Operator token | all, including admin | every channel |
| Twitch sign-in session | read, control, manage; plus admin for accounts in `twitch.admin_user_ids` | own channels (admins: every channel) |
| Dock token (`lsd_...`) | read, control | exactly one channel |

`control` is start/stop and the fallback switch; `manage` is recording,
preparing fallbacks, dock links and the Twitch connection; `admin` is the admin
panel (every channel with its state, every user, signing a user out everywhere,
removing a user's Twitch connection). The operator token is for scripts and
break-glass use; the sign-in page only offers it when Twitch sign-in is not
configured (the dashboard also accepts `/#token=<operator token>`). A channel a credential cannot reach answers 404.
Failed sign-ins are rate limited per address (the TCP peer; forwarding headers
are not trusted); login routes are limited too.

**Dock link.** One per channel, made by default (the first time it is asked
for), shown on the dashboard's Connections tab as
`https://<relay>/dock#t=<token>`, and shown again whenever asked; the token
sits in the URL fragment (never sent to a server) and the page moves it into
local storage and removes it from the address. The store
(`<data_dir>/dock-tokens.json`) keeps the SHA-256 to check it and an AES-GCM
encrypted copy to show it again; the key is derived from the operator token, so
rotating that token makes old copies unreadable (the streamer resets the link).
Resetting makes a new link and the old one stops working at once, and a user's
link is revoked when they disconnect Twitch. Using one in OBS means no Twitch
login inside OBS's embedded browser. Showing or resetting it needs the `manage`
scope, so a dock link cannot show or change itself.

**Pages.** Static files embedded in the binary: `/` (dashboard), `/dock`,
`/assets/*` (served with an ETag). Strict CSP (own scripts and styles only, no
inline code, no framing); the scripts never write HTML.

## Bitrate history and the chart

Code: `internal/relay/history.go`, `internal/control/web/assets/chart.js`.

- **History.** Every second the channel stores what came in and what went out in
  a ring of six hours (about 170 KB). `GET /api/v1/channels/{id}/history?seconds=N`
  (10 to 21600, default 120) averages it into at most 720 equal steps, cut from the
  newest sample backwards so the picture does not shift as time passes. It is a
  read like `status`; dock links may read it.
- **Chart.** The page asks for the history when it opens, when the viewer picks
  another zoom, when a new stream starts and when the browser tab becomes visible
  again; between those it adds one sample per poll (fewer for wide views). The
  zoom choices are only those the running stream has lasted (1, 2, 5, 10, 30
  minutes, 1, 2, 4 hours) plus **Stream** for all of it; with less than a minute
  there is nothing to choose. The picture is drawn by time about 30 times a
  second, 2.2 s behind now, so the lines slide left instead of jumping once a
  second; the scale rounds up to the next 0.5 Mbps and eases when it changes.
  Lines have round joins and ends.
- **Nothing drawn moves.** The line is straight between samples with each corner
  rounded over 30 % of its two segments, so a corner depends only on its
  neighbours. The window's edges only cut the line off (an interpolated edge
  point used to make the curve near both ends reshape every frame), and the
  newest part is drawn only once the sample after it has arrived, which is why
  the chart runs 2.2 s behind. For "Stream" the left edge is the stream's start
  and the window grows smoothly with the clock. `chartMath.outline` is
  tested for exactly this: sliding the window or adding a sample changes no
  command that is already on screen.

## Usage and logs (admin)

Code: `internal/usage`, `internal/logbuf`, `internal/control/adminmetrics.go`.

- **Sessions.** When an outgoing session ends, the channel reports a record to
  `relay.Config.Usage`: its mode, when it started and first went live, how it
  ended, the data in and out *during that session* (not totals since start-up)
  and the time and number of switches on the fallback. `usage.Store` appends one
  JSON line per session to `<data_dir>/usage.jsonl` (no credentials in it) and
  keeps the newest 50,000 in memory. A session counts in the period in which it
  ended; one running when the relay stops is not recorded (the relay does not
  guess when it ended). Without a `data_dir` the records live in memory.
- **Metrics.** `GET /api/v1/admin/metrics?range=24h|7d|30d|all` adds the
  finished sessions in the period to the ones running now (their hours so far,
  data and fallback time), per streamer (every channel is listed, used or not),
  per day (UTC) and in total; `GET /api/v1/admin/sessions` lists the most recent
  finished ones.
- **Logs.** The relay's logger also writes to a 2,000-entry ring in memory
  (`logbuf`); `GET /api/v1/admin/logs` filters it by level, channel and text.
  Attributes whose name looks like a credential (token, secret, key, password,
  cookie, authorization) are stored as `[hidden]`, as a second line of defence.
- **Access.** All of these, and `GET /api/v1/system` (CPU, memory, uptime), need
  the `admin` scope; streamers and dock links get 403.

## Twitch accounts

Optional (`twitch` section of the configuration). Code: `internal/twitchauth`;
local stand-in for Twitch: `internal/faketwitch`.

- **Sign-in and connecting are two steps.** *Signing in* proves who the person is:
  the authorization-code flow with only the scope `openid`. It stores their name
  and picture, opens a relay session and keeps no Twitch token (its token is
  revoked at once). *Connect Twitch* is a second flow, started by a signed-in
  user from the Connections tab (`POST /api/v1/me/twitch/connect`), with the
  scopes `openid` and `channel:read:stream_key`; it must come back as the same
  Twitch account, stores the refresh token and opens no session. Signing out
  never touches the connection, and disconnecting never signs anyone out; a
  running stream is unaffected by either (it already has its key). In both
  flows the relay sends a random `state` and sets the same value in an HttpOnly,
  SameSite=Lax cookie (Secure over https); the callback needs both. The state is single use and expires after 10
  minutes. The account is identified through Twitch's `userinfo` endpoint over
  TLS (no ID-token parsing is needed).
- **Who may log in.** Only Twitch accounts named as `twitch_user_id` of a
  channel. Anyone else is refused and their grant is revoked at Twitch.
- **What is stored.** Per user, one file `<data_dir>/accounts/<id>.json` holding
  the name, picture and (only once Twitch is connected) the refresh token,
  encrypted with AES-256-GCM. The key is derived from a
  secret read from `twitch.encryption_key_file` (keep it outside `data_dir`).
  The user id is bound to the ciphertext, so a file copied under another
  user's name does not decrypt. Files are written atomically, owner-only.
- **What is not stored.** The stream key. It is fetched from
  `GET /helix/streams/key` when a session (or an OBS Enhanced Broadcasting
  negotiation) needs it, kept in memory, and never written or logged. Access
  tokens are cached in memory only.
- **Refresh.** One refresh at a time per user (Twitch rotates refresh tokens;
  parallel refreshes would destroy each other). The rotated token is saved
  before the new access token is used. A rejected access token is refreshed
  once and retried. If Twitch no longer accepts the saved login, the connection
  is forgotten and the user is asked to connect Twitch again (they stay signed
  in).
- **Relay sessions.** After the callback the page receives a one-time code in
  the URL fragment (never the session itself), trades it with `POST
  /api/v1/sessions`, and keeps the returned random token. The relay stores
  only its SHA-256 (`<data_dir>/sessions.json`), 72 hours by default, at most
  10 per user.
- **Ownership.** A session can reach only channels whose `twitch_user_id` is
  its own; other channels answer 404, as if they did not exist. The admin token
  still reaches everything.
- **Disconnect.** Revokes the grant at Twitch (best effort) and deletes the
  saved refresh token. The user stays signed in and keeps their dock link and
  relay key. Streaming for that channel then refuses to start until they connect
  Twitch again.
- **Endpoints.** `GET /auth/twitch/login`, `GET /auth/twitch/callback`,
  `POST /api/v1/sessions`, `DELETE /api/v1/sessions/current`,
  `GET /api/v1/auth/providers` (public), `GET /api/v1/me`,
  `DELETE /api/v1/me/twitch`, `POST /api/v1/me/twitch/check`.
- **Safe by construction.** HTTP clients never follow redirects; response
  bodies are size-limited; error text never contains tokens, codes, secrets or
  upstream bodies; `test_base_url` accepts loopback addresses only.

## Lifecycle rules

| Event | Effect on outgoing session |
|---|---|
| OBS Start Streaming | Input connects; **no** broadcast starts |
| Dock/web Start | Session starts (if lock, input and fallback checks pass); idempotent |
| OBS stop, crash, network loss, PC reboot | Session continues on fallback |
| OBS reconnects (compatible) | Returns to input after stabilisation |
| Frames missing at or above the streamer's limit (default 60%, over a 5 s window; at 100% only a stall switches) | Switches to the fallback; returns when the loss is at most half the limit and the fallback has played 10 s (no flip-flopping around the limit) |
| OBS reconnects with different encoder settings | Stays on fallback; reports incompatibility |
| Dock/web Stop | Session ends cleanly; input stays connected; idempotent |
| OBS reconnects after Stop | No new broadcast |
| Twitch/destination drops | Reconnect with backoff (new RTMP session, same timeline); gives up after `ReconnectMax` |
| Outage limit reached (time on the fallback, per outage; 10 min default, 5 to 30; Add Time restarts the countdown) | Session ends; the reason is recorded |

## Security model (current)

- Relay keys (what OBS connects with, typed where it asks for the stream key) are
  256-bit random values. The relay makes one per channel the first time the
  streamer opens the Connections tab (`lsk_...`), checks it by its SHA-256 and
  keeps an AES-GCM encrypted copy in `<data_dir>/relay-keys.json` so the
  dashboard can show it again; the encryption key is derived from the operator
  token. A streamer can reset it (the old key stops working at once). A key can
  also still be set in configuration as `ingest_key_sha256` (a digest only, from
  `lsr-dev keygen`); both work. Showing or resetting a key needs the `manage`
  scope, so a dock link cannot read it.
- The Twitch key is read from a file only when a session starts, and is never
  logged. RTMP error strings from servers are reduced to the status code
  before display.
- The control API uses bearer tokens (admin token from a file, ≥32 chars; Twitch
  session; dock token) and sets strict headers, body limits and timeouts. Mode
  confirmation is required to start.
- Ingest: per-address auth-failure blocking, connection cap, handshake and
  read timeouts, bounded chunk/message memory.
- Development lock as described in `docs/feasibility.md` §6.
- Twitch sign-in and per-user sessions: see "Twitch accounts" above. The API
  uses bearer tokens, not cookies, so there is no cross-site request risk
  (the only cookie is the short-lived login state).
- TLS for the control page: `control.tls_cert_file` / `tls_key_file` (TLS 1.2+).
  The login cookie is marked Secure whenever the Twitch redirect URL is https.
- Planned: TLS for the RTMP ingest, audit log, upload validation and quotas,
  rate limiting of the login routes.
