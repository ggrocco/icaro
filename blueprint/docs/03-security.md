# Security & operational model

## Main threats

1. Prompt injection making an agent exfiltrate mounted files or the credentials in its profile home.
2. A malicious project using Compose to escalate privileges or mount sensitive paths.
3. A forged webhook triggering expensive or destructive workflows.
4. A Slack/email/DNS token exposed in a log or a world-readable file.
5. A duplicate process competing for Docker, the DB, or previews.
6. A malicious integration pack templating a stored credential into an attacker-controlled URL, or an action URL targeting the daemon/LAN (SSRF).
7. *(Proposed, with bots: [ADR 0045](adr/0045-computers.md), [ADR 0046](adr/0046-browser-tools.md).)* A web page a bot opens instructing the bot, or attacking its browser, to reach other bots, the host, the LAN or cloud metadata, or to act through a signed-in session.
8. *(Proposed, with the vault: [ADR 0047](adr/0047-vault.md).)* A saved login reaching the model, a log, a frame, a URL, a lookalike site or a frame of another origin.

## Mandatory policies

**Containers and mounts**

- **Container baseline** for the containers Ícaro creates — agent session containers and workflow step containers — applied with zero configuration:
  - non-root;
  - no `--privileged`, no Docker socket, no host network;
  - `--cap-drop ALL` and `no-new-privileges`;
  - a seccomp profile equal to Docker's default minus `ptrace`, `bpf`, `keyctl`, `mount`/`umount2`, `unshare`/`setns`, and the module syscalls;
  - a read-only root filesystem with tmpfs `/tmp`. Home is tmpfs too, except in agent containers, which mount the profile home;
  - pids, memory, CPU, and open-file limits.

  Nothing in a workflow file can weaken the baseline. Preview compose stacks run the user's own containers, so they are governed by the compose lint below instead.
- **Dangerous mounts in workflow files are rejected at validation time**, not by convention: the Docker socket and anything under `/var/run`, `/proc`, or `/sys`.
- **The daemon talks to Docker directly**, through the engine socket or `docker.host`, with the user's own access; there is no socket proxy between them. What is enforced is that the socket never reaches a container: the baseline above gives none of Ícaro's containers the socket; the [mount policy](adr/0011-mount-policy.md) refuses engine sockets, directories holding one, and engine state directories (`~/.docker`, `~/.colima`, `~/.orbstack`, …) even when allow-listed; workflow validation and the compose lint reject socket mounts; and the preview proxy reads routes from files, not the Docker API ([ADR 0017](adr/0017-preview-proxy-file-provider.md)). The daemon itself is reachable only over its `0600` Unix socket or authenticated TCP, and it creates containers only from the typed specs built in `internal/container`. A compromised daemon still has the user's full Docker access, which on most hosts amounts to root on the Docker host or VM. **Future hardening:** a socket proxy that allows only the Engine API calls the daemon makes (the `docker` package's interfaces list them), so a compromised daemon could not `exec` into other containers or mount arbitrary host paths.
- An allowlist of mountable directories ([ADR 0011](adr/0011-mount-policy.md)). Never mount the entire `$HOME` by default; a "shared home" must be an explicit profile choice, and even then credential directories are masked, never exposed. No configuration key enables a shared home yet.
- The preview Compose goes through its own lint: block `privileged`, `pid: host`, `network_mode: host`, joining or borrowing containers outside the project (`container:` namespaces, `volumes_from`), mounts outside the allowed root (after resolving symlinks), the Docker socket, dangerous capabilities, and Ícaro's reserved `icaro-*` networks and aliases, unless overridden with user confirmation.

**Agent credentials and egress** ([ADR 0005](adr/0005-persistent-home-egress.md))

- Agent credentials live only in the managed per-profile home, seeded at login. The host's real `~/.claude`/`~/.config/gh`/`~/.aws` is never bind-mounted.
- **Egress allowlist: mandatory, on by default, locked to provider endpoints.** With the credential inside the container, this allowlist is the primary mitigation for threat #1. The allowlist is defined per profile.
- **Credential injection, opt-in per profile** ([ADR 0028](adr/0028-credential-injection.md)). A profile with `inject` keeps its provider API key in the secret store, host-bound to the provider's API host. Its containers get a base URL on the profile's egress proxy and a per-session capability token. The proxy relays to the daemon over a socket only it mounts. The daemon checks the token (current token of a running session of that profile), allows only the provider paths the agent CLIs need, drops client credentials, adds the key, calls the provider over verified TLS, filters the key out of the streamed response and writes a per-session audit line. The key is in no container, so it cannot be exfiltrated. It can still be **used** through the proxy within the path allowlist, for example to burn quota. Subscription OAuth logins are not covered and stay as above (spike S4).
- **Git credentials stay on the host.** `icaro session push` pushes a session's own branch from the host with the user's git credentials, so no container needs them. Every host-side git command on session worktrees runs with `core.fsmonitor=false`, `core.hooksPath=/dev/null`, `protocol.file.allow=never` and no submodule recursion, because the agent controlled the worktree.
- Docker non-root is documented as a weak boundary. On Linux, a profile can run its containers under gVisor (`profiles.<name>.runtime: runsc`, [ADR 0029](adr/0029-gvisor-runtime.md)), so an escape also needs a gVisor bug. It applies to the profile's agent sessions, to agent steps run under that profile, and, for `workflows.profile`, to image steps; Ícaro's helpers and preview stacks stay on Docker's default runtime.

**Secrets and logs**

- Secrets in the macOS keychain / Linux secret store when available; fallback to an encrypted `0600` file only after an explicit password.
- Logs: a secret redactor for every known secret value (6+ characters), known patterns, and structured records, covering HTTP response bodies from integration actions; never log the full env.
- MCP surface (architecture §10): same auth as the API; no tool returns a secret value; no destructive tools in v1.
- **Agent steps run only under profiles the operator lists** ([ADR 0037](adr/0037-agent-steps.md)). `workflows.agent_profiles` is empty by default and is the boundary: a workflow cannot choose any other profile, and validation refuses an unlisted one. Each attempt gets a fresh home layer over the profile's seed, discarded when it ends, and the profile's own egress allowlist (never `workflows.profile`'s); with `inject` the CLI gets a capability token, not the key. The prompt cannot read `secrets`, the stream is capped, parsed as untrusted input and redacted into the log, and the image is pinned by digest for the run. A prompt fed by an integration trigger is treated as untrusted: validation warns, and the agent can reach only its allowlist, its workspace, its home layer and its memory scope, with no daemon API.
- **The workflow assistant writes nothing on its own** ([ADR 0035](adr/0035-workflow-assistant-chat.md)). An `assist` session's socket serves the read-only authoring tools to a read-only caller, plus `propose_workflow` (a draft only the person applies) and `run_workflow`, which starts nothing until a person approves it over the authenticated API. The tool set comes from the session's kind, server-side. The CLI runs with the `icaro` server as its only MCP server and its built-in shell, file and web tools denied. Its stream and log are capped, parsed as untrusted input and secret-redacted as written. Ícaro runs the vendor's CLI under the profile's login and never reads that login itself.

**Integrations** ([ADR 0007](adr/0007-integration-manifests.md))

- Webhooks: signature verification per the integration manifest (HMAC etc.), replay protection, a maximum timestamp, a persisted delivery id, body size caps, and rate limiting; unsigned generic webhooks require a per-workflow random URL token.
- **Remote host tokens are URL-bound** ([ADR 0034](adr/0034-remote-hosts-and-trusted-loopback.md)). A remote daemon's API token is sealed with the master key in `remote_hosts`, sent only to that host's URL with redirects refused, never returned by the API, and outside the secret store, so no workflow can name it. Signing in needs `admin`.
- **The loopback UI can be trusted, opt-in** ([ADR 0034](adr/0034-remote-hosts-and-trusted-loopback.md)). `daemon.ui_trust_loopback` lets the UI listener serve a loopback peer without a sign-in, as the local user with `admin`. It still refuses a non-loopback `Host` (DNS rebinding), a cross-site `Origin`, and any mutation without the CSRF header. It is off by default because every local process and OS user can then act as the user.
- **Integration credentials are host-bound.** Secrets used by `uses:` actions live in the daemon's secret store with a host allowlist the user confirms at setup. The HTTP executor refuses to attach a secret to a request whose host is outside that binding — a malicious pack update gets a refusal, not the token. These secrets never enter a container.
- **HTTP action executor:** private-range URLs (localhost, link-local, RFC 1918) blocked by default; self-hosted services need a per-integration user opt-in that a pack cannot grant itself.
- `icaro integration add` shows the pack's complete permission summary (hosts, auth kinds) before activation — complete because manifests execute no code.

**Bots, computers and the vault** *(proposed: [ADR 0043](adr/0043-bots.md)–[ADR 0048](adr/0048-live-view-and-takeover.md); these become mandatory when the ADRs are accepted)*

- **Who manages bots and grants.** Bots run only under profiles listed in `bots.profiles`, empty by default. Only people create bots, change a bot's profile, computer or instructions, and grant vault logins. No MCP tool can, including for the bot itself.
- **Authority follows a message's origin,** server-side. Text from another bot or a workflow is wrapped as untrusted data, may use only `unattended` vault grants, and cannot leave pending handoffs in memory.
- **A computer** runs under the full container baseline. On Linux it runs on gVisor unless the operator sets `runc`, which doctor reports.
  - It sits on its own internal network, behind its own egress proxy. The proxy resolves each name, refuses the host if any answer is private, loopback, link-local, metadata, CGNAT or multicast, dials the checked address, and allows only ports 443 and 80 unless an entry names a port. Private targets need an explicit `private:` entry.
  - It listens on no port.
  - It holds no profile home, `inject` token, worktree or secret.
  - Its browser profile belongs to one bot.
- **The agent never holds a browser connection.** The daemon drives the browser over a `docker exec` stdio bridge. Every tool result is untrusted data with secret-like URL parameters redacted. There is no page-script (`evaluate`) tool.
- **Vault values are sealed per item.** The associated data binds each item to its id and exact origins.
  - Values are never returned by any API or MCP tool, except an `admin`-scope, logged display to a person.
  - They are typed only by the computer, into fields of the right kind, whose frame and form origins match the grant.
  - Each use is claimed once. A use interrupted after the first character is `uncertain` and never replayed.
  - URLs carrying a value are blocked, every encoded form of a value is redacted, and captures are refused while a value is visible.
- **A takeover is a leased hold.** It refuses every agent tool on the tab. Its input needs the lease, the UI cookie, the CSRF header and `write` scope. Frames are withheld during a vault entry.

**Operations**

- Every destructive action requires `--yes` or UI confirmation; non-interactive mode requires an explicit flag.

## `icaro doctor`

| Check | Severity | Remediation |
|---|---|---|
| Docker missing/inactive | error | OS-specific instructions |
| Orphaned lock/socket/PID (lock held by a non-existent PID, unreachable socket) | warning/error | `icaro doctor --fix` removes after validation |
| Orphaned sessions (container/worktree/preview gone after restart) | warning | re-attach or clean up the session ([ADR 0006](adr/0006-session-persistence-recovery.md)) |
| Injected credential unusable (a profile's `inject` names a missing secret, or one not bound to its provider's API host) | warning | `icaro secret set NAME --host <provider host>` ([ADR 0028](adr/0028-credential-injection.md)) |
| A profile's `runtime` not registered with Docker | error | install it and register it (gVisor: `sudo runsc install -- --host-uds=open`), or clear the runtime ([ADR 0029](adr/0029-gvisor-runtime.md)) |
| Insecure permissions on `~/.icaro` | error | fixes to 0700/0600 |
| Pending or failed migrations | error | runs or reports the migration |
| Unverified image | error | re-pull by known digest |
| Proxy without a dedicated network | error | recreates the network |
| Local DNS for `.test` misconfigured | warning when enabled | shows the resolver state; suggests `localhost:<port>` |
| Missing webhook secret | error when enabled | generates/requests a secret |
| Awaited events unreachable (a workflow awaits an integration event and `daemon.public_url` is unset) | warning | set `daemon.public_url`, or resolve the steps by hand with `icaro runs deliver` ([ADR 0032](adr/0032-await-event-steps.md)) |
| Dangerous compose | error | shows the blocked field |
| Memory distiller model unverified or unreachable (a pulled model whose SHA-256 does not match its pin, an endpoint that does not answer, or a failed job) | error/warning | `icaro memory model rm NAME --yes` and pull it again, or fix `memory.distill.endpoint` ([ADR 0036](adr/0036-local-memory-distiller.md)) |
| Workflow assistant unavailable (no profile runs claude or codex, its profile is not signed in, or its allowlist does not reach the provider) | warning | `icaro login <profile>`, or set `assistant.profile` ([ADR 0035](adr/0035-workflow-assistant-chat.md)) |
| Agent step profile not ready (a profile in `workflows.agent_profiles` is not signed in and injects no key, its allowlist does not reach the provider, or its image's CLI is older than the catalog's minimum) | warning | `icaro login <profile>`, fix the allowlist, or update the profile's image ([ADR 0037](adr/0037-agent-steps.md)) |
