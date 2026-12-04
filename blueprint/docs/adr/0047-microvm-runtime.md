# ADR 0047 — Kata Containers as an opt-in microVM runtime

**Status:** Accepted. The transport and mount details below are checked by spike [S14](../02-decisions-risks.md#feasibility-gate) before [Phase 20](../phases/20-browser-microvm.md) Part C ships. Amends the "Not chosen" list of [ADR 0029](0029-gvisor-runtime.md).

## Context

[ADR 0029](0029-gvisor-runtime.md) chose gVisor as the stronger boundary for untrusted profiles. It rejected Kata and Firecracker because they need KVM, which GitHub's hosted runners and most laptops' Docker VMs lacked at the time.

Browser automation changes the trade-off. A profile that drives a real browser holds logged-in web sessions, reads passwords from the [vault](0048-vault.md) and loads arbitrary pages. Chrome is a large attack surface, and its own sandbox needs user namespaces, which the container baseline forbids (`unshare` and `setns` are removed from the seccomp profile). Chrome must therefore run with `--no-sandbox` on every runtime. Under runc or gVisor, that leaves one boundary between a renderer exploit and the host: the container baseline, plus gVisor where it is used. Chrome under gVisor is also slow and has known incompatibilities in its GPU and shared-memory paths.

A microVM gives the guest its own kernel. A renderer exploit that escapes Chrome and the container still has to escape a hardware-virtualized guest. Standard GitHub-hosted Linux runners now expose `/dev/kvm`, and Linux workstations and cloud VMs with nested virtualization have it too.

## Decision

**Kata Containers, through the profile's OCI runtime.** `profiles.<name>.runtime: io.containerd.kata.v2` runs that profile's containers in a Kata microVM (Kata 3.x, any hypervisor Kata is configured with: Cloud Hypervisor, QEMU or Firecracker). Docker starts the containerd shim by name, so the runtime need not be registered in `daemon.json`. This is the same seam ADR 0029 uses: no new engine and no new adapter.

- **Baseline unchanged.** Capabilities, seccomp, the read-only root, limits and the non-root user are applied inside the guest exactly as today. The VM is added underneath them.
- **One classifier.** `container.IsMicroVM(runtime)` recognizes Kata's shim and runtime names. Every place that branches on the runtime asks it, so a new name is added in one place.
- **Memory MCP over the relay.** A session reaches its memory server over `/icaro/mcp.sock`, a host Unix socket bind-mounted into the container ([ADR 0019](0019-memory-mcp-transport.md)). Kata shares host directories through virtiofs, which carries files but cannot connect a guest process to a host socket. On a microVM profile:
  - the egress proxy's relay listener gains the `/mcp/` prefix, forwarded to a per-profile daemon socket that only the proxy container mounts, as [ADR 0028](0028-credential-injection.md) does for `/anthropic/` and `/openai/`;
  - the daemon serves the session's MCP server over HTTP on the profile's injection socket, which now also serves `/mcp/`; the caller is resolved from the session's capability token (the same token, the same checks as `Manager.Authorize`: the current token of a running session of that profile), never from the request;
  - the agent's MCP command is `icaro mcp --url http://icaro-egress:3129/mcp/ --token-file /icaro/mcp.token`. The token is written to the session's `/icaro` directory, which virtiofs carries as a file, so it is in neither the agent's environment nor its config. A profile that also injects credentials uses the same token for both.

  The proxy is started for a microVM profile even when its allowlist is empty, because it is now also the MCP path. This covers interactive agent sessions. Workflow `agent` steps and assistant sessions keep their Unix socket, so on a microVM profile they run without MCP until a later change moves them to the relay.
- **Name resolution.** A Kata guest resolves through Docker's embedded DNS like runc does, but the `/etc/hosts` entry for `icaro-egress` that ADR 0029 adds for non-default runtimes is kept for microVM profiles too: it costs nothing and does not depend on the guest's resolver.
- **Chrome's sandbox.** The baseline forbids the namespaces Chrome's own sandbox needs, so the browser image's launcher always starts Chrome with `--no-sandbox`, on every runtime. The container spec sets `ICARO_MICROVM=1` for a microVM profile; without it the launcher logs a warning that the browser has a single boundary, and the user docs on the browser profile recommend a microVM runtime for it.
- **Doctor.** `icaro doctor` checks, for each microVM profile, that `/dev/kvm` exists and is usable and that `kata-runtime check` passes. On Docker Desktop it says that nested virtualization is unavailable and the profile will not start.
- **CI.** A `kata` job, like the `gvisor` job, opt-in through the repository variable `ICARO_KATA_CI` until spike S14 pins the release, installs a pinned Kata release (checksum verified) and runs the container integration tests with `ICARO_TEST_RUNTIME=io.containerd.kata.v2`. The tests check from inside the container that the guest kernel differs from the host's, so a silent fallback to runc fails them.

**Gemini CLI.** The browser profile is meant to host the popular agent CLIs, so this ADR also adds `gemini` (Google's Gemini CLI) to the agent catalog with `Run`, `Login` and MCP configuration, a built-in `gemini` profile on the base image (its egress allowlist is Google's Gemini API and sign-in hosts) and `icaro gemini`. Headless `chat` and `step` modes stay limited to `claude` and `codex` until a spike like S11 covers it.

**Not chosen:**

- **Firecracker directly.** It would need an engine adapter beside the Docker one, a rootfs and kernel pipeline, and its own networking. Kata can use Firecracker as its hypervisor behind the same OCI seam.
- **A full VM per session (QEMU/libvirt).** Boot time and memory per session conflict with the concurrency model ([ADR 0031](0031-session-concurrency-cap.md)).
- **Kata as the default.** It needs KVM, so it cannot be the zero-configuration path on macOS or on hosts without nested virtualization.

## Consequences

- Linux hosts with KVM get hardware isolation per session without a new engine integration.
- Docker Desktop (macOS and Windows) has no Kata runtime: the profile fails at start, and doctor says why. gVisor and the egress allowlist remain the boundary there.
- Each session costs the guest's memory overhead (tens of MiB) and a second or two at start. `sessions.max_active` should be set explicitly on hosts that run many microVM sessions.
- The memory socket's identity guarantee moves from "who holds the socket" to "who holds the capability token". The token is per session, revoked when the session stops, stored hashed, and reachable only from the profile's internal network.
- The overlay home volume and the worktree bind mount are carried over virtiofs. Spike S14 confirms that both work with Kata's defaults; if the overlay volume does not, microVM profiles use the copy mode that already exists for other platforms.
