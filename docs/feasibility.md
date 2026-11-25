# Feasibility report

Status: research complete for Phase 1, except for one open item (marked
**UNVERIFIED** below). Last updated 2026-11-24.

Evidence labels:

- **[doc]**: official documentation
- **[src]**: upstream source code at the cited path
- **[community]**: public reports
- **[tested]**: measured in this repository
- **[inference]**: reasoning not yet proven

## 1. Summary

| Requirement | Verdict | Key evidence |
|---|---|---|
| Twitch Enhanced Broadcasting (EB) through a relay | Config proxy implemented; proven locally with the real OBS code path (`--config-url`) | OBS `--config-url` + Twitch service with Auto server [src]; IVS multitrack ingest spec [doc] |
| Native 1440p60 HEVC 9000 kbps | Feasible as passthrough; Twitch issues the ladder | HEVC on Twitch only via EB [src: services.json]; reports of TEB 1440p60 HEVC CBR 9000 [community] |
| Twitch server-side transcoding with EB | **Confirmed** (owner's account: real streams ran 1440p with server-side transcoding, per owner) | OBS requested up to 4 tracks / 20 Mbps; Twitch returned exactly **one** 1440p60 HEVC 9000 kbps track in all 9 recorded stream starts [tested, owner's OBS logs]. Viewer quality options still to be confirmed on a real stream |
| Distinct live/VOD audio | Feasible | OBS sends the live mix as audio track 0 and the VOD mix as E-RTMP audio track 1 [src]; relay passes both through unchanged [tested, synthetic] |
| Seamless encoded failover, no continuous re-encode | Proven locally with real NVENC output; Twitch acceptance unverified | IVS disconnects on track/codec/resolution/fps/bitrate change, unaligned IDRs or missing BPM SEI [doc]; byte-identical decoder configuration avoids mid-stream sequence-header changes [inference + tested locally] |
| Freeze-last-frame without encoder | Feasible in principle, constrained by IVS rules | All-skip HEVC P-slices can be synthesized [inference, spec-based]; conflicts with IDR cadence/bitrate checks beyond about 1 keyframe interval |
| Private test without going public | Partially: `?bandwidthtest=true` path exists, EB behaviour unverified | OBS appends it; IVS docs allow extra query arguments next to `clientConfigId` [src, doc] |
| OBS dock + preview | Feasible: browser dock for controls; native GPL plugin for HEVC preview | OBS CEF HEVC playback unverified; native plugin can reuse OBS's hardware decoder [src] |

## 2. How Twitch Enhanced Broadcasting works

Twitch EB is Twitch's deployment of Amazon IVS *multitrack video*. The
relay's own request contains `service: "IVS"`.

1. **Configuration request.** On Start Streaming, OBS POSTs to
   `https://ingest.twitch.tv/api/v3/GetClientConfiguration` [src: `plugins/rtmp-services/data/services.json`].
   - The body has `schema_version` `2025-01-25`, `authentication` (the
     stream key) and `client` (`name`, `version`, `supported_codecs` ⊆
     {h264, h265, av1}).
   - It also has `capabilities`: CPU, memory, GPU model/vendor/driver, OS,
     and gaming features.
   - `preferences` covers `maximum_aggregate_bitrate`,
     `maximum_video_tracks`, `vod_track_audio`, audio settings and
     `canvases[]` [src: `frontend/utility/GoLiveAPI_PostData.cpp`,
     `frontend/models/multitrack-video.hpp`].
2. **Configuration response.** The response carries:
   - `meta.config_id`;
   - `ingest_endpoints[]` (`protocol`, `url_template`, optional
     `authentication`);
   - `encoder_configurations[]` (OBS encoder ID, resolution, frame rate,
     encoder `settings` including bitrate, keyframe interval and B-frames);
   - `audio_configurations{live[], vod[]}`.

   OBS must encode exactly what Twitch returns.
3. **Ingest connection.** OBS connects to the endpoint. The stream key gains
   `?clientConfigId=<config_id>`, and any query already in the user's key
   (for example `bandwidthtest`) is preserved [src:
   `frontend/utility/MultitrackVideoOutput.cpp` `create_service()`].
4. **Wire format** [src: `plugins/obs-outputs/rtmp-stream.c`, `flv-mux.c`].
   It matches the IVS integration guide [doc].
   - **Video track 0:**
     - HEVC/AV1 is sent in an Enhanced RTMP extended header (FourCC
       `hvc1`/`av01`).
     - H.264 is sent as legacy FLV.
   - **Video tracks > 0:** `Multitrack` + `OneTrack` with a one-byte track
     ID.
   - **Audio track 0:** legacy AAC.
   - **Audio tracks > 0:** ExAudio `Multitrack`/`OneTrack` `mp4a`.
   - **Audio mapping:** live mixes come first, VOD mixes after. The
     response's `track_id` is not used on the wire.
   - **Older VOD track method:** the AMF `additionalMedia` VOD-track mechanism
     was removed in OBS 30.2.
   - **Timestamps:** FLV millisecond timestamps. ModEx/TimestampOffsetNano is
     not used.
   - **BPM SEI:** OBS injects BPM (broadcast performance metrics) SEI before
     every IDR.
5. **Reconnect and stop.**
   - On an automatic reconnect, OBS reuses the same config and
     `clientConfigId`; it does not re-query.
   - Stop/Start performs a fresh request and gets a new `config_id`.
   - The IVS guide recommends re-querying if a connection is refused
     immediately after publish [src: `libobs/obs-output.c`; doc].
6. **IVS ingest enforcement** [doc: IVS multitrack software integration guide].
   Ingest disconnects the client, at start or mid-stream, if any of these
   change: number of tracks, or any track's codec, resolution, frame rate
   or bitrate. It also disconnects if IDRs are not aligned across tracks,
   or if BPM SEI does not precede every IDR on every track.
   - HEVC requires fMP4 packaging downstream.
   - Multitrack channels are transmuxed (not transcoded) by IVS. How
     Twitch's partner server-side transcoding interacts with this is the
     open item below.

### Hooking the relay in (recommended): `--config-url`

OBS 30.2+ accepts the command-line argument `--config-url <url>`. It
overrides the GetClientConfiguration URL for services that support EB [src:
`frontend/utility/GoLiveAPI_Network.cpp`].

**OBS setup.**
- Keep the **Twitch** service with server **Auto**. With any other server,
  OBS ignores the configured ingest endpoint [src: `BasicOutputHandler.cpp`].
- Put the **relay credential** in the stream key field.
- Launch OBS from a dedicated shortcut that adds `--config-url`. No changes
  are needed to OBS profiles, scenes or encoders.

**What the relay does with the request.**
- It authenticates the relay credential.
- It replaces it with the owner's Twitch key, server-side only.
- It forwards OBS's real hardware capabilities unchanged.
- It caches Twitch's response for the outgoing session.
- It rewrites the ingest endpoint to itself and substitutes a relay session
  token.

**On OBS restart during an active broadcast,** the relay returns the
*cached* configuration. OBS then encodes the identical ladder, so the
outgoing session's layout never changes.

**Alternative:** Custom service + "Multitrack Video Configuration Override"
JSON, with the relay calling Twitch itself. That is the approach of
`open-multistream`. It is simpler but riskier: static JSON drifts from what
Twitch issued, and the relay must fabricate hardware data. Kept as a
fallback option.

## 3. Server-side transcoding mode: observed configuration

The owner's OBS logs (read locally on 2026-11-24, values sanitized) show:

- **OBS's request** (`preferences`):
  - `maximum_video_tracks` 4;
  - `maximum_aggregate_bitrate` 20000;
  - `vod_track_audio` true;
  - canvas 2560×1440 @ 60;
  - `supported_codecs` h264/av1/h265.
- **Twitch's response,** identical in all 9 stream starts. It is stored as
  `examples/obs/twitch-eb-1440p60-hevc.json`:
  - **one** video encoder: `obs_nvenc_hevc_tex` 2560×1440 @ 60 fps, CBR
    9000 kbps, `bf` 2, `keyint_sec` 2, `preset` p5, `profile` main, `tune`
    hq, lookahead (depth 4), adaptive quantization, `multipass` qres;
  - audio: live AAC 192 kbps stereo (track 0) and VOD AAC 192 kbps stereo
    (track 1).

**Interpretation** [inference, strong]: Twitch declined to request lower
renditions even though more were allowed. It therefore produces the lower
qualities server-side; this is the eligible server-transcode mode.

**Consequences for the relay:**
- The outgoing session has a single video track, and the fallback clip needs
  only one video track.
- Twitch's transcoder decodes everything, which helps splice tolerance.

**Twitch Inspector evidence** (owner screenshots, 2026-11-24, sanitized):

- **Owner's real 1440p stream of 2026-11-23** (about 8 h): Broadcast Type
  **"Enhanced Broadcasting - Transcoded"**, Broadcast Format "live",
  Configuration Check "Excellent". Source tracks: video H.265/HEVC
  2560x1440, 59.49 fps average, 8,812 kbps average; audio "Live" AAC 48 kHz
  and "Twitch VOD" AAC 48 kHz. This confirms server-side transcoding and the
  separate live/VOD tracks directly. Stream instability events early in the
  stream are due to the owner's internet connection (the reason for this
  project).
- **First private bandwidth-test session through the relay** (2026-11-24,
  about 25 s, black and silent): see [progress.md](progress.md). Inspector
  showed Broadcast Type and Format "N/A", no source-tracks panel, and
  Configuration Check "Incompatible" solely for "average bitrate too high"
  (the same 9 Mbps scores "Excellent" on the real stream; inference: test
  sessions are judged by ordinary-stream limits). Private tests therefore
  cannot confirm the transcoded classification or the VOD track; a real
  stream is needed.
- **Comparison with the owner's direct test (no relay)**, same day: identical
  "Incompatible (average bitrate too high)" verdict, identical N/A
  classification, byte-identical RTMP metadata header. The relay therefore
  changes nothing Twitch can see in a test session, and the bitrate warning
  is a test-session property (the same 9 Mbps scored "Excellent" on the real
  stream).

**Measured from real captures** (portable OBS with this exact config, local
recorder) [tested]:

- **Video:** HEVC Main 8-bit 4:2:0, exactly 60.00 fps, 9.02–9.05 Mbps,
  IDR every 2000 ms (closed GOP, no CRA), composition offsets 16–50 ms
  (B-frames), SEI in every access unit.
- **Colour:** VUI signals BT.709 limited range, even though the OBS canvas is
  set to Full range.
- **Parameter sets:** `hvcC` is byte-identical across three separate OBS
  launches. This is the precondition for recording fallback clips through
  OBS.
- **Audio:** AAC-LC 48 kHz stereo, 5-byte AudioSpecificConfig, identical on
  both tracks.

## 4. Existing implementations

| Project | License | Verdict |
|---|---|---|
| AlinDanielFerenczi/open-multistream | Custom "Non-Commercial Service License" (README says MIT; LICENSE file disagrees; GitHub reports NOASSERTION) | Reference only. MediaMTX + `ffmpeg -c copy`. Calls GetClientConfiguration itself with spoofed hardware data. **New Twitch session on every OBS reconnect; no fallback.** Do not copy code. |
| kittynXR/restreamer (reviewed 2026-11-25 from its README, docs/ARCHITECTURE.md and docs/OBS.md; code not read) | No license in the repository (all rights reserved by default); Python/FastAPI, React, MediaMTX, FFmpeg, Docker | Similar goal (OBS to own VPS to Twitch/others, multi-user, uploaded BRB clip matched to the stream parameters, stream-copy video, live + VOD audio tracks, dashboard). Different design: OBS sends SRT via the Custom service, H.264 recommended (HEVC and Enhanced Broadcasting not mentioned), failover via MediaMTX always-available file with a freeze equal to the outage, whether the Twitch RTMP session survives a failover "not stated", BRB clips need B-frames off. Corrected after reading main.py (summarized by a fetch tool, not read line by line): the live path is "-c copy" and no codec or resolution check was found, so 1440p or HEVC is not ruled out on the pass-through; no mention of 1440p, HEVC or Enhanced Broadcasting anywhere in the repo. But the BRB/slate clips are hard-coded libx264 H.264 (profile/level/GOP copied from a probe of the live feed, B-frames forced off, standard sizes 720p30 to 1080p60), so a failover on an HEVC feed would switch codec mid-session. OBS sends SRT through the Custom service, so Twitch Enhanced Broadcasting is never negotiated by OBS. Whether it can carry 1440p to Twitch is unverified. No code reuse (no license). The owner's other repositories were checked by name: no other streaming relay; "netdiag" (MIT, one commit) is a network-diagnostics stack for streaming (RTMP/HLS monitoring, eBPF packet capture) with no OBS/Twitch ingest content. Ideas to consider: SRT on the unstable home leg (retransmission), OLED dashboard UX, encrypting stored keys at rest. |
| MediaMTX / gortmplib / mediacommon (Go) | MIT | Best existing base. E-RTMP client+server, OneTrack multitrack, "always available" offline-file fallback with timestamp rebasing. Does not resend sequence headers; not byte-exact; forward lifecycle across publisher loss unclear. |
| FFmpeg ≥ 8.0 | LGPL/GPL | Enhanced FLV v2 multitrack. Good for offline clip preparation and analysis; not a hot-switching core. |
| GStreamer ≥ 1.28 | LGPL | `eflvmux` with H.265 + multitrack audio. Switching fragile. |
| SRS | MIT | E-RTMP HEVC, but multitrack audio "not planned". |
| OvenMediaEngine | AGPL-3.0 | Incompatible with the project licence. |
| scuffle (Rust) | MIT/Apache libs; AGPL binaries | Server/demux only. |
| NOALBS, BELABOX, cloud "disconnect protection" | various | Scene switching in OBS or cloud re-encoding. No passthrough E-RTMP multitrack failover exists. |

**Decision.** Implement a custom relay core in Go using only the standard
library: RTMP transport, AMF0, the E-RTMP parser and builder, and the
switching engine. This gives byte-exact control and a minimal dependency and
licence surface. Revisit gortmplib/mediacommon (MIT) if the scope grows (MP4
demuxing for uploads, SPS parsing).

## 5. Seamless failover without re-encoding

**Rules implemented** [tested, synthetic]:

1. **Fixed layout.** The outgoing session's track layout and exact decoder
   configuration bytes (hvcC/avcC/ASC) are fixed when it starts.
2. **Byte-identical configuration only.** A source (fallback clip or
   reconnected OBS) is spliced in only if its configuration is
   byte-identical. Otherwise the relay stays on the current source and
   reports "incompatible". No silent quality change, no mid-session
   sequence header.
3. **Splice points.**
   - Switch only at a closed-GOP IDR, aligned on all video tracks.
   - Discard stale data before the splice point.
   - Never replay compressed frames as new frames.
4. **Timestamps.**
   - Output DTS stays strictly increasing per track, and presentation
     timestamps continue.
   - The offset is the larger of (max PTS sent + one frame − new PTS) and
     (last DTS + 1 − new DTS).
   - Pacing is by media clock, with slow drift correction.
5. **Latency budget.** A configurable output delay (default 2 s) hides stall
   detection (default 1.5 s). The switch to fallback is therefore placed
   right after the last buffered input frame, with no timeline gap.
6. **Anti-flapping.** The relay returns to the input only after a stable
   period (default 3 s), at the oldest due IDR.

**Why byte-identical.**
- Decoders accept a new SPS at an IDR. But HEVC fMP4/HLS packaging needs a
  new init segment for changed parameter sets, and FFmpeg's HLS muxer ignores
  mid-stream extradata changes [src: FFmpeg `hlsenc.c`].
- Twitch's behaviour on a mid-stream SequenceStart change is unknown, and
  IVS treats configuration changes as grounds for disconnection [doc].

**Fallback clip preparation.**
- **Chosen method** (owner approved): record the fallback *through OBS* with
  the same encoder settings the session uses. That yields identical parameter
  sets, tracks, keyframe cadence and SEI structure. Clips are trimmed to whole
  GOPs on load.
- **Proven locally:** a fallback recorded in a separate OBS launch was
  accepted and spliced. See [progress.md](progress.md).
- **Uploaded MP4s** are accepted only if they pass the byte-identity check.
  Re-encoding with x265 will not match NVENC's VPS/SPS/PPS [inference].
- **Clip length:**
  - At least 15 s.
  - Exact A/V loop alignment at 60 fps / 48 kHz needs a multiple of 8/15 s
    (for example 16 s): 1024-sample AAC frames vs 1/60 s video frames.

**BPM SEI.** Fallback frames carry the BPM SEI recorded with the clip.
Rewriting BPM timestamps/counters for replayed frames is planned, and
whether Twitch validates them is **unverified**.

**Freeze frame.** An all-skip HEVC P-slice (temporal MVP off, short-term
RPS {−1}, SAO off) can be synthesized from the live SPS/PPS in microseconds,
without an encoder [inference, spec-based]. But IVS expects an IDR every
keyframe interval and a stable bitrate, so freezes beyond ~1 keyframe
interval risk disconnection. Planned as an experiment; the default is a
prompt switch to the validated fallback.

**Audio.**
- Passthrough is per track.
- Fallback audio comes from the clip.
- Missing-audio gaps will be filled with track-specific silent AAC frames
  (constant frames, no encoder needed).
- An alternative on the table is continuous CPU AAC re-encoding (≈1% of a
  core) for click-free crossfades. It is **not adopted**: it would alter
  audio content.

## 6. Private testing and account safety

**Server-side development lock** [tested]:
- Outgoing sessions are allowed **only to loopback/private test sinks** by
  default.
- *Private test mode* must be enabled in configuration and always forces
  `bandwidthtest=true`.
- *Public mode* needs configuration **and** a process environment unlock.
- Both are impossible inside test binaries or when `CI` is set.

**Private-test unknowns** [doc + inference]:
- `?bandwidthtest=true` is documented by Twitch Inspector for normal
  streams. With EB, OBS carries it in the stream key next to
  `clientConfigId`, and the IVS docs say extra query arguments must be
  appended.
- Whether this keeps an EB/HEVC session private, and whether Inspector shows
  it, is **unverified**.
- A query flag alone is not treated as a privacy guarantee.

**What private tests cannot prove:**
- real viewer playback;
- VOD audio-track behaviour;
- server-side transcode eligibility;
- notification behaviour.

These require the first authorized scheduled stream.

## 7. Dock, preview and licensing

**Dock.**
- A web page served by the relay (or locally), added as an OBS *Custom
  Browser Dock*. No plugin is needed for controls.
- OBS telemetry comes from obs-websocket v5:
  - `GetStats.renderSkippedFrames` means rendering lag;
  - `GetStats.outputSkippedFrames` means encoding lag;
  - `GetStreamStatus.outputSkippedFrames` means network drops.
- Browser docks cannot use `window.obsstudio` [src: obs-browser].
- OBS 33 ships CEF/Chromium 150 with Local Network Access changes. Serve the
  dock from the same origin as its API.

**Preview.**
- Whether OBS's embedded Chromium can decode HEVC is **unverified**.
  Chromium needs proprietary-codec builds and a GPU decoder.
- Robust option: a small native plugin creating a *private* OBS media source
  (OBS's own FFmpeg decoder with D3D11VA/NVDEC). It is fed the relay's
  untranscoded output, rendered in a Qt dock, and destroyed when closed.
- Secondary option: WebCodecs in the user's own Chrome/Edge.

**Licensing.**
- A native plugin linking libobs must be **GPL-2.0-or-later**. The relay and
  web dock can use the project's source-available licence.
- The plugin will be a separate component that talks to the relay only over
  the network.
- Standard source-available licences do not combine noncommercial terms,
  required source for forks, and an explicit allowance for monetized
  personal streaming. See `LICENSE` (draft) and §16 of the instructions.

## 8. Hosting

Deferred until local feasibility is proven (no purchase without approval).
The CPU-only passthrough design suits a 2-vCPU VPS. Measured CPU and RAM
will be reported after the soak tests.

## 9. References

- Enhanced RTMP v2 specification:
  https://github.com/veovera/enhanced-rtmp (docs/enhanced/enhanced-rtmp-v2.md)
- Amazon IVS multitrack:
  - https://docs.aws.amazon.com/ivs/latest/LowLatencyUserGuide/multitrack-video-sw-integration.html
  - https://docs.aws.amazon.com/ivs/latest/LowLatencyUserGuide/multitrack-video-setup.html
  - https://docs.aws.amazon.com/ivs/latest/BroadcastSWIntegAPIReference/actions-GetClientConfiguration.html
  - https://docs.aws.amazon.com/ivs/latest/LowLatencyUserGuide/streaming-config.html
- OBS Studio source (https://github.com/obsproject/obs-studio):
  - `plugins/rtmp-services/data/services.json`
  - `frontend/utility/GoLiveAPI_Network.cpp`
  - `frontend/utility/GoLiveAPI_PostData.cpp`
  - `frontend/utility/MultitrackVideoOutput.cpp`
  - `frontend/models/multitrack-video.hpp`
  - `plugins/obs-outputs/rtmp-stream.c`
  - `plugins/obs-outputs/flv-mux.c`
  - `libobs/obs-output.c`
  - `shared/media-playback/media-playback/decode.c`
  - `plugins/obs-ffmpeg/obs-ffmpeg-source.c`
- OBS bug reports referencing TEB 1440p60 HEVC:
  - https://github.com/obsproject/obs-studio/issues/13738
  - https://github.com/obsproject/obs-studio/issues/13933
- obs-browser: https://github.com/obsproject/obs-browser
- obs-websocket protocol:
  https://github.com/obsproject/obs-websocket/blob/master/docs/generated/protocol.md
- FFmpeg (`libavformat/flvdec.c`, `flvenc.c`, `hlsenc.c`, `movenc.c`;
  `libavcodec/hevc/hevcdec.c`): https://github.com/FFmpeg/FFmpeg
- RFC 8216 (HLS) §4.3.2.3: https://datatracker.ietf.org/doc/html/rfc8216
- hls.js silent AAC frames:
  https://github.com/video-dev/hls.js/blob/master/src/remux/aac-helper.ts
- MediaMTX: https://github.com/bluenviron/mediamtx
- open-multistream: https://github.com/AlinDanielFerenczi/open-multistream
- GPL FAQ on plugins: https://www.gnu.org/licenses/gpl-faq.html#GPLPlugins
- PolyForm Noncommercial 1.0.0:
  https://polyformproject.org/licenses/noncommercial/1.0.0
