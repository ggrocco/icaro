# ADR 0047 — Client settings apart from the daemon's

**Status:** Accepted

## Context

`internal/config` held every setting in one `Config`: the daemon's (database, Docker, limits, profiles, workflows, previews, memory, the assistant, webhooks, usage, updates, its listeners) and the four keys a client reads:
- `version`;
- `home`;
- `daemon.url`;
- `daemon.token`.

The daemon never reads `daemon.url` or `daemon.token`.

Every client loaded and validated the whole of it: the CLI's API-client commands ([ADR 0044](0044-thin-cli.md)), the desktop app ([ADR 0046](0046-desktop-on-the-api-client.md)) and the MCP bridge. That had two effects:
- A daemon setting the daemon would refuse stopped every client before it reached the daemon, a remote one included. For example, a non-loopback `daemon.ui_listen`, or a profile without an egress list on a laptop that only talks to a server.
- The clients' allow-lists had to admit the daemon's configuration package. `thin-cli` and `desktop-app` both listed `config`, so nothing stopped a client from reading, say, the egress lists.

## Decision

- **`internal/clientconfig` holds the client's settings.**
  - `Settings` has `Version`, `Home` and `Daemon{URL, Token}`.
  - `Open(path, home)` applies the global `--config` and `--home` flags.
  - `Validate` checks the schema version, the home, and that `daemon.url` has a token. That last check was repeated in the CLI, the desktop app and the MCP bridge.
- **It also owns the layering** that both settings use: defaults, then the YAML file, then `ICARO_*` variables, decoded together so every layer is typed by its field. `Decode(path, defaults, out)` ignores keys `out` does not have, so the two sets read one file. The config path resolution, `CheckVersion` and `CurrentVersion` move with it.
- **`internal/config` holds the daemon's settings.**
  - `Load` is `clientconfig.Decode` with the daemon's defaults.
  - `DaemonConfig` drops `URL` and `Token`.
  - `Validate` still checks the version and home, and everything else the daemon needs.
- **Clients load only `clientconfig`.**
  - `cli.Options.ClientConfig()` replaces `LoadConfig()`.
  - The desktop app's `Open` and the `mcp` bridge use the same settings.
  - The local commands load the daemon's settings through `localcmd`'s own `loadConfig`.
- **`icaro config show` moves to `internal/localcmd`.** It prints the daemon's settings and puts the client's `daemon.url` and redacted `daemon.token` back into the `daemon` block, so its output keeps every key.
- **A daemon that refuses its settings says why.** `daemon.StartProgram` now quotes the last lines this start wrote to the daemon log, so the client that started it shows the reason, not only the log's path. Only the daemon checks its settings, and its error is the one the client used to print.
- **depguard enforces it:**
  - `thin-cli` and `desktop-app` allow `clientconfig` instead of `config`. `thin-cli` drops YAML, which only `config show` used.
  - A new `client-config` rule keeps `clientconfig` to the standard library, YAML and `paths`.
  - `no-upward-imports` anchors its `internal/cli` entry (`cli$`), so the prefix does not also deny `clientconfig`.

## Consequences

- A client reaches a daemon whatever the daemon's settings say. When it starts a local daemon that refuses them, the start fails with the daemon's own message. `icaro workflow list` against a running daemon keeps working while a daemon setting waits for the next restart.
- The clients link only the code that finds the daemon. A client that needs a daemon setting has to get it from the API.
- The configuration file is unchanged: one file, the same keys, the same environment variables, the same `version`.
