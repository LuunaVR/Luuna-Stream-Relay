# Architecture

Luuna Stream Relay forwards the encoded video of OBS to Twitch without decoding or
re-encoding it. When the connection from OBS fails, it keeps the same Twitch
broadcast running on a prepared fallback clip and returns to OBS when the input is
healthy again. This document describes how the pieces fit together. The HTTP API
itself is documented in [openapi.json](openapi.json).

## Overview

```mermaid
flowchart LR
    OBS["OBS (Twitch service, Enhanced Broadcasting)"]
    subgraph Relay["Relay"]
        ING["RTMP ingest"]
        CH["Channel engine"]
        FB[("Fallback clip")]
        PUB["Outgoing publisher"]
        API["Control API and pages"]
        GEN["Fallback generator and preview (FFmpeg)"]
    end
    TW["Twitch ingest"]
    TCFG["Twitch configuration service"]
    BR["Browser: dashboard and OBS dock"]

    OBS -->|"E-RTMP multitrack, relay key"| ING
    ING --> CH
    FB --> CH
    CH --> PUB
    PUB -->|"one E-RTMP session"| TW
    OBS -.->|"configuration request"| TCFG
    PUB -.->|"configuration request"| TCFG
    BR -->|"HTTPS and bearer token"| API
    API --> CH
    GEN --> FB
    CH --> GEN
```

Each streamer has one channel. A channel owns one input connection from OBS, one
outgoing session to Twitch and one fallback clip. The relay never changes the
encoded frames: it decides which source feeds the outgoing session and rewrites
message timestamps so the timeline stays continuous across switches.

| Listener | Config key | Default | Purpose |
|---|---|---|---|
| RTMP ingest | `ingest.listen` | `127.0.0.1:1935` | OBS publishes here. TLS (rtmps) when `ingest.tls_cert_file` is set. |
| Control | `control.listen` | `127.0.0.1:8080` | Dashboard, OBS dock and API. TLS when `control.tls_cert_file` is set. |

## Components

The service is the single binary `cmd/luuna-relay`. Everything else is in `internal/`.

| Package | Responsibility |
|---|---|
| `rtmp`, `amf0` | RTMP handshake, chunk stream with bounded memory, publish flow (server and client) and AMF0. Media bodies stay opaque bytes. |
| `media` | E-RTMP parsing and building (multitrack OneTrack, ModEx), keyframe classification, HEVC parameter sets, FLV files. |
| `ingest` | Accepts publish connections, finds the channel from the relay key, applies address approval, failure rate limiting and the connection cap. |
| `relay` | The channel engine: buffer, pacing, source switching, timestamps, audio continuity, outgoing publisher, recording, preview feed, bitrate history, usage records. |
| `publish` | The publishing lock that decides which destinations a session may use. |
| `ebconfig` | Twitch's `GetClientConfiguration` negotiation and the outgoing publish name. |
| `fallbackgen`, `clipgen` | Build black screen, image and video clips with OBS's exact decoder configuration. `clipgen` keeps FFmpeg out of the channel loop. |
| `preview` | Converts the preview feed to 480p H.264 with FFmpeg. |
| `control` | HTTP API, embedded dashboard and dock pages, credentials and scopes. |
| `twitchauth` | Twitch sign-in, Connect Twitch, encrypted account store, sessions, stream key retrieval. |
| `access`, `addrapprove` | The approval list of people, and approved or waiting network addresses per channel. |
| `relaykeys`, `secretbox` | Per-channel relay keys, and AES-256-GCM sealing with a derived key. |
| `usage`, `logbuf` | Finished session records and an in-memory log ring for the Admin tab. |
| `certreload`, `config` | Certificates that renew without a restart, and the JSON configuration (secrets only by file path). |

Test support lives in `fakesink` (a Twitch ingest stand-in that checks IVS-style
rules), `faketwitch`, `synth`, `netsim` and `e2e`. `cmd/lsr-dev` and
`cmd/lsr-privacyscan` are command line tools.

## The channel engine

A channel runs a single goroutine that owns all of its state, so it needs no locks.
Everything else talks to it through bounded channels:

- the ingest connection pushes parsed messages through a queue of 2048 entries and
  blocks when it is full, which back-pressures OBS over TCP;
- the outgoing publisher drains its own bounded queue in a separate goroutine;
- API calls run as closures on the loop, and recording, fallback preparation and the
  publisher report back through channels;
- a 5 ms tick drives pacing and health checks.

### Input

Each ingest connection has a handle that unwraps the 32-bit timestamps, remembers the
NAL length size, classifies every video frame (closed random access or not) and carries
a generation number. The generation changes when OBS reconnects or its timestamps jump
(more than one second back or ten seconds forward).

The first coded frame freezes the input's track layout and the exact bytes of every
decoder configuration. A later change marks the input incompatible. Only one input may
publish to a channel. A second connection is refused unless the first one is stalled
or has sent no video, in which case it replaces the first.

### Sources and segments

Exactly one source feeds the outgoing session at a time: `input`, `fallback` or `none`.

```mermaid
stateDiagram-v2
    [*] --> none: session connected
    none --> input: usable input and an aligned keyframe
    none --> fallback: no usable input after the keyframe wait
    input --> fallback: stall, lag, frame loss, input problem, disconnect or manual fallback
    input --> none: no compatible fallback clip
    fallback --> input: input stable, aligned keyframe due
    input --> [*]: OBS stopped on purpose, buffer drained
```

**Input segment.** It starts at the oldest keyframe that is aligned on every video
track and still fits the latency budget. Choosing the oldest is deliberate: always
taking the newest never settles when the keyframe interval is shorter than the buffer.
Stale data before the start is discarded.

Frames are released by media clock: a message with output timestamp `t` leaves at
`anchor + (t - t0)`. Once a second the relay compares the median time frames spent
queued with the buffer length and moves the anchor by at most 2 ms toward it. This
absorbs clock drift between encoder and server without touching media timestamps.

A segment ends at the last presentation-complete point, so a B-frame group is never
cut, when the input stalls, falls behind, loses too many frames, disconnects or changes
configuration, or when the manual fallback is on. If OBS stopped on purpose, the
session ends once the buffered video has gone out.

**Fallback segment.** The clip loops on a continuous timeline. The relay returns to
the input when all of these hold:

- the manual fallback is off and the Minimum Fallback Time has passed;
- the input is usable and has been stable for `return_stable_ms` (default 3 s);
- with Finish Fallback Video on and a video playing, the current run has ended;
- the current mini-GOP is complete and an aligned keyframe is due within the buffer.

### Input health

| Signal | Meaning | Default |
|---|---|---|
| Stalled | No video for the stall timeout. | Three quarters of the buffer, at least 1 s (or `stall_timeout_ms`) |
| Behind | A frame was released later than the stall timeout after its schedule (at least 15 s with frame loss set to Outages Only). | |
| Lossy | The share of the stream's normal frames that did not arrive over a 5 s window reached the streamer's limit. | 60 percent |

The normal frame gap is learned from the first healthy frames. A lossy input returns
only when the share has fallen to half the limit (at least 5 percent) and the fallback
has played for 10 s, so loss hovering around the limit does not flip the stream back
and forth. A limit of 100 percent means only a real stall switches. After a lag the
relay waits until arrival keeps up with real time and no backlog is released in a burst.

### Buffer, timestamps and audio

**Buffer.** The buffer delays output so a short stall or jitter is hidden from
viewers. `delay_ms` sets the default (2000 ms). A streamer can choose 0 to 10000 ms,
saved per channel. It cannot change while a stream runs, because the queued frames were
paced for the old value (`409 stream_running`). A new input waits at most twice the
buffer for a keyframe before the fallback plays, and never less than 4 s when the
streamer chose the buffer.

**Timestamps.** Frames are forwarded byte for byte; only the RTMP message timestamp
changes. At a switch the new segment's offset is the larger of the highest presentation
time sent plus one frame minus the new presentation time, and the last video decode
time plus 1 ms minus the new decode time. Decode times therefore increase strictly on
every track and presentation continues without a gap. A message that would break
monotonicity is dropped.

**Audio.** AAC frames are 1024 samples (21.3 ms at 48 kHz), so the audio of two sources
meets at an arbitrary phase. At every switch each AAC-LC mono or stereo track is kept on
one continuous frame grid: a hole of a frame or more is filled with whole silent AAC
frames (at most 100, about 2 s), the new audio is shifted by at most half a frame (the
shift never accumulates) and a frame overlapping the previous one by more than half a
frame is dropped. Tracks are handled separately, so the live and VOD mix stay
independent. Other audio keeps the plain timestamp mapping.

### Protection of the output

- When the queue to Twitch grows beyond 6 MiB, the stale backlog is discarded and the
  stream resumes at the next keyframe.
- An input averaging more than 20 Mbps over 5 s is disconnected and the dashboard says
  why. The limit cannot be raised.
- The input buffer holds at most 64 MiB.

Tests assert the invariants with the fake ingest: no sequence header change, strictly
increasing video decode times per track, a keyframe first on every track and
byte-identical frames.

## Outgoing session lifecycle

```mermaid
stateDiagram-v2
    [*] --> idle
    idle --> connecting: Start
    connecting --> live: connected
    connecting --> idle: first connection fails
    live --> reconnecting: connection lost
    reconnecting --> live: reconnected
    reconnecting --> idle: more than 10 failed attempts
    live --> idle: stopped, OBS stopped, outage limit
    connecting --> idle: stopped
    reconnecting --> idle: stopped
```

A session starts only through a start request: from the dashboard, from the dock, or
automatically when OBS starts streaming and Start With OBS is on. Starting checks the
publishing lock, requires a complete input with a video track and, by default
(`require_fallback`), a compatible fallback clip. Start is idempotent.

After a connection loss the relay retries with a backoff of 1, 2, 4, 8, 16 and then 32 s.
A reconnect is a new RTMP session on the same media timeline: the sequence headers are
sent again. A failure of the very first connection ends the session at once.

| Event | Effect |
|---|---|
| OBS starts streaming, Start With OBS on | The broadcast starts once the input is usable, retried for up to 90 s while the fallback is prepared. Once per OBS connection, in the mode in force. |
| OBS Stop Streaming (FCUnpublish or deleteStream) | The buffered video goes out, then the session ends and no fallback plays. If not live yet, it ends at once. |
| OBS crash, freeze or network loss | The session continues on the fallback. |
| OBS reconnects, same settings | Return to the input after it has been stable. |
| OBS reconnects, other encoder settings | Stays on the fallback and reports the input as incompatible. A generated fallback is prepared again. |
| Minimum Fallback Time (5 to 60 min, default none) | After any switch to the fallback the stream stays there at least this long. |
| Finish Fallback Video (default off) | A recorded, uploaded or configured video finishes its current run before the switch back. A black screen or picture is never held. |
| Stop from dashboard or dock | The session ends and the input stays connected. A later OBS reconnect does not start a broadcast. |
| Outage limit reached (5 to 30 min, default 10) | The session ends and the reason is recorded. Add Time restarts the countdown. |

The outage countdown runs while the session is on the fallback or has no media because
the input is gone. It does not run while OBS looks fine and only a hold (Minimum
Fallback Time or Finish Fallback Video) keeps the fallback. Streamer settings are saved
in `settings.json` next to the channel's clips.

## Fallback clips

A fallback is an FLV file of E-RTMP messages. The loader requires sequence headers for
every track, every video track starting with a keyframe at the same time, monotonic
timestamps and at least one second of video. It trims the clip to whole GOPs, ending
immediately before its last keyframe, so a loop restarts exactly one keyframe interval after
the previous one. A clip is spliced in only when its track layout and decoder
configuration bytes are identical to the running stream. Otherwise the relay stays on
its current source and reports why.

Clips are stored per channel in `<data_dir>/clips/<channel>/`. The sources are Black
Screen, Image, Video and Recording. A saved clip takes precedence over a configured
`fallback_clip` file on every start. With no fallback at all, a black screen is made
5 s after the channel starts, as soon as the OBS settings are known.

**Recording.** `POST /api/v1/channels/{id}/fallback/recording` records 1 to 60 whole
seconds of the live input, from the next closed-GOP keyframe to the first keyframe at
or after the requested length. The loop hands frame copies to a writer goroutine
through a bounded queue and drops the recording rather than block if the writer falls
behind. The file is written to a temporary name, loaded through the same checks as any
clip, compared with the running stream and renamed to `fallback.flv`. A recording is
discarded if OBS disconnects, stalls or lags meanwhile. It never touches the session.

### Generated fallbacks

Code: `internal/fallbackgen`, `internal/clipgen`, `internal/relay/generate.go`.

```mermaid
flowchart LR
    OBS["OBS messages"] --> OBSV["Observer"]
    OBSV -->|"headers, two keyframes, one P frame"| REF[("Reference: reference.bin")]
    UP["Upload or black"] --> GEN["Generator"]
    REF --> GEN
    GEN --> CHK["Decode self-check"]
    CHK --> LOAD["Clip loader and layout check"]
    LOAD --> CLIP[("fallback.flv")]
    GEN --> CACHE[("prepared-kind.flv")]
```

**Learning.** An observer sees every message of a connection. After the sequence
headers, two keyframes and a non-key frame (under 5 s at a 2 s keyframe interval) it
produces a reference: the exact parameter sets and hvcC, the audio configurations,
frame rate, keyframe interval and the SEI units OBS attaches to its access units. It is
saved in `reference.bin`, with the measured input bitrate in `reference.rate`, so a
picture can be prepared while OBS is disconnected. If a new connection has a different
decoder configuration, a generated clip is prepared again from its saved upload.

**Picture and repeat frames.** x265 encodes one real picture per keyframe interval,
intra-only, with settings derived from the reference SPS and PPS. The parameter sets
x265 wrote are parsed and every decode-relevant field is compared with the reference. A
mismatch is an error naming the fields, never a clip. The clip carries OBS's own
parameter sets, so the byte-identical check passes. The frames in between come from the
relay's own HEVC slice writer: P slices with explicit reference picture sets and every
coding unit skipped. They decode to the keyframe's exact pixels, so nothing drifts, and
cost a few hundred bytes each.

**Padding.** Filler data NAL units (type 38) raise the average to the stream's bitrate,
as OBS's constant-bitrate encoder produces for a static scene. The target follows the
average input bitrate, measured once per OBS connection: 3 seconds after the input starts,
while it is healthy, over a 10 second window, rounded to 100 kbps and capped at 12000 kbps.
`fallback_pad_kbps` sets it by hand (0 turns padding off).

**Self-check.** Before a clip is offered, FFmpeg decodes the generator's own pictures
under the reference parameter sets and every frame must match exactly.

**Limits.** Generation needs FFmpeg with libx265 on the host and a reference from an
HEVC stream with one video track, 8-bit 4:2:0, without scaling lists, PCM, tiles,
wavefront, lossless coding, weighted prediction or PPS extensions. Black Screen and
Image clips are 8 s (whole keyframe intervals) with silent AAC frames. Images are
letterboxed, never cropped or stretched.

| Upload | Limits |
|---|---|
| Image | PNG or JPEG, 20 MiB, at most 8192 pixels on a side and 40 megapixels. |
| Video | MP4, MOV, Matroska, WebM or AVI, 100 MB, 60 s, at most 4096 x 2304 and 120 fps. |

**Video.** The file is inspected without decoding and read only through a whitelist of
containers, so playlists and network inputs are never followed. One FFmpeg run scales it
to the reference's visible picture, pads it with black, converts the frame rate, holds
the last picture to the end of the last keyframe interval and encodes it with x265. The
slice headers of the encoder's P frames are rewritten for the reference's parameter
sets, and anything that cannot be expressed refuses the clip. A decode self-check
compares every picture, and the closing keyframe must equal the first, so a loop is a
closed GOP. The first sound track is converted to AAC-LC per audio track of the
reference with 30 ms fades at the loop ends. One video is prepared at a time on the
whole host, at a lower priority and bounded to 20 minutes.

**Cache.** Every prepared clip is kept as `prepared-<kind>.flv` with a `.json` holding
the encoder settings key and the padding. An upload is prepared and kept without
changing the fallback in use. Make Active loads a kept clip at once and prepares again
only when the encoder settings changed or the padding differs by more than 300 kbps. Uploads stay as received
(`fallback-image.bin`, `fallback-video.bin`) whichever fallback is in use, and Preview
Fallback plays a kept 480p copy (`preview-<source>.mp4`).

`DELETE .../fallback` drops the clip in use and returns to a black screen. With
`?kind=image` or `?kind=video` it deletes that upload and its kept clip. The saved video
can be downloaded as uploaded once every 10 minutes per channel (administrators are not
limited), with the credential in the `Authorization` header only.

## Preview pipeline

```mermaid
flowchart LR
    A["Outgoing video (stream running)"] --> F["Preview feed"]
    B["OBS input (no stream)"] --> F
    C["Fallback clip (no OBS)"] --> F
    F -->|"bounded queue, 256 frames"| X["FFmpeg: 480p30 H.264, fragmented MP4"]
    AU["First audio track, AAC-LC"] -->|"ADTS over a loopback port"| X
    X --> H["GET preview"]
    H --> P["Browser media source"]
```

A feed attaches to the first source that exists: the outgoing video while a stream
runs, then what OBS sends, then the fallback clip. `?source=fallback` previews the clip
whatever else is happening. A reader that falls behind loses frames and resumes at the
next keyframe, so the stream is never held up. With no preview open the cost is a nil
check.

FFmpeg decodes the whole stream, so a preview uses real CPU and runs only when asked. It
produces H.264 baseline at 480p and 30 fps, about 1.5 Mbps. At most three previews run
on a host, each for at most 60 s. The first audio track is copied in when it is AAC-LC.
Nothing from a preview goes to Twitch.

## Bitrate history

Every second a channel stores what came in and what went out in a ring of six hours.
`GET /api/v1/channels/{id}/history?seconds=N` (10 to 21600, default 120) averages it
into at most 720 steps, cut from the newest sample backwards so the picture does not
shift. For the dock, `GET .../rates` returns the average of the last ten 200 ms rates
(2 s, one keyframe interval) without waiting for the channel loop, so it can be polled
several times a second.

## Control API and pages

[openapi.json](openapi.json) is the reference. A test checks it against the registered
routes, including which routes need which scope.

**Conventions.** Versioned under `/api/v1`, plural resources, camelCase fields, lists as
`{"items": [...]}`. Starting a stream is `POST` to a channel's `output`, stopping is
`DELETE`; both are idempotent. Errors are RFC 9457 `application/problem+json` with a
stable `code`. Bodies must be JSON and are limited to 64 KiB, except picture uploads
(20 MiB) and video uploads (100 MiB). Nothing is cached and there is no CORS. Health is
`/healthz` (process up) and `/readyz` (every channel loop answers).

| Credential | Scopes | Reaches |
|---|---|---|
| Operator token (`control.admin_token_file`, at least 32 characters) | read, control, manage, admin | Every channel |
| Twitch sign-in session | read, control, manage; admin for `twitch.admin_user_ids` | Own channels (admins: every channel) |
| Dock token (`lsd_...`) | read, control | One channel |

`control` covers start, stop, Add Time, the manual fallback and answering address
requests. `manage` covers settings, recording, uploads, relay key, dock link and the
Twitch connection. `admin` covers the Admin tab. A channel a credential cannot reach
answers 404. Failed authentications are rate limited per address.

**Approval list.** With `access.enabled`, anyone can sign in with Twitch and ask for
access after accepting the terms, but only admins, owners of configured channels and
people an admin approves can use the relay. Approving creates a channel from the
`access.channel` template at run time. Revoking switches it off, stops its session and
deletes the person's sessions and dock links. A declined or revoked person can ask
again after 24 hours.

**Pages.** The binary embeds the dashboard (`/`) and the dock (`/dock`). The dashboard
has the tabs Dashboard, Fallback, Connections, Advanced and, for admins, Admin. A strict
Content Security Policy allows only the pages' own scripts and styles.

**Dock link.** One per channel, shown on the Connections tab as
`https://<relay>/dock#t=<token>`. The token sits in the URL fragment, so it is never sent
to a server, and the page moves it into local storage. The store keeps its SHA-256 and an
encrypted copy so the link can be shown again. Resetting makes a new link and the old one
stops working at once.

**Usage and logs.** When a session ends, the channel reports a record (mode, start, how
it ended, data in and out, time on the fallback). One JSON line per session goes to
`<data_dir>/usage.jsonl`, and the newest 50000 are kept in memory. A log ring holds the
last 2000 entries and hides attributes whose names look like a credential. Both are
read through admin-only endpoints.

## OBS address and approval flow

OBS uses the Twitch service. In its Server box it is given the relay's address with the
channel's relay key, `rtmps://<host>:<port>/app/<relay key>`, through Specify Custom
Server. OBS still asks Twitch for its Enhanced Broadcasting configuration, so the
negotiation stays between OBS and Twitch, and it publishes to the relay with what Twitch
issued.

```mermaid
sequenceDiagram
    participant O as OBS
    participant R as Relay
    participant T as Twitch configuration service
    participant I as Twitch ingest

    O->>T: GetClientConfiguration
    T-->>O: encoders, audio, endpoints, credential, config id
    O->>R: publish app/relay key, name is credential with clientConfigId
    R->>R: find the channel from the relay key
    alt address not approved
        R-->>O: refused, request recorded
        Note over R: streamer approves on the dashboard or dock
        O->>R: publish again
    end
    R->>T: GetClientConfiguration with the stream key
    T-->>R: ingest endpoint
    R->>I: publish with the credential and clientConfigId
    O->>R: E-RTMP media
    R->>I: same media, timestamps rebased
```

The ingest finds the channel from the stream name when that is a relay key, or else
from the second part of the application name (`app/<key>`). In the second case the
stream name is Twitch's credential and the channel remembers it. The outgoing connection
uses that credential and the configuration id, so Twitch sees the session it agreed with
OBS. The relay owns the rest of the query: `bandwidthtest=true` follows the mode in
force and anything else the encoder added is dropped. The ingest endpoint comes from the
relay's own request to Twitch (it needs the connected Twitch account), or from
`output.server_url` when that request fails. Without a credential in the stream name, the
relay negotiates for itself.

For channels with `output.enhanced_broadcasting` on, the relay also answers
`POST /api/v3/GetClientConfiguration`: it forwards the request to Twitch with the
streamer's key, returns the configuration with the endpoint rewritten to the relay and no
Twitch credential, and answers repeated requests from its cache while a session runs.
`GET /api/v1/channels/{id}/obs-settings` returns such a configuration as JSON for a Custom
service. The dashboard offers neither.

**Address approval.** The address OBS is given contains the relay key, which can end up
in a screenshot or a shared log. A key alone is therefore not trusted
(`ingest.require_address_approval`, on by default). A connection with a channel's key
from an address the streamer has not approved is refused and recorded as a request with the
address, the number of attempts, the time and what OBS called itself. The streamer approves
or denies it on the Connections tab or from the dock.

- IPv4 addresses are compared as they are and IPv6 addresses by their /64.
- A channel keeps at most 5 approved and 5 waiting addresses. A request is kept 24 hours
  after its last attempt, an approved address 30 days after its last use.
- The lists are per channel, stored in `addresses.json`, and the dashboard shows an alert
  while a request waits.
- Waiting connections count against the per-address failure limiter (5 in a minute).
- The log line for a refused publish shows only the shape of the request (address parts
  and lengths), never the key or the credential.

## Twitch accounts

Twitch sign-in is optional (`twitch` in the configuration, which needs `data_dir`). Code:
`internal/twitchauth`.

- **Two steps.** Signing in proves who the person is: authorization code flow with the
  scope `openid`. It stores the name and picture, opens a relay session and keeps no
  Twitch token. **Connect Twitch** is a second flow from the Connections tab with the
  scopes `openid` and `channel:read:stream_key`. It must come back as the same account
  and stores a refresh token. Signing out does not touch the connection, and
  disconnecting does not sign anyone out.
- **State.** Each flow sends a random `state` and sets it in an HttpOnly, SameSite=Lax
  cookie (Secure over https). The callback needs both. A state is single use and expires
  after 10 minutes.
- **Who may sign in.** Owners of configured channels and admins; with the approval list
  on, anyone. Others are refused and their grant is revoked at Twitch.
- **Relay sessions.** The page receives a one-time code (valid 60 s) in the URL fragment
  and trades it with `POST /api/v1/sessions` for a random session token. The relay stores
  only its SHA-256 in `sessions.json`: 72 hours by default (`twitch.session_hours`), at
  most 10 per user. A session reaches only channels whose `twitch_user_id` is its own.

**What is stored.** One file per user, `<data_dir>/accounts/<id>.json`, with the name,
picture and, after Connect Twitch, the refresh token. It is encrypted with AES-256-GCM
under a key derived from the secret in `twitch.encryption_key_file` (at least 32
characters, kept outside `data_dir`). The user id is bound to the ciphertext, so a file
copied under another name does not decrypt. Writes are atomic and owner-only.

**What is not stored.** The stream key. It is fetched from `GET /helix/streams/key` when
a session or a configuration request needs it, kept in memory and never written or
logged. Access tokens are cached in memory only.

**Refresh and disconnect.** One refresh runs at a time per user, because Twitch rotates
refresh tokens. The rotated token is saved before the new access token is used. If
Twitch rejects the saved login, the connection is forgotten and the user is
asked to connect again. Disconnecting revokes the grant at Twitch (best effort) and
deletes the saved token. The user stays signed in and keeps the dock link and relay key,
but streaming refuses to start until Twitch is connected again.

## Security model

- **Relay keys** are 256-bit random values (`lsk_...`), one per channel, made the first
  time the Connections tab asks. The relay checks them by SHA-256 and keeps an AES-GCM
  copy in `relay-keys.json` so the dashboard can show them again, under a key derived
  from the operator token. A key can be reset and the old one stops working at once. A
  channel can also use `ingest_key_sha256` from the configuration. Showing or resetting a
  key needs `manage`, so a dock link cannot read it.
- **Ingest.** Optional rtmps with a certificate read at the first handshake and again
  when renewed. When `ingest.public_url` has a host name, a client that asks for another
  name or none is refused before it sees the certificate (`tls_any_server_name` turns this
  off). There is a connection cap (`max_conns`, default 16), handshake and read timeouts
  (10 s and 30 s), bounded chunk memory and per-address blocking after repeated failures.
- **Publishing lock.** A channel's `output.mode` is the most it may do. `local` publishes
  only to loopback or private sinks, `private-test` sends a Twitch bandwidth test and
  needs `publishing.allow_private_test`, and `public` goes live and needs
  `publishing.public_unlock` plus an environment variable at process start. With Test
  Broadcast on (the default) a public channel sends a private test. Both non-local modes
  are impossible inside test binaries and when `CI` is set.
- **Control API.** Bearer tokens only, so there is no cross-site request risk; the only
  cookie is the short-lived sign-in state. Responses carry strict headers, requests have
  body limits and timeouts, and login routes are rate limited per address. The relay
  believes `X-Forwarded-For` only from `control.trusted_proxies`.
- **Secrets and process.** The configuration refers to secrets by file path. Stream keys
  and credentials are not logged. The container runs as a non-root user with a read-only
  root file system and one writable volume.

## Deployment shape

```mermaid
flowchart LR
    OBS["OBS"] -->|"rtmps, ingest port"| R["Relay"]
    BR["Browser"] -->|"https, web port"| C["Caddy"]
    C -->|"http, fixed address"| R
    R -->|"E-RTMP"| TW["Twitch"]
```

The production stack is the relay behind Caddy. Caddy obtains a wildcard certificate
through a DNS challenge, serves only the exact host name and proxies the dashboard and API
to the relay on port 8080. The relay terminates rtmps itself, reading the certificate
Caddy writes to a shared read-only volume. Only the two chosen public ports are open. The
image contains FFmpeg with x265 for fallback preparation and a health check
(`luuna-relay -healthcheck` asks `/readyz`). See [deployment.md](deployment.md) for the
setup.
