# Testing

All tests are local. None contact Twitch or any external service, and the
development lock makes remote publishing impossible inside test binaries.

## Commands

| Purpose | Command |
|---|---|
| Unit + integration tests | `./scripts/go.sh test ./...` |
| Skip slow production-timing tests | `./scripts/go.sh test -short ./...` |
| Fuzz a parser | `./scripts/go.sh test -run '^$' -fuzz '^FuzzChunkReader$' -fuzztime 60s ./internal/rtmp` (also `FuzzParse` in `internal/media`, `FuzzDecode` in `internal/amf0`) |
| End-to-end smoke test (real binaries, loopback only) | `./scripts/smoke-local.sh` |
| Privacy / secret gate | `./scripts/install-tools.sh` once, then `./scripts/privacy-scan.sh` |

On Windows, use Git Bash for the `.sh` scripts, or `scripts/go.ps1` for Go
commands. The race detector (`-race`) needs cgo and a C toolchain. It runs in
CI on Linux and is not run locally on Windows.

## What the synthetic tests prove

The synthetic generator (`internal/synth`) reproduces OBS's Enhanced
Broadcasting wire layout:

- HEVC track 0 with an extended header;
- AAC live mix on track 0;
- AAC VOD mix as ExAudio track 1;
- aligned IDRs, optional B-frames;
- a tag in every frame identifying its source and index.

Payloads are structurally valid but **not decodable**.

The fake sink (`internal/fakesink`) enforces these session invariants:

- one session;
- no decoder-configuration change;
- no added tracks after media starts;
- monotonic timestamps per track;
- a keyframe first on every video track;
- no sequence end mid-session.

Integration tests in `internal/relay` check:

- input connection alone never starts output;
- passthrough is byte-identical (every forwarded frame matches the sent
  bytes);
- OBS crash → fallback → reconnect with timestamps reset → return, in one
  session with no presentation gap above 2 frames;
- stall without disconnect → fallback → return;
- jitter below the stall threshold is absorbed (no fallback);
- incompatible reconnect (different encoder configuration) stays on
  fallback;
- stop is idempotent, and reconnecting after stop does not restart output;
- start preconditions: input, compatible fallback, development lock;
- a second simultaneous publisher is rejected;
- B-frame streams across splices;
- the destination drops, then reconnects automatically;
- the return still happens at production timings (2 s GOP, 2 s delay).

## Real-encoder tests (local, no Twitch)

1. `scripts/obs-capture.ps1 [-Variant live|fallback] -Seconds N -Name X`
   (PowerShell).
   - Uses the portable OBS in `.local/obs/portable` with a throwaway profile:
     your video/audio format settings and Twitch's exact encoder config from
     `examples/obs/twitch-eb-1440p60-hevc.json`.
   - Content is synthetic: a test pattern with a white flash each second, a
     live tone plus a 1 kHz beep, and a VOD tone plus a beep. There is no
     desktop or mic audio.
   - OBS streams to a local recorder, and the installed OBS configuration is
     fingerprinted before and after.
   - If PowerShell cannot find FFmpeg, pass `-Ffmpeg <path>`.
2. `scripts/real-splice-test.sh`.
   - Replays the live capture into the relay, crashes it at 10 s, and lets
     the OBS-recorded fallback play.
   - Reconnects at 18 s and records 32 s of relay output.
3. `lsr-dev inspect` / `lsr-dev extract` on the outputs.
   - Then decode with FFmpeg and check tones, beep/flash sync and audio
     timestamp continuity by timestamp.
   - That analysis is currently a local script; it is being formalized.

## CI and deployment files (no server needed)

- `PATH="$PWD/.local/tools/shellcheck:$PATH" .local/tools/actionlint/actionlint .github/workflows/*.yml`
  lints the workflows (both tools are installed, checksum-pinned, by
  `scripts/install-tools.sh`; CI runs it too). Keep `shellcheck` on the path:
  without it actionlint skips the shell scripts inside the workflows, which is
  how two warnings reached CI before a local run saw them.
- `staticcheck` runs in CI (settings in `staticcheck.conf`). Locally:
  `LOCALAPPDATA="$PWD/.local/go/localappdata" ./scripts/go.sh run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...`
  (the cache variable only keeps its cache inside the project on Windows).
- The Image Scan workflow builds the container image and scans it with Trivy;
  it needs Docker, so the image part only runs in CI (or wherever Docker runs).
  `trivy config .` checks the Dockerfiles without Docker.
- `./scripts/install-hooks.sh` turns on the git hooks in `.githooks`: privacy
  scan before every commit and push, one-line commit messages.
- Config tests load every example configuration and the production template
  (`deploy/relay.example.json`) with placeholders filled in, so they cannot drift
  from what the relay accepts; the production template is also checked to stay
  locked to private tests with TLS and a trusted proxy configured.
- `internal/certreload` (lazy load, renewal pickup, broken renewal keeps the old
  certificate), `TestIngestOverRTMPS` (a real rtmps publish; plain RTMP and an
  untrusting client are refused) and the trusted-proxy tests (a stranger cannot
  forge `X-Forwarded-For`; users behind the proxy are limited separately).
- Not testable here: the container build and the deploy script on a real server
  (Docker is not running on the development PC). CI builds the image and smoke
  tests it on every push; the first real deploy is the remaining check.

## Dashboard, dock and API (local, no Twitch)

- Unit tests: `./scripts/go.sh test ./internal/control/ ./internal/relay/ ./internal/media/`.
  They cover: problem documents for every error path (including unknown routes
  and wrong methods), request IDs, strict JSON (content type, unknown fields,
  trailing data, size), camelCase everywhere in the status, failed-sign-in rate
  limiting (per address; successes never use the budget), scopes and ownership,
  the dock link (what it can and cannot do, the same link shown again, a reset
  stopping the old one, exactly one per channel, only an encrypted copy on disk
  and unreadable with another key, removal on disconnect), health
  and readiness, page security headers and ETags, and that page scripts never
  write HTML.
- **OpenAPI conformance** (`openapi_test.go`): fails if `docs/openapi.json` and the
  real routes disagree in either direction, if a route documented as secured
  answers without a credential, or if a documented scope is wrong (checked with
  a real dock token). Checked by breaking it on purpose: dropping an operation
  and changing a scope both failed the tests.
- Real Twitch (contacts Twitch, optional): `LSR_DEMO_REAL_TWITCH=1` on the demo
  script uses the real Twitch sign-in, "connect Twitch" and ingest so a Test
  Broadcast can be run from the dashboard. It needs your own client id and two
  files outside the repository (see the script's header). Going live stays locked.
- Look at it: `./scripts/ui-demo.sh` starts the relay, a fake destination, a fake
  Twitch login; with `LSR_DEMO_FAKE_OBS=1` also a stand-in OBS replaying a real
  capture in a loop (needs `.local/captures/eb-1440p60.flv` and `fallback-16s.flv`;
  without it nothing publishes, connect your own OBS), then open
  `http://127.0.0.1:18090/` (use 127.0.0.1, the address the fake login
  redirects to). The demo token is synthetic and printed as a path. Stop with
  Ctrl+C. The Connections tab shows the dock link for `/dock` (Create Link
  first); in OBS: View > Docks > Custom Browser Docks.
- Browser checks used so far (page content and layout measurements, no
  screenshots): tooltips on hover and keyboard focus, Escape/Cancel/confirm in
  the dialogs, start/fallback/stop, account menu, dock link creation and use,
  forbidden actions with a dock token, no horizontal overflow at 176 px
  (dock) and at 390/768/1280 px (dashboard).

## Fallback recording (local, no Twitch)

- Unit tests (`internal/relay/record_test.go`): a clip recorded from the live
  input fails over and returns without violations; a disconnect discards the
  recording; cancel keeps the previous clip; invalid lengths are refused; a
  clip that does not match the running stream is refused.
- API test: `TestFallbackRecordingAPI` in `internal/control`.
- Real-encoder run: `LSR_DEMO_FAKE_OBS=1 LSR_DEMO_CAPTURE=<real OBS capture> ./scripts/ui-demo.sh`,
  then press "Record fallback from OBS" in the control page (More). The saved
  clip is checked with `lsr-dev inspect` and an FFmpeg decode.
- Page checks: Playwright DOM only (no screenshots).

## Generated fallbacks (local, no Twitch)

Needs FFmpeg with libx265 (tests skip with a message otherwise). The real NVENC
capture they use is committed as `testdata/obs-nvenc-8s.flv` (see
`testdata/README.md`), so these tests also run in CI.

- `./scripts/go.sh test ./internal/fallbackgen/ ./internal/clipgen/ ./internal/relay/ ./internal/control/`
- Engine (`internal/fallbackgen`, 22 tests): SPS/PPS parser on the real NVENC
  parameter sets; CABAC encoder round trip against an independent decoder and
  the published range table; x265 settings derived from the reference with
  mismatch detection; black and picture clips end to end (loader accepts them,
  byte-identical hvcC, compatibility gate passes, every frame decodes to
  identical pixels, audio decodes, POC wrap-around, partial CTUs, other CTB
  sizes); a relay failover onto a generated clip with the fake Twitch sink
  (one session, zero violations, whole outgoing stream decoded by FFmpeg);
  upload validation; missing FFmpeg; size-budget behaviour.
- Relay state machine (fake generator, no FFmpeg): learns the stream and
  prepares black on its own, never replaces an existing fallback, failures keep
  the previous clip, one job at a time, reasons (disabled, FFmpeg missing,
  needs OBS, unsupported stream), restart restores the clip and the settings,
  new encoder settings prepare the clip again, padding policy. Checked by
  breaking it on purpose (removing the "existing fallback" guard and the
  "same settings" comparison made tests fail).
- Whole path with the real capture (`internal/clipgen`): the channel learns the
  stream from the capture, prepares a padded black screen by itself in about a
  second, saves it, starts a session on it, and after a restart prepares a
  picture with OBS disconnected.
- API: the black and picture endpoints (unavailable reasons, busy, upload
  validation: content type, size, not-a-picture, scope).
- Demo: `LSR_DEMO_NO_FALLBACK=1 ./scripts/ui-demo.sh` starts with no fallback and
  lets the relay prepare black from the stand-in OBS. Measured with the fake
  sink: padded black fallback 9.39 Mbps out, zero violations.

## Twitch login (local, no Twitch)

All tests use `internal/faketwitch`, a local stand-in with synthetic accounts
and keys (single-use codes, expiring access tokens, rotating refresh tokens,
stream key only for the right user and scope).

- `./scripts/go.sh test ./internal/twitchauth/ ./internal/control/ ./internal/config/`
- Covered: whole browser flow; refusal without the state cookie; state replay;
  accounts outside the allowlist (and the grant being revoked); cancel at
  Twitch; one-time login codes; refresh after expiry, rotation saved across a
  restart, early rejection retried once, 20 parallel requests causing exactly
  one refresh; revoked connection asks for reconnect; disconnect; encryption
  (wrong secret, file copied to another user, unsafe user ids); sessions
  (expiry, restart, only hashes on disk, per-user cap); unsafe configuration;
  no redirects followed; no secret in any error text, file or log; a user
  reaching only their own channel; admin token unaffected.
- The tests were checked by breaking the code on purpose (removing the cookie
  check, removing the per-user lock): both made tests fail.
- Look at it: `./scripts/ui-demo.sh` also starts the fake Twitch login. Open the
  page, press "Connect Twitch" (it signs in as the synthetic account
  1001, the channel's owner), start and stop, then More > Disconnect Twitch.
  `LSR_DEMO_LOGIN_AS=1003` shows the "not allowed" refusal.

## Bad-internet tests (local, no Twitch)

- `./scripts/go.sh test ./internal/e2e/` (about 30 s): the real relay and
  ingest server behind `internal/netsim`, with a synthetic OBS and a fake
  Twitch. Scenarios: jitter, short freezes, freeze then burst, slow link,
  Twitch-side stalls of 8 s and 14 s. Each checks the switch to the fallback,
  the return, delay back within budget, no stale video and no protocol
  violations.
- `./scripts/soak-local.sh [duration]` (default 10 minutes): the relay as its
  own process with random trouble; prints heap, goroutines, CPU, queue sizes,
  fallback and flush counts, and the fake Twitch's violation count. Writes
  `.local/soak/soak.csv`. Use `SOAK_CALM=1` for a baseline without trouble.
  For the 6-24 h run: `./scripts/soak-local.sh 6h`.

## Twitch Inspector test (private; owner approval required)

`LSR_FALLBACK=generated` (default `file`) runs the same test with no configured
fallback: the relay prepares its own black screen from the OBS stream and the
test starts the session only once it is installed. Rehearse first with
`LSR_REHEARSAL=yes LSR_FALLBACK=generated LSR_STAGE=full ./scripts/inspector-test.sh`
(local fakes; asserts the test flag on both connections and decodes the whole
outgoing video).

`scripts/inspector-test.sh` runs portable OBS, the relay (private-test mode)
and Twitch, or local fakes.

- **Rehearsal** (`LSR_REHEARSAL=yes`): same script and code path, local fake
  config service and ingest, synthetic key. It fails unless the
  bandwidth-test flag is seen on the configuration request and on the publish
  connection. Passed (stage `short`).
- **Real run:** needs `LSR_CONFIRM_PRIVATE_TEST=yes` and
  `LSR_TWITCH_KEY_FILE=<file outside the repo>`. It refuses in CI, refuses
  an in-repo key file, and checks that the key file looks like a plain
  stream key (never printing it).
- **Content:** black video and silent audio only (an empty OBS scene), and a
  black, silent fallback clip (`scripts/obs-capture.ps1 -Variant black`).
  Verified by decoding: brightest luma 16 (pure black), audio at the
  digital-silence floor. Patterns and tones come back only after the
  session is established to be a private test.
- **Stages** (`LSR_STAGE`): `short` is about 1.5 minutes (session about 30 s);
  `full` adds the OBS crash, the fallback and the return.
- **Abort at any time:** `scripts/panic-stop.ps1` (kills only this project's
  processes).

## What is NOT yet proven

- A/V sync shift after a switch is bounded by 10.7 ms (measured +9/-9 ms);
  perceptual impact is not measured beyond that comparison.
- Behaviour of Twitch's ingest/transcoder with the spliced stream.
- A soak longer than 10 minutes (6-24 h planned), network behaviour on Linux,
  extended-timestamp rollover after 4 h 40 min, and multi-user load.
- Anything about Twitch's real behaviour (see `docs/feasibility.md`).
