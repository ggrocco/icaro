# Phase 20 — Browser desktop and microVM sessions

**Objective:** an agent session can run in a small Linux microVM with a light desktop, Google Chrome and its drivers, the popular agent CLIs and asdf. Agents drive the browser over MCP, and a person can watch or take over through the web UI. As decided in [ADR 0045](../adr/0045-microvm-runtime.md) and [ADR 0047](../adr/0047-session-desktop.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. Phase 1 (profiles and images), ADR 0029's runtime seam, and [Phase 21](21-vault.md) for logins.

The phase is built in three parts, each with its own exit:
- **Part A:** the image and the agent catalog.
- **Part B:** the desktop facet and the viewer.
- **Part C:** the Kata runtime, which starts after spike S14.

## Spike S14 — Kata under Docker

Run on a Linux host with KVM, Docker and a pinned Kata 3.x release.

- [ ] `docker run --runtime io.containerd.kata.v2` starts a container with the session baseline: the read-only root, the tmpfs mounts, seccomp, no capabilities, the limits.
- [ ] The worktree bind mount, the `.git` read-only mounts and the overlay home volume work over virtiofs; if the overlay volume does not, copy mode does.
- [ ] A container on the profile's internal network reaches `icaro-egress` and nothing else.
- [ ] Confirm that a bind-mounted host Unix socket cannot be connected from the guest, so the memory MCP needs the relay.
- [ ] `uname -r` inside differs from the host's.
- [ ] Record what works, with versions, in ADR 0045.

## Deliverables

### Part A — image and agents

- [x] `@google/gemini-cli`, pinned, in the base image's `INSTALL_AGENTS`.
- [x] `images/agent-browser/Dockerfile`, built `FROM` the base image, with:
  - Chrome stable from Google's signed repository on amd64, with the key fingerprint checked, or Debian's Chromium on arm64;
  - `chromedriver` from Chrome for Testing, the build matching the installed Chrome, over HTTPS with its SHA-256 recorded in the image (Chrome for Testing publishes no checksums);
  - pinned `playwright` and `@playwright/mcp`, with no browser download;
  - Xvfb, openbox, xterm, x11vnc and fonts;
  - the `icaro-desktop` launcher.
- [x] `make image-browser` and a release job beside the base image's.
- [x] A `gemini` entry in the agent catalog: run, login, and MCP configuration in `~/.gemini/settings.json`.

### Part B — desktop facet and viewer

- [x] **Config.** `profiles.<name>.desktop` (`enabled`, `resolution`, `shm_mb`), validated at load. A desktop profile without an image defaults to the browser image; there is no built-in desktop profile (ADR 0047).
- [x] **Container spec.** With a desktop, the spec gets the `icaro-desktop` command, `ShmSize` and `ICARO_DESKTOP` in the env. The baseline is otherwise unchanged.
- [x] **Agent configuration.** A desktop profile also gets a `browser` MCP server (`@playwright/mcp --cdp-endpoint http://127.0.0.1:9222`) and a preamble line about the browser and the vault.
- [x] **Relay.** `icaro tcp-relay HOST:PORT`, a hidden command that copies stdin and stdout to a loopback TCP port and refuses any non-loopback host.
- [x] **API.** `GET /api/v1/sessions/{id}/desktop` (`write`, same-origin only), a WebSocket bridged to `docker exec … icaro tcp-relay 127.0.0.1:5900`. Opens and closes are audited (`desktop_open`, `desktop_close`), and a failed audit write refuses the view. The WebSocket is a small in-tree RFC 6455 server (`internal/wsock`, fuzzed), not a dependency.
- [x] **UI.** A session desktop page using noVNC (view-only until the person takes control), and `icaro session desktop ID`, which opens it.

### Part C — Kata runtime (after S14)

- [x] `container.IsMicroVM`, `ICARO_MICROVM=1` and the `/etc/hosts` proxy entry.
- [x] **Memory MCP over the relay.**
  - The `/mcp/` relay prefix.
  - The profile's injection socket also serves `/mcp/` (relay-only for a microVM profile that injects nothing).
  - The token-to-caller resolver (`Manager.MCPIdentity`, `memory.Engine.SessionHandler`).
  - `icaro mcp --url --token-file`, and the token in `/icaro/mcp.token`.
  - The proxy is started for a microVM profile even when its allowlist is empty.
- [x] **Doctor.** Checks for `/dev/kvm`, `kata-runtime check` and the Docker Desktop message; a shim name needs no `daemon.json` entry.
- [x] **CI.** A `kata` job with `ICARO_TEST_RUNTIME=io.containerd.kata.v2`, opt-in (`ICARO_KATA_CI`) until S14 pins `KATA_VERSION` and `KATA_SHA256`. The integration tests check the guest kernel, and the e2e spine reaches memory over the relay from inside the guest.
- [x] **Docs.** `docs/browser.md` and `docs/sessions.md` (isolation levels).

## Acceptance criteria

- [x] A session of the `browser` profile reaches CDP at `127.0.0.1:9222` inside the container. Its Chrome loads an allowlisted page, and a page outside the allowlist fails.
- [ ] Claude Code in that session lists the `browser` MCP tools and can navigate and take a snapshot.
- [x] The desktop page shows Chrome and accepts keyboard and mouse input. Opening it without `write` is refused. The open is audited.
- [ ] Under Kata: the guest kernel differs from the host's; the memory tools work over the relay; a request with another session's token, or after the session stopped, is refused.
- [x] Doctor reports a microVM profile on a host without `/dev/kvm`.
- [x] Coverage stays at the [ADR 0025](../adr/0025-coverage-target-and-exceptions.md) targets.

## Where it lives

- Images: `images/agent-browser`, `images/agent-base`.
- Config: `internal/config`; container spec and runtime classifier: `internal/container`; agent catalog: `internal/creds`.
- Relay and viewer: `internal/cli` (`tcp-relay`), `internal/api`, `internal/session`, `web/src`.
- MCP relay: `internal/container/egressproxy`, `internal/memory`, `internal/app`.
