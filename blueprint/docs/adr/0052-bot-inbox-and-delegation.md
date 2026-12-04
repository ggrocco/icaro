# ADR 0052 — Bot inbox: durable deliveries, origins, delegation and workflow triggers

**Status:** Proposed.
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
  - `id`, `bot_id`, `body`, `attachments_json` (workspace paths), `reply_to`, `created_at`;
  - its **origin**: `origin_kind`, `origin_ref`, `actor`.
- **`bot_deliveries`**: one per message the bot must act on, with:
  - `id`, `message_id`, `bot_id` and `status`;
  - `claimed_at`, `started_at` and `finished_at`;
  - `error`, `reply_message_id` and the CLI's turn id;
  - the lineage `parent_delivery_id`, `root_delivery_id` and `depth`.

**Statuses:** `queued → starting → running → completed | failed | interrupted | cancelled | waiting`, and `waiting → queued | cancelled`.
- `waiting` means the bot asked for a person: a takeover ([ADR 0056](0056-computer-takeover.md)) or a vault approval ([ADR 0055](0055-vault-sign-in.md)).
- Leaving `waiting` creates a **resume delivery** linked by `parent_delivery_id`, never a replay of the old turn.

**Claiming.**
- **One running delivery per bot.** At most one delivery per bot is `starting` or `running`; per-bot threads that run in parallel are left to the open questions.
- **Compare-and-set claim.** The bot's loop claims the oldest `queued` delivery with a compare-and-set (`UPDATE … SET status = 'starting' WHERE id = ? AND status = 'queued'`), so a cancel or a second claim cannot double-start it.
- **No claims while blocked.** A `paused` or `archived` bot claims nothing. A bot over `bots.max_active` waits for a slot.

**Messages that arrive while a turn runs** are not steered into it, because one CLI invocation takes one prompt (ADR 0035). When the turn ends, every queued message *from the same origin* is merged into the next turn, oldest first, as one prompt with each message marked. The merged deliveries are completed together, and the reply links all of them. Messages from different origins never merge.

**Cancel and pause.**
- Cancelling a queued delivery is a compare-and-set to `cancelled`.
- Cancelling a running one stops its CLI process group and the computer's in-flight action, then records `cancelled`.
- Pausing a bot lets the running turn finish and claims nothing more.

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
  - **Asynchronous only.** The reply does not come back in the same turn. It arrives later as a new message to the caller, with `reply_to` set. A bot that waits inside a turn for a bot that waits for it would deadlock, because each bot runs one turn at a time.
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
    message: |
      Download yesterday's invoices from the vendor portal and
      put them in /workspace/invoices/${{ trigger.scheduled_at }}.
  timeout: 2h
```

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
  - the tables `bot_messages` and `bot_deliveries`;
  - the step form `bot`, added to the schema (drift-tested against [the contract](../schemas/workflow.schema.json)), the validator, the API, the CLI and the run views;
  - config keys `bots.max_delegation_depth` and `bots.max_deliveries_per_root`.
- **Delegation is asynchronous.** A bot that needs another bot's answer ends its turn and continues when the reply arrives.
- **Implementation is [Phase 22](../phases/22-bots.md)**, together with ADR 0051.

## Open questions

1. Should a bot get parallel threads, each with its own CLI conversation, so a long task does not block quick questions? That needs per-thread conversation ids and a per-bot task limit.
2. Should a person be able to reorder queued deliveries, or only cancel them?
3. Should spike S16 also try OpenBot's trick of matching an interrupted turn against the CLI's transcript by a client message id, to mark it `completed` instead of `interrupted`?
