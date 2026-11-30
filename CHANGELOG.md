# Changelog

All notable changes to Luuna Stream Relay are listed here, newest first. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

The repository history was squashed, so the 0.1.0 entry is grouped by feature instead of by
change, and 0.2.1 and 0.2.2 are described as separate steps of the dock chart work even though
they share commits with 0.2.0 and 0.2.3.

## [Unreleased]

### Added

- The README links a clip from a real stream: the internet cable is unplugged, the fallback video
  plays for the viewers, and the live stream returns.
- A demo of the dashboard and the OBS dock that runs in the browser on made-up data, linked at the
  top of the README. Start a stream, cut OBS and watch the fallback take over. It lives on its own
  `pages` branch and does not connect to OBS, a server or Twitch.

### Updated

- The diagrams in the README and the docs are now short, transparent images instead of Mermaid
  blocks, grouped by where each part runs (your PC, your server, Twitch). Each has a light and a
  dark version, so they look right everywhere, including the GitHub mobile app. Their Mermaid
  sources are kept next to them.
- Releases start as drafts. The Publish Release workflow builds the binaries and creates a draft
  release with notes taken from this changelog. Nothing is public until you publish the draft, and
  publishing it starts the build and push of the container image. Entries use the sections Added,
  Updated, Fixed and Removed, in that order.

### Fixed

- The privacy scan in the commit and push checks now scans the git worktree you commit or push
  from. Before, it always scanned the main checkout, so work done in a separate worktree was not
  checked. The push check also reads every file version the pushed commits bring in, so something
  added in one commit and removed in the next is still caught.

## [0.2.14] - 2026-11-28

### Updated

- The licence is now the GNU Affero General Public License, version 3, replacing the draft
  community licence. Anyone can use, change and share the relay without warranty, and anyone who
  sells it, hosts it for others or shares a modified version must offer the source under the
  same licence. The image carries a matching licence label.

### Fixed

- The OBS dock follows changes made on the dashboard (such as turning Test Broadcast on or off)
  within a few seconds. Before, it kept the mode it loaded with until OBS was restarted.
- The mode label on the dashboard and the dock now appears only for a Test Broadcast or a local test. A normal live broadcast shows no label, so it cannot be mistaken for the stream already running.

## [0.2.13] - 2026-11-27

### Changed

- The Windows tests run for every push again.
- A push or pull request that changes only Markdown files skips the tests, the image build and
  the security scan. The privacy scan and the workflow lint still run, and anything else counts
  as code.

## [0.2.12] - 2026-11-27

### Fixed

- The commit format check no longer fails after a force push. When the commit it compares
  against no longer exists, it checks only the newest commit.

## [0.2.11] - 2026-11-27

### Fixed

- The changelog entry for 0.2.10 contained the same word and failed the privacy scan on GitHub
  again. It is reworded.

## [0.2.10] - 2026-11-27

### Fixed

- The privacy scan failed on GitHub because the cache key in the CI workflow used a word that is
  also the name of the account GitHub's machines run under. The key now names the platform
  directly.

## [0.2.9] - 2026-11-27

### Fixed

- A test of the Twitch token refresh failed now and then on GitHub. The fake Twitch used in the
  tests ended every authorization of a user when one sign-in token was revoked, so a late
  revoke could cancel the Twitch connection. It now ends only the authorization the token
  belongs to, and a test covers signing in again while connected.

## [0.2.8] - 2026-11-27

### Changed

- CI keeps the Go build cache and downloaded modules between runs on Linux.
- The Windows tests no longer run for a plain push to `main`. They run for pull requests,
  releases, a weekly run and manual runs.

## [0.2.7] - 2026-11-27

### Fixed

- A padding test left files behind on Windows because the fallback was still being prepared when
  the test ended. The test now waits for it, and the measuring times can be set per channel in
  the tests.

## [0.2.6] - 2026-11-27

### Changed

- The Release workflow is now Publish Release. A release can be made on GitHub's release page
  (it makes the tag and the workflow adds the binaries and the image), by running the workflow
  by hand with a version, or by pushing a tag.
- The workflow refuses a version that does not match the one in the code, and builds carry the
  version without the leading v.

## [0.2.5] - 2026-11-27

### Fixed

- A prepared fallback is no longer prepared again each time OBS connects. The padding bitrate
  came from a single one-second reading, which swings widely, so a kept video or black screen
  often no longer matched. It is now the average over 10 seconds, taken 3 seconds after the
  input starts, rounded to 100 kbps, and a kept clip is reused while its padding is within
  300 kbps.

## [0.2.4] - 2026-11-27

### Added

- The relay writes a diagnostic log line for each channel when the input ends, when the
  output stops, and every 5 seconds while OBS is sending.
- Each line shows the buffer state: how many frames are waiting, how long the oldest and newest
  have waited, the current delay, the schedule drift, and whether the input is stalled,
  lagging or losing frames.
- The line also records whether OBS ended the stream on purpose, so a stop can be told apart
  from a lost connection.

## [0.2.3] - 2026-11-27

### Changed

- With Finish Fallback Video on, the last picture of the video stays on screen while the
  relay waits for the right moment to switch back to OBS, instead of the video starting over
  for a second. After 6 seconds without a switch point the video plays again.

### Fixed

- A data race in the preview that made the race detector fail in the automated tests.

## [0.2.2] - 2026-11-27

### Changed

- The two numbers under the dock chart are smoothed over a few seconds and updated once a
  second. The chart keeps its faster smoothing.

## [0.2.1] - 2026-11-27

### Changed

- The dock bitrate line slides continuously instead of stepping, and its scale eases instead
  of jumping.
- The live bitrate is averaged over two seconds (one keyframe interval) so the wave caused
  by keyframes is gone.

### Fixed

- The dock chart had a wider margin on the right than on the left.

## [0.2.0] - 2026-11-27

### Added

- The dock bitrate chart refreshes about five times a second. A small, uncached endpoint
  (`GET /channels/{id}/rates`) serves the numbers.

### Fixed

- A 60 fps stream was shown as 59.4 fps. The frame rate readout is now exact (60.0 fps), and
  the output frame duration is exact as well.

## [0.1.0] - 2026-11-25

First version. It covers all work from the first commit up to the start of 0.2.0.

### Added

Relay and fallback

- RTMP and RTMPS ingest with a relay key per channel. One OBS connection per channel at a time.
- Passthrough of Enhanced RTMP output (HEVC video, live and VOD audio tracks) without
  decoding or re-encoding.
- A separate outgoing Twitch session that is started and stopped only from the dashboard or
  API. OBS connecting never starts a broadcast and OBS stopping never ends one.
- Automatic switch to a fallback clip when OBS stalls, falls behind or loses too many frames,
  and automatic return, all inside one Twitch session with continuous timestamps.
- Silent AAC frames fill audio gaps at every switch.
- Fallback choices: Black Screen (default, prepared automatically), Image, Video and a
  recording made inside the relay. Prepared clips are kept, so switching is instant.
- Video upload with limits: 100 MB, 60 seconds, 4096 x 2304, 120 fps. The video sound is
  converted to the stream's audio format.
- Frame Loss setting (default 60 percent) with a gap before returning, so a choppy
  connection does not flip between live and fallback.
- Max Fallback Time (5 to 30 minutes, default 10) and an Add Time button.
- Minimum Fallback Time (Default or 5 to 60 minutes) and Finish Fallback Video.
- Buffer setting (0 to 10 seconds, default 2) and a 20 Mbps cap on what OBS may send.
- Start With OBS setting, and pressing Stop Streaming in OBS ends the broadcast once the
  buffer has drained.

Dashboard and OBS dock

- Dashboard with Fallback, Connections, Advanced and Admin tabs, a signal path, a zoomable
  bitrate chart, events, tooltips and confirmations for Start and Stop.
- A small OBS dock page that signs in with its own limited link.
- Video preview window (480p, up to a minute, with sound) of the input, the output or the
  fallback.
- Test Broadcast (on by default) sends a private Twitch bandwidth test instead of going live.
- Admin tab with usage per streamer and per day, recent and current sessions, logs, and
  Stop Stream.
- Relay key and dock link shown on the Connections tab, each with a reset.
- Sign in with Twitch, separate from Connect Twitch, which links the stream key permission.
  The relay stores an encrypted refresh token, never the stream key.
- Roles: streamers see their own channels, admins see everything, and admins can switch to
  a User View.
- Colour-independent status marks (circle, diamond, square).

OBS setup

- OBS connects through the Twitch service with Specify Custom Server and a Config Override.
  Everything is set in OBS's own settings.
- New OBS addresses must be approved on the Connections tab before they can send.

Operations

- Container image with FFmpeg and x265, running as a non-root user with a health check, and
  a compose stack with Caddy for automatic HTTPS.
- `remote-deploy.sh` with automatic rollback and `server-setup.sh` for a new server.
- Trusted proxy setting, certificate reload for RTMPS and the control page.
- Documented JSON API (`docs/openapi.json`) with tests that keep it in sync.
- GitHub workflows for build, tests, security scans, releases and deploys, with every action
  pinned. Local git hooks check commit messages and scan for private data.

### Changed

- Delete removes only the fallback in use. Saved pictures and videos stay until deleted.
- Names are Title Case and single sentences have no trailing period.
- The Caddy image runs as a non-root user.
- The pre-push hook scans only the pushed history.
- The commit format scripts run through `sh`.

### Fixed

- The relay once returned to OBS with seconds of old video queued behind the splice, which
  made every frame late. The return check now waits for a burst to finish.
- Changing the buffer, Max Fallback Time or Frame Loss slider saved the old value.
- Uploads over a slow link hit the server's write timeout.
- Large video uploads were refused by the proxy, which had a limit meant for pictures.
- The preview stayed on Loading Preview in browsers because the audio header was incomplete.
- A single OBS audio track reached Twitch. The relay now asks for both a live and a VOD track.
- The account list always showed "connected" as false.
- The bitrate chart no longer shifts lines that are already drawn.
- Values hidden on the pages (relay key, addresses, dock link) are better protected from
  being read by accident.
