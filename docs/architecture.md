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

## Downloading the uploaded video

`GET /api/v1/channels/{id}/fallback/video` (`downloadVideo`, `internal/control/fallback.go`)
sends the video the streamer uploaded, exactly as uploaded (the kept `fallback-video.bin`,
not the prepared clip), as an attachment whose extension follows what it is. It needs the
`manage` scope on a channel the credential can reach, and the credential is read from the
`Authorization` header only (never the address, no cookie), so a copied link is worthless
and a dock link is refused (no `manage`). A streamer may take it once every 10 minutes per
channel (`downloadLimiter`, in memory; a request earlier gets 429 `rate_limited` with
`Retry-After`; range requests get no special treatment, so splitting it up does not help;
a download that did not complete is given back). Administrators (the operator token and
configured admin accounts) are not limited and do not use up the owner's turn.

## Fallback recording

The fallback clip must match the live stream byte for byte in its decoder
configuration, so the most reliable clip is one OBS itself produced. The relay
can record it from the live input (`internal/relay/record.go`):

- Armed by `POST /api/v1/channels/{id}/fallback/recording` (`{"seconds": N}`, any whole number
  from `min_clip_seconds`, default 1, to 60 s; the page offers a slider) or the "Record fallback from OBS"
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
 OBS ──rtmps :<ingest port>──────▶ relay ──rtmps──▶ Twitch
 browser ──https :<web port>──▶ Caddy ──http (fixed address)──▶ relay (:8080)
```

- **Quiet by design.** No port 80 or 443 is opened; the two public ports and SSH are
  chosen by the owner. One wildcard certificate for the domain
  (`*.example.net`) is proven through DNS (Caddy with the Porkbun plugin,
  `deploy/Dockerfile.caddy`), so the host name is not in the public certificate
  logs. Caddy serves only the exact host (every other name under the zone is
  closed with no answer, and a connection by address gets no certificate), and the
  relay's rtmps port answers only a client that asks for the host name in
  `ingest.public_url` (`certreload.RequireServerName`; `tls_any_server_name` turns
  it off). Both were checked locally (Caddy 2.11 with an internal certificate; a
  handshake test in `internal/certreload`); the DNS challenge itself needs the
  real Porkbun account and is untested.
- **Caddy** obtains and renews the certificate and reverse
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

## Generated fallbacks (black screen, picture, video)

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
- **Saved uploads.** The picture (`fallback-image.bin`) and the video
  (`fallback-video.bin`) a person uploaded stay in the channel's directory
  whichever clip is in use; a new upload of the same kind replaces them, a
  recording or a black screen does not touch them. `POST .../fallback/image` or
  `.../video` with `?use=saved` and no body prepares the kept upload (404
  `not_found` when there is none) and `Status.Fallback.SavedImage/SavedVideo`
  say which are kept. `DELETE .../fallback` drops only the clip in use (back to
  the black screen); `?kind=image|video` deletes that upload for good, and the
  clip made from it when it is the one in use. Encoder changes prepare the clip
  in use again from its saved upload.
- **Video upload** (`fallbackgen.GenerateVideo`, `CheckVideo`; the relay kind
  `video`, saved upload `fallback-video.bin`, source `video` in `fallback.json`).
  - *Accepting.* `POST /api/v1/channels/{id}/fallback/video` takes the raw file
    (up to 100 MB; the read and write deadlines are extended for slow links, as
    for pictures) and refuses before reading it when nothing could be done with
    it (OBS not connected yet, FFmpeg missing, one preparation already running).
    `CheckVideo` then looks at the file with `ffmpeg -i` (no decoding): a
    container sniff (MP4/MOV, Matroska/WebM, AVI), codec, picture size, frame
    rate and length (up to 60 s, 4096 x 2304, 120 fps; a length FFmpeg does not
    report is measured by reading at most 62 s). The file is written to a private
    temporary file and read with `-protocol_whitelist file -format_whitelist`
    naming only the accepted containers, so playlists, concat scripts and network
    inputs are never followed.
  - *Encoding.* One FFmpeg run scales the video to fit the reference's visible
    picture (BT.709 limited range; a file that names no colour matrix is read as
    BT.709 from 720 lines up and BT.601 below), pads it with black to the coded
    size, converts the frame rate, holds the last picture to the end of the last
    keyframe interval, and encodes with x265 using the reference-derived
    parameters: a keyframe every GOP, one slice per picture, one reference
    picture, no B-frames, `rd=3` where the reference has transform skip (x265
    only writes it from there up), `limit-tu=4` to keep the deep transform trees
    that the reference's tree depth requires affordable, `crf=21` with a peak rate
    cap (VBV) at the stream's bitrate when the reference has `cu_qp_delta` and
    plain average-rate control otherwise (the VBV changes the quantiser inside a
    picture, which needs it). Two threads, preset `superfast`.
  - *Making it OBS's.* The encoder's SPS and PPS are parsed and compared with the
    reference's, now including the fields only inter pictures use (AMP, transform
    hierarchy depth, temporal MVP, parallel merge level, weighted prediction). The
    keyframes are the encoder's own slices (with OBS's NAL type). Every P slice's
    header is parsed and written again for the reference's parameter sets (the
    picture order count, an explicit one-picture reference set with the extra
    `inter_ref_pic_set_prediction_flag` bit if the SPS has reference sets, the
    `num_ref_idx` override, `cabac_init_flag` if the PPS has it), keeping the
    choices that change how the slice data is read (temporal MVP, SAO flags, merge
    candidates, quantiser, deblocking, chroma offsets); the CABAC slice data is
    kept byte for byte. Anything the header does not allow us to express (a
    reference set that does not predict from the picture just before, a
    `cabac_init_flag` the reference cannot carry) refuses the clip.
  - *Self-check, mandatory.* FFmpeg decodes the encoder's own stream (cut to the
    reference's conformance window) and the finished slices under the
    reference's parameter sets; every picture must have the same checksum, and the
    closing keyframe the same as the first. A parameter set field nobody thought
    of therefore cannot produce a clip that decodes differently.
  - *Loop.* The clip is whole keyframe intervals plus one closing keyframe (a copy
    of the first), which the loader cuts off, so a loop goes from the last
    picture to the first keyframe, a closed GOP: nothing refers across it.
  - *Padding.* Spread evenly over each keyframe interval so that its average is
    the stream's bitrate (a video with a keyframe bigger than the average would
    otherwise go over).
  - *Kept, and switched to on request.* Every prepared clip (black screen, picture, video) is
    kept (`prepared-<kind>.flv` and `.json`: the encoder settings' key and the padding;
    the upload it was made from is replaced together with it). An upload is prepared and
    kept without changing the fallback in use (`PrepareGeneration`); the streamer switches
    with Make Active (`POST .../fallback/<kind>?use=saved`), which loads the kept clip at
    once (`Generation.Cached`; no preparing) and prepares it again only when the encoder
    settings or the padding changed. `fallback.readyBlack/readyImage/readyVideo` say a
    kept clip fits. Deleting an upload deletes its kept clip.
  - *Sound.* The video's first sound track is converted per audio track of the
    reference (`videoAudio`, `audio.go`): AAC-LC at that track's sample rate and
    channel count (its AudioSpecificConfig is the stream's own, so the player decodes
    the clip with the live stream's settings), `atrim` + `apad` to the exact length of
    the picture loop, a 30 ms fade in and out at the ends (no click at the loop), and
    the encoder's one priming frame dropped to keep lip sync. The ADTS headers are
    checked against the stream's configuration. Any AAC-LC configuration from mono up to
    5.1 is made (`audioSupported`, the layout set with `aformat`); a file with no sound
    keeps silence; a video with sound is refused before the encode starts (not after
    minutes of work) when the stream's audio cannot be made (HE-AAC, 7.1, an odd sample
    rate), and when the sound cannot be converted; `Info.VideoSound` says which.
  - *Resources.* One video is prepared at a time on the whole host (another one
    is turned away with a message), with two encoder threads and a bound of five
    minutes in total (the relay's outer bound is six, so the generator's own
    message wins). About 33 ms per 1440p60 picture on a fast PC, so a 60 s video
    takes about three minutes there; a slower host may time out on the longest
    videos, which says so and suggests a shorter or smaller one.
  - *After a change.* The upload is kept (`fallback-video.bin`) and prepared
    again from it when OBS reconnects with other encoder settings. Replacing the
    fallback with anything else deletes it.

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
- **Chart.** The page asks for the history when it opens, when the view reaches
  further back than what it has, when a new stream starts and when the browser
  tab becomes visible again; between those it adds one sample per poll (fewer for
  wide views). **Zoom** is a - and a + button that step through 10 s, 15 s, 30 s,
  1, 2, 3, 5, 10, 15, 30 min, 1, 2, 4, 6 h. The default is one minute and stays
  one minute when a stream starts. Zooming out stops at the length of the running
  stream (never below the default), the last step being exactly that length.
  **Dragging** across the chart crops it to that stretch: the picture stands still
  from the moment the button goes down, and stays on the stretch (a fixed view,
  with clock times on the axis) until **Reset**, which appears next to the zoom
  buttons whenever the view is not the live default. The zoom buttons work on a
  crop too (around its centre). A plain click does nothing. The picture is drawn
  by time about 30 times a second, 2.2 s behind now, so the lines slide left
  instead of jumping once a second; the scale rounds up to the next 0.5 Mbps and
  eases when it changes. Lines have round joins and ends.
- **Nothing drawn moves.** The line is straight between samples with each corner
  rounded over 30 % of its two segments, so a corner depends only on its
  neighbours. The window's edges only cut the line off (an interpolated edge
  point used to make the curve near both ends reshape every frame), and the
  newest part is drawn only once the sample after it has arrived, which is why
  the chart runs 2.2 s behind. `chartMath.outline` is
  tested for exactly this: sliding the window or adding a sample changes no
  command that is already on screen.

## Input limit, buffer and preview

Code: `internal/relay/limits.go`, `internal/relay/preview.go`, `internal/preview`,
`internal/control/preview.go`, `web/assets/preview.js`.

- **Input limit.** Once a second the channel averages the input bitrate over the
  last five seconds (`Config.InputLimitWindow`). Above `MaxInputBitsPerSecond`
  (20 Mbps, and `Config.MaxInputBps` can only lower it) the input is evicted (the
  ingest server closes the connection), the reason is kept in
  `Status.inputNotice` until a new input connects, and the dashboard shows it.
- **Buffer.** `Settings.bufferMs` (nil = `Config.Delay`, 2 s; 0 to 10,000) replaces
  `Config.Delay` everywhere the channel paces output (`Channel.delay()`). An
  automatic stall timeout follows it (three quarters of it, never below one
  second), and a buffer the streamer chose waits at least four seconds for a
  keyframe before the fallback plays. It cannot change while a stream runs
  (`ErrBufferLocked`, 409 `stream_running`): the frames already queued were paced
  for the old one.
- **Preview feed.** `Channel.OpenPreview` attaches a `PreviewFeed` with what there
  is to show, in this order: while a stream runs, each queued video frame of the
  primary track with the output's timestamps (`emit` offers it, starting at a
  keyframe); with no stream, what OBS sends (the ingest side offers it); with no
  OBS either, the fallback clip itself, played in a loop at its own pace from a
  goroutine of the feed (nothing goes to the destination). With none open that is
  a nil check. The queue is bounded (256 frames); a reader that falls behind loses
  frames and resumes at the next keyframe, so the stream is never held up. The feed
  ends when its source changes (the stream starts or stops, OBS connects or
  leaves) and the page opens a new one. Opening a preview replaces the one that is
  open (closing the window and opening it again is never "busy").
  `?source=fallback` (`OpenFallbackPreview`, the Preview Fallback button on the Fallback
  tab) previews the fallback clip itself whatever else is going on: that feed is
  `Chosen`, so it is not moved when OBS connects or the stream starts, and it ends when
  the clip is replaced or deleted (`endClipPreview`). It plays the clip in memory at its
  own pace, sound included.
- **Sound.** The feed also carries the first audio track when it is AAC-LC
  (`PreviewFeed.Audio`, `Stream.AudioConfig`; the live mix, not the VOD one), from the
  same three places as the picture (what OBS sends, what goes out, the clip), starting
  at the first picture's timestamp. It goes to FFmpeg as ADTS over a connection to a
  port the relay opens on 127.0.0.1 for that one process (`internal/preview/audio.go`;
  a second pipe would not be the same on every platform) and is copied
  (`-c:a copy -bsf:a aac_adtstoasc`) into the same MP4, so it costs next to nothing.
  `X-Codec` then reads `avc1.xxxxxx,mp4a.40.2`, and only when FFmpeg really put the
  sound in the file. A stream whose audio is not AAC-LC gets a silent preview. The page
  plays it unmuted with a Sound On / Off button; a browser that refuses starts muted.
  Known limit: picture and sound are each timed by the order they arrive (a reader so
  slow that frames are skipped to the next keyframe can drift them by the skipped time).
- **Live bitrate for the dock.** The per-second rates above feed the limits and the history. For
  the OBS dock the channel loop also takes the rate of every 200 ms and keeps the average of
  the last ten (two seconds, one keyframe interval) in an atomic (`Channel.LiveRates`), so `GET /channels/{id}/rates`
  (about 40 bytes, not cached, no wait for the loop) can be asked five times a second; the dock
  does that while it is visible, smooths each value a little more as it arrives and draws the small
  chart about thirty times a second with every value placed by the time it arrived, so the line slides
  left continuously.
- **Kept 480p copy of the fallback.** Watching the fallback does not convert it while the
  viewer waits: when a clip is prepared or recorded the relay's `ClipReady` hook makes the
  480p copy once (`preview.BuildClipPreview`: the whole clip through FFmpeg, as fast as it goes,
  at a low priority, one at a time) and keeps it as `preview-<source>.mp4` next to the clip
  (about half a second for 8 s of 1440p60 on a PC). `?source=fallback` then plays the file
  (`Service.openFile`: the first 1.6 s at once, then the fragments at the pace of the picture;
  a clip shorter than the minute ends and the page starts it again). A clip with no copy yet
  (made before this existed) is converted live as before and its copy is asked for in the
  background. A new upload, a new recording, or deleting the upload removes the old copy.
- **Video.** `internal/preview` converts the feed with FFmpeg to 480p, 30 fps H.264
  (baseline, ultrafast, about 1.5 Mbps) as fragmented MP4: it decodes the
  whole stream, so it uses real CPU while it plays, which is why it only starts when
  asked. (An earlier version could also pass the original HEVC through in MP4; it was
  removed: the 480p copy is plenty for a window that cannot go full screen, and one
  path is simpler.) The codec string goes to the page in `X-Codec`. At most three
  previews run at once, each for at most 60 seconds. `GET /channels/{id}/preview`
  streams it (headers `X-Codec`, `X-Preview-Source`, `X-Preview-Max-Seconds`) and
  ends when the viewer disconnects, so closing the window stops everything.
- **Page.** The Preview button is left of Start Stream and there whenever there is
  something to show. The window says "Loading Preview" and shows no picture until
  about a second and a half has been received, so the first seconds are never
  choppy; it stays at the live edge, shows the time left, closes by itself when it
  is up, and carries on by itself when the relay moves the preview between sources.
- **Not measured yet:** the CPU of Smooth on a real server (resource testing is
  planned for after deployment).

## OBS setup, the address, and approving addresses

The owner's rules: OBS is set up only through its own settings window (no launch flag, no
hidden option), the negotiation stays between OBS and Twitch (a pasted static answer would
go stale when Twitch's answer changes, for example no server-side encoding that day), and two
separate audio tracks (live and VOD). OBS 33.0.3's source decides the route: for the Custom
service a VOD audio track needs a hidden user.ini key, but for the Twitch service it follows
the "Twitch VOD Track" checkbox in OBS's Output settings, and the Server box has "Specify
Custom Server..." (`using_custom_server`), which OBS sends to while it still asks Twitch for
its configuration (the Config Override box is not offered for the Twitch service).

What the relay sees and does:

- OBS publishes with a ~500 character opaque credential from Twitch as the stream name and
  `?clientConfigId=<uuid>`. Nothing in it can be read or checked by the relay, and the
  encoder sends nothing else that identifies a PC (OBS version only). So the identity is in
  the address OBS is given: `rtmps://host:port/app/<relay key>`. The ingest reads the key
  from the stream name (the Custom-service way) or, when that is not a key, from the second
  part of the application name (`appKey`); the stream name is then Twitch's credential and
  is kept on the channel (`AttachIngestWith`, `IngestCredential`).
- The outgoing connection is made with that credential and configuration id
  (`ebconfig.ForwardKey`; the relay owns the rest of the query: `bandwidthtest=true` in
  private-test mode) so Twitch sees the session it agreed with OBS. The ingest endpoint
  comes from the relay's own request to Twitch (`Proxy.Ensure`, needs the connected
  Twitch account) or `output.server_url`. Without a credential (the Custom-service way)
  the relay negotiates for itself as before. Not verified with a real broadcast: that
  Twitch accepts the credential from the relay's address, and what a reconnect after the
  credential's lifetime needs.
- Because that address is shown in OBS's settings window and printed in OBS's log, a key
  alone is not trusted (`internal/addrapprove`, `Options.Approvals`): a connection with a
  channel's key from an address that channel's owner has not approved is refused and
  recorded as a request (address, how long ago, tries, what OBS called itself); the owner
  approves or denies it on the Connections tab (`GET/POST/DELETE
  /channels/{id}/addresses`, scope `manage`, so not a dock link). IPv6 is compared by its
  /64. At most five approved and five waiting addresses per channel; a request is kept 24 h
  after its last try, an approved address 30 days after its last use. Per channel, so two
  people behind one router have separate lists. Kept in `addresses.json`; the status has
  `pendingAddresses` and the dashboard shows an alert. Failed or waiting connections count
  against the per-address failure limiter. The log line for a refused publish shows only the
  shape (public parts of the address, lengths), never the key or the credential.
- The old route stays in the code and API: `GET /channels/{id}/obs-settings` makes settings
  for a Custom service's Config Override (the relay negotiates once and the result is static);
  the dashboard no longer offers it.

## Approval list and terms

`internal/access` keeps who asked, when, which terms version they accepted and
the verdict (`pending`, `approved`, `denied`, `revoked`) in `data_dir/access.json`
(written atomically). `control.Registry` is the set of channels the API can see;
approving someone makes a channel from the `access.channel` template at run time
(`Provisioner` in `cmd/luuna-relay`, which also registers the ingest key
resolver and the EB config proxy for it) and revoking switches it off, stops the
session, deletes the person's sessions and dock links. Admins and owners of
configured channels never need approval. Everyone else authenticates with
`scopeSelf` only: `/me`, `/access`, `/access/request`, `/access/terms`, sign out.
Errors `terms_required` and `terms_changed` carry the rule. A person denied or
removed can ask again after `access.RequestCooldown` (24 h).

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
| OBS Start Streaming | Input connects. With **Start With OBS** on (the default) the broadcast then starts by itself once the stream is usable (once per OBS connection, retried for up to 90 s while the fallback is prepared; in the mode in force, a test broadcast while Test Broadcast is on). Off: no broadcast starts |
| Dock/web Start | Session starts (if lock, input and fallback checks pass); idempotent |
| OBS **Stop Streaming** (the encoder says it is stopping: `FCUnpublish`/`deleteStream`) | The buffered video (up to the buffer length) goes out, then the session ends ("OBS stopped the stream"); no fallback. Not live yet (connecting or reconnecting): ends at once |
| OBS crash, freeze, network loss, PC reboot (no end-of-stream message) | Session continues on fallback |
| OBS reconnects (compatible) | Returns to input after stabilisation |
| Frames missing at or above the streamer's limit (default 60%, over a 5 s window; at 100% only a stall switches) | Switches to the fallback; returns when the loss is at most half the limit and the fallback has played 10 s (no flip-flopping around the limit) |
| **Minimum Fallback Time** (Fallback tab: Default, or 5 to 60 minutes in 5 minute steps; can be changed while live and applies at once) | After any switch to the fallback the stream stays there at least this long before it may switch back, on top of the rules above (`runFallback`). While it holds the stream and OBS looks fine, the outage countdown does not run (OBS is not away); the status carries `fallbackHold` |
| **Finish Fallback Video** (Advanced tab, default off; can be changed while live and applies at once) | When OBS is ready to take over (stable, not held by the minimum fallback time) while a recorded, uploaded or configured video is playing as the fallback, the run in progress is played to its end first (`segment.finishing`/`finishLoop`, `runFallback`); the stream then goes back. A black screen or a picture is never held. If OBS stops being ready the wait is forgotten and starts again later. While waiting, the outage countdown does not run; the status carries `fallbackHold` with `kind` `video`. After the end the switch back still needs a keyframe of OBS, so the first moments of the next run can show before the cut |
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
