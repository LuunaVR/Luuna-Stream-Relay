# Luuna Stream Relay

A private, self-hosted, CPU-only relay that sits between OBS and Twitch:

```
OBS (home) ──E-RTMP──▶ Luuna Stream Relay (VPS) ──E-RTMP──▶ Twitch
```

The goal is to forward OBS's encoded Twitch Enhanced Broadcasting output
(target: native 1440p60 HEVC with separate live/VOD audio) **without
re-encoding**, and to keep the Twitch broadcast alive on a pre-encoded
fallback clip when the home connection or OBS fails.

> **Status: early development.** Tested locally and in private Twitch
> bandwidth tests; not yet run on a real server or for a public broadcast. See
> [docs/plan.md](docs/plan.md) for what exists and what is next,
> [docs/progress.md](docs/progress.md) for the evidence, and
> [docs/feasibility.md](docs/feasibility.md) for open questions. Do not use for
> real broadcasts yet.

## What works today (tested locally with synthetic streams)

- **Ingest:** RTMP ingest with per-channel relay credentials. They are
  independent from Twitch credentials, and a second simultaneous publisher
  is rejected.
- **Passthrough:** byte-exact forwarding of Enhanced RTMP media: HEVC/H.264
  video tracks, AAC live (track 0) and VOD (track 1) audio, multitrack
  OneTrack layout as produced by OBS.
- **Independent output:** the outgoing session starts **only** on explicit
  Start. OBS connecting never starts a broadcast, and reconnecting after
  Stop does not restart one.
- **Failover:** OBS stall, disconnect or crash switches to a fallback clip,
  and the relay returns to OBS automatically once input is stable. All of
  this happens in one outgoing session with continuous, monotonic
  timestamps (worst presentation gap measured: one frame).
- **Strict compatibility:** a fallback or reconnected input is spliced in only
  if its decoder configuration is byte-identical. Otherwise the relay
  refuses and reports why; there is no silent quality change.
- **Audio continuity at switches:** holes between the two sources' audio are
  filled with silent AAC frames and the new audio is aligned to a continuous
  frame grid (a shift of at most 10.7 ms, per track, not accumulating).
- **Input limit:** an input that averages more than **20 Mbps** over five seconds
  is disconnected (the limit cannot be raised), and the dashboard says why.
  Uploads are limited too: pictures 20 MiB, 8192 px; videos 100 MB, 60 seconds.
- **Buffer:** Advanced has a Buffer slider, 0 to 10 seconds (default 2). The buffer
  is what hides short stalls and jitter from viewers; lowering it, down to none,
  cuts the delay for streams where chat plays along, and the fallback still takes
  over if OBS drops (a stall then shows for about a second first). It can only
  change while no stream is running.
- **Dashboard (`/`) and OBS dock (`/dock`):** two web pages served by the
  relay. The dashboard has tabs: **Dashboard** (state, Start/Stop that always
  asks for confirmation, signal path OBS to relay to Twitch, and a bitrate chart that glides smoothly, has - and + zoom
  buttons (out as far as the running stream has lasted, up to six hours), crops to a stretch you drag across (the chart then stands still, Reset goes back), and
  steps its scale in 0.5 Mbps (one minute by default); and a **Preview** button,
  to the left of Start Stream, that is there whenever there is something to show:
  OBS is sending, a stream is running (the fallback included) or a fallback is
  loaded. It opens a window with the relay's video converted to 480p: what OBS
  sends before the stream starts, what goes out while it runs, or the fallback
  itself when OBS is not there. Nothing is sent to Twitch for it, the stream's sound plays (a
  Sound On / Off button in the window; a browser that refuses sound starts it off),
  it says Loading Preview until it can play smoothly, and it closes by itself after
  a minute or when it is closed),
  **Fallback**, **Connections** (the Twitch account with its profile picture, and
  Getting Started: short steps to set up OBS with the OBS Dock as an optional last
  step; addresses and links stay blurred until clicked), **Advanced** (tracks, counters, relay process,
  events, and rarely needed tools such as Force Fallback) and **Admin** (admins only: every channel and user). Names are Title
  Case, text is short, details are in hover/focus tooltips. The footer links to
  the project on GitHub and has a Credits dialog. The dock is a separate, much
  smaller page for OBS's custom browser dock: status, Start/Stop with
  confirmation, three status dots, bitrates and Add Time. It signs in with
  a limited **dock link**: one per streamer, shown on the Connections tab, and
  replaced (the old one stops working) with Reset Link. OBS render/encode
  statistics are not built.
- **Fallback sources:** the Fallback tab offers three clear choices: **Black
  Screen** (the default, made automatically when there is no fallback at all),
  **Image** (PNG or JPEG, fitted into the stream size with black bars) and
  **Video**, which has **Upload Video** (MP4, MOV, WebM, MKV or AVI, up to 100 MB,
  60 seconds and a source of at most 4096 x 2304 and 120 fps, converted to your
  stream's size and frame rate; its sound plays too) and **Record Video** (a
  window with a slider asks how long, any whole number of seconds from 1 to 60, of what
  OBS sends; it ends at the next keyframe after that, so it can run a little longer).
  **Preview Fallback** under the choices plays the fallback in use (with its sound,
  whatever OBS is doing and nothing goes to Twitch). **Download Video** gives you the
  video you uploaded back, as it was, once every 10 minutes (an administrator as
  often as they like); the request needs your sign-in in its header, so a copied
  address works for nobody else.
  What can be done with the choice in use sits centred under the choices. **An
  uploaded picture and an uploaded video are both kept** whichever fallback is in
  use: choosing Black Screen does not delete them, the Image and Video buttons
  show **Saved**, and picking one uses it again without uploading it again (the
  video is prepared again, which takes a few minutes). Uploading a new one asks
  first and replaces the saved one. A red **Delete Image** or **Delete Video**
  deletes the saved upload for good, and a red **Delete Recording** drops the
  recording in use; whatever was in use goes back to the black screen. They live
  in the relay's `data_dir`, which on the server is the data volume (back it up).
  The black
  screen, the picture and the video are prepared by the relay itself. The relay learns your encoder
  settings from the first OBS connection (and keeps them), then makes a clip that
  carries OBS's exact decoder configuration, so the seamless switch works without
  recording anything. If you later change OBS's encoder settings, a prepared
  clip is made again for the new ones. Clips are padded with filler data to the
  stream's bitrate, as OBS's constant-bitrate encoder does (the clip Twitch
  accepted in the private tests was 9 Mbps of mostly filler). Needs FFmpeg with
  x265 on the relay host. A video takes a few minutes of CPU to prepare (two
  threads, one video at a time on the whole relay, twenty minutes at most, at a low priority so a live stream is not slowed) and the
  channel's status shows it as preparing.
- **Trigger on frame drops:** a streamer chooses when a choppy input is too bad to keep.
  The relay measures the share of the stream's normal frames that did not arrive
  over the last few seconds (it learns the normal frame rate from the first
  healthy frames) and switches to the fallback when that share reaches the limit:
  10% to 100%, default 60% (at 100% it only switches when the video stops
  completely). Below the limit the stream stays live and choppy; the relay never
  invents frames. It switches back only when the loss has fallen to half the
  limit and the fallback has played for a while, so loss bouncing around the
  limit (say 65% to 75% with a 60% limit) does not flip the stream back and forth.
- **Max fallback time:** while the broadcast runs on the fallback because OBS is away,
  a countdown runs (Dashboard tab and OBS dock) and the broadcast **ends** when it
  reaches zero, so a stream whose owner has walked away does not run forever. The
  limit is 5 to 30 minutes in steps of one (default 10, a slider per channel in the
  Fallback tab) and applies per outage: it starts again when OBS returns.
  **Add Time** starts the countdown again from the full limit, as often as you
  like, from the dashboard or the dock (so from a phone as well). There is no
  unlimited setting.
- **Relay key:** what OBS connects with (typed where OBS asks for the stream
  key). The relay makes one for every streamer; the Connections tab shows it,
  blurred until clicked, next to the OBS step that needs it, with Reset Key (the
  old key stops working at once). Your Twitch stream key never leaves the relay.
- **Approval list (optional):** with `access.enabled` the relay does not accept
  everyone who signs in. Admins and the owners of configured channels are always
  in. Anyone else can sign in (it only proves who they are), then sees **Access
  Needed**: they read the **Terms of Service & Privacy**, tick that they accept, and press
  **Request Access**. An admin approves or declines in the Admin tab (Access
  Requests); an approved person gets their own channel and relay key made for
  them, a declined or removed person has to wait 24 hours before asking again,
  and removing access stops their stream, signs them out and turns their channel
  off. When the terms change (`TermsVersion`), everyone accepts them again.
- **Roles:** the Twitch accounts listed in `twitch.admin_user_ids` get the Admin
  tab; everyone else sees only their own channel. An admin can pick **User View**
  in the account menu to see the page the way a streamer does (no Admin tab, no
  channel list; only the display changes, the API still treats them as an admin)
  and **Admin View** to go back. The Admin tab shows how busy the
  relay server is (CPU, memory, uptime), **usage** over 24 hours, 7 days, 30 days
  or all time (stream hours, sessions, data in and out, time on the fallback, a
  bar per day, and the same per streamer), every channel with a **Stop Stream**
  button (for a streamer who cannot reach the dashboard and needs help), every
  user (sign out, disconnect Twitch), the most recent finished sessions with why
  they ended, and the relay's recent **logs** (filter by level, channel and text;
  anything that looks like a credential is hidden). The API refuses all of this to
  everyone else. The operator token (a
  credential for scripts, the panic-stop script and break-glass use) is not
  offered on the sign-in page when Twitch sign-in is configured.
- **API:** documented in [docs/openapi.json](docs/openapi.json); a test fails if
  the document and the real routes ever disagree.
- **Bad-internet handling (tested with a simulator, see docs/progress.md):** a
  slow or frozen input switches to the fallback and returns once it keeps up
  again, old video released in a burst is not replayed, and a stalled
  connection to Twitch cannot make the relay fall permanently behind or grow
  without bound.
- **Destination resilience:** if the destination drops, the relay reconnects
  with backoff.
- **Development lock:** server-side. Only local test sinks are reachable by
  default, and remote publishing is impossible from tests or CI.
- **Control API:** start, stop, manual fallback, fallback preparation and
  status, behind bearer tokens (operator token, Twitch session, dock link).
- **Enhanced Broadcasting config proxy:** OBS's config request is answered
  by the relay. It swaps in the Twitch key on the server side and forces the
  bandwidth-test flag in private-test mode. Tested locally with the real OBS
  code path.

## Not implemented yet

- Checking the no-launch-option OBS setup (below) against a real OBS and a real
  broadcast: built and tested with fakes, not yet with a real OBS or Twitch
- Running on a real server: prepared and linted (see Deployment) but not yet
  tried, because there is no server yet

## Requirements

- Go is **not** required globally beyond any version ≥ 1.21. The scripts
  download the pinned toolchain (1.27.4) into `.local/go`. An existing Go
  install is used only to bootstrap it.
- POSIX shell for the `.sh` scripts (Git Bash on Windows), or PowerShell for
  the `.ps1` equivalents.
- `curl`, for `install-tools.sh` and the smoke test.
- Optional: Docker Desktop / Docker Engine with Compose v2, for container
  runs.
- Optional: FFmpeg with libx265, only to prepare black-screen, picture and video
  fallbacks (the container image includes it).

## Local setup, build and test

All commands run from the project root and keep everything under `.local/`.

```sh
./scripts/go.sh test ./...            # unit + integration tests (about 15 s)
./scripts/go.sh test -short ./...     # skip the slow production-timing test
./scripts/smoke-local.sh              # end-to-end with real binaries, loopback only
./scripts/soak-local.sh 10m           # relay under random "bad internet" for 10 minutes (loopback only)
./scripts/install-tools.sh            # pinned Gitleaks into .local/tools (checksum verified)
./scripts/privacy-scan.sh             # publication gate (fails closed)
./scripts/go.sh build -o .local/bin/ ./cmd/...
```

On Windows PowerShell, use `./scripts/go.ps1` in place of `./scripts/go.sh`.

## Running locally

1. Generate synthetic secrets into a directory **outside** the repository.
   The `.local/` directory inside the repo is also acceptable for synthetic
   values only.
   ```sh
   .local/bin/lsr-dev keygen -out <secrets>/ingest.key   # prints the SHA-256 for the config
   .local/bin/lsr-dev keygen -out <secrets>/admin.token
   echo synthetic-sink-key > <secrets>/output.key
   .local/bin/lsr-dev mkclip -out <secrets>/fallback.flv   # synthetic fallback clip (16 s)
   ```
2. Copy `examples/relay.example.json` next to the secrets, set
   `ingest_key_sha256` and the file paths, and keep `"mode": "local"`.
3. Run a fake Twitch ingest, then the relay:
   ```sh
   .local/bin/lsr-dev sink -listen 127.0.0.1:19350
   .local/bin/luuna-relay -config <secrets>/relay.json
   ```
4. Publish a synthetic stream, or point a **test** OBS profile at
   `rtmp://127.0.0.1:1935/app` with the ingest key:
   ```sh
   .local/bin/lsr-dev synth -url rtmp://127.0.0.1:1935/app -key-file <secrets>/ingest.key
   ```
5. Control the relay:
   ```sh
   TOKEN=$(cat <secrets>/admin.token)
   API=http://127.0.0.1:8080/api/v1/channels/dev
   curl -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{"confirmMode":"local"}' $API/output   # start
   curl -H "Authorization: Bearer $TOKEN" $API/status
   curl -H "Authorization: Bearer $TOKEN" -X DELETE $API/output                                                           # stop
   ```
   The dashboard is at `http://127.0.0.1:8080/` and the dock at `/dock`.
6. Optional: record the fallback clip from the running input (show your
   fallback scene in OBS first). Needs `data_dir` in the configuration. The
   dashboard has the same function in the Fallback card.
   ```sh
   curl -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{"seconds":16}' $API/fallback/recording
   curl -H "Authorization: Bearer $TOKEN" -X DELETE $API/fallback/recording   # cancel
   ```
   The clip is saved under `<data_dir>/clips/<channel>/fallback.flv` and is
   loaded at the next start in preference to `fallback_clip`.

### Local Docker run (prepared, not yet tested)

```sh
cp .env.example .env    # set LSR_SECRETS_DIR to a directory outside the repo
docker compose up --build
```

`examples/compose/relay.json` must get the real `ingest_key_sha256`. Ports
are published on `127.0.0.1` only.

## Preparing black-screen, image and video fallbacks

Needs `data_dir` in the configuration and **FFmpeg with libx265** on the relay
host (Debian/Ubuntu: `apt install ffmpeg`; set `ffmpeg_path` or `LSR_FFMPEG` if
it is not on the PATH). FFmpeg only runs while a clip is being prepared, never
while streaming, so the passthrough stays CPU-light.

1. Start OBS streaming to the relay once. The relay learns your encoder settings
   from it (about 2 s of stream) and saves them under
   `<data_dir>/clips/<channel>/`.
2. With no fallback configured, a black screen is prepared automatically about
   5 s later. Otherwise use the Fallback tab (or the API) to prepare a black
   screen, upload a picture or upload a video.
3. Clips are padded to the stream's bitrate: by default the input bitrate the
   relay measured, or set `fallback_pad_kbps` (0 turns padding off, up to
   12000).

Pictures are validated before decoding (PNG or JPEG, up to 20 MiB, 8192 pixels
per side and 40 megapixels), decoded and scaled in Go, and FFmpeg only ever gets
raw pixels the relay built, over a pipe, with a timeout. See
[docs/architecture.md](docs/architecture.md) for how the clip is built.

Videos are checked before they are accepted (the limits are one set of constants,
`internal/fallbackgen/video.go`): up to 100 MB, 60 seconds (a longer video is
refused, never cut short), a picture up to 4096 x 2304 and 120 frames per second,
H.264, HEVC, VP8, VP9, AV1, MPEG-4, MPEG-2 or ProRes in an MP4, MOV, WebM, MKV or
AVI file. The file is looked at by FFmpeg in a temporary private file with only
the local-file protocol and only those container formats allowed (playlists and
the like are never followed), the relay's own limits apply to the clip it makes
(a peak rate at the stream's rate, so a minute of video stays far below the size
limit), and nothing is offered before FFmpeg has decoded the finished pictures
and every one matched what the encoder wrote. The video is scaled to fit the
stream's picture with black bars (never cropped or stretched), converted to the
stream's colours and frame rate, and made a whole number of keyframe intervals
long (the last picture is held to fill the last one). The uploaded video's sound
is kept: it is converted to AAC-LC at the stream's sample rate and channel count
(so the player decodes it with the stream's own audio settings), cut or padded
with silence to the length of the picture loop, and faded over 30 ms at both ends
so the loop does not click where it starts over. Any AAC-LC audio from mono up to
5.1 at a usual sample rate (what OBS sends to Twitch) is made from the video's
sound. A video with no sound track gets silence like the other prepared clips; for
a stream whose audio cannot be made (HE-AAC for example) a video with sound is
refused at once with a clear message. The black screen and a picture are always
silent.

## Twitch sign-in (optional)

With a `twitch` section in the configuration, the control page offers "Sign in
with Twitch". The relay then keeps each owner's Twitch login (encrypted) and
fetches their stream key when streaming starts, so no key file is needed. See
`examples/relay.twitch.example.json` and "Twitch accounts" in
[docs/architecture.md](docs/architecture.md).

Signing in and connecting Twitch are two steps. The **Connect Twitch** button on
the sign-in page only proves who you are (it asks Twitch for nothing but your
identity). **Connect Twitch** on the Connections tab is where you let the relay
read your stream key when you start streaming. Signing out never disconnects Twitch, disconnecting
never signs you out, and a stream that is already running is not affected by
either.

What is stored: an encrypted Twitch refresh token per user, only once they have
connected. Never stored: the stream key. A user can remove their connection at
any time (Connections tab, Disconnect) or on Twitch under Settings >
Connections.

**Registering the Twitch application (one time, by the relay operator; this
is an external change on Twitch):**

1. Open the Twitch developer console (dev.twitch.tv/console) and register an
   application. The Twitch account needs two-factor authentication on.
2. *OAuth Redirect URL*: exactly the relay's callback, for example
   `https://relay.example.net/auth/twitch/callback`. The console shows
   "Redirect URIs must use HTTPS" for the empty field, but it accepted
   `http://localhost:18090/auth/twitch/callback` (verified), so local
   development needs no certificate: open the page as `http://localhost:18090/`
   (not 127.0.0.1; the login cookie is per host name). Any other address needs
   https (`control.tls_cert_file` / `tls_key_file`; `lsr-dev mkcert` makes a
   throwaway certificate for local https). The URL in the configuration must be
   identical to the registered one, including the port. Several URLs can be
   registered.
3. *Client Type*: **Confidential**.
4. Copy the *Client ID* into `twitch.client_id`. Create a *New Secret* and save
   it to a file outside the repository (`twitch.client_secret_file`).
5. Generate the encryption secret for saved logins:
   `lsr-dev keygen -out <outside-data-dir>/account-encryption.key`
   (`twitch.encryption_key_file`).
6. Optional: list admin accounts in `twitch.admin_user_ids` (numeric Twitch user
   ids). They can always sign in and get the Admin tab.
7. Set each channel's `twitch_user_id` (the owner's numeric Twitch user id) and
   `"stream_key_source": "twitch"` in its `output`.

Logging in and fetching a key never starts a broadcast: only the explicit Start
does, with the same locks as before.

## OBS usage

With OBS 32.2 or newer, everything is set in OBS's own settings window (no launch option,
nothing hidden). In Settings, Stream choose **Twitch** as the Service and press **Connect
Account**; set the Server to **Specify Custom Server...** and paste **your address** from the
Connections tab (the relay's address with your relay key as a path, blurred until clicked);
tick **Enable Enhanced Broadcasting**; in Settings, Output (Advanced, Streaming) tick
**Twitch VOD Track** and choose its audio track. OBS keeps negotiating with Twitch itself
every time you start, so Twitch decides on the day what it needs (server-side encoding or
every rendition), and the relay passes on what OBS sends, with the fallback behind it.

The first time OBS connects from a new address it is refused (OBS says it failed to
connect) and the address shows up in the Getting Started steps on the Connections tab as a
request, with how long ago it asked (the address itself is blurred until clicked). Approve
it, press Start Streaming again, and from then on that address works for 30 days of use
(each use renews it). The key sits in an address that OBS prints in its settings window
and in its log, where a screenshot or a shared log can show it, so a key alone is not
enough: an address nobody approved is refused. Two people in one home each have their own
channel, key and list, so they do not get in each other's way. `ingest.require_address_approval`
(default true) turns it off.

No scenes, sources, encoders or profiles need to change. Your existing
direct-to-Twitch setup remains the **rollback**: launch OBS normally.
Switching publisher during a live broadcast interrupts it.

## Private testing and account safety

- No public test broadcasts. Remote publishing is locked server-side.
- *Private test* mode (Twitch bandwidth test) must be enabled explicitly
  and always forces `bandwidthtest=true`.
- **Test Broadcast** (Advanced tab, on by default): on a relay set up for public
  broadcasts, Start sends a private Twitch test (nobody can watch it, followers
  are not notified) instead of going live. Turning it off is the only way to go
  live (the unlock below is still needed), asks you to confirm, and cannot be
  changed while a stream is running. A relay that only allows tests, or a local
  test channel, cannot turn it off.
- *Public* mode additionally requires the environment variable
  `LSR_PUBLIC_PUBLISH_UNLOCK` and an explicit `confirmMode` on start.
- Neither mode can be enabled from tests or CI.
- Whether Twitch's bandwidth-test flag keeps an Enhanced Broadcasting
  session private is **unverified**.

## Repository, CI and releases

GitHub workflows (`.github/workflows`, every action pinned to an exact commit,
read-only permissions unless a job needs more):

| Workflow | When | What |
|---|---|---|
| CI | every push to `main`, every pull request | gofmt, vet, staticcheck and the whole test suite with the race detector on Linux, the suite on Windows, the publication gate (privacy rules and Gitleaks), workflow lint, and a container build with a start-up and health smoke test |
| Security | push, pull request, weekly | `govulncheck`; CodeQL for public repositories (code scanning on a private repository needs a paid plan) |
| Image Scan | changes to the Dockerfile or deploy files, weekly | builds the container image and fails on known fixable HIGH or CRITICAL vulnerabilities (Trivy, a pinned and checksum-verified release); also checks the Dockerfiles for risky settings |
| Release | a `vX.Y.Z` tag | re-runs CI, builds Linux (amd64, arm64) and Windows binaries with checksums, publishes the GitHub release and the container image on ghcr.io; provenance attestations for public repositories |
| Deploy | manual, approved, disabled until enabled | copies the deployment files to the server and runs the rollback-safe deploy script |

Dependabot proposes updates to the pinned actions and base images weekly.
Nothing deploys by itself: a release only publishes artifacts.

## Deployment

The relay runs on a small VPS (CPU-light: it passes video through). The stack
in [deploy/](deploy/) is the relay plus Caddy, which obtains and renews the
HTTPS certificate for the dashboard; OBS connects over `rtmps` on port 1936
using the same certificate. The step-by-step guide, including the GitHub
environment, secrets and rollback, is [docs/deployment.md](docs/deployment.md).
No server has been bought or configured yet, and the project never buys
anything.

## Security and privacy

- **Secrets:**
  - Never commit secrets. Configuration holds only *paths* to secret files and,
    optionally, SHA-256 digests of relay keys.
  - Keep real secret files outside the repository, with restrictive
    permissions.
  - Twitch keys are read only when a session starts and are never logged.
- **Before every commit or push:**
  - run `./scripts/privacy-scan.sh --staged` on the exact staged snapshot;
  - review the full candidate tree, diff and metadata.
  - `./scripts/install-hooks.sh` makes git do the scans for you: before every
    commit (staged snapshot) and every push (whole tree and history), and it
    rejects commit messages that are not a single subject line.
  - The scan fails closed; never bypass it. CI runs the same gate on every push.
- **Private match patterns:** owner-specific patterns can be supplied at
  runtime via `LSR_PRIVATE_PATTERNS_FILE` (a file outside the repo). The
  scanner also automatically checks for the local OS account and host
  names, without printing them.

## Known limitations

- Tested locally with real OBS (NVENC) output and in private Twitch bandwidth
  tests. Not yet run on a real server, and never for a public broadcast.
- Twitch behaviour is unverified on these points (private tests cannot show
  them): the server-side transcoding mode, viewer playback, VOD tracks and sync,
  and long-running behaviour.
- Fallback clips must match the live encoder configuration exactly. The relay
  records them through OBS or generates them from the encoder settings it
  learned (black screen, a picture or an uploaded video; the video keeps its sound, and preparing it takes minutes).
- A single VPS is a single point of failure. Input-outage protection is not
  infrastructure redundancy.
- The race detector has not been run on Windows (it needs cgo); it is
  planned for CI.

## External files, system changes and cleanup

**Current external changes:** one unintended rewrite of an installed OBS
profile file, verified unchanged in content as far as was recorded. See the
table below and [docs/progress.md](docs/progress.md). Everything else stays
inside the workspace.

### Inside the workspace

`.local/` is ignored and can be deleted; it is about 0.6 GB after a full
build.

| Path | Purpose | Created by |
|---|---|---|
| `<workspace>/.local/go/` | Go 1.27.4 toolchain, module cache, build cache, temp | `scripts/go.sh` / `go.ps1` |
| `<workspace>/.local/tools/gitleaks/` | Pinned Gitleaks binary | `scripts/install-tools.sh` |
| `<workspace>/.local/bin/` | Built binaries | build commands |
| `<workspace>/.local/smoke/` | Smoke-test config, synthetic secrets, logs | `scripts/smoke-local.sh` |
| `<workspace>/.local/tlscheck/` | Throwaway self-signed certificate and config for the local https check | `.local/scratch/tls_check.sh` (not published) |
| `<workspace>/.local/ui-demo/` | Control-page demo: config, synthetic secrets (including a fake Twitch client secret and account-encryption key), logs, the clip recorded from OBS (`data/clips/`), synthetic saved logins, sessions and dock links (`data/accounts/`, `data/sessions.json`, `data/dock-tokens.json`) | `scripts/ui-demo.sh` (recreated on each run) |
| `<workspace>/.local/obs/portable/` | Portable OBS 33.0.3 (official release, SHA-256 verified) with its own config, logs and throwaway "LSRTest" profile (`portable_mode.txt`) | manual download (approved); `scripts/obs-capture.ps1` |
| `<workspace>/.local/obs/media/` | Synthetic test media (test patterns, tones) | `scripts/obs-capture.ps1` |
| `<workspace>/.local/captures/`, `<workspace>/.local/splice/` | Captured synthetic streams and relay outputs | capture / splice test scripts |
| `<workspace>/.local/scratch/` | Local analysis helpers (read OBS logs/profile settings; never copied into the repo) | development |

### Outside the workspace

| Item | Status | Notes |
|---|---|---|
| Pre-existing Go installation | Pre-existing, unchanged | Used only to bootstrap the pinned toolchain; global Go env/telemetry settings not modified |
| OS temp directory | Transient | Used once for a scanner self-check, deleted immediately |
| `%USERPROFILE%/Desktop/PANIC-STOP-RELAY.cmd` | **Created** (owner approved) | One-click wrapper that runs `scripts/panic-stop.ps1` by absolute path (the path lives only in that file, never in the repository). Remove: delete the file |
| Owner's stream-key file for Inspector tests | **Pre-existing, owner-created, outside the workspace** | Holds a real secret in plain text. The scripts only read it; delete it after testing |
| GPU / desktop | Transient | Capture runs open a portable OBS window for about 30 s and use NVENC; closed gracefully afterwards |
| Docker images, containers, networks, volumes | None created yet | Future Compose runs create project-scoped resources named `luuna-stream-relay*`, `luuna-relay:dev` and `luuna-relay-devtools:dev`, plus Docker Desktop's own build cache, which is shared and not removed by our scripts |
| Installed OBS configuration (`%APPDATA%/obs-studio/`) | **Read** (logs, selected profile settings; never the stream-key file). **One file rewritten unintentionally**: the active profile's `basic.ini`, during the first portable-OBS test run (2026-11-24) | All previously recorded settings and the Twitch token state verified unchanged; no test values present; cause undetermined. Guard added: `scripts/obs-capture.ps1` fingerprints the folder before/after each run. Nothing to remove. A future browser dock would add one entry in OBS's user config, removable from OBS's Docks menu |
| Environment variables, registry, PATH, services, firewall, WSL | None | |

### Cleanup

```sh
./scripts/cleanup.sh --level all            # dry run: shows what would be removed
./scripts/cleanup.sh --level all --apply    # asks you to type the project name
```

(PowerShell: `scripts/cleanup.ps1 -Level all [-Apply]`.)

Levels:

- `stop`: stop Compose services.
- `build`: also remove build output and the Go toolchain/caches.
- `runtime`: also remove local runtime state.
- `all`: also remove all of `.local/`, plus this project's Docker volumes
  and images.

The script never deletes source files, other Docker projects, shared caches
or OBS configuration, and never runs `docker prune`.

**Verification afterwards:**
- `.local/` no longer exists.
- `docker compose -p luuna-stream-relay ps -a` and
  `docker volume ls --filter name=luuna-stream-relay` list nothing.

Deleting the project folder does **not** remove Docker Desktop/WSL state;
use the cleanup script first.

## Documentation

- [Feasibility report](docs/feasibility.md)
- [Architecture](docs/architecture.md)
- [Testing](docs/testing.md)
- [Deployment guide](docs/deployment.md)
- [API reference (OpenAPI)](docs/openapi.json)
- [Plan: what exists, what is next](docs/plan.md)
- [Progress report](docs/progress.md)
- [Security policy](SECURITY.md)

## License

Source-available, **not** open source. The draft terms allow free personal
use, including your own monetized streams, and modification and sharing.
They prohibit selling the relay, paid access, or running it as a paid service
without written permission. The terms are **a draft pending owner approval;
until then all rights are reserved.** See [License](LICENSE) and
[third-party notices](THIRD_PARTY_NOTICES.md).
