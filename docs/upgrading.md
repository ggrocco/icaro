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

`icaro update` applies the same checks as `install.sh`, verifying the signature against the key compiled into the binary (or `update.public_key` in the config). It writes the new binary next to the current one as `icaro.new` and runs `icaro.new version` as a smoke test. Then it renames the new binary over the old one, which is atomic, and keeps the previous binary as `icaro.prev`. If a daemon is running, `icaro update` restarts it on the new binary. When the login service (`icaro service install`) is installed and active, it does so through the service manager (`systemctl --user restart icaro.service`, or `launchctl kickstart -k` on macOS), so the daemon stays supervised. Otherwise it stops the daemon with SIGTERM and starts `icaro serve --background`. Running sessions re-attach to their containers through the startup reconciliation pass ([ADR 0006](../blueprint/docs/adr/0006-session-persistence-recovery.md)). Pass `--no-restart` to restart the daemon yourself.

An update never touches the state root (`~/.icaro`): the config, the database, profile homes, and worktrees stay where they are.

Set `update.base_url` to update from a mirror rather than GitHub.

## Update notices

The daemon checks for a newer release on its own ([ADR 0060](../blueprint/docs/adr/0060-automatic-updates.md)): 2 minutes after it starts, then once a day. Each check sends only `User-Agent: icaro/<version> (<os>/<arch>)`, with no install ID or usage data. A failed check is retried at the next interval. `icaro doctor` warns when no check has succeeded for a week.

When a release is available:

- after a command that talks to the daemon, the CLI prints one line to stderr, at most once a day, only on a terminal, and never with `--json`;
- `icaro doctor` names it;
- `icaro update --check` asks the running daemon, so it gives the same answer as every client.

`icaro update --skip v1.2.3` stops the daemon offering that version; a later release is offered again. A development build is never offered a release; `icaro update --yes` still installs one on request.

If a package manager installed icaro (Homebrew, a `.deb` or `.rpm`), the notice names the command to run instead, and the daemon never replaces that binary itself.

| Setting | Default | Effect |
|---|---|---|
| `update.check` | `true` | `false` makes no request to the release source at all |
| `update.auto` | `notify` | `off` (no check), `notify` (check and show) or `install` |
| `update.channel` | `stable` | `prerelease` also offers release candidates |
| `update.check_interval` | `24h` | time between checks; at least `1h` |
| `update.window` | none | `HH:MM-HH:MM`, local time: when an automatic install may run |
| `update.max_defer` | `72h` | how long a staged install waits for a quiet moment |

With `update.auto: install`, the daemon will also install a release by itself at a quiet moment and roll it back if the new binary does not come up. That part is still being built (Phase 25); today `install` behaves like `notify`.

## Roll back

```sh
icaro update --rollback --yes
```

This restores `icaro.prev` and restarts the daemon. Only one previous binary is kept.

## Config and database migrations

- **Config.** `~/.icaro/config/icaro.yaml` has a `version` key (currently `1`). A binary refuses a config written for a newer schema version instead of half-applying it. When a release bumps the config version, its notes describe the change, and the old version keeps loading until you edit the file.
- **Database.** Schema changes are numbered migrations for SQLite and Postgres. The daemon applies pending migrations at startup. `icaro migrate` applies them by hand, and `icaro doctor` reports pending ones (`icaro doctor --fix` applies them).
- **Rolling back across a migration.** An older binary does not undo migrations a newer one applied. Before upgrading across a release whose notes list a migration, stop the daemon and back up `~/.icaro/config/icaro.db` (a plain file copy); to roll back, restore that copy along with `icaro.prev`.

## Start at login

`icaro service install` keeps the daemon running across logins and crashes. See [Start at login](README.md#start-at-login).
