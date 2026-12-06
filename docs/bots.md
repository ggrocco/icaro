# Bots

A **bot** is a persistent agent: a name, standing instructions, and the profile it runs under ([ADR 0051](../blueprint/docs/adr/0051-bots.md)). Unlike a session, a bot is not tied to a git worktree. It keeps its own files, memory and conversations across days, and holds several conversations ("threads") at once ([ADR 0052](../blueprint/docs/adr/0052-bot-inbox-and-delegation.md)).

> **Status: in progress ([Phase 22](../blueprint/docs/phases/22-bots.md)).**
> You can create and manage bots today. The daemon can run each one in its own container with a kept home and workspace, and run its agent's turns there. Giving them work comes next:
> - messages, threads and delegation between bots;
> - the `bot` workflow step;
> - the Bots page in the web UI.
>
> Each part is added in its own release.

## Turn bots on

Bots are off until you list the profiles they may run under. A bot can name no other profile. List only profiles whose agent is `claude` or `codex`, since bots run their CLI headless:

```yaml
bots:
  profiles: [claude]
  max_active: 2         # bot containers running at once; more wait
  idle_timeout: 15m     # a bot's container stops after this long without a turn
  max_threads: 2        # turns one bot runs at once, one per conversation
  turn_timeout: 1h      # a turn that runs longer is stopped and fails
```

The profile decides what a bot can reach: its egress allowlist, its runtime (gVisor or a Kata microVM) and its credential injection. A bot's browser is its own computer (Phase 23), so a profile with a `desktop` cannot be listed. See [Sessions and agents](sessions.md).

## Manage bots

Only people manage bots, from the CLI, the API or the web UI. No agent tool can create, change or delete a bot, including the bot itself.

```sh
icaro bot create billing --profile claude --display-name Billing \
  --description "Downloads vendor invoices" --instructions-file billing.md
icaro bot ls
icaro bot show billing
icaro bot edit billing --instructions "Check every invoice total twice."
icaro bot pause billing     # stops claiming work; running turns finish, its queue is kept
icaro bot resume billing
icaro bot archive billing   # stops it and its container for good and makes it read-only
icaro bot rm billing --yes  # deletes it with its home, transcripts and workspace
```

- **The name is permanent.** It is the bot's handle for other bots and for workflows: lowercase letters, digits and hyphens, starting with a letter, at most 63 characters. Edit the display name instead.
- **Instructions** are the bot's standing instructions, written into its home as the agent CLI's instruction file when it runs, and limited to 64 KiB. Give them inline, from a file, or from stdin with `--instructions-file -`.
- **Edits.** New instructions apply when the bot's container next starts. A new profile stops the container at once, ending a running turn. At its next start the bot's home is laid over the new profile's seed and loses every agent's login, so no login crosses profiles.
- **Statuses.**
  - An **active** bot claims work.
  - A **paused** bot keeps its queue but claims nothing.
  - An **archived** bot is stopped and read-only, and is listed only with `icaro bot ls --all`. Archiving cannot be undone. Delete the bot instead if you no longer need its history.

The API is under `/api/v1/bots`. Reading needs `read` scope and every change needs `write`. See the [CLI reference](cli.md#icaro-bot).

## How a bot runs

Each active bot runs in one long-lived container, a session of kind `bot` ([ADR 0051](../blueprint/docs/adr/0051-bots.md)). It starts when the bot has work and stops after `bots.idle_timeout` without a turn. At most `bots.max_active` bot containers run at once; the others wait queued and start as slots free. Bots have their own cap and do not count against `sessions.max_active`. `icaro session list --kind bot` lists their sessions.

The container runs under the same baseline as every session, with the profile's image, egress allowlist, runtime, mounts and credential injection. It has no worktree; it has a home and a workspace instead. The agent sees `ICARO_BOT` set to the bot's name.

- **Home.** `~/.icaro/bots/<id>/home` is a layer over the profile's home seed: an overlay on Linux, a copy elsewhere, as for sessions. Unlike a session's layer, it is kept when the container stops, so the agent CLI's transcripts and conversations continue after an idle stop, a restart of the daemon, or an upgrade. The bot's instructions are written into it as the CLI's instruction file at each start.
- **Workspace.** `~/.icaro/bots/<id>/workspace` is mounted at `/workspace`. It holds the bot's working files and is kept like its home. The daemon reads files from it only through a guarded reader, which refuses paths that leave the workspace, anything but a regular file, and files over a size cap.

Two bots share nothing: neither can read the other's home or workspace, even under one profile.

Each message a bot acts on is one **turn**: one run of the agent CLI in the bot's container, continuing that conversation by the CLI's own id. The CLI runs unattended with all of its tools, in `/workspace`. The container is the sandbox, as for an [agent step](workflows.md#agent-steps). A bot runs at most `bots.max_threads` turns at once, each in its own conversation. A turn that runs longer than `bots.turn_timeout` is stopped. Cancelling a turn stops the CLI and every process it started. Each turn's events are written, with secrets redacted, to `~/.icaro/logs/bots/<id>/`.

When the daemon restarts, it re-attaches to each running bot container and stops one it cannot use, keeping its home and workspace. A bot container that dies is stopped in the same way and starts again with the bot's next turn.

## Logins

A bot uses the login of its profile: `icaro login PROFILE` signs it in, as for sessions. While the login runs, the profile's bots wait queued. With overlay homes (Linux), a running bot's home sits over the seed the login rewrites, so the login refuses to run while one does; stop the bot's session first (`icaro session stop ID`), or pass `--force`.

Agent CLIs refresh their tokens in the home they run in, so a bot's layer can keep a login that has diverged from the profile's. When the bot's login has expired, sign the profile in again, then reset the bot's own copy:

```sh
icaro login claude
icaro bot reset-login billing --yes
```

`reset-login` stops the bot's container and removes the files the agent keeps its login in from the bot's home, so its next start uses the profile's login. Its transcripts and workspace stay.
