# Ícaro computer image (ADR 0053): a desktop and a browser that agents
# drive only through the daemon's browser tools (ADR 0054), and people
# watch and take over through the daemon's relay (ADR 0056).
#
# It holds the browser and the light desktop of the agent-browser image
# (Chrome, or Chromium on arm64; Xvfb, openbox, x11vnc, fonts), tini, the
# static icaro binary and Chrome's policy file, and nothing else: no agent
# CLI, Node.js, Playwright, chromedriver or terminal. `icaro computer-host`
# runs everything; Chrome's DevTools are a pipe it holds, never a port.
#
# The daemon runs it under the container baseline with the browser profile
# at /computer/browser and downloads at /computer/downloads, and passes
# the supervisor's flags (--proxy, --resolution) as the command. A
# computer starts from the digest pinned when it is created.
#
# Build from the repository root:
#   make image-computer
#
# Every input is pinned or verified as in the agent images: the Debian
# base by digest (the same one as agent-base; Dependabot bumps both), the
# browser as install-browser.sh describes.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

# Empty installs the current stable Chrome (Google keeps only that one).
ARG CHROME_VERSION=
ARG TARGETARCH

ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8

COPY images/agent-browser/install-browser.sh /tmp/install-browser.sh
RUN BROWSER_KIND=computer CHROME_VERSION="${CHROME_VERSION}" TARGETARCH="${TARGETARCH}" sh /tmp/install-browser.sh \
 && rm /tmp/install-browser.sh

# Chrome reads managed policy from one directory, Chromium from another.
# The policy blocks the non-web schemes, devtools: included, which keeps
# the DevTools UI out; DeveloperToolsAvailability would also refuse the
# daemon's Target.createTarget over the pipe, so it is not set. WebAuthn
# fails because no authenticator exists here: no USB, Bluetooth or
# platform one, the device APIs blocked, and Chrome sign-in off.
COPY images/computer/policy.json /etc/opt/chrome/policies/managed/icaro.json
COPY images/computer/policy.json /etc/chromium/policies/managed/icaro.json

# Multi-arch builds (buildx) provide bin/icaro-linux-<arch>; a local
# `make image-computer` provides bin/icaro-linux.
COPY bin/icaro-linux* /tmp/icaro/
RUN if [ -f "/tmp/icaro/icaro-linux-${TARGETARCH}" ]; then cp "/tmp/icaro/icaro-linux-${TARGETARCH}" /usr/local/bin/icaro; \
    else cp /tmp/icaro/icaro-linux /usr/local/bin/icaro; fi \
 && chmod 0755 /usr/local/bin/icaro && rm -rf /tmp/icaro \
 && useradd --create-home --uid 1000 --shell /usr/sbin/nologin computer \
 && mkdir -p /computer/browser /computer/downloads \
 && chown 1000:1000 /computer/browser /computer/downloads

USER 1000:1000
WORKDIR /computer
ENV HOME=/home/computer
ENTRYPOINT ["/usr/bin/tini", "--", "icaro", "computer-host"]
