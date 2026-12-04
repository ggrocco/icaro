# Ícaro browser image (ADR 0044): the agent base image plus Google Chrome,
# chromedriver, Playwright and its MCP server, and a light desktop (Xvfb,
# openbox, x11vnc, xterm). It inherits asdf, Node.js and the agent CLIs
# (Claude Code, Codex, Gemini CLI) from the base image.
#
# A profile with `desktop: {enabled: true}` runs `icaro-desktop` as the
# container's command: the display, the VNC server (container loopback) and
# Chrome with DevTools on 127.0.0.1:9222, which the agent drives through
# the `browser` MCP server (Playwright MCP).
#
# Build from the repository root after the base image:
#   make image-agent image-browser
#
# The base image comes in by digest in releases (BASE_IMAGE=...@sha256:...).
# How the browser inputs are verified is described in install-browser.sh.
ARG BASE_IMAGE=ghcr.io/ggrocco/icaro-agent-base:latest
FROM ${BASE_IMAGE}

ARG PLAYWRIGHT_VERSION=1.65.1
ARG PLAYWRIGHT_MCP_VERSION=0.0.86
# Empty installs the current stable Chrome (Google keeps only that one).
ARG CHROME_VERSION=
ARG TARGETARCH

USER root
COPY images/agent-browser/install-browser.sh /tmp/install-browser.sh
RUN PLAYWRIGHT_VERSION="${PLAYWRIGHT_VERSION}" PLAYWRIGHT_MCP_VERSION="${PLAYWRIGHT_MCP_VERSION}" \
    CHROME_VERSION="${CHROME_VERSION}" TARGETARCH="${TARGETARCH}" sh /tmp/install-browser.sh \
 && rm /tmp/install-browser.sh
COPY --chmod=0755 images/agent-browser/icaro-desktop /usr/local/bin/icaro-desktop

ENV PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 \
    ICARO_BROWSER_CDP=http://127.0.0.1:9222

USER 1000:1000
WORKDIR /workspace
ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["icaro-desktop"]
