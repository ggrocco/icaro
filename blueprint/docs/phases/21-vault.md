# Phase 21 — Vault

**Objective:** the operator keeps website passwords and API tokens for agents in Ícaro and grants each one to the profiles that need it. Agent sessions read them through the `vault_get` MCP tool, and every access is recorded. As decided in [ADR 0043](../adr/0043-vault.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. Phase 6 (the per-session MCP server) and the secret store's master key (Phase 1).

## Deliverables

- [ ] **Store.** Migration `00022_vault` in both dialects:
  - `vault_entries`: name, kind, URL, sealed fields, timestamps, creator.
  - `vault_grants`: entry, profile, optional project, creation time, creator.
  - `vault_audit`: append-only, indexed by time, entry and session.

  Repository methods use compare-and-set and transactions. There is no `UPDATE` or `DELETE` on `vault_audit` except retention pruning. Store tests pass on SQLite and Postgres.
- [ ] **Package `internal/vault`.**
  - Seal and open with the master key.
  - Name and field validation.
  - Grant matching: profile, and project if set.
  - Audit before value: `Get` returns nothing if the audit write fails.
  - Retention pruning.
- [ ] **MCP.** `vault_list` and `vault_get` on the per-session server of agent and step sessions, registered through a hook wired in `internal/app`. They are not on the host `/mcp` or on assistant sessions. Returned values join the redactor set.
- [ ] **API.**
  - `GET /api/v1/vault` (`read`)
  - `PUT` / `DELETE /api/v1/vault/{name}` (`admin`)
  - `PUT` / `DELETE /api/v1/vault/{name}/grants` (`admin`)
  - `GET /api/v1/vault/audit` (`read`, filters: entry, session, action, since, limit)

  No response carries a value.
- [ ] **CLI.**
  - `icaro vault set NAME [--kind] [--url] [--field k=v]…`: secret fields come from stdin or a hidden prompt.
  - `icaro vault ls`
  - `icaro vault rm NAME --yes`
  - `icaro vault grant NAME --profile P [--project DIR]` and `icaro vault revoke NAME --profile P [--project DIR]`
  - `icaro vault audit [--entry] [--session] [--action] [--since] [--limit] [--json]`

  Then run `go run ./hack/gendocs`.
- [x] **Web UI.** A Vault page with entries (no values), their grants, and a filterable audit table. Entries and grants change only through `icaro vault`, so the UI never handles a value. Refresh the README and the screenshots.
- [ ] **Docs.** `docs/vault.md` covers setup, grants, use from an agent, the audit, and the threat model.

## Acceptance criteria

- [ ] An entry granted to profile `browser` is returned by `vault_get` in a `browser` session and leaves a `get` row with the session, profile and field.
- [ ] The same call from a session of another profile, of another project when the grant is narrowed, or of a stopped session is refused and leaves a `denied` row with the reason.
- [ ] When the audit write fails, `vault_get` returns an error and no value.
- [ ] No value appears in any API response, CLI output, log line, audit row or SQL cell outside `vault_entries.fields_ct`. A value returned to an agent is shown as `***` in step and assistant logs.
- [ ] `icaro vault set` refuses a value passed in argv.
- [ ] Coverage stays at the [ADR 0025](../adr/0025-coverage-target-and-exceptions.md) targets.

## Follow-ups (not in this phase)

- A per-entry `approval: true`, reusing the assistant's approval gate.
- Token entries injected by the egress proxy (an [ADR 0028](../adr/0028-credential-injection.md) target), so the agent never sees them.
- TOTP code generation from `totp_seed` (`vault_get` returning the current code rather than the seed).

## Where it lives

- `internal/vault`; store: `internal/store`; MCP wiring: `internal/memory` (hook) and `internal/app`.
- API: `internal/api/vault.go`; CLI: `internal/cli/vault_cmd.go`; UI: `web/src/pages`.
