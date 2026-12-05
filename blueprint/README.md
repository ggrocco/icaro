# Ícaro — Product & Engineering Blueprint

Ícaro is a local-first platform for running **many coding agents in parallel** — each on its own git worktree, isolated in a container, exposed at a predictable preview URL, and sharing project memory. Workflow automation orchestrates those agents.

## Primary wedge

The four capabilities (container isolation, previews, shared memory, workflow automation) are **not** four parallel products. They unify around one primitive — the **session** ([ADR 0002](docs/adr/0002-session-spine.md)):

> create a **worktree** → spin an isolated **container** running the agent → expose a **live preview** at a predictable URL → record decisions/handoffs to **shared memory** → optionally orchestrate with a **workflow**.

The MVP is the parallel-isolated-agents experience built on this spine. Anything that does not make a session more useful is deferred.

## Personas

- An individual developer who switches between Claude Code/Codex/Pi and needs a reproducible environment.
- A tech lead who automates review, migration, and testing through local workflows/webhooks.
- A developer who uses git worktrees and wants stable local previews.

## Jobs to be done

1. "When I start a project on another machine, I want a reproducible agent environment without polluting my host."
2. "When a branch/worktree appears, I want to see the application at a predictable URL without configuring a proxy manually."
3. "When several agents work on the same project, I want to preserve decisions and context from a verifiable source."
4. "When a repetitive routine occurs, I want an observable, cancelable, and auditable workflow."

## Success metrics

- Initial setup < 10 min on a machine with Docker ready.
- Starting an isolated CLI < 3 s once the image is available.
- A simple workflow with streaming logs and correct status.
- A preview detected and routed in < 10 s after a valid compose.
- Zero duplicate processes and zero orphan previews in the test scenarios.

## Principles

Each principle is a one-line summary; the linked doc is canonical.

- **One binary, one daemon.** CLI, HTTP server, and the desktop app are clients of the same per-user daemon ([ADR 0001](docs/adr/0001-single-daemon.md)); on Linux the same app ships as a tarball ([ADR 0027](docs/adr/0027-desktop-app.md)), and the CLI + daemon stay the supported baseline.
- **Local-first state** in `~/.icaro/` (paths configurable), stored in SQLite behind a `database/sql` store ([architecture §4](docs/01-architecture.md#4-persistence)).
- **Secure by default.** Non-privileged containers, no Docker socket, an explicit mount allowlist, and a mandatory egress allowlist ([security](docs/03-security.md)).
- **Credentials live in a managed, per-profile home** that is seeded once and confined by the egress allowlist. The host's real `~/.claude` is never mounted ([ADR 0005](docs/adr/0005-persistent-home-egress.md)).
- **Memory speaks MCP**, so any MCP-capable agent CLI uses it without bespoke integration ([ADR 0004](docs/adr/0004-memory-mcp.md)).
- **Integrations are data.** Triggers and external-API actions are YAML manifests in git-backed packs, so adding one does not need a release ([ADR 0007](docs/adr/0007-integration-manifests.md)).
- **Compose, don't reimplement.** The agent CLI is the intelligence; Ícaro provides launch, confinement, and plumbing.
- **Agents are first-class users.** They author and run workflows through MCP tools validated against the published schema ([architecture §10](docs/01-architecture.md#10-agent-interface)).
- **Channels, not mutexes.** Each goroutine owns its state and communicates over channels; no mutex in domain code ([engineering](docs/05-engineering.md)).

## Documents

| Doc | Holds |
|---|---|
| [01 Architecture](docs/01-architecture.md) | The current design: processes, modules, persistence, container, workflow, previews, memory, integrations |
| [02 Decisions & risks](docs/02-decisions-risks.md) | Decision index, MVP cuts, open items, feasibility gate, residual risks |
| [03 Security & operations](docs/03-security.md) | Threat model, mandatory policies, `icaro doctor` checks |
| [04 Roadmap](docs/04-roadmap.md) | Critical path, phase dependencies, rules every phase follows; per-phase packets in [`docs/phases/`](docs/phases/) |
| [05 Engineering standards](docs/05-engineering.md) | Test strategy and dependency policy |
| [Workflow contract](docs/schemas/workflow.schema.json) | JSON Schema for workflow files |
| ADRs | [0001 One daemon per user](docs/adr/0001-single-daemon.md) · [0002 The session is the core primitive](docs/adr/0002-session-spine.md) · [0003 Credentials are brokered, not mounted](docs/adr/0003-credential-broker.md) · [0004 Shared memory is exposed over MCP](docs/adr/0004-memory-mcp.md) · [0005 Credentials: persistent home + mandatory egress](docs/adr/0005-persistent-home-egress.md) · [0006 Session persistence & recovery](docs/adr/0006-session-persistence-recovery.md) · [0007 Integrations are declarative manifests in git-backed packs](docs/adr/0007-integration-manifests.md) · [0008 The blueprint supersedes the workflow-engine design](docs/adr/0008-blueprint-supersedes-engine-design.md) · [0009 One expression language for workflows and manifests](docs/adr/0009-expression-language.md) · [0010 A workflow run is backed by one run session](docs/adr/0010-run-sessions.md) · [0011 Mount policy: credential directories are never mounted](docs/adr/0011-mount-policy.md) · [0012 Egress proxy topology and profile home layers](docs/adr/0012-egress-proxy-and-home-layers.md) · [0013 Workflow execution semantics](docs/adr/0013-workflow-execution-semantics.md) · 0014 was never assigned (the number is skipped, not reserved) · [0015 Integration manifest schema v1 and the webhook pipeline](docs/adr/0015-manifest-schema-webhook-pipeline.md) · [0016 Pack loading and action-execution rules](docs/adr/0016-pack-loading-action-execution.md) · [0017 The preview proxy uses Traefik's file provider, not the Docker socket](docs/adr/0017-preview-proxy-file-provider.md) · [0018 Preview hostnames default to `*.localhost`; lint overrides are per finding](docs/adr/0018-preview-naming-and-lint-overrides.md) · [0019 Memory MCP reaches agents over a per-session socket and a stdio bridge](docs/adr/0019-memory-mcp-transport.md) · [0020 Memory search is BM25 over a portable inverted index](docs/adr/0020-portable-memory-search.md) · [0021 Signed releases, staged updates, rollback](docs/adr/0021-release-signing-and-updates.md) · [0022 Usage comes from local agent logs, with source and confidence](docs/adr/0022-usage-from-local-logs.md) · [0023 The browser reaches the UI over an opt-in loopback listener](docs/adr/0023-browser-access.md) · [0024 Hardening: performance budget, profiling, dependency gate](docs/adr/0024-hardening-budget.md) · [0025 Coverage target and its exceptions](docs/adr/0025-coverage-target-and-exceptions.md) · [0026 Preview port discovery on real compose projects (spike S6)](docs/adr/0026-preview-port-discovery.md) · [0027 The desktop app: a Wails v3 tray over the daemon](docs/adr/0027-desktop-app.md) · [0028 Credential injection: provider API keys stay on the host](docs/adr/0028-credential-injection.md) · [0029 gVisor as the stronger boundary for untrusted profiles](docs/adr/0029-gvisor-runtime.md) · [0030 Approval and wait steps](docs/adr/0030-approval-wait-steps.md) · [0031 A concurrency cap on agent sessions, derived from RAM](docs/adr/0031-session-concurrency-cap.md) · [0032 Steps that wait for an integration event](docs/adr/0032-await-event-steps.md) · [0033 A workflow library of scripts and step presets](docs/adr/0033-workflow-library.md) (proposed) · [0034 Remote hosts, and an opt-in sign-in-free loopback UI](docs/adr/0034-remote-hosts-and-trusted-loopback.md) · [0035 A workflow assistant chat that drives the user's own agent CLI](docs/adr/0035-workflow-assistant-chat.md) · [0036 A small local model distills assistant chats into memory](docs/adr/0036-local-memory-distiller.md) · [0037 Agent steps: an agent CLI as a first-class workflow step](docs/adr/0037-agent-steps.md) · [0038 Sub-workflow steps: `call` runs another workflow and waits for it](docs/adr/0038-call-workflow-steps.md) · [0039 Windows gets a client, not a daemon](docs/adr/0039-windows-client.md) · [0040 Multi-runner scale-out: runners pull workflow runs from a shared Postgres](docs/adr/0040-multi-runner-scale-out.md) (proposed) · [0041 GitHub App mode: one install for triggers, actions and step access](docs/adr/0041-github-app-mode.md) (proposed) · [0042 Use one canonical address for the landing page](docs/adr/0042-landing-page-discovery.md) · [0043 Enforce import boundaries with depguard](docs/adr/0043-import-boundaries-depguard.md) · [0044 A thin CLI: API-client commands apart from local commands](docs/adr/0044-thin-cli.md) · [0045 The HTTP API reaches only the service layer](docs/adr/0045-api-over-service-layer.md) · [0046 The desktop app uses the API client](docs/adr/0046-desktop-on-the-api-client.md) · [0047 Client settings apart from the daemon's](docs/adr/0047-client-settings.md) · [0048 Kata Containers as an opt-in microVM runtime](docs/adr/0048-microvm-runtime.md) · [0049 A vault for agent passwords and tokens, with an audit trail](docs/adr/0049-vault.md) · [0050 A browser desktop as a session facet](docs/adr/0050-session-desktop.md) · [0051 Bots: persistent agent identities with their own home, workspace and memory](docs/adr/0051-bots.md) (proposed) · [0052 Bot inbox: durable deliveries, origins, delegation and workflow triggers](docs/adr/0052-bot-inbox-and-delegation.md) (proposed) · [0053 Computers: an isolated desktop and browser for each bot](docs/adr/0053-computers.md) (proposed) · [0054 Browser tools: agents drive their computer's browser through the daemon](docs/adr/0054-browser-tools.md) (proposed) · [0055 Vault sign-in: logins entered into web pages without the agent ever seeing them](docs/adr/0055-vault-sign-in.md) (proposed) · [0056 Computer takeover: watching and driving a bot's computer, with control enforced by the daemon](docs/adr/0056-computer-takeover.md) (proposed) · [0057 The egress proxy checks the addresses an allowed host resolves to](docs/adr/0057-egress-address-guard.md) |

How the docs divide the work: an **ADR** records why a decision was made, the **architecture** describes the current design, **security** holds the policies, and **phases** hold deliverables and acceptance tests. Each fact lives in one of them, and the others link to it.
