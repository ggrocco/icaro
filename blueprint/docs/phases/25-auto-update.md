# Phase 25 — Automatic updates

**Objective:** every client tells the user when a newer signed release exists, and a daemon set to `update.auto: install` installs it by itself at a quiet moment, rolling back on its own if the new binary does not come up. As decided in [ADR 0060](../adr/0060-automatic-updates.md), building on the update path of [Phase 8](08-distribution.md) and [ADR 0021](../adr/0021-release-signing-and-updates.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. Entry also needs:

- [Phase 8](08-distribution.md) done;
- ADR 0060 accepted. A change to its settled questions is made in the ADR first, then here.

## Deliverables

- [x] **Release pipeline.** GoReleaser publishes `release.json` (`version`, `requires_manual`), listed in `checksums.txt`. `hack/sign` and `install.sh` are unchanged.

  *`hack/releasemanifest` writes it before the build. A release is `requires_manual` when its tag is listed in `hack/releasemanifest/requires-manual.txt`, which a pull request changes before the tag, so the flag is reviewed like code.*
- [x] **Config.** New fields under `update`:
  - `check` (default `true`);
  - `auto` (`off`, `notify` (default), `install`);
  - `channel` (`stable` (default), `prerelease`);
  - `check_interval` (default `24h`, minimum `1h`);
  - `window` (`"HH:MM-HH:MM"`, optional);
  - `max_defer` (default `72h`).

  Each field is validated with a structured error, and the client settings are unchanged.
- [x] **Store** (both dialects): an `update_state` table with one row. It holds:
  - the current, latest and skipped versions, and the failed version;
  - `checked_at` and the last error;
  - the pending install: version, staged path, snapshot path, and handoff state.

  Writes use compare-and-set on the handoff state.
- [x] **Checker** in `internal/update`, run by an `updater` component wired in `internal/app`:
  - first check 2 minutes after start, then on the interval with jitter;
  - `User-Agent: icaro/<version> (<os>/<arch>)` and no other identifying data;
  - channel filtering, plus the skipped and failed versions;
  - failures retried silently at the next interval.

  The clock and HTTP are faked in its unit tests.
- [x] **Install mode detection.** Each install is one of `self`, `package_manager` (Homebrew, deb, rpm, each with the command to run) or `unsupported` (binary not writable, Windows). `install.sh` writes the `.icaro-install` marker.
- [x] **Quiet moments.** One predicate over the session, assist, bot, terminal, takeover and run managers, asked over their channels with no new locks. It answers whether work is in flight and names what blocks. It covers:
  - in-flight assistant, agent-step and bot turns;
  - attached terminals;
  - takeover leases and desktop viewers;
  - steps in their first 30 seconds.

  `update.window` and `update.max_defer` apply on top.

  *Built for assistant, bot and agent-step turns, steps in their first 30 seconds, desktop viewers and attached terminals. The turns and steps are counted in the store (`UpdateBusy`, read-only queries), the viewers by `desktopsvc`, and the terminals by `sessionsvc`. `icaro sh`, `icaro claude` and `icaro session attach` run `docker exec` themselves, so they hold a lease while it runs: `POST /api/v1/sessions/{id}/terminal`, held as long as the request is open, so a client that dies lets go with its connection. The client takes it again after a daemon restart. Takeover leases (Phase 23, ADR 0056) need no count of their own: a person takes control through an open desktop connection, which `desktopsvc` counts among the viewers, and a bot that asks for a person parks its delivery as `waiting` in the store, which a restart does not cut.*
- [x] **Background install.** Download, verify, stage and smoke-test through the existing Phase 8 code. Then:
  - on SQLite, a `VACUUM INTO` snapshot under `~/.icaro/backups/`, keeping the last 2;
  - the swap;
  - handoff.

  A release whose signed `release.json` has `requires_manual: true` is only notified; a release without `release.json` counts as `false`.
- [x] **Handoff watcher.** A hidden `icaro update --watch-handoff` runs from `icaro.prev`. It starts the new daemon, through the service manager when one supervises it, and waits up to 60 seconds for the lock and a health response with the new version. Otherwise it rolls back: the binary, the snapshot when migrations ran, a restart on the old binary, and the version recorded as failed. `icaro update --yes` uses the same watcher.

  *The watcher cannot tell whether the new daemon migrated the database, so it restores the snapshot on every rollback after the new daemon started. Writes made by the new daemon in those seconds are dropped with it. Under systemd the watcher runs as a transient unit (`systemd-run --user`), outside the daemon's cgroup; elsewhere it runs in its own session. A rollback leaves a marker in the run directory, so the old daemon records the outcome even on Postgres, where there is no snapshot.*
- [x] **API** in a new `updatesvc` area package, with types mirrored in `internal/apiclient` (`TestWireMatchesDomain`):
  - `GET /api/v1/update` (`read`);
  - `POST /api/v1/update/check`, `/install`, `/skip` (`admin`);
  - an `update` SSE event.

  *The event is served at `GET /api/v1/update/events`.*
- [x] **CLI.**
  - `icaro update --check` reads the daemon's state when a daemon runs.
  - `icaro update --skip <version>`.
  - A once-a-day stderr hint on a TTY, never with `--json` or `--quiet`.
  - Then run `go run ./hack/gendocs`.
- [x] **Web UI.**
  - An update banner (version, notes link, **Install now** or the package manager's command, **Skip this version**).
  - An Updates section in Settings: policy, channel, last check, pending install, last outcome.
  - A "rolled back" notice that links to the startup log.

  *The browser cannot open a local file, so the notice names the log's path (`~/.icaro/logs/daemon.log`) and links to Settings. The banner also tells a page loaded from the old version to reload once the daemon runs the new one. Settings is a new page; it reads the config and changes nothing. An install started from the UI writes a request in the run directory, valid for 3 minutes, so the next daemon (or the old one after a rollback) opens the loopback UI listener again; the page reconnects and offers **Reload**. Without it the listener stays closed until `icaro ui`, as ADR 0023 has it.*
- [x] **Desktop app.** A tray notification when a version first becomes available, and an **Install update** menu item, over `internal/apiclient` only.

  *It also notifies when the daemon comes back on a new version and when an install is rolled back. Clicking a notification opens Settings; only the menu item installs.*
- [x] **Doctor checks:**

  | Check | Severity |
  |---|---|
  | Update available | info |
  | Last successful check older than 7 days while checks are on | warning |
  | Staged install waiting longer than `max_defer` | warning |
  | Last automatic install rolled back | warning |

- [x] **Docs.** `docs/upgrading.md` covers the policy, quiet moments, snapshots and rollback; also update `docs/desktop.md`, `docs/ui.md` and `README.md`. Refresh the screenshots that show the banner.

  *No README screenshot showed a banner. `docs/images/web-update.png` is new: the banner and Settings of a real daemon offered a signed release from a local mirror. `web-run.png` still lacks the new **Settings** entry in the sidebar; it needs a Docker run of `hello` to refresh.*

## Acceptance criteria

- [x] With `notify`, a new signed release on a local mirror reaches the web UI banner, the desktop tray and the CLI hint within one check interval. Nothing is installed.
- [x] With `install`, the daemon stages the release, waits while an assistant turn and an attached `icaro sh` are in flight, then installs once both end. A running session re-attaches to its container, as in Phase 8's `hack/e2e` run.
- [x] A release whose signature or checksum is wrong is never staged, under every policy, and the error names the reason.
- [x] A staged binary that fails to start, or reports the wrong version, is rolled back by the watcher within 60 seconds. The old daemon comes back on the old database (SQLite snapshot restored after a migration), and the version is not offered again.
- [x] A Homebrew, deb or rpm install, and an unwritable binary, are never replaced. They show the right package manager command, or the reason.
- [x] `update.check: false` makes no request to the release source (checked with a recording HTTP fake).
- [x] The checker, the policy, the quiet-moment predicate and the watcher meet the 95% coverage gate. The handoff and rollback run end to end in `hack/e2e` against a signed local mirror, with a deliberately broken release.

*The runs are in `hack/e2e/update_accept_test.go` (`TestUpdate*`), each a real daemon against a signed release mirror (`releaseMirror` in `update_mirror_test.go`), in parallel:*

- *`TestUpdateNotifyReachesEveryClient` waits for the first automatic check (two minutes after start), then reads the release from the web UI's event stream, the desktop app's notification and tray item (`internal/desktop` against the real daemon), and the CLI hint on a pseudo-terminal. The mirror never serves the archive.*
- *`TestUpdateInstallWaitsForQuietMoment` holds the staged release behind a one-minute assistant turn of the fake agent CLI and a 30-second `icaro sh`, checks that `waiting` names both and then only the turn, and that the daemon installs once the turn ends. The session re-attaches to its container.*
- *`TestUpdateRefusesBadReleases` publishes a release signed by another key, then one whose archive does not match its checksum. The install policy, Install now and `icaro update --yes` each refuse them, and the error names the signature or the checksum.*
- *`TestUpdateRollsBackReleaseThatDoesNotStart` and `TestUpdateRollsBackReleaseWithWrongVersion` hand off to a deliberately broken release: a shell script that passes the smoke test, but whose `serve` either overwrites the database and exits (rolled back at once, the snapshot restored, the session still listed) or runs the old binary (rolled back after the watcher's 60 seconds). Afterwards the version is not offered again.*
- *`TestUpdateLeavesPackageManagerBinaries` runs the binary from a `Cellar` path: every client shows `brew upgrade --cask icaro`, Install now answers 409, and nothing is downloaded. `TestUpdateLeavesUnwritableBinaries` does the same for a read-only directory; it skips as root, who can write any directory. Deb and rpm detection is covered by `internal/update`'s unit tests, which fake the package database.*
- *`TestUpdateCheckOffMakesNoRequest` waits past the first check's time with `update.check: false` and finds no request in the mirror's record.*
