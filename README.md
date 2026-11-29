# Luuna Stream Relay

A private, self-hosted relay between OBS and Twitch. It passes OBS's encoded video through without re-encoding, and keeps the same Twitch broadcast running on a fallback picture or video when OBS or the home internet connection drops.

**[Try the demo](https://luunavr.github.io/Luuna-Stream-Relay/)**: the real dashboard and OBS dock in your browser, on made-up data. Start a stream, cut OBS and watch the fallback take over. Nothing to install, and nothing connects to Twitch.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/diagrams/overview-dark.png">
  <img alt="Diagram: OBS sends video to the Luuna Stream Relay on your server, which sends one stream to Twitch; the dashboard controls the relay" src="docs/assets/diagrams/overview-light.png">
</picture>

![The dashboard while OBS drops out: the relay switches to the fallback and the stream carries on, then returns to OBS](docs/assets/fallback-switch.gif)

*When OBS drops out, the relay switches to your fallback within the same stream, then goes back to OBS when it returns.*

## Features

- **Passthrough.** Video and audio reach Twitch exactly as OBS encoded them: HEVC or H.264, 1440p at 60 FPS, separate live and VOD audio tracks, Enhanced Broadcasting.
- **Seamless fallback.** If OBS stalls, disconnects or the connection gets too lossy, the relay continues the same outgoing session from a fallback and returns to OBS when the input is stable again. Viewers see no reconnect.
- **Fallback you choose.** A black screen, a picture, an uploaded video or a recording of your own stream. The relay prepares each one to match your encoder settings exactly.
- **Ends when you are gone.** A countdown limits how long the broadcast stays on the fallback, so an abandoned stream does not run forever. Add Time restarts it.
- **Dashboard and OBS dock.** Start and stop the broadcast, watch a bitrate chart, preview what goes out, and manage the fallback, from a browser or from a dock inside OBS.
- **Several streamers.** Each person signs in with Twitch and gets their own channel, relay key and approved addresses. Admins see usage, logs and every channel.
- **Keys stay safe.** OBS only holds a relay key. The Twitch stream key is never stored: the relay keeps an encrypted Twitch login and fetches the key when a stream starts.
- **Publishing is locked by default.** Streams go to Twitch as private bandwidth tests until the server is deliberately unlocked for real broadcasts.

## Real example

[![A real stream: click to watch the clip on Twitch, where the streamer unplugs the PC's network cable and the fallback video plays](docs/assets/real-stream-poster.jpg)](https://clips.twitch.tv/ObedientInquisitiveKangarooCclamChamp-qrfAhsl9KLTxQvAB)

This is a real stream. The streamer unplugs the PC's network cable for a few seconds to show it. Viewers see the fallback video instead of a dead stream, and the live game comes straight back when the cable is plugged in again. [Watch the clip on Twitch.](https://clips.twitch.tv/ObedientInquisitiveKangarooCclamChamp-qrfAhsl9KLTxQvAB)

## Screenshots

These come from the local demo (`scripts/ui-demo.sh`) with a test stream and made-up accounts.

**Dashboard.** Where the stream is, the bitrate in and out, and Start and Stop.

![The Dashboard tab showing OBS, the relay and the destination, with a bitrate chart](docs/assets/dashboard.png)

**Fallback.** Pick a black screen, a picture or a video, and decide when the relay switches.

![The Fallback tab with the three fallback choices and the switching limits](docs/assets/fallback-tab.png)

**Connections.** The steps to point OBS at the relay. Addresses and keys stay blurred until you click them.

![The Connections tab with the Twitch account and the steps to set up OBS](docs/assets/connections-tab.png)

**OBS dock.** A small panel you can put inside OBS.

![The OBS dock showing the stream state, bitrate and a Stop Stream button](docs/assets/dock.png)

## Quick start

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/diagrams/setup-steps-dark.png">
  <img alt="Diagram of the four setup steps: deploy the relay, connect Twitch, point OBS at it, pick a fallback and start" src="docs/assets/diagrams/setup-steps-light.png">
</picture>

1. [Deploy the relay](docs/deployment.md) on a small VPS. The relay does not re-encode, so it needs little CPU; preparing a fallback video is the heavy part.
2. [Register a Twitch application and connect your account](docs/twitch-setup.md).
3. [Point OBS at the relay](docs/obs-setup.md) (OBS 32.2 or newer) and approve its address in the dashboard.
4. Pick a [fallback](docs/fallbacks.md) and press Start Stream.

To try it on your own machine first, see [local development](docs/local-development.md).

## Documentation

| Document | What it covers |
|---|---|
| [OBS setup](docs/obs-setup.md) | Settings in OBS, approving an address, the OBS dock, going back to streaming directly |
| [Dashboard](docs/dashboard.md) | Every tab, roles, the approval list, usage and logs |
| [Fallbacks](docs/fallbacks.md) | Black screen, picture, video and recording; the outage and frame loss limits; the buffer |
| [Twitch setup](docs/twitch-setup.md) | Sign-in, registering the Twitch application, test and live broadcasts |
| [Deployment](docs/deployment.md) | Running the relay on a server, operating and updating it |
| [Architecture](docs/architecture.md) | How the relay works, with diagrams |
| [Twitch Enhanced Broadcasting](docs/twitch-enhanced-broadcasting.md) | What OBS and Twitch exchange and what the relay relies on |
| [API reference](docs/openapi.json) | OpenAPI description of the control API |
| [Local development](docs/local-development.md) | Building, running and testing on your machine |
| [Testing](docs/testing.md) | What the tests cover |
| [Workflows](docs/workflows.md) | GitHub workflows, git hooks, commit format, versioning and releases |
| [External files and cleanup](docs/external-files-and-cleanup.md) | What the tooling creates and how to remove it |
| [Changelog](CHANGELOG.md) | What changed in each version |
| [Security policy](SECURITY.md) | Reporting a vulnerability |

## Limits

- One server is one point of failure. The fallback protects against OBS and home internet failures, not against the relay server going down.
- The input is limited to 20 Mbps on average.
- Twitch's server-side transcoding, viewer playback and VOD tracks cannot be observed from private bandwidth tests, so they are only verified when a real broadcast is made.
- A fallback must match the live encoder configuration exactly, so it is prepared again when your OBS encoder settings change.

## License

Luuna Stream Relay is free software under the GNU Affero General Public License, version 3 (AGPL-3.0). You can use it, change it and share it, and you take it as it is: there is no warranty and no liability. If you sell it, host it for others, or share a modified version, you must make the complete source of your version available under the same licence, and that applies to every fork too.

Copyright (C) 2026 LuunaVR. The full terms are in [LICENSE](LICENSE), and the licences of what it is built with are in the [third-party notices](THIRD_PARTY_NOTICES.md).
