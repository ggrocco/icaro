# Sessions and agents

A **session** is one unit of agent work: a git worktree, an isolated container running the agent against it, an optional live preview, and a scope in shared memory ([ADR 0002](../blueprint/docs/adr/0002-session-spine.md)). Run several at once, one per task.

```sh
cd ~/src/my-app
icaro claude                      # create-or-reuse this repository's session and attach claude
icaro codex                       # the same with codex
icaro sh                          # a shell in the session instead
icaro session create fix-login    # a new session on branch icaro/fix-login
icaro session list
icaro session attach ID           # reattach (-- CMD... runs a command instead)
icaro session stop ID             # stop the container; worktree and home are kept
icaro session start ID            # restart a stopped or orphaned session
icaro session push ID             # push its branch from the host with your git credentials
icaro session rm ID --yes         # remove the session and its worktree (the branch is kept)
```

The agent gets a real TTY, and its exit code becomes `icaro`'s exit code.

`session stop` and `session rm` also work on a session that is still `queued` or starting: the stop wins, and a start already under way removes the container it created instead of running it (a `session start` issued after the stop wins in turn, and `session rm` then refuses). If Docker cannot stop the container, the session is marked `error` with the reason (not `stopped`), and running `session stop` again retries.

## Worktrees

Ícaro is the only component that creates worktrees. `icaro session create [NAME]` runs `git worktree add -b icaro/NAME` under `~/.icaro/worktrees/<project>/<NAME>`, starting from `HEAD` (or `--base`). Without a name you get a short random one. Creating a session needs Docker to be reachable: otherwise `session create` (and the implicit create of `icaro sh`, `claude` and `codex`) fails at once with Docker's error, and nothing is created. Every worktree of a repository belongs to one **project**, whose id is derived from the main repository's path, so sessions on different branches of the same repository share project memory. The worktree is bind-mounted at `/workspace`, not copied, so your editor, the agent and the preview all see the same files. On Linux the container runs as your uid:gid (as `1000:1000` when the daemon runs as root), so files the agent writes are owned by you.

Every git command the daemon runs on a repository or a session worktree uses `core.fsmonitor=false`, `core.hooksPath=/dev/null`, `protocol.file.allow=never` and `submodule.recurse=false`, because the agent controlled the worktree's contents. Your hooks (for example `post-checkout`) therefore do not run when Ícaro creates a worktree, and no program a worktree names is run on the host.

### Pushing a session's branch

Agent containers hold no git credentials. Push from the host instead:

```sh
icaro session push ID                       # push icaro/NAME to origin
icaro session push ID --remote upstream     # another configured remote
icaro session push ID --force-with-lease    # after the agent rewrote history (asks first; --yes skips)
```

The daemon pushes the commit the session's branch points at to `refs/heads/icaro/NAME`, and nothing else: no tags (even with `push.followTags`) and no submodules. It runs from the main checkout with your git credentials, so the daemon's environment needs them (a credential helper or `ssh-agent`). `--remote` must name a remote configured in the repository. URLs, paths and mirror remotes are refused, and so is a remote whose URL is a local path, because the file transport is never used for session pushes. A plain force push is never done. `--force-with-lease` overwrites the remote branch only while it still points where your remote-tracking ref says (`git fetch` first). If there is no such ref, it requires that the branch does not exist on the remote yet. The agent can move that tracking ref in the shared `.git`, so the lease protects against clobbering work nobody fetched, not against the agent. Either way only the session's own branch can be overwritten. Your `pre-push` hook does not run.

## Profiles

A profile picks the agent, the image, the egress allowlist and any extra mounts. `icaro setup` writes the built-in profiles to `~/.icaro/config/icaro.yaml`:

```yaml
profiles:
  claude:
    agent: claude
    image: ghcr.io/ggrocco/icaro-agent-base:latest
    egress: [api.anthropic.com, console.anthropic.com, claude.ai, statsig.anthropic.com]
  codex:
    agent: codex
    image: ghcr.io/ggrocco/icaro-agent-base:latest
    egress: [api.openai.com, auth.openai.com, chatgpt.com]
  gemini:
    agent: gemini
    image: ghcr.io/ggrocco/icaro-agent-base:latest
    egress: [generativelanguage.googleapis.com, cloudcode-pa.googleapis.com, oauth2.googleapis.com, accounts.google.com, www.googleapis.com]
  shell:
    image: ghcr.io/ggrocco/icaro-agent-base:latest
    egress: []
  workflow:                       # used by workflow image steps (workflows.profile)
    image: ghcr.io/ggrocco/icaro-agent-base:latest
    egress: []
sessions:
  default_profile: claude
```

The `claude` allowlist leaves out `sentry.io`, Claude Code's error reporting: Sentry is a shared ingest service anyone can send data to, so allowing it gives a prompt-injected agent a way out. Claude Code works without it. To send its crash reports anyway, add `sentry.io` to the profile's `egress` list. Configs written by an older `icaro setup` may still list it; remove it there to close that path.

`--profile NAME` on `session create`, `sh`, `claude`, `codex` and `gemini` picks another profile. Gemini CLI runs in interactive sessions only; the workflow assistant and `agent` steps support `claude` and `codex`. A profile can also give its sessions a browser: a desktop (see [Browser sessions](browser.md)) or a [computer](#a-sessions-computer), which are both a computer. `icaro setup` pulls each image and pins it by digest; `icaro doctor` reports a pinned image that is missing or changed, and `--fix` pulls it again by its digest. The agent base image is built from [`images/agent-base/Dockerfile`](../images/agent-base/Dockerfile) (`make image-agent`).

## A session's computer

A coding session can have its own **computer**: a desktop and browser in a container of its own, apart from the agent's container, built like a [bot's computer](bots.md#a-bots-computer) ([ADR 0053](../blueprint/docs/adr/0053-computers.md)); [Computers](computers.md) covers what they share. A profile with a [desktop](browser.md) gets one with the profile's own `egress` list and `runtime`. Or name a computer profile in the agent profile:

```yaml
computers:
  profiles:
    web:
      egress: []        # no website; the session's own preview is always reachable
profiles:
  claude:
    computer: web       # a name under computers.profiles
```

- **Tools.** The agent is served the [browser tools](bots.md#browser-tools) on its MCP socket, all but `browser_handoff`, and never holds the browser's DevTools endpoint. The first call starts the computer. An `agent` step run under the profile gets a computer of its own the same way.
- **Its own preview.** While the session's [preview](previews.md) runs, the computer opens it at the address people use, such as `http://fix-login.localhost:8780`. The computer's proxy holds one route for it, to the preview's service, and never goes through the preview proxy, so another session's preview is refused, by its address and by its service's name. A new preview port restarts the computer with the new route. Other hosts are the computer profile's `egress` list, as for a bot.
- **Lifecycle.** The computer runs only while the session runs, and stops with it. Removing the session removes the computer and its directory, `~/.icaro/computers/<session id>`, with the browser profile and what it holds. An agent step's computer goes when the step ends. Idle computers stop after `computers.idle_timeout`, and session and bot computers share `computers.max_active`.
- **Files.** Downloads land in the session's `/workspace/downloads`, which is its worktree's `downloads/` directory: untracked files git will show until you move or ignore them. Uploads come from `/workspace`. Both copies follow the bot rules: regular files, never through a link, at most `computers.max_file_mb`.
- **Watch and take control.** `icaro session desktop ID` opens the computer's screen, starting the computer if it is not running. **Take control** there holds the computer: the agent's browser tools are refused with `person_has_control` until you release it. Each open and each lease is in the vault's audit trail.

## Profile homes and `icaro login`

Agent CLIs authenticate from their own home directory, so each profile has a persistent home under `~/.icaro/home/<profile>` ([ADR 0005](../blueprint/docs/adr/0005-persistent-home-egress.md)):

- `icaro login <profile>` runs the agent's login once, with the profile's **seed** home mounted read-write. It is the only command that writes to the seed. The login runs as the container user, so a daemon running as root first hands the seed to `1000:1000`.
- Every session mounts the seed **read-only** and gets its own writable layer on top (a Docker overlay volume on Linux, a per-session copy elsewhere; `sessions.home_mode: auto | overlay | copy`). Concurrent sessions share the login and never corrupt each other's `~/.claude`.
- The layer starts with the seed alone, not the image's own `/home/icaro` (its shell skeleton files), and belongs to the daemon's user, like the rest of `~/.icaro`. In 0.1.5 and earlier, an overlay layer took the image user's owner (uid 1000), so on a host whose uid is not 1000 the agent could not write its home and `icaro session rm` failed with a permission error. `icaro doctor` lists any such layer and prints the `sudo chown` that gives it back; then remove the session again.
- A token an agent refreshes lands in that session's layer. Run `icaro login` again to refresh the seed. Because the seed is the lower layer of every running overlay session, the daemon refuses a login while sessions of the profile are queued, starting, or running on overlay homes, and names them; stop them first (`icaro session stop ID`), or pass `--force`. While the login runs, new sessions of the profile wait in `queued` and start when it ends; a login whose CLI never reports back (it crashed) stops holding the profile after 30 minutes. Only one login per profile runs at a time.
- Your own `~/.claude`, `~/.codex`, `~/.ssh`, `~/.aws` and similar directories are never mounted.

Ícaro writes two things into each session's layer: the memory MCP server entry (`icaro mcp --socket /icaro/mcp.sock`) and the handoff preamble from `memory.preamble`. See [Shared memory](memory.md).

The layer keeps what the agent wrote across restarts, so the daemon treats it as untrusted when it writes those two things at each start. If one of the agent's config files (for example `~/.claude.json` or `~/.claude/CLAUDE.md`) is a symlink that leads out of the home, a named pipe, a device or larger than 64 MiB, the session fails to start and the error names the file. A symlink that stays inside the home is read through, then replaced by a regular file with the new contents; its target is left as it was. If the agent deleted one of those files, or its directory, from the seed in an overlay session, the next start puts it back from the seed with Ícaro's entries, as a new session would have it.

## Credential injection (API keys)

With a provider **API key**, a profile can keep the key out of every container ([ADR 0028](../blueprint/docs/adr/0028-credential-injection.md)). Store the key once, bound to the provider's API host:

```sh
icaro secret set anthropic-key --host api.anthropic.com   # the value is read from stdin or a hidden prompt
icaro secret set openai-key --host api.openai.com
```

Then point the profile at it:

```yaml
profiles:
  claude:
    inject:
      anthropic: anthropic-key
  codex:
    inject:
      openai: openai-key
```

Restart the daemon after changing `inject`. The agent container of such a profile gets `ANTHROPIC_BASE_URL=http://icaro-egress:3129/anthropic` (or `OPENAI_BASE_URL=http://icaro-egress:3129/openai/v1`) and, as its API key, a token that only identifies the session. Its requests go to the profile's egress proxy, which relays them over a socket that only the proxy mounts. The daemon then:

- checks that the token belongs to a running session of the profile;
- allows only the calls a coding session needs (Anthropic messages, token counting and models; OpenAI responses, chat completions and models);
- removes any credential the client sent and adds the real key;
- sends the request to the provider over verified TLS and streams the answer back.

Each request is logged, without bodies, to `~/.icaro/logs/inject/<session>.log`: method, path, status, bytes and duration. The token changes on every session start and stops working when the session stops or is removed. `icaro doctor` warns when an `inject` secret is missing or is not bound to the provider's host.

What this protects against, and what it does not:

- **The key cannot be copied out.** It is not in the container's environment, files, home or mounts, nor in the proxy container. A prompt-injected agent has nothing to exfiltrate.
- **The key can still be used.** A compromised agent can make the allowed provider calls through the proxy (spending your quota, for example), and the audit log tells you which session did. Because the agent no longer calls the provider directly, you can drop its API host (`api.anthropic.com`, `api.openai.com`) from the profile's `egress` list. Keep the other hosts the CLI needs.
- **Subscription logins are not covered.** With a Claude Pro/Max or ChatGPT sign-in (`icaro login`), the CLI keeps and refreshes its own token in the profile home, as described above. Profiles without `inject` work as before.
- **Not yet verified on real installs (spike S4):** whether the current Claude Code and Codex accept the placeholder key and base URL with no extra prompt, and whether they call endpoints outside the allowlist. A refused call shows up as a `403` from Ícaro and in the audit log.

## Egress allowlist

Each profile's container joins an internal Docker network (`icaro-egress-<profile>`) with no route off the host. Its only way out is a per-profile proxy that allows the profile's `egress` hosts (exact names or `*.domain`) and denies everything else ([ADR 0012](../blueprint/docs/adr/0012-egress-proxy-and-home-layers.md)). An empty list (`egress: []`) means no network at all. The proxy enforces this by network topology, not by trusting the agent to honor proxy variables. If a network with that name already exists but is not internal, or was not created by Ícaro, the session refuses to start rather than reuse it; `icaro doctor` reports such networks and `--fix` removes the unused ones. Because the agent's credential lives inside its container (unless the profile uses [credential injection](#credential-injection-api-keys)), this allowlist is the main protection against a prompt-injected agent sending data elsewhere. Keep it short.

The proxy also checks **where an allowed name points** ([ADR 0057](../blueprint/docs/adr/0057-egress-address-guard.md)). It resolves the name itself, skips every address that is private, loopback, link-local (including the cloud metadata address `169.254.169.254`) or otherwise reserved, and connects only to an address it checked. So a listed name, or a name under a listed `*.domain`, cannot be used to reach your machine, the Docker bridge or your LAN, even if its DNS says so.

It also checks **the port** ([ADR 0058](../blueprint/docs/adr/0058-egress-allowlist-ports.md)). An entry without a port allows HTTPS (CONNECT to 443) and plain HTTP (port 80), which is all most agents need. To reach another port, write it on the entry, `host:port`; a host needs one entry per port.

To let a profile reach something on a private address on purpose, such as a registry on your network, prefix its entry with `private:`. The prefix opens only that entry's port:

```yaml
profiles:
  claude:
    egress:
      - api.anthropic.com                  # HTTPS (443) and HTTP (80)
      - git.example.com:8443               # one other port of a public host
      - private:registry.lan:5000          # a registry on your LAN, port 5000 only
      - private:host.docker.internal:8080  # one service on this machine
      - private:[fd00::5]                  # an IPv6 address, in brackets
```

An entry is `[private:]host[:port]`: `host` is a name, `*.domain` or an IP address. A refused request gets a 403 from the proxy that names the entry to add: `host:port` for an unlisted port, `private:` for a private address. `icaro doctor` warns about allowlist entries that resolve only to private addresses.

On macOS, set `docker.helper_image` (for example to the agent base image), because the daemon cannot build the Linux proxy image from a macOS binary.

## Mounts

The session manager adds its own mounts: the worktree at `/workspace`, the profile home, the session's `/icaro` directory, and the repository's `.git`. Inside `.git`, everything your git reads to decide what to run is read-only: `config`, `hooks/` (created empty if missing), submodule config and hooks, other worktrees' admin files, and the session worktree's `.git` link files, so an agent cannot plant a hook or setting that your git would later run. Objects, refs and the session's own index stay writable, so the agent can commit. You can add more with `profiles.<name>.mounts` (`host:container[:ro]`), but only under directories listed in `mounts.allow`:

```yaml
mounts:
  allow: [~/datasets]
profiles:
  claude:
    mounts: ["~/datasets/fixtures:/data:ro"]
```

Mount sources are resolved through symlinks before they are checked. These are refused even if allowed ([ADR 0011](../blueprint/docs/adr/0011-mount-policy.md)): the host root, `/var/run`, `/proc`, `/sys`, `/dev`, `/etc`, any ancestor of `$HOME`, any credential directory (`~/.ssh`, `~/.aws`, `~/.config/gh`, …), any directory that contains one (so `~/.config`, `~/.local` and `~/Library` are refused, while `~/.config/nvim` is fine), container engine state directories (`~/.colima`, `~/.orbstack`, `~/.rd`, `~/.lima`, …), and a container engine socket or a directory holding one near its top. A refused mount fails the session and gives the reason.

## Isolation levels

Every session runs on the [container baseline](security.md#what-you-can-rely-on). A profile's `runtime` adds a second boundary under it:

| Level | `runtime` | The boundary | Host requirements |
| --- | --- | --- | --- |
| Containers | empty (Docker's default, runc) | The host kernel, with seccomp and no capabilities | Any Docker engine |
| gVisor | `runsc` | A user-space kernel between the container and yours | Linux, gVisor registered with Docker |
| MicroVM | `io.containerd.kata.v2` | A guest kernel in a hardware-virtualized VM | Linux with KVM, Kata Containers 3.x |

Docker Desktop on macOS and Windows offers only the first level. A [browser profile](browser.md)'s computer, where Chrome runs without its own sandbox, takes the strongest level the host has unless its profile names a runtime.

## Stronger isolation (gVisor)

On Linux, a profile can run its containers under [gVisor](https://gvisor.dev), a user-space kernel between the container and yours, so a container escape needs a gVisor bug as well as a kernel bug ([ADR 0029](../blueprint/docs/adr/0029-gvisor-runtime.md)). Everything above still applies; gVisor is added underneath it.

1. [Install gVisor](https://gvisor.dev/docs/user_guide/install/), then register it with Docker so that containers may connect to host sockets mounted into them. The session's memory socket, `/icaro/mcp.sock`, is one; Ícaro mounts no other.

   ```sh
   sudo runsc install -- --host-uds=open
   sudo systemctl restart docker
   ```

2. Set the profile's runtime and restart the daemon:

   ```yaml
   profiles:
     claude:
       runtime: runsc
   ```

New sessions of the profile start under gVisor; a running session keeps its container until it is recreated. A workflow's image steps run on the runtime of `workflows.profile` (`workflow` by default). Ícaro's own helpers (the egress proxy, the preview proxy) and preview stacks stay on Docker's default runtime. `icaro doctor` reports a profile whose runtime Docker has not registered.

System calls are slower under gVisor, so builds and tests in a session take longer. gVisor's own kernel runs as threads inside the container's process limit, so keep `limits.pids` at its default (512) or higher: with 64, a session with many mounts failed to start. Docker Desktop on macOS has no gVisor runtime.

## MicroVMs (Kata Containers)

On a Linux host with KVM, a profile can run each session in a [Kata Containers](https://katacontainers.io) microVM: the container gets its own guest kernel, so an exploit has to escape a hardware-virtualized VM as well as the container ([ADR 0048](../blueprint/docs/adr/0048-microvm-runtime.md)).

1. Install Kata Containers 3.x and check the host. Docker starts Kata's containerd shim by name, so no `daemon.json` entry is needed:

   ```sh
   kata-runtime check
   docker run --rm --runtime io.containerd.kata.v2 mirror.gcr.io/library/busybox:1.36 uname -r   # a guest kernel, not yours
   ```

2. Set the profile's runtime and restart the daemon:

   ```yaml
   profiles:
     browser:
       runtime: io.containerd.kata.v2   # or kata-qemu, kata-clh, kata-fc if registered under those names
   ```

A Kata guest reaches host directories over virtiofs, which carries files but cannot connect to a host Unix socket. A microVM session therefore reaches its memory and vault tools through its profile's egress proxy instead of `/icaro/mcp.sock`. The daemon writes a per-session token to `/icaro/mcp.token`, and the agent's MCP entry runs `icaro mcp --url http://icaro-egress:3129/mcp/ --token-file /icaro/mcp.token`. The token works only while the session runs, and only from the profile's internal network. The container also gets `ICARO_MICROVM=1`.

`icaro doctor` checks that `/dev/kvm` exists and can be opened, and that `kata-runtime check` passes, for every profile on a microVM runtime. Without nested virtualization (Docker Desktop, most cloud VMs unless enabled), such a profile cannot start. Interactive sessions are covered; on a microVM profile, workflow `agent` steps and assistant sessions start without their MCP tools for now.

## Concurrency cap

At most `sessions.max_active` agent sessions run at once. The default, `0`, means one per 4 GiB of RAM, with a minimum of 1. Sessions over the cap are stored as `queued` and start when a slot frees. Each container is also bounded by `limits` (memory, CPUs, pids, open files).

## Restarts and recovery

Sessions are stored in the database. When the daemon starts, it probes every session that was not finished: one whose container still runs is re-attached, and one whose container or worktree is gone is marked `orphaned` ([ADR 0006](../blueprint/docs/adr/0006-session-persistence-recovery.md)). The daemon keeps probing running sessions while it runs and does the same. When a session is marked `orphaned` and its container is still up, the container is stopped (not removed), so no agent with your credentials keeps running unsupervised. A session's preview is optional and is re-synced by the preview manager itself: a missing preview never orphans a session, and the stale link to it is dropped. `icaro doctor` lists orphaned sessions. `icaro session start ID` restarts one, and `icaro doctor --fix` cleans them up while keeping their worktrees. `doctor --fix` works on the database and Docker directly instead of going through the daemon (a known divergence from [ADR 0001](../blueprint/docs/adr/0001-single-daemon.md)), so it claims each session as it goes and skips one that is no longer orphaned, such as one the daemon re-attached or restarted after doctor listed it.

## Run sessions

Each workflow run also gets a session of kind `run`, whose workspace its steps share ([ADR 0010](../blueprint/docs/adr/0010-run-sessions.md)). `icaro session list --kind run` shows them.

## Assistant sessions

Each [workflow assistant](assistant.md) chat gets a session of kind `assist` ([ADR 0035](../blueprint/docs/adr/0035-workflow-assistant-chat.md)): a scratch workspace instead of a worktree, a container that idles between messages and stops after `assistant.idle_timeout`, and an MCP socket that serves the assistant's tools instead of memory. They have their own cap, `assistant.max_active`, and do not count against `sessions.max_active`. `icaro session list --kind assist` shows them; deleting the chat removes its session.

Each running [bot](bots.md) gets a session of kind `bot` ([ADR 0051](../blueprint/docs/adr/0051-bots.md)): no worktree, a home layer and a `/workspace` kept across stops under `~/.icaro/bots/<id>`, a container that stops after `bots.idle_timeout`, and its own cap, `bots.max_active`. Deleting the bot removes its session and files.
