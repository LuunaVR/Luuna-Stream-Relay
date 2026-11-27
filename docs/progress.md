# Progress report

## 2026-11-25 (session 11): repository, CI and deployment preparation

### Owner requests

Inspector looked empty; get the GitHub side ready, make the first commit and push,
get the workflows done first, deploy to the VPS once there is one.

### Inspector finding

For the third private test Inspector showed one event, "Stream Up", stable for
2.2 min (matching the relay's own 2 min 18 s session: no stream-down, no
reconnect across two OBS cuts), but an empty graph and "Broadcast Type N/A":
Inspector does not draw ingest graphs for bandwidth-test sessions. The red "bitrate
too high" note is Twitch's generic guidance and appeared in the earlier tests too.
It therefore cannot show bitrate through the switches; the relay's own measurement
(9.17 Mbps throughout the fallback) is the evidence for that.

### First CI run: a real return-to-input bug

The first GitHub runs failed on one test, `TestSlowLinkSwitchesToFallbackAndRecovers`
(Linux once, Windows once, passing on the other each time; never locally). The
relay had returned to the live input with about 7 s of old video queued behind
the splice point, so every frame afterwards was 6.95 s late. Cause: the return
check accepted a *shrinking* lag as healthy, so a backlog released in a burst
counted as "keeping up" while old video was still arriving, and the splice
keyframe was chosen by arrival time (a keyframe produced seconds ago "arrives now").
Reproduced locally only under CPU contention (1 failure in 18 runs). Fixed in two
places: the return check now waits for a burst to finish (lag must not collapse
faster than 0.5 s per second), and a splice keyframe is only chosen when the media
queued behind it fits the latency budget. Afterwards: 60 of 60 contention runs
pass, worst latency 624 ms; new unit tests cover the lag trend rule.

### Outage limit and Add Time

Owner request: a streamer who pulls the cable must not leave a stream running
forever. Built: a per-channel outage limit (5 to 30 minutes in 5 minute steps,
default 10, no unlimited), counted per outage (it restarts when OBS returns), with
a countdown on the dashboard and the dock and an **Add Time** button that starts
the countdown again from the full limit, as often as the streamer likes (first
built as 5 minute extensions capped at 30 minutes in total; the owner preferred
the simpler reset after trying it). New: saved per-channel settings
(`settings.json` beside the clips), `GET/PUT /channels/{id}/settings` (manage
scope), `POST /channels/{id}/output/add-time` (control scope, so the dock can use
it), `outage` in the status, API document and conformance test updated. Tested with
the relay on a fake sink (the limit ends the broadcast, adding time restarts the
countdown repeatedly, added time not carrying into the next outage, settings saved
and reloaded, bad values refused) and at the API (scopes, validation, error codes).
The owner looked at the page in the local demo; the first version showed the
countdown and the Extend button as designed.

### Dashboard polish

Owner feedback on the first look: a remade sign-in page (one button, "Connect Twitch"), buttons and fields with rounded corners but flat sides instead of full pills, centered and more modern prompts (accent line, red for risky actions), arrow tips on the OBS, Relay, Twitch links so the direction of the video is clear, and no green anywhere because red and green look alike to many people: ok is now blue, with a different shape for each status (circle, diamond, square) on top of the word, and the chart's output line is light blue. Checked by rendering a static page of the styles with a headless browser; the page itself was not driven in a browser this session.

### Connections tab and one dock link

Owner feedback: the Connections tab was confusing ("Server" under OBS, a Stream Key row and a Check Connection button nobody needs, wordy dock links with ids like "Link 18e3"). Now: **Twitch** (account and Disconnect), **Set Up OBS** (three or four short numbered steps that depend on whether the relay uses Enhanced Broadcasting; the server address and launch option are blurred until clicked), and **OBS Dock** (one link per streamer, blurred until clicked, Copy, Reset Link). A dock link exists because OBS's built-in browser is separate from the browser the streamer signs in with, so it needs its own limited key. To show the same link again the store now also keeps an AES-GCM encrypted copy (key derived from the operator token) next to the hash; the API is `GET/POST /channels/{id}/dock` (manage scope) in place of the three dock-tokens routes. The Check Connection button is gone from the page (the endpoint remains). The tab logic was run with a fake DOM and its layout rendered with a headless browser; it was not driven in a real browser session.

### Fallback tab and sign-in tidy-up

Owner feedback after the first look: a smoother sign-in background (the glow now fades in many small steps with a little grain, because a plain gradient shows rings on dark backgrounds), a plainer tagline, and a Fallback tab built around four clear choices, Black Screen (the default), Image, Video (not built yet) and Record, with the chosen one outlined in purple and the one in use tagged Active. Clip length and size moved into a tooltip, Record is 15, 30 or 60 seconds with no text box (a clipping tool is planned for after a recording stops) and a waiting recording says "Starting". The outage limit is now a slider. Also: only the text of a hidden field is blurred, Twitch sign-ins show the display name without the login, track dots use Twitch purple, and the "Live Data" chip is gone (the page shows an Offline chip only when the relay cannot be reached). The tab logic was run with a fake page (`.local/scratch` scripts, not committed) and the layout rendered with a headless browser; no real browser session.

### Fallback: pick it and it is in use

Owner feedback: the extra "Use Black Screen" and "Use Image" buttons were needless, so the choice you make is the fallback in use: clicking Black Screen makes it at once (with a question only when it would replace a recording or a picture), choosing a picture uploads it at once, and a finished recording takes over. Black Screen is the default: until a fallback exists it is outlined and marked Default, and the note under the choices says what it waits for (OBS has to connect once so the relay knows the encoder settings). The outage limit slider now moves in one minute steps from 5 to 30 with a round handle (the API accepts any whole number from 5 to 30). Removed from the dashboard and the dock: the Fallback / "Back to OBS" button (Force Fallback now lives in Advanced, under Tools) and the Delay tile; the profile menu no longer repeats the Connections tab; the credits say plainly that the project is built in the open and drop the Open GitHub button. Wording: no more "Back to OBS" or "OBS is back" ("unless OBS reconnects"), and the OBS steps read "paste your relay key in the Stream Key box" and "Docks, then Custom Browser Docks".

### Frame loss limit (no flip-flopping)

Owner request: do not drop to the fallback just because the connection is choppy; let the streamer choose how much loss is too much, default 60%, and do not flip between the fallback and live every few seconds when the loss bounces around the limit. Built: the relay learns the stream's normal frame gap (mean of the shorter half of the gaps between frame timestamps, so dropped frames cannot raise it) and measures the share of frames that did not arrive over a 5 s window; at or above the limit it switches to the fallback, and it comes back only at half the limit or less after the fallback has played 10 s. 100 is "outages only": only a stall switches, and the slow-link rule gives up only at 15 s late. A stall is not counted as loss (the measurement restarts when the input resumes). Setting: `frameLossPercent` (10 to 100, 0 = default 60) next to the outage limit, a second slider in the Fallback tab, `inputLossy` and `inputMissingPercent` in the status. Tested on a simulated clock (a 5 minute 30% loss stays live; 75% switches; 45% does not bring it back; 65%/75% bouncing and 55%/65% hovering switch at most once; outages-only; a stall is not loss; removing the hysteresis makes the hovering test fail with 8 flips) and end to end with a synthetic OBS that sheds frames (48 of 48 runs under CPU contention). Caveat: the existing "falling behind" rule (video arriving later and later) still applies below the limit, because a growing delay is a different problem; with real OBS shedding frames the delay stays small, but this has not been seen with real OBS.

### Names, colours and Getting Started

Owner feedback: the two sliders are named "Trigger On Frame Drops" (its right end reads 100%, not "Outages Only": the word outage is not shown anywhere on the page, only used in the code and the API) and "Max Fallback Time". The "Connected" badge and every "ok" status are Twitch purple (dots, boxes, links), with red for problems and amber for warnings; blue is kept only in the bitrate section. Connections now has two cards: Twitch, and Getting Started (the OBS steps, with the OBS Dock as an optional last step holding the blurred link and Reset Link).

### Admin-only server figures and a dock link by default

Owner feedback: CPU, memory and uptime must not be visible to normal users, and a streamer never needs to create a dock link. `GET /api/v1/system` now needs the admin scope (streamers and dock links get 403) and the figures moved from the Advanced tab to a Relay card at the top of the Admin tab; Advanced keeps the stream's own numbers (frames missing, buffered, output queue) under "Stream". The dock link now exists by default: `GET /channels/{id}/dock` makes it the first time it is asked for, so the Getting Started step shows it straight away and there is no Create button; a small Reset Link stays (the link controls the stream and a streamer's screen is often on stream, so a leaked link needs a way out).

### Relay key shown on the dashboard

Owner question: "how would they even know the relay key?" They would not: only the operator could see it, because the configuration holds just a hash. Now the relay makes a relay key for every channel (first time the Connections tab is opened), shows it in Getting Started next to the OBS step that needs it (blurred until clicked, Copy, Reset Key), and accepts it at ingest and in the Enhanced Broadcasting configuration proxy (both go through the same lookup). `ingest_key_sha256` in the configuration is now optional and still works; the production template no longer asks for it. Stored as a hash plus an encrypted copy (AES-GCM, key from the operator token) in `relay-keys.json`; new packages `secretbox` (shared with the dock link) and `relaykeys`; API `GET/POST /channels/{id}/relay-key` (manage scope: a dock link cannot read it). Without a `data_dir` the keys live in memory and change on restart (the relay logs a warning). Tested: made on first use, stable, reset stops the old key, encrypted on disk, wrong operator token cannot read the copy, scopes and ownership, ingest accepts keys from outside its static list.

### Signing in is separate from connecting Twitch

Owner request: signing in or out must not need a stream, only identity; asking for the stream key belongs to linking Twitch. Built: "Sign In With Twitch" asks Twitch for `openid` only, saves the name and picture, opens a session and keeps no token. "Connect Twitch" (Connections tab, `POST /me/twitch/connect`) is a second flow with the stream key permission; it must come back as the same account, stores the refresh token and opens no session. Disconnect now only removes that connection (the user stays signed in; dock link and relay key stay; a running stream goes on), and signing out never touches the connection. A dead grant also only forgets the connection. A later sign-in keeps an existing connection. Admin disconnect likewise keeps sessions and dock links. Tested: scopes asked in each flow, no token after a sign-in, connect as the same account only, no new session from connecting, cancel and forged-cookie paths, and the API and page behaviour (fake page for the Connections card). Found on the way: the account list cleared refresh tokens, so "connected" always read false in the admin list; it now carries its own flag.

### Test Broadcast

Owner request: an "Enable Test Broadcast" option, and to use the normal Twitch sign-in and connection instead of fakes. Built: a per-channel setting `testBroadcast`, **on by default**: on a relay whose channel is configured as public, Start sends a private Twitch bandwidth test instead of going live; turning it off (Advanced tab, with a confirmation) is the only way to go live, and the server-side public unlock still applies. `publish.Effective` decides the mode in force; the Enhanced Broadcasting proxy asks for it at negotiation time, so a change takes effect on the next Start; it cannot be changed while a stream runs (409 `stream_running`), cannot be turned off where the relay only allows tests (400), and the mode chip and the confirmation texts follow the mode in force ("Test Broadcast" and "Live"). `scripts/ui-demo.sh` has an opt-in real Twitch mode (`LSR_DEMO_REAL_TWITCH=1`, your client id and two files outside the repository, going live locked); it was only checked for its input guard here, not run against Twitch: a real sign-in, connect and Test Broadcast each need the owner at the browser and are run only on the owner's say-so.

### Admin usage, metrics and logs

Owner request: an admin view with logs and normal metrics about everything, including how much each streamer has used the relay over what period, stream hours and so on, plus a stop-stream button for helping someone. Built: the relay reports every finished session (mode, live time, data in and out during it, fallback time and switches, why it ended) to a store that keeps a JSON line per session; `/admin/metrics` (24h, 7d, 30d, all; sessions running now included; per streamer, per day, total), `/admin/sessions` and `/admin/logs` (a 2,000 entry in-memory ring with credential-looking attributes hidden); the Admin tab shows usage tiles and a bar per day, a By Streamer table, recent sessions with the reason they ended, the logs with filters, and each live channel has a Stop Stream button with a confirmation (the existing Disconnect and Sign Out stay). Tested: the relay's per-session numbers (a second session does not carry the first one's), the store (periods, per streamer, per day, persistence, a half-written line), the log buffer (filters, ring, secrets hidden), the admin-only access for streamers and dock links, the API document, and the tab with a fake page. Not measured: the numbers against a real long stream (they are the relay's own byte counters, not Twitch's).

### Zoomable, smoother bitrate chart

Owner request: zoom in or out on the bitrate chart, only out to the length of the current stream; make it glide instead of jumping left; 0.5 steps; rounded edges. Built: the relay keeps a per-second bitrate for six hours and serves it averaged (`/channels/{id}/history`); the chart is drawn by time about 30 times a second so it slides, the scale rounds to 0.5 Mbps and eases, lines are round; zoom buttons show only windows the stream has lasted, plus Stream. Tested: ring and bucketing, the endpoint and its bad requests, an empty ring (found a divide by zero), the zoom and scale maths with node, and a rendered picture in Edge. Not tried: a real long stream, a phone.

### Admin View and User View

Owner request: the admin view should be able to switch to the user view and back. Built: an account-menu item (admins only) toggles a display-only User View with a "User View" chip in the header; the choice is kept for the browser session. It hides the Admin tab and channel list and stops the admin polling; the API is unchanged. Tested with a fake page.

### Choosing Test Broadcast or live, and admins acting on themselves

Owner feedback: the streamer decides between a test broadcast (only Twitch's inspector sees it) and a real one; admins can sign out and disconnect themselves. The choice was already in Advanced, but the real-Twitch demo kept going live locked, so turning Test Broadcast off could not work. `scripts/ui-demo.sh` now takes `LSR_DEMO_ALLOW_LIVE=1`, which unlocks going live for that run only (config and the unlock phrase); Test Broadcast stays on by default, turning it off asks, and Start asks again ("Go Live"). The Admin tab's Sign Out and Disconnect buttons are no longer disabled on the admin's own row.

### Status wording and colours

Owner request: "Waiting..." instead of "Idle", with a hover saying what it waits for; the status dot grey whenever the stream is not running (whether or not OBS is sending), blue for fallback, Twitch purple for normal running (OBS in, relay out, test or not). Done on the dashboard, the OBS dock and the Admin tab. The fallback dot is a blue diamond (not colour alone); connecting and reconnecting stay amber, no video stays red.

### On/Off switches and a clearer Start prompt

Owner request: On and Off for Force Fallback and Test Broadcast; say so when Start would be a test broadcast. Both settings are now an On / Off switch that shows the current state (Off is grey, On is purple, and pressing the state it is already in does nothing). Turning Test Broadcast Off still asks first. The Start prompt (dashboard and OBS dock, one shared text) now reads "This will start a Test Broadcast. Nobody can watch it and followers are not notified. See it in the Twitch Inspector." (the last words link to the inspector; the confirmation can now show several lines and a link); going live reads "Go live?" and the local test channel says nothing goes to Twitch. Tested with the fake page and a rendered picture.

### Chart: lines no longer move once drawn

Owner feedback: the smooth curves kept shifting after being drawn, and a full chart jittered every second at the old end; less smoothing is fine, the goal was only to avoid hard angles. Cause: the first and last control points were interpolated at the moving window edges, and the newest segment changed shape when the next sample arrived. Now the line is straight between samples with lightly rounded corners built only from real samples, the window edges just cut it off, the newest part waits for the sample after it (2.2 s behind now), and "Stream" keeps its left edge at the stream start. Tested: sliding the window and adding samples change nothing already drawn.

### Sign-in button is "Connect Twitch"

Owner feedback: the sign-in page button had gone back to "Sign In With Twitch" although it was asked to say "Connect Twitch". It says "Connect Twitch" again (it still only proves who you are; the Connections tab has the step that lets the relay read the stream key).

### Video upload

Owner request: the video upload fallback (and reasonable file limits). Built: `fallbackgen.GenerateVideo` and `CheckVideo`, the relay kind `video` (saved upload, prepared again for new encoder settings, deleted when replaced), `POST /api/v1/channels/{id}/fallback/video`, and the Video card on the Fallback tab (choose a file, it uploads at once, "Preparing your video, this takes a few minutes", Active when it is the fallback). Limits: 100 MB, 60 seconds (longer is refused, not cut), 4096 x 2304, 120 fps, a short list of codecs and containers, five minutes of preparation, one video at a time on the host. The sound is not used (silent AAC). The design (architecture.md) is x265 with the reference's parameters, each P slice header written again for the reference's parameter sets, and a mandatory decode comparison. Found on the way: x265 only writes transform skip at RD level 3 and up and enables cu_qp_delta whenever a peak rate cap (VBV) is on, deep transform trees dominate the encoding time (`limit-tu=4` halves it), x265 keeps older pictures in the reference picture set, an upload over a slow link ran into the server's 10 s write timeout (fixed for pictures too), and a colon in the deblocking offsets ended the encoder parameter list early (fixed). Tested: probe parsing, every limit, the real OBS capture as reference (decoder configuration byte for byte, 241 pictures decoded, loop seam, average rate, silent audio decodes), letterbox and colours against FFmpeg's own scaling, held last picture, three other encoder configurations (temporal MVP on and off, cu_qp_delta on and off, no reference sets in the SPS, partial CTUs, a cropped 1080p picture), bad and cut-off files, the time limit, the relay kind (saved, again for new settings, deleted when replaced), the API (every refusal, before-upload refusals, slow upload) and the real relay failing over from OBS onto the video into a fake Twitch sink (one session, no violations, the pictures after the splice equal the clip's, loop included). Not measured: a 60 s 1440p60 upload on a slow VPS (about three minutes on the development PC), and Twitch's own verdict on a video clip.

### Input limit, buffer option, dashboard preview, OBS research

Owner requests: cap what users send at 20 Mbps and keep uploads reasonable, an Advanced buffer option that can go to about zero (for low-latency streams that still want disconnect protection), the video upload and a dashboard preview. Owner decisions recorded: no real broadcast by anyone but the owner, no `--config-url` dependency, resource testing after deployment, VPS only after development is complete, one commit once the preview and uploads are tested.

Built: (1) an input averaging above 20 Mbps over five seconds is disconnected with a dashboard message (`Status.inputNotice`); the cap cannot be raised. (2) `Settings.bufferMs` 0 to 10,000 (default 2,000) with an Advanced slider; it replaces the configured delay everywhere the channel paces output, the automatic stall timeout follows it (never below one second), a streamer-chosen buffer keeps a four second wait for a keyframe, and it is locked while streaming. (3) The preview: a bounded feed of the outgoing video inside the channel (nothing happens unless one is open), FFmpeg pictures in Light (one run per keyframe) or Smooth (one process, about six a second) mode, a read endpoint that long-polls for newer pictures, and a card that stays closed until pressed and stops asking when hidden. (4) The video upload was built in a separate worktree and merged (see its own entry). (5) Research on OBS without a launch flag (architecture.md).

Tested: input limit (window, notice, clear on reconnect, cannot exceed 20 Mbps); buffer (range, effective default, no buffer gives under 150 ms latency, locked while streaming); preview feed (keyframe start, key-only, slow reader skipped, ends with the stream), the conversion to Annex B (HEVC and AVC), pictures of the real OBS capture through the control API in both modes (640x360 JPEGs), idle close, the limit on parallel previews; the page logic with a fake page. A merge-time finding: a short configured buffer used to wait only twice its length for a keyframe, and the floor now applies only to a buffer the streamer chose. Not measured: the CPU of Smooth on a real server; the pages in a real browser.

### Chart zoom buttons, drag to crop, Black Screen default in the demo

Owner feedback: the zoom had become 1m / 2m / Stream presets and starting a stream jumped the chart to 30 seconds; what was asked for was - and + buttons, only zoomable out to the length of the stream, plus dragging on the chart to crop a stretch (the chart standing still), with a Reset button next to the zoom. Done as described in architecture.md (default two minutes, never shrinks when a stream starts). Also: the demo script installed a recorded fallback file, which stops the relay from making its Black Screen default, so the Fallback tab never showed Black Screen as the active choice; the demo now starts with no fallback (`LSR_DEMO_FALLBACK_FILE=1` opts back in) and the relay prepares the black screen itself once OBS has connected. Measured on the real capture: the encoder output swings between about 9.2 and 9.6 Mbps every second (the keyframe second is heavier) and averages 9.35 to 9.41 over five seconds; the relay passes it through unchanged. Tested with a fake page (22 checks) and rendered pictures of the dragging and the cropped state.

### Preview as video in a window, Admin tidy-up, colons

Owner feedback: the preview looked terrible (stills), it should be a button next to Start Stream in a window, playing at most a minute, at the real size and frame rate or 480p, and shown whenever OBS is sending (no stream needed); in Admin the By Streamer table lacked the profile picture and Channels should be Current Sessions; after a colon the next word is capitalised. Built: the preview is now video (original HEVC wrapped in MP4 for the browser, or 480p H.264 from FFmpeg where the browser cannot play HEVC), from what OBS sends before the stream starts and from the output after, button left of Start Stream only while OBS is sending, window with a countdown, closing it stops everything on the relay. Admin: profile pictures in By Streamer, Recent Sessions and the new Current Sessions (only running streams, with Stop Stream, refreshed every 3 s). A colon is followed by a capital in everything the pages show (static text fixed, the relay\ own own lower-case messages fixed when shown). Tested: the MP4 writer (boxes, durations, flags, offsets), the real capture decoded back by FFmpeg as HEVC 2560x1440 at about 60 fps and as H.264 480p, the input preview and its hand-over, the window\ own logic with a fake page. Not tested: playback in a real browser (FFmpeg decodes the output; the browser\ own HEVC support is up to the PC). Output spikes: the owner saw the output reach about 14 Mbps right after OBS disconnects in the demo; on a local sink with the demo\ own own capture, with a long OBS gap and with the CPU saturated it stayed between 8.9 and 10.2 Mbps and followed the input, so it could not be reproduced; the relay now writes "output burst" with the source, queue and drops to the events whenever a second carries 30 percent more than the seconds before, so the next one can be traced.

### Preview in 480p only, fallback tab rework, small fixes

Owner feedback: preview from the fallback and when OBS is failing, without sending anything to Twitch; 480p only (the original said busy and they cannot fullscreen anyway); show it only when ready ("Loading Preview"); no Play Again; one short line of text; close by itself when the time is up; no sound; tooltips fade in over 2 seconds; the Fallback tab with Upload Video directly under Video, a red Delete for a picture, a video or a recording, the same for the other choices (centred under the buttons), Record inside Video through a window that asks for the length; the Max Fallback Time handle not centred over its number; the bitrate chart at one minute by default; the page changing width when a scrollbar comes and goes. Done: the preview is 480p only and works from the fallback clip when there is no OBS (a new preview replaces an open one, so it is never busy), the window waits for enough video before showing it, closes itself at the minute, the notes are one line; the numbers under the sliders are placed exactly under the handle; the page reserves the scrollbar space; hover tips fade in over two seconds; `DELETE /channels/{id}/fallback` goes back to the black screen (also removing the saved upload); Record Video asks for 15, 30 or 60 s in a window. Tested: the feed from the clip (paced, increasing timestamps, ends when OBS connects), the replacement of an open preview, the delete, the 480p output decoded back as H.264 480p with no audio, the input preview, the Fallback tab and the window with fake pages, pictures of the layout. Not tested: in a real browser.

### What was built

- **rtmps ingest** (`ingest.tls_cert_file` / `tls_key_file`) and `internal/certreload`
  (lazy load, renewal pickup, a broken renewal keeps the working certificate); the
  control page uses the same reloader.
- **Trusted proxies** (`control.trusted_proxies`): `X-Forwarded-For` is believed only
  from configured proxy addresses, so the per-address rate limits count the real
  client behind Caddy.
- **Container**: Debian slim runtime with FFmpeg and x265 (pinned digests), non-root,
  read-only root, health check (`luuna-relay -healthcheck`), version stamped into the
  binary and shown in the dashboard footer.
- **Deployment files** (`deploy/`): compose stack with Caddy (automatic HTTPS), a
  production configuration template, `remote-deploy.sh` with automatic rollback,
  `docs/deployment.md`.
- **Workflows**: CI (gofmt, vet, race-detector tests on Linux, tests on Windows,
  publication gate, workflow lint, container build and smoke test), Security
  (`govulncheck`, CodeQL for public repositories), Release (binaries with checksums,
  GitHub release, image on ghcr.io, provenance for public repositories), Deploy
  (manual, environment-approved, disabled until enabled). Every action pinned to an
  exact commit; Dependabot for actions and base images; `SECURITY.md`;
  `.gitattributes` (LF for scripts and deployment files).
- **Test data**: an 8.2 s excerpt of the real NVENC capture (colour bars) is committed
  as `testdata/obs-nvenc-8s.flv` so the generator tests run in CI; `lsr-dev trim`
  cuts such excerpts.

### Tests (actually run, local)

| Check | Result |
|---|---|
| certificate reloader (3 tests), real rtmps publish (plain RTMP and an untrusting client refused), trusted-proxy tests (a stranger cannot forge the header, users behind the proxy limited separately), configuration tests incl. every example and the production template | pass |
| generator and clipgen tests against the committed fixture | pass |
| `actionlint` on all workflows | clean |

### Not done / limits

- The container image and `remote-deploy.sh` have not been run: Docker is not running on
  the development PC and there is no server. CI builds and smoke-tests the image on
  every push; the first real deploy is the remaining check.
- First CI runs may surface Linux-only problems (the race detector could not be run
  locally on Windows).

## 2026-11-25 (session 10): tabs, admin, avatars, generated fallbacks

### Owner requests

Admin panel for admins and no admin-token box; black screen / picture / video
fallbacks that the relay can generate; a less busy dashboard with tabs;
capitalization (names Title Case, sentences without a period when single);
free recording length; Twitch profile picture; GitHub link and credits.

### What was built

- **Tabs**: Dashboard (state, Start/Stop, signal path, bitrate), Fallback,
  Connections, Advanced, Admin (admins only), footer with version, GitHub link
  (default `https://github.com/LuunaVR/Luuna-Stream-Relay`, `ui.repository_url`)
  and a Credits dialog.
- **Roles**: `twitch.admin_user_ids`; new `admin` scope; `/api/v1/admin/channels`,
  `/admin/users`, sign a user out everywhere, remove a user's Twitch connection.
  The sign-in page offers only Twitch when it is configured (the operator token
  remains for scripts and `/#token=` break-glass).
- **Avatars and display names**: read from Twitch Helix at login (and lazily for
  accounts saved earlier), fetched and cached by the relay from Twitch's image
  server only (host allowlist, https, size and type limits), served to the page
  at `/api/v1/users/{id}/avatar`.
- **Recording length**: a slider, any whole number of seconds from 1 to 60 (the
  limits come from the API); see the owner request at the end of this file.
  Generated stills and black loop seamlessly.
- **Generated fallbacks** (black screen, picture): see docs/architecture.md.
  The engine was built in parallel (22 tests); this session wired it into the
  relay, API (`POST .../fallback/black`, `.../fallback/image`), config
  (`ffmpeg_path`, `fallback_pad_kbps`), dashboard and demo.
- **Copy rules**: names are Title Case, single-sentence text has no trailing
  period; the relay's own track names are now "Live Audio" / "VOD Audio".
- **API**: the manual fallback switch moved to `PUT .../fallback/manual`
  (`PUT .../fallback` is gone); OpenAPI now has 31 operations.

### Findings that shaped the design

- A single-frame x265 encode decodes to bit-identical pixels when OBS's own
  VPS/SPS/PPS replace x265's (provided x265 is configured to match the
  decode-relevant SPS/PPS fields and keeps cu_qp_delta on).
- The OBS-recorded black clip that Twitch accepted in the private tests was
  9,012 kbps, of which 17.9 MB of 18.0 MB was filler data NAL units (NVENC
  constant-bitrate padding). A naive generated clip is about 0.06 Mbps, a very
  different thing for Twitch to see, so clips are padded to the stream's bitrate
  by default.

### Tests (actually run, local)

| Check | Result |
|---|---|
| Full suite (17 packages incl. 22 engine tests against the real capture and FFmpeg), vet, gofmt | pass |
| Relay state machine with a fake generator, mutation-checked | pass; both mutations caught |
| Real capture into a channel: learn, auto black (padded), save, start a session, restart, picture with OBS disconnected | pass (8 s) |
| Demo with no fallback configured: black prepared automatically; padded fallback measured at 9.39 Mbps out; fake sink: 0 violations in two sessions | pass |
| Browser against the demo: sign-in, five tabs, avatar, free length validation, record flow, credits, copy fields, dock link create/revoke, check Twitch, picture upload through the page (a 107 KB PNG becomes an 8 s, 622 KB clip), start, fallback switch and back, admin tables, stop from the admin table | pass |

### Third real private test: a generated fallback (2026-11-25, stage full)

`LSR_FALLBACK=generated LSR_STAGE=full scripts/inspector-test.sh`: no fallback
configured; portable OBS (black scene) connects; the relay learns the encoder
settings, prepares its own padded black screen (9.19 MB, 8 s), and only then
starts the session. Private test (bandwidth-test) mode, key from the owner's key
file, channel stayed offline per the lock; never public.

- A rehearsal with local fakes passed first (flag on both connections, whole
  outgoing stream decoded with 0 errors).
- Real run: one outgoing session of about 2 min 18 s. OBS was cut twice on
  purpose; the relay played the generated clip (about 25 s, then about 13 s of
  the final cut) at 9.17 Mbps and returned to OBS each time. No reconnect, no
  warning or error in the relay log; counters: 0 dropped, 0 queue overflows,
  0 flushed, 5 silent audio frames inserted, 2 fallback activations (the two
  cuts). The installed OBS configuration was verified unchanged.
- **Still to confirm by eye**: Twitch Inspector for this session (one stable
  event, steady bitrate through the switches, no disconnect). The relay's own
  view is clean, but Inspector is Twitch's view.

### Not done / limits

- **Twitch's own verdict on generated clips** (see above, pending Inspector),
  and the static timing/BPM SEI copies in the generated access units.
- Video upload is not built (sketch above); other encoders/GPUs are covered only
  by x265-written alternative references, not real NVENC streams with other
  settings.
- Looks were checked by content and measurements, not screenshots (the user
  sent one screenshot of the earlier layout which led to this redesign).
- FFmpeg with x265 becomes a deployment dependency of the relay host (only used
  while a clip is prepared).

## 2026-11-25 (session 9): best-practice API, dashboard, OBS dock

### Owner requests

A more modern dashboard with little text, hover-for-details and confirmation on
start/stop; a separate simpler URL for the OBS dock; best-practice endpoints.

### API (all of it renamed; there were no outside users yet)

- Resources and verbs: `POST/DELETE /channels/{id}/output` (start/stop,
  idempotent), `PUT /channels/{id}/fallback`, `POST/DELETE
  /channels/{id}/fallback/recording`, `GET /channels/{id}`, `POST /sessions`,
  `DELETE /sessions/current`, `DELETE /me/twitch`, `POST /me/twitch/check`,
  `GET /auth/providers`, dock links under `/channels/{id}/dock-tokens`, plus
  `/healthz` and `/readyz`. Old names are gone (start/stop actions, `/auth/...`,
  `fallback/record`).
- One JSON style: camelCase everywhere (request fields such as `confirmMode`,
  `userId`, and the previously Go-style `stats` fields), lists as `{"items": []}`.
- Errors are RFC 9457 `application/problem+json` with a stable `code`
  (unknown routes and wrong methods too, with `Allow`); `WWW-Authenticate` on
  401; `X-Request-Id` on every response; strict JSON bodies (content type,
  unknown fields, trailing data, 64 KiB); failed sign-ins and the login routes
  are rate limited per address.
- Scopes: admin and Twitch sessions can do everything they own; a new limited
  **dock token** (read + control, one channel, revocable, only a hash stored)
  is what the OBS dock uses, so no Twitch login is needed inside OBS.
- `docs/openapi.json` documents all 23 operations, and tests keep it honest:
  routes vs. document in both directions, security claims against real
  requests, scopes against a real dock token. Checked by breaking each on
  purpose.

### Pages

- `/` dashboard: card layout in the same charcoal/Twitch-purple style; hero with
  state and a Start/Stop that always asks for confirmation (the public wording
  and red button only for public mode; Stop defaults its focus to Cancel); signal
  path OBS, relay, destination; four number tiles; two-minute bitrate chart;
  tracks and counters; fallback card (record 16/30/60 s, progress); events; an
  account menu (check Twitch, dock link, disconnect, sign out). Labels are short;
  explanations are hover/focus tooltips (also on touch).
- `/dock`: its own small page (works down to about 176 px of content width):
  status, Start/Stop with confirmation, three status dots, bitrates, fallback
  switch, one line for the most important problem. Signs in with
  `/dock#t=<dock token>`.
- Static assets are served with ETags, a strict CSP and no inline script or
  style; scripts never write HTML (tested).

### Tests (actually run, local)

| Check | Result |
|---|---|
| Control package tests rewritten for the new API plus new ones (about 45 in total) | pass |
| OpenAPI conformance (3 tests), mutation-checked | pass; both mutations caught |
| Full suite, vet, gofmt, smoke script on the new routes, privacy scan | pass |
| Real browser, demo relay + fake Twitch login: sign in, tooltips on hover and focus, Escape/Cancel/Start/Stop dialogs, fallback switch and return, account menu, dock link creation and list, dock page start/stop through a dock token, 403 problem documents for recording/minting/disconnect with a dock token | pass |
| Layout measurements: no horizontal overflow for the dock at 176 and 208 px, dashboard at 244, 300, 602 and 1012 px (two columns on desktop, one on narrow) | pass after a header fix |

### Found and fixed

- Escape did not close a dialog in the automated browser (native `cancel` event
  never arrived): dialogs now handle Escape explicitly.
- Hidden tabs stopped polling altogether: they now poll every 10 s.
- The dashboard header overflowed on phone widths: it wraps now.
- The delay tile showed "-s" without a value.
- My own process-kill pattern once matched my own shell (it appeared in the same
  command as the start); stop and start are separate commands now.

### Not done / limits

- Layout was verified by measurements and content, not by looking at a
  screenshot (the screenshot tool hung twice earlier). The owner's eyes on the
  real page are the missing check; visual polish is likely to need a round.
- Preview and OBS render/encode statistics are still not built.
- Dock links are bearer URLs: anyone who copies one can start/stop that channel
  until it is revoked. They are shown once and listed without the secret.
- The dock page has not been tried inside OBS's own browser dock yet.
- Rate limits use the TCP peer address (no forwarding headers are trusted), so
  behind a reverse proxy all users share one budget until a trusted-proxy
  setting exists.

## 2026-11-25 (session 8): Twitch login (built against a local fake)

### Owner decisions

- Log in with Twitch; the relay stores the connection, not the stream key.
  The owner can register the Twitch application when it is needed.

### What was built

- `internal/twitchauth`: OAuth client (authorization-code flow, scopes `openid`
  and `channel:read:stream_key`), AES-256-GCM encrypted refresh-token store,
  login sessions (only hashes stored), login routes, single-refresh-per-user
  token handling, stream key lookup on demand.
- `internal/faketwitch` and `lsr-dev faketwitch`: local Twitch stand-in with
  synthetic accounts (loopback only).
- Control API: sessions work next to the admin token; a user reaches only their
  own channels; `/api/v1/me`, `/auth/logout`, `/auth/twitch/disconnect`,
  `/auth/info`; a clear "sign in with Twitch again" answer when the connection
  is gone.
- Config: `twitch` section, `twitch_user_id` per channel, `stream_key_source`
  (`file` or `twitch`).
- Page: "Sign in with Twitch" button, account block and Disconnect Twitch under
  More, plain-language sign-in errors.
- Checked against Twitch's current developer documentation before coding:
  Get Stream Key needs a user token with `channel:read:stream_key`; refresh
  tokens of confidential clients have no expiry but can be invalidated and may
  rotate; revoke endpoint; OIDC userinfo.

### Tests (actually run; nothing contacted Twitch)

| Check | Result |
|---|---|
| 16 login/token/store/session tests, 7 control-API tests, config validation test (see docs/testing.md) | pass |
| Tests catch breakage: cookie check removed, per-user refresh lock removed | both failed the tests, as they should |
| Real browser against the fake: sign in with Twitch, URL cleaned of the login code, account block, Start and Stop (the key was fetched from the fake at start), Sign out (old token then rejected), Disconnect Twitch (dialog, message, start then refused with the reconnect answer) | pass |
| After the run: synthetic stream key found in 0 log lines and 0 data files; saved logins and tokens deleted on disconnect | pass |
| Full suite, vet, gofmt, smoke script, privacy scan (project rules + Gitleaks) | pass |

### Found and fixed

- Startup of the page returned early when a saved token failed, so a later
  manual sign-in never started the status polling. Polling is now always
  started.

### Local https (added the same session)

Twitch's application console shows "Redirect URIs must use HTTPS" (owner's
screenshot of the registration form). In practice it accepted
`http://localhost:18090/...` (verified when the owner's first login attempt was
redirected there by Twitch), so local tests use plain http on localhost.
Https is still needed for any other address, so the relay can now serve the
control page over https
(`control.tls_cert_file` / `tls_key_file`, TLS 1.2+), and `lsr-dev mkcert` makes
a throwaway self-signed certificate (`internal/devcert`; nothing is installed
into any certificate store, the browser warns once). Checked with the real
binaries: https works, plain http to the https port is not served (400), the
self-signed certificate is rejected without `-k`, the login cookie is
HttpOnly + Secure + SameSite=Lax. Unit test: a real TLS handshake trusting only
the certificate, refusal for a different name, no overwriting of existing files.
Still to do for a VPS: a real certificate (for example from a public CA via the
reverse proxy of your choice) and TLS for the RTMP ingest.

### Not done / limits

- **Not tried with real Twitch.** That needs the Twitch application registered
  (see README) and the owner's approval; a real login only reads the stream
  key and starts nothing.
- Twitch's exact behaviour on edge cases (token rotation timing, revoked
  grants) is taken from its documentation, not observed.
- No rate limiting on the login routes yet; the number of pending logins is
  capped instead.
- Login inside an OBS custom browser dock was not tested (Twitch's login page
  in OBS's embedded browser); signing in with a normal browser and using the
  dock with the admin token still works.
- Over plain http, the state cookie is not Secure: use https for any
  non-local relay (the control page can now do https, see above).

## 2026-11-25 (session 7): recording the fallback clip inside the relay

### What was built

- The relay can record the fallback clip from what OBS is sending
  (`internal/relay/record.go`). The clip therefore has exactly the encoder
  settings and decoder header of the live stream, which the relay needs for a
  seamless switch. It replaces the separate capture script for normal use.
- Start/cancel through the API (`POST`/`DELETE .../fallback/record`) and a
  "Fallback video" block in the control page's More section (length choice,
  record, cancel, state text, saved time, plain-language errors).
- Recording starts at a clean keyframe and ends at one. It never blocks the
  stream (bounded hand-off to a writer; gives up instead of waiting). It is
  discarded if OBS disconnects, stalls or lags, or if the finished clip does not
  match the running stream; the previous clip is then kept.
- New configuration key `data_dir`; recorded clips are saved under
  `<data_dir>/clips/<channel>/fallback.flv` and are loaded at start-up in
  preference to `fallback_clip`.

### Tests (actually run, all local; nothing touched Twitch)

| Check | Result |
|---|---|
| 5 new relay tests (record then fail over on it, disconnect discards, cancel keeps old clip, request validation, mismatching clip refused) | pass |
| API test for start/cancel/errors | pass |
| Real OBS capture (60 s, 2560x1440, 60 fps HEVC, live + VOD audio) replayed into the relay; 16 s recording started through the real API | state went waiting, recording 15.2 s, idle; clip installed as "recorded" |
| Saved clip inspected: 961 video frames, 9 keyframes every 2.000 s, 9023 kbps, two AAC tracks, decoder headers identical to the live stream | 0 decode errors on video, live audio and VOD audio (FFmpeg) |
| Relay restarted | log "recorded fallback clip loaded", status shows source "recorded" |
| Control page in a real browser (DOM checks): block shows clip and recorder state, button hides and cancel shows while recording ("recording 4 of 16 s"), "Saved at ..." afterwards, no horizontal overflow | pass |
| Full suite, vet, gofmt, privacy scan (project rules + Gitleaks), smoke script | pass |

### Found and fixed

- `smoke-local.sh` and `inspector-test.sh` read `"source"` from the status JSON
  with a greedy pattern. The new fallback block has its own `"source"` key, so
  the smoke script reported `file` instead of `input`. Both scripts now ignore
  nested objects. The relay itself was correct.

### Limits

- Recorded from a looping replay of a real OBS capture, not yet from a live OBS
  with a dedicated fallback scene (that is the intended use).
- Race detector not run (needs a C compiler in this setup).
- Whether Twitch accepts a splice onto a recorded clip in a real session is
  still unproven (same status as before this session).

## 2026-11-25 (session 6): control page

### What was built

- A browser control page served by the relay itself (`internal/control/web`,
  embedded in the binary): narrow enough for an OBS custom browser dock (about
  240 px), usable on a phone. Charcoal/near-black, Twitch purple, fully rounded
  buttons (never white), plain-text title.
- One full-width Start/Stop button directly under the title. It controls the
  output, not OBS. The line under it states the mode: public, private test,
  or local test. Every status line names where the stream really goes (for
  example "Streaming to the local test receiver"); only a public session says
  just "Twitch". Starting or ending a public broadcast asks for confirmation.
- Shows only measured data: video format read from the stream's own HEVC
  header (profile, level, exact size), frame rate from timestamps, input and
  output bitrate, a two-minute bitrate history, delay against the budget,
  per-track flow (live audio and VOD audio shown separately), OBS / relay /
  destination status. Anything not measurable is shown as n/a.
- Exceptions only, no constant "ready" banner: fallback active (and why),
  reconnecting, input rejected, incompatible fallback clip, no fallback loaded,
  relay unreachable.
- "More" (collapsed): all track formats, buffers and drop counters, relay CPU
  and memory (from `/api/v1/system`), manual fallback switch, failover
  history, Twitch Inspector link.
- Relay status gained measured fields: per-track role/detail/age, input frame
  rate, median buffer latency, delay budget. New `media.ParseHEVCConfig`
  reads the picture size from the SPS.
- Login by the admin token (kept in session storage; "remember on this
  device" is opt-in). The API uses bearer tokens, not cookies, so there is no
  cross-site request risk. Content-Security-Policy for the page: own script and
  styles only, no inline code, no framing. The script never writes HTML.

### Tests (actually run)

| Check | Result |
|---|---|
| HEVC size reader on the real OBS header | 2560x1440, Main, level 5.0, 8-bit (an earlier guess of level 5.1 in my own test was wrong and was corrected from the header) |
| HEVC reader fuzz, 15 s; garbage inputs | no crash; errors on malformed input |
| Status tests (roles, frame rate, latency, per-track age, null when not measurable) | pass |
| Page tests: served with strict CSP, no inline script/style, no HTML-writing calls, channel list needs auth and exposes no key material | pass |
| Script syntax (Node) | parses |
| Real browser, relay replaying a real OBS capture, local fake destination | sign-in, wrong-token message (token not stored), Start/Stop, manual fallback with notice and return, More section with real values (HEVC Main L5.0 2560x1440, 59.4 fps, 9-10 Mbps, AAC-LC 48 kHz live + VOD), no horizontal scroll at dock width and at phone width (390 px), 46 px Start button |

### Found and fixed during the browser check

- In a local test the page said "Streaming to Twitch" while nothing went to
  Twitch. Wording now follows the mode (see above).
- A horizontal scrollbar at dock width (minimum width removed).

### Not built yet (shown as unavailable, not faked)

- Preview video (the button is disabled).
- OBS render/encode/network drop statistics via obs-websocket.
- Twitch OAuth login, per-user accounts, settings page (advanced timing
  offsets), fallback upload, hotkeys.
- Screenshots were not used as evidence this round: the screenshot tool hung
  twice, so checks were made on the page content and layout measurements.

## 2026-11-25 (session 5): bad-internet tests and fixes

### What was built

- `internal/netsim`: a local "bad internet" TCP forwarder (delay, jitter,
  speed cap, freeze-then-release-everything, abrupt cut; bounded bytes in
  flight so a stalled link pushes back on the sender). Loopback only.
- `internal/e2e`: the real relay + ingest server + a fake Twitch, with a
  synthetic OBS in front, run through netsim.
- `lsr-dev soak` / `scripts/soak-local.sh`: the relay as its own process,
  production-rate stream, random trouble, memory/CPU/queue sampling.
- `GET /api/v1/system` (authenticated): measured goroutines, heap, runtime
  memory and busy CPU time of the relay process; unavailable values are
  null.

### Defects found and fixed

1. **Slow connection not detected.** When the input link slowed to about 30%
   of the stream speed, video kept trickling in, so no "stall" was seen and
   the relay would have kept feeding Twitch a stream falling ever further
   behind. Fix (`inputhealth.go`): a frame released later than its schedule by
   more than the stall timeout marks the input as falling behind and
   switches to the fallback; the return requires the input to have been
   keeping up with real time over the last return-stable window (lag not
   growing; a catch-up burst counts as healthy).
2. **Destination congestion invisible and unbounded.** Large OS send
   buffers hid a stalled path to Twitch, and the output queue could hold
   about 26 s of video, leaving the stream permanently behind after a stall.
   Fix: 256 KiB TCP send buffer on the publishing connection; output backlog
   limit (`MaxOutputQueueBytes`, default 6 MiB, about 5 s at 9 Mbps): beyond
   it the stale backlog is discarded and the stream resumes at the next
   keyframe at the live edge. A stall longer than the 10 s write timeout
   reconnects (new RTMP session, same configuration).
3. Two flaws in my own test tools were caught and fixed along the way (a
   shutdown deadlock in netsim; a CPU figure that counted idle cores).

### Scenario results (actually run, all local)

| Scenario | Result |
|---|---|
| Jitter 40 ms + up to 120 ms, 12 s | no fallback; latency p95 740 ms (budget 600 ms + jitter) |
| Three 200 ms freezes | no fallback |
| 4 s freeze, then all old video at once | fallback, return, delay back to 620 ms, no stale video |
| Link at about 30% speed for 10 s | fallback, return, delay 620 ms (failed before the fix) |
| Twitch side frozen 8 s at 9 Mbps | one connection, backlog capped at 6.1 MiB, flushed once, delay 600 ms afterwards |
| Twitch side frozen 14 s at 9 Mbps | reconnects once, resumes, delay 600 ms, no protocol violations |

### Soak (10 minutes, relay as its own process, 9.6 Mbps, random trouble every 15-40 s)

- 19 trouble events (input jitter, freezes, slow link, cuts; Twitch-side
  freezes). Relay: 10 fallback activations, 10 silent audio frames inserted,
  2 dropped packets (audio overlaps at switches), 0 backlog flushes.
- **One continuous connection to the fake Twitch for the whole run, 91,119
  media messages, 0 protocol violations.**
- Memory: heap median 11.5 MiB (first minute) vs 14.4 MiB (last minute), max
  34 MiB (bursts after trouble); goroutines flat at 11-12; output queue max
  548 KiB.
- CPU: 0.2% of one core by the Go runtime's accounting; the operating system
  reported 0.76% of one core cumulative over the first 7.4 minutes, with a
  working set of 29.6 MiB (peak 49.6 MiB).
- Calm baselines (70-90 s): heap 12 MiB flat, 0.3% CPU, no events.

### Limits of this evidence

- Synthetic frames (structurally valid, not decodable); the real-encoder
  splice test remains the decode proof.
- 10 minutes only. The 6-24 h soak required by the plan has NOT been run.
- Windows only so far. The simulator shows application-visible trouble
  (delay, throttling, freezes, cuts); real packet loss is hidden by TCP.
  Windows buffers more than Linux on loopback, so the destination-stall
  tests use real-world volume; the Linux behaviour is untested.
- Whether Twitch tolerates the relay's switches, flushes and reconnects on a
  real stream is unproven.

## 2026-11-24 (session 4): audio continuity at switches

### Problem

At each source switch the audio of the two sources met at an arbitrary phase,
leaving a hole of 12.7 ms and 28.7 ms in the real-OBS splice test (measured
earlier), an audible dropout.

### Fix (`internal/relay/audiofill.go`)

- Per audio track, independently (live and VOD stay separate): a hole of one
  frame or more is filled with whole silent AAC frames; the new source's
  audio is moved by at most half a frame (10.7 ms at 48 kHz) onto a
  continuous frame grid; a frame overlapping the previous one by more than
  half a frame is dropped. Frames are never modified.
- The shift is per segment and recomputed from the video-aligned mapping at
  every switch, so it does not accumulate. Only AAC-LC mono/stereo is
  aligned; other formats keep the plain mapping.
- The silent frames were verified with FFmpeg to decode to exactly 1024
  zero samples per channel, with no decode errors.

### Results (actually run)

| Check | Before | After |
|---|---|---|
| Failover tests with an audio-continuity assertion (steps must be 19-24 ms) | failed: steps of 28 and 36 ms | pass (4 repeats) |
| Real NVENC splice test, audio timestamp steps outside 20-23 ms | 2 (34 ms, 50 ms) | **0** |
| Decode errors, video / live audio / VOD audio | 0 / 0 / 0 | 0 / 0 / 0 |
| Live/VOD separation | no bleed | no bleed |
| Silent frames inserted / dropped packets | n/a | 2 (1 per track) / 0 |
| A/V offset (beep minus flash) in segments after a switch | same as source (14-17 ms) | +9 ms in the fallback segment, -9 ms in the final segment |

**Trade-off:** the audio after a switch is shifted by up to 10.7 ms against
the video (measured +9 and -9 ms) in exchange for no dropout. That is well
below the commonly cited lip-sync detection threshold (about 45 ms), and it
resets at every switch. An "exact sync, silence only" mode (leaving holes
under one frame) is possible if the owner prefers it.

## 2026-11-24 (session 3): Enhanced Broadcasting config proxy

### Owner input

- Server-side transcoding is confirmed: the owner's last two real streams ran
  1440p with server-side transcoding (partner account).
- Private validation will use a Twitch Inspector bandwidth-test session. Real
  public validation comes later.

### Done

- **`internal/ebconfig`: GetClientConfiguration proxy.**
  - Handles relay-key authentication and swaps in the Twitch key on the
    server side.
  - In private-test mode it forces `?bandwidthtest=true`, exactly as OBS's own
    option does.
  - It forwards OBS's request body unchanged, so no hardware data is
    fabricated.
  - The response to OBS has its ingest rewritten to the relay and contains no
    Twitch credentials.
  - The cached configuration is reused while a session is active (OBS
    restart).
  - The publishing lock applies to the config upstream too: HTTPS is required
    unless the upstream is local.
- **Relay wiring:**
  - config fields `output.enhanced_broadcasting`, `output.config_url` and
    `ingest.public_url`;
  - endpoint `POST /api/v3/GetClientConfiguration`;
  - Start uses the negotiated target, and is refused if nothing has been
    negotiated.
- **Tools:**
  - `lsr-dev fakeconfig` (local stand-in for Twitch's config service);
  - the recorder reports query flags, never keys;
  - `scripts/obs-capture.ps1 -RelayConfigUrl` runs the portable OBS with the
    Twitch service, server Auto and `--config-url`.

### Tests (actually run)

| Check | Result |
|---|---|
| `internal/ebconfig` unit tests (key substitution, test flag, no credential leak, caching, lock, unknown key, error shape) | Pass |
| RTMPS publish to a local TLS server; untrusted certificate refused | Pass |
| `scripts/obs-relay-test.sh`: real portable OBS → relay proxy → fake config service; OBS → relay ingest → output → recorder | Pass. Config request forwarded with the key substituted; no output before Start; after Start the publish carried `clientConfigId`; 15 s of HEVC 1440p60 at 9.0 Mbps with 2 AAC tracks; installed OBS configuration unchanged |
| `scripts/inspector-test.sh` safety guards | Refuses without `LSR_CONFIRM_PRIVATE_TEST=yes`; refuses a key file inside the repository |

### Public-stream safety proof (added before the first Inspector test)

- **Code audit:** the only code that enables public mode is
  `publish.EffectivePolicy`. It needs `public_unlock: true` **and** the
  environment variable, and is forced off in test binaries and CI. Every
  shipped config, including `scripts/inspector-test.sh`, sets it to false.
- **End-to-end tests** at the receiving ingest server:
  - a private-test session always publishes with `bandwidthtest=true` exactly
    once, whatever key it started with, and `clientConfigId` survives;
  - a public start is refused under a private-test policy, and nothing
    connects.
- **Proxy hardening:** the proxy drops any query already on the upstream's
  temporary key and owns the query itself.
- **Mutation check:** with flag-forcing disabled in the lock, both safety
  tests fail; with it restored they pass.
- **Not provable from code:** whether Twitch treats a bandwidth-test
  Enhanced Broadcasting session as non-public. OBS's own bandwidth-test option
  uses the same mechanism, but this is unverified until the Inspector run.

### Rehearsal and readiness (before the first real Inspector run)

- Owner confirmed they have used Twitch bandwidth-test mode at 1440p before
  and it worked.
- `scripts/inspector-test.sh` now has stages (`short`/`full`) and a rehearsal
  mode. The rehearsal ran the full real code path with local fakes and
  passed: the test flag was present on both the configuration request and the
  publish connection, `clientConfigId` was present, and the installed OBS
  configuration was unchanged.
- Key file checks (shape only, never printed): one line, stream-key format,
  not in a cloud-synced folder.
- Owner asked for black video and silence only until the session is
  established to be a private test that viewers cannot see: the Inspector
  script now uses an empty OBS scene and a black, silent fallback clip. The
  rehearsal was repeated and passed; the relay output was decoded and is
  black and silent.
- `scripts/panic-stop.ps1` tested against a real local relay; a Desktop
  one-click wrapper was created (see the README's external-changes table).

### First real private test (stage `short`, black and silent)

- **Run:** 2026-11-24 about 23:28 local, about 25 s of test connection,
  stopped cleanly by the relay.
- **Relay side:** negotiation with Twitch accepted; the RTMPS publish with a
  real temporary key and `bandwidthtest=true` accepted; no relay warnings or
  errors; no stream-key pattern in any log; installed OBS configuration
  unchanged.
- **Owner observation:** the channel did not go live.
- **Twitch Inspector** (owner screenshot): the time window matches the relay
  log; stability "stable"; bitrate flat near 9,000 kbps; the RTMP metadata
  (2560x1440, 60 fps, HEVC, 9,000/192 kbps, 48 kHz stereo) matches the
  owner's real stream field for field, so OBS's metadata passed through
  unchanged. Broadcast Type/Format "N/A" (real stream: "Enhanced
  Broadcasting - Transcoded" / "live"); no source-tracks panel; Configuration
  Check "Incompatible" only for average bitrate too high (inference: test
  sessions are evaluated against ordinary-stream limits).
- **Not proven by a private test:** the transcoded classification, the live/
  VOD track layout as Twitch reports it, viewer playback.

### Second real private test: OBS stops, relay plays a black clip, OBS returns

- **Run:** 2026-11-24 about 23:37-23:39 local; one continuous test connection
  of about 1 min 44 s, black and silent, bandwidth-test flag on.
- **Relay record:** input at 23:37:50; OBS #1 closed 23:38:24; relay on the
  black fallback clip at 23:38:26 with the connection to Twitch unbroken; the
  16 s clip played 23 s (looped once, no drop); OBS #2 connected 23:38:49;
  relay back on live input 23:38:54 (5 s stability wait); OBS #2 ended and the
  relay stopped the connection 23:39:34. No relay warnings or errors; no
  stream-key pattern in any log; installed OBS configuration unchanged.
- **Owner observation:** the channel did not go live.
- **Twitch Inspector** (owner screenshot): window 23:37:51-23:39:35 matches the
  relay log; a single "stable (1.6 min)" event and no unstable/disconnect
  events at the OBS stop (23:38:24) or the switch back (23:38:54), so Twitch
  saw one uninterrupted stream. Broadcast Type/Format N/A; Configuration Check
  "Incompatible" for average bitrate too high. The bitrate graph was blank
  (cause unknown; it is blank in the direct test below too).
- **Owner's own direct test, no relay** (installed OBS, normal setup, about
  3 min): the same "Incompatible: average bitrate too high" verdict, same
  N/A fields, and a byte-identical RTMP metadata header (only the encoder
  version differs, 33.0.1 vs 33.0.3). The warning is therefore a property of
  Twitch test sessions, not of the relay, and the owner's video settings
  do not need to be reduced. The owner's real stream of 2026-11-23 scored
  "Excellent" at the same bitrate; whether the same holds through the relay
  on a real stream is unproven.

### How the two-part test works (stage `full`; needs owner approval for each run)

**`scripts/inspector-test.sh`:** a private Twitch Inspector test through the
relay (portable OBS, synthetic content).
- Covers negotiation, the private session, the OBS outage on fallback and the
  OBS return.
- Contacts Twitch with the owner's key.


## 2026-11-24 (session 2): real encoder validation

### Owner decisions

- The owner's OBS logs may be read locally, sanitized: done.
- Fallback clips are recorded through OBS: approved.
- License: no contact information and no personal or business details. The
  copyright line uses the public handle `LuunaVR`; LICENSE draft 0.2.
- Portable OBS may be downloaded into `.local/`: done (33.0.3, SHA-256
  verified against the release asset digest).

### Findings

- **Twitch's Enhanced Broadcasting config for the owner's account** (9/9 stream
  starts):
  - one track, NVENC HEVC 1440p60, CBR 9000 kbps, 2 B-frames, keyframe every
    2 s;
  - AAC 192 kbps live (track 0) and VOD (track 1);
  - this was despite OBS allowing 4 tracks / 20 Mbps, which is strong
    evidence of the server-side transcoding mode.

  See [feasibility.md §3](feasibility.md).
- **NVENC parameter sets (`hvcC`) are byte-identical across separate OBS
  launches.** This makes fallback clips recorded through OBS splice-compatible.

### Real-codec tests (actually run)

| Check | Result |
|---|---|
| Capture of real EB output (portable OBS, exact Twitch config, local recorder) | 1202 frames / 20 s, 60.00 fps, 9.05 Mbps, IDR every 2 s, 2 AAC tracks |
| Decode of capture (FFmpeg 6.0, elementary streams) | 0 errors; live track 440 Hz only, VOD track 880 Hz only |
| Relay splice test `scripts/real-splice-test.sh`: OBS → (crash) fallback clip from OBS → (reconnect, timestamps reset) OBS | 1 session; `hvcC` never changed; 1921 frames / 32.0 s (unbroken 60 fps); 0 dropped packets |
| Decode of relay output | **0 decode errors** across both splices |
| Live/VOD separation in relay output | No bleed in any segment |
| A/V sync (white flash vs 1 kHz beep, timestamp-placed) | Identical to source in every segment (14–17 ms); no drift after reconnect |
| Audio continuity at splices | Gaps of 12.7 ms and 28.7 ms; no overlaps. Silence insertion still to do |

### Incident: installed OBS profile file rewritten

During the **first** portable-OBS run, which failed to start because of a
wrongly formatted config override, OBS rewrote the installed, active
profile's `basic.ini` once:

- path: `%APPDATA%/obs-studio/basic/profiles/<active profile>/basic.ini`;
- it happened about 190 ms after the stream-start failure.

**What was checked afterwards:**
- Every setting read before the test is unchanged: video, audio, output, VOD
  track and Enhanced Broadcasting caps.
- No test values are present.
- The Twitch account token was not refreshed (expiry unchanged).
- No other file in the installed OBS configuration changed.
- Later runs did not touch it.

**What is unknown:**
- The cause was not determined. The OBS 33 portable path code appears
  correct, and only bundled modules were loaded.
- A byte-level comparison is impossible because no prior copy was taken.

**Mitigation:** `scripts/obs-capture.ps1` now fingerprints the installed OBS
configuration before and after every run and warns about any changed file,
by name only. All subsequent runs verified **unchanged**.

### Bugs and fixes this session

- **Clip trimming.** Fallback clips are trimmed to whole GOPs (they end just
  before the last IDR). A loop therefore never cuts a B-frame group, and the
  loop period equals the encoder's real timing.
- **Analysis method.** A/V analysis must place audio by timestamps.
  Concatenating decoded audio falsely showed a 41.7 ms shift after a splice;
  it came from two AAC frames that legitimately overlapped and were dropped.
  `lsr-dev extract` now writes per-frame timestamp sidecars.

### Open questions for the owner

1. OBS integration without a shortcut: verify that an `obs-luuna-relay`
   plugin can register its own service with the Enhanced Broadcasting config
   URL. The alternative is the `--config-url` shortcut (no install).
2. Confirm on your next real stream that viewers see lower quality options
   (Twitch transcodes).

### Next actions

1. Insert track-specific silent AAC frames to fill gaps of one frame or more
   at splices.
2. Formalize the A/V/tone analysis as a Go tool and a repeatable test.
3. EB config proxy (relay side of `--config-url` / plugin service) against a
   fake config server.
4. Fallback capture endpoint in the relay ("record BRB through OBS").
5. Network impairment and soak runs with real captures.


## 2026-11-24 — Phase 0 (scaffolding) and Phase 2 start (relay core)

### Done

- Feasibility research: [feasibility.md](feasibility.md).
- Project-local toolchain:
  - Go 1.27.4 downloaded by Go's toolchain mechanism into `.local/go`;
  - caches and temp files in `.local/go`;
  - `-trimpath` builds.
- Relay core in Go, standard library only:
  - RTMP client/server;
  - AMF0;
  - E-RTMP parser/builder;
  - channel engine with fallback switching;
  - ingest server with relay-key authentication;
  - control API;
  - development lock.
- Tooling:
  - synthetic encoder;
  - fake Twitch ingest;
  - `lsr-dev` utilities;
  - smoke test;
  - privacy scanner with Gitleaks 8.30.1 (pinned, checksum verified, in
    `.local/tools`);
  - cleanup scripts (dry run by default).
- Container and CI drafts:
  - `Dockerfile`, `compose.yaml` (base images pinned by digest);
  - `.github/workflows/ci.yml` (actions pinned by SHA). Not yet run.

### Test results (actually run)

| Check | Result |
|---|---|
| `go vet ./...` | Pass |
| `go test ./...` (11 relay integration tests incl. production timings, plus rtmp/media/amf0/publish/ingest/control/privacy unit tests) | Pass, repeated 3× without flakes |
| Fuzzing, 20 s each (`FuzzChunkReader`, `FuzzParse`, `FuzzDecode`) | No crashes |
| `scripts/smoke-local.sh` (real binaries) | Pass: no output before Start; 401 on bad token; input → fallback → input; 1 session; 0 violations; clean stop |
| `scripts/privacy-scan.sh` | Pass: 0 project findings, Gitleaks no leaks, after fixing 4 findings in our own code (2 genuine wording issues, 2 false positives fixed by restructuring code or refining a rule, no broad allowlists) |
| Cleanup scripts (sh and ps1) | Dry run verified; `--apply` not exercised |
| Docker build / Compose | **Not run**: Docker daemon not running; not started without need |
| Race detector | **Not run** locally (needs cgo). Planned in CI/Linux container |

**Measured continuity (synthetic, 60 fps):**
- Worst presentation gap across input → fallback → input splices:
  - 17 ms without B-frames;
  - 18 ms with B-frames.
- That is one frame plus millisecond rounding. Tests now fail on any gap
  above 20 ms.

### Bugs found and fixed

1. **Return-from-fallback livelock** when the keyframe interval equals the
   delay budget (2 s / 2 s).
   - Unit tests missed it; the end-to-end smoke run exposed it.
   - Fixed by selecting the oldest due IDR.
   - Regression test: `TestReturnWithProductionTimings`.
2. **Presentation holes when cutting B-frame streams** (found as a 1-in-3
   flaky run).
   - Cause: ending a segment right after a reordered P-frame leaves the
     display slots of its B-frames empty.
   - Fix: segments now end only at presentation-complete points. When the
     input stalls, trailing incomplete frames are dropped. For manual and
     return switches, the relay waits for the mini-GOP to complete.
   - A/B measurement: 33 ms hole without the fix, 18 ms with it, over 6 runs
     each.
   - The test harness also now ignores the not-yet-complete live tail of a
     mid-stream snapshot.

### Open questions for the owner (superseded by session 2)

1. Share the `encoder_configurations`/`audio_configurations` excerpt from a
   recent OBS log (`Go live response data`, key masked). This reveals the
   real track ladder and likely the server-transcode mode.
2. Approve `--config-url` (dedicated OBS shortcut) as the OBS integration
   method.
3. Confirm recording the fallback through OBS as the primary clip method.
4. Licence decisions (see LICENSE draft header).
5. Permission to download a portable OBS into `.local/` for isolated
   capture tests (no change to the installed OBS).

### External changes

None. See README "External files, system changes and cleanup".

### Next actions

1. Real-encoder captures:
   - record OBS EB output to FLV against the local relay (portable OBS,
     pending approval);
   - verify splices decode with FFmpeg;
   - verify NVENC parameter-set stability across restarts.
2. Audio:
   - per-track silence insertion at splices;
   - decoded tone/sync-marker verification.
3. Fallback capture endpoint ("record BRB scene through OBS") and clip
   validation report.
4. EB config proxy against a fake config server; caching across OBS
   restarts.
5. Network impairment and long soak harness; CPU/RAM/bandwidth measurement.
6. Web UI + OBS browser dock; then auth (Twitch OAuth), TLS, multi-user.

Owner feedback: the sign-in glow brighter and centred behind the card with a faster breath (4 s); notes wait half a second, fade in over a quarter of a second and follow the cursor (up and to the right of it). Done in `base.css`, `dashboard.css` and `common.js`.

Owner feedback: keep a picture and a video at the same time, do not delete them when Black Screen is chosen, and keep uploads in storage (the demo had been wiping its data at every start, which is why the same video was uploaded again and again; the real server keeps `data_dir` on its volume). Done: uploads are kept whichever fallback is in use (`SavedImage`/`SavedVideo` in the status, `?use=saved` to use one again, `DELETE ...?kind=image|video` to delete one, `DELETE` alone drops only the clip in use); the Fallback tab marks them Saved and has separate Delete Image, Delete Video and Delete Recording buttons; `scripts/ui-demo.sh` now keeps its data, the key that locks the Twitch login and its token between runs (`LSR_DEMO_FRESH=1` starts clean). Tested: the relay (kept across black, used again, deleted by kind, regenerated for new encoder settings), the API, the tab with a fake page. Not tested: in a real browser.

Owner request: use the Config Override on the Custom service instead of the launch option. Built: `ebconfig.Prepare`/`Ensure` (the relay makes the configuration request itself and answers with its own address and the relay key), `GET /api/v1/channels/{id}/obs-settings`, and the Connections tab steps for Enhanced Broadcasting (Custom, Multitrack Video, Config Override, choose the video size and frame rate, Make Settings, copy the JSON). The demo's real-Twitch channel now has `enhanced_broadcasting` on. Tested with fakes and fake pages; not with a real OBS yet. Open questions for the first real run: whether Twitch accepts the stream with the relay's own `config_id`, the stream's tracks (no VOD track), and AMD/Intel/software encoders (the template is NVIDIA).

Owner report from the first real OBS run: "Output burst" notes every few seconds and a very wavy bitrate chart compared with the replayed capture. Finding: the second-by-second input from OBS alternates (about 7 then 11 Mbps), each heavy second holding a keyframe (every 2 s, large on real screen content); output follows the input in the same second with 0 queued and 0 dropped, so the relay is not adding it. Done: the chart, the big numbers and the status use a trailing two-second average (one GOP), while the per-second values stay for the input limit and the burst notes; a burst that came in with the input is now said once per session as OBS's own instead of at every keyframe. Not done: smoothing the stream itself (the frames go out as they arrive).

Owner decisions on the server: reliable network (a mainstream VPS provider; none that needs identity documents), uncommon ports, no 80/443, one wildcard certificate so the host name is not in the public logs, DNS at Porkbun. Done in the repository (nothing run on a real server): `deploy/Dockerfile.caddy` (Caddy with the Porkbun DNS plugin), a wildcard Caddyfile that serves only the exact host and closes anything else, compose with the two chosen ports and no 80/443, `env.example`, `relay.example.json`, the deploy workflow's SSH port variable, the rtmps port answering only a client that asks for its name, and the deployment guide with Porkbun and SSH steps and a "shows nothing to a scanner" check list. Checked locally with Caddy 2.11 and an internal certificate: the right host is served, another name under the zone gets an empty reply, a connection by address and a name outside the zone fail the handshake, nothing listens on 80 or 443. Not tested: the DNS challenge (needs the real Porkbun key), the plugin build, OBS asking for the host name on rtmps.

First real server (a VPS with 2 vCPU / 2 GB, Ubuntu 26.04 LTS): set up over SSH with `deploy/server-setup.sh`; SSH on an uncommon port, key-only, root login off, only three ports open, fail2ban. Built both images on the server, started the stack, and Caddy got a real Let's Encrypt wildcard certificate for `*.example.net` through Porkbun's DNS (no port 80 or 443). Checked from outside: the dashboard answers for the right name only, the rtmps port shows its certificate only to a client that asks for the right name, and ports 80, 443 and 22 are closed. Three deployment bugs found and fixed on the way: `docker compose` was never told the file is `compose.prod.yaml` (now `COMPOSE_FILE`), the Caddy program refused to start without its file capability once all capabilities were dropped, and Caddy's certificate files were readable by root only so the relay could never read them for rtmps (Caddy now runs as the relay's user 10001 after a one-time `caddy-init` hands it the volumes). Not yet tested: Twitch sign-in on the new address, a real OBS to the server, a private test to Twitch, and a reboot of the server.

Owner decision: pressing Stop Streaming in OBS ends the broadcast too, once the remaining buffered frames are out (stop and start in OBS never fixed a freezing OBS anyway). Done: the ingest tells the channel when the encoder ended the stream on purpose (`ErrUnpublished`, so `IngestHandle.CloseClean`), and the relay then lets the buffer drain and ends the session with the reason "OBS stopped the stream" instead of starting the fallback; before it is live (connecting or reconnecting) it ends at once. A crash, a freeze or a lost connection sends no end-of-stream message, so those still go to the fallback. Tested with the test encoder (clean stop ends the session after the buffer is out; a lost connection still uses the fallback). Not tested: with a real OBS (does it send the end-of-stream message on Stop Streaming; the event "OBS stopped the stream" in the log will show it).

Owner report: the preview was about 0.5 fps. Measured on the server: the preview stream was correct (480p, 30 fps) but FFmpeg produced only about 0.7 s of video per second, so the page kept falling behind and jumping to live (a slideshow). Cause: decoding the full 1440p60 HEVC stream in software costs about 1.5 cores on a 2-core shared server, and `-flags low_delay` kept the decoder to one thread. Done: the preview decoder now skips frames nothing else depends on (`-skip_frame noref`: the B-frames of an encoder such as NVENC; about 20 distinct pictures a second instead of 60; never corrupts the picture, unlike `bidir`, which broke a test stream whose B-frames are references), `low_delay` is gone, and FFmpeg runs under `nice -n 15` so a preview cannot take CPU from the live stream. Measured on a real OBS capture: CPU time for 20 s of video 15.4 s -> 7.5 s. Not tested: the new preview on the server under a live stream (the update is built and waiting for the owner to stop the stream).

Owner request: Start Streaming in OBS should start the broadcast too. Done: a Start With OBS setting (Advanced tab, API `startWithObs`, default on). When an OBS connection has a usable stream, nothing is running and the setting is on, the channel calls its `AutoStart` (the same as Start with the channel's target, so the publishing lock and the test-broadcast mode apply as for a start by hand): once per OBS connection, retried every second for up to 90 s (the fallback may still be being prepared), recorded in the events ("started with OBS" or "could not start with OBS: ..."). A Stop on the dashboard while the same OBS connection goes on is not undone. Tested with the test encoder (starts by itself; not started again after Stop; not started with the setting off; Start by hand still works; a channel with no auto-start stays idle). Not tested with a real OBS and Twitch yet.

Owner report: changing the buffer on the Advanced tab put it back to 2 s. Cause (in the page, not the relay): the sliders saved through `A.act`, which redraws the page first, and the redraw puts the slider back to the saved value before the save read it, so 2 s was sent every time (the relay's log showed "buffer 2s" for each attempt). The Max Fallback Time and frame-loss sliders had the same pattern. Fixed by reading the value when the slider is released, before the redraw. The page test's fake `act` now redraws first like the real one (the old page fails it, the new one passes).

Owner request: a setting to raise the minimum time before the stream switches back from the fallback, changeable during a live stream (a connection that drops and returns every 10 s; "do not restore for 30 minutes"). Done: `minFallbackSeconds` in the settings (0 to 3600 s, default 0 = the existing rules), a Minimum Fallback Time slider on the Fallback tab (Default, 30 s, 1, 2, 5, 10, 15, 30 min, 1 hour), applied at once to a hold already under way. The relay will not switch back to OBS while the time since it switched to the fallback is under the setting (`runFallback`), whatever caused the switch; while it holds the stream and OBS looks fine, the outage countdown does not run (OBS is not away), and the status reports `fallbackHold` (the dashboard and the dock say "OBS is back, staying on the fallback for m:ss more"). Tested: the hold keeps the fallback after OBS is back and ends on time, changing it mid-hold releases at once, a hold is not an outage, the limits; the slider with the redraw-first `act`. Not tested with a real OBS.

Owner correction: the Minimum Fallback Time must not offer anything under 5 minutes or over 60, and must say what Default is. Done: the setting is 0 (Default: it switches back about 10 s after OBS is stable) or 300 to 3600 s, the relay refuses anything else (a saved value from before the limits goes back to Default without discarding the other settings), and the slider runs Default, then 5 to 60 minutes in 5 minute steps, with Default labelled "Default: about 10 s" and a line under it that says so.

Owner request: sound in an uploaded video fallback. Done: `fallbackgen.videoAudio` converts the video's first sound track to AAC-LC at each reference audio track's sample rate and channel count (the stream's own AudioSpecificConfig, checked against the ADTS headers), cuts or pads it with silence to the exact loop length, fades 30 ms at both ends so the loop does not click, drops the encoder's priming frame (lip sync), and `writeClip` uses those frames instead of the silent one. No sound, a stream whose audio is not AAC-LC mono/stereo, or a failed audio step leaves silence and never refuses the video (`Info.VideoSound`). Black screen and picture stay silent. Tested with a real 440 Hz test video: 188 frames, none silent, middle -24 dB, ends -33/-59 dB (faded), decodes cleanly in the stream's format; a video without sound stays silent. Not tested: a long video on the server, or heard on a real stream.

Owner request: no fixed lengths for Record Video, up to 60 seconds; an uploaded video only checked for size and length; and a preview of the uploaded or recorded fallback. Done: recording takes any whole number of seconds from 1 to 60 (was 15 to 120, offered as 15/30/60): `MaxRecordSeconds` 60, `defaultMinClip` 1, a slider in the Record Video window (limits from `recordingMinSeconds` and `recordingMaxSeconds`); it still ends at the first keyframe after the length, so it can run a little longer. Video upload keeps its checks of file size (100 MB) and length (60 s, a longer one is refused, never cut) with clear messages; the picture size and frame rate caps (4096 x 2304, 120 fps) stay as protection for the relay's two shared CPUs. New: `GET /channels/{id}/preview?source=fallback` and a Preview Fallback button under the choices on the Fallback tab (shown for the choice in use, not while recording): `OpenFallbackPreview` plays the fallback clip whatever OBS and the stream are doing (`PreviewFeed.Chosen`: not moved when OBS connects or the stream starts, ended when the clip is replaced or deleted). It is video only, like every preview. A saved picture or video that is not in use has no prepared clip to show (only the uploaded file is kept), so it is previewed once chosen. Tested: Go tests for the fallback feed (stays while OBS is live, ends on replacement), the control query and its errors, recording limits; page tests for the slider and the button. Not seen in a real browser yet.

Owner request: an option to play the fallback video to its end even when the streamer's internet is back (default off, Advanced tab). Done: setting `finishFallbackVideo` (Advanced tab, "Finish Fallback Video", On/Off, default Off, changeable while live). When OBS is ready to take over while a recorded, uploaded or configured video is the fallback, the run that is playing is played to its end before the stream goes back (`segment.finishing`/`finishLoop` in `runFallback`); OBS returning half-way waits for the rest, and if OBS drops again the wait starts over later. A black screen or a picture is never held (nothing to finish), the minimum fallback time still applies on top, and turning the setting off releases at once. While waiting the outage countdown does not run (OBS is there), and `fallbackHold` carries `kind: "video"` with the seconds left (the dashboard alert and the dock say "OBS is back, finishing the fallback video"). Known limit: after the end the switch needs a keyframe of OBS's stream, so the first moments of the video's next run can show before the cut (usually under the buffer plus a keyframe interval). Tested: waits for a 7 s video with OBS back after a stall and goes back only after the end, off goes back at once, black is not held, uploaded video is held and turning it off releases, no outage countdown while waiting; the Advanced switch. Not tested with a real OBS.

Owner requests: sound in the preview, and downloading the uploaded video. Done: (1) the preview carries the stream's sound: the feed now has the first AAC-LC audio track from the input, the outgoing stream or the fallback clip, starting with the first picture; FFmpeg gets it as ADTS over a loopback connection and copies it into the same 480p MP4 (no decoding), `X-Codec` becomes `avc1...,mp4a.40.2`, and the window plays it with a Sound On / Off button (a browser that refuses sound starts muted). (2) `GET /channels/{id}/fallback/video` downloads the uploaded video as it was uploaded, for the owner once every 10 minutes per channel and for administrators without limit; the credential is read from the Authorization header only (no link works for anybody else, dock links are refused), an interrupted download is given back, range requests are not special-cased; a Download Video button in the Video panel fetches it with the header and saves it from memory. Tested: the real OBS capture through the converter gives h264 480p plus AAC 48 kHz stereo, sound frames start with the picture and keep order; limits (10 minutes, per channel, admin unlimited, others refused, a credential in the address ignored, a dock link refused, nothing uploaded costs no turn), the page (button, header, saved name, 429 message), the Sound button including a browser refusing sound. Not tested: listening in a real browser, or the audio and picture staying in step for a long preview (a few seconds only), or a real 100 MB download.

Owner report: uploading a 23.6 MB, 39 s, 1440p 24 fps MP4 said "something went wrong". Two causes found on the server. (1) The proxy (`deploy/Caddyfile`) refused every request body over 22 MB (`request_body max_size`), a limit made for pictures: the video upload now has its own limit (101 MiB, the relay's own limit is 100 MiB) and everything else keeps 22 MB; Caddy was reloaded on the server (the file is not part of the image). A 30 MB picture still gets 413. (2) After that the preparation ran into the five minute limit: measured on the server, x265 at 1440p60 runs at about 18 pictures a second on its two shared cores with the plain settings (about 8 with the reference's own parameters), so a 60 s video needs the better part of ten minutes. The limits are now 20 minutes (the generator) and 22 (the relay), the encoder and the other FFmpeg runs go through `nice -n 10` (where there is `nice`) so a live stream is not slowed, and the page says a long video can take 10 minutes or more. Measured: this file (39 s, 1440p 24 fps with sound, stream 60 fps) was prepared in 6 min 35 s on the server and installed (40.0 s, 52.9 MB), so about 11 s of work per second of video; a 60 s video would need about 11 minutes.

Owner report: the preview stayed on "Loading Preview" (server-15). Cause, reproduced in a real Chromium (Edge, headless, the page's own append loop): with the sound added, FFmpeg wrote the MP4 header before it had the AAC AudioSpecificConfig (the AAC filter only finds it in the first packet), so the audio track in the header had no decoder specific info; FFmpeg's own decoder does not mind, but the browser rejects the first append (`CHUNK_DEMUXER_ERROR_APPEND_FAILED`) and the page never gets a picture. A preview from the server decoded fine with ffmpeg, which is why it looked like it worked. Fix: `-movflags +delay_moov` when there is sound (the header is written once the first packets are in); the test now fails if the header's esds has no decoder specific info; checked in Edge: the buffered range grows steadily with picture and sound. Not deployed at the time of writing: the owner was live on the server (a deploy restarts the relay).

Owner correction: two audio tracks are required (live mix and a separate VOD mix); the stream showed only one. Cause, found in the settings the relay hands OBS: the request template sent `vod_track_audio: false` (an earlier assumption that a Custom service has no VOD track), so the service's answer had `audio_configurations.vod: []` and OBS sent only the live track. Fixed: the template asks for the VOD track, so the answer carries a live and a VOD audio configuration; the OBS steps on the Connections tab now include the one hidden OBS option the Custom service needs (`EnableCustomServerVodTrack=true` under `[General]` in user.ini, as `scripts/obs-capture.ps1` already does). The fallback already writes the same sound to every audio track of the reference. Needs, after it is deployed: copy the new JSON into OBS's Config Override box, start OBS with the ini line, and look at the tracks on the Advanced tab (expect audio/0 Live Audio and audio/1). Not tested with a real OBS.

Owner correction: no hidden OBS options or launch flags, everything must be done in OBS's own settings. The `user.ini` step I added for the VOD track is removed. Read the OBS 33.0.3 source: for the `rtmp_custom` service OBS only creates a VOD mixer track when `EnableCustomServerVodTrack` is set in user.ini, but for the Twitch service (`rtmp_common`) the VOD track follows the "Twitch VOD Track" checkbox that OBS shows in Settings, Output (Advanced), and the server box has a "Specify Custom Server..." entry that OBS passes on as `using_custom_server` (with the Config Override JSON the multitrack start never calls Twitch). The steps on the Connections tab now say: Service Twitch, Server Specify Custom Server... with the relay address, the relay key, Enable Multitrack Video and Config Override with the pasted JSON, and Twitch VOD Track ticked in the Output settings. Not tested with a real OBS: whether the key typed under the Twitch service is sent to the relay unchanged, and that two audio tracks arrive (check the tracks on the Advanced tab).

Owner decisions (design agreed): negotiation must stay between OBS and Twitch (the pasted static JSON goes stale), no hidden OBS options, two audio tracks, two people in one home must work, no IP-only trust. Built: the Twitch service with Specify Custom Server and the key in the address (`rtmps://host:port/app/<relay key>`: the ingest takes the key from the stream name or the second part of the application name, and keeps Twitch's own credential from the stream name to publish on with, `ebconfig.ForwardKey`); `internal/addrapprove` and the approval of new addresses (refused and recorded as a request; the owner approves or denies on the Connections tab under OBS Addresses, each address blurred until clicked with how long ago it asked, tries and the OBS version; per channel, 5 approved and 5 waiting at most, 24 h for a request, 30 days of use for an approved address, IPv6 by /64; `GET/POST/DELETE /channels/{id}/addresses`, `pendingAddresses` in the status and a dashboard alert; `ingest.require_address_approval`, default true, `addresses.json` in the data dir); the Connections steps rewritten (Twitch service, Connect Account, Specify Custom Server, Enhanced Broadcasting, Twitch VOD Track) and the pasted-settings step removed; the log line of a refused publish no longer shows any part of the address path. Tested: the store (approval, per channel, IPv6, expiry, bounds, restart), the ingest (unapproved refused and recorded, approved accepted, key in the address, credential kept, wrong key refused without a request, nothing secret in the log), the API (owner, other streamer, dock, admin, limits, status count), the page with fake DOM. Not tested with a real OBS or Twitch: that OBS sends the stream name and path as expected, that Twitch accepts the forwarded credential from the relay, reconnects, several video tracks (parked by the owner: needed later for people without server-side encoding).

Owner feedback on the Connections tab: one list for connection requests and approved addresses (requests first, five of each at most), no OBS Link card: the address (or server and key), the requests and the dock link sit inside the Getting Started steps they belong to, and the steps say where to go and what to set (Settings, then Stream; Specify Custom Server; Output Mode Advanced; Docks, Custom Browser Docks). Twitch compact on the left, Getting Started on the right. The header: the title in the middle, the chips on the left and the account menu on the right, lined up with the panels below. One version number, 0.1.0 (default in `main.go` and the Dockerfile; no more server-N labels), shown as "Version 0.1.0" in the footer. The OBS dock answers a waiting request with a full-cover prompt.

Owner report: choosing the uploaded video again after the black screen prepared it again ("Preparing your video", minutes), because only the clip in use was kept. Fixed: a prepared picture or video is kept next to its upload (`prepared-<kind>.flv` and `.json` with the encoder settings' key, the padding and the upload's hash) and loaded at once when chosen again while it still fits; it is prepared again only when the encoder settings, the padding or the upload changed, and it is deleted with the upload. Tested: black screen and back makes no new preparation, other encoder settings do, a new upload replaces it, deleting the video removes it. The video already on the server was prepared before this existed, so its next choice prepares it once more (about seven minutes) and is then kept.

Owner feedback on the Fallback tab: clicking Black Screen, Image or Video activated them (and a video came back as "Preparing" every time), no "Saved" mark, an Active button, quicker switching. Done: every prepared clip, black screen included, is kept (`prepared-<kind>.flv/.json`) and switching to a kept one loads it at once (`Generation.Cached`, the page says "Switching"); an upload is prepared and kept without touching the fallback in use (`PrepareGeneration`); the choices only look at a card, and **Make Active** switches (a recording in use still asks first); the Saved pill is gone; `fallback.readyBlack/readyImage/readyVideo` in the status. Tested: upload prepares without switching, switching is instant and calls no generator, black screen kept, new settings prepare again, delete removes the kept clip; the page.

Owner question: is a 480p made for the fallback preview so it is not converted on the fly later? It was not. Done: when a clip is prepared or recorded the 480p preview (H.264 and the sound, fragmented MP4) is made once in the background (`preview.BuildClipPreview`, called through `Config.ClipReady`) and kept as `preview-<source>.mp4`; watching the fallback plays the file (the first seconds at once). A clip without a copy is converted live and its copy is asked for. Checked: an 8 s 1440p60 clip becomes a 480p file with sound in about 0.6 s on the development PC, the file decodes as h264 480p plus AAC and a real Chromium buffers it steadily; the relay tells the maker when a clip is prepared and drops a deleted upload's copy.

Owner decision: a video's sound is converted to whatever audio format the stream uses, never silently muted. Done: AAC-LC from mono up to 5.1 (was mono and stereo) is made from the video's sound; for an audio format that cannot be made (HE-AAC, 7.1) a video with sound is refused at once, before the encode, with a message naming the stream's audio; a sound that cannot be converted also refuses the video. A video with no sound still keeps silence. Tested: which formats are supported, the early refusal, stereo converted to 5.1 and decoded as 5.1. Real OBS sends AAC-LC stereo to Twitch, so in practice the refusal does not arise.

Version 0.2.0. Owner requests: the dock's bitrate chart refreshed every 3 seconds, too slow (5 fps or more, mind OBS). Done: the relay takes the rate of every 200 ms and shows the average of the last five (one second: steady, a keyframe does not make it jump) renewed five times a second (`Channel.LiveRates`, atomics, no wait for the channel loop); `GET /channels/{id}/rates` answers with about 40 bytes and is not cached; the dock asks for it every 200 ms while it is visible (one request at a time, a 1.5 s timeout), keeps a minute of it in a ring seeded from the history and redraws the small chart and the two numbers at that pace. A chart redrawn five times a second and a tiny request cost OBS and the server next to nothing. Also found: the relay showed 59.4 fps for a 60 fps stream because the frame rate was the mean of the middle half of the sorted timestamp gaps (whole milliseconds: 16 and 17, two thirds of them 17, so the middle half held too many 17s: 16.84 ms); it is now the mean of the gaps near the usual one (16.67 ms, 60.0 fps), which also makes the output frame duration exact. Tested: the rate for 24, 30, 59.94, 60 and 144 fps with whole millisecond timestamps and with a stall, the live rate changes at least three times in 0.9 s, the endpoint. Version policy (owner): minor for a new feature, patch for fixes, layout changes and rewording, major only with explicit permission; the commit type does not decide it.

Version 0.2.1. Owner feedback on the dock: the chart was not smooth and still stuttery, and the right margin was wider than the left. Cause: the one second average still rippled with the 2 second keyframe interval (a visible wave), and the chart stepped one point to the left five times a second. Done: the live rate is the average of ten 200 ms steps (two seconds, one keyframe interval, so the ripple cancels), each arriving value is smoothed a little more (time constant 0.7 s), and the chart is drawn about thirty times a second with every value placed by the time it arrived, so the line slides continuously; the scale eases instead of jumping; the line runs on to the right edge; nothing is drawn while the dock is hidden. The wider right margin was the strip the page keeps free for a scrollbar (`scrollbar-gutter: stable` in the base style): the dock does not keep it any more. Checked with a picture of the chart drawn from synthetic data; the motion itself is for the owner to judge in OBS.

Version 0.2.2. Owner feedback: the two numbers under the dock chart changed five times a second. Done: each is smoothed over a few seconds (time constant 2.5 s) and the text is written once a second; the chart keeps its own faster smoothing.

Version 0.2.3. (1) Owner saw the fallback video start over for about a second before the switch back to OBS (logs: 1.2 s and 0.3 s of the next run). Cause: with Finish Fallback Video the switch back can only be made at one of OBS's keyframes that is due (up to a keyframe interval, 2 s, after the video ends), and the clip kept playing, so it wrapped to its start meanwhile. Done (owner chose it): once the video has played to its end and OBS is ready, nothing more is sent until the switch (the viewers see its last picture, `Channel.videoFinished`); after 6 s without a switch (no keyframe) the video plays again instead of freezing (`maxVideoHold`); if OBS drops again the hold is forgotten. Tested: while the switch waits, none of the video's next run is sent (the test fails without the hold). (2) GitHub CI had failed on every push since the preview got sound: `go test -race` reported a data race in the preview, `exec.Cmd.Wait` called from two goroutines (the stop and the end of FFmpeg's output); both now share one Wait (`sync.Once`). Not run with -race here (no cgo on this PC), so GitHub's run is the check. (3) The dock's two numbers are smoothed (see 0.2.2).

