# ADR 0053 — Computers: an isolated desktop and browser for each bot

**Status:** Accepted. The open questions are settled below. Spike S15 needs a KVM host and Docker Desktop for macOS, so [Phase 23](../phases/23-computers.md) is built and tested on runc, and on runsc in the `gvisor` CI job; S15 must pass before computers are released, and the Kata default waits on spike S14.
- Companion to [ADR 0051](0051-bots.md).
- Adds a session facet, the **computer**, and a container class with its own image.
- **Amends [ADR 0050](0050-session-desktop.md).** For a bot, the browser desktop moves out of the agent's container into its own. The desktop's image layers, its viewer and its relay are reused.
- Prefers the microVM runtime of [ADR 0048](0048-microvm-runtime.md).
- Builds on the egress topology of [ADR 0012](0012-egress-proxy-and-home-layers.md) and the mount policy of [ADR 0011](0011-mount-policy.md).
- Gated by spike S15.

## Context

[ADR 0050](0050-session-desktop.md) gives a session a browser desktop in the **agent's own container**:
- Xvfb, openbox and x11vnc;
- Chrome, with its DevTools endpoint (CDP) on the container's loopback (`127.0.0.1:9222`);
- Playwright MCP attached to it;
- Chrome's profile in the session's home layer.

People watch it through an authenticated WebSocket that the daemon relays to x11vnc over `docker exec … icaro tcp-relay`, rendered with noVNC. That is the right shape for an interactive coding session, where the agent and the browser work as one.

It cannot give a bot a browser **it cannot read into**:
- **CDP is open to every process in the container.** Any process there can attach to CDP on loopback and run `Runtime.evaluate` in any page. That includes the agent and anything a page tricks it into running. It can read cookies, local storage, and the value of any field after it was filled: a password typed by the vault, or by a person taking over.
- **The agent can read Chrome's profile files.** They sit in the agent's home layer.
- **The vault returns the password.** So `vault_get` ([ADR 0049](0049-vault.md)) must hand the password to the agent, and ADR 0049 records that the agent "holds it in its context and can leak it".

The browser also shares the agent profile's egress allowlist. A bot needs the provider's API for its agent and a different set of websites for its browser.

What the studied projects do:
- **Nod.** One hardened Chromium container per owner, separate from the workspace. It is driven over a `docker exec` stdio bridge to a `0600` socket inside the container, so no port is exposed. Its egress goes through a proxy that resolves each name, refuses the host if any answer is non-public, and dials the pinned address.
- **OpenBot.** Its browser lives in its app, as the user, with no private-address filter.

## Decision

### What a computer is

A **computer** is an optional facet of a bot session ([ADR 0051](0051-bots.md)): **one container per bot, separate from the bot's agent container.** It runs:

- **The supervisor,** `icaro computer-host`, the static `icaro` binary under `tini`. It starts and watches the processes below, holds Chromium's DevTools connection as a **pipe** (`--remote-debugging-pipe`), not a port, and serves the daemon (below).
- **The desktop of ADR 0050:** Xvfb (`-nolisten tcp`), openbox, and x11vnc bound to the container's loopback for people's live view ([ADR 0056](0056-computer-takeover.md)).
- **Chrome:** Google Chrome stable on amd64, Debian's Chromium on arm64, as in ADR 0050's image. It runs with the flags below and an enterprise policy file.

**The image.** The image, `images/computer`, is built from the same desktop and browser layers as `images/agent-browser`, but contains **no agent CLIs, no Node.js, no Playwright and no xterm**. It is built and published with signatures, SBOM and provenance like the other images. A computer starts from the digest pinned when it is created.

### Computer profiles

A bot names a computer profile. These are operator configuration, like agent profiles:

```yaml
computers:
  max_active: 2          # computers running at once
  idle_timeout: 15m      # stop a computer this long after its last use
  profiles:
    web:
      egress: ["*"]                     # any public host; see "Network"
      runtime: io.containerd.kata.v2    # see "Runtime"
      resolution: 1920x1080
      shm_mb: 2048
    vendor-portal:
      egress: ["portal.vendor.com", "*.vendor-cdn.com", "private:billing.lan:443"]
```

### Isolation invariants

1. **One computer per bot, never shared.** Chrome's profile is the bot's own directory, `~/.icaro/bots/<id>/browser`. It is mounted only into the computer, never into the agent container. Cookies, storage and signed-in sessions never leave the bot. `icaro bot computer reset <bot> --yes` wipes the profile.
2. **The container baseline is unchanged:**
   - non-root;
   - `--cap-drop ALL`, `no-new-privileges`;
   - Ícaro's seccomp profile;
   - a read-only root;
   - tmpfs for `/tmp` and the home directory;
   - `/dev/shm` from the profile;
   - `limits`;
   - no Docker socket, no host network.

   Chrome runs with `--no-sandbox`, for the reason ADR 0048 gives.
3. **Runtime: the strongest one the host has.**
   - **Default.** A computer profile's `runtime` defaults to Kata (`io.containerd.kata.v2`, [ADR 0048](0048-microvm-runtime.md)) when its doctor check passes (a usable `/dev/kvm`, `kata-runtime check`), otherwise to `runsc` when Docker has it registered.
   - **Explicit runc.** `runc` must be set explicitly, and doctor warns about it. On Docker Desktop, which has neither, computers run on `runc` inside Docker Desktop's VM, and doctor says so.
   - **Why Kata first.** ADR 0048 notes that Chrome is slow under gVisor, with known incompatibilities. Spike S15 measures both, and if gVisor fails it, a `runsc` default is dropped in favour of `runc` with a warning.
4. **Each computer has its own network and proxy:**
   - an internal network `icaro-computer-<bot>`;
   - its own egress proxy with the computer profile's allowlist.

   The proxy differs from an agent profile's in three ways:
   - **Resolved-address guard.** It **resolves each name itself, never dials an address in a blocked range, and dials the address it checked**. A name whose answers are all blocked is refused; one with both public and blocked answers is dialed only at its public addresses ([ADR 0057](0057-egress-address-guard.md)). The blocked ranges are loopback, private, link-local and metadata, CGNAT, multicast, NAT64 and 6to4 to blocked IPv4, and ULA. This is the guard behind the integration executor's SSRF checks, moved into a shared package, so there is no rebinding window. Computers do not ship until the agent egress proxy has the same guard.
   - **Ports.** Only 443, and 80 for plain HTTP, unless an entry names a port.
   - **The `*` entry** means any public host. It is accepted only in computer profiles.

   Private targets need an explicit `private:host[:port]` entry. The computer joins no other network, so it cannot reach the bot's agent container, other computers, previews or the daemon.

   Chrome is launched with:
   - `--proxy-server`, and `--proxy-bypass-list=<-loopback>`, so even loopback goes through the guard;
   - `--disable-quic`;
   - `--force-webrtc-ip-handling-policy=disable_non_proxied_udp`;
   - `--disable-background-networking`.
5. **The computer exposes nothing to a network:**
   - no DevTools port, since Chrome runs with `--remote-debugging-pipe`;
   - x11vnc on the container's loopback only;
   - no X over TCP.

   The daemon reaches the supervisor only through `docker exec -i <computer> icaro computer-bridge`, which relays length-prefixed frames over stdio to the supervisor's `0600` Unix socket inside the container. It reaches x11vnc with ADR 0050's `icaro tcp-relay`. Both work the same under runc, gVisor and Kata.

   **The bot's agent container never reaches its computer.** They share no network, volume or namespace. The agent drives the browser only through the daemon's tools ([ADR 0054](0054-browser-tools.md)).
6. **No credentials in the computer:**
   - no agent home;
   - no profile secrets or `inject` token;
   - no worktree;
   - no environment secrets.

   A vault value reaches it only for one sign-in, over the bridge, held in the supervisor's memory ([ADR 0055](0055-vault-sign-in.md)).

### Chrome configuration

A managed policy file in the image:
- turns off Chrome's own password manager, autofill, sync, sign-in, extensions and printing;
- blocks `file:`, `chrome:`, `chrome-extension:`, `devtools:` and `view-source:` URLs, which also keeps the DevTools UI from opening;
- sets the download directory.

The DevTools UI is kept out by the `devtools:` block, not by `DeveloperToolsAvailability`: that policy also refuses `Target.createTarget` over the DevTools pipe, which the daemon needs (found while building [Phase 23](../phases/23-computers.md)).

Passkey and WebAuthn requests are made to fail, so a site falls back to a password the vault can hold: the computer has no USB, Bluetooth or platform authenticator, and the policy blocks the Web Bluetooth, USB and HID APIs and Chrome sign-in. Ícaro does no fingerprint spoofing.

### Files

- **Downloads.** Downloads land in the computer's download directory, which is the bot's `downloads/`. The daemon copies a finished download into the bot's workspace at `/workspace/downloads/`. The copy takes regular files only, no symlinks, and refuses anything over the download cap (default 512 MiB per file). It is written to a temporary file, then renamed.
- **Uploads.** An upload is staged by the daemon from the bot's workspace into the computer, with the same checks.
- **Host-side reads.** Every host-side read of these directories opens through an `os.Root`, non-blocking, and checks the file type and size first.

### Lifecycle

- **Start.** A computer starts on its bot's first browser tool call, or when a person opens its live view. Starting it creates its network and proxy, then the container. It is stopped after `computers.idle_timeout` with no use, and when its bot pauses, archives or is removed. The profile directory stays.
- **Cap.** At most `computers.max_active` computers run at once. A browser call over the cap waits up to 60 s for a slot, then fails with "no computer is free".
- **Reconciliation.** At daemon start ([ADR 0006](0006-session-persistence-recovery.md)), a running computer whose bot session is still valid is re-attached; any other is stopped.
- **Tab state.** The daemon saves each tab's thread and last URL, with query, fragment and userinfo removed, plus a **fenced** flag: an action was in flight when contact was lost. After a Chrome crash or a computer restart, unfenced tabs reopen at their saved URL. A fenced tab is not reopened until the bot or a person asks. (Settled question 4.)

### Session desktops stay as they are

*(Superseded by settled question 3: a session desktop is now a computer.)*

ADR 0050's desktop facet stays for interactive coding sessions: the agent and the browser together, driven by Playwright MCP. Two things change:
- A vault login whose delivery is `sign_in` ([ADR 0055](0055-vault-sign-in.md)) cannot be read there. Its password can be entered only by a computer.
- A coding session can have a computer too, and a session desktop is now one (settled questions 2 and 3).

## Alternatives considered

- **Keep the browser in the agent's container (ADR 0050) and hide CDP from the agent.**
  - Gains: one container.
  - Against: the agent process, and anything it runs, shares the user, the network namespace and the files with Chrome. No in-container rule stops it from attaching to the browser or reading its profile.
- **One shared browser with a tab per bot (Nod).**
  - Gains: one container.
  - Against: shared cookies and sessions across bots that work in parallel.
- **A seccomp variant that allows user namespaces, so Chrome keeps its sandbox.**
  - Gains: defence in depth inside the container.
  - Against: it widens the kernel surface of exactly the container that renders untrusted pages. Under Kata the guest kernel already gives the stronger boundary.
- **Playwright MCP in the computer, exposed to the agent through a relay.**
  - Gains: agents already know it.
  - Against: it exposes `browser_evaluate` and the whole page to the agent, which defeats ADR 0055's sign-in.

## Consequences

- **Isolation.** Each bot gets a browser isolated from other bots, from its own agent process, from the host and from the LAN, in a microVM where KVM exists. Signed-in sessions persist per bot.
- **Cost.** A running computer costs roughly 1–2 GiB of memory plus a proxy container, bounded by `computers.max_active` and the idle timeout. Spike S15 measures it under Kata and gVisor.
- **New state:**
  - the `computer` image in the release;
  - `computers.*` configuration;
  - per-bot networks and proxies;
  - the `icaro computer-host` and `icaro computer-bridge` subcommands;
  - `~/.icaro/bots/<id>/{browser,downloads,uploads}` (settled question 5).
- **Weaker on macOS.** Computers on macOS (Docker Desktop) have neither Kata nor gVisor. Doctor and the docs say so.
- **The shared address guard is a prerequisite.** It closes the same gap for agent profiles.
- **Coding sessions lose Playwright MCP.** With session desktops on computers (settled question 3), an agent checking a preview uses the browser tools, with no page scripts.
- **Implementation is [Phase 23](../phases/23-computers.md).** Spike S15 must pass before computers are released.

## Settled questions

1. **`*` is an explicit opt-in.** A computer profile without an `egress` list reaches no website: its browser can open `about:blank` and nothing else. Reaching any public host takes `egress: ["*"]` written in the profile, which `icaro doctor` reports as information. `*` stays refused in agent profiles.
2. **A coding session can have a computer.** A session whose profile names a computer profile gets one, built like a bot's:
   - its own container, internal network and egress proxy, under the computer profile's allowlist;
   - a browser profile in the session's own directory, removed with the session;
   - the browser tools ([ADR 0054](0054-browser-tools.md)) on the session's MCP socket, so its agent never holds CDP;
   - one automatic private entry in its proxy, for the session's own preview, and no other private target unless the computer profile lists one.

   `browser_handoff` ends a bot delivery, so it is a bot tool. A person takes control of a session's computer from its viewer ([ADR 0056](0056-computer-takeover.md)).
3. **Session desktops move to computers.** A profile's `desktop` facet ([ADR 0050](0050-session-desktop.md)) now gives the session a computer (point 2) instead of a browser in the agent's container:
   - the agent container runs the profile's ordinary image, with no Chrome, CDP endpoint or Playwright MCP;
   - the session's desktop page shows the computer, through the same viewer and relay;
   - the agent drives the browser with the browser tools, and has no `browser_evaluate`.

   `images/agent-browser` stops being the desktop image. A profile that still names it keeps working for one release, with a doctor warning, before the image is retired. This amends ADR 0050 again: its viewer, relay and noVNC page stay, its in-container browser goes.
4. **Tab state is the daemon's, not the supervisor's.** Settled while building the browser tools. Only the daemon knows which thread opened a tab and which action was in flight when contact was lost, so its store keeps the tabs (`computer_tabs`), and the supervisor keeps no state. A reset forgets them with the browser profile.
5. **How files cross.** Settled while building downloads and uploads. The agent container and the computer still share no directory; every file crosses through the daemon.
   - **Downloads are named by id.** The daemon has the browser save each download under its download id (`Browser.setDownloadBehavior` with `allowAndName`) and report its progress, so no name a page chooses is ever a path on the host. A download over the cap (`computers.max_file_mb`, default 512) is cancelled as soon as its size shows.
   - **The copy never replaces a file.** A finished download is opened through an `os.Root` of the downloads directory with `safefile.Open`, then written through the workspace's own `os.Root` (the session manager's `SaveBotFile`) to a hidden temporary file that is hard-linked into place, as `name (2).ext` and so on when the name is taken. The page's name is cut to its last path element, cleared of control characters and leading dots, capped at 120 bytes, and redacted ([ADR 0055](0055-vault-sign-in.md)). The browser's copy is then removed.
   - **Downloads belong to a thread.** A download is the thread's whose tab's frame began it; one with no such tab is shown to every thread of the bot.
   - **Uploads are staged read-only.** The daemon copies the named workspace files into a new directory under `~/.icaro/bots/<id>/uploads`, which the computer mounts read-only at `/computer/uploads`, so it cannot change what it is given. A page reads a file when its form is sent, so the last 8 uploads stay staged, and a computer's start clears them.
6. **A session's computer, as built.** Settled while building computers for coding sessions (point 2).
   - **Who has one.** An interactive agent session and an agent step, whose profile names a computer profile (`profiles.<name>.computer`). It runs only while the session runs: stopping the session stops it, and removing the session, or ending the step, removes it with its directory, `~/.icaro/computers/<session id>`, which holds the browser profile, downloads, uploads and browser log.
   - **Its preview is a route, not an address range.** The automatic private entry of point 2 is one route in the computer's proxy, `<preview host>:<previews.http_port>=<service alias>:<port>`, for the session's running preview. A request for the address people open, such as `http://fix-login.localhost:8780`, is dialed straight to the preview's routed service, private addresses allowed; any other name or port, the alias included, goes through the allowlist as usual. The preview proxy is never in the path, where a forged `Host` header would reach another session's preview. The `Host` header stays the preview's own, which dev servers that check it accept.
   - **The proxy joins the previews' network** to make that dial, with no alias; the computer stays on its internal network only. Preview containers can then reach the proxy. That gives them nothing: they already reach the internet and each other on that network, and a computer's proxy injects no credentials.
   - **The route is part of the computer.** It is kept on the computer's record. A new or gone preview port restarts the computer with the new route, and after a daemon restart a running computer is kept only while its route is still current.
   - **Tools and files.** The browser tools are served on the coding sessions' MCP server, all but `browser_handoff`, and only to a session whose profile names a computer profile. A session has one thread, its own id, and no delivery. Downloads go to the session's `/workspace/downloads` and uploads come from its `/workspace`, through the session manager's `SaveSessionFile` and `CopySessionFile`, which work as the bot ones do on the session's worktree or run workspace.
   - **The desktop shows the computer.** A session whose profile names a computer profile shows the computer on its desktop page, starting it if needed, and its Take control is the computer's lease ([ADR 0056](0056-computer-takeover.md)), which the agent's browser tools respect.
7. **Session desktops, as built.** Settled while moving session desktops to computers (point 3).
   - **Which computer.** A profile that names a computer profile gives its sessions that computer, desktop or not, and its `desktop` may not set `resolution` or `shm_mb`: the computer profile does. A desktop profile that names none implies one, `desktop:<profile>`, which has what its browser had in the agent's container: the profile's own egress list and runtime, at the desktop's screen size and `/dev/shm`. With no runtime set, it takes the strongest the host has, as any computer does; on a host with neither Kata nor gVisor, the profile sets `runtime: runc` to accept a plain container. A computer profile's name has no colon, so the two never meet, and bots cannot name an implied one.
   - **The agent's container is ordinary.** It runs the profile's image with the keep-alive command and the default `/dev/shm`, with no display, Chrome or DevTools endpoint, and the agent configuration has no `browser` MCP server. The one that ADR 0050 wrote into a session's layer is removed at the session's next start, unless the user changed it. A desktop profile's default image is the agent base image.
   - **The agent learns the computer from its preamble,** which names the browser tools and the vault tools, and its preview from `browser_tabs`, which gives the address of the session's running preview.
   - **One desktop path.** The daemon no longer relays a session container's own VNC server, and a session's lease is always its computer's, kept in the store, so the in-memory session lease of [ADR 0056](0056-computer-takeover.md) (its settled question 7) goes. A session with neither a desktop nor a computer profile has no desktop page.
   - **The retired image.** A profile that names `icaro-agent-browser`, under any registry, tag or digest, runs it as an ordinary agent image, and `icaro doctor` warns, naming the profiles. The image is still built and released for that one release.
