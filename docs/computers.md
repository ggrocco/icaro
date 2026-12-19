# Computers

A **computer** is a small Linux desktop with a browser, in a container of its own, that an agent drives through the daemon ([ADR 0053](../blueprint/docs/adr/0053-computers.md)). It holds Google Chrome (Debian's Chromium on arm64), a screen you can watch, and nothing of the agent's: no home, no worktree, no secrets. The agent never connects to it. It calls the daemon's [browser tools](bots.md#browser-tools) ([ADR 0054](../blueprint/docs/adr/0054-browser-tools.md)), and you can watch the screen or take control from the web UI ([ADR 0056](../blueprint/docs/adr/0056-computer-takeover.md)).

This page covers what all computers share. Who gets one, and what differs:

| Owner | How it gets one | Its browser profile | Guide |
|---|---|---|---|
| A bot | `icaro bot create NAME --computer PROFILE` or `icaro bot edit NAME --computer PROFILE` | `~/.icaro/bots/<id>/browser`, kept until `icaro bot computer reset` | [A bot's computer](bots.md#a-bots-computer) |
| A coding session | its agent profile names `computer: PROFILE` | `~/.icaro/computers/<session id>`, removed with the session | [A session's computer](sessions.md#a-sessions-computer) |
| A session of a desktop profile | its agent profile has `desktop: {enabled: true}` and names no computer profile; the computer takes the agent profile's own `egress` and `runtime` | as for a coding session | [Browser sessions](browser.md) |
| An `agent` workflow step | its profile names a computer profile or has a desktop | removed when the step ends | [Agent steps](workflows.md#agent-steps) |

## Settings

Computers are configured in `~/.icaro/config/icaro.yaml`. Restart the daemon after changing them.

```yaml
computers:
  max_active: 2
  idle_timeout: 15m
  handoff_timeout: 30m
  image: ghcr.io/ggrocco/icaro-computer:latest
  max_file_mb: 512
  profiles:
    web:
      egress: ["*"]
    vendor-portal:
      egress: ["portal.vendor.com", "*.vendor-cdn.com", "private:billing.lan:443"]
      runtime: runsc
      resolution: 1280x800
      shm_mb: 2048
      limits: {memory_mb: 3072, cpus: 2, pids: 512}
```

| Setting | Default | Meaning |
|---|---|---|
| `computers.max_active` | `2` | Computers running at once, bots' and sessions' together. A start over the cap waits up to a minute for one to stop, then fails. |
| `computers.idle_timeout` | `15m` | A computer stops this long after its last use. Its browser profile stays. |
| `computers.handoff_timeout` | `30m` | A person's control of a computer ends after this long without input from them. |
| `computers.image` | `ghcr.io/ggrocco/icaro-computer:latest` | The image a computer pins at its first start. See [The image](#the-image). |
| `computers.max_file_mb` | `512` | The largest file a download or an upload may be, in MiB. |
| `computers.profiles.<name>.egress` | `[]` | The hosts the browser may reach. Empty reaches no website. See [What a computer reaches](#what-a-computer-reaches). |
| `computers.profiles.<name>.runtime` | the strongest the host has | `io.containerd.kata.v2`, `runsc` or `runc`. See [Isolation](#isolation). |
| `computers.profiles.<name>.resolution` | `1920x1080` | The screen size, from `640x480` up to `7680x4320`. |
| `computers.profiles.<name>.shm_mb` | `2048` | Chrome's shared memory (`/dev/shm`), 64 to 16384 MiB. |
| `computers.profiles.<name>.limits` | the top-level `limits` | `memory_mb`, `cpus` and `pids` for this profile's computers; a field left out keeps the top-level value. |

A profile name has no colon: `desktop:<profile>` is the name of the computer a desktop profile implies.

## What a computer reaches

Each computer has its own internal network, `icaro-computer-…`, and its own egress proxy. It joins no other network, so it cannot reach its owner's agent container, other computers, previews or the daemon. The browser reaches the web only through the proxy, which allows the hosts in the profile's `egress` list:

- **`host` or `*.domain`** on port 443, and 80 for plain HTTP. **`host:port`** allows that one port.
- **`*`** allows any public host. It is accepted only in a computer profile, stands alone (no port, no `private:`), and is never implied: an empty list reaches nothing.
- **Blocked addresses stay blocked.** The proxy resolves each name itself and dials only the address it checked, never one in a blocked range: loopback, private, link-local, cloud metadata, CGNAT, multicast, and their NAT64 and 6to4 forms ([ADR 0057](../blueprint/docs/adr/0057-egress-address-guard.md)). A name whose answers are all blocked is refused; one with both kinds is dialed only at its public ones. `*` never reaches your LAN either.
- **`private:host[:port]`** reaches one host on your LAN or a private network, which nothing else does.
- **A session's own preview.** A coding session's computer also reaches that session's [preview](previews.md) at the address you use, and no other session's ([A session's computer](sessions.md#a-sessions-computer)).

Chrome sends everything, loopback included, through the proxy, with QUIC off and WebRTC kept from sending UDP around it. The [egress allowlist grammar](sessions.md#egress-allowlist) is the agent profiles' one, plus `*`.

## Isolation

What keeps a page that attacks the browser away from the rest of the machine:

- **Its own container.** The [container baseline](security.md#what-you-can-rely-on) applies unchanged: non-root, every capability dropped, `no-new-privileges`, Ícaro's seccomp profile, a read-only root, tmpfs for `/tmp` and the home directory, resource limits, no Docker socket and no host network.
- **The strongest runtime the host has.** A profile's `runtime` is used as set. Unset, a computer runs under Kata Containers where `/dev/kvm` is usable and `kata-runtime check` passes, else gVisor (`runsc`) where Docker has it registered. On macOS, Docker Desktop has neither, and computers run on `runc` inside Docker Desktop's VM. On any other host with neither, a computer does not start until its profile names a runtime: `runtime: runc` accepts the weaker boundary of a plain container. `icaro doctor` reports which runtime each profile gets (see [Doctor checks](#doctor-checks)).
- **Chrome runs with `--no-sandbox`.** Its own sandbox needs Linux namespaces the baseline forbids, so the container and its runtime are the boundary. That is why the runtime matters most here.
- **No port.** Chrome's DevTools protocol runs over a pipe to a supervisor process, never a TCP port; the screen's VNC server listens on the computer's own loopback; X is not on TCP. The daemon reaches both only with `docker exec` into the computer.
- **No credentials.** A computer gets no agent home, profile secret, `inject` token, worktree or environment secret.
- **One owner.** A browser profile, with its cookies, storage and signed-in sessions, belongs to one bot or one session. Two bots signed in to the same site hold separate sign-ins.
- **A locked-down browser.** An enterprise policy file turns off the password manager, autofill, sync, sign-in to Chrome, extensions, printing, notifications, the camera, microphone, clipboard and device access, and blocks `file:`, `chrome:`, `devtools:`, `view-source:` and the other non-web schemes.

## The image

A computer runs `computers.image`, built from [`images/computer`](../images/computer/Dockerfile): Chrome, a light desktop (Xvfb, openbox, x11vnc, fonts), `tini` and the `icaro` binary that supervises the browser. It holds no agent CLIs, Node.js, Playwright or terminal. Releases build it for amd64 and arm64, sign it with cosign, and attach an SBOM and build provenance, beside the agent images.

On its first start, a computer **pins** the image `computers.image` resolves to, by its registry digest, pulling it first if Docker does not have it. It keeps that image, even when the tag moves, and pulls it again by digest if it was removed, until it is reset: `icaro bot computer reset NAME --yes` for a bot's (which also wipes its browser profile), or removing the session for a session's. `icaro bot computer show NAME` prints a bot computer's pinned image.

To check a released image's signature before you use it:

```sh
cosign verify ghcr.io/ggrocco/icaro-computer@sha256:DIGEST \
  --certificate-identity-regexp '^https://github.com/ggrocco/icaro/\.github/workflows/release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

An image you build yourself (`make image-computer`) has no registry digest, only an image ID, so there is nothing to check it against. That works, and `icaro doctor` warns about it.

## How the agent drives it

The agent is served the [browser tools](bots.md#browser-tools) on its own MCP server: a bot gets them all, a coding session or agent step all but `browser_handoff`. The first call starts the computer. The tools read the page's accessibility tree and act with trusted input on elements they checked; there is no tool that runs a script in the page. Everything a page says reaches the agent inside the untrusted-data envelope, with known secret values and secret-looking URL parameters redacted.

Each call is a line in the **browser log**, redacted as it is written: `~/.icaro/bots/<id>/browser.log` for a bot's computer, `~/.icaro/computers/<session id>/browser.log` for a session's. `icaro bot computer log NAME` and the Bots page show a bot's.

Downloads and uploads go through the daemon, never a shared directory: a finished download is copied into the owner's `/workspace/downloads`, and an upload is staged from `/workspace` where the computer can read but not change it. Both copies take regular files only, never through a link, up to `computers.max_file_mb`. See [Browser tools](bots.md#browser-tools) for the details.

## Watching and taking control

You watch a computer's screen in the web UI: the computer panel on the **Bots** page, or `icaro session desktop ID` for a session's. The screen is streamed through the daemon, which needs `write` scope and the UI's own origin, and it opens view-only. **Take control** gives one window your keyboard and mouse under a lease the daemon enforces: input from any other window never reaches the screen, and while you hold it, the agent's browser tools are refused with `person_has_control`. A bot can ask for a person with `browser_handoff` and waits, like an approval, until you hand it back or cancel. See [Watch and take control](browser.md#watch-and-take-control) and [Handing over to a person](bots.md#handing-over-to-a-person).

Every view and every lease is recorded in the vault's audit trail (`desktop_open`, `desktop_close`, `desktop_control`, `desktop_control_end`).

## Doctor checks

`icaro doctor` reports on computers in four checks. They read the configuration and Docker; with Docker unreachable they are skipped.

| Check | Reports | Fix |
|---|---|---|
| `computer runtimes` | **Error:** a profile with no runtime on a host with neither Kata nor gVisor (outside Docker Desktop), or a profile whose runtime Docker has not registered or cannot start. **Warning:** a profile set to `runc` where Kata or gVisor works, or on a host with neither. **OK:** each profile's runtime, and on macOS, that computers run on `runc` inside Docker Desktop's VM. | Install gVisor (`sudo runsc install -- --host-uds=open`, then restart Docker) or Kata, or remove `runtime: runc` from a profile where a stronger runtime works. |
| `computer images` | **Error:** `computers.image` cannot be inspected, or a computer pinned an image built here that is gone, so it cannot start. **Warning:** `computers.image`, or the image a computer pinned, is a local build with no registry digest to verify. **OK:** the image's digest and how many computers are pinned by registry digest. | Set `computers.image` to the released image or one pushed to a registry, then reset the computers named. |
| `computer egress` | Information only: the profiles whose `egress` holds `*`, so whatever their browsers open is untrusted input. | Nothing, if you meant it; otherwise list the hosts the browser needs. |
| `desktop images` | **Warning:** an agent profile that still names the old agent-browser image for its desktop. | Remove the profile's `image` setting ([Upgrading](browser.md#upgrading-from-the-in-container-browser)). |

## Troubleshooting

- **A computer does not start: "this host has neither Kata Containers … nor gVisor".** Install gVisor or Kata, or set `runtime: runc` in the computer profile (for a desktop profile, in the agent profile) to accept a plain container.
- **A computer does not start: no free slot.** `computers.max_active` computers are running. Stop one (`icaro bot computer stop NAME`, or stop a session), or raise the cap.
- **A computer does not start after an image was removed.** `icaro doctor` names the computers that pinned it. Reset a bot's computer with `icaro bot computer reset NAME --yes`, or pull or build the image again.
- **A page does not load.** Its host is not in the profile's `egress` list, it resolves only to blocked addresses (use a `private:` entry for a LAN host), or it needs a port the entry does not name. The browser log shows the failure. After changing the list, restart the daemon, then stop the computer so its next start uses the new list: `icaro bot computer stop NAME` for a bot's, or stop and start the session.
- **Chrome crashes on heavy pages.** Raise the profile's `shm_mb` or `limits.memory_mb`.
- **The agent's tools say `person_has_control`.** Someone holds the computer. Release control from the viewer, or wait for `computers.handoff_timeout`.
