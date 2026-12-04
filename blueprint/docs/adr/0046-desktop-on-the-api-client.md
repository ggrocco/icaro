# ADR 0046 — The desktop app uses the API client

**Status:** Accepted

## Context

[ADR 0027](0027-desktop-app.md) has the desktop app reach the daemon over its HTTP API only, with no daemon packages linked. When it was written, `internal/apiclient`'s typed calls returned the daemon's own types, so `internal/desktop` used the bare transport (`apiclient/rest`). It decoded the fields it reads into its own structs and kept its own copies of the run and workflow statuses.

To check those copies against the daemon, its tests built the fake API's replies from the daemon's types: `service.RunInfo`, `service.WorkflowInfo`, `usage.Report` and the `store` constants. That kept the app itself clean, but the test binary linked most of the daemon, including the session manager, the workflow engine, the Docker adapter and the store. The depguard rule and the CI module check both skipped tests.

[ADR 0044](0044-thin-cli.md) then gave `apiclient` its own DTOs, kept equal to the daemon's JSON by `TestWireMatchesDomain`. The original reason for the hand-written structs is gone.

## Decision

- **`internal/desktop` is a client like the CLI.** `Daemon.Client` is an `*apiclient.Client`. The tray polls with `ListRuns`, `ListPreviews`, `ListWorkflows` and `Usage`, and acts with `CancelRun`, `Run` and `UILink`. The app's own response structs and status constants are gone.
- **`apiclient` gains what the app needs:**
  - the workflow and preview status enums, which `TestWireEnumsMatchDomain` checks against the store;
  - `UILink`, the sign-in link reply, which `icaro ui` now uses too.
- **The tests fake the API with the client's types.** The drift test in `internal/api` already proves those types match the daemon's JSON, so the desktop tests no longer need the daemon to prove it.
- **Enforcement covers the tests:**
  - The depguard rule `desktop-app` applies to every file in `internal/desktop`. Its allow-list is the standard library, `apiclient`, and three client packages: `config` and `daemon`, which find or start the daemon the way the CLI does, and `paths`. It also allows `serial`, the channel-based queue the tests use instead of a mutex.
  - The CI step that lists the modules `internal/desktop` links now includes its test dependencies (`go list -deps -test`).
  - `no-upward-imports` now lists `internal/desktop` with the clients.

## Consequences

- The app and its tests link only the client packages and the YAML parser. A test that reaches for a domain type fails lint.
- The tray and the CLI decode the same DTOs, so there is one copy of the JSON shape on the client side instead of two.
- The app still links the daemon's configuration loader (`config`) and the client half of `daemon` (ping, socket client, start). Both are leaves over `paths` and `platform`. The CLI shares them, so the app and the CLI resolve the same daemon. [ADR 0047](0047-client-settings.md) then split the client's settings from the daemon's, so the app links `clientconfig` instead of `config`.
