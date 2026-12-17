# ADR 0052 — Bot inbox: durable deliveries, origins, delegation and workflow triggers

**Status:** Accepted. The open questions are settled below. Spikes S11 and S16 need real subscription logins, so [Phase 22](../phases/22-bots.md) is built and tested against modeled CLI streams with a fake CLI, as [Phase 16](../phases/16-agent-steps.md) was. Both spikes must pass on real logins before bots are released.
- Companion to [ADR 0051](0051-bots.md).
- Lifts [MVP cut 8](../02-decisions-risks.md#mandatory-mvp-cuts) for one more step form, `bot`.
- Reuses:
  - the parking and wake-up of [ADR 0038](0038-call-workflow-steps.md) (`call` steps);
  - the approvals of [ADR 0030](0030-approval-wait-steps.md);
  - the restart stance of [ADR 0035](0035-workflow-assistant-chat.md) (interrupted turns are not retried).

## Context

A bot ([ADR 0051](0051-bots.md)) does work that arrives over time:
- a person's message;
- a request from another bot;
- a step of a scheduled or webhook-triggered workflow.

That work must survive restarts, run one turn at a time per bot, and carry **who asked**, because a request typed by a person and text a webhook or a web page produced must not have the same authority.

OpenBot's mailbox is the reference for the queue:
- **Durable records.** Messages, plus one delivery per recipient with a status.
- **Controls.** Pause, cancel and reorder.
- **Boot reconciliation.** A delivery left running at boot is matched against the provider's transcript, or marked interrupted.
- **Delegation rules.** Agent-to-agent delegation, where an agent may interrupt only work it started.
- **Data, not instructions.** Webhook payloads are wrapped as data.

Its weak points for Ícaro:
- **LLM routing.** It routes channel messages with an LLM call.
- **Second scheduler.** It runs a second scheduler (routines) beside its workflows.

Nod's turn model adds that an interrupted step with side effects is never replayed, and that the next turn is told how the last one ended.

## Decision

### Messages and deliveries

Two new tables, in both dialects:

- **`bot_messages`**:
  - `id`, `bot_id`, `thread_id`, `body`, `attachments_json` (workspace paths), `reply_to`, `created_at`;
  - `role`: `in` for a message to the bot, `reply` for the bot's answer, which links the message it answers by `reply_to`;
  - its **origin**: `origin_kind`, `origin_ref`, `actor`.
- **`bot_deliveries`**: one per message the bot must act on, with:
  - `id`, `message_id`, `bot_id`, `thread_id` and `status`;
  - `claimed_at`, `started_at` and `finished_at`;
  - `error`, `reply_message_id` and `turn_id`, the turn that took it: the id of the turn's first delivery, shared by every delivery merged into that turn and naming the turn's log;
  - the lineage `parent_delivery_id`, `root_delivery_id` and `depth`.

**Statuses:** `queued → starting → running → completed | failed | interrupted | cancelled | waiting`, and `waiting → queued | cancelled`.
- `waiting` means the bot asked for a person: a takeover ([ADR 0056](0056-computer-takeover.md)) or a vault approval ([ADR 0055](0055-vault-sign-in.md)).
- Leaving `waiting` creates a **resume delivery** linked by `parent_delivery_id`, never a replay of the old turn.

### Threads

A bot holds several conversations at once, so a long task does not block a quick question. Each conversation is a **thread**, in a new table, `bot_threads`:

| Column | Meaning |
|---|---|
| `id`, `bot_id` | `t_…` id, and the bot the thread belongs to |
| `kind` | `main` (one per bot, created with it, never closed) or `task` |
| `title` | Shown in the UI; a person's first line, or the step or caller that opened it |
| `thread_key` | Optional: a stable name a workflow reuses (below); unique per bot among open threads |
| `opened_by_kind`, `opened_by_ref` | The origin that opened it (below) |
| `conversation_id` | The CLI's own conversation id, set after the thread's first turn |
| `status` | `open` or `closed` |
| `created_at`, `last_activity_at` | When it opened, and its last delivery |

- **Separate conversations.** Each thread is a separate CLI conversation, resumed by its own `conversation_id`. Threads never see each other's turns. They share the bot's home layer, workspace, memory scope and computer ([ADR 0051](0051-bots.md)).
- **Computers.** On the bot's computer, a thread sees and drives only the tabs it opened ([ADR 0054](0054-browser-tools.md)).
- **Who opens a thread:**
  - a person, on the Bots page or with `icaro bot send --thread new`;
  - another bot's `send_message` (below);
  - a workflow's `bot` step (below).

  A message without a thread goes to the bot's `main` thread.
- **Closing.**
  - A person can close a `task` thread.
  - A `task` thread with no delivery for `bots.thread_idle_close` (default 7 days) closes by itself.
  - The `main` thread never closes.
  - A closed thread takes no new messages and stays readable.

**Claiming.**
- **Per thread, one turn at a time.** At most one delivery per thread is `starting` or `running`.
- **Per bot, a thread limit.** At most `bots.max_threads` deliveries (default 2) are running across a bot's threads. Each running delivery is its own `docker exec` in the bot's one container. A delivery over the limit waits as `queued`.
- **Compare-and-set claim.** The bot's loop claims the oldest `queued` delivery of a thread that has none running, with a compare-and-set (`UPDATE … SET status = 'starting' WHERE id = ? AND status = 'queued'`) guarded by the thread and bot limits in the same transaction. A cancel or a second claim cannot double-start it.
- **No claims while blocked.** A `paused` or `archived` bot claims nothing. A bot over `bots.max_active` (containers) waits for a slot.

**Messages that arrive while a thread's turn runs** are not steered into it, because one CLI invocation takes one prompt (ADR 0035). When the turn ends, every queued message *of that thread from the same origin* is merged into its next turn, oldest first, as one prompt with each message marked. The merged deliveries are completed together, and the reply links all of them. Messages from different origins never merge, and messages of different threads never meet.

**Cancel and pause.**
- Cancelling a queued delivery is a compare-and-set to `cancelled`.
- Cancelling a running one stops its CLI process group and the computer's in-flight action, then records `cancelled`.
- Pausing a bot lets the running turns finish and claims nothing more.
- Queued deliveries are not reordered. A person cancels one and sends it again.

### Restart

On startup, every delivery left in `starting` or `running` becomes `interrupted`, with "the daemon restarted before this delivery finished".

- **Never retried automatically.** A browser click or a sign-in may already have reached a website.
- **The next turn is told.** The bot's next turn starts with a note that says how the previous delivery ended (completed, failed with its error, cancelled by a person, or interrupted) and that tools may not have finished. It tells the bot to check the page or files before repeating anything, and not to resume that request unless asked.
- **A person can Retry.** Retry posts the same message again as a new delivery.

### Origins decide authority, server-side

Every message records its origin, and the daemon enforces what each origin may do. The bot does not decide.

| Origin | Created by | Wrapped as untrusted data in the prompt | Vault use ([ADR 0055](0055-vault-sign-in.md)) | Can be the source of a `handoff` memory |
|---|---|---|---|---|
| `person` | The API, CLI, UI or desktop app (actor recorded) | No | Under the grant's rules | Yes |
| `bot:<id>` | Another bot's `send_message` | Yes | Only grants marked `unattended` | No |
| `workflow:<run>/<step>` | A `bot` step (below) | Yes | Only grants marked `unattended` | No |

Untrusted text is wrapped in an `<untrusted_data source="…">` envelope with a fixed notice, and any occurrence of the tag inside the text is neutralized. The envelope is a label, not a boundary. The boundaries are the bot's egress, its grants and its tools.

### Delegation between bots

The bot's MCP socket serves these tools. The caller's identity comes from the socket, never from arguments:

- `list_bots` returns other active bots' `name`, `display_name` and `description`, and nothing else.
- `send_message {bot, text, attachments?}` posts a message with origin `bot:<caller>`, linked to the caller's current delivery (`parent_delivery_id`, `root_delivery_id`, `depth + 1`). It returns the delivery id.
  - **One thread per chain.** The first message of a delegation chain (`root_delivery_id`) to a bot opens a new `task` thread there. Later messages of the same chain from the same caller continue that thread, so a request and its follow-ups share one conversation.
  - **Asynchronous only.** The reply does not come back in the same turn. It arrives later as a new message in the caller's thread that sent it, with `reply_to` set. A turn that waited for another bot could deadlock with a bot that waits for it, and would hold a thread slot while it waits.
  - **Attachments are copied.** They are copied from the caller's workspace into the callee's `workspace/inbox/<delivery>/` by the daemon: regular files only, size-capped, no symlinks.
- `interrupt {delivery}` cancels a delivery **only if the caller's deliveries started it** (same `root_delivery_id` and the caller as the origin). A bot cannot stop a person's request or another bot's own work.

**Brakes**, as for `call` steps:
- `bots.max_delegation_depth` (default 3);
- `bots.max_deliveries_per_root` (default 32);
- no message to self.

An over-limit `send_message` returns an error and posts nothing. **A delegated delivery that ends with an empty reply is recorded `failed`**, so a silent bot cannot stall a chain. That rule comes from OpenBot, where an empty turn stalled a whole team.

### Workflows reach bots through a `bot` step

Schedules and webhooks reach bots **only through workflows**. There is no second scheduler or webhook path. A new step form, `bot`, posts a message and waits for the reply:

```yaml
- id: reconcile
  bot:
    name: billing-bot
    thread: invoices          # optional: reuse the open thread with this key
    message: |
      Download yesterday's invoices from the vendor portal and
      put them in /workspace/invoices/${{ trigger.scheduled_at }}.
  timeout: 2h
```

- **Thread.**
  - Without `thread`, each attempt opens a new `task` thread, titled with the workflow and step.
  - With `thread: <key>`, the step continues the bot's open thread with that key, or opens it. A recurring job therefore keeps one conversation across runs.
  - The key is `<workflow>/<key>`, so two workflows never share a thread.
- **Enqueue.** The step enqueues the message with origin `workflow:<run>/<step>` and idempotency key `bot:<run>:<step>:<attempt>`, and books the delivery on the step run in one transaction, as a `call` step books its child.
- **Parking.** The run parks while the delivery is queued, running or waiting. It holds no run slot and no container, and the delivery's terminal transition wakes it, in the same transaction, as a child run wakes its caller (ADR 0038).
- **Outputs:**
  - `reply`: the bot's final message, capped;
  - `status`: `completed`, `failed`, `interrupted` or `cancelled`;
  - `delivery`: the delivery id.

  A delivery that does not end `completed` fails the step, and `retry` posts a new message.
- **Timeout.** The step's `timeout` is a deadline. When it passes, the delivery is cancelled and the step fails.
- **Untrusted text.** The rendered `message` may include trigger data, so the bot sees it as untrusted text. As with agent steps, validation warns when the message reads `trigger.*` in a workflow with an integration trigger.
- **Bot state.** A paused or archived bot fails the step at start, with the bot's status as the reason.

This keeps cron persistence, webhook verification and dedup, approvals before and after, concurrency policies and run lineage in one engine.

## Alternatives considered

- **A per-bot routine and webhook engine, as in OpenBot.**
  - Gains: simpler for one bot.
  - Against: it duplicates the scheduler, webhook verification, approvals and history that workflows already have.
- **Synchronous `ask_bot` inside a turn.**
  - Gains: natural for the model.
  - Against: it deadlocks with one turn per bot, and holds a container while waiting.
- **Steering new messages into a running turn.**
  - Gains: faster answers.
  - Against: the agent CLIs take one prompt per invocation. Merging queued messages gets most of the benefit.
- **LLM-routed group channels** (a lead bot's model picks who answers).
  - Gains: attractive for teams.
  - Against: it adds a model call outside a container, and its routing is nondeterministic. A channel can later be built on `send_message` and explicit mentions.
- **Re-running interrupted deliveries automatically.**
  - Gains: convenience.
  - Against: browser work has side effects, and the same reasoning made ADR 0035 refuse to retry interrupted turns.

## Consequences

- **Durable work.** Every unit of a bot's work has a durable record with its origin, status, lineage and reply. Restarts never lose or replay it.
- **Authority from the server.** Authority follows the origin, so text a webhook or a web page wrote never reaches the vault or memory with a person's standing.
- **New state:**
  - the tables `bot_threads`, `bot_messages` and `bot_deliveries`;
  - the step form `bot`, added to the schema (drift-tested against [the contract](../schemas/workflow.schema.json)), the validator, the API, the CLI and the run views;
  - config keys `bots.max_threads`, `bots.thread_idle_close`, `bots.max_delegation_depth` and `bots.max_deliveries_per_root`.
- **Delegation is asynchronous.** A bot that needs another bot's answer ends its turn and continues when the reply arrives.
- **Threads share files.** A bot's threads share its workspace, so two threads can edit the same file at once. The bot's instructions ask each thread to keep its scratch files under `/workspace/threads/<thread>/`. Nothing enforces it, because the threads are one agent's own work.
- **Implementation is [Phase 22](../phases/22-bots.md)**, together with ADR 0051.

## Settled questions

1. **Parallel threads, from v1.** A bot holds several threads, each its own CLI conversation. Up to `bots.max_threads` run at once, and within a thread, one turn at a time (see "Threads").
2. **Queued deliveries are cancelled, not reordered.** A person cancels one and sends it again.
3. **Transcript matching goes into spike S16.** S16 also tries OpenBot's trick of matching an interrupted turn against the CLI's transcript by a client message id. If it holds for both CLIs, a later change may mark such a delivery `completed`. Until then, it is `interrupted`.

## Amendment: the bot tools as built

Building `list_bots`, `send_message` and `interrupt` settled what "the caller's current delivery" means when every turn of a bot runs in one container, and what a chain does when a request ends without an answer.

- **A turn names itself, and is trusted no more than the bot's least trusted work.**
  - Each turn runs with `ICARO_TURN` set to its id. `icaro mcp` sends it as the `X-Icaro-Turn` header, reading it from its parent processes when the agent CLI clears the environment of its MCP servers.
  - Any process in the bot's container can send any turn id, so the header is a hint, never an identity. The daemon takes it only when it names one of the bot's running turns.
  - The call's input origin, which memory records as `input_origin` ([ADR 0051](0051-bots.md)), is `person` only when every delivery the bot is running came from a person. Otherwise it is an untrusted origin among them, the named turn's first. A turn that serves a person while another serves a webhook therefore writes memories marked `untrusted_input`.
  - A call that names no running turn counts as the bot itself (`bot:<id>`, untrusted). `send_message` and `interrupt` refuse it.
- **Lineage.** A message's parent is the delivery that named the caller's turn, and its root is that delivery's root. Its depth is one more than the deepest delivery of the turn.
  - Over `bots.max_delegation_depth`, the send is refused.
  - The per-root budget counts every delivery with that root, under a row lock on the root, so concurrent sends in one chain are counted one after another.
  - A paused or archived callee is refused, since a paused bot's queue would hold the chain.
- **One thread per chain and caller.** The callee's thread carries the key `bot:<caller>/<root>`. Once that thread closes, the key opens a new one.
- **Every end is answered, in the transaction that ends it.**
  - A delegated delivery can end in several ways: completed, failed, cancelled by a person or by `interrupt`, interrupted by a restart, closed with its thread, or ended by archiving or deleting its bot. In each case the daemon posts a new message to the caller's thread that asked, and wakes the caller. The message is the callee's reply when there is one, otherwise how the delivery ended.
  - Deliveries of one callee from one caller thread that ran as one turn get one answer.
  - An answer has `reply_to` set to the request and origin `bot:<callee>`, and is never answered in turn.
  - It keeps the request's depth, so it does not deepen the chain. It counts against the budget but is never refused by it, so no chain waits for an answer that was not posted.
  - A caller thread that has closed, or an archived caller, gets no answer.
  - Archiving a bot now cancels its queued deliveries, which answers the chains waiting on them.
- **An empty reply fails only a request.** An answer that ends with no reply completes.
- **Retry keeps an answer an answer.** It keeps the message's origin and `reply_to`. A bot's message also keeps that bot's name as its actor.
- **Attachments.**
  - At most 10 files, 16 MiB each and 32 MiB together, with distinct base names and no control characters.
  - They are read and written through `os.Root` and copied before the message is posted. If the post is refused, they are removed again.
  - The prompt lists them inside the untrusted-data envelope, since their names come from the caller.
- **A bot's MCP server is its own.** It serves the memory tools in the scope `bot:<id>` and the three bot tools. It has none of a coding session's other tools, such as the vault's. On a microVM profile, the relay serves the same server ([ADR 0048](0048-microvm-runtime.md)).

## Amendment: the `bot` step as built

Building the step settled a few details the decision left open.

- **Validation needs a known bot.** When the daemon validates a workflow, `bot.name` must name a bot that is not deleted, with a nearest-name hint. Offline validation has no bot list and skips the check. The message is at most 32 KiB and cannot read `secrets`, since it is stored in the bot's thread. A bot step takes none of `command`, `env`, `input`, `outputs` or `repository`.
- **Idempotent post.** A post under an idempotency key already used returns that key's delivery and books it on the step again. A restart between the post and the step's own row therefore finds the first delivery. A step row that never recorded its delivery posts again under the same key.
- **Every end wakes the run.** The transactions that end a delivery wake the run that waits on it. That covers a finished turn, a cancel, a restart's interruption, a closed thread, and an archived or deleted bot. A delivery that is gone because its bot was deleted fails the attempt.
- **Threads.** A thread a step opens is titled `<workflow> / <step>`, or `<workflow> / <key>` with a key. Once a keyed thread closes, the next run opens a new one with the same key. A unique index refuses two open threads with one key, so a concurrent open loses and posts again into the winner's thread. The message's actor is `run:<run>`.
- **`status` is `completed` whenever there are outputs.** Any other end fails the attempt, so dependents never read another status. How the delivery ended is in the step's error and log.
- **Deadline.** `timeout` is per attempt, with no default and no ceiling, as on a call step. Without it, the step waits as long as the delivery does. A bot paused after the post keeps the message queued until it resumes or someone cancels it.
- **The run's end cancels the delivery.** Cancelling a run, or its ending early while the step waits, cancels the step's delivery, which stops a running turn. The bot is not left working for a run that no longer reads the reply.

## Amendment: waiting and resuming as built

Building the takeover of [ADR 0056](0056-computer-takeover.md) settled how a delivery leaves `waiting`. It amends "Leaving `waiting` creates a resume delivery".

- **A turn parks when it ends with a handoff open.** A turn that ends completed or failed, after a takeover request was created during it for one of its deliveries, moves every delivery of the turn to `waiting` with the error `handoff`. The reply the turn left is linked and stays in the thread. Nobody is answered and no workflow step wakes. A request already returned while the turn ran resumes at once; one already cancelled or expired cancels the deliveries.
- **The same delivery resumes.** A person's return moves the parked deliveries back to `queued` (`waiting → queued`), each with `resume_message_id` naming one new message in the thread. That message's text is fixed ("The person returned control of the browser you handed them. Take a fresh snapshot to see what they did, then continue the request."), its actor is the person who returned control, and it carries the origin and `reply_to` of the message that started the turn. The resumed turn reads it unwrapped, since the daemon wrote it, but its calls keep that origin's trust, and an answer to another bot keeps the empty-reply rule. The delivery's id, lineage, step booking and callers stay what they were, so no new delivery is created and nothing needs re-linking. When it ends, its callers are answered and its step wakes, as for any end.
- **Cancelling a waiting delivery ends its request.** A person's cancel, the asking bot's `interrupt`, closing the thread or archiving the bot cancel a waiting delivery and end its takeover as `cancelled`. A workflow step's deadline, or its run's cancel, ends it as `expired`. Callers are answered with the reason. A turn interrupted or cancelled while its request was open ends the request as `cancelled`.
