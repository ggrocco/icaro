# Ícaro documentation

These pages describe how to use what is built. The design (architecture, decisions, security model, roadmap) lives in [`blueprint/`](../blueprint/README.md).

## Get started

- [Quickstart](quickstart.md): install, first session, first workflow, the web UI
- [Installing, upgrading and rolling back](upgrading.md)

## Use

- [Sessions and agents](sessions.md): worktrees, profiles, profile homes and `icaro login`, the egress allowlist, mounts, isolation levels (gVisor, Kata microVMs), the concurrency cap
- [Browser sessions](browser.md): a desktop with Chrome for agents, on a computer apart from their container, watching and taking over
- [Vault](vault.md): logins and tokens agents may read, grants, and the audit trail
- [Bots](bots.md): persistent agents with their own instructions and profile (in progress)
- [Computers](computers.md): the browser desktops bots and sessions drive, their settings, isolation, image and doctor checks
- [Workflows](workflows.md): the v1 format, steps, outputs, expressions, secrets, runs, concurrency, cron
- [Integrations](integrations.md): built-in integrations, credentials, webhooks and deliveries, actions, packs
- [Software factory](factory.md): issues and labels drive planning workflows, with people at every gate
- [Previews](previews.md): per-worktree preview URLs and the compose lint
- [Shared memory](memory.md): what agents remember and how they reach it
- [Agents and MCP](agents.md): a hands-on MCP and skills tutorial, client setup, workflow authoring, and troubleshooting
- [Workflow assistant](assistant.md): a chat beside the editor that runs your own agent CLI, on a subscription or an API key
- [Web UI](ui.md): `icaro ui`, sign-in, what the UI shows
- [User accounts](accounts.md): passkeys, an authenticator app and recovery codes for each person who signs in
- [Desktop app](desktop.md): the menu bar app, notifications, launch at login
- [Windows](windows.md): WSL2, or `icaro.exe` as a client of a daemon elsewhere
- [Docker](docker.md): run the daemon from its published image, releases or edge builds of `main`
- [Usage tracking](#usage-tracking)
- [CLI reference](cli.md) (generated)

## Operate

- [Security](security.md): what you can rely on, what you cannot, and `icaro doctor`
- [Start at login](#start-at-login)
- [FAQ](faq.md)

## Usage tracking

`icaro usage` reads the Claude Code transcripts written in each profile home and prints tokens per day and model. With `--host-claude` it also reads your own `~/.claude`, read-only. It also reports the tokens workflow agent steps (`agent-steps`, per run and step) and assistant chats (`assistant`, per chat and day) recorded in the database, and skips those sessions' own transcripts so nothing is counted twice. Every row names its source and confidence. Transcript costs are list-price estimates for the model's own price entry; a model without one, such as a version newer than the table, shows no cost. Steps and chats show the CLI's own cost figure only for profiles with `inject`, since a subscription login is not billed per token. Set `usage.daily_limit_usd` to get an alert when a day's estimated spend reaches it; days follow `usage.timezone`. An unreadable source shows as an `unavailable` row and never fails the command. A profile home holds what its sessions' agents wrote, so transcripts are read only as regular files inside the home (or inside `~/.claude`): a named pipe, a device or a symlink that leads out is skipped. Each run saves the rows as snapshots in the database (`--no-save` skips that), and the daemon saves the profile homes' last 7 days hourly; when a transcript is later deleted, its rows come back from the snapshot with confidence `snapshot`. The web UI's **Usage** page shows the same report for the profile homes (`GET /api/v1/usage?since=7d`, which only reads); your own `~/.claude` stays a CLI opt-in.

## Start at login

`icaro service install` writes a launchd user agent (`~/Library/LaunchAgents/dev.icaro.daemon.plist`) on macOS or a systemd user unit (`~/.config/systemd/user/icaro.service`) on Linux, and starts it. The daemon runs headless; no window opens. `--dry-run` prints the unit, `icaro service status` reports it, and `icaro service uninstall --yes` removes it.
