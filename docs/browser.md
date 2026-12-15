# Browser sessions

Some agent work needs a real browser: signing in to a dashboard, reproducing a bug in a web app, filling a form that has no API. A profile with a **desktop** gives each of its sessions a small Linux desktop with Google Chrome, which the agent drives through the [Playwright MCP server](https://github.com/microsoft/playwright-mcp) and which you can watch or take over from the web UI ([ADR 0050](../blueprint/docs/adr/0050-session-desktop.md)). Logins and tokens come from the [vault](vault.md), and every read is audited.

A profile can instead name a **computer profile**, which gives each session a browser in a container of its own that the agent drives through daemon browser tools, with no DevTools endpoint in its reach: see [A session's computer](sessions.md#a-sessions-computer).

## The browser image

`ghcr.io/ggrocco/icaro-agent-browser` is the agent base image (asdf, Node.js, and the Claude Code, Codex and Gemini CLIs) plus:

- Google Chrome stable, from Google's signed repository, with its signing key's fingerprint checked. Google ships no Linux Chrome for arm64, so the arm64 image has Debian's Chromium instead.
- `chromedriver` matching that Chrome, from Chrome for Testing.
- Pinned Playwright and Playwright MCP (`playwright-mcp`), with no bundled browser download.
- A light desktop: Xvfb, the openbox window manager, xterm and x11vnc.

Build it locally with `make image-agent image-browser`; see [`images/agent-browser`](../images/agent-browser/Dockerfile).

## Set up a browser profile

There is no built-in browser profile, because which sites the browser may reach is yours to decide. Add one to `~/.icaro/config/icaro.yaml`:

```yaml
profiles:
  browser:
    agent: claude                   # or codex, gemini
    # image defaults to ghcr.io/ggrocco/icaro-agent-browser:latest
    desktop:
      enabled: true
      resolution: 1920x1080         # 640x480 up to 7680x4320
      shm_mb: 2048                  # Chrome's shared memory; 64 to 16384
    egress:
      - api.anthropic.com           # the agent's provider
      - console.anthropic.com
      - claude.ai
      - github.com                  # the sites the browser may open
    runtime: io.containerd.kata.v2  # recommended, see below
```

Then run `icaro setup` to pull and pin the image, and start a session:

```sh
icaro claude --profile browser
```

Chrome goes through the session's egress proxy, so the [egress allowlist](sessions.md#egress-allowlist) applies to every page it loads: a site that is not listed fails to load. Chrome keeps its profile (cookies, local storage) in the session's home layer, so a login lasts as long as the session.

## What the agent gets

A desktop session's agent configuration gets a second MCP server, `browser`, running `playwright-mcp --cdp-endpoint http://127.0.0.1:9222`. It attaches to the Chrome that is already on the screen instead of launching its own, so what the agent does is what you see. The agent's preamble tells it about the browser and the [vault tools](vault.md#how-agents-use-it).

Chrome's DevTools endpoint and the VNC server listen only on the container's loopback interface. No other container, and no process on your machine, can reach them directly.

## Watch and take over

```sh
icaro session desktop SESSION_ID          # opens the session's desktop in the web UI
icaro session desktop SESSION_ID --print  # prints the link instead
```

The desktop page in the [web UI](ui.md) shows the session's screen with noVNC. It opens **view-only**. **Take control** lets you type and click, for example to solve a CAPTCHA or approve a sign-in prompt, and **Release control** hands it back. Desktop rows on the **Vault** page's audit table link back to it.

Control is a lease that one viewer window holds at a time. **Take control** asks the daemon for it, and the daemon passes that window's keyboard and mouse on only while it holds the lease; every other window, and this one before or after, stays view-only whatever the page sends. A second person who asks while you hold it is refused. The lease ends when you release it, when you close or lose the window, or after `computers.handoff_timeout` (30 minutes by default) without input from you.

The screen is streamed through the daemon (`docker exec … icaro tcp-relay 127.0.0.1:5900`), never through a `*.localhost` route. Opening it needs `write` scope and the same origin as the UI. The daemon reads what the viewer sends before it reaches the desktop: it passes the screen's own messages, keys and the pointer only under the lease, and refuses the rest, including clipboard text, which ends the view. Every open and close is recorded in the vault's audit trail as `desktop_open` and `desktop_close`, and every lease as `desktop_control` and `desktop_control_end`; if the open's record cannot be written, the view is refused.

## Run it in a microVM

Chrome's own sandbox needs Linux namespaces that the [container baseline](security.md#what-you-can-rely-on) forbids, so Chrome runs with `--no-sandbox`. Without a microVM, the container is the browser's only boundary against a malicious page, and the launcher logs a warning saying so. A browser that visits arbitrary sites deserves a stronger boundary: run the profile under [Kata Containers](sessions.md#microvms-kata-containers), where an exploit also has to escape a hardware-virtualized guest kernel.

## Troubleshooting

- **The desktop page says the session has no desktop.** The profile needs `desktop: {enabled: true}`, and sessions created before that change keep their old container. Create a new session.
- **A page does not load.** Add its host to the profile's `egress` list and create a new session. Chrome's own log and the desktop launcher's log are in `/tmp/icaro-desktop.log` inside the container (`icaro sh SESSION_ID -- cat /tmp/icaro-desktop.log`).
- **Chrome crashes on heavy pages.** Raise `desktop.shm_mb` or the session's memory limit (`limits.memory_mb`).
