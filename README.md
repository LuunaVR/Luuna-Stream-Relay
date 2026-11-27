# Luuna Stream Relay

A private, self-hosted relay between OBS and Twitch. It passes OBS's encoded video through without re-encoding, and keeps the same Twitch broadcast running on a fallback picture or video when OBS or the home internet connection drops.

```mermaid
flowchart LR
    OBS["OBS<br/>(home)"] -->|"Enhanced RTMP"| Relay
    subgraph VPS["Your server"]
        Relay["Luuna Stream Relay"]
        Fallback[("Fallback clip")]
        Relay --- Fallback
    end
    Relay -->|"one outgoing session"| Twitch["Twitch"]
    Streamer["Streamer"] -.->|"dashboard and OBS dock"| Relay
```

## Features

- **Passthrough.** Video and audio reach Twitch exactly as OBS encoded them: HEVC or H.264, 1440p at 60 FPS, separate live and VOD audio tracks, Enhanced Broadcasting.
- **Seamless fallback.** If OBS stalls, disconnects or the connection gets too lossy, the relay continues the same outgoing session from a fallback and returns to OBS when the input is stable again. Viewers see no reconnect.
- **Fallback you choose.** A black screen, a picture, an uploaded video or a recording of your own stream. The relay prepares each one to match your encoder settings exactly.
- **Ends when you are gone.** A countdown limits how long the broadcast stays on the fallback, so an abandoned stream does not run forever. Add Time restarts it.
- **Dashboard and OBS dock.** Start and stop the broadcast, watch a bitrate chart, preview what goes out, and manage the fallback, from a browser or from a dock inside OBS.
- **Several streamers.** Each person signs in with Twitch and gets their own channel, relay key and approved addresses. Admins see usage, logs and every channel.
- **Keys stay safe.** OBS only holds a relay key. The Twitch stream key is never stored: the relay keeps an encrypted Twitch login and fetches the key when a stream starts.
- **Publishing is locked by default.** Streams go to Twitch as private bandwidth tests until the server is deliberately unlocked for real broadcasts.

## Quick start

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

Source-available, not open source. The Luuna Stream Relay Community License allows free personal use, including your own monetized streams, and modification and sharing. It prohibits selling the relay, paid access, or running it as a paid service without written permission. The terms are a draft and until they are final all rights are reserved. See [LICENSE](LICENSE) and the [third-party notices](THIRD_PARTY_NOTICES.md).
