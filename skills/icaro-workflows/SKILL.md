---
name: icaro-workflows
description: Author, validate, run and debug Ícaro workflows through the icaro MCP server. Use when asked to automate something with Ícaro, create or change a workflow, react to GitHub/GitLab/Slack/Jira/Linear/Sentry/Datadog events, or figure out why a workflow run failed.
---

# Authoring Ícaro workflows

Ícaro workflows are YAML DAGs of steps. Each step is an `image` step (a
container), an `agent` step (an agent CLI such as Claude Code does a task
under an operator-approved profile), a `uses` step (an integration action
the daemon runs over HTTP), a `call` step (another workflow runs as a
child run and returns its outputs), a `bot` step (a message to a
persistent bot, whose reply is the step's output), an `approval` step (a
person approves or rejects), a `wait` step (a pause, such as `wait: 2h`) or an `await`
step (a matching integration event, such as CI finishing on a commit). You work through the `icaro` MCP server's tools; the
schema and the validator are the source of truth, not your memory.

## The loop

1. **Fetch the contract.** Call `get_workflow_schema`, then
   `list_integrations`. For every action you plan to use, call
   `get_integration` and read its typed inputs and outputs. Never write
   fields from memory: unknown fields are rejected.
2. **Check secrets.** Call `list_secrets` (names and host bindings only).
   If a step needs a secret or an integration credential that is missing,
   stop and ask the human to create it (`icaro secret set NAME` or
   `icaro credential add <integration>`). Never ask for the value and
   never put a secret value in a workflow.
3. **Draft, then validate until clean.** Call `validate_workflow` with
   your YAML. Each issue has a JSON Pointer `path`, a `message` and often
   a `hint` ("did you mean …?"). Fix exactly what the path points at and
   validate again. Do not save a workflow with issues.
4. **Create and run small.** Call `create_workflow` (or `update_workflow`
   for an existing one), then `run_workflow` with a small `trigger`
   payload. Manual runs must supply every `trigger.*` field the workflow
   references. Read only the fields `get_integration` lists for the
   event (a cron run provides only `scheduled_at`, `fired_at` and
   `late`).
5. **Debug with `get_run`.** It returns status, per-step outputs and a
   size-capped log tail. Fix the workflow and repeat from step 3.

You cannot delete workflows or runs; that is for humans.

## Shape of a workflow

```yaml
version: 1
name: review-pr                 # ^[a-z][a-z0-9-]{2,62}$
description: Comment on new PRs
concurrency: queue              # forbid | queue | replace | allow
env:
  STAGE: ci
triggers:
  - integration: github
    event: pull_request.opened
    filter: trigger.base_ref == 'main'
  - type: manual
steps:
  - id: checks
    image: mirror.gcr.io/library/alpine:3.24
    repository:
      ref: "https://github.com/${{ trigger.repo }}.git"
      revision: "${{ trigger.head_sha }}"
    command: |
      ./scripts/check.sh > /icaro/out.txt
      printf '{"ok":true}' > /icaro/output.json
    outputs:
      ok: json:ok
    timeout: 10m
    retry: 1
  - id: comment
    needs: [checks]
    when: steps.checks.outputs.ok == true
    uses: github.create-issue-comment
    input:
      repo: "${{ trigger.repo }}"
      number: "${{ trigger.pr_number }}"
      body: "Checks passed for ${{ trigger.head_sha }}"
```

## Rules the validator enforces

- A step has exactly one of `image`, `agent`, `uses`, `call`, `bot`,
  `approval`, `wait` or `await`. `command` is for image steps only; `env` and `outputs` are for
  image and agent steps; a `uses` step's outputs come from the action, a
  `call` step's from the called workflow, and a `bot` step's are `reply`,
  `status` and `delivery`.
- **Reuse before you copy.** Before writing a sequence of steps another
  workflow already has (checkout and test, deploy and wait for health,
  post a summary), call `list_workflows`: one with `callable: true` can be
  called. Write `call: {workflow: <name>, input: {...}}`: the input must
  supply exactly its required `trigger_fields` (from `get_workflow`),
  cannot read `secrets`, and the step's outputs are its `outputs`
  (`${{ steps.<id>.outputs.<name> }}`). The name is literal; a call that
  would loop back (`a → b → a`) is refused. The step takes `retry` (a new
  child per attempt) and an optional `timeout` that cancels the child;
  not `command`, `env`, `outputs` or `repository`. The child's logs stay
  with the child: `get_run` on a call step names it.
- **Write workflows meant to be called** with a `- type: call` trigger and
  top-level `outputs` that expose what callers need
  (`outputs: {passed: "${{ steps.test.outputs.passed }}"}`). Saving one
  can warn that a caller would break (a dropped output, a new required
  input): tell the human which callers to update next.
- **Report to the commit with `checks`, not a status step.** A step that
  sets a commit status is skipped when an earlier step fails. Instead add a
  top-level `checks: [{integration: github, name: "icaro / ${{ workflow.name }}",
  target: {repo: "${{ trigger.repo }}", sha: "${{ trigger.head_sha }}"}}]`
  (GitLab: `target: {project_id, sha, ref}`); the daemon reports every state,
  failures and cancellations included. `steps: [ids]` adds a check per step,
  and `summary` (rendered at the end, may read `steps`) adds Markdown. No
  field may read `secrets`.
- **Bot steps.** A bot is a persistent agent that a person created
  (`icaro bot create`); no tool creates one, and the validator names the
  bots that exist. Write `bot: {name: <bot>, message: "..."}`, and add
  `thread: <key>` to keep one conversation with the bot across runs. The
  message may read `steps`, `trigger`, `env`, `run` and `workflow`, never
  `secrets`, and the bot treats it as untrusted text. The reply is the
  output `reply`: pass it to a later step through `env`, never inside
  `command`. `timeout` is a deadline that cancels the message; `retry`
  posts it again. Not `command`, `env`, `input`, `outputs` or
  `repository`.
- **Agent steps.** Before writing one, call `list_agent_profiles`: it
  lists the profiles the operator allows (`workflows.agent_profiles`, the
  first is the default) and each one's params. If it is empty, agent steps
  are off; ask the human to list a profile, and do not work around it with
  an image step that runs an agent CLI. Write
  `agent: {profile: <name>, prompt: "...", params: {...}}`, using only the
  listed params. The prompt may read `steps`, `trigger`, `env`, `run` and
  `workflow`, never `secrets`: pass a secret the agent needs through the
  step's `env`. Its final answer is the output `result`; declare other
  outputs as `json:<path>` from `/icaro/output.json` and tell the agent to
  write that file. A `validate_workflow` warning about trigger data means
  the prompt carries text an outsider may have written; keep it, but say so
  to the human.
- `approval: {message: "..."}` outputs `approved_by` and `comment`; its
  `timeout` is the decision deadline, and the message cannot read secrets.
  A rejection or an expired deadline fails the step. `wait` takes a
  duration up to `720h` and has no outputs. None of them takes `retry`.
- `await: {integration, event, key, match, filter}` waits for an event
  the integration declares (`get_integration` lists them). `key` is
  rendered when the step starts, from `trigger`, `env`, `run`, `workflow`
  and `needs` ancestors' outputs, never `secrets`; `match` (and the
  optional `filter`) read the payload under `event`, and the event
  belongs to the step when `match` equals the key. `timeout` is required
  (at most `720h`). Its outputs are the event's fields plus
  `delivery_id`. Events since the run started count, so an event an
  earlier step caused is not missed.
- **You cannot deliver.** No tool resolves an await step by hand; when
  `get_run` shows one `waiting`, tell the human its key and the
  `deliver_with` command.
- **You cannot approve.** No tool decides an approval: that is the point
  of the step. When `get_run` shows a step `waiting` with an `approval`,
  tell the human its message and the `decide_with` command.
- `${{ steps.<id>.outputs.<key> }}` may reference only steps listed
  (transitively) in `needs`, and only declared outputs.
- `when` and `filter` are boolean expressions: `== != < <= > >= && || !`,
  literals, references, and the functions `contains startsWith endsWith
  lower upper trim length toJSON fromJSON join split format coalesce
  string number pluck without has`. A missing key is an error; guard optional fields
  with `has(trigger.x)`.
- `${{ secrets.NAME }}` is resolved by the daemon and redacted from logs
  and outputs. It cannot read an integration credential (a host-bound
  secret, or `<integration>.<name>`): call the integration through its
  `uses:` actions instead. A `when` cannot read secrets at all.
- **Never interpolate `trigger.*` or step outputs straight into `command`.**
  They can carry text an outsider controls (a PR title, an issue body),
  and the command is a shell script. Pass them through `env` and quote the
  variable instead:

  ```yaml
  env:
    TITLE: ${{ trigger.title }}
  command: |
    echo "reviewing: $TITLE"
  ```
- Write multi-line or `#`-containing commands as a block scalar (`|`): in
  plain YAML ` #` starts a comment and silently truncates the command.
- Image steps read `/icaro/input.json` (the step's `input`) and
  `ICARO_INPUT_<NAME>`, write `/icaro/output.json` (a JSON object, at most
  1 MiB), share `/workspace` with the other steps of the run, and succeed
  with exit code 0. Output captures: `json:<dot.path>`, `stdout`,
  `stdout:last-line`, `file:<path under /workspace>`.
- Image steps run under the operator's workflow profile, whose egress
  allowlist decides what the container can reach. If a step needs a host
  that is not allowed, ask the human to add it to the profile; you cannot
  widen it from the workflow.
