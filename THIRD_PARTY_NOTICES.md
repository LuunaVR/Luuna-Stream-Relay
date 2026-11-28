# Third-party notices and licence inventory

LuunaVR's Luuna Stream Relay itself is licensed under the GNU Affero General Public License, version 3 (see
[LICENSE](LICENSE)). The components below are separate works under their own licences.

## Code compiled into the relay binaries

| Component | Version | Licence | Notes |
|---|---|---|---|
| Go standard library and runtime | 1.27.4 | BSD-3-Clause (https://go.dev/LICENSE) | Statically linked into all binaries. The licence text must accompany binary distributions. |

The relay has **no third-party Go module dependencies** at this time
(`go.mod` has no `require` entries).

## Development and build tools (not distributed with the relay)

| Tool | Version | Licence | Use |
|---|---|---|---|
| Gitleaks | 8.30.1 | MIT | Secret scanning (downloaded to `.local/tools`, checksum-pinned) |
| Go toolchain | 1.27.4 | BSD-3-Clause | Build (downloaded to `.local/go` by Go's toolchain mechanism) |
| FFmpeg (pre-existing host install) | 6.0 | LGPL/GPL | Test-media generation and decoding analysis; run as a separate process, never linked or distributed |
| OBS Studio (portable) | 33.0.3 | GPL-2.0-or-later | Local capture tests only (`.local/obs/portable`); not distributed |

## Container base images

| Image | Licence | Use |
|---|---|---|
| `golang:1.27.4-bookworm` (pinned digest) | BSD-3-Clause (Go) + Debian package licences | Build stage only; not shipped |
| `debian:bookworm-slim` (pinned digest) | Debian package licences (mostly GPL/LGPL/BSD; see /usr/share/doc in the image) | Runtime base image |
| FFmpeg and x265 from Debian bookworm (installed in the runtime image) | LGPL/GPL (x265 is GPL-2.0-or-later) | Run as a separate program only to prepare black-screen and picture fallbacks; never linked into the relay. They are separate works in the same image ("mere aggregation"); the relay's own licence is unaffected, and their source is available from Debian. If you publish an image publicly, keep this notice with it. |
| `caddy:2-alpine` (pinned digest, production stack only) | Apache-2.0 + Alpine package licences | Reverse proxy that obtains the HTTPS certificate |

## Referenced but not incorporated

The following projects were studied for interoperability. **No code was
copied** from them:

- OBS Studio (GPL-2.0-or-later);
- the Enhanced RTMP specification (Apache-2.0);
- FFmpeg (LGPL/GPL);
- MediaMTX (MIT);
- AlinDanielFerenczi/open-multistream (custom non-commercial licence; README
  and LICENSE disagree);
- hls.js (Apache-2.0).
