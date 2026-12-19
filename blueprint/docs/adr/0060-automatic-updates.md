# ADR 0060 — Automatic updates

**Status:** Accepted. The open questions are settled below. Builds on [ADR 0021](0021-release-signing-and-updates.md) (signed releases, staged swap, rollback) and [ADR 0006](0006-session-persistence-recovery.md) (re-attach after a restart). Amends ADR 0021 in one place: before an automatic install, the daemon writes a database snapshot under `~/.icaro/backups/`, so an update is no longer guaranteed to write nothing under the state root. Built in [Phase 25](../phases/25-auto-update.md).

## Context

`icaro update` (Phase 8) installs a release only when someone runs it. Nothing tells the user that a release exists. A daemon that runs for weeks under the login service keeps an old binary, along with its old fixes and its old security fixes, until someone thinks to check.

Everything an automatic update needs already exists. Releases are signed, and the key is pinned in the binary. An install is staged and smoke-tested before an atomic swap, and the previous binary is kept for `--rollback`. Sessions re-attach after a daemon restart. What is missing:

- a check that runs on its own;
- a way to show its result in every client;
- a policy for when, if ever, the daemon installs a release by itself;
- a way back when the new binary fails to start, with no person at the keyboard.

Some installs must not replace their own binary:

- Homebrew, `.deb` and `.rpm` installs belong to their package manager.
- On Windows there is no `icaro update` ([ADR 0039](0039-windows-client.md)).
- The desktop app is not updated by `icaro update` ([ADR 0027](0027-desktop-app.md)).

## Decision

### The check

- **A daemon component, `internal/update` driven by an `updater` component wired in `internal/app`,** asks the configured source (`update.base_url`, else GitHub) for the latest release:
  - 2 minutes after the daemon starts;
  - then every `update.check_interval` (default `24h`, minimum `1h`), with up to 10% random jitter.
- **What a check sends.** The request carries a `User-Agent` of `icaro/<version> (<os>/<arch>)` and nothing else: no install ID, no usage data, no project names.
- **What a check keeps.** The result is held in memory and persisted as one row of daemon state:
  - `current`, `latest`, `available`;
  - `checked_at`;
  - the last error;
  - the release notes URL.

  A failed check is logged at debug level and retried at the next interval. It never reaches the user as an error, unless the last success is older than 7 days; then doctor shows a warning.
- **Which releases count.** Only versions that `update.Newer` ranks above the running one. Prereleases count only when `update.channel: prerelease` (default `stable`). A version the user skipped (`icaro update --skip <version>`, or **Skip this version** in the UI) is not offered again; a later release is.
- **Turning it off.** `update.check: false` turns the check off, for air-gapped or managed machines.

### Showing it

- **API.** These routes are served through a new `updatesvc` area package, with types mirrored in `internal/apiclient`:
  - `GET /api/v1/update` (`read`): the persisted state, plus `install_mode`, the reason an install is not possible, and any pending install.
  - `POST /api/v1/update/check` (`admin`): check now.
  - `POST /api/v1/update/install` (`admin`): install now.
  - `POST /api/v1/update/skip` (`admin`): skip a version.
- **Event.** An `update` event on the SSE stream fires when `available`, the pending install or the outcome of an install changes.
- **Web UI.** A dismissible banner names the new version and links to its notes. It shows **Install now** where the daemon can install, and the package manager's command where it cannot. Settings shows the policy and the last check.
- **Desktop app.** A tray notification when a version first becomes available, and a menu item that installs it.
- **CLI.** After a command that talks to the daemon, it prints one line to stderr when an update is available: `icaro <latest> is available: run icaro update --yes`. The line appears at most once a day, only on a TTY, and never with `--json` or `--quiet`. `icaro update --check` reads the daemon's state when a daemon runs, else it checks directly as today.

### Policy: `update.auto`

| Value | Behaviour |
|---|---|
| `off` | No check runs; same as `update.check: false` |
| `notify` (default) | Check and show; install only when a person asks |
| `install` | Check, download, verify and stage in the background; swap and restart at the next quiet moment |

**Who may install.** The daemon installs a release by itself only when:

- the policy is `install`;
- it runs from a binary it can replace: the binary's directory is writable by the daemon's user, and on the same filesystem as `icaro.new`;
- the binary was not installed by a package manager.

The install method is detected from the executable path: `Cellar`/`Caskroom` under the Homebrew prefix, `/usr/bin` or `/usr/lib` owned by root, or a `.icaro-install` marker that `install.sh` writes next to the binary. A package-manager install reports `install_mode: package_manager` with the command to run (`brew upgrade --cask icaro`, `apt upgrade icaro`, `dnf upgrade icaro`) and only notifies. Windows clients only notify, about the daemon they talk to.

**When.** An automatic install never interrupts work. The daemon waits for a quiet moment, when none of these is in flight:

- an assistant, agent-step or bot turn (each is one `docker exec` that a restart would cut);
- an attached terminal (`icaro sh`, `icaro claude`);
- a computer takeover lease;
- a desktop viewer connection;
- a workflow step in its first 30 seconds (to keep the restart away from container start).

Parked runs (approval, await, call, bot) and running detached containers do not block: they re-attach. With `update.window` set (`"HH:MM-HH:MM"`, local time), installs also wait for the window. A pending install that finds no quiet moment within `update.max_defer` (default `72h`) stops waiting. It becomes a notice ("update staged, waiting for a quiet moment"), with **Install now** for a person to force it.

**How.** The same path as `icaro update --yes`, run by the daemon:

1. Download, then verify the signature and the checksum against the pinned key. A release without a valid signature is never staged, under any policy.
2. Stage `icaro.new` and smoke-test it with `icaro.new version`.
3. On SQLite, write a snapshot with `VACUUM INTO ~/.icaro/backups/icaro-<old version>.db`. Keep the last 2 snapshots. On Postgres, the operator owns backups: the daemon writes none, and says so in the notice.
4. Swap atomically, keeping `icaro.prev`.
5. Hand off to the new binary (below).

### Handoff and automatic rollback

The daemon cannot restart itself and also watch the result, so it starts a watcher before it exits. The watcher is the *old* binary, run from `icaro.prev` with a hidden `icaro update --watch-handoff --from <old> --to <new>`. A broken new binary cannot take its own rollback down with it.

1. The daemon records the pending handoff in its state row, stops accepting new work, shuts down cleanly and releases its lock.
2. The watcher starts the new daemon: through the service manager when one supervises it, as `RestartDaemon` already does, else as `icaro serve --background`.
3. The watcher waits up to 60 seconds for the new daemon to hold the lock and answer its health endpoint with the new version.
4. **If it does,** the watcher records `installed`, and the new daemon emits the `update` event.
5. **If it does not,** the watcher:
   - stops whatever started;
   - renames `icaro.prev` back;
   - restores the database snapshot when the new binary ran migrations;
   - starts the old daemon;
   - records the version as `failed`, which skips it the way a person's skip would.

   The UI then shows "update to `<version>` failed and was rolled back", with a link to the new binary's startup log.

If the old daemon still holds the lock after the 60 seconds, the watcher never starts the new one. It renames `icaro.prev` back, waits up to 5 more minutes for the old daemon to stop, and starts it again, so a slow shutdown does not leave the machine without a daemon.

Two more guards keep an automatic install from interrupting work:

- **The quiet check runs again right before the swap.** The snapshot can take a while on a large database, and work started meanwhile undoes the handoff. The install then waits for the next quiet moment instead of failing. A person's **Install now** skips the check.
- **Only a daemon that comes back installs on its own.** That is one the login service runs, or one started detached (`icaro serve --background`, the CLI's auto-start, the desktop app; `StartProgram` marks it with `ICARO_DAEMON_DETACHED`). A daemon in a terminal, a container's main process or another supervisor's unit ends with its process. A supervisor's restart-on-failure policy does not restart a clean exit, so the daemon would stay down. Such a daemon records that the release waits for a person, who can still install it.

A person's `icaro update --yes` goes through the same watcher, so a failed manual install rolls back too.

### What is not updated

- The agent images: a profile's image keeps its pinned digest.
- The desktop app: it only shows the notice; updating the app is deferred.
- Integration packs: they update with the binary as they do today.
- Remote daemons ([ADR 0034](0034-remote-hosts-and-trusted-loopback.md)): each one checks and installs on its own policy. The UI shows each remote host's state, but cannot install on it without `admin` on that host.

## Consequences

- Users learn about releases from every client without polling GitHub themselves. A daemon left on `install` stays current without anyone at the keyboard.
- The signing key stays the only trust root. A compromised download host or mirror can withhold an update but cannot ship one. A compromised GitHub API can make the daemon *believe* a version exists. It then fails signature verification and is never staged.
- One request a day to GitHub reveals that an Ícaro install exists at the requesting IP, with its version and platform. `update.check: false` removes it.
- An automatic install restarts the daemon. It waits for a quiet moment, so no interactive turn is cut, but SSE streams and UI sessions reconnect.
- Rolling back across a schema migration is automatic on SQLite. On Postgres it needs the operator's own backup, as today. An install whose migration is not backward compatible is flagged in its release notes, and `install` mode treats such a release as `notify`. Its `release.json` carries `requires_manual: true`, signed through `checksums.txt`.
- ADR 0021's guarantee that updates never write under the state root narrows: an update writes only the snapshot under `~/.icaro/backups/`. It still never changes the config, the live database, homes or worktrees.

## Settled questions

- **Default policy.** `notify` stays the default, also after the handoff watcher has proven itself. A daemon installs by itself only when the user sets `update.auto: install`.
- **Where `requires_manual` lives.** In a `release.json` published with each release and listed in `checksums.txt`, so the ed25519 signature covers it. `checksums.txt` keeps the plain `sha256sum` format that `install.sh` and other tools read. `release.json` holds `version` and `requires_manual`. It may hold more fields later, and readers ignore fields they do not know. A release without it is treated as `requires_manual: false`.
- **Desktop app updates.** Out of scope. The app shows the daemon's notice and can ask the daemon to install, but the app itself is still updated by hand ([ADR 0027](0027-desktop-app.md)). An updater for the app is listed under [deferred designs](../02-decisions-risks.md#deferred-designs).
