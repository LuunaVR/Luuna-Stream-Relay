# Twitch Enhanced Broadcasting

Enhanced Broadcasting is Twitch's deployment of Amazon IVS multitrack video. OBS asks a
Twitch service which encoders to use, encodes exactly that, and sends the result to
Twitch over Enhanced RTMP. This page describes the parts of that protocol the relay
depends on. The relay's own design is in [architecture.md](architecture.md), and the
setup in OBS is in [obs-setup.md](obs-setup.md).

Statements about OBS come from its source code, statements about IVS from Amazon's
documentation, and the measured values from recordings of real OBS output.

```mermaid
sequenceDiagram
    participant O as OBS
    participant C as Twitch configuration service
    participant I as Twitch ingest

    O->>C: POST GetClientConfiguration
    C-->>O: encoders, audio, ingest endpoints, config id
    O->>I: E-RTMP publish, key with clientConfigId
    O->>I: multitrack video and audio
```

## Configuration request

When streaming starts, OBS posts to
`https://ingest.twitch.tv/api/v3/GetClientConfiguration`. The body is JSON:

| Field | Content |
|---|---|
| `schema_version` | `2025-01-25` |
| `service` | `IVS` |
| `authentication` | The stream key |
| `client` | `name`, `version` and `supported_codecs` (a subset of h264, h265 and av1) |
| `capabilities` | CPU, memory, GPU model, vendor and driver, operating system, gaming features |
| `preferences` | `maximum_aggregate_bitrate`, `maximum_video_tracks`, `vod_track_audio`, audio settings and `canvases[]` with size and frame rate |

## Configuration response

The response carries:

- `meta.config_id`, an identifier of this configuration;
- `ingest_endpoints[]`, each with `protocol`, a `url_template` ending in `{stream_key}`
  and optionally an `authentication` value that replaces the stream key;
- `encoder_configurations[]`: the OBS encoder id, resolution, frame rate and encoder
  settings such as bitrate, keyframe interval and B-frames;
- `audio_configurations` with `live[]` and `vod[]`.

OBS must encode what Twitch returns. A refusal comes back as a `status` object with
`result` set to `error` and a message in `html_en_us`.

## Connecting

OBS connects to an endpoint and publishes with the temporary `authentication` value when
there is one, otherwise the stream key. It adds `?clientConfigId=<config_id>` and keeps
any query that was already on the key, for example `bandwidthtest`.

On an automatic reconnect OBS reuses the same configuration and `clientConfigId` and
does not ask again. Stopping and starting the stream makes a new request and gets a new
`config_id`.

## What OBS sends

| Part | Wire format |
|---|---|
| Video track 0 | HEVC (`hvc1`) or AV1 (`av01`) in an Enhanced RTMP extended header. H.264 as legacy FLV. |
| Video tracks above 0 | Enhanced RTMP `Multitrack` with `OneTrack` and a one-byte track id. |
| Audio track 0 | Legacy AAC. |
| Audio tracks above 0 | `ExAudio` `Multitrack` with `OneTrack`, `mp4a`. |
| Track order | Live mixes first, then VOD mixes. The `track_id` in the response is not used on the wire. |
| Timestamps | FLV milliseconds. The ModEx nanosecond offset is not used. |
| SEI | OBS inserts a broadcast performance metrics (BPM) SEI before every IDR. |

Live audio is track 0 and the VOD mix is the next audio track. The relay forwards both
tracks unchanged. It parses `OneTrack` multitrack messages and does not support several
tracks inside one message.

## IVS ingest rules

Amazon's multitrack integration guide says the ingest disconnects the client, at the
start or mid-stream, when any of these change: the number of tracks, or the codec,
resolution, frame rate or bitrate of a track. It also disconnects when IDR frames are
not aligned across tracks or when the BPM SEI does not precede every IDR on every
track. HEVC needs fragmented MP4 packaging downstream.

These rules are why the relay keeps one fixed track layout for the whole outgoing
session and switches sources only at aligned keyframes.

## Server-side transcoding configuration

A configuration observed in recorded OBS logs, identical in every stream start, is kept
as `examples/obs/twitch-eb-1440p60-hevc.json`.

OBS requested up to 4 video tracks and 20000 kbps in total, with VOD audio, for a
2560 x 1440 canvas at 60 fps and the codecs h264, av1 and h265. Twitch answered with
exactly one video encoder:

| Setting | Value |
|---|---|
| Encoder | `obs_nvenc_hevc_tex`, 2560 x 1440 at 60 fps |
| Rate control | CBR, 9000 kbps |
| Keyframes | `keyint_sec` 2, `bf` 2 |
| Encoder options | preset `p5`, profile `main`, tune `hq`, lookahead depth 4, adaptive quantization, multipass `qres` |
| Audio | Live AAC 192 kbps stereo, VOD AAC 192 kbps stereo |

Twitch did not ask for lower renditions although more were allowed, so it creates the
lower qualities itself. Twitch Inspector for a real stream with this configuration shows
the broadcast type "Enhanced Broadcasting - Transcoded", an HEVC 2560 x 1440 source at
about 8.8 Mbps and separate Live and Twitch VOD audio tracks.

For the relay this means one video track in the outgoing session, and a fallback clip
that needs only one video track.

Measured from recordings of OBS with this configuration:

- **Video:** HEVC Main, 8-bit 4:2:0, 60.00 fps, 9.02 to 9.05 Mbps, an IDR every
  2000 ms in a closed GOP with no CRA frames, composition offsets of 16 to 50 ms, and an
  SEI in every access unit.
- **Colour:** the VUI signals BT.709 limited range.
- **Parameter sets:** the `hvcC` record is byte-identical across separate OBS launches.
- **Audio:** AAC-LC at 48 kHz, stereo, a 5-byte AudioSpecificConfig, identical on both
  tracks.

## Seamless fallback without re-encoding

The relay can replace the input with a fallback clip inside the same outgoing session
because it never changes the decoder configuration that the session started with.

```mermaid
flowchart TD
    S["Candidate source: fallback clip or reconnected OBS"] --> Q{"Same tracks, codecs and decoder configuration bytes?"}
    Q -->|"no"| R["Stay on the current source and report incompatible"]
    Q -->|"yes"| K["Wait for a closed-GOP keyframe aligned on all video tracks"]
    K --> T["Rebase timestamps so decode time keeps increasing"]
    T --> W["Switch"]
```

The rules:

1. **Fixed layout.** The track layout and the exact bytes of every decoder configuration
   (hvcC, avcC, AudioSpecificConfig) are fixed when the session starts.
2. **Byte-identical configuration only.** A source is spliced in only when its
   configuration matches. There is no silent quality change and no sequence header in
   the middle of a session.
3. **Splice points.** Switch only at a closed-GOP IDR that is aligned on all video
   tracks. Stale data before it is discarded and compressed frames are never replayed as
   new ones.
4. **Timestamps.** Decode times stay strictly increasing per track and presentation time
   continues. The offset is the larger of the highest presentation time sent plus one
   frame minus the new presentation time, and the last decode time plus 1 ms minus the new
   decode time. Pacing follows the media clock with a slow drift correction.
5. **Latency budget.** A configurable output delay (default 2 s) hides stall detection,
   so the switch to the fallback is placed right after the last buffered input frame with
   no gap.
6. **Stability before return.** The relay goes back to the input only after it has been
   stable for a while (default 3 s), at an aligned keyframe.

**Why byte-identical.** Decoders accept a new SPS at an IDR, but fragmented MP4 and HLS
packaging needs a new initialization segment for changed parameter sets, and FFmpeg's HLS
muxer ignores extradata changes in the middle of a stream. IVS also treats configuration
changes as grounds for disconnecting. The relay therefore never relies on how Twitch
handles a changed sequence header.

**How a fallback gets the same configuration.** The relay either records the clip from
OBS itself or learns OBS's parameter sets from the live stream and builds a clip that
reuses them: one real picture per keyframe interval followed by repeat frames and
filler data that brings the bitrate to the stream's average. See
[architecture.md](architecture.md) for how clips are prepared.

**Audio.** Passthrough is per track. At a switch, holes between the audio of two sources
are filled with silent AAC frames and the new audio is aligned to one continuous frame
grid.

**SEI.** Fallback frames carry the SEI units copied from OBS's own access units,
including the BPM SEI. The relay does not rewrite their timestamps or counters.

## Private bandwidth test

Twitch Inspector documents `?bandwidthtest=true` on the stream key for ordinary streams.
With Enhanced Broadcasting, OBS carries it in the key next to `clientConfigId`, and the
IVS documentation says extra query arguments must be appended. In private-test mode the
relay always adds it to the outgoing publish name.

In Twitch Inspector a test session looks different from a real one:

- Broadcast Type and Format show "N/A" and there is no source tracks panel.
- Configuration Check can show "Incompatible" because of the average bitrate even for the
  same 9 Mbps that scores "Excellent" on a real stream.
- A test through the relay and a direct test from OBS look the same, down to a
  byte-identical RTMP metadata header.

A private test therefore cannot show viewer playback, the VOD audio track, whether the
stream is eligible for server-side transcoding, or notification behaviour. These need a
real broadcast.

## Limits

- Twitch does not document whether `bandwidthtest=true` keeps an Enhanced Broadcasting
  HEVC session private in every respect, so the flag alone is not treated as a privacy
  guarantee.
- That Twitch accepts the credential OBS was issued when it is used from the relay's
  address, and what a reconnect after the credential's lifetime needs, is unverified.
- Whether Twitch validates the contents of BPM SEI units in replayed fallback frames is
  unverified.
