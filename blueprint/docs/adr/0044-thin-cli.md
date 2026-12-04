# ADR 0044 — A thin CLI: API-client commands apart from local commands

**Status:** Accepted

## Context

The [architecture](../01-architecture.md#3-transport-between-ui-cli-and-daemon) says the CLI is a thin client over the daemon's service layer. [ADR 0043](0043-import-boundaries-depguard.md) enforced the import boundaries that already held, and listed `internal/cli` as one that did not. The package imported about twenty domain packages, for three reasons:

1. **Types.** `internal/apiclient` returned the daemon's own types (`service.RunInfo`, `session.Session`, `store.PreviewInstance` and the rest), so the client linked the store, the session manager and the service layer to decode JSON.
2. **Commands that do not go through the API.** Some commands run without a daemon or act on this machine: the daemon itself (`serve`) and the processes it starts (`egress-proxy`, `mcp`); set-up and diagnosis (`init`, `migrate`, `token`, `setup`, `doctor`); the binary's lifecycle (`update`, `service`); `docker exec` into a session (`sh`, `claude`, `codex`, `login`, `session attach`); and offline tools (`schema`, `integration validate`, pack editing, `preview lint`, `usage`, `memory model`, `skill`).
3. **Small helpers.** Project IDs from a git root, path normalization, and a few constants.

Moving the commands in group 2 behind new endpoints would change what users can do: `icaro integration validate` and `icaro preview lint` would stop working without a daemon, and `serve` cannot be a client of itself.

## Decision

- **`internal/apiclient` owns its types.** The DTOs in `internal/apiclient/types_*.go` mirror the JSON the daemon sends. The status and kind enums are in `wire.go`. `TestWireMatchesDomain` and `TestWireEnumsMatchDomain` in `internal/api` compare each DTO's JSON shape with the domain type it mirrors: field names, `omitempty`, nesting and value kinds. They also check each constant. A change on either side that is not mirrored fails the unit run. The domain packages do not import the client, so the store stays a foundation leaf.
- **`internal/cli` holds only API-client commands.** It builds the command tree, the global flags, the daemon auto-start and the client-only (Windows) guard. Its commands reach the daemon through `apiclient`.
- **`internal/localcmd` holds the commands in group 2.** They register through `cli.Command{Parent, New, HostOnly}` values that `cmd/icaro` passes to `cli.Main`. `hack/gendocs` uses the same tree, so `docs/cli.md` and the user-facing commands are unchanged.
- **Host-only is command metadata.** A command added with `HostOnly` carries an annotation, and the client-only guard reads it. It replaces cli's hand-kept list of command names ([ADR 0039](0039-windows-client.md)), so a new local command cannot be missed.
- **`internal/project` is a new foundation leaf.** It holds the project ID, the project root, the branch and the top level of a git directory, and the hardened `git` runner. `memory` and `session` delegate to it, and the CLI uses it to name a project without linking `memory`. `paths.Resolve` normalizes paths for `preview` and the CLI.
- **`app.Serve`** runs the daemon process, the former `runDaemon` in cli. `icaro serve` in `localcmd` calls it, and so do the CLI's tests, which run a daemon in-process.
- **depguard enforces the split** ([ADR 0043](0043-import-boundaries-depguard.md)):
  - `thin-cli` allows `internal/cli`'s non-test files only the standard library, Cobra, YAML, `apiclient`, `config`, `daemon`, `paths`, `platform`, `project` and `workflow/issue`. [ADR 0047](0047-client-settings.md) later replaced `config` with `clientconfig` and dropped YAML.
  - `api-client` allows `apiclient` only `apiclient/rest` and `workflow/issue`.
  - `project` is in the foundation list.
  - Only `internal/localcmd` (and cli's tests) may import `internal/app`.

## Consequences

- The client links no domain code. A command that needs a domain package has to say why it is local, or the daemon needs an endpoint for it.
- The DTOs are a second copy of the JSON shape. The drift test keeps the two copies equal. It cannot tell whether a new daemon field ought to reach the client, so a new field needs a DTO change only when a command uses it.
- `internal/localcmd` links everything `cli` used to, so the `icaro` binary is the same size. The gain is in the boundaries: the API-client commands are testable against a daemon alone, and a review can see which commands bypass the API.
- `localcmd` started with a coverage exception, as cli did (both have since met the target). Most of its uncovered code exec'd into containers, pulled images, read a TTY, installed services or replaced the binary. It now reaches those through one faked seam (`host` in `machine.go`) and meets the 95% target ([ADR 0025](0025-coverage-target-and-exceptions.md)).
