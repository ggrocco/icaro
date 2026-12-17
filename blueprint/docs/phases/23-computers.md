# Phase 23 — Computers, browser tools and takeover

**Objective:** a bot, or a coding session, can have its own isolated computer: a desktop and browser in a separate hardened container, in a microVM where KVM exists, with its own network and address-guarded egress. Agents drive it only through daemon browser tools, and people watch it and take control through a lease the daemon enforces. Proposed in [ADR 0053](../adr/0053-computers.md), [ADR 0054](../adr/0054-browser-tools.md) and [ADR 0056](../adr/0056-computer-takeover.md). It reuses the desktop layers, viewer and relay of [Phase 20](20-browser-microvm.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. Entry also needs:

- ADRs 0053, 0054 and 0056 **accepted**, with their open questions settled:
  - the `*` egress default;
  - computers for coding sessions;
  - moving session desktops to computers;
  - snapshot images;
  - a batch tool;
  - viewing scope;
  - unanswered handoffs.

  A change to any of them is made in the ADR first, then here. *(Done: all three are accepted. `*` is an explicit opt-in; coding sessions can have a computer, and session desktops move to computers; a snapshot can carry a viewport image, and `browser_steps` runs a batch; watching needs `write`; an unanswered handoff waits like an approval. See each ADR's settled questions.)*
- [Phase 22](22-bots.md) done, and Phase 20's browser image, desktop viewer and Kata runtime built (spike S14 passed for Kata). *(Both phases are built; spikes S11, S16 and S14 are open, as each needs real logins or a KVM host. Phase 23 is built on runc and runsc meanwhile, and the Kata default waits on S14.)*
- The **resolved-address guard** shared with the integration executor is in the agent egress proxy: refuse a host if any answer is in a blocked range, dial the checked address, and apply a port policy. *(Done: [ADR 0057](../adr/0057-egress-address-guard.md) and [ADR 0058](../adr/0058-egress-allowlist-ports.md), in `internal/netguard`.)*
- Spike **S15** passed. *(Open. It needs a KVM host for Kata and Docker Desktop for macOS. As Phases 16 and 22 did with their spikes, the phase is built and tested meanwhile, here on runc and in the `gvisor` CI job on runsc, and S15 must pass before computers are released.)*

## Spike S15 — a computer under Ícaro's baseline

Run before any other deliverable, on the reference Linux machine (with KVM) and on Docker Desktop for macOS.

- [ ] Build the computer image from the agent-browser image's desktop and browser layers: Chrome or Chromium, Xvfb, openbox, x11vnc, fonts, `tini`, the static `icaro` binary and the policy file. No agent CLIs, Node.js, Playwright or xterm.
- [ ] Start it under the full baseline with `--no-sandbox`, on each runtime: Kata, runsc and runc. Record:
  - start time to the first page;
  - resident memory with 1 and with 5 tabs;
  - `/dev/shm` use;
  - crashes over a 30-minute browsing script.

  The proposed pass criteria:
  - first page in under 5 s;
  - under 1.5 GiB with 5 typical tabs;
  - no crash in the script.

  A runtime that fails is not a computer default (ADR 0053, invariant 3).
- [ ] Drive Chrome through `docker exec -i … icaro computer-bridge` to the supervisor holding `--remote-debugging-pipe`, on each runtime. Measure the round-trip time of a CDP call. Check that the agent-browser image's CDP-on-port mode is absent.
- [ ] Check the proxy guard from inside the computer. These must all fail:
  - a name resolving to 127.0.0.1, 169.254.169.254, 10/8 and the Docker bridge;
  - a rebinding name;
  - QUIC and WebRTC UDP;
  - a non-443 port.

## Deliverables

- [x] **Computer image.** `images/computer`, built, signed (cosign), with SBOM and provenance in the release workflow beside the agent images. A computer uses the digest pinned when it is created. The policy file disables the password manager, autofill, sync, extensions, the DevTools UI and printing, blocks the non-web schemes, and makes WebAuthn fail. *(Built: the image, its policy, the release and CI jobs, and `TestComputerImage`, which runs it under the baseline and checks the blocked schemes and the listening sockets. The DevTools UI is kept out by the `devtools:` block, as `DeveloperToolsAvailability` also refuses the daemon's `Target.createTarget`. A computer pins the digest `computers.image` resolves to at its first start, and keeps it until a reset.)*
- [ ] **Supervisor and bridge.**
  - `icaro computer-host`, under `tini`, starts Xvfb (`-nolisten tcp`), openbox, x11vnc (loopback, `-nosel`) and Chrome with the ADR 0053 flags, holds the DevTools pipe, and serves a `0600` Unix socket.
  - `icaro computer-bridge` relays length-prefixed frames over stdio.
  - Per-tab state (a clean URL, `fenced`) is saved and reopened after a crash.

  *(Built: `internal/computer/host` and the hidden `computer-host` and `computer-bridge` commands. The supervisor restarts the display, window manager, VNC server and browser when they exit, and reports `Icaro.browserStarted` and `Icaro.browserExited`. Per-tab state comes with the browser tools.)*
- [x] **Computer profiles and lifecycle.**
  - `computers.max_active`, `computers.idle_timeout`, `computers.handoff_timeout` and `computers.profiles.<name>` (egress, runtime, resolution, shm_mb, limits).
  - The runtime defaults to Kata where its doctor check passes, else runsc where registered; runc only when set.
  - A per-bot internal network and egress proxy with the address guard and the port policy. `*` is accepted in computer profiles only; `private:` entries are explicit.
  - Lazy start, idle stop and startup reconciliation.
  - `icaro bot computer reset <bot> --yes`.

  *(Built: `internal/computer` (the manager: one loop owns starts, stops, the cap with its one-minute wait for a slot, idle stops and reconciliation), `container.DockerComputers` (the network, the proxy in `egress-proxy --computer` mode and the computer container, swept by label), `--computer` on `icaro bot create` and `edit`, and `icaro bot computer show`, `stop` and `reset`. Until Docker answers, the manager settles only stopped computers and leaves running ones to reconciliation, so pausing a bot never waits on Docker. On macOS, whose Docker Desktop has neither Kata nor runsc, runc is the default, as ADR 0053 says. The browser tools are the first callers of the lazy start.)*
- [x] **Files.** Downloads land in the bot's `downloads/` and are copied into `/workspace/downloads/` by a guarded copy. Uploads are staged from `/workspace`. *(Built: downloads saved under their ids and copied through the workspace's `os.Root` by `session.Manager.SaveBotFile`, never replacing a file; uploads staged by `CopyBotFile` into `~/.icaro/bots/<id>/uploads`, mounted read-only at `/computer/uploads`; both capped by `computers.max_file_mb`. See ADR 0053, settled question 5.)*
- [x] **CDP client.** `internal/computer/cdp`: framed JSON over the bridge, with only the methods ADR 0054 lists, and a fuzz target for its message decoder (`FuzzDecode`).
- [ ] **Browser tools** on the bot MCP socket, as listed in ADR 0054:
  - snapshots with revisioned references, caps, diffs, challenge detection and URL redaction;
  - trusted input with actionability and hit-test checks;
  - typing that refuses password, code and card fields;
  - settling;
  - tool timeouts;
  - per-tab queues owned by the computer's goroutine;
  - holds at the dispatch layer;
  - fencing;
  - the untrusted-data envelope;
  - `browser_snapshot {image: true}`, with `browser_screenshot`'s refusals;
  - `browser_steps`, a batch of up to 20 steps with each step's checks.

  *(Partly built: `browser_tabs`, `browser_open`, `browser_close`, `browser_navigate`, `browser_snapshot`, `browser_screenshot`, `browser_wait`, the acting tools (`browser_click`, `browser_type`, `browser_select`, `browser_check`, `browser_press`, `browser_scroll`, `browser_hover`, `browser_dialog`) and `browser_steps`, served only to a bot with a computer, in `internal/computer` (`Browsers`, one driver goroutine per running computer). Built so far: snapshots with revisioned references, caps, "page unchanged", challenge detection, URL and secret redaction; settling in an isolated world; timeouts; per-tab queues; holds checked at dispatch; fencing on a browser exit or a lost bridge; popups joining their opener's thread; the untrusted-data envelope. Tab state lives in the daemon's store (ADR 0053, settled question 4), and the revision moves only on a new document (ADR 0054, settled question 3). A frame in another renderer process is counted as not shown until the driver attaches to it. A new connection waits for a browser that has not started yet. Actions check actionability and the hit test, refuse secret fields and paste, settle, and stop at an open dialog (ADR 0054, settled question 4). `browser_upload` answers file choosers the daemon intercepts, `browser_downloads` lists the thread's downloads, and a snapshot can carry a viewport image (ADR 0054, settled question 5). `browser_handoff` asks a person to take over (below); `sign_in` and the refusals for protected documents come with the vault.)*
- [x] **Browser log.** `~/.icaro/bots/<id>/browser.log`, append-only and redacted as written, shown beside the bot's conversation. *(Built: the computer panel on the Bots page shows its last 50 lines, newest first, each linked to its thread. `icaro bot computer log` and `GET /api/v1/bots/{name}/computer/log` give up to 500, filtered by thread; the daemon reads at most the file's last MiB and skips lines it cannot parse.)*
- [ ] **Viewer and control.**
  - `GET /api/v1/bots/{bot}/computer/desktop` reuses Phase 20's WebSocket bridge and noVNC page.
  - The relay gains the RFB client-message filter: handshake and message parsing; key, pointer and clipboard events dropped without the lease; unknown types close the connection. It has a fuzz target, `FuzzRFBClient`. Session desktops use it too, so their **Take control** becomes a lease request.
  - Viewers are closed and refused during a protected entry, and while the capture scan finds a registered value.

  *(Built but for the last item: `GET /api/v1/bots/{name}/computer/desktop?viewer=ID` starts the computer and relays `icaro tcp-relay 127.0.0.1:5900` through `FilterRFB` in `internal/service/desktopsvc`, as the session desktop now does; the session desktop page's Take control asks for the lease. The bot's viewer is in its computer panel on the Bots page (the UI item). Closing viewers during a protected entry comes with `sign_in`.)*
- [x] **Takeover.**
  - The `computer_takeovers` lease, taken by compare-and-set and bound to its viewer connection.
  - `browser_handoff`, which ends the delivery as `waiting`.
  - Take control, return and cancel.
  - Agent tools refused while held, and references invalidated on return.
  - The resume delivery with fixed text.
  - Expiry, and release on disconnect.
  - Audit of lease starts and ends.

  *(The hub is `computer.Viewers`; the waiting delivery is queued again with a resume message rather than a new delivery (ADR 0052, amendment "waiting and resuming as built"), and a lease lost without a person deciding files the bot's request again (ADR 0056, settled questions 3 to 9). The CLI shows, returns and cancels a takeover; taking control needs the viewer.)*
- [x] **Computers for coding sessions** (ADR 0053, settled question 2).
  - A profile names a computer profile, and its sessions get a computer built like a bot's, with the browser profile in the session's directory, removed with the session.
  - The browser tools on the session's MCP socket, without `browser_handoff`.
  - One automatic private entry in the computer's proxy, for the session's own preview.

  *(`profiles.<name>.computer` gives agent sessions and agent steps a computer under `~/.icaro/computers/<session id>`, stopped with the session and removed with it. The preview entry is a route in the proxy to the preview's service, kept on the computer's record (ADR 0053, settled question 6). The session's desktop page shows the computer, and its Take control is the computer's lease.)*
- [x] **Session desktops on computers** (ADR 0053, settled question 3).
  - A profile's `desktop` facet gives the session a computer; the agent container runs the profile's ordinary image, with no Chrome, CDP endpoint or Playwright MCP.
  - The session desktop page and its viewer show the computer.
  - A profile that still names `images/agent-browser` works for one release, with a doctor warning.

  *(A desktop profile that names no computer profile implies `desktop:<profile>`, with the profile's egress list and runtime at the desktop's screen (ADR 0053, settled question 7). The agent's container is ordinary, the `browser` MCP server ADR 0050 wrote is removed from old layers, the preamble names the browser tools and `browser_tabs` gives the preview's address. The daemon's only desktop path is a computer, so the in-memory session lease goes. `icaro doctor`'s "desktop images" check warns about profiles that name the agent-browser image.)*
- [x] **UI.** The computer panel on the Bots page (tabs, viewer, Take control, the browser log), takeover cards in the conversation, and desktop-app notifications for handoffs.

  *(Built: `web/src/pages/BotComputer.tsx` holds the panel: state, profile and runtime, **Show the screen**, **Stop**, **Reset**, every thread's tabs from `GET .../computer/tabs` and the browser log. It polls the computer and the takeover every 4 seconds. The viewer is `components/DesktopViewer.tsx`, shared with the session desktop page: noVNC opens view-only, and **Take control** asks for the lease with the connection's own viewer id. A bot's request shows as a card under the message that asked and in the panel, with **Show the screen**, **Hand back** and **Cancel request**; a person's own takeover shows as **End takeover**. New bot and Edit pick the computer profile. The desktop app notifies of each open request, including one already open when it starts, and the notification opens the thread. `icaro bot computer tabs` and `log` give the same from a terminal.)*
- [x] **Doctor checks:**
  - a computer profile on runc where Kata or runsc would work;
  - a computer image digest that is not verifiable;
  - a computer profile with `*` egress, reported as information;
  - a profile that still names the agent-browser image for its desktop. *(Done with session desktops on computers: "desktop images".)*

  *(Built: `container.ComputerRuntimeCheck`, "computer runtimes", runs the runtime order of invariant 3 for every computer profile, desktop ones included. It warns about `runc` where Kata or gVisor works, or on a host with neither, and fails a profile with no runtime set on such a host, or with one Docker has not registered or that cannot start; on Docker Desktop it reports `runc` inside the VM without a warning. "computer images" in `internal/app/computerdoctor.go` inspects `computers.image` and the image each computer pinned: a local build, with no registry digest to check against the release's signature, is a warning, and a pinned local build that is gone is an error naming the computers to reset. "computer egress" names the profiles that hold `*`, as OK with a detail, since doctor has no information severity. Docker unreachable skips them.)*
- [x] **Docs.**
  - `docs/computers.md`, with links from `docs/browser.md`.
  - [Architecture §11](../01-architecture.md#11-bots-and-computers).
  - [Security](../03-security.md): threats and computer policies.
  - The README and screenshots.
  - ADRs 0053, 0054 and 0056 marked Accepted, ADR 0050's amendment, and the decision index. *(Done when the phase started.)*

  *(Built: `docs/computers.md` covers who gets a computer, every setting with its default, what a computer reaches, its isolation, the image and how to verify it with cosign, the browser tools and log, watching and control, the doctor checks and troubleshooting; `docs/browser.md`, `docs/bots.md`, `docs/sessions.md`, `docs/security.md` and the docs index link to it. Architecture §11 and the security model describe computers as built, with threat 7 no longer proposed, the computer policies apart from vault sign-in (still proposed with ADR 0055), and the doctor rows. The README's browser row and guide table name the page. No screenshot changes: the README's two screenshots show a workflow run and the desktop app's editor, which computers did not change.)*

## Acceptance criteria

- [ ] From inside a computer, the bot's agent container, other computers, the daemon, previews, loopback, the LAN and the metadata address are unreachable. A test probes each. Only the listed public hosts are reachable, on 443 and 80.
- [ ] The computer has no listening TCP socket other than x11vnc on its loopback, which a test lists. The agent container has no route to the computer, and no CDP endpoint is reachable from anywhere but the supervisor's pipe.
- [ ] Two bots signed in to the same site hold separate sessions. Signing out in one leaves the other signed in.
- [ ] A bot completes a scripted task on a fixture website served on a test network through a `private:` entry: open, search, paginate, download a file, upload a file. The download arrives in `/workspace/downloads/`, and the browser log records each step.
- [ ] A click on an element covered by an overlay fails with `covered`. `browser_type` into a password field is refused. A stale reference after navigation fails clearly.
- [ ] Snapshot text never contains a password field's value, and query parameters named like secrets are redacted.
- [ ] Killing the computer mid-click marks the tab `fenced` and the action `uncertain`. After a restart, the tab is not reopened automatically.
- [x] A bot's `browser_handoff` ends its delivery as `waiting`. While a person holds the lease, every agent tool on the computer is refused. Returning queues the resume delivery, and the bot continues from a fresh snapshot. *(`TestBrowserHandoff`, `TestInboxHandoff` and `TestViewersHandoff`: the resumed turn reads the fixed text, and the references from before fail as stale.)*
- [x] A viewer without the lease sends key and pointer events that never reach x11vnc. This is checked against a recording x11vnc stand-in, for computers and for session desktops. A second person cannot take an active lease. *(`TestDesktopStandIn` in `internal/api`; the real x11vnc answers through the relay in `TestComputerLifecycleDocker`.)*
- [x] A coding session's computer reaches its own preview and no other session's. A desktop profile's session has no browser, CDP endpoint or Playwright MCP in its agent container, and its agent completes a check of its preview with the browser tools. *(`TestSessionComputerPreviewDocker` gives a desktop profile's session its computer: through the session's MCP server, `browser_tabs` gives the preview's address and `browser_open` and `browser_snapshot` read it, and another preview's address, its service's name and the session's own service name are refused. `TestDesktopSessionDocker` finds the agent container ordinary: the keep-alive command, no display or large `/dev/shm`, nothing listening on 9222 or 5900, and no Playwright MCP server.)*
- [ ] `browser_steps` stops at its first failed step and reports each step's outcome; a step after a navigation fails as stale. `browser_snapshot {image: true}` is refused while a document is protected.
- [ ] On Linux, the computer integration suite runs on Kata in the `kata` CI job and on runsc in the `gvisor` job. The default-runtime suite runs in the `integration` job.
- [ ] Every new decision has unit tests. Store changes pass on SQLite and Postgres, and coverage stays at the [ADR 0025](../adr/0025-coverage-target-and-exceptions.md) targets. Exceptions for the Docker-backed computer adapter follow the container adapter's precedent.

## Where it lives

- **Image:** `images/computer/`; release wiring in `.github/workflows/release.yml`.
- **Supervisor and bridge:** `internal/computer/host` (a static subcommand of `icaro`), with the command registered as the other in-image commands are.
- **Daemon side:**
  - `internal/computer`: lifecycle, tools, holds, the log, the lease;
  - `internal/computer/cdp`;
  - container wiring in `internal/container`: computer networks and proxies;
  - the address guard, in a shared package used by `internal/integration` and `internal/container/egressproxy`.
- **Viewer filter:** next to the desktop relay in the service layer (`internal/service/desktopsvc`), with the API route in `internal/api`; `web/` for the UI.
