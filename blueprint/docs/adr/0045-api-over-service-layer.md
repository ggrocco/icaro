# ADR 0045 — The HTTP API reaches only the service layer

**Status:** Accepted

## Context

The [architecture](../01-architecture.md#3-transport-between-ui-cli-and-daemon) puts the request path as `internal/api` → `internal/service` → domain packages. Only workflows and runs followed it. The other areas registered handlers directly on domain objects: sessions, profiles, secrets, previews, memory, remote hosts, chats, integrations and usage. `internal/api` imported 15 domain packages. The handlers held rules that belong below the transport:
- profile login preparation;
- path and project validation;
- import and ingest scoping;
- the anonymous approver;
- webhook token views.

Each area also had its own error mapping, which turned domain errors into HTTP statuses. [ADR 0043](0043-import-boundaries-depguard.md) left `internal/api` unconstrained for this reason.

`internal/service` cannot simply absorb the areas. `assist`, `authoring` and `hosts` import it, so it cannot import them back.

## Decision

- **The service layer is `internal/service` plus one package per area**, each under `internal/service/`:
  - `sessionsvc`: sessions, projects, profiles, login.
  - `secretsvc`: secrets.
  - `previewsvc`: previews.
  - `memorysvc`: memory over REST.
  - `hostsvc`: remote hosts.
  - `chatsvc`: assistant chats.
  - `integrationsvc`: integrations, credentials, deliveries, webhook tokens, schedules.
  - `usagesvc`: usage.

  The root package stays the workflow and run service. Area packages may import it; it never imports them.
- **An area package:**
  - names the types its routes serve as aliases of the domain types, so the JSON is unchanged;
  - declares the narrow interface it needs from the domain object (a port), which the domain manager already satisfies, so wiring in `internal/app` is `xsvc.New(manager)`;
  - holds the request rules the handlers had;
  - maps the domain's errors to the service vocabulary: `ErrNotFound`, `BadRequest`, `Conflict`, `Unavailable`, `Upstream`.
- **`internal/api` is transport only.** It decodes requests, calls a service, and maps service errors to statuses. It also streams SSE and handles authentication. Its own vocabulary comes from `internal/service`'s `contract.go`: token scopes, the token type, workflow statuses, validation issues and run events.
- **depguard enforces it.** The `api-transport` rule is a strict allow-list for `internal/api`'s non-test files:
  - the standard library;
  - `internal/service` and its area packages;
  - `internal/mcp`, the MCP transport the API mounts at `/mcp`;
  - `internal/wsock`, the WebSocket transport of the session desktop viewer ([ADR 0050](0050-session-desktop.md)), which imports only the standard library;
  - `icaro/web`, the embedded UI files.

## Consequences

- A rule that applies to a request is now in a package that can be tested without HTTP, and each area's error mapping is in one place, next to the domain it maps. Every area package meets the 95% coverage target on its own.
- Area tests use a fake of the area's port where the real object needs Docker. That fake stands in for the domain, not an external edge. It is deliberate: what the area adds is translation and validation, and the API tests keep running the real managers end to end.
- The aliases mean that a change to a domain type still changes the API's JSON. `TestWireMatchesDomain` ([ADR 0044](0044-thin-cli.md)) still catches it on the client side.
- Webhook verification stays in `internal/integration`, which owns the manifests. `integrationsvc` passes the request through, so the service layer exposes two `http.HandlerFunc`-shaped methods.
