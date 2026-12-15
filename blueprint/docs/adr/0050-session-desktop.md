# ADR 0050 — A browser desktop as a session facet

**Status:** Accepted. Built in [Phase 20](../phases/20-browser-microvm.md). Amended by [ADR 0053](0053-computers.md): a session's desktop moves out of the agent's container into a computer, driven by the browser tools of [ADR 0054](0054-browser-tools.md) instead of Playwright MCP. That is built (ADR 0053, settled question 7): the `desktop` facet gives the session a computer with the profile's egress list and runtime, the agent's container runs the profile's ordinary image, and `images/agent-browser` is retired after one release. The viewer, relay and noVNC page below stay. Amended by [ADR 0056](0056-computer-takeover.md): the daemon, not the browser client, enforces who controls a desktop. Both come with [Phase 23](../phases/23-computers.md).

## Context

Some agent work needs a real browser: web apps without an API, OAuth consent screens, end-to-end checks of a preview, and anything a site serves only to a browser that runs JavaScript. Agent CLIs drive a browser through an MCP server (Playwright MCP) or the Chrome DevTools Protocol (CDP). Some sites refuse headless browsers, and logins sometimes need a person: a CAPTCHA, a second factor, a consent click.

The agent image ships no browser today, and a session has no display a person can see.

## Decision

**A `desktop` facet on the profile, served by a browser image.**

- **Image.** `images/agent-browser` builds on the agent base image (asdf, Node, the agent CLIs) and adds:
  - Google Chrome stable, from Google's signed apt repository on amd64. Google ships no Linux arm64 Chrome, so the arm64 image uses Debian's Chromium.
  - The matching `chromedriver` from Chrome for Testing, and pinned `playwright` and `@playwright/mcp`. Playwright drives the installed Chrome and downloads no browser of its own.
  - A light desktop: Xvfb, the openbox window manager, `xterm`, x11vnc and fonts.
  - `icaro-desktop`, a launcher that starts the display, the window manager, a VNC server bound to the guest's loopback (`127.0.0.1:5900`) and Chrome with CDP bound to loopback (`127.0.0.1:9222`). It then keeps the container alive like the default command. Chrome's profile lives in the session's home layer, so logins do not leak into the profile's seed.
- **Profile.** `profiles.<name>.desktop: {enabled, resolution, shm_mb}`. With it enabled, the container runs `icaro-desktop` instead of the keep-alive command and gets a larger `/dev/shm` (Chrome needs it). The baseline is otherwise unchanged. A desktop profile without an `image` uses the browser image. There is no built-in desktop profile: `icaro setup` pulls every profile's image, and the browser image is too large to pull for people who never use it. Agent steps keep running without a desktop.
- **The browser goes through the egress allowlist.** Chrome is started with the session's `HTTPS_PROXY` as its proxy server, so a page can load only what the profile's allowlist allows, like any other process in the session.
- **The agent drives it over MCP.** On a desktop profile, agent configuration adds a `browser` MCP server (`@playwright/mcp` attached to the running Chrome over CDP) next to `icaro`, plus a preamble that names the browser and the [vault](0049-vault.md) tools.
- **People see it only through the daemon.** `GET /api/v1/sessions/{id}/desktop` upgrades to a WebSocket. The daemon runs `docker exec <container> icaro tcp-relay 127.0.0.1:5900` and copies bytes both ways. The web UI's session desktop page renders it with noVNC. The endpoint needs `write` (the UI cookie with CSRF, or a token). Every open and close is audited. No port is published and no network route reaches the session, so this works the same under runc, gVisor and Kata ([ADR 0048](0048-microvm-runtime.md)).

**Not chosen:**

- **A preview route (`<name>.localhost`) to noVNC.** Previews are unauthenticated on loopback. A route to a browser that is logged in to sites would let any local process or user take it over. Joining the session to the preview network would also give it a path around the egress proxy.
- **A full desktop environment (XFCE, GNOME).** Hundreds of MiB more per image for nothing an agent uses.
- **Headless Chrome only.** It is smaller, but sites that refuse headless browsers break, and a person cannot take over a login.

## Consequences

- The browser image is several hundred MiB larger than the base image. It is a separate image, so other profiles do not pay for it.
- Chrome runs without its own sandbox, because the baseline forbids the namespaces it needs. Under Kata the guest kernel is the extra boundary; under runc or gVisor it is weaker, and the docs say so.
- A person watching or typing in the desktop acts as the agent's browser. The audit records who opened it.
- `@novnc/novnc` (MPL-2.0) joins the web UI's dependencies, under the dependency policy.
