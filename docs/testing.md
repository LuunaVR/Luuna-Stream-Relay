# Testing

The tests are local. None of them contacts Twitch or any other external service. Remote publishing is impossible
inside test binaries and when the `CI` variable is set: the publishing lock treats both as automated runs and
refuses private tests and public broadcasts.

## Commands

| Purpose | Command |
|---|---|
| All tests | `./scripts/go.sh test ./...` |
| Skip the test that runs at production timings | `./scripts/go.sh test -short ./...` |
| One package | `./scripts/go.sh test ./internal/relay/` |
| Bad-network scenarios | `./scripts/go.sh test ./internal/e2e/` |
| Fuzz a parser | `./scripts/go.sh test -run '^$' -fuzz '^FuzzChunkReader$' -fuzztime 60s ./internal/rtmp` |
| End-to-end script on loopback | `./scripts/smoke-local.sh` |
| Soak run | `./scripts/soak-local.sh 10m` |
| Privacy and secret gate | `./scripts/install-tools.sh` once, then `./scripts/privacy-scan.sh` |

On Windows PowerShell, use `./scripts/go.ps1` in place of `./scripts/go.sh`. The race detector (`-race`) needs cgo and a
C toolchain. CI runs it on Linux; locally it is optional.

Tests that need FFmpeg with libx265, or an encoder for the preview, skip themselves with a message when it is
missing. The real NVENC capture some of them use is committed as `testdata/obs-nvenc-8s.flv` (see
`testdata/README.md`), so they also run in CI.

## What the Tests Cover

### Relay Engine

`internal/relay`, `internal/rtmp`, `internal/media`, `internal/amf0` and `internal/ingest`.

- Passthrough: every forwarded frame is byte-identical to what was sent, including streams with B-frames.
- An encoder connecting never starts the broadcast unless Start With OBS is on, and stopping is idempotent. After a
  stop, an encoder that reconnects does not restart the broadcast.
- Failover and return in one outgoing session: an encoder crash, a stall without a disconnect, and a lost
  connection all switch to the fallback and come back. Jitter below the stall threshold is absorbed.
- An incompatible reconnect (a different encoder configuration) stays on the fallback.
- Start preconditions, a second simultaneous publisher being rejected, and the outgoing connection reconnecting
  after the destination drops.
- Frame-loss handling with its anti-flapping behaviour, the outage limit with Add Time, the minimum fallback time
  and Finish Fallback Video, the buffer setting, the input bitrate limit, and the bitrate and frame-rate readouts.
- Audio alignment across switches, silent filler frames, and the preview.
- Fallback recording from the live input, and the sessions reported to the usage records.
- Ingest authentication, rtmps, key-in-the-address handling and address approval.

### Publishing Lock

`internal/publish` and the relay tests check that private tests always carry the test flag, that public mode needs
both the configuration and the environment unlock, that the channel mode with Test Broadcast on gives a private test,
and that the lock is disabled inside test binaries.

### Synthetic Streams and the Fake Ingest

`internal/synth` produces streams with OBS's Enhanced Broadcasting layout: HEVC on track 0, an AAC live mix on audio
track 0 and a VOD mix on track 1, aligned keyframes and optional B-frames. Each frame carries a tag naming its source
and index. The payloads are structurally valid but are not decodable pictures.

`internal/fakesink` stands in for Twitch's ingest and flags violations: more than one session, a changed decoder
configuration, tracks added after media starts, timestamps that go backwards on a track, no keyframe first on a video
track, and a sequence end in the middle of a session.

### Bad-Network Rig

`internal/e2e` runs the real ingest server and channel engine behind `internal/netsim`, with a synthetic encoder in
front and the fake ingest behind. The scenarios are small jitter, short freezes, a freeze followed by a burst, a slow
link, moderate and heavy frame loss, a loss rate bouncing around the limit, and a destination that stalls for a short
and for a long time. Each one checks the switch to the fallback, the return, the delay staying within budget, and no
protocol violations.

### Fallback Generation

`internal/fallbackgen`, `internal/clipgen` and `internal/relay` (needs FFmpeg with libx265).

- Black-screen, picture and video clips built from a real NVENC capture's parameter sets: the loader accepts them,
  the decoder configuration is byte-identical, every frame decodes to the expected pixels, and the audio decodes.
- The CABAC encoder against an independent decoder, and x265 settings derived from the reference stream.
- Upload validation for pictures and videos, the sound conversion for uploaded videos, and the size budget.
- A failover onto a generated clip against the fake ingest, with the whole outgoing stream decoded by FFmpeg.
- The channel learning the stream and preparing a black screen by itself, never replacing an existing fallback,
  keeping the previous clip after a failed preparation, and restoring the clip after a restart.

### Control API and Dashboard

`internal/control`, plus `internal/ebconfig`, `internal/addrapprove`, `internal/access`, `internal/usage`,
`internal/relaykeys` and `internal/logbuf`.

- Problem documents for every error path, request IDs, strict JSON, camelCase status fields, rate limiting of failed
  sign-ins per client address (and trusted proxies for the forwarded address), scopes and ownership.
- Dock links: what they can and cannot do, one link per channel, the stored copy being encrypted.
- Admin views, metrics, sessions and logs, and the approval list for people and for OBS addresses.
- Test Broadcast being on by default and only changeable where the channel mode is `public`.
- Page security headers, ETags, and a check that the page scripts never write HTML.
- OpenAPI conformance (`openapi_test.go`): the tests fail when `docs/openapi.json` and the real routes disagree in
  either direction, when a route documented as secured answers without a credential, or when a documented scope is
  wrong.

There are no browser or Node tests; the dashboard is tested through its API and its served assets.

### Twitch Sign-In

`internal/twitchauth` and `internal/control` use `internal/faketwitch`, a local stand-in with synthetic accounts.
They cover the whole browser flow, refusal without the state cookie, state replay, accounts outside the allow list,
single-use login codes, token refresh and rotation (including 20 parallel requests causing one refresh), revoked
connections, disconnecting, encryption of the saved login, sessions that survive a restart and keep only hashes,
unsafe configuration, and that no secret appears in an error, a file or a log.

### Configuration, Certificates and Privacy

- `internal/config` loads every example configuration and the production template with placeholders filled in, so
  they cannot drift from what the relay accepts, and checks that the production template stays locked to private
  tests.
- `internal/certreload` checks lazy loading, picking up a renewed certificate, a broken renewal keeping the old one,
  and an rtmps server answering only a client that asks for the right name. `TestIngestOverRTMPS` makes a real rtmps
  publish and checks that plain RTMP and an untrusting client are refused.
- `internal/privacy` tests the publication gate's rules.

### Fuzzing

Five fuzz targets run their seed corpus as part of `go test`: `FuzzChunkReader` (`internal/rtmp`), `FuzzParse`,
`FuzzParseHEVCSPSPPS` and `FuzzParseHEVCConfig` (`internal/media`) and `FuzzDecode` (`internal/amf0`). Run one for
longer with the command in the table above.

## Scripts

**`scripts/smoke-local.sh`** builds the binaries and runs the relay, a fake ingest and a synthetic encoder as separate
processes on loopback under `.local/smoke`. It checks that the connecting encoder does not start output, that the
start route rejects a wrong token, that an encoder loss switches to the fallback and a reconnect returns, that stop
works, and that the fake ingest saw exactly one session without violations. It prints `SMOKE PASS` on success.

**`scripts/soak-local.sh [duration]`** runs the relay as its own process, fed a production-rate stream through a
simulated bad network, with random trouble for the whole run (default 10 minutes). It prints heap, goroutines, CPU,
queue sizes, fallback and flush counts, and the fake ingest's violation count, and writes `.local/soak/soak.csv`.
`SOAK_CALM=1` runs without trouble and `SOAK_SEED=<n>` changes the schedule.

## Real-Encoder Rigs

These need Windows and a portable OBS in `.local/obs/portable`. They use the portable copy only, never the installed
OBS or its configuration.

1. `scripts/obs-capture.ps1 [-Variant live|fallback|black] -Seconds N -Name X` records a synthetic scene (a test pattern
   with a white flash each second, tones and beeps on both audio tracks, no desktop or microphone audio) with the
   encoder settings in `examples/obs/twitch-eb-1440p60-hevc.json`. It fingerprints the installed OBS configuration
   before and after. Pass `-Ffmpeg <path>` if PowerShell cannot find FFmpeg.
2. `scripts/real-splice-test.sh` replays a live capture into the relay, crashes the encoder, lets the recorded
   fallback play, reconnects, and records the relay's output. `lsr-dev inspect` and `lsr-dev extract` summarise
   the result, and FFmpeg can decode it to check tones, beep and flash sync and audio timestamp continuity.
3. `scripts/inspector-test.sh` runs a private Twitch bandwidth test through the relay and watches it in Twitch's
   Inspector. With `LSR_REHEARSAL=yes` it runs the same code path against local fakes and fails unless the test flag
   is seen on both the configuration request and the publish connection. A real run needs
   `LSR_CONFIRM_PRIVATE_TEST=yes` and `LSR_TWITCH_KEY_FILE=<file outside the repository>`, refuses to run in CI, and
   sends black video with silent audio. `LSR_STAGE=short|full` and `LSR_FALLBACK=file|generated` choose how much it
   exercises. `scripts/panic-stop.ps1` ends the outgoing session and kills only this project's processes.
4. `scripts/ui-demo.sh` is for looking at the dashboard, not for assertions. See
   [local-development.md](local-development.md).

## Checks That Run Only in CI

| Check | Where |
|---|---|
| gofmt, `go vet` and staticcheck | CI, Test Linux |
| `go test -race` | CI, Test Linux |
| `go test` on Windows | CI, Test Windows |
| Privacy scan and Gitleaks | CI, Privacy Scan |
| Workflow lint (actionlint with shellcheck) | CI, Lint Workflows |
| Container build, content check and a start-up and health smoke test | CI, Docker Image |
| `govulncheck` and CodeQL | Security workflow |
| Trivy scan of the Dockerfiles and the image | Image Scan workflow |
| Commit message format | Commit format workflow |

See [workflows.md](workflows.md) for the details. Locally, `./scripts/install-tools.sh` installs actionlint and
shellcheck under `.local/tools`, and
`PATH="$PWD/.local/tools/shellcheck:$PATH" .local/tools/actionlint/actionlint .github/workflows/*.yml` lints the
workflows. Without shellcheck on the path, actionlint skips the shell scripts inside the workflows.

## Limits

Local tests use synthetic and recorded streams against a fake Twitch. They cannot show how Twitch's real ingest and
transcoder treat a spliced stream, behaviour on a long unattended broadcast, or the production deployment on a real
server; the container build is checked in CI and the deployment itself is not tested by any script here.
