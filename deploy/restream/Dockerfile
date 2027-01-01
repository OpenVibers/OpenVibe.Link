# OpenVibe Link for restreaming from your own server (docs/restream.md): the Link binary and Debian's ffmpeg, no more.
#
# Build it from the repository root:
#   docker build -f deploy/restream/Dockerfile -t openvibe-link-restream .
# Pair it once (the guided first run shows a code to approve on openvibe.bot/link), then keep it sending:
#   docker run -it --rm -v openvibe-link:/data openvibe-link-restream
#   docker run -d --restart unless-stopped -v openvibe-link:/data openvibe-link-restream restream start
#
# It only connects out: it takes your stream from OpenVibe (way A) and sends it to your places. Nothing here listens
# for another machine, so OBS on another computer cannot reach the intake (way B) in this container. The pairing and
# any keys kept here stay in the /data volume, readable by this container's user only.
FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/openvibe-link ./cmd/openvibe-link

FROM debian:bookworm-slim
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates ffmpeg tini \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home-dir /data --create-home link
COPY --from=build /out/openvibe-link /usr/local/bin/openvibe-link
ENV OPENVIBE_LINK_HOME=/data
USER link
VOLUME /data
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/openvibe-link"]
