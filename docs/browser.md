# Browser sessions

Some agent work needs a real browser: signing in to a dashboard, reproducing a bug in a web app, checking a preview, filling a form that has no API. A profile with a **desktop** gives each of its coding sessions a **computer**: a small Linux desktop with Google Chrome, in a container of its own, apart from the agent's ([ADR 0050](../blueprint/docs/adr/0050-session-desktop.md), [ADR 0053](../blueprint/docs/adr/0053-computers.md)). The agent drives it through the daemon's browser tools, and you can watch it or take control from the web UI. [Computers](computers.md) covers what every computer shares: its settings, what it reaches, its isolation, its image and its doctor checks. Logins and tokens come from the [vault](vault.md), and every read is audited.

> **Changed in this release.** A desktop used to put Chrome in the agent's own container, driven through Playwright MCP over a DevTools endpoint the agent could reach. It is now a computer, as described here. The agent's container runs the profile's ordinary image, with no Chrome, DevTools endpoint or Playwright MCP. See [Upgrading from the in-container browser](#upgrading-from-the-in-container-browser).

## Set up a browser profile

There is no built-in browser profile, because which sites the browser may reach is yours to decide. Add one to `~/.icaro/config/icaro.yaml`:

```yaml
profiles:
  browser:
    agent: claude                   # or codex, gemini
    desktop:
      enabled: true
      resolution: 1920x1080         # 640x480 up to 7680x4320
      shm_mb: 2048                  # Chrome's shared memory; 64 to 16384
    egress:
      - api.anthropic.com           # the agent's provider
      - console.anthropic.com
      - claude.ai
      - github.com                  # the sites the browser may open
```

Then start a session:

```sh
icaro claude --profile browser
```

The session's computer gets the profile's own `egress` list, as its browser had when it ran in the agent's container: a site that is not listed fails to load. It always reaches the session's own [preview](previews.md) as well. It runs on the profile's `runtime` when one is set; otherwise on the strongest the host has, Kata Containers or gVisor. On a host with neither, set `runtime: runc` in the profile to accept the weaker boundary of a plain container, or the computer does not start.

To give the desktop an allowlist, runtime or limits of its own, name a [computer profile](sessions.md#a-sessions-computer) instead. The desktop is then that computer, and its `resolution` and `shm_mb` go in the computer profile:

```yaml
computers:
  profiles:
    web:
      egress: ["*"]                 # any public host; never your LAN
      resolution: 1920x1080
profiles:
  browser:
    agent: claude
    computer: web
    desktop: {enabled: true}        # optional with a computer profile
    egress: [api.anthropic.com]     # the agent's own allowlist, apart from the browser's
```

## The computer image

A computer runs `computers.image`, `ghcr.io/ggrocco/icaro-computer` by default: Google Chrome stable (Debian's Chromium on arm64, where Google ships no Linux Chrome), a light desktop (Xvfb, openbox, x11vnc and fonts), and the `icaro` binary that supervises the browser. It holds no agent CLIs and no Node.js. The daemon pulls it on a computer's first start and pins its digest. Build it locally with `make image-computer`; see [`images/computer`](../images/computer/Dockerfile). [The image](computers.md#the-image) says how to check a released image's signature, and why `icaro doctor` warns about one built locally.

## What the agent gets

The agent is served the [browser tools](bots.md#browser-tools) on its `icaro` MCP server, all but `browser_handoff`: `browser_open`, `browser_snapshot`, `browser_click`, `browser_type`, `browser_steps` and the rest. The first call starts the computer. The tools read the page's accessibility tree and act with trusted input; there is no tool that runs a script in the page, and the agent never holds the browser's DevTools endpoint. Page text reaches the agent wrapped as untrusted data. The agent's preamble names the browser tools and the [vault tools](vault.md#how-agents-use-it).

While the session's preview runs, `browser_tabs` gives its address, such as `http://fix-login.localhost:8780/`, which the agent opens like any page. See [A session's computer](sessions.md#a-sessions-computer) for its preview route, its downloads and uploads, and its lifecycle: the browser profile, with its cookies and sign-ins, lives in `~/.icaro/computers/<session id>` until the session is removed.

## Watch and take control

```sh
icaro session desktop SESSION_ID          # opens the session's desktop in the web UI
icaro session desktop SESSION_ID --print  # prints the link instead
```

The desktop page in the [web UI](ui.md) shows the computer's screen with noVNC, starting the computer if it is not running. It opens **view-only**. **Take control** lets you type and click, for example to solve a CAPTCHA or approve a sign-in prompt, and **Release control** hands it back. While you hold control, the agent's browser tools are refused with `person_has_control`, and its element references are stale when you release it. Desktop rows on the **Vault** page's audit table link back to the page.

Control is a lease that one viewer window holds at a time. **Take control** asks the daemon for it, and the daemon passes that window's keyboard and mouse on only while it holds the lease; every other window, and this one before or after, stays view-only whatever the page sends. A second person who asks while you hold it is refused. The lease ends when you release it, when you close or lose the window, or after `computers.handoff_timeout` (30 minutes by default) without input from you.

The screen is streamed through the daemon (`docker exec … icaro tcp-relay 127.0.0.1:5900` in the computer), never through a `*.localhost` route. Opening it needs `write` scope and the same origin as the UI. The daemon reads what the viewer sends before it reaches the desktop: it passes the screen's own messages, keys and the pointer only under the lease, and refuses the rest, including clipboard text, which ends the view. Every open and close is recorded in the vault's audit trail as `desktop_open` and `desktop_close`, and every lease as `desktop_control` and `desktop_control_end`; if the open's record cannot be written, the view is refused.

## Isolation

Chrome's own sandbox needs Linux namespaces that the [container baseline](security.md#what-you-can-rely-on) forbids, so Chrome runs with `--no-sandbox`. That is why it runs in a computer: a container with its own internal network and egress proxy, which mounts nothing of the agent's, under Kata Containers or gVisor by default. A page that exploits Chrome reaches neither the agent's container, its worktree and credentials, nor your LAN. See [Isolation](computers.md#isolation) for the whole list, and [Doctor checks](computers.md#doctor-checks) for what `icaro doctor` reports about runtimes.

## Upgrading from the in-container browser

- **A profile that names the agent-browser image** (`image: ghcr.io/ggrocco/icaro-agent-browser…`) keeps working for one release: the image runs as an ordinary agent image, with its browser unused, and `icaro doctor` warns about it. Remove the profile's `image` setting to run the agent base image; the next release retires the agent-browser image.
- **A session created before the upgrade** keeps its old agent container until it stops. Stop and start it (`icaro session stop ID`, then `icaro session start ID`) to drop the browser from that container. At that start, the Playwright `browser` server that Ícaro wrote into the session's agent configuration is removed, unless you changed it.
- **The agent loses `browser_evaluate` and the other Playwright tools.** It uses the browser tools instead, which cover reading, clicking, typing, selecting, files and dialogs, but run no page scripts.

## Troubleshooting

- **The desktop page says the session has no desktop.** The profile needs `desktop: {enabled: true}` or a `computer`. Restart the daemon after changing the profile.
- **The computer does not start.** `icaro doctor` and the error say why: no free slot under `computers.max_active`, no runtime on this host (set the profile's `runtime`), or the image cannot be pulled. See [Troubleshooting computers](computers.md#troubleshooting).
- **A page does not load.** Add its host to the profile's `egress` list (or the computer profile's) and stop and start the session. The browser tools' log, with each call and its outcome, is `~/.icaro/computers/<session id>/browser.log`.
- **Chrome crashes on heavy pages.** Raise `desktop.shm_mb` (or the computer profile's `shm_mb`) or the computer's memory limit.
