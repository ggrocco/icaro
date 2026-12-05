# Bots

A **bot** is a persistent agent: a name, standing instructions, and the profile it runs under ([ADR 0051](../blueprint/docs/adr/0051-bots.md)). Unlike a session, a bot is not tied to a git worktree. It keeps its own files, memory and conversations across days, and holds several conversations ("threads") at once ([ADR 0052](../blueprint/docs/adr/0052-bot-inbox-and-delegation.md)).

> **Status: in progress ([Phase 22](../blueprint/docs/phases/22-bots.md)).**
> You can create and manage bots today. Running them comes next:
> - their containers, homes and turns;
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
```

The profile decides what a bot can reach: its egress allowlist, its runtime (gVisor or a Kata microVM) and its credential injection. See [Sessions and agents](sessions.md).

## Manage bots

Only people manage bots, from the CLI, the API or the web UI. No agent tool can create, change or delete a bot, including the bot itself.

```sh
icaro bot create billing --profile claude --display-name Billing \
  --description "Downloads vendor invoices" --instructions-file billing.md
icaro bot ls
icaro bot show billing
icaro bot edit billing --instructions "Check every invoice total twice."
icaro bot pause billing     # stops claiming work; its queue is kept
icaro bot resume billing
icaro bot archive billing   # stops it for good and makes it read-only
icaro bot rm billing --yes
```

- **The name is permanent.** It is the bot's handle for other bots and for workflows: lowercase letters, digits and hyphens, starting with a letter, at most 63 characters. Edit the display name instead.
- **Instructions** are the bot's standing instructions, written into its home as the agent CLI's instruction file when it runs, and limited to 64 KiB. Give them inline, from a file, or from stdin with `--instructions-file -`.
- **Statuses.**
  - An **active** bot claims work.
  - A **paused** bot keeps its queue but claims nothing.
  - An **archived** bot is stopped and read-only, and is listed only with `icaro bot ls --all`. Archiving cannot be undone. Delete the bot instead if you no longer need its history.

The API is under `/api/v1/bots`. Reading needs `read` scope and every change needs `write`. See the [CLI reference](cli.md#icaro-bot).
