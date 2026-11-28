# syntax=docker/dockerfile:1
# Luuna Stream Relay container image.
#
# The relay itself is a static Go binary that passes OBS's encoded video through
# without re-encoding. FFmpeg (with x265) is installed only so the relay can
# prepare black-screen and picture fallbacks; it runs while a clip is prepared,
# never while streaming. Base images are pinned by digest; update deliberately
# and review (Dependabot proposes updates).

ARG VERSION=0.2.14

FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build
ARG VERSION
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
# -trimpath and -buildvcs=false keep local paths and VCS metadata out of the binary.
RUN CGO_ENABLED=0 GOFLAGS="-trimpath -buildvcs=false" go build -ldflags="-s -w -X main.version=${VERSION}" -o /out/luuna-relay ./cmd/luuna-relay

FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
ARG VERSION
LABEL org.opencontainers.image.title="Luuna Stream Relay" \
      org.opencontainers.image.description="Private, self-hosted Twitch relay with seamless failover" \
      org.opencontainers.image.source="https://github.com/LuunaVR/Luuna-Stream-Relay" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.version="${VERSION}"
RUN apt-get update \
 && apt-get upgrade -y --no-install-recommends \
 && apt-get install -y --no-install-recommends ca-certificates ffmpeg \
 && rm -rf /var/lib/apt/lists/* \
 && ffmpeg -hide_banner -encoders 2>/dev/null | grep -q libx265 \
 && groupadd --system --gid 10001 relay \
 && useradd --system --uid 10001 --gid relay --no-create-home --shell /usr/sbin/nologin relay \
 && install -d -o relay -g relay -m 0700 /var/lib/luuna-relay
COPY --from=build /out/luuna-relay /usr/local/bin/luuna-relay
COPY LICENSE THIRD_PARTY_NOTICES.md /usr/share/doc/luuna-relay/
ENV LSR_FFMPEG=/usr/bin/ffmpeg
USER relay:relay
# data_dir in the configuration should point here (saved clips, learned encoder
# settings, saved Twitch connections, sign-in sessions).
VOLUME ["/var/lib/luuna-relay"]
# 1935 plain RTMP ingest (local use), 1936 rtmps ingest, 8080 control (behind a TLS proxy).
EXPOSE 1935 1936 8080
HEALTHCHECK --interval=30s --timeout=6s --start-period=15s --retries=3 \
  CMD ["/usr/local/bin/luuna-relay", "-healthcheck", "-config", "/etc/luuna-relay/relay.json"]
ENTRYPOINT ["/usr/local/bin/luuna-relay"]
CMD ["-config", "/etc/luuna-relay/relay.json"]
