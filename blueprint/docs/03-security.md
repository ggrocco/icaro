# Security & operational model

## Main threats

1. Prompt injection making an agent exfiltrate mounted files or the credentials in its profile home.
2. A malicious project using Compose to escalate privileges or mount sensitive paths.
3. A forged webhook triggering expensive or destructive workflows.
4. A Slack/email/DNS token exposed in a log or a world-readable file.
5. A duplicate process competing for Docker, the DB, or previews.
6. A malicious integration pack templating a stored credential into an attacker-controlled URL, or an action URL targeting the daemon/LAN (SSRF).
7. *(Proposed, with bots: [ADR 0053](adr/0053-computers.md), [ADR 0054](adr/0054-browser-tools.md).)* A web page a bot opens instructing the bot, or attacking its browser, to reach other bots, the host, the LAN or cloud metadata, or to act through a signed-in session.
8. *(Proposed, with vault sign-in: [ADR 0055](adr/0055-vault-sign-in.md).)* A saved login reaching the model, a log, a viewer, a URL, a lookalike site or a frame of another origin.
9. An agent writing a secret it read into shared project memory, which other sessions of the project read whatever their egress.
10. Text another bot, a workflow or a webhook wrote steering a bot as if a person had asked: delegating without end, interrupting other work, or leaving standing instructions in the bot's memory ([ADR 0052](adr/0052-bot-inbox-and-delegation.md)).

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
- **Agent-written files are read from the host through `internal/safefile`.** That covers worktrees, the run workspace and anything a preview stack can write: an `os.Root` at the tree, so no symlink or `..` leads out of it; a non-blocking open, so a FIFO cannot hang the daemon; regular files only; and a size cap the caller sets, so a huge or growing file fails instead of tying up the daemon. The preview config hash and compose fallback, `file:` outputs, the worktree's `.git` file, memory ingest, the agent config files in a profile home and the usage scan of profile homes read this way; the usage scan also walks each home through an `os.Root`, as the agent can change it during the walk.
- The preview Compose goes through its own lint: block `privileged`, `pid: host`, `network_mode: host`, joining or borrowing containers outside the project (`container:` namespaces, `volumes_from`), mounts outside the allowed root (after resolving symlinks), the Docker socket, dangerous capabilities, and Ícaro's reserved `icaro-*` networks and aliases, unless overridden with user confirmation.

**Agent credentials and egress** ([ADR 0005](adr/0005-persistent-home-egress.md))

- Agent credentials live only in the managed per-profile home, seeded at login. The host's real `~/.claude`/`~/.config/gh`/`~/.aws` is never bind-mounted.
- **The home layers are agent-written.** A session's layer, and a bot's, keeps what the agent wrote across restarts, and `icaro login` runs the agent's CLI against the seed. At each start the daemon reads the agent's config files from the layer, then the seed, through `internal/safefile`, and writes the MCP entry and preamble back by creating a new file inside the layer through an `os.Root` and renaming it over the name. The write never follows what is at the name: a symlink there is replaced. A symlink or directory that leads out of the layer, a FIFO, a device or an oversized file fails the start. The one device allowed is an overlay whiteout (0/0), where the session deleted a seed file or directory: it reads as the seed's copy, and the write replaces it.
- **Egress allowlist: mandatory, on by default, locked to provider endpoints.** With the credential inside the container, this allowlist is the primary mitigation for threat #1. The allowlist is defined per profile.
- **Allow-listed names are checked by address** ([ADR 0057](adr/0057-egress-address-guard.md)). The proxy resolves each name itself, skips every address in a blocked range, and dials the address it checked. The blocked ranges are loopback, private, link-local and metadata, CGNAT, multicast and reserved, NAT64 and 6to4 forms of those, Teredo and ULA, and they are the integration executor's ranges (`internal/netguard`). So an allow-listed or wildcard name cannot reach cloud metadata, the host or the LAN, and DNS rebinding cannot move a connection after the check. A host the operator writes as `private:<host>` may resolve to such addresses.
- **Allow-listed names are limited to their ports** ([ADR 0058](adr/0058-egress-allowlist-ports.md)). An entry is `[private:]host[:port]`. Without a port it allows CONNECT to 443 and plain HTTP to 80; `host:port` allows that one port. So an allowed name reaches the service the profile needs, not SSH, a database or an admin port on the same host, and a `private:` entry opens one service, not the whole machine or LAN host. Config validation, the proxy and doctor read entries with one parser (`netguard.ParseRule`, fuzzed), and the proxy refuses to start on an entry it cannot parse.
- **Credential injection, opt-in per profile** ([ADR 0028](adr/0028-credential-injection.md)). A profile with `inject` keeps its provider API key in the secret store, host-bound to the provider's API host. Its containers get a base URL on the profile's egress proxy and a per-session capability token. The proxy relays to the daemon over a socket only it mounts. The daemon checks the token (current token of a running session of that profile), allows only the provider paths the agent CLIs need, drops client credentials, adds the key, calls the provider over verified TLS, filters the key out of the streamed response and writes a per-session audit line. The key is in no container, so it cannot be exfiltrated. It can still be **used** through the proxy within the path allowlist, for example to burn quota. Subscription OAuth logins are not covered and stay as above (spike S4).
- **Git credentials stay on the host.** `icaro session push` pushes a session's own branch from the host with the user's git credentials, so no container needs them. Every host-side git command on session worktrees runs with `core.fsmonitor=false`, `core.hooksPath=/dev/null`, `protocol.file.allow=never` and no submodule recursion, because the agent controlled the worktree.
- Docker non-root is documented as a weak boundary. On Linux, a profile can run its containers under gVisor (`profiles.<name>.runtime: runsc`, [ADR 0029](adr/0029-gvisor-runtime.md)), so an escape also needs a gVisor bug. It applies to the profile's agent sessions, to agent steps run under that profile, and, for `workflows.profile`, to image steps; Ícaro's helpers and preview stacks stay on Docker's default runtime.
- **MicroVM profiles** ([ADR 0048](adr/0048-microvm-runtime.md)). On Linux with KVM, `runtime: io.containerd.kata.v2` runs the profile's containers in a Kata microVM, so an escape also needs a hypervisor escape. The baseline applies inside the guest. Because virtiofs cannot carry a host socket, the memory MCP goes through the profile's egress proxy relay, authenticated by the session's capability token (current token of a running session of that profile), never by the request.
- **Browser desktops** ([ADR 0050](adr/0050-session-desktop.md)). Chrome runs inside the session, through the session's egress proxy, with CDP and VNC bound to the container's loopback. It runs without its own sandbox, because the baseline forbids the namespaces it needs; a microVM runtime is the recommended boundary for it. A person reaches the desktop only through the daemon's authenticated WebSocket (`write`), bridged over `docker exec`; no port is published and every open is audited.

**Secrets and logs**

- Secrets in the macOS keychain / Linux secret store when available; fallback to an encrypted `0600` file only after an explicit password.
- Logs: a secret redactor for every known secret value (6+ characters), known patterns, and structured records, covering HTTP response bodies from integration actions; never log the full env.
- MCP surface (architecture §10): same auth as the API; no tool returns a secret value, with the one exception below; no destructive tools in v1.
- **Vault** ([ADR 0049](adr/0049-vault.md)). Website passwords and tokens for agents are vault entries, sealed with the master key and separate from workflow secrets, so neither kind can be read as the other. An entry is readable only by sessions of a profile it is granted to (optionally one project); grants need `admin`. `vault_get` on agent and step session MCP servers is the only tool that returns a value; the caller is the session fixed server-side, and the host `/mcp`, assistant sessions, the API and the CLI never return one. Every read, refusal and admin write gets an append-only `vault_audit` row with no value, written before the value is returned (fail closed). Returned values join the redactor set. An agent that read a value can still leak it through its allowlist: the audit records, it does not prevent.
- **Project memory holds no secrets** ([ADR 0004](adr/0004-memory-mcp.md#amendment-secrets-and-supersession)). Memory is served to every session of the project, whatever its egress, so a write is refused when it holds the value of a stored secret or vault entry, a well-known token format, or a credential assigned to a secret-named key. The error names where and what, never the value. A write that cannot be checked is refused. Distilled and imported memories are redacted with the same rules. Ingest skips files that may hold secrets, as before, and strips stored secret and vault values from what it reads, besides redacting token formats and secret-named values. A memory that a live memory supersedes is hidden from queries, so a replaced decision or handoff is not served as current.
- **Agent steps run only under profiles the operator lists** ([ADR 0037](adr/0037-agent-steps.md)). `workflows.agent_profiles` is empty by default and is the boundary: a workflow cannot choose any other profile, and validation refuses an unlisted one. Each attempt gets a fresh home layer over the profile's seed, discarded when it ends, and the profile's own egress allowlist (never `workflows.profile`'s); with `inject` the CLI gets a capability token, not the key. The prompt cannot read `secrets`, the stream is capped, parsed as untrusted input and redacted into the log, and the image is pinned by digest for the run. A prompt fed by an integration trigger is treated as untrusted: validation warns, and the agent can reach only its allowlist, its workspace, its home layer and its memory scope, with no daemon API.
- **The workflow assistant writes nothing on its own** ([ADR 0035](adr/0035-workflow-assistant-chat.md)). An `assist` session's socket serves the read-only authoring tools to a read-only caller, plus `propose_workflow` (a draft only the person applies) and `run_workflow`, which starts nothing until a person approves it over the authenticated API. The tool set comes from the session's kind, server-side. The CLI runs with the `icaro` server as its only MCP server and its built-in shell, file and web tools denied. Its stream and log are capped, parsed as untrusted input and secret-redacted as written. Ícaro runs the vendor's CLI under the profile's login and never reads that login itself.

**Integrations** ([ADR 0007](adr/0007-integration-manifests.md))

- Webhooks: signature verification per the integration manifest (HMAC etc.), replay protection, a maximum timestamp, a persisted delivery id, body size caps, and rate limiting; unsigned generic webhooks require a per-workflow random URL token.
- **Remote host tokens are URL-bound** ([ADR 0034](adr/0034-remote-hosts-and-trusted-loopback.md)). A remote daemon's API token is sealed with the master key in `remote_hosts`, sent only to that host's URL with redirects refused, never returned by the API, and outside the secret store, so no workflow can name it. Signing in needs `admin`.
- **The loopback UI can be trusted, opt-in** ([ADR 0034](adr/0034-remote-hosts-and-trusted-loopback.md)). `daemon.ui_trust_loopback` lets the UI listener serve a loopback peer without a sign-in, as the local user with `admin`. It still refuses a non-loopback `Host` (DNS rebinding), a cross-site `Origin`, and any mutation without the CSRF header. It is off by default because every local process and OS user can then act as the user.
- **Integration credentials are host-bound.** Secrets used by `uses:` actions live in the daemon's secret store with a host allowlist the user confirms at setup. The HTTP executor refuses to attach a secret to a request whose host is outside that binding — a malicious pack update gets a refusal, not the token. These secrets never enter a container.
- **HTTP action executor:** private-range URLs (localhost, link-local, RFC 1918) blocked by default; self-hosted services need a per-integration user opt-in that a pack cannot grant itself.
- `icaro integration add` shows the pack's complete permission summary (hosts, auth kinds) before activation — complete because manifests execute no code.

**Bots** ([ADR 0051](adr/0051-bots.md), [ADR 0052](adr/0052-bot-inbox-and-delegation.md))

- **Who manages bots.** Bots run only under profiles listed in `bots.profiles`, empty by default, and a bot's session refuses to start under any other. Only people create bots and change a bot's profile or instructions, over the API. No MCP tool can, including for the bot itself. With computers and vault sign-in (below), the same holds for a bot's computer and its vault grants (`admin`).
- **Bots share nothing but their profile's seed and egress.** Each bot has its own container, home layer, workspace and memory scope (`bot:<id>`). Bots of one profile share only the profile's read-only seed and its egress proxy, as that profile's sessions do. A bot's home layer is kept across stops, so a token its CLI refreshed stays there; `icaro bot reset-login` removes the catalog's credential files from it, and a change of profile removes every agent's.
- **The workspace is not a worktree.** The daemon mounts `~/.icaro/bots/<id>/workspace` itself after checking it is a real directory, never a link, since the user mount policy refuses `~/.icaro`. Host-side reads of it, such as attachments, go through an `os.Root` with a non-blocking open, regular files only and a size cap.
- **Authority follows a message's origin,** server-side. Text from another bot or a workflow is wrapped as untrusted data in the prompt, and memories written while the bot works on it carry `untrusted_input`: they cannot be pending handoffs or supersede what a person's work wrote. With vault sign-in, such text may also use only `unattended` grants.
- **A bot's MCP server trusts no call more than the bot's least trusted work** ([ADR 0052's amendment](adr/0052-bot-inbox-and-delegation.md#amendment-the-bot-tools-as-built)). The socket, or the relay's session token, names the bot. The `X-Icaro-Turn` header only names a turn, since every turn of a bot shares one container. A call counts as a person's only while every delivery the bot runs is a person's. A call that names none of its running turns counts as the bot itself, untrusted, and cannot send or interrupt. The server has the bot's memory, `list_bots`, `send_message` and `interrupt`, and none of a coding session's tools. `interrupt` reaches only deliveries the caller sent in the request it works on. Delegation is capped by depth and by a per-request budget, and every request is answered when it ends, so no chain waits forever. Attachments are copied by the daemon through `os.Root`: regular files only, size-capped, with no link leaving either workspace.
- **Interrupted work is not replayed.** A delivery a daemon restart caught mid-turn ends `interrupted`. Only a person retries it, and the thread's next turn is told how it ended.

**Computers and vault sign-in** *(proposed: [ADR 0053](adr/0053-computers.md)–[ADR 0056](adr/0056-computer-takeover.md); these become mandatory when the ADRs are accepted)*

- **A bot's browser is a computer, not part of its agent container.** A computer:
  - runs under the full baseline, on Kata where its check passes, else runsc, and on runc only when set (doctor reports it);
  - sits on its own internal network, behind its own egress proxy. The proxy resolves each name, refuses the host if any answer is private, loopback, link-local, metadata, CGNAT or multicast, dials the checked address, and allows only ports 443 and 80 unless an entry names a port. Private targets need an explicit `private:` entry;
  - exposes no CDP port;
  - holds no profile home, `inject` token, worktree or secret;
  - keeps a browser profile that belongs to one bot.
- **The agent never holds a browser connection to a computer.** The daemon drives the browser over a `docker exec` stdio bridge. Every tool result is untrusted data with secret-like URL parameters redacted. There is no page-script (`evaluate`) tool.
- **Logins with `sign_in` delivery are never returned to an agent:**
  - `vault_get` refuses their password and TOTP seed;
  - only a computer types them, into fields of the right kind whose frame and form origins match the grant;
  - the audit row is written before any value leaves the daemon;
  - each use is claimed once, and a use interrupted after the first character is `uncertain` and never replayed;
  - URLs carrying a value are blocked, every encoded form of a value is redacted, and captures and viewers are refused while a value is visible;
  - entries are sealed with associated data that binds their name, kind, delivery and origins.
- **Control of a desktop or computer is a leased takeover.** The daemon drops viewers' keyboard and pointer events unless their connection holds the lease, and a held computer refuses every agent tool. Viewers are closed during a sign-in.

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
| A microVM profile on a host without a usable `/dev/kvm`, or `kata-runtime check` failing | error | enable KVM (nested virtualization on a VM), install Kata, or move the profile to gVisor; Docker Desktop has no microVM runtime ([ADR 0048](adr/0048-microvm-runtime.md)) |
| Vault entry with no grant (no session can read it) | warning | `icaro vault grant NAME --profile P`, or remove it ([ADR 0049](adr/0049-vault.md)) |
| An egress allowlist entry that resolves only to private, loopback, link-local or reserved addresses | warning | write it as `private:<entry>` (keeping any `:port`) if the profile should reach it, or remove it ([ADR 0057](adr/0057-egress-address-guard.md), [ADR 0058](adr/0058-egress-allowlist-ports.md)) |
| Commit check reports failing for over an hour | warning | check the integration's credentials and permissions on the target repository; the reporter keeps retrying, and the run page shows the last error ([ADR 0060](adr/0060-commit-checks.md)) |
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
| A bot's profile not in `bots.profiles` (its session refuses to start, so its messages fail) | warning | move the bot with `icaro bot edit NAME --profile P` to a listed profile, list its profile, or archive the bot ([ADR 0051](adr/0051-bots.md)) |
| Bot profile not ready (a profile in `bots.profiles` is not signed in and injects no key, or its allowlist does not reach the provider) | warning | `icaro login <profile>`, or fix the allowlist ([ADR 0051](adr/0051-bots.md)) |
| Bot home fell back to a copy (overlays are expected, but a bot's home layer is a copy, which keeps its form and does not see a new login of its profile) | warning | after each `icaro login <profile>`, run `icaro bot reset-login NAME --yes`; fix overlay support so new bots get an overlay ([ADR 0051](adr/0051-bots.md), [ADR 0012](adr/0012-egress-proxy-and-home-layers.md)) |
