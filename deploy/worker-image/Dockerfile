# OpenVibe Link worker image for rented machines (plan S12, 2026-12-13).
#
# A machine OpenVibe.Run rents (Fly, E2B, Daytona) boots this image and joins as the compute owner's official browser desk
# host: Run passes a single-use join code as its environment (OV_NETWORK_URL, OV_PAIRING_ID, OV_PAIRING_CODE,
# OV_RENTAL_ID), the entrypoint pairs with it and names the machine by its rental id, then Link runs in the foreground
# until the provider stops the machine. Every desk runs in Link's own sandbox (--desk-host --shared). Nothing secret is
# in the image: without a code it cannot join anything.
#
# Built from the repository root: docker build -f deploy/worker-image/Dockerfile --build-arg LINK_VERSION=vX.Y.Z .
FROM debian:bookworm-slim

ARG LINK_VERSION
ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl sudo python3 tini procps \
 && rm -rf /var/lib/apt/lists/*

# The installer of this checkout, with the release's own binary and plugins (it verifies them against SHA256SUMS).
COPY install/install.sh /tmp/install.sh
# A container has no systemd: the installer (set -eu) writes its units and timers, which a container never runs, and calls
# systemctl, which a slim image lacks. During the build the units folder exists and a stand-in systemctl answers yes; it
# is gone before the image is done. chrome-headless-shell is current as of the build; each Link release builds it again.
RUN test -n "$LINK_VERSION" \
 && mkdir -p /etc/systemd/system \
 && printf '#!/bin/sh\nexit 0\n' > /usr/local/bin/systemctl && chmod 0755 /usr/local/bin/systemctl \
 && sh /tmp/install.sh --desk-host --shared --no-service --no-auto-update --no-claim --driver none --version "$LINK_VERSION" \
 && rm -f /tmp/install.sh /usr/local/bin/systemctl \
 && openvibe-link version

COPY deploy/worker-image/entrypoint.sh /usr/local/bin/openvibe-rental
RUN chmod 0755 /usr/local/bin/openvibe-rental

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/openvibe-rental"]
