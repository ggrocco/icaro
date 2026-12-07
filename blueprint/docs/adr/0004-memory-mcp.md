# ADR 0004 — Shared memory is exposed over MCP

**Status:** Accepted. Amended: writes are checked for secrets, and a superseded memory is hidden from queries ([amendment](#amendment-secrets-and-supersession)).

## Context

Shared memory is potentially the most valuable pillar, but the original plan left the central question unanswered: **how does a real agent CLI read and write memory during a session?** Without an interface the agents already speak, memory is a database nobody writes to. Claude Code, Codex, and Copilot CLI all support the Model Context Protocol (MCP).

## Decision

The memory engine is exposed to agents as an **MCP server** hosted by the daemon.

- Each session injects an MCP server endpoint (over the session's Unix socket) into the agent's configuration during setup.
- Tools exposed: write a memory (decision/task/finding/handoff), query memory (FTS + filters), and read provenance. Every result carries source, timestamp, and scope.
- Scope is enforced server-side from the session's identity (`project_id`, branch/worktree, agent, origin) — the agent cannot read another project's memory by asking.
- Deterministic ingest (files, symbols, imports, commits, ADRs) populates memory without agent involvement; the MCP surface is for human/agent memory and retrieval.

## Consequences

- "How does the agent interact with memory?" is answered by a standard the target CLIs already implement — minimal per-agent integration, immediate value, a differentiator.
- The same MCP surface can later expose session/preview/workflow controls to agents.
- Non-MCP agents fall back to a documented HTTP/CLI interface; MCP is the primary path, not the only one.
- Hybrid retrieval stays as planned: FTS first, vectors only after a local benchmark justifies them.

## Amendment: secrets and supersession

Memory is served to every session of a project, and those sessions reach different things: an interactive session, an agent step and a host CLI each have their own egress. Two gaps made memory a channel it should not be. A write stored whatever it was sent, so a token an agent read in a log or a `.env` value reached every other session. And `supersedes` only recorded an edge, so a replaced decision or handoff ranked like a current one.

- **Writes are checked for secrets.** A write (`memory_write`, `POST /api/v1/memory`, `icaro memory write`) is refused when its title, body, source, link or metadata contains:
  - the value of a secret in the secret store or of a vault entry ([ADR 0049](0049-vault.md)): the values the log redactor uses, 6 characters or more;
  - a well-known token format (the log redactor's patterns);
  - a credential assigned to a secret-named key (ingest's rules: `GH_TOKEN=…`, `password: …`).

  The error names the field, the body line or metadata key, and the kind of secret, never the value. A reference or placeholder (`$GH_TOKEN`, `${{ secrets.X }}`, `<key>`, `***`) or prose after a secret-named key is not refused. A write is also refused when it cannot be checked because the secret store cannot be read. `Put` (the distiller, [ADR 0036](0036-local-memory-distiller.md)) and import are batch paths, so they redact with the same rules instead of refusing: one item does not drop a whole run.
- **Ingest strips the known secret values too.** It already skipped files that may hold secrets and redacted token formats and secret-named values in the rest. It now also removes the stored secret and vault values from every file it reads and every commit message, before it hashes, parses or stores anything. A value's newlines are kept, so symbol lines do not move.
  - The content hash is taken after stripping. A file that holds no known value keeps its hash, so this needed no re-index of unchanged repositories.
  - When a secret that a file holds is added to or removed from the store, that file's hash changes and the next ingest re-indexes it, and only it. Commits work the same way: one that holds a known value is keyed by what is stored of it.
  - Redaction follows the secret store: a value removed from it is indexed again on the next ingest.
  - Like a write, an ingest that cannot read the secret store fails and stores nothing.
- **A superseded memory is hidden.** A write with `supersedes: <id>` records a `supersedes` edge.
  - While the superseding memory is live, queries leave the earlier one out: `memory_query`, `GET /api/v1/memory` and the pending-handoff list.
  - `include_superseded` (`--include-superseded`) returns it, marked with `superseded_by`.
  - Provenance lists `superseded_by` from incoming edges: the live successors, oldest first.
  - When every successor is removed or has expired, the earlier memory is listed again. An expired successor stops hiding it at once, without waiting for the purge.
  - Listings by origin (a person managing what a distill run wrote) keep superseded memories.
  - Search statistics still count superseded memories, so scores do not depend on the flag.

Consequences:

- An agent cannot pass on a stored secret or a well-known token through memory, and ingest does not index one from the repository. A secret in an unknown format under an innocuous name is not caught.
- Hiding costs one seek per candidate row on a covering index of `memory_edges` (`memory_edges_to_kind`), within the [ADR 0020](0020-portable-memory-search.md) budget. A memory that has a successor costs one more primary-key lookup.
- This does not address trust between writers. Agent steps, interactive sessions and humans write with the same weight, and memory can still carry instructions from one agent to the next. Trust tiers need their own ADR ([residual risks](../02-decisions-risks.md#residual-risks)).
