# Target architecture

## 0. The session spine

The **session** is the core primitive ([ADR 0002](adr/0002-session-spine.md)). Container, preview, and memory are facets of a session; the workflow engine orchestrates sessions.

```text
session (internal/session)
  ├── worktree   git worktree create / track / clean up (only owner of worktrees)
  ├── container  isolated agent runtime, per-profile home (§5)
  ├── preview    live URL for this worktree's app (§7)
  └── memory     scoped read/write over MCP (§8)
```

## 1. Processes & ownership

```text
CLI / Wails UI / HTTP API
          │
          ▼
    Daemon local (icaro serve)
          │
          ▼
   Session Manager  ── owns worktree + the facets below, per unit of agent work
          │
 ┌────────┼───────────────────────────────────────────────┐
 │        │                  │             │              │
 │ Container Manager    Workflow Engine  Preview Manager  Memory Engine
 │  (+ profile homes)   (orchestrates       │             (+ MCP server)
 │        │              sessions)          │              │
 │ Docker API/CLI       Scheduler         Docker+Traefik  SQLite
 └────────────────────────────────────────────────────────┘
```

### Single-process rule

One daemon per user ([ADR 0001](adr/0001-single-daemon.md)):

- Exclusive lock with `flock`/`syscall.Flock` on the file `~/.icaro/run/icaro.lock`.
- PID and socket in `~/.icaro/run/`; the PID is informational, the lock is the source of truth.
- The CLI tries to talk to the socket first. If it does not exist and the command requires the daemon, it starts `icaro serve --background`.
- Wails starts or attaches to the daemon. The Wails backend does not implement a second engine.
- `icaro doctor` detects and repairs orphaned state; the full check list is in [03-security](03-security.md#icaro-doctor).

## 2. Go module structure

```text
cmd/icaro/                    # self-built Cobra-like parsing or urfave/cli (TBD); no business logic
internal/app/                 # composition, lifecycle, dependency graph; Serve runs the daemon process
internal/cli/                 # API-client commands over internal/apiclient and its DTOs (ADR 0044)
internal/localcmd/            # commands that run offline or act on this machine: serve, setup, doctor, exec into sessions (ADR 0044)
internal/apiclient/           # the daemon's HTTP client and its own wire types
internal/clientconfig/        # client settings (home, daemon.url/token) and the config file/env layering (ADR 0047)
internal/config/              # the daemon's settings, read from the same file (ADR 0047)
internal/api/                 # HTTP transport over the service layer only (ADR 0045)
internal/service/             # service layer: workflows and runs; area packages *svc/ for sessions, previews, memory, chats, integrations, hosts, secrets, usage, vault, session desktops
internal/project/             # project identity from a git root (leaf)
internal/daemon/              # HTTP/Unix socket, shutdown and ownership
internal/session/             # CORE PRIMITIVE: worktree+container+preview+memory lifecycle, sessions table, startup reconciliation (ADR 0002, 0006)
internal/container/           # image, mount policy, exec, lifecycle
internal/creds/               # per-profile persistent home: golden seed + per-session overlay (ADR 0005)
internal/workflow/            # schema, DAG planner, executor, scheduler, logs (orchestrates sessions)
internal/preview/             # watcher, compose, Traefik labels, cleanup
internal/memory/              # indexing, retrieval, handoff, per-project ACL, MCP server (ADR 0004)
internal/store/               # migrations + repositories
internal/integration/         # manifest packs, webhook router, HTTP action executor (ADR 0007)
internal/assist/              # workflow assistant chats: headless agent CLI turns, stream parsing, draft/approval tools (ADR 0035)
internal/platform/            # small macOS/Linux abstractions
internal/doctor/              # checks and remediations
internal/desktop/             # desktop app logic: attach/start, tray menu, notifications (ADR 0027)
desktop/                      # the Wails shell, its own Go module (cgo); builds Icaro.app
web/                          # React/Vite, Wails bindings, UI served by the daemon
schemas/                      # versioned JSON Schema
```

## 3. Transport between UI, CLI and daemon

- **Daemon API:** HTTP over a Unix socket on macOS/Linux by default; TCP only with an explicit `--listen`, a mandatory token, and loopback as the default (a non-loopback address also needs `--allow-remote`; TLS comes from a reverse proxy in front of a loopback listener).
- **Wails UI:** minimal bindings for lifecycle and window opening; operational data uses the same HTTP contract as the CLI to avoid forking.
- **Events:** SSE for logs/status; one stream per run. Do not use WebSocket before proving it is needed.
- **One service layer.** The CLI, HTTP API, MCP server (§10), and UIs are thin clients over the same daemon service layer; business rules live only there.
- **Local auth:** single user. `0700` permissions on directories and a `0600` socket protect local access. TCP requires an API token, stored hashed and scoped `read`, `write`, or `admin`. The browser UI logs in by pasting a token, which creates an `HttpOnly`, `SameSite=Strict` cookie session; cookie-authenticated mutations also need a custom request header (CSRF). How the browser reaches a daemon that listens only on a Unix socket by default is [open item O5](02-decisions-risks.md#open-items). With the opt-in `daemon.ui_trust_loopback`, the loopback UI listener needs no sign-in, behind Host, Origin and CSRF checks; the daemon can also sign in to remote daemons and list their workflows next to its own ([ADR 0034](adr/0034-remote-hosts-and-trusted-loopback.md)). Multi-user accounts/OIDC come later, behind the same session table.

## 4. Persistence

Database: `~/.icaro/config/icaro.db` — a single local SQLite file (`modernc.org/sqlite`, pure Go) accessed through a `database/sql` store interface. Backups are a copy/snapshot of that file. Postgres is the supported alternative when one is configured. To keep the swap honest, the store uses portable SQL only (no dialect-only features; JSON stored as text), keeps migrations per dialect, and CI runs the store tests against both.

Tables (the migrations in `internal/store/migrations/{sqlite,postgres}` are the source of truth): `projects`, `sessions`, `session_repos`, `images`, `repositories`, `workflows`, `workflow_versions`, `runs`, `step_runs`, `step_approvals`, `step_awaits`, `log_chunks`, `connections`, `secrets`, `api_tokens`, `ui_sessions`, `webhook_deliveries`, `delivery_events`, `webhook_tokens`, `cron_state`, `runner_meta`, `preview_instances`, `preview_allowances`, `memories`, `memory_terms`, `memory_edges`, `usage_snapshots`, `chats`, `chat_messages`, `chat_drafts`, `chat_approvals`, `bots`, `bot_threads`, `bot_messages`, `bot_deliveries`, and `goose_db_version` (the migration history; it keeps the format of the goose library earlier releases used). There is no `settings` table: settings live in the YAML config file.

- The store is a `database/sql` repository, not a goroutine with a command channel. On SQLite (WAL, `busy_timeout`, foreign keys enabled) the pool is limited to one connection, so SQLite's single writer is serialized by `database/sql`; on Postgres it is a pool of up to 10 connections. Writes that can race are therefore made safe in SQL, not by ownership: claims and status changes are compare-and-set updates (`... WHERE status IN (...)`, e.g. claiming a queued run or session, or a stop winning over a start in flight), and multi-row changes run in a transaction.
- Bulky logs in append-only files with an index in the database, secret-redacted as they are written; do not store megabytes of stdout as a single SQL cell.
- Runs are queued in the database and claimed transactionally, so a restart never loses or double-starts one.
- **`sessions` is the parent row** ([ADR 0006](adr/0006-session-persistence-recovery.md)): `id`, `project_id`, `profile`, `worktree_path`, `container_id`, `preview_instance_id`, `status`, `created_at`, `updated_at`, optional `last_heartbeat`. `status` ∈ `creating | running | queued | stopped | orphaned | error`. `preview_instances.session_id`, `runs.session_id`, `step_runs.session_id` and `chats.session_id` hold a session id but have **no foreign key**: SQLite cannot add a constraint to an existing column without rebuilding the table, and rebuilding `runs` inside a migration transaction (where foreign keys cannot be switched off) would cascade-delete its `step_runs` and `log_chunks`; run history must also outlive a removed session. The session manager keeps the references tidy instead (removing a session removes its preview; `session_repos`, created with the session, does cascade). A bot's session carries its `bot_id`, unique among non-empty ids, so a bot has at most one session row; its home layer and workspace live under `~/.icaro/bots/<id>` and outlive the row ([ADR 0051](adr/0051-bots.md)).
- **Startup reconciliation:** on boot, every non-terminal session is probed (container, worktree, preview). The daemon re-attaches where possible and otherwise marks the session `orphaned` for `icaro doctor`; an orphaned agent session's container that is still up is stopped (kept for `doctor --fix` or a restart), so no credentialed agent runs unsupervised. The preview is an optional facet that the preview manager re-syncs on its own: a missing preview never orphans a session, and reconciliation drops the stale `preview_instance_id`. The same path lets an in-place upgrade re-attach to running containers instead of orphaning them. To make re-attach possible, a step's container id is persisted **before** the container starts, containers are labeled with their run, step, and attempt, and log capture resumes from the recorded offset.
- `queued` holds sessions over the concurrency cap; the cap itself is an [open item](02-decisions-risks.md#open-items).
- **A bot's inbox is durable** ([ADR 0052](adr/0052-bot-inbox-and-delegation.md)). Posting a message stores it, its thread and its delivery in one transaction, and a `bot` step's delivery is booked on its step run (`step_runs.bot_delivery_id`) in the same one, under an idempotency key, so a restart finds the delivery instead of posting twice. A turn claims a thread's queued deliveries of one origin by compare-and-set, and the transaction that ends a turn also stores the reply, answers the callers of delegated deliveries and wakes a run that waits on one. At startup, deliveries still starting or running are marked `interrupted` and never retried by the daemon.

## 5. Agent container

Image `ghcr.io/ggrocco/icaro-agent-base:<version>`:

- Non-root user, UID/GID mapped when possible.
- `/workspace` is an explicit bind mount of the session's worktree.
- `asdf` pre-installed in the image; plugins/runtimes declared per profile and materialized during setup.
- Optional tools: Claude Code, Codex, Pi, Cursor Agent, GitHub Copilot CLI, etc. Never bake credentials into the image.
- **Credentials live in a persistent per-profile home** ([ADR 0005](adr/0005-persistent-home-egress.md)), stored under `~/.icaro/home/<profile>`. The user logs in once, and the resulting `~/.claude` (and equivalents) is reused across the user's sessions. Workflow image steps do not get it: they run with `HOME=/home` and no profile home, under the egress of `workflows.profile`. Workflow **agent steps** ([ADR 0037](adr/0037-agent-steps.md)) do: each attempt runs as a short-lived session of kind `step` under a profile the operator lists in `workflows.agent_profiles`, with its own writable layer over that profile's seed (discarded when the attempt ends), the profile's egress and credential injection, and the memory socket. The home is a **golden seed layer** that holds the credentials and is read-mostly, plus a **per-session writable overlay** for runtime writes. Concurrent sessions share the login and never corrupt one another's `~/.claude`. Only this managed home is mounted, never the host's real `~/.claude`.
- The container runs under the hardening baseline and the **mandatory egress allowlist** in [03-security](03-security.md#mandatory-policies). On Linux a profile can add stronger isolation underneath: gVisor (`runtime: runsc`, [ADR 0029](adr/0029-gvisor-runtime.md)) or a Kata microVM (`runtime: io.containerd.kata.v2`, [ADR 0048](adr/0048-microvm-runtime.md)). A profile with a `desktop` facet gives its sessions a computer, a browser desktop in a container apart from the agent's ([ADR 0050](adr/0050-session-desktop.md), [ADR 0053](adr/0053-computers.md) settled question 3).

## 6. Workflow engine

Scope: the workflow engine **orchestrates sessions** ([ADR 0002](adr/0002-session-spine.md)). It is not a general-purpose local CI; that space is well served by `act`/Dagger and is explicitly out of scope. The MVP is a DAG of agent-centric steps with explicit data flow between them.

A workflow is a DAG validated by JSON Schema plus semantic validations: unique names, acyclicity, valid references, retry/timeout policies, repository dependencies, and permissions. **Data flow is part of the contract:** steps declare `outputs`, later steps reference them via `${{ steps.<id>.outputs.<key> }}`, and `env` is explicit. A workflow without defined data flow is incomplete (see [the schema](schemas/workflow.schema.json)).

Validation returns structured issues: a JSON Pointer path, a message, and a nearest-match hint for unknown names. The CLI, API, UI, and the MCP `validate_workflow` tool all show the same list. The implementation generates its published schema from its own types, and a drift test keeps that output equal to [the blueprint contract](schemas/workflow.schema.json).

Step model: a step takes exactly one form ([ADR 0007](adr/0007-integration-manifests.md)); besides the ones below, the pause steps `approval`, `wait` ([ADR 0030](adr/0030-approval-wait-steps.md)) and `await` ([ADR 0032](adr/0032-await-event-steps.md)) run nothing:

- An **`image` step** runs a container image (`image` + `command`) — the general compute primitive. A **shell** or **JS** step is just an image with the right runtime; host execution requires an explicit flag.
- An **`agent` step** ([ADR 0037](adr/0037-agent-steps.md)) runs a profile's agent CLI headless with the catalog's step mode (`internal/creds`): the prompt on stdin from `/icaro/prompt.md`, typed `params`, and the CLI's event stream parsed by `internal/assist/stream` into the step log. Its last message is the output `result`, and its token usage is recorded on the step run. It is one container in the run session, like an image step, but under its agent profile's step session (home layer, egress, inject token, memory) and the profile's image at the digest pinned when the run started.
- A **`uses` step** invokes a declarative integration action (`uses: slack.post-message` + typed `input`) executed **in-process by the daemon** — talking to an external API needs no container. Notifications are `uses` actions, not a special step type.
- A **`call` step** ([ADR 0038](adr/0038-call-workflow-steps.md)) runs another workflow, one with a `call` trigger, as a child run: `input` becomes the child's `trigger.*`, and the child's workflow-level `outputs` become the step's. The workflow service enqueues the child (`trigger_kind: call`, `parent_run_id`, `root_run_id`, `depth`, idempotency key `call:<run>:<step>:<attempt>`) and books it on the step run, with the child's version, in one transaction, under `workflows.max_call_depth` and `workflows.max_runs_per_root`. The caller parks like a run on an approval ([ADR 0030](adr/0030-approval-wait-steps.md)) and the transaction that records the child's end wakes it. A call cycle through the current versions is refused at validation; cancelling goes down the tree, and the callee's `replace` acts as `queue`.
- A **`bot` step** ([ADR 0052](adr/0052-bot-inbox-and-delegation.md)) posts a rendered `message` to a bot's inbox through `bots.Inbox` (`workflow.BotSteps`), with origin `workflow:<run>/<step>` and idempotency key `bot:<run>:<step>:<attempt>`, and books the delivery on the step run (`step_runs.bot_delivery_id`) in the same transaction. Without `thread` each attempt opens a task thread; `thread: <key>` continues the open thread keyed `<workflow>/<key>`. The run parks like a call step's, and every transaction that ends the delivery wakes it. A completed delivery gives `reply`, `status` and `delivery`; any other end fails the attempt, and the `timeout`, the run's cancel or its early end cancel the delivery.
- **Pause steps** run nothing: an `approval` waits for a person, a `wait` for a duration ([ADR 0030](adr/0030-approval-wait-steps.md)), and an `await` for an integration event correlated to the run by a key rendered when the step starts ([ADR 0032](adr/0032-await-event-steps.md)). While only pause steps are left, the run is parked as `waiting`: it holds no run slot and no container, and wakes on a decision, an event, its earliest deadline, or a cancel request.
- The working forms are full DAG citizens: `needs`, `when`, `retry`, `timeout`, and `outputs` behave identically. Pause steps take `needs`, `when` and `timeout` (a deadline), and their outputs are fixed by their kind. **Conditional execution** is a step's `when` expression, not a dedicated condition step.
- Runs started by an integration trigger expose the normalized event payload as `${{ trigger.* }}` (§9); manual runs prompt for those fields, so every workflow stays testable by hand.

Images are free to choose; the engine never bakes credentials into them. Agent credentials come from the profile home (§5); integration credentials stay host-bound in the daemon (§9).

**Image-step I/O contract.** Any container that honors this contract is a valid step; writing one needs no knowledge of Ícaro's internals.

| Channel | Mechanism |
|---|---|
| Inputs | `ICARO_INPUT_<NAME>` environment variables plus `/icaro/input.json`, holding the step's resolved `input` |
| Outputs | The step writes a JSON object to `/icaro/output.json`, capped at 1 MiB. Each declared `outputs` entry names its source: `json:<path>` into that file, `stdout`, `stdout:last-line`, or `file:<path under /workspace>` ([ADR 0013](adr/0013-workflow-execution-semantics.md)) |
| Files | `/workspace` — the run's checkout, shared by the steps of that run |
| Status | Exit code `0` = success |
| Logs | stdout/stderr, captured and secret-redacted |
| Secrets | `${{ secrets.<key> }}` in `env`, resolved by the daemon; values are redacted from logs |

Agent CLIs run headless in workflows: non-interactive mode, prompt in, transcript to the logs, structured result to `/icaro/output.json`.

The `when` grammar is [ADR 0009](adr/0009-expression-language.md), the mapping of an `image` step onto a session is [ADR 0010](adr/0010-run-sessions.md), and dependency, retry, restart and concurrency semantics are [ADR 0013](adr/0013-workflow-execution-semantics.md).

Executor:

- The planner turns the DAG into a schedule; each step receives a `context.Context`, a timeout, and cancellation.
- Configurable global and per-workflow parallelism.
- The repository is resolved once per `repository_ref + revision`; a temporary checkout (a local clone of the cache, with `origin` set to the source) is shared only by steps of the same run.
- An idempotency key for webhook/schedule; an explicit concurrency policy: `forbid`, `queue`, `replace`, `allow`.
- A workflow's `concurrency_key` narrows its policy to the runs with the same rendered key (one issue or pull request), and `limits.runs_per_key` caps runs per key in 24 hours; `finally` steps run after the DAG whatever its outcome, and a step's `recover` lets an agent decide whether a failed step runs again ([ADR 0063](adr/0063-software-factory.md)).
- The scheduler persists each cron trigger's next fire time; a fire missed while the daemon was down runs once on restart, not once per missed tick.

## 7. Previews

- A watcher observes the configured root; each directory with a `compose.yaml` or `docker-compose.yml` becomes a candidate.
- Safe name: a slug of the path plus a short hash to avoid collisions; a human-readable hostname `slug.localhost` (or `slug.<previews.domain>`) only when it does not collide ([ADR 0018](adr/0018-preview-naming-and-lint-overrides.md)).
- Proxy: Traefik as a container managed by Ícaro, connected to a dedicated external network `icaro-preview`.
- Port discovery: requires the `icaro.preview.port` label; falls back to TCP `80` only if unambiguous. Do not guess exposed ports. The stack is the compose file plus its override file, as `docker compose up` would load it, for discovery, lint and `up` alike ([ADR 0026](adr/0026-preview-port-discovery.md), spike S6).
- Routing: Ícaro generates a Compose override that joins the routed service to `icaro-preview` under a stable alias, without editing the user's compose, and writes a Traefik file-provider route for it; Traefik never sees the Docker socket ([ADR 0017](adr/0017-preview-proxy-file-provider.md)). The compose file itself must pass the [compose lint](03-security.md#mandatory-policies).
- Hostnames default to `*.localhost`, which resolves to loopback without setup; `.test` is opt-in (`previews.domain: test`) and needs a resolver the user configures, which `icaro doctor` checks. `curl -H 'Host: <host>' http://127.0.0.1:<port>/` always works.
- Public HTTPS: a custom domain + a supported DNS provider; a wildcard cert with DNS-01. Never promise Let's Encrypt for `.test`.

**Container↔preview seam** (the hardest integration, owned by `session`). When the agent edits code inside its own container, the preview must reflect the change:

- **Topology:** the agent and the app's dev server run in **separate containers**, and both bind-mount the **same host worktree path**. The agent's `/workspace` and the preview's compose build context are the same directory.
- **Propagation:** the project is **bind-mounted, not copied**. Hot reload is the **app dev server's** job, not Ícaro's. Ícaro only restarts the preview when its configuration changes (compose file, env, lockfile).
- **macOS:** on Docker Desktop, data stays coherent across the two VirtioFS hops, but the preview's in-container watcher does not reliably receive inotify events. **Polling watch is mandatory on macOS** (`CHOKIDAR_USEPOLLING`, Vite `server.watch.usePolling`, etc.). Feasibility spike S1 confirms it.
- **MVP scope:** compose-based projects with a declared `icaro.preview.port`. Host-run dev servers (Vite/Next on the host) are out of scope.

## 8. Shared memory

Do not copy Graphify or ai-memory as a core dependency. Integrate via adapters/importers and reproduce only compatible concepts:

- deterministic indexing: files, symbols, imports, commits, ADRs;
- human/agent memory: decisions, tasks, findings, and handoffs;
- strict scoping: `project_id`, branch/worktree, agent, origin, and TTL;
- hybrid retrieval: text/FTS first; vectors only after a local benchmark;
- every memory returned carries provenance, a timestamp, and a link to the source.

**Agent interface** ([ADR 0004](adr/0004-memory-mcp.md)): the daemon hosts an **MCP server** and injects it into each session's agent config at setup. It exposes three tools:

- write a decision, task, finding, or handoff;
- query with FTS plus filters;
- read provenance.

Scope is enforced server-side from the session identity. A write that holds a secret is refused, and a memory another one supersedes is hidden from queries unless asked for. Deterministic ingest runs without the agent. Non-MCP agents use a documented HTTP/CLI fallback. How the MCP endpoint reaches the agent inside its container is feasibility spike S3.

Handoffs only help if agents use them. Each agent session gets a short, configurable preamble telling it to accept a pending handoff before starting and to leave one when done.

**Assistant memory** ([ADR 0036](adr/0036-local-memory-distiller.md)): when an assistant chat goes idle or is closed, a distill job turns it into memories with `origin: distill:<chat>`, in the chat's project scope (or a global `assistant` scope). Stage 1 needs no model: it writes exact facts from the chat's log and the store (validator lessons with the fix as a diff, integration actions a clean draft uses, run outcomes, saves, working examples). Stage 2 is optional: a small local model (llama.cpp's `llama-server`, in a container with no network that listens on a Unix socket, or the person's own endpoint) summarizes the person's and the assistant's messages, never run logs, into intent, constraints, preferences, rejected proposals, open questions and where the chat left off. Those memories are marked `confidence: model` and expire. A new chat starts with the matching notes, framed as data, within `assistant.memory_budget` tokens.

## 9. Integrations

An integration is a **declarative manifest in a git-backed pack**, not code ([ADR 0007](adr/0007-integration-manifests.md)). Out-of-v1 limits are in [MVP cut 9](02-decisions-risks.md#mandatory-mvp-cuts).

- **Manifests.** A YAML manifest declares two things, and manifests execute no code:
  - **triggers:** webhook signature verification, event matching, and payload normalization into the typed `${{ trigger.* }}` context;
  - **actions:** typed inputs, an HTTP request template, auth by reference, and output extraction from the response.

  Manifests and workflows share one interpolation language.
- **Packs are git repositories** under `~/.icaro/integrations/`:
  - `builtin` is read-only and embedded in the binary. It ships GitHub, GitLab, Slack, Jira, Linear, Sentry, and Datadog, plus a generic `webhook` integration for custom sources.
  - Third-party packs are cloned with `icaro integration add <git-url>`.
  - The `local` pack is auto-initialized as a git repo on first edit, and **UI edits commit directly to it**. Push is manual by default.
  - A user pack may deliberately shadow a builtin; a collision between two user packs is a validation error.
  - The daemon watches the packs. An invalid manifest keeps its last good version loaded.
- **Engine surface.** Exactly three generic pieces:
  - a webhook endpoint per integration (`/hooks/<name>`);
  - an in-daemon HTTP action executor for `uses:` steps;
  - the `trigger.*` context.

  An inbound event is handled in this order: verify the signature per the manifest, normalize the payload and store the matched events, resume the `await` steps (§6) whose key the event matches, evaluate each subscribed workflow's `filter`, then enqueue with the executor's idempotency key and concurrency policy (§6). Filtering happens before enqueueing, so a filtered-out event never starts a container. An `await` step that starts after its event arrived finds it among the stored events received since its run started.
- **Verification kinds.** A manifest's trigger declares how requests are verified. This covers HMAC signatures (GitHub's `X-Hub-Signature-256`) and shared-secret headers (GitLab's `X-Gitlab-Token`).
- **Delivery records.** Every inbound request is persisted with its verification result, matched workflows, resulting runs, and resumed steps, and can be **redelivered** from that record. The record is the dedup point for providers that retry, and it answers "why didn't my workflow fire?".
- **Reachability.** Inbound webhooks assume a reachable daemon (homelab/VPS with a hostname). Polling is the documented laptop fallback; the manifest model allows for it, but it is not built in the MVP. Until then, a polling source is a `cron` workflow whose first step checks the source and gates the remaining steps with `when`, and an `await` step is resolved by hand (`icaro runs deliver`); validation and `icaro doctor` warn when a workflow awaits an event and `daemon.public_url` is unset.
- **Credentials and network.** Integration credentials are host-bound and never enter a container. The executor enforces an SSRF guard, and installing a pack shows a permission summary. These controls are policies in [03-security](03-security.md#mandatory-policies).

## 10. Agent interface

AI agents author and run workflows through the same daemon MCP server that hosts memory (§8, [ADR 0004](adr/0004-memory-mcp.md)). The design goal is that authoring converges: agents invent config fields, and a published schema plus a precise validator turns guesswork into a loop.

- **Resources:** the workflow JSON Schema, and one input schema per integration action, compiled from its manifest (§9). An agent therefore knows an action's required inputs before writing YAML.
- **Tools:**
  - `get_workflow_schema`;
  - `list_integrations` / `get_integration`;
  - `list_secrets` — names and host bindings only, **never values**;
  - `validate_workflow` — the structured issues from §6. This is the most important tool, because issue quality decides how fast an agent converges;
  - `create_workflow` / `update_workflow` / `get_workflow` / `list_workflows`;
  - `run_workflow`;
  - `get_run` — status, per-step outputs, and a size-capped log tail, so debugging does not flood the agent's context. A call step names its child run, and a child its parent and root ([ADR 0038](adr/0038-call-workflow-steps.md)); a bot step names its bot, delivery and thread ([ADR 0052](adr/0052-bot-inbox-and-delegation.md)); `list_workflows` marks callable workflows with their outputs, so an agent calls a sequence instead of copying it.
- **No destructive tools in v1.** Agents author and run; humans delete.
- **Transports:** stdio (`icaro mcp`, which proxies to the daemon) for local CLIs, and streamable HTTP on the daemon under the same auth as the API (§3). One tool-definition layer sits over the service layer, so both transports share semantics.
- **Authoring skill.** An `icaro-workflows` skill ships in the repo, versioned with the engine. It is installable into Claude Code/Codex with `icaro skill install`, which writes the skill and the MCP entry. It encodes the loop:
  1. re-fetch the schema and integrations; never write from memory;
  2. list secrets, and ask the human to create missing ones;
  3. draft, then `validate_workflow` until the workflow is clean;
  4. create it, then run it with a small input;
  5. debug with `get_run`.

Exposing these tools *inside* agent containers, so a running agent can invoke or author workflows, is a [deferred design](02-decisions-risks.md#deferred-designs), with one exception:

- **The workflow assistant** ([ADR 0035](adr/0035-workflow-assistant-chat.md)) is a chat beside the editor that runs the profile's own agent CLI headless, one process per turn, in a session of kind `assist`. Each turn's event stream is normalized (`internal/assist/stream`) into a per-chat log that the UI follows over SSE. The session's socket serves the read-only tools above, plus:
  - `get_draft`, the editor's document;
  - `propose_workflow`, a draft the person applies;
  - `run_workflow`, gated on a person's approval.

  It works on a subscription login with no API key, because Ícaro only runs the vendor's CLI.

## 11. Bots and computers

*Decided in [ADR 0051](adr/0051-bots.md) to [ADR 0054](adr/0054-browser-tools.md) and [ADR 0056](adr/0056-computer-takeover.md) (accepted); vault sign-in is proposed in [ADR 0055](adr/0055-vault-sign-in.md). [Phase 22](phases/22-bots.md) built bots, and [Phase 23](phases/23-computers.md) built computers, the browser tools and takeover, for bots and for coding sessions; vault sign-in comes with [Phase 24](04-roadmap.md#dependencies) once ADR 0055 is accepted. The user guides are [docs/bots.md](../../docs/bots.md) and [docs/computers.md](../../docs/computers.md). It builds on the microVM runtime, the vault and the session desktop of [ADR 0048](adr/0048-microvm-runtime.md)–[0050](adr/0050-session-desktop.md).*

A **bot** is a persistent agent identity: a name, standing instructions, a conversation that continues across days, its own files and memory, and optionally its own **computer** with a browser. Bots sit beside coding sessions and reuse the same spine. A bot runs in a session of kind `bot`, which has no worktree facet.

```text
bot (bots table: name, profile, instructions, computer, status)
  ├── inbox        threads (each its own CLI conversation) + messages + deliveries; origin per message (ADR 0052)
  ├── bot session  long-lived agent container under a listed profile; kept home layer; /workspace (ADR 0051)
  │     └── MCP: memory (scope bot:<id>), bot tools, browser tools, vault_list/vault_get, sign_in
  └── computer     its own container: desktop layers + Chrome, Kata or gVisor by default, own network
        │          and address-guarded egress, CDP only over a pipe, image pinned by digest (ADR 0053)
        ├── driven only by the daemon over a docker-exec bridge (ADR 0054)
        ├── vault sign-in: values typed in an isolated world, never returned (ADR 0055, proposed)
        └── noVNC viewer through the daemon; control is a leased takeover (ADR 0056)
```

- **Who manages bots.** Only people create bots, change their profile, computer or instructions, and grant them vault entries. No MCP tool does it.
- **How a bot runs.** A queued delivery starts the bot's session, claimed under `bots.max_active` by compare-and-set: one long-lived container under its profile's baseline, egress, runtime and `inject`, stopped after `bots.idle_timeout`. Each delivery is one headless `docker exec` of the agent CLI that resumes its thread's conversation, so a thread runs one turn at a time and up to `bots.max_threads` threads run at once. Startup reconciliation re-attaches a bot's container or stops it, keeping its home layer and workspace.
- **How work arrives.** Work reaches a bot as a message from a person, from another bot (asynchronously, with depth and budget brakes), or from a workflow's `bot` step. Schedules and webhooks reach bots only through workflows.
- **Bots asking bots.** `send_message` posts to the other bot's thread for that request and returns. When the delivery ends, however it ends, the daemon posts the answer to the thread that asked, in the same transaction. The bot's MCP server takes the bot from its socket and checks the turn a call names against the bot's running turns, since all of them share one container.
- **Authority follows the message's origin,** server-side. Text that did not come from a person is wrapped as untrusted data, may use only `unattended` vault grants, and cannot leave pending handoffs in memory.
- **How a computer differs from ADR 0050's session desktop.** That desktop put Chrome and its DevTools endpoint in the agent's own container. A computer moves the browser into its own container, so the agent cannot read into it, and a session desktop is now one. It shares nothing with other bots or with the bot's agent container:
  - its own network and egress proxy, which resolves each name and dials only its public addresses, on 443 and 80 unless an entry names a port; `*`, any public host, is written out in a computer profile, never implied;
  - its own browser profile, in a directory of its owner's that only the computer mounts;
  - no port reachable from outside;
  - no credentials.

  The agent drives it only through the daemon's browser tools, which return accessibility snapshots wrapped as untrusted data, check every action, and log it. Files cross only as the daemon's guarded copies: downloads into the owner's workspace, uploads staged from it.
- **Runtime and image.** A computer runs on its profile's runtime, else Kata where its check passes, else gVisor where Docker registers it; `runc` only when set, or on Docker Desktop, which has neither. It pins `computers.image` by digest at its first start and keeps it until a reset. `icaro doctor` reports each computer profile's runtime, an image with no registry digest to verify, and the profiles that reach any public host.
- **A coding session's computer.** A profile that names a computer profile, or has a `desktop`, gives its agent sessions and agent steps a computer built the same way; a desktop's has the profile's own egress list and runtime (settled question 3). Its directory lives under `~/.icaro/computers/<session id>` and goes with the session, and its proxy holds one route, from the session's preview address to that preview's service ([ADR 0053](adr/0053-computers.md), settled question 6). The session's desktop page shows it.
- **Saved logins** *(proposed, ADR 0055)*. Logins with `sign_in` delivery cannot be read with `vault_get`. `sign_in` checks the grant, the page and frame origins and the field kinds, then the computer types the values with focus and document checks. The values are never returned and are redacted everywhere.
- **Watching and taking over.** People watch a computer through the desktop viewer, streamed through the daemon over `docker exec`, and take control through a lease that the daemon enforces on the VNC stream: it parses what each viewer sends and passes input only from the window holding the lease. A held computer refuses the agent's browser tools, and a bot's `browser_handoff` parks its delivery, like an approval, until a person hands the computer back or cancels.
