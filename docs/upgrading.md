# Installing, upgrading and rolling back

## Install

```sh
curl -fsSL https://github.com/ggrocco/icaro/releases/latest/download/install.sh | sh
```

`install.sh` detects your OS (Linux or macOS) and architecture (amd64 or arm64), then downloads the release archive, `checksums.txt` and `checksums.txt.sig`. It verifies the ed25519 signature over `checksums.txt` with the public key embedded in the published script (this needs OpenSSL 3.0+), then checks the archive's sha256 against that list. If either check fails, it installs nothing. By default it installs into `~/.local/bin`. It refuses to run as root unless you pass `--bin-dir`. Options:

| Option | Effect |
|---|---|
| `--version v0.3.0` | install a specific release |
| `--bin-dir DIR` | install somewhere else (required as root) |
| `--base-url URL` | use a mirror laid out as `URL/latest` and `URL/<tag>/<asset>` |
| `--insecure-skip-signature` | skip the signature check (the checksum is still verified); prints a warning |

On macOS you can also use Homebrew: `brew install ggrocco/tap/icaro`.

## Upgrade

```sh
icaro update --check     # is there a newer release?
icaro update --yes       # install it
```

`icaro update` applies the same checks as `install.sh`, verifying the signature against the key compiled into the binary (or `update.public_key` in the config). It writes the new binary next to the current one as `icaro.new` and runs `icaro.new version` as a smoke test. Then it renames the new binary over the old one, which is atomic, and keeps the previous binary as `icaro.prev`.

If a daemon is running, `icaro update` hands it off to the new binary:

1. It stops the daemon. When the login service (`icaro service install`) runs it, it uses the service manager (`systemctl --user stop`, or `launchctl kill SIGTERM` on macOS), so the daemon stays supervised. Otherwise it sends SIGTERM.
2. On SQLite, it writes a snapshot of the database to `~/.icaro/backups/icaro-<old version>.db` and keeps the last 2.
3. It starts the new binary, through the service manager when one ran the daemon, and waits up to 60 seconds for it to answer with the new version.
4. If the new daemon does not come up, it rolls back: it puts `icaro.prev` back, restores the snapshot (the new binary may have migrated the database), and starts the old daemon. That daemon records the version as rolled back, and it is not offered again.

If the old daemon has not let go of its lock within 60 seconds, the new one is never started. The watcher puts `icaro.prev` back and waits up to 5 more minutes for the old daemon to stop, then starts it again, so the machine is not left without a daemon. One that still runs after that keeps running, and the watcher's log says so.

Running sessions re-attach to their containers through the startup reconciliation pass ([ADR 0006](../blueprint/docs/adr/0006-session-persistence-recovery.md)). Pass `--no-restart` to restart the daemon yourself.

An update writes only one thing under the state root (`~/.icaro`): the database snapshot under `backups/`. The config, the live database, profile homes, and worktrees stay as they are.

Set `update.base_url` to update from a mirror rather than GitHub.

## Update notices

The daemon checks for a newer release on its own ([ADR 0060](../blueprint/docs/adr/0060-automatic-updates.md)): 2 minutes after it starts, then once a day. Each check sends only `User-Agent: icaro/<version> (<os>/<arch>)`, with no install ID or usage data. A failed check is retried at the next interval. `icaro doctor` warns when no check has succeeded for a week.

When a release is available:

- the [web UI](ui.md) shows a banner on every page, with **Install now** and **Skip this version**, and its **Settings** page shows the policy, the last check and the last install;
- the [desktop app](desktop.md) posts a notification once per version and adds **Install update** to its menu;
- after a command that talks to the daemon, the CLI prints one line to stderr, at most once a day, only on a terminal, and never with `--json`;
- `icaro doctor` names it;
- `icaro update --check` asks the running daemon, so it gives the same answer as every client.

`icaro update --skip v1.2.3` stops the daemon offering that version; a later release is offered again. A development build is never offered a release; `icaro update --yes` still installs one on request.

If a package manager installed icaro (Homebrew, a `.deb` or `.rpm`), the notice names the command to run instead, and the daemon never replaces that binary itself.

A daemon running from the published container image never replaces its binary either, even as root: the notice says to pull a newer image and recreate the container ([Run the daemon in Docker](docker.md#upgrade)).

| Setting | Default | Effect |
|---|---|---|
| `update.check` | `true` | `false` makes no request to the release source at all |
| `update.auto` | `notify` | `off` (no check), `notify` (check and show) or `install` |
| `update.channel` | `stable` | `prerelease` also offers release candidates |
| `update.check_interval` | `24h` | time between checks; at least `1h` |
| `update.window` | none | `HH:MM-HH:MM`, local time: when an automatic install may run |
| `update.max_defer` | `72h` | how long a staged install waits for a quiet moment |

### Automatic install

With `update.auto: install`, the daemon downloads, verifies and stages each release it offers (`icaro.new`, smoke-tested) in the background. It then swaps the release in at the next quiet moment, when none of these is in flight:

- an assistant turn, queued or running;
- a bot turn;
- an agent step;
- any other workflow step in its first 30 seconds;
- an open desktop, a session's or a bot's computer's, including one where a person has taken control;
- a terminal attached with `icaro sh`, `icaro claude`, `icaro codex`, `icaro gemini` or `icaro session attach`.

Parked runs (approval, wait, call, bot), a bot waiting for a person to take over its browser, and running containers do not block: they re-attach after the restart. An attached terminal holds a lease on the daemon while it is open, and lets go when it closes, however it exits. A terminal still open when you run `icaro update --yes`, or when the install is started from the web UI, keeps working: the lease is taken again from the new daemon. A terminal opened by an older `icaro`, or a `docker exec` run by hand, is not seen. With `update.window` set, the install also waits for the window. `icaro update --check` and `icaro doctor` show what the staged release is waiting for.

At the quiet moment the daemon writes the SQLite snapshot, looks again for work that started while the snapshot was written, swaps the binary, starts the handoff watcher from `icaro.prev`, and exits. The watcher runs as `icaro update --watch-handoff` (as a transient systemd unit when systemd runs the daemon) and logs to `~/.icaro/logs/update-watch.log`. It is the same watcher as `icaro update --yes`: it starts the new daemon, and rolls back if that daemon does not answer with the new version within 60 seconds. If work started during the snapshot, nothing is swapped and the install waits for the next quiet moment.

Some releases are never installed automatically:

- **No quiet moment within `update.max_defer`.** The staged install stops waiting, and `icaro doctor` warns. Install it with `icaro update --yes`, or with `POST /api/v1/update/install` (`admin`), which installs at once without waiting.
- **The release's `release.json` sets `requires_manual: true`.** That file is listed in the signed `checksums.txt`. The daemon only notifies; install the release by hand after reading its notes.
- **An install the daemon may not replace.** This covers a package manager's binary, an unwritable one, the [container image](docker.md)'s, and Windows.
- **A daemon nothing would bring back.** Only a daemon run by the login service (`icaro service install`), or started detached (`icaro serve --background`, the CLI's auto-start, the desktop app), installs on its own. A daemon in a terminal, as a container's main process, or under another supervisor would end with its process, and a supervisor that restarts on failure does not restart one that exits cleanly. Such a daemon only records that the release waits for a person: install it from the web UI or with `icaro update --yes`.

On Postgres the daemon writes no snapshot: back the database up yourself. A rolled-back install shows in `icaro doctor`, `icaro update --check`, the web UI (until you dismiss it) and a desktop notification.

## Roll back

```sh
icaro update --rollback --yes
```

This restores `icaro.prev` and restarts the daemon. Only one previous binary is kept.

## Config and database migrations

- **Config.** `~/.icaro/config/icaro.yaml` has a `version` key (currently `1`). A binary refuses a config written for a newer schema version instead of half-applying it. When a release bumps the config version, its notes describe the change, and the old version keeps loading until you edit the file.
- **Database.** Schema changes are numbered migrations for SQLite and Postgres. The daemon applies pending migrations at startup. `icaro migrate` applies them by hand, and `icaro doctor` reports pending ones (`icaro doctor --fix` applies them).
- **Rolling back across a migration.** An older binary does not undo migrations a newer one applied. On SQLite, `icaro update` snapshots the database to `~/.icaro/backups/icaro-<old version>.db` before it restarts the daemon, and restores the snapshot itself when the new daemon does not come up. To roll back later by hand, stop the daemon, copy that snapshot over `~/.icaro/config/icaro.db`, and run `icaro update --rollback --yes`.

## Start at login

`icaro service install` keeps the daemon running across logins and crashes. See [Start at login](README.md#start-at-login).
