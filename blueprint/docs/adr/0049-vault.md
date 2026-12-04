# ADR 0049 — A vault for agent passwords and tokens, with an audit trail

**Status:** Accepted. Built in [Phase 21](../phases/21-vault.md).

## Context

Agents that work in a browser ([ADR 0050](0050-session-desktop.md)) have to log in to websites and call APIs with their own tokens. Today the operator has three choices, and none of them is good:

- **Paste the credential into the prompt.** It ends up in transcripts, logs and memory.
- **Put it in the profile home.** It is then readable by every session of the profile, forever, and nothing records its use.
- **Store it as a workflow secret.** By design it can't reach an agent: the MCP surface never returns a secret value, prompts cannot read `secrets`, and integration credentials never enter a container ([03-security](../03-security.md#mandatory-policies)).

Credential injection ([ADR 0028](0028-credential-injection.md)) keeps API keys out of the container, but only for requests the proxy can rewrite. A password typed into a login form has to reach the browser in the clear.

The operator needs a place to keep these credentials in Ícaro, a way to give each one to the agents that need it, and a record of every access.

## Decision

**A vault in the daemon, separate from the secret store.** Vault entries are a new kind of record, not workflow secrets. A secret's name can never become a vault entry's name or the other way round, so no workflow can read a vault entry and no agent can read a workflow secret.

- **Entries.** Each entry has a name, a kind (`login`, `token` or `note`), an optional URL, and a set of named fields (`username`, `password`, `token`, `totp_seed`, `notes`, …). The fields are sealed together with the master key (NaCl secretbox, `internal/crypto`), in the `vault_entries` table. Entry names follow the secret-name pattern.
- **Grants, default deny.** An entry is readable only by sessions of a profile it has been granted to (`vault_grants`), optionally narrowed to one project (a repository root). An entry with no grant is readable by no session. Grants are managed by `admin` callers only.
- **Delivery: one value-returning tool.** The per-session MCP server of agent and step sessions gains two tools:
  - `vault_list` returns the names, kinds, URLs and field names granted to this session, with no values.
  - `vault_get {name, field}` returns one field's value.

  The caller is the session fixed by the socket (or by the relay token on a microVM profile, [ADR 0048](0048-microvm-runtime.md)), never an argument. This is a deliberate exception to "no MCP tool returns a secret value": it applies to vault entries only, on session servers only. The host `/mcp` endpoint and assistant sessions do not get the tools, and neither the API nor the CLI returns a value.
- **Every access is audited, and the audit comes first.** `vault_audit` gets one append-only row per access:
  - reads: `list`, `get`, and `denied` with the reason;
  - admin writes: `set`, `delete`, `grant` and `revoke`.

  Each row records the time, the principal (session, token name or local user), the session, profile and project, the entry, the field and the outcome. It never records a value. `vault_get` writes its row before it returns the value, and returns nothing if the write fails (fail closed). The repository code has no `UPDATE` or `DELETE` on the table; retention is explicit (`vault.audit_retention`, default: keep forever).
- **Redaction.** A value returned by `vault_get` is added to the daemon's redactor set, like secret values, so step logs, assistant logs and captured outputs show `***` in its place.
- **Surfaces.**
  - CLI: `icaro vault set|ls|rm|grant|revoke|audit`. `set` reads values from stdin or a hidden prompt, never from argv; `rm` needs `--yes`.
  - API: metadata and audit need `read`; writes and grants need `admin`.
  - UI: a Vault page with entries (no values), grants and the audit log.

**Not chosen:**

- **An external HashiCorp Vault or OpenBao.** It adds a service to run and a dependency, and Ícaro would still have to sit in front of it to bind access to sessions and to audit.
- **Reusing the secret store with a flag.** It would blur the line ADR 0007 and ADR 0028 draw between values a workflow may template and values that must stay put, and a single bug in a filter would expose the other kind.
- **Proxy injection only.** It suits API tokens, not passwords typed into forms. It remains a follow-up for token entries (an ADR 0028 target that reads the vault).
- **A human approval on every read.** It is too slow for agents working through a login flow. It remains a follow-up as a per-entry `approval: true`, reusing the assistant's approval gate.

## Consequences

- An agent that reads a password holds it in its context and can leak it through any host its egress allowlist allows, or by writing it to the workspace. The audit log tells the operator who read what and when; it does not prevent misuse. Grants should be narrow, and the profile's allowlist tight.
- The vault is only as safe as the master key ([03-security](../03-security.md#mandatory-policies): keychain or Secret Service first, an encrypted file only after an explicit password).
- `vault_audit` grows by one row per access. Rows are small and indexed by time, entry and session.
