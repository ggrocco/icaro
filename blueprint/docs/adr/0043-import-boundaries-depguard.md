# ADR 0043 — Enforce import boundaries with depguard

**Status:** Accepted

## Context

The architecture states its layering in prose: the CLI, API, MCP server and UIs are thin clients over one service layer ([architecture](../01-architecture.md)), `internal/app` is the only place that wires components, the store is the only code that touches SQL, the Docker SDK sits behind one adapter, and integration credentials never enter a container ([ADR 0007](0007-integration-manifests.md)). The [dependency policy](../05-engineering.md#dependency-policy) lists libraries that need an ADR first. Only one of these rules was checked in CI: the desktop app's linked modules ([ADR 0027](0027-desktop-app.md)). The others held because reviewers remembered them.

[depguard](https://github.com/OpenPeeDeeP/depguard) is a golangci-lint linter that fails an import a rule does not allow, per file glob. It ships inside golangci-lint, which CI already runs at a pinned version, so it adds no module to `go.mod`.

## Decision

Enable depguard in `.golangci.yml`. Every rule holds on the code as it is today:

- **Dependency policy.** An ORM, a heavy HTTP framework, a DI container, an event bus, a specific agent's SDK, the CGO SQLite driver, `github.com/pkg/errors` and `io/ioutil` are denied everywhere.
- **One adapter per external system.** The Docker SDK client only in `internal/container/docker`; `database/sql` and the database drivers only in `internal/store` (and the chaos tests); `golang.org/x/crypto` only in `internal/crypto` and `internal/secrets`; Cobra only in `internal/cli` and `hack/gendocs`.
- **Layers.** Only `internal/cli` imports the composition root `internal/app`. No other internal package, apart from `internal/app`, imports `internal/api`, `internal/apiclient`, `internal/cli`, `cmd/` or `hack/` (tests may use `apiclient`). `internal/apiclient/rest` imports only the standard library and `workflow/issue`. The desktop app, in an allow-list, imports only the standard library, `apiclient/rest`, `config`, `daemon` and `paths` ([ADR 0046](0046-desktop-on-the-api-client.md) replaced `apiclient/rest` with `apiclient` and extended the rule to the app's tests; [ADR 0047](0047-client-settings.md) replaced `config` with `clientconfig`).
- **Foundation packages** import no other icaro package: `store`, `expr`, `logs`, `paths`, `platform`, `crypto`, `serial`, `mcp`, `autostart`, `workflow/issue`, `workflow/events`, `assist/stream` and the three `container` adapters (`docker`, `sandbox`, `egressproxy`). [ADR 0057](0057-egress-address-guard.md) adds `netguard`, and moves `egressproxy` to its own strict rule (`egress-proxy`): the standard library and `netguard` only.
- **Purity.** The workflow spec package (`internal/workflow/*.go`, not its subpackages) does not import the engine, sessions, containers, the store or the service. `internal/integration` does not import containers, sessions, agent homes or the engine.

## Consequences

- A change that crosses a boundary fails `make lint` with the rule's name and a message that points to where the code belongs. A deliberate change to the design updates this ADR and the rule in the same pull request.
- depguard checks direct imports, one package at a time. It does not see transitive dependencies (the CI module check on `internal/desktop` stays for that), and it cannot tell symbols apart, so "no mutex in domain code" stays a review rule.
- A deny key is a package-path prefix, and depguard checks only the nearest sorted key. Within one rule, no key may be a prefix of another, or a match can be missed. The configuration's header comment says so.
- Two boundaries in the prose were not enforced at first, because the code did not meet them. `internal/cli` met its boundary in [ADR 0044](0044-thin-cli.md), which adds the `thin-cli` and `api-client` rules. `internal/api` met its boundary in [ADR 0045](0045-api-over-service-layer.md), which adds the `api-transport` rule.
