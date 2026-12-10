# Phase 22 — Bots

**Objective:** many persistent bots, each with its own identity, conversation, home layer, workspace, memory scope and inbox, running in its own container under an operator-allowed profile. Each bot holds several threads, each its own CLI conversation. Workflows reach bots through a `bot` step. Decided in [ADR 0051](../adr/0051-bots.md) and [ADR 0052](../adr/0052-bot-inbox-and-delegation.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. Entry also needs:

- ADRs 0051 and 0052 **accepted**, with their open questions settled. *(Done: `bots.max_active` is a constant 2; no project memory in v1; parallel threads from v1; queued deliveries are cancelled, not reordered.)* A change to any of them is made in the ADR first, then here.
- The agent adapters of [Phase 14](14-workflow-assistant.md).
- Spikes **S11** (headless turns on real logins) and **S16** (each CLI resumes a conversation by id from a home layer kept while its container was stopped and started again, and after a daemon upgrade). *(Open. As in [Phase 16](16-agent-steps.md), the phase is built and tested against modeled CLI streams with a fake CLI. Both spikes must pass on real logins before bots are released. `go run ./hack/spike-s16` runs S16 against a daemon with real logins: see the [harness](../../../hack/spike-s16/main.go) for its cases and how to run it.)*

**Order.** The deliverables are built in the order listed, each in its own pull request, so every step merges with its tests and leaves a daemon that behaves as before for people who list no bot profile.

## Deliverables

- [ ] **Bots.**
  - The `bots` table (both dialects) and the `bot` session kind, with an empty `worktree_path`.
  - The config keys `bots.profiles` (empty by default), `bots.max_active` (2), `bots.idle_timeout`, `bots.max_threads` (2) and `bots.thread_idle_close` (7 days).
  - Validation: a bot's profile must be listed, and a bot with a computer needs a defined computer profile.

  *(Done: the `bots` table (migration 00024, both dialects), `bots.profiles` and its validation, the `internal/bots` rules (permanent name, listed profile, bounded text, compare-and-set status moves, archived bots read-only), `internal/service/botsvc`, the API under `/api/v1/bots`, the client and `icaro bot create|ls|show|edit|pause|resume|archive|rm`. The `bot` session kind and `bots.max_active` / `bots.idle_timeout` came with bot sessions. `bots.max_threads` came with turns and `bots.thread_idle_close` with threads. Open: the computer field, which comes with [Phase 23](23-computers.md).)*
- [x] **Persistent bot homes.**
  - `~/.icaro/bots/<id>/home` is a layer over the profile's seed that is kept across container stops: overlay on Linux, a copy elsewhere, as in ADR 0012.
  - The agent catalog writes the instructions file into it.
  - On a microVM profile ([ADR 0048](../adr/0048-microvm-runtime.md)), the bot's MCP server is reached through the egress proxy's relay with the session's capability token, as for agent sessions.
  - While `icaro login <profile>` runs, that profile's bots are not started.
  - `icaro bot reset-login <bot> --yes` removes the catalog's credential files from the layer.

  *(Done, with the workspace and bot sessions, in one pull request: `creds.PrepareBot` makes the layer once under `~/.icaro/bots/<id>/home` and reuses it; a layer keeps its form, and an overlay is folded into a copy when overlays stop working. The layer records its profile: on a profile change, the next start points the overlay at the new seed and removes every catalog agent's credential files. The instructions file is written at each start. The login lease of `icaro login` already holds a bot's session queued like any other, and a running bot on an overlay refuses the login. `reset-login` holds the bot, stops it and resets the layer. The microVM relay came with **Bot tools**.)*
- [x] **Workspace.** `~/.icaro/bots/<id>/workspace` is mounted at `/workspace` under the mount policy. Host-side reads go through a guarded reader: `os.Root`, non-blocking, a regular-file check, a size cap. *(Done: `~/.icaro` is a credential directory the user mount policy refuses, so the daemon mounts the workspace itself after checking it is a real directory, never a link; `session.ReadBotFile` is the reader.)*
- [x] **Bot sessions.**
  - One long-lived container per active bot, under the baseline, with the profile's egress, runtime and `inject`.
  - It is stopped after `bots.idle_timeout`.
  - Startup reconciliation re-attaches or stops each bot container.
  - The `bots.max_active` cap is claimed by compare-and-set.

  *(Done: migration 00025 adds `sessions.bot_id` with a unique partial index, so a bot has one session row; `session.EnsureBot` creates or requeues it and the run loop claims it under `bots.max_active`. The idle stop is claimed in the probe tick and refuses new turns while it runs. A bot container that fails its liveness check, or cannot be re-attached at startup, is stopped instead of orphaned, keeping its home and workspace. Pausing lets running turns finish; archiving or a new profile stops the container; deleting removes the session, home and workspace. An integration test checks two bots' isolation from inside their containers and that their files survive a stop and a daemon restart.)*
- [x] **Turns.**
  - One headless `docker exec` per delivery, resuming the conversation id of the delivery's thread. Up to `bots.max_threads` turns run at once, each in its own thread. The stream is parsed, capped and redacted as written.
  - Cancel stops the CLI's process group.
  - The next turn is told how the previous delivery ended.

  *(Done: `bots.Turns` runs one turn. It ensures the bot's container, waiting behind `bots.max_active`, then runs the agent catalog's new bot mode, which is unattended like a step and resumes like a chat. It writes the redacted events to `~/.icaro/logs/bots/<bot>/<turn>.jsonl` and returns the outcome: reply, conversation id, usage, and `auth_required`, `rate_limited` or `timeout`. `bots.turn_timeout` (1 hour) bounds a turn. In the session spine, each turn has its own pid file in the container's `/tmp` and runs under `setsid`. `CancelTurn` stops one turn's process group, or every turn of the session, and signals a pid only while its environment names the turn. `bots.max_threads` caps a bot's concurrent turns. The prompt note on the previous delivery is `bots.Prompt`. The inbox calls all of this and stores threads, conversation ids and outcomes.)*
- [x] **Inbox and threads.**
  - The tables `bot_threads`, `bot_messages` and `bot_deliveries`, with origins and lineage. Every bot has a `main` thread; `task` threads are opened by a person, by delegation (one per chain and caller) or by a `bot` step (new, or by `thread:` key), and close after `bots.thread_idle_close`.
  - Deliveries move through their statuses by compare-and-set claims, one running per thread and at most `bots.max_threads` per bot.
  - Queued messages of a thread from the same origin are merged into its next turn.
  - Pause, resume and cancel.
  - Restart marks `starting` and `running` deliveries `interrupted`. Retry posts again.

  *(Done: the three tables (migration 00027, both dialects), which give every existing bot its `main` thread. `bots.Inbox` is a component with one goroutine per bot that has work. In one transaction it claims the oldest queued delivery of an open thread with none running, under `bots.max_threads`, together with that thread's queued deliveries from the same origin, at most 20 messages and 128 KiB. They run as one turn, whose id is the first delivery's; a merged prompt marks each message. The reply is stored and linked to all of them, and the thread keeps the CLI's conversation id. Pause lets running turns finish. Archive, delete and a profile change cancel them. On start, `starting` and `running` deliveries become `interrupted`, and turn processes left in bot containers are stopped. A daemon stop marks the turns it ends `interrupted` too. The next turn of the thread is told how the previous one ended. Cancel is a compare-and-set for a queued delivery and stops the turn of a running one. Retry posts the message again as a new delivery with the old one's lineage. A person's message is redacted of secret values before it is stored. Idle task threads close after `bots.thread_idle_close` (7 days), and a closed thread cancels its queue. The API, the client and `icaro bot send|threads|thread|inbox|cancel|retry|close` came with it; "main" names a bot's main thread. Delegation and the `bot` step open their own threads when they land.)*
- [x] **Origins.** Non-person text is wrapped in the untrusted-data envelope. Memories written during non-person deliveries carry `untrusted_input` and cannot be pending handoffs. The origin is passed to the vault checks of Phase 24.

  *(Done: the foundation package `internal/origin` holds the origin kinds, `Trusted` (only a person's text speaks for a person) and `Wrap`. `Wrap` puts text in an `<untrusted_data source="…">` envelope after a fixed notice and neutralizes any envelope tag inside the text, in any case or spacing; `FuzzWrap` checks it. A turn's prompt wraps every message that is not a person's, alone or merged, and a retry keeps the message's origin. The memory engine takes the delivery's origin as `Scope.Input`. A write records it as `input_origin`. Under any other origin than a person's, a write is marked `untrusted_input`, a handoff is never pending and cannot be accepted, and only untrusted memories can be superseded. The daemon owns both keys. The bot's MCP server sets `Scope.Input` per call, from the turns the bot runs, since the bot tools. The vault checks of [Phase 24](24-vault-sign-in.md) take the origin through `origin.Trusted`.)*
- [x] **Bot tools** on the bot's MCP socket: memory in scope `bot:<id>`, plus:
  - `list_bots`;
  - `send_message`, asynchronous, with attachments copied by the daemon;
  - `interrupt`, for deliveries the caller started only.

  The brakes `bots.max_delegation_depth` and `bots.max_deliveries_per_root` apply. A delegated delivery with an empty reply fails.

  *(Done: `bots.Tools` serves each bot session its own MCP server, on its socket or, on a microVM profile, through the relay. The server has the memory tools in the scope `bot:<id>` and the three bot tools, and none of a coding session's other tools. Each turn runs with `ICARO_TURN`, which `icaro mcp` sends as `X-Icaro-Turn`, reading it from its parent processes when the CLI clears its environment. Every turn of a bot shares one container, so the header only names a turn: the daemon checks it against the bot's running turns, and a call is trusted no more than the least trusted delivery the bot runs. That origin is the memory's `Scope.Input`. A call that names no running turn counts as the bot itself, untrusted, and cannot send or interrupt. `send_message` refuses a message to the bot itself or to a bot that is not active, and checks the depth and the per-root budget (migration 00028 indexes the root; the count holds a row lock on the root). It copies up to 10 attachments (16 MiB each, 32 MiB together) through `os.Root` into `inbox/<delivery>/` and removes them if the post is refused. A chain keeps one thread per caller at each callee. Whenever a delegated delivery ends, the daemon posts the answer in the same transaction to the caller's thread that asked, and wakes the caller: completed, failed, cancelled, interrupted at restart, closed with its thread, or ended by archiving or deleting its bot. Archiving now cancels a bot's queue. An answer replies to the request, keeps its depth, counts against the budget without being refused by it, and is never answered in turn. A delegated delivery whose turn completes with no reply fails. Retry keeps an answer an answer. Details are in ADR 0052's amendment.)*
- [x] **`bot` step.**
  - Schema, validator, engine and the run views.
  - It books the delivery on the step run in one transaction, with an idempotency key per attempt.
  - The run parks without a slot, and the delivery's end wakes it.
  - Outputs are `reply`, `status` and `delivery`, and the timeout is a deadline. An optional `thread:` key reuses one thread across runs.
  - Validation warns when the message reads `trigger.*` in a workflow with an integration trigger.
  - Run `go generate ./...` for the schema.

  *(Done: `bot: {name, thread, message}` is the eighth step form, a pause step like `call`. Validation needs a known bot (the service passes the bot list; offline validation skips the check), a message of at most 32 KiB that reads no `secrets`, and none of `command`, `env`, `input`, `outputs` or `repository`. The thread key's grammar is in the schema. The engine renders the message, redacts it, and posts it through `workflow.BotSteps`, which `bots.Inbox` serves. The inbox refuses a bot that is missing, paused or archived, which fails the step at start. Migration 00029 adds `step_runs.bot_delivery_id` and a unique `bot_deliveries.idempotency_key`. `PostBotMessage` books the delivery on the step in its transaction, and a post under a used key `bot:<run>:<step>:<attempt>` returns the first delivery, so a restart between the post and the step's own row finds it. Every transaction that ends a delivery wakes the run that waits on it. Without `thread`, each attempt opens a task thread titled `<workflow> / <step>`. With it, the thread is keyed `<workflow>/<key>`, and a closed one is replaced by a new thread with that key. A concurrent open of the same key is retried once. The message's origin is `workflow:<run>/<step>`, its actor `run:<run>`. A completed delivery gives `reply` (redacted, at most the output limit), `status` and `delivery`. Any other end fails the attempt, and `retry` posts again under the next key. The timeout is a per-attempt deadline with no default or ceiling, and past it the engine cancels the delivery. Cancelling the run, or its ending early while the step waits, cancels the delivery too. `icaro runs get`, the run page and the API's step view show the bot, the delivery, its status and its thread. The form editor and the run graph know the form.)*
- [x] **Surfaces.**
  - `icaro bot create|list|show|edit|pause|resume|archive|rm --yes|reset-login|send`, with `go run ./hack/gendocs` run afterwards.
  - The API.
  - A web UI Bots page with a conversation per bot, its inbox and its controls.
  - Desktop-app notifications when a bot needs a person.

  *(Done: the CLI and the API came with the earlier slices; `icaro bot ls` answers to `list` too. `GET /api/v1/bot-deliveries` lists every bot's deliveries at once, each with its bot's name, filtered by status and by the origin kind of its message (`person`, `bot`, `workflow`); a thread filter is refused there. `GET /api/v1/bots` also returns `bots.profiles`. The web UI's **Bots** page lists the bots with a person's failed or interrupted messages above them, and creates one. A bot's page has its controls, its threads with **New thread** and **Close thread**, the conversation of one thread with a composer, and its last 50 deliveries with **Cancel** and **Retry**. A message from another bot or a workflow is set apart as untrusted input. Bots have no event stream, so the page polls a thread every 1.5 s while one of its deliveries is queued, starting, running or waiting. The desktop app's poll lists a person's failed and interrupted deliveries apart from its other queries, so a bot error never holds back run notifications, and a 503 (no session runtime) or 404 (an older daemon) means none. Each new one is a notification that opens its thread, and more than three at once are grouped, as runs are. Until Phases 23 and 24 add handoffs and approvals, a failed or interrupted message is what "needs a person". Delegated failures go back to the bot that asked, and a `bot` step's failure fails its run, which notifies already.)*
- [x] **Doctor checks:**
  - a bot's profile is not listed;
  - a bot's profile is not signed in and injects no key;
  - a bot home has fallen back to a copy.

  Each one is mapped in the doctor coverage test, with a row in the [doctor checks](../03-security.md#icaro-doctor).

  *(Done: `app.BotChecks` adds `bot profiles`, `bot logins` and `bot homes` to the offline doctor and to the daemon's checks, each a warning. `bot profiles` names the bots, archived ones aside, whose profile `bots.profiles` does not list. `bot logins` runs the agent steps' readiness test on each profile in `bots.profiles`: signed in or injecting a key, with an allowlist that reaches the provider; with no profile listed it reports bots off. `bot homes` names the bots whose home is a copy where overlays are expected (`sessions.home_mode: overlay`, or `auto` on Linux). A layer keeps its form, so such a home never sees a new `icaro login`, and the fix is `icaro bot reset-login` after each login. Where copies are the norm the check lists them without a warning. The checks that read bots skip while migrations are pending.)*
- [x] **Docs.**
  - A new `docs/bots.md`.
  - [Architecture §11](../01-architecture.md#11-bots-and-computers) and §4.
  - [Security](../03-security.md).
  - The README and its screenshots.
  - ADRs 0051 and 0052 marked Accepted, ADR 0002's and ADR 0012's amendments, and the decision index.

  *(Done: `docs/bots.md` grew with each deliverable; its status note now says bots are built but wait on spikes S11 and S16. Architecture §4 lists the bot tables and how the inbox persists, and §11 says how a bot runs and that computers come with Phases 23–24. Security gains threat 10, text another bot or a workflow wrote steering a bot, and a **Bots** block of mandatory policies, apart from the still-proposed computers and vault sign-in. ADR 0002's status records the `bot` session kind without a worktree, and ADR 0012's the kept bot home layer. The decision index rows for bots and the bot inbox were written with the ADRs. The README has a bots row in its feature table, and both screenshots were taken again for the **Bots** sidebar item. That capture found React Flow 13's layered styles losing to the app's: the graph's zoom buttons had no icons and the selected step no ring. `web/src/styles.css` restates them, and the workflow e2e tests check both.)*

## Acceptance criteria

- [x] With `bots.profiles` empty, creating a bot fails with an issue that names the setting.
- [ ] Two bots of one profile run in parallel. Neither can read the other's workspace, home layer or browser directory, which a test checks from inside each container.
- [ ] A bot's conversation continues after its container idles out and restarts, and after a daemon restart.
- [x] Ten messages sent while a turn runs are answered in one following turn, as one reply linked to all ten.
- [x] Killing the daemon mid-turn leaves the delivery `interrupted`. It is not retried, and the next turn's prompt says how it ended.
- [x] A message from another bot is wrapped as untrusted in the prompt. A memory it leads to has `untrusted_input` and is not a pending handoff.
- [x] `send_message` past the depth or per-root budget posts nothing. `interrupt` refuses a person's delivery. A delegation chain whose callee replies empty fails instead of stalling.
- [x] A cron workflow with a `bot` step parks without a run slot, resumes when the delivery completes, exposes `reply`, and fails at its deadline.
- [x] No MCP tool can change a bot's record, profile, computer or grants. The tool list is tested per session kind.
- [x] Every new decision has unit tests. Store changes pass on SQLite and Postgres, and coverage stays at the [ADR 0025](../adr/0025-coverage-target-and-exceptions.md) targets.

*(Open: criterion 2's browser directory comes with the computer in [Phase 23](23-computers.md); an integration test checks the workspace and home layer from inside both containers. Criterion 3 waits on spike S16 on real logins: the end-to-end test below resumes a conversation across an idle-out and a daemon restart, but the conversation is one the fake CLI keeps in the bot's home layer, not a real CLI's.)*

*(Done: criterion 6 follows one message end to end in `internal/bots`: alpha's `send_message` reaches beta's turn inside the envelope, text that tries to close it included, and the handoff beta writes from that turn over its MCP server is `untrusted_input`, not pending, and cannot be accepted; beta's next handoff for a person is pending. Criterion 8 runs in `internal/service` with the real scheduler, engine and bot inbox: two workflows fire on their cron while the engine has one run slot, both post, one resumes with the reply and hands it to an image step, and the other fails at its 300ms deadline and cancels its delivery. Criterion 9: the app records the MCP server each session kind is served (`App.SessionMCP`), a test pins every kind's tools and the host's `/mcp`, and the session spine's test checks that each kind is served its own server and a run session none.)*

*(Done: `hack/e2e/bots_test.go` runs two bots against a real daemon and Docker, with the fake CLI's bot mode standing in for the agent. Alpha remembers a word and recalls it in a later turn, again after its container idles out, and again after the daemon restarts; the fake CLI keeps the conversation under the bot's home, so a home layer that is not kept fails the recall. Alpha writes a file that its own workspace lists and beta's does not. Alpha then asks beta a question with `send_message`: beta's turn gets it on a task thread with alpha's origin, inside the envelope, and the handoff beta writes is untrusted. Beta's reply comes back to alpha's main thread, and alpha answers it in a new turn. Removing both bots removes their containers and files. The gVisor job runs the suite, but this test, like the assistant's and the agent steps', keeps the default runtime.)*

*(Done: the spike S16 harness, `hack/spike-s16`, runs the spike's cases against a daemon. It teaches a bot a word and asks for it again after the next turn, after `icaro session stop`, after the daemon stops and the upgrade binary starts, after `icaro login` re-seeds the profile, and after `icaro bot reset-login`. If the turn after the re-seed reports an expired login, the harness runs reset-login and tries once more, and the case notes it. A case passes when the reply names the word and the thread kept its conversation. The report lists what the bot's layer holds over the seed, paths only, marking the catalog's credential files. `hack/e2e/spike_s16_test.go` runs the harness with the fake CLI. The fake CLI now signs in through `icaro login` and writes its login back on every turn, as a CLI refreshing its token does. So the bot keeps the first login across the re-seed, and reset-login gives it the second. Running the test as root found that `icaro login` could not write the seed when the daemon runs as root, since the login container runs as uid 1000. The daemon now hands the seed to that user when a login begins, as it does a session's paths.)*

## Where it lives

- Bots, homes and bot sessions: `internal/session` (a new `bots.go`), `internal/creds` (instruction files, credential paths); config in `internal/config`.
- Inbox and delegation: a new `internal/bots` package, owned by one goroutine per active bot, with tables in `internal/store`.
- `bot` step: `internal/workflow` (spec, schema, validation) and `internal/workflow/engine` (parking and wake, as in `call.go`).
- API, CLI and UI: `internal/api`, `internal/service`, `internal/cli`, `web/`.
