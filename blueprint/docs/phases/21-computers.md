# Phase 21 — Computers, browser tools, live view and takeover

**Objective:** a bot can have its own isolated computer: a desktop and browser in a hardened container with its own network and address-guarded egress. Agents drive it through daemon browser tools, and people watch it and take over. Proposed in [ADR 0045](../adr/0045-computers.md), [ADR 0046](../adr/0046-browser-tools.md) and [ADR 0048](../adr/0048-live-view-and-takeover.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. Entry also needs:

- ADRs 0045, 0046 and 0048 **accepted**, with their open questions settled:
  - `/dev/shm` sizing;
  - the `*` egress default;
  - computers for coding sessions;
  - snapshot images;
  - a batch tool;
  - read versus write for the live view;
  - unanswered handoffs.

  A change to any of them is made in the ADR first, then here.
- [Phase 20](20-bots.md) done.
- The **resolved-address guard** shared with the integration executor is in the agent egress proxy: refuse a host if any answer is in a blocked range, dial the checked address, and apply a port policy.
- Spike **S14** passed.

## Spike S14 — a computer under Ícaro's baseline

Run before any other deliverable, on the reference Linux machine and on Docker Desktop for macOS.

- [ ] Build the computer image: a slim distribution base, Chromium, Xvfb, Openbox, fonts, `tini`, the static `icaro` binary and the policy file.
- [ ] Start it under the full baseline with `--no-sandbox`:
  - read-only root and tmpfs;
  - Ícaro's seccomp profile;
  - cap-drop ALL;
  - the limits;
  - `runsc` on Linux.

  Record:
  - start time to the first page;
  - resident memory with 1 and with 5 tabs;
  - `/dev/shm` use;
  - crashes over a 30-minute browsing script.

  The proposed pass criteria:
  - first page in under 5 s;
  - under 1.5 GiB with 5 typical tabs;
  - no crash in the script.
- [ ] Measure the same with Chromium's sandbox, under a seccomp variant that allows user namespaces, to record the gap (ADR 0045, alternatives).
- [ ] Drive it through `docker exec` stdio to the supervisor holding `--remote-debugging-pipe`, under runsc. Measure:
  - the round-trip time of a CDP call;
  - screencast frames per second through the daemon to a browser tab;
  - input-to-frame latency over the HTTP stream with POSTed input.

  The proposed target: under 150 ms on loopback. If input latency misses it, record that a WebSocket ADR is needed.
- [ ] Check the proxy guard from inside the computer. These must all fail:
  - a name resolving to 127.0.0.1, 169.254.169.254, 10/8 and the Docker bridge;
  - a rebinding name;
  - QUIC and WebRTC UDP;
  - a non-443 port.

## Deliverables

- [ ] **Computer image.** Built, signed (cosign), with SBOM and provenance in the release workflow beside the agent base image. A computer uses the digest pinned when it is created. The policy file disables the password manager, autofill, sync, extensions, the DevTools UI and printing, blocks the non-web schemes, and makes WebAuthn fail.
- [ ] **Supervisor and bridge.**
  - `icaro computer-host`, under `tini`, starts Xvfb (`-nolisten tcp`), Openbox and Chromium with the ADR 0045 flags, holds the DevTools pipe, and serves a `0600` Unix socket.
  - `icaro computer-bridge` relays length-prefixed frames over stdio.
  - Per-tab state (a clean URL, `fenced`) is saved and reopened after a crash.
- [ ] **Computer profiles and lifecycle.**
  - `computers.max_active`, `computers.idle_timeout`, `computers.handoff_timeout` and `computers.profiles.<name>` (egress, runtime defaulting to runsc where registered, screen, limits).
  - A per-bot internal network and egress proxy with the address guard and the port policy. `*` is accepted in computer profiles only; `private:` entries are explicit.
  - Lazy start, idle stop and startup reconciliation.
  - `icaro bot computer reset <bot> --yes`.
- [ ] **Files.** Downloads land in the bot's `downloads/` and are copied into `/workspace/downloads/` by a guarded copy. Uploads are staged from `/workspace`.
- [ ] **CDP client.** `internal/computer/cdp`: framed JSON over the bridge, with only the methods ADR 0046 lists, and fuzz targets for its message decoder (`FuzzDecode`).
- [ ] **Browser tools** on the bot MCP socket, as listed in ADR 0046:
  - snapshots with revisioned references, caps, diffs, challenge detection and URL redaction;
  - trusted input with actionability and hit-test checks;
  - typing that refuses password, code and card fields;
  - settling;
  - tool timeouts;
  - per-tab queues owned by the computer's goroutine;
  - holds at the dispatch layer;
  - fencing;
  - the untrusted-data envelope.
- [ ] **Browser log.** `~/.icaro/bots/<id>/browser.log`, append-only and redacted as written, shown beside the bot's conversation.
- [ ] **Live view.**
  - The frame stream (length-prefixed JPEG frames with a JSON header) and its ack endpoint.
  - Ack-paced screencast, latest frame kept.
  - The origin is read from the browser.
  - Frames are withheld during a protected entry, or when the capture scan finds a registered secret.
- [ ] **Takeover.**
  - The `computer_takeovers` lease, taken by compare-and-set.
  - `browser_handoff`, which ends the delivery as `waiting`.
  - Take control, return and cancel.
  - The input endpoint with the event schema, lease, cookie, CSRF and scope checks.
  - Clipboard rules.
  - References invalidated on return.
  - The resume delivery with fixed text.
  - Expiry.
- [ ] **UI.**
  - The computer panel on the Bots page: tabs, live view, Take control, and the browser log.
  - Takeover cards in the conversation.
  - Desktop-app notifications for handoffs.
- [ ] **Doctor checks:**
  - a computer profile on runc where runsc is registered;
  - runsc missing on Linux;
  - a computer image digest that is not verifiable;
  - a computer profile with `*` egress, reported as information.
- [ ] **Docs.**
  - `docs/computers.md`.
  - Architecture §11.
  - [Security](../03-security.md) (threats 7 and 8, the computer policies).
  - The README and screenshots.
  - ADRs 0045, 0046 and 0048 marked Accepted, and the decision index.

## Acceptance criteria

- [ ] From inside a computer, the bot's agent container, other computers, the daemon, previews, loopback, the LAN and the metadata address are unreachable. A test probes each. Only the listed public hosts are reachable, on 443 and 80.
- [ ] The computer has no listening TCP or Unix socket reachable from outside it. A test lists the sockets. The agent container has no route to the computer.
- [ ] Two bots signed in to the same site hold separate sessions. Signing out in one leaves the other signed in.
- [ ] A bot completes a scripted task on a fixture website served on a test network through a `private:` entry: open, search, paginate, download a file, upload a file. The download arrives in `/workspace/downloads/`, and the browser log records each step.
- [ ] A click on an element covered by an overlay fails with `covered`. `browser_type` into a password field is refused. A stale reference after navigation fails clearly.
- [ ] Snapshot text never contains a password field's value, and query parameters named like secrets are redacted.
- [ ] Killing the computer mid-click marks the tab `fenced` and the action `uncertain`. After a restart, the tab is not reopened automatically.
- [ ] A bot's `browser_handoff` ends its delivery as `waiting`. While a person holds the lease, every agent tool on that tab is refused. Returning queues the resume delivery, and the bot continues from a fresh snapshot.
- [ ] Input with a stale or missing lease id is refused. A second person cannot take an active lease.
- [ ] The live view stays under the S14 latency target on loopback. No frames are sent while nobody watches.
- [ ] On Linux, the computer integration suite runs on runsc in the `gvisor` CI job. The default-runtime suite runs in the `integration` job.
- [ ] Every new decision has unit tests. Store changes pass on SQLite and Postgres, and coverage stays at the [ADR 0025](../adr/0025-coverage-target-and-exceptions.md) targets. Exceptions for the Docker-backed computer adapter follow the container adapter's precedent.

## Where it lives

- Image: `images/computer/`; release wiring in `.github/workflows/release.yml`.
- Supervisor and bridge: `internal/computer/host` (a static subcommand of `icaro`), `internal/cli`.
- Daemon side: `internal/computer` (lifecycle, tools, holds, log), `internal/computer/cdp`; container wiring in `internal/container` (computer networks and proxies); the address guard in a shared package used by `internal/integration` and `internal/container/egressproxy`.
- Live view and takeover: `internal/api`, `internal/service`, `web/`, `internal/desktop` (notifications).
