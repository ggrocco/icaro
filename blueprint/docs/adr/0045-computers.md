# ADR 0045 — Computers: an isolated desktop and browser for each bot

**Status:** Proposed.
- Companion to [ADR 0043](0043-bots.md).
- Adds a session facet, the **computer**, and a container class with its own image.
- Builds on:
  - the container baseline and egress topology of [ADR 0012](0012-egress-proxy-and-home-layers.md);
  - gVisor ([ADR 0029](0029-gvisor-runtime.md));
  - the mount policy ([ADR 0011](0011-mount-policy.md)).
- Gated by spike S14.

## Context

A bot that operates web UIs needs a computer of its own: a display, a window manager and a real browser. Its signed-in sessions persist, nobody else uses them, and nothing on the host can be reached from them. That is the "VM with a browser" a person would give a new assistant.

What the studied projects do:

- **OpenBot.** The browser is the Electron app itself, in-process, as the user. Servers run one Xvfb "agent display" with Openbox, shared by every bot, plus one Computer Use daemon for the whole host. There is no per-bot computer, and no private-address filter on the browser.
- **Nod.** One Chromium container per owner, hardened (read-only, cap-drop ALL, tmpfs), headed on Xvfb with `--no-sandbox`. It is driven over a `docker exec` stdio bridge to a `0600` Unix socket inside the container, so no port is exposed. Its egress goes through a local proxy that resolves each name, refuses the host if any answer is non-public, and dials the pinned address. One profile and one browser serve every session.

Ícaro's own constraints:
- **Seccomp.** Ícaro's seccomp profile removes `unshare`, `setns` and `mount`, so Chromium's own sandbox (user namespaces) cannot start in a baseline container.
- **No IP check in the proxy.** The current egress proxy checks hostnames but not the addresses they resolve to (a known gap, tracked separately). A browser that follows arbitrary links makes that gap matter.

## Decision

### What a computer is

A **computer** is an optional facet of a bot session ([ADR 0043](0043-bots.md)): **one container per bot** that runs:

- **The supervisor,** `icaro computer-host`, the static `icaro` binary as PID 1's child under `tini`. It starts and watches the processes below, holds Chromium's DevTools pipe, and serves the daemon (below).
- **Xvfb,** with `-nolisten tcp` and a screen size from the computer profile (default 1280×800×24).
- **Openbox,** with no menus, panel, terminal or file manager.
- **Chromium,** from the image's distribution packages, launched headed on that display with the flags below and an enterprise policy file baked into the image.

The image, `ghcr.io/ggrocco/icaro-computer:<version>`, is built and published by the release workflow beside the agent base image: signed, with SBOM and provenance. A computer starts from the digest pinned when it is created.

### Computer profiles

A bot names a computer profile. These are operator configuration, like agent profiles:

```yaml
computers:
  max_active: 2          # computers running at once
  idle_timeout: 15m      # stop a computer this long after its last browser call
  profiles:
    web:
      egress: ["*"]                     # any public host; see "Network"
      runtime: runsc                    # default on Linux when registered
      screen: 1280x800
    vendor-portal:
      egress: ["portal.vendor.com", "*.vendor-cdn.com", "private:billing.lan:443"]
```

### Isolation invariants

1. **One computer per bot, never shared.**
   - Chromium's profile is the bot's own directory, `~/.icaro/bots/<id>/browser`, mounted read-write at the profile path. Cookies, storage and signed-in sessions never leave the bot.
   - `icaro bot computer reset <bot> --yes` wipes the profile.
2. **The container baseline is unchanged:**
   - non-root;
   - `--cap-drop ALL`, `no-new-privileges`;
   - Ícaro's seccomp profile;
   - a read-only root;
   - tmpfs for `/tmp`, the home directory and `/dev/shm` (sized by the profile, default 512 MiB);
   - `limits` (default 2048 MiB of memory for a computer);
   - no Docker socket, no host network.

   **Chromium runs with `--no-sandbox`**, because its sandbox needs the user namespaces the baseline forbids. The container is the boundary, as in Nod. Loosening seccomp for one class of container was rejected (see Alternatives).
3. **gVisor by default where it exists.**
   - On Linux a computer profile's `runtime` defaults to `runsc` when Docker has it registered.
   - `runtime: runc` must be set explicitly, and `icaro doctor` warns about it.
   - Docker Desktop on macOS has no gVisor. There, computers run on `runc` inside Docker Desktop's VM, and doctor says so.

   A runtime registered with Docker that boots a microVM per container (for example Kata on a KVM host) is selected through the same `runtime` key, with no design change.
4. **Each computer has its own network and proxy:**
   - an internal network `icaro-computer-<bot>`;
   - its own egress proxy container with the computer profile's allowlist.

   The proxy differs from an agent profile's in three ways:
   - **Resolved-address guard.** It resolves each name itself, **refuses the host if any answer is in a blocked range**, and dials the address it checked: loopback, private, link-local and metadata ranges, CGNAT, multicast, NAT64 and 6to4 to blocked IPv4, ULA. This is the shared guard behind the integration executor's SSRF checks, so there is no rebinding window. A computer cannot ship until the agent egress proxy has the same guard.
   - **Ports.** Only 443, and 80 for plain HTTP, unless an entry names a port.
   - **The `*` entry** means any public host. It is accepted only in computer profiles.

   **Private targets need an explicit `private:host[:port]` entry**, for example a LAN app, or a preview reached by its routed name. The computer joins no other network, so it cannot reach the bot's agent container, other computers, previews or the daemon.

   Chromium is launched with:
   - `--proxy-server`, and `--proxy-bypass-list=<-loopback>`, so even loopback goes through the guard;
   - `--disable-quic`;
   - `--force-webrtc-ip-handling-policy=disable_non_proxied_udp`;
   - `--disable-background-networking`.
5. **The computer listens on nothing:**
   - no DevTools port, since Chromium runs with `--remote-debugging-pipe`;
   - no VNC;
   - no X over TCP.

   The daemon reaches the supervisor only through `docker exec -i <computer> icaro computer-bridge`. The bridge relays length-prefixed frames over stdio to the supervisor's `0600` Unix socket inside the container, as Nod does. It works under gVisor and needs no host socket mount.

   **The bot's agent container never reaches its computer.** They share no network, volume or namespace. The agent drives the browser only through the daemon's tools ([ADR 0046](0046-browser-tools.md)).
6. **No credentials in the computer:**
   - no agent home;
   - no profile secrets or `inject` token;
   - no worktree;
   - no environment secrets.

   A saved login's value reaches it only for the duration of one entry, over the bridge, held in the supervisor's memory ([ADR 0047](0047-vault.md)).

### Chromium configuration

A managed policy file in the image:
- turns off Chromium's own password manager, autofill, sync, sign-in, extensions, the DevTools UI, printing, and the built-in PDF viewer's downloads prompt;
- blocks `file:`, `chrome:`, `chrome-extension:`, `devtools:` and `view-source:` URLs;
- sets the download directory.

Passkey and WebAuthn requests are made to fail, as Nod does, so a site falls back to a password the vault can hold. Ícaro does no fingerprint spoofing: no user-agent, client-hint or WebGL rewriting.

### Files

- **Downloads.** Downloads land in the computer's download directory, which is the bot's `downloads/`. The daemon copies a finished download into the bot's workspace at `/workspace/downloads/`. The copy takes regular files only, no symlinks, and refuses anything over `limits` for downloads (default 512 MiB per file). It is written to a temporary file, then renamed.
- **Uploads.** An upload is staged by the daemon from the bot's workspace into the computer, with the same checks, and set on the page with CDP (ADR 0046).
- **Host-side reads.** Every host-side read of these directories opens through an `os.Root`, non-blocking, and checks the file type and size first. A computer controls their contents.

### Lifecycle

- **Start.** A computer starts on its bot's first browser tool call. Starting it creates its network and proxy, then the container. It is stopped after `computers.idle_timeout` with no browser call, and when its bot pauses, archives or is removed. The profile directory stays.
- **Cap.** At most `computers.max_active` computers run at once. A browser call over the cap waits up to 60 s for a slot, then fails with "no computer is free".
- **Reconciliation.** At daemon start ([ADR 0006](0006-session-persistence-recovery.md)), a running computer whose bot session is still valid is re-attached; any other is stopped.
- **Tab state.** The supervisor saves each tab's last URL, with query, fragment and userinfo removed, plus a **fenced** flag: an action was in flight when contact was lost. After a Chromium crash or a computer restart, unfenced tabs reopen at their saved URL. A fenced tab is not reopened until the bot or a person asks, because its last click may have taken effect.

### macOS and the "VM" boundary

- **Linux.** With gVisor, each computer gets its own user-space kernel inside a container, which is the boundary this ADR relies on.
- **macOS.** Docker Desktop runs every container in one Linux VM, so computers are separated from each other only by containers. A per-computer microVM (Apple Containerization), or a bundled VM runtime that brings gVisor to macOS, is a separate decision, recorded in the [deferred designs](../02-decisions-risks.md#deferred-designs).

## Alternatives considered

- **A browser inside the agent container.**
  - Gains: simplest, and the agent drives it with Playwright directly.
  - Against: the browser profile, its cookies and any filled password would sit beside the agent CLI and its credentials, with the agent able to read the profile files. The vault (ADR 0047) would be meaningless.
- **One shared browser with a tab per bot (Nod).**
  - Gains: one container.
  - Against: shared cookies and sessions across bots that work in parallel.
- **A seccomp variant that allows user namespaces, so Chromium keeps its sandbox.**
  - Gains: defence in depth inside the container.
  - Against: it widens the kernel surface of exactly the container that renders untrusted pages, and needs a second profile to maintain. Under gVisor the gain is small. Spike S14 measures it; revisit if gVisor is unavailable on a supported platform.
- **Firecracker or Kata per computer now.**
  - Gains: a VM per bot.
  - Against: both need KVM, which hosted CI and most laptops' Docker VMs lack (ADR 0029). The `runtime` key leaves the door open.
- **A full remote desktop (VNC, Sunshine/Moonlight) as the control surface.**
  - Gains: drives any app.
  - Against: bots in v1 operate websites. CDP gives structured snapshots and exact input, and VNC would add a WebSocket transport and a heavy dependency (ADR 0048).

## Consequences

- **Isolation.** Each bot gets a browser that is isolated from other bots, from its own agent process, from the host and from the LAN. Signed-in sessions persist per bot.
- **Cost.** A running computer costs roughly 1–2 GiB of memory plus a proxy container, bounded by `computers.max_active` and the idle timeout. Spike S14 measures the numbers on the reference machine.
- **New state:**
  - the computer image in the release;
  - `computers.*` configuration;
  - per-bot networks and proxies;
  - the `icaro computer-host` and `icaro computer-bridge` subcommands;
  - `~/.icaro/bots/<id>/{browser,downloads}`.
- **Weaker on macOS.** macOS computers are weaker than Linux ones until a VM runtime is decided. Doctor and the docs say so.
- **The shared address guard is a prerequisite.** It closes the same gap for agent profiles.
- **Implementation is [Phase 21](../phases/21-computers.md)**, after spike S14.

## Open questions

1. Is 512 MiB of `/dev/shm` enough for heavy pages under gVisor, or should Chromium run with `--disable-dev-shm-usage`? S14 measures both.
2. Should computer profiles allow `egress: ["*"]` by default, or require a list, with `*` as an explicit opt-in that doctor reports?
3. Should a coding session (not only a bot) be able to have a computer, so an agent can check its preview in a real browser? It would need a `private:` route to that session's preview only.
