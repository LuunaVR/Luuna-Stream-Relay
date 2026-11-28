# Fallbacks

The fallback is what viewers see while OBS is away. The relay keeps one broadcast to Twitch running and switches from OBS to the fallback and back inside it, so Twitch sees a single continuous stream.

By default the relay refuses to start a broadcast without a compatible fallback (`require_fallback` in the channel configuration is `true` unless set otherwise).

## Choosing a Fallback

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/diagrams/fallback-choices-dark.png">
  <img alt="Diagram: you pick a black screen, image, video or recording, and the fallback maker turns it into a fallback clip that matches your OBS settings" src="assets/diagrams/fallback-choices-light.png">
</picture>

Open the **Fallback** tab. It offers three choices. Click one to look at it, then use **Make Active** to switch the fallback to it. **Active** marks the one in use.

| Choice | What viewers see | Sound |
|---|---|---|
| **Black Screen** | A plain black picture. This is the default. | Silence |
| **Image** | Your picture, fitted into the stream size with black bars. | Silence |
| **Video** | A video that loops. Either **Upload Video** or **Record Video**. | The video's own sound |

**Preview Fallback** plays the fallback in use, with sound, for up to a minute. Nothing is sent to Twitch for it. It works whatever OBS is doing.

A fallback loops while OBS is away. Black screens and images are a short clip (8 seconds by default) that repeats.

## Black Screen

The relay makes a black screen by itself when there is no fallback at all, as soon as it knows your encoder settings. The settings are learned from your first OBS connection (see [How A Fallback Is Made](#how-a-fallback-is-made)). You can also pick **Black Screen** and press **Make Active** at any time.

## Image

Click **Upload Image** and pick a file. It becomes your fallback as soon as it is prepared.

| Limit | Value |
|---|---|
| Format | PNG or JPEG |
| File size | 20 MiB |
| Size in pixels | 8192 on each side, 40 megapixels in total |

The picture is checked before it is decoded, then decoded and scaled by the relay. It is fitted into the stream's picture with black bars, never cropped or stretched.

## Video

### Upload Video

Click **Upload Video** and pick a file.

| Limit | Value |
|---|---|
| Container | MP4, MOV, WebM, MKV or AVI |
| Codec | H.264, HEVC, VP8, VP9, AV1, MPEG-4, MPEG-2 or ProRes |
| File size | 100 MB |
| Length | 60 seconds. A longer video is refused, never cut short. |
| Picture | Up to 4096 x 2304 and 120 frames per second |

The video is converted to your stream's size and frame rate. It is fitted with black bars (never cropped or stretched), converted to the stream's colors, and made a whole number of keyframe intervals long. The last picture is held to fill the last interval.

Preparing a video takes minutes. The relay uses two threads, at a low priority where the host supports it, so a live stream is not slowed, prepares one video at a time across the whole relay, and gives up after 20 minutes. The Fallback tab says **Preparing your video, this can take a while** until it is ready.

#### Sound

The video's sound is kept and plays with the video:

- It is converted to AAC-LC at the stream's sample rate and channel count, so players decode it with the stream's own audio settings.
- It is cut or padded with silence to the length of the video loop.
- It is faded over 30 ms at both ends so the loop does not click where it starts over.
- A video with no sound gets silence, like the other fallbacks.
- This works for streams with AAC-LC audio from mono up to 5.1 at 8 to 96 kHz, which is what OBS sends to Twitch. If the stream's audio is something else (HE-AAC, for example), a video that has sound is refused at once with a message.

### Record Video

**Record Video** records a short clip of what OBS sends. Show your fallback scene in OBS first, then pick a length with the slider (any whole number of seconds from 1 to 60) and press **Start Recording**.

- The recording starts at the next keyframe and ends at the first keyframe at or after the length you chose, so it can run a little longer.
- Because it is a copy of what OBS sent, it matches your encoder exactly.
- A progress bar shows the seconds remaining, and **Cancel** discards it.
- OBS must be connected and healthy. A recording is discarded if OBS disconnects, stalls or lags while it runs, and the previous fallback stays in place.
- **Record Video** is disabled on a relay without a data directory.

## Saved Uploads and Delete

An uploaded image and an uploaded video are both kept, whichever fallback is in use. Choosing **Black Screen** does not delete them. The **Image** and **Video** choices then offer **Make Active** to use them again without uploading. The prepared clip is kept too and loads at once when it still fits (the same encoder settings, padding and upload). If it does not fit, the relay prepares it again, which takes minutes for a video.

- Uploading a new image or video asks first and replaces the saved one.
- Choosing something else while a recording is in use asks first, because a recording is lost when it is replaced.
- **Delete Image** and **Delete Video** delete the saved upload for good. If it was the fallback in use, the fallback goes back to the black screen.
- **Delete Recording** drops the recording in use. The fallback goes back to the black screen. (For a clip loaded from the configuration file the button reads **Delete Clip**.)
- **Download Video** gives you back the video you uploaded, exactly as you uploaded it, once every 10 minutes. An admin can download as often as they like. The request needs your sign-in in its header, so a copied link works for nobody else.

The saved files live in the relay's data directory, under `clips/<channel>/`. On a server that is the data volume. Back it up. See [Deployment](deployment.md).

## How a Fallback Is Made

The relay makes the black screen, the image and the video itself, so you never have to record anything.

1. **Learning.** The first time OBS connects, the relay watches about two seconds of your stream and learns the exact encoder settings (decoder configuration, frame rate, keyframe interval, audio format). It saves them in its data directory and keeps them.
2. **Preparing.** It then builds a clip that carries OBS's exact decoder configuration, so the switch between OBS and the fallback is seamless. A black screen or picture is one real picture per keyframe interval with repeat frames in between. After building, the relay decodes its own pictures with FFmpeg and checks that every one matches before it offers the clip.
3. **Padding.** Clips are padded with filler data up to the stream's bitrate, as OBS's constant-bitrate encoder does for a still picture. By default the padding follows the average input bitrate the relay measures once each time OBS connects: it waits 3 seconds, then averages 10 seconds of healthy input, and rounds to 100 kbps (at most 12000 kbps). A prepared clip is reused while its padding is within 300 kbps of the measured one, so a normal swing between streams does not prepare it again. Set `fallback_pad_kbps` in the relay configuration to a fixed value in kbps (up to 12000), or `0` to turn padding off.
4. **Changes.** Every new OBS connection is learned again. If you change OBS's encoder settings, the fallback in use is prepared again for the new settings, from your saved upload. Until then the old clip does not match and the relay refuses to splice it in. It reports why instead of silently changing quality ("Fallback clip does not match the stream").

A fallback is only used if its decoder configuration is byte-identical to the stream. The black screen, image and prepared video need the stream to be 8-bit 4:2:0 HEVC. For any other stream the Fallback tab says **The relay cannot reproduce this encoder configuration**. A recording copies whatever OBS sends.

### Requirements

- A data directory (`data_dir`) in the relay configuration.
- FFmpeg with the libx265 encoder on the relay host. The container image includes it. For another install, put `ffmpeg` on the PATH or set `ffmpeg_path` (or the environment variable `LSR_FFMPEG`). FFmpeg runs only while a clip is prepared, never while streaming. Recording needs only the data directory.
- OBS must have connected at least once, so the relay knows your encoder settings.

The Fallback tab tells you what is missing: **Start OBS streaming once so the relay learns your encoder settings**, **Install FFmpeg with x265 on the relay host**, or **The relay needs a data directory in its configuration**.

## When the Relay Switches

The relay switches to the fallback when OBS:

- disconnects or crashes (no end-of-stream message);
- stalls, meaning no video for the stall timeout (three quarters of the buffer, at least one second);
- falls behind, meaning a frame is released later than its schedule by more than the stall timeout;
- drops too many frames (see [Trigger On Frame Drops](#trigger-on-frame-drops));
- or you press **Force Fallback** on the **Advanced** tab.

It returns to OBS when OBS has been stable and a keyframe arrives. A deliberate **Stop Streaming** in OBS ends the broadcast instead (see [OBS Setup](obs-setup.md#what-happens-when-obs-stops)).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/diagrams/obs-drops-dark.png">
  <img alt="State diagram: the stream plays OBS video, switches to the fallback when OBS drops, returns when OBS comes back, and ends on the time limit or Stop" src="assets/diagrams/obs-drops-light.png">
</picture>

The switch back to OBS waits for all of these:

- OBS is connected, compatible with the running stream, and not stalled, behind or dropping too many frames.
- It has been stable for 3 seconds (`return_stable_ms`).
- If frames were the reason, the loss has fallen to half the limit (at least 5%) and the fallback has played for at least 10 seconds.
- **Minimum Fallback Time** has passed.
- **Finish Fallback Video** is not holding the stream.
- A keyframe from OBS is available.

## Trigger on Frame Drops

A choppy input is not the same as an outage. This slider decides how bad it must be before the fallback takes over.

| Setting | Value |
|---|---|
| Range | 10% to 100% in steps of 5 on the slider |
| Default | 60% |
| At 100% | The fallback only plays when the video stops completely. |

The relay learns your stream's normal frame rate from the first healthy frames. It measures the share of normal frames that did not arrive over the last 5 seconds and switches to the fallback when that share reaches the limit. Below the limit the stream stays live and choppy. The relay never invents frames.

Anti-flapping: it switches back only when the loss has fallen to half the limit (never less than 5%) and the fallback has played for at least 10 seconds. With a 60% limit, loss that bounces between 65% and 75% does not flip the stream back and forth.

The current share is shown as **Frames Missing** on the **Advanced** tab.

## Max Fallback Time

While the broadcast runs on the fallback because OBS is away, a countdown runs on the **Dashboard** tab and on the dock. When it reaches zero, the broadcast ends, so a stream whose owner has walked away does not run forever.

| Setting | Value |
|---|---|
| Range | 5 to 30 minutes in steps of one |
| Default | 10 minutes (a relay operator can set another default with `max_fallback_s` in the channel configuration) |
| Applies | Per outage. It starts again when OBS returns. |
| Unlimited | There is no unlimited setting. |

**Add Time** starts the countdown again from the full limit, as often as you like, from the dashboard or the dock. It does nothing else.

The countdown does not run while **Minimum Fallback Time** or **Finish Fallback Video** is holding the stream on the fallback and OBS looks fine, because OBS is not away then.

## Minimum Fallback Time

For a connection that keeps dropping and coming back. After the stream switches to the fallback, it stays there at least this long, even if OBS looks fine again.

| Setting | Value |
|---|---|
| Default | No extra hold. The stream switches back about 10 seconds after OBS is stable following dropped frames, or about 3 seconds after a stall. |
| Range | 5 to 60 minutes in steps of 5 |
| Applies | At once, also while live, and to a hold already under way. |

While it holds the stream, the dashboard says "Staying on the fallback for at least ... more".

## Finish Fallback Video

A switch on the **Advanced** tab. It is off by default and applies at once, also while live.

When on, and a recorded or uploaded video is playing as the fallback, OBS coming back part-way through does not cut the video off. The run in progress is played to its end and then the stream goes back to OBS. A black screen or a picture is never held, because they have nothing to finish.

When the video has finished, the switch back still needs a keyframe from OBS, which can be up to a keyframe interval away. Meanwhile the viewers see the video's last picture rather than the video starting over. If no keyframe has come after about 6 seconds, the video plays again instead of freezing.

While the stream waits, the dashboard says "OBS is back, finishing the fallback video".

## The Buffer

The buffer is how long the relay holds your video before sending it on. It hides short stalls and jitter from viewers.

| Setting | Value |
|---|---|
| Range | 0 to 10 seconds, in steps of 0.1 on the slider |
| Default | 2 seconds (a relay operator can set another default with `delay_ms` in the channel configuration) |
| Applies | Only while no stream is running. Stop the stream to change it. |

A smaller buffer cuts the delay, which suits a stream where chat plays along. With no buffer the fallback still takes over if OBS drops, but a stall then shows for a moment first. The stall timeout follows the buffer (three quarters of it, never below one second). A buffer you chose waits at least four seconds for a keyframe from a new input before the fallback plays.

## Related

- [OBS Setup](obs-setup.md)
- [Dashboard And Dock](dashboard.md)
- [Twitch Setup](twitch-setup.md)
- [Architecture](architecture.md)
- [Deployment](deployment.md)
