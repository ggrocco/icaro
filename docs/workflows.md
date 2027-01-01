# Workflows

A workflow is a YAML DAG of steps that orchestrates sessions. It is not a general-purpose CI system. Each run gets one **run session** whose workspace every step shares ([ADR 0010](../blueprint/docs/adr/0010-run-sessions.md)). The contract is the published JSON Schema: `icaro schema` prints it, and so do `GET /api/v1/schema/workflow` and the MCP tool `get_workflow_schema`. Unknown fields are rejected.

```sh
icaro workflow validate file.yaml   # structured issues, nothing stored
icaro workflow apply file.yaml      # validate and store as a new version
icaro run NAME --wait               # start a manual run and stream its logs
```

## A first workflow

Code blocks marked `yaml workflow` in these docs are validated by the test suite, and their images must be pinned by digest.

```yaml workflow
version: 1
name: hello
description: Greet whoever the trigger names
triggers:
  - type: manual
steps:
  - id: greet
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    input:
      who: ${{ trigger.who }}
    command: |
      echo "hello $ICARO_INPUT_WHO"
      printf '{"greeting":"hello %s"}' "$ICARO_INPUT_WHO" > /icaro/output.json
    outputs:
      greeting: json:greeting
  - id: shout
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    needs: [greet]
    env:
      GREETING: ${{ steps.greet.outputs.greeting }}
    command: echo "$GREETING" | tr a-z A-Z
```

## Top-level fields

| Field | Meaning |
|---|---|
| `version` | Always `1` |
| `name` | `^[a-z][a-z0-9-]{2,62}$`; applying the same name stores a new version |
| `description` | Free text, at most 500 characters |
| `concurrency` | `allow` (default), `forbid`, `queue` or `replace`; see [Concurrency](#concurrency) |
| `concurrency_key` | Applies `concurrency` per key instead of per workflow, such as one run per issue; see [One run per issue](#one-run-per-issue) |
| `limits` | `runs_per_key`, a cap on runs per key in 24 hours, and `finally_timeout`; see [One run per issue](#one-run-per-issue) and [Finally steps](#finally-steps) |
| `env` | Environment for every step; values may use `${{ }}`, including `${{ secrets.NAME }}` |
| `triggers` | `type: manual`, `type: cron` with `cron:`, `type: call` (other workflows may [call it](#calling-workflows)), or an integration event; see [Integrations](integrations.md) |
| `checks` | Commit checks the daemon reports for the run to GitHub, GitLab or another integration with a reporter; see [Commit checks](#commit-checks) |
| `outputs` | Workflow outputs: a map from name to an expression over the steps' outputs, evaluated when a run succeeds. A [call step](#calling-workflows) that calls the workflow returns them. |
| `steps` | The DAG; at least one step |
| `finally` | Steps that run after the DAG, whatever its outcome; see [Finally steps](#finally-steps) |

## Steps

A step has an `id` (`^[a-z][a-z0-9-]{1,62}$`) and exactly one of eight forms.

- An **`image` step** runs a container. `command` runs as `/bin/sh -c <command>`; without it, the image's entrypoint runs.
- An **`agent` step** runs an agent CLI (Claude Code or Codex) headless, under a profile the operator allows; see [Agent steps](#agent-steps).
- A **`uses` step** calls an integration action, such as `uses: slack.post-message`, inside the daemon over HTTP. No container runs. `input` is checked against the action's typed inputs, and its outputs come from the manifest. Use `icaro integration show <name>` to list them.
- A **`call` step** runs another workflow as a child run, waits for it and returns its workflow outputs; see [Calling workflows](#calling-workflows).
- A **`bot` step** sends a message to a [bot](bots.md) and waits for its reply; see [Bot steps](#bot-steps).
- An **`approval` step** waits until a person approves or rejects it; see [Approvals and waits](#approvals-and-waits).
- A **`wait` step** waits for a duration, such as `wait: 2h`.
- An **`await` step** waits for an integration event that matches it, such as the CI result for a commit an earlier step pushed; see [Await steps](#await-steps).

Every form takes the same scheduling fields, except as noted:

| Field | Meaning |
|---|---|
| `needs` | Step ids that must finish first. Independent steps run in parallel, within the [parallelism limits](#parallelism). |
| `when` | A boolean expression; false records the step as `skipped`. It is evaluated once, after every need is final. |
| `retry` | 0–5 extra attempts. The backoff before attempt k+1 is 2s·2^(k−1), capped at 1 minute; a call step starts its next child, and a bot step posts its next message, at once. Not on approval, wait or await steps. |
| `timeout` | Per attempt, for example `90s`, `10m` or `1h`. The default and ceiling is `limits.timeout` (30m). Three forms read it differently, with no ceiling: on an approval step it is the decision deadline, on a call step a deadline for the child run, and on a bot step a deadline for the bot's reply. On an await step it is the required deadline for the event, at most `720h`; a wait step has none. |
| `repository` | `{ref, revision}`. The repository is fetched once per run into the repository cache, checked out as a clone of its own (so git works in the container, with `origin` set to the ref), and mounted at `/workspace` for this step and any other step of the run with the same ref and revision. Both fields may use `${{ }}` (for example `https://github.com/${{ trigger.repo }}.git`) with the same root and `needs` rules as other fields, but not `secrets`. A rendered value that is empty (ref), starts with `-`, contains whitespace or carries a secret fails the step before git runs. |
| `github` | Image steps. GitHub access through the relay, for named repositories with named permissions; see [GitHub access](#github-access). |
| `env` | Image and agent steps. Merged over the workflow `env`. |
| `input` | Inputs. Image steps receive them as `/icaro/input.json` and `ICARO_INPUT_<NAME>`; for `uses` steps they are the action's typed inputs. |
| `outputs` | Image and agent steps. A map from name to capture source; see below. |

A step runs only when each of its `needs` **succeeded** or was **skipped by its own `when`**. If a need failed, was cancelled, or did not run, the step is recorded as `skipped` with `not run: needs <id> <status>`, its dependents skip in turn, and the run fails. If the run fails before any step starts (its session, egress or workflow `env` could not be set up), every step is recorded as `skipped` with `not run: <run error>`, or as `cancelled` if the run was cancelled. The details are in [ADR 0013](../blueprint/docs/adr/0013-workflow-execution-semantics.md).

## The image-step contract

Any image works as a step; it needs to know nothing about Ícaro.

| Channel | Mechanism |
|---|---|
| Inputs | `ICARO_INPUT_<NAME>` environment variables plus `/icaro/input.json` (the step's resolved `input`) |
| Outputs | Write a JSON object (at most 1 MiB) to `/icaro/output.json`, then capture values with `outputs` |
| Files | `/workspace` is shared by every step of the run |
| Status | Exit code `0` means success |
| Logs | stdout and stderr, captured with secret values redacted |

Each container runs under the hardening baseline: non-root, no capabilities, `no-new-privileges`, a seccomp profile, a read-only root filesystem with a tmpfs `/tmp`, and pids/memory/CPU/open-file limits. Its network is the egress allowlist of the profile named by `workflows.profile` (default `workflow`, which allows nothing). A workflow cannot widen any of this; the operator changes it in the config.

### GitHub access

An image or agent step can reach GitHub as the [GitHub App](integrations.md#github-app) without holding a token ([ADR 0041](../blueprint/docs/adr/0041-github-app-mode.md)):

```yaml workflow
version: 1
name: bump-version
triggers:
  - type: manual
steps:
  - id: bump
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc # any image with git
    repository: { ref: "https://github.com/acme/app.git", revision: main }
    github:
      repositories: [acme/app]
      permissions: { contents: write }
      push: ["icaro/bump-${{ run.id }}"]
    command: |
      echo "$(date +%F)" > VERSION
      git -c user.name=icaro -c user.email=icaro@example.com commit -qam "Bump VERSION"
      git push https://github.com/acme/app.git "HEAD:refs/heads/icaro/bump-$ICARO_RUN_ID"
```

- `repositories` lists one to ten `owner/name` repositories. They may use `${{ }}`, such as `${{ trigger.repository }}`, but not `secrets`. Each value must still read `owner/name` once rendered, or the step fails before its container starts.
- `permissions` maps GitHub's repository permission names to `read` or `write`. It defaults to `contents: read`, and `metadata: read` is always added. A permission above the operator's ceiling, `integrations.github.step_permissions` (default `contents: read, metadata: read`), fails validation with the setting named. See [GitHub step access](integrations.md#github-step-access).
- `push` lists the branches the step may push to, and is required with `contents: write` ([ADR 0063 §7](../blueprint/docs/adr/0063-software-factory.md#7-pushing-from-an-agent-step)). Each entry is a branch name, or a prefix that ends in one `*` (`icaro/*` matches `icaro/x`, not `icaro/`), and may use `${{ }}` except `secrets`. A bare `*` is refused, and validation warns when an entry matches `main`, `master` or the step's `repository.revision`. The relay reads every push before it reaches GitHub. It refuses the whole push if any ref in it is outside the list, deletes a branch or touches a tag. git then shows `! [remote rejected] <ref> (<reason>)` for each ref.

The step gets the following, and no real token:

| Variable | Value |
|---|---|
| `GITHUB_TOKEN`, `GH_TOKEN` | A placeholder that works only through the relay, for this attempt of this step |
| `GITHUB_API_URL` | `http://icaro-egress:3129/github/api`, the relay's REST base: curl, Octokit (`baseUrl`) and most REST clients take it |
| `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_*`, `GIT_CONFIG_VALUE_*` | Rewrite `https://github.com/` to the relay for git, with the placeholder as the request's credential. Plain `git clone`, `fetch` and `push` of `https://github.com/OWNER/NAME.git` work unchanged. Values a step sets for these names are replaced. |

The relay accepts only REST paths under `/repos/{owner}/{repo}/…` and git's smart-HTTP endpoints, for the listed repositories. GraphQL is refused, so a command that uses it, such as `gh pr create`, fails. Use the REST call instead: `gh api repos/acme/app/pulls -f title=… -f head=… -f base=main`. gh needs its development host, routed by the egress proxy:

```sh
HTTP_PROXY=http://icaro-egress:3128 NO_PROXY= GH_HOST=github.localhost GH_ENTERPRISE_TOKEN="$GH_TOKEN" gh api repos/acme/app/issues
```

The token behind the placeholder is minted for each repository with exactly the step's permissions, and is revoked when the attempt ends. With `contents: write`, only git gets it. REST calls get a second token minted with `contents: read`, so the contents, refs and merge endpoints cannot write around the push list. After a daemon crash, it is revoked when the daemon starts again. Each request is written to the injection audit log with its run, step and attempt.

An agent step reaches GitHub through its agent profile's egress proxy, whose relay is on once the GitHub App is configured; its git and REST clients work the same way. The [software factory](factory.md) uses this: `factory-implement` lets its agent push to `icaro/issue-<n>` only.

**Pull requests from forks.** A step that checks out a pull request's head (`revision: ${{ trigger.head_sha }}`) runs code anyone with a fork could have written. Validation warns when such a step also asks for a write permission. Give it read access only, or check out the base branch.

### Output capture

| Form | Value |
|---|---|
| `json:<path>` | A value inside `/icaro/output.json`: `json:pr.url`, `json:items.0.id` or `json:items[0].id`. `json:$` is the whole document. The JSON type is kept. |
| `stdout` | The whole stdout, trimmed, capped at 1 MiB |
| `stdout:last-line` | The last non-empty stdout line |
| `file:<path>` | A regular file under `/workspace`, trimmed, capped at 1 MiB. Escaping the workspace, including through a symlink, or naming a directory, FIFO or device fails the step. |

Later steps read the values as `${{ steps.<id>.outputs.<name> }}`, but only from their `needs` ancestors and only outputs the step declares. Validation enforces both.

## Approvals and waits

An approval step stops the run until a person decides; a wait step stops it for a time. Neither runs a container.

```yaml workflow
version: 1
name: release
triggers:
  - type: manual
steps:
  - id: build
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: echo '{"tag":"v1.2.0"}' > /icaro/output.json
    outputs: {tag: "json:tag"}
  - id: review
    needs: [build]
    approval:
      message: "Release ${{ steps.build.outputs.tag }}?"
    timeout: 24h
  - id: soak
    needs: [review]
    wait: 30m
  - id: publish
    needs: [soak]
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    env:
      APPROVER: ${{ steps.review.outputs.approved_by }}
    command: echo "publishing, approved by $APPROVER"
```

- **Deciding.** `icaro runs approve RUN STEP [--comment TEXT]` approves; `icaro runs reject RUN STEP --comment WHY` rejects and needs a reason. The run page in the web UI has the same buttons, and `icaro runs logs RUN -f` prints the request when the run reaches it. Deciding needs a `write` token. The approver is recorded as the caller (`token:<name>`, or `token:local` on the daemon's socket).
- **Outcomes.** An approval outputs `approved_by` and `comment` to the steps after it. A rejection fails the step with `rejected by <who>: <comment>`, and the steps that need it are skipped. An approval left undecided past its `timeout` fails with `approval expired`; without a `timeout` it waits until it is decided or the run is cancelled. A decision is final.
- **Message.** `approval.message` (at most 2000 characters) may use `trigger.*`, `env`, `run`, `workflow` and the outputs of the step's `needs` ancestors, but not `secrets`: the message is shown to whoever can read runs. The default is `Approve step <id>?`.
- **Waits.** `wait` takes `s`, `m` or `h` units, at most `720h` (30 days). It ends on time even across a daemon restart: the step's start time is stored.
- **Parked runs.** While a run has only approval, wait and [await](#await-steps) steps left, its status is `waiting` and it holds no `workflows.max_runs` slot, so other runs go ahead. It still counts as active for its workflow's [concurrency](#concurrency) policy. A decision, the end of a wait, or `icaro runs cancel` resumes it. Steps that do not depend on a pending approval keep running while it waits.

## Await steps

An await step stops the run until an integration delivers an event that belongs to it ([ADR 0032](../blueprint/docs/adr/0032-await-event-steps.md)). Like an approval, it runs no container and holds no run slot while it waits.

```yaml workflow
version: 1
name: push-and-wait-for-ci
triggers:
  - type: manual
steps:
  - id: push
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: echo '{"sha":"6dcb09b5b57875f334f61aebed695e2e4193db5e"}' > /icaro/output.json
    outputs: {sha: "json:sha"}
  - id: ci
    needs: [push]
    await:
      integration: github
      event: check_suite.completed
      key: ${{ steps.push.outputs.sha }}
      match: event.head_sha
      filter: event.conclusion != 'neutral'
    timeout: 2h
  - id: report
    needs: [ci]
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    env:
      CONCLUSION: ${{ steps.ci.outputs.conclusion }}
    command: echo "CI finished with $CONCLUSION"
```

- **Correlation.** `integration` and `event` name an event a loaded manifest declares, as an integration trigger does. `key` is rendered once, when the step starts, from `trigger.*`, `env`, `run`, `workflow` and the outputs of the step's `needs` ancestors, but not `secrets`: the key is stored and shown. A key that renders empty fails the step. For each candidate event, `match` is evaluated over its payload under the root `event`; the event belongs to the step when the result, as a string, equals the key, and `filter` (optional) is true. `match` and `filter` may only read fields the event declares. Two runs of the same workflow waiting on the same kind of event are told apart by their keys; a workflow that wants any event writes the same constant on both sides.
- **Timing.** Every verified delivery's events are stored, so an event that arrives after the run started but before the step starts waiting (often caused by an earlier step, such as `push` above) still resumes it as soon as it starts. Events from before the run started never do. The first event that matches wins; later ones are ignored for that step.
- **Generic webhooks.** For `integration: webhook`, only deliveries on the workflow's own URL token count. Awaiting a generic webhook gives the workflow a token, shown by `icaro integration webhook-tokens`.
- **Outcomes.** A matched step outputs every field the event declares, as strings, plus `delivery_id`, so later steps read `${{ steps.ci.outputs.conclusion }}`. The payload is as untrusted as `trigger.*` in an integration-triggered run. `timeout` is required, at most `720h`, and not capped by `limits.timeout`. Past it the step fails with `no matching <integration>.<event> before <deadline>`, and the steps that need it are skipped, also when the daemon was stopped across the deadline. Cancelling the run records the step `cancelled`.
- **Watching.** `icaro runs get RUN` and the run page show each await step's event, rendered key, deadline and state, and `icaro runs logs RUN -f` says when the run starts waiting. Each delivery record lists the steps it resumed ([Integrations](integrations.md)).
- **Resolving by hand.** A provider can only deliver to a daemon it can reach, so `icaro workflow validate`, `apply` and `icaro doctor` warn when a workflow awaits an event and `daemon.public_url` is unset. On a laptop, resolve the step yourself: `icaro runs deliver RUN STEP --payload FILE`, where FILE (`-` for stdin) holds a JSON object of the event's declared fields, or the form on the run page. `key`, `match` and `filter` are not applied, the caller is recorded, and `delivery_id` is `manual:<id>`. It needs a `write` token, and no MCP tool can do it.

## Agent steps

An agent step gives a task to an agent CLI and lets it work in `/workspace`, under the operator's login and network policy ([ADR 0037](../blueprint/docs/adr/0037-agent-steps.md)). Its final answer is the built-in output `result`.

```yaml workflow
version: 1
name: pr-review
triggers:
  - type: manual
steps:
  - id: review
    repository:
      ref: ${{ trigger.repo }}
      revision: ${{ trigger.sha }}
    agent:
      profile: reviewer
      prompt: |
        Review the change in /workspace against main. Write the risks you
        find to /icaro/output.json as {"risks": "..."}.
      params:
        model: sonnet
        max_turns: 30
    outputs:
      risks: "json:risks"
    timeout: 20m
  - id: report
    needs: [review]
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    env:
      SUMMARY: ${{ steps.review.outputs.result }}
      RISKS: ${{ steps.review.outputs.risks }}
    command: echo "$SUMMARY" && echo "$RISKS"
```

- **Enabling a profile.** Agent steps are off until an operator lists the profiles workflows may use, in the config: `workflows: {agent_profiles: [reviewer]}`. A step without `profile` uses the first one. A workflow cannot pick any other profile: a profile decides whose login, egress allowlist and credentials the agent gets. `icaro config show` lists them; `icaro doctor` checks that each is signed in (or injects an API key), reaches its provider and has a recent enough CLI.
- **The harness is the profile's agent.** `params` are the CLI's declared knobs, checked by the validator: `model` and `max_turns` for Claude Code, `model` for Codex. There is no free-form flag list; a different invocation is an image step.
- **The prompt** may use `steps` (of `needs` ancestors), `trigger`, `env`, `run` and `workflow`, never `secrets`: it is stored with the run, shown in the UI and sent to the provider. Pass a secret the agent needs through `env`. The rendered prompt is fed to the CLI on stdin.
- **Outputs.** `result` is the agent's last message (at most 1 MiB). Other outputs are captured from `/icaro/output.json` or the workspace as on image steps, so tell the agent to write them.
- **Each attempt starts clean.** The step gets a fresh home layer over the profile's signed-in home, discarded when the attempt ends, so nothing it writes there reaches another step or run. `/workspace` keeps what a failed attempt wrote, as on image steps.
- **Network and credentials.** The step uses its profile's egress allowlist, not `workflows.profile`'s. With an `inject` profile the API key stays on the host: the CLI gets a placeholder token and the daemon's relay.
- **The image** is the profile's, resolved to a digest when the run starts and used by every attempt and agent step of that profile in the run, even if the tag moves. The run shows the digest.
- **Memory.** The step gets the memory MCP tools unless it sets `memory: false`. The daemon scopes them to the run's project, else the step's repository, else the workflow.
- **Failures.** An expired login fails the step with **Sign in required** and the `icaro login <profile>` command, without a retry. A usage limit or a CLI error fails the attempt, and `retry` runs it again from a fresh home. While a step of a profile runs, `icaro login <profile>` is refused.
- **Usage.** The tokens the CLI reports are recorded on the step, shown on the run page and counted by `icaro usage` (per run and step). An attempt that times out or is killed keeps the tokens its messages reported (Claude Code; Codex reports none until a turn completes). Subscription profiles show tokens only; `inject` profiles also show the CLI's cost, labelled an estimate.
- **Untrusted input.** A prompt that reads `trigger.*` in a workflow with an integration trigger carries text an outsider may have written, so prompt injection is the expected case. Validation warns, naming the profile, and suggests `untrusted` (below). The agent can still reach only its profile's allowlist, its workspace, its own home layer and its memory scope; it has no daemon API and no secrets you did not pass in `env`. Keep the profile's allowlist narrow and pass the agent only what it needs.

### Untrusted input

Put text from outside the workflow, such as an issue's title and body or a review comment, in `agent.untrusted` instead of the prompt ([ADR 0063](../blueprint/docs/adr/0063-software-factory.md)):

```yaml workflow
version: 1
name: plan-issue
triggers:
  - integration: github
    event: issues.labeled
    filter: trigger.label == 'icaro:triage' && trigger.sender_type != 'Bot'
steps:
  - id: comments
    uses: github.list-issue-comments
    input: { repo: "${{ trigger.repo }}", number: "${{ trigger.issue_number }}" }
  - id: plan
    needs: [comments]
    repository: { ref: "${{ trigger.repo }}" }
    agent:
      prompt: |
        Write an implementation plan for the issue below as Markdown.
        Do not change any files.
      untrusted:
        issue: "${{ trigger.title }}\n\n${{ trigger.body }}"
        comments: "${{ steps.comments.outputs.bodies }}"
```

- Each value is a template with the prompt's roots, never `secrets`. The engine renders it, cuts it to 64 KiB with a note, wraps it in an untrusted-data envelope labeled `<workflow>/<step>/<name>` (the one bots use, [ADR 0052](../blueprint/docs/adr/0052-bot-inbox-and-delegation.md)), and appends the envelopes after the prompt in name order, under a heading that says they are data.
- The step's log names each input and its size, not its text. The run page shows the whole prompt the agent got.
- The envelope gives the model a clear line between your instructions and outside text. It does not make injection impossible: the profile's allowlist, the step's permissions and the people who set the labels remain the boundaries.

## Calling workflows

A workflow with a `call` trigger can be run by another workflow's `call` step, as a child run ([ADR 0038](../blueprint/docs/adr/0038-call-workflow-steps.md)). A sequence written once, such as checking out and testing a repository, can then be called from many workflows, with its own approvals, retries, concurrency and history.

The callee declares the trigger and its outputs:

```yaml workflow
version: 1
name: run-tests
triggers:
  - type: call
  - type: manual
outputs:
  passed: ${{ steps.test.outputs.passed }}
steps:
  - id: test
    repository:
      ref: ${{ trigger.repo }}
      revision: ${{ trigger.sha }}
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: test -f /workspace/README.md && printf '{"passed":"yes"}' > /icaro/output.json
    outputs:
      passed: "json:passed"
```

A caller passes its `trigger.*` fields as `input`, and reads its outputs as the step's:

```yaml workflow
version: 1
name: release
triggers:
  - type: manual
steps:
  - id: test
    call:
      workflow: run-tests
      input:
        repo: ${{ trigger.repo }}
        sha: ${{ trigger.sha }}
    timeout: 1h
  - id: announce
    needs: [test]
    when: steps.test.outputs.passed == 'yes'
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: echo "release ${{ trigger.sha }} passed its tests"
```

- **Validation.** `workflow` is a literal name. The callee must exist and have a `call` trigger. `input` must supply every `trigger.*` field the callee reads (the ones `icaro run` would prompt for) and nothing it does not read, and it cannot read `secrets`: it is stored with the child run and shown wherever runs are. A child that needs a secret resolves its own `${{ secrets.* }}`. `${{ steps.<call>.outputs.<key> }}` must name one of the callee's `outputs`. `command`, `image`, `env`, `outputs` and `repository` are not allowed on a call step.
- **Cycles.** Saving a workflow fails when its calls, followed through the current versions of the workflows they call, lead back to it, with the path (`run-tests → release → run-tests`). Saving a callee also warns about what it would break in the workflows that call it, such as a dropped output or a new required input, naming each caller; `icaro workflow get NAME` lists the callers.
- **Running.** The child gets `trigger.*` from `input` and its own run session, workspace and profile; parent and child share nothing on disk. While the step waits, the caller is parked like a run on an approval: it holds no `workflows.max_runs` slot, so a chain of calls never deadlocks, even with `max_runs: 1`. The child's end wakes the caller. A child that succeeds succeeds the step with its outputs; a child that fails or is cancelled fails it, and `retry` starts a new child per attempt. Past the step's `timeout`, the child is cancelled and the step fails.
- **Concurrency.** The callee's [policy](#concurrency) applies to calls as to any trigger, except that `replace` acts as `queue`: a call never cancels a run another caller may be waiting on, and a `replace` run started another way waits for runs that callers wait on. With `forbid`, a call while the callee is active fails the step with the policy's reason.
- **Cancelling.** Cancelling a run, replacing it or deleting its workflow cancels its active child runs first, down the tree. Cancelling a child by hand fails only its caller's step; the caller's other branches keep running.
- **Re-runs.** `icaro runs rerun` of a caller calls the same callee versions the original run recorded, and starts a new tree.
- **Brakes.** Two config keys bound a tree of runs:

  | Key | Default | Caps |
  |---|---|---|
  | `workflows.max_call_depth` | `4` | How deep calls nest; a call past it fails the step and starts nothing |
  | `workflows.max_runs_per_root` | `64` | Runs in one tree, retries included; a call past it fails the step and starts nothing |

- **Seeing it.** `icaro runs get` shows a call step's child run (id, status, version) and, on a child, its caller and root. `icaro runs list --root ID` lists a tree, indented by depth. The run page links caller and child, and the run graph's call box opens the child's run. Logs stay per run: the call step's log records the enqueue, the child's id and its outcome.

## Bot steps

A `bot` step sends a message to a [bot](bots.md) and waits for its reply ([ADR 0052](../blueprint/docs/adr/0052-bot-inbox-and-delegation.md)). Use it for work that needs the bot's own memory, files and logins, such as a nightly task it keeps notes about:

```yaml workflow
version: 1
name: nightly-invoices
triggers:
  - type: cron
    cron: "15 6 * * *"
steps:
  - id: reconcile
    bot:
      name: billing
      thread: invoices
      message: |
        Reconcile yesterday's invoices against the bank export.
        Reply with the invoices that are still missing, one per line.
    timeout: 2h
  - id: report
    needs: [reconcile]
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    env:
      MISSING: ${{ steps.reconcile.outputs.reply }}
    command: printf '%s\n' "$MISSING"
```

- **Validation.** `name` must name an existing bot. `message` is required and at most 32 KiB. It may use `${{ }}` with the `steps`, `trigger`, `env`, `run` and `workflow` roots, but not `secrets`: it is stored in the bot's thread. `command`, `image`, `env`, `input`, `outputs` and `repository` are not allowed on a bot step. In a workflow with an integration trigger, a message that reads `trigger.*` gets a warning, since the bot acts on that text with its own tools and egress. Pass it only what the step needs.
- **Threads.** Without `thread`, each attempt opens a new task thread of the bot, titled `<workflow> / <step>`. With `thread: KEY` (lowercase letters, digits, `.`, `_` and `-`), every run's message goes to one thread keyed `<workflow>/<KEY>`, so the bot continues the same conversation from run to run. When that thread has been closed, the next message opens a new one with the same key.
- **Running.** The message is posted with the origin `workflow:<run>/<step>`. The bot reads it as untrusted data, like any text that is not yours ([Origins](bots.md#talk-to-a-bot)), and values of your secrets are redacted from it. The post and its record on the step are written in one transaction, under a key per attempt, so a daemon restart never posts a message twice. While the bot works, the run is parked as on a call step: it holds no `workflows.max_runs` slot. The delivery's end wakes it.
- **Outcome.** A delivery that completes succeeds the step, with three outputs: `reply`, the bot's reply with secret values redacted, at most 1 MiB; `status`, `completed`; and `delivery`, its id. A delivery that fails, is cancelled or is interrupted fails the attempt, and `retry` posts the message again as a new delivery. A bot that is paused, archived or gone fails the step when it starts.
- **Deadline.** `timeout` bounds the wait for the reply, per attempt, with no default and no ceiling. Past it, the delivery is cancelled, which stops a running turn, and the attempt fails. Without one, the step waits as long as the delivery does; `bots.turn_timeout` bounds each turn, but a message to a bot that is paused later waits in its queue until you resume or cancel it.
- **Cancelling.** Cancelling the run, or its ending for another reason while the step waits, cancels the delivery.
- **Seeing it.** `icaro runs get` shows the bot, the delivery and its status, and the command that prints its thread. The run page shows the same. The step's log records the post and how the delivery ended, and `icaro bot inbox <bot>` lists the message with `run:<run id>` under FROM.

## Commit checks

A `checks` block makes the daemon report the run's state to the commit it is about, the way CI servers do ([ADR 0061](../blueprint/docs/adr/0061-commit-checks.md)). Reporting is done by the daemon, outside the step graph, so a failed, cancelled or timed-out run still reports, and an approval or await shows as pending.

```yaml workflow
version: 1
name: pr-tests
triggers:
  - integration: github
    event: pull_request.synchronize
checks:
  - integration: github
    name: "icaro / ${{ workflow.name }}"
    target:
      repo: ${{ trigger.repo }}
      sha: ${{ trigger.head_sha }}
    steps: [test]
    summary: "${{ steps.test.outputs.report }}"
steps:
  - id: test
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: echo '{"report":"All 42 tests passed."}' > /icaro/output.json
    outputs: {report: "json:report"}
```

- **Where it reports.** `integration` names an integration whose manifest has a checks reporter, and `reporter` picks one when it has several; without it, the manifest's default is used. The bundled `github` manifest reports as check runs (`check-runs`) when its [GitHub App](integrations.md#github-app) is configured, and as commit statuses otherwise; `gitlab` reports as commit statuses. `target` gives the fields the reporter needs: `repo` and `sha` on GitHub, `project_id`, `sha` and optionally `ref` on GitLab. `icaro integration show NAME` lists a reporter's target fields.
- **What it reports.** The run gets one check named `name`, and each step listed in `steps` gets one more, named `<name> / <step id>`. The state follows the run: queued, running, waiting (an approval, await, call or bot step), succeeded, failed or cancelled. A step skipped by its own `when` reports skipped, and one skipped because a step it needs failed reports cancelled. The title says what happened ("Failed at test", "Running (1 of 3 steps done)"). The summary, for providers that show one, is a table of the steps followed by the workflow's `summary`, rendered when the run ends. Every text is secret-redacted. The check links to the run's page when `daemon.public_url` is set.
- **Rendering.** `name` and `target` are rendered when the run starts, from `trigger`, `env`, `run` and `workflow`. `summary` is rendered at the end and may also read `steps.*`, where a step that did not run reads as empty. No field may read `secrets`, or an `env` entry that does.
- **When it cannot report.** A target that renders empty, such as `trigger.head_sha` in a manual run, turns the check off; nothing is sent, and the reason is shown. A refused report is retried with backoff, honouring `Retry-After`, and never fails or delays the run. A restart re-sends the current state of every check that has not reached a final one. `icaro runs get RUN` and the run page show each check's state, why it is off, and the last failed report; `icaro doctor` warns about checks whose reports have failed for more than an hour.
- **Credentials.** Reports go through the integration's action executor, with its host-bound credential: the GitHub App (or, for commit statuses, a token that can write them), or a GitLab project access token with the `api` scope and the Developer role.
- **Annotations.** `annotations` is an expression, rendered when the run ends like `summary`, that gives a list of file annotations, or JSON text of one. Reporters that show them, such as GitHub check runs, place them on the lines of the diff; with others they are dropped and the run page says so. Each entry has a relative `path`, a `start_line`, an optional `end_line`, a `level` of `notice`, `warning` or `failure` (`info` and `error` are accepted too), a `message` and an optional `title`. Malformed entries and those past the reporter's maximum (1000 on GitHub) are dropped and listed in the summary.
- **Re-run.** `rerun: true` lets the provider's re-run button start the run again, with the same trigger and workflow version ([how GitHub's is checked](integrations.md#github-check-runs)). Only reporters that can receive the button's event allow it: today, GitHub check runs. A rerun repeats every side effect of the run, so validation warns when the workflow also has `github` actions that write.

```yaml workflow
version: 1
name: pr-lint
triggers:
  - integration: github
    event: pull_request.synchronize
checks:
  - integration: github
    name: "icaro / lint"
    target:
      repo: ${{ trigger.repo }}
      sha: ${{ trigger.head_sha }}
    annotations: "${{ fromJSON(steps.lint.outputs.annotations) }}"
    rerun: true
steps:
  - id: lint
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: >-
      echo '{"annotations":"[{\"path\":\"main.go\",\"start_line\":12,\"level\":\"warning\",\"message\":\"unused variable x\"}]"}' > /icaro/output.json
    outputs: {annotations: "json:annotations"}
```

## Expressions

`${{ … }}` is one small language shared with integration manifests ([ADR 0009](../blueprint/docs/adr/0009-expression-language.md)). Expressions are parsed when you validate, and a missing key is an error, never an empty string.

- **Roots:** `steps`, `trigger`, `env`, `secrets`, `run` (`run.id`), `workflow` (`workflow.name`, `workflow.version`). A `when` cannot read `secrets`: whether a step ran is visible to anyone who can see the run, so a condition on a secret would leak it a bit at a time.
- **Operators:** `== != < <= > >= && || !`, parentheses, literals (`'text'`, `"text"`, numbers, `true`, `false`, `null`) and indexing (`headers['x-github-event']`, `trigger.labels[0]`). There is no arithmetic.
- **Functions:** `contains startsWith endsWith lower upper trim length toJSON fromJSON join split format coalesce string number pluck without`, plus `has(ref)`. A missing key is an error, except in `has(ref)`, which is then false, and in `coalesce(...)`, which reads it as null: `coalesce(trigger.label, 'none')`. `pluck(list, field)` takes one field of each object in a list, and `without(a, b)` keeps the elements of `a` not in `b`; both read null as an empty list: `without(trigger.labels, trigger.previous_labels)`.
- **Templates:** a string that is exactly one `${{ }}` keeps the value's type, so `number: ${{ trigger.pr_number }}` passes a number. Mixed text renders values as strings, and objects as JSON.
- **Conditions** (`when`, trigger `filter`) must evaluate to a boolean. There is no truthiness.

```yaml workflow
version: 1
name: gated
triggers:
  - type: manual
steps:
  - id: check
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: |
      printf '{"changed": true}' > /icaro/output.json
    outputs:
      changed: json:changed
  - id: deploy
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    needs: [check]
    when: steps.check.outputs.changed == true && (!has(trigger.dry_run) || trigger.dry_run == false)
    command: echo deploying
```

### Keep untrusted text out of the shell

`trigger.*` values and step outputs can carry text that someone outside your team controls, such as a PR title or an issue body, and `command` is a shell script. **Never interpolate them into `command`.** Pass them through `env` and quote the variable:

```yaml
    env:
      TITLE: ${{ trigger.title }}
    command: |
      echo "reviewing: $TITLE"
```

Write multi-line commands, and any command that contains ` #`, as a block scalar (`|`). In a plain YAML scalar, ` #` starts a comment and silently truncates the command.

## Secrets

`${{ secrets.NAME }}` in `env` is resolved by the daemon at run time. Its value is never stored in the workflow, and it is redacted from logs and captured outputs. Create secrets with `icaro secret set NAME` (the value is read from stdin or a hidden prompt). A workflow that references a secret that does not exist fails validation, with a hint to create it. Integration credentials for `uses` steps are separate and host-bound: a secret with a host binding, or one named `<integration>.<name>` for an installed integration, cannot be interpolated, and the run fails if one is referenced anyway. Call the integration through its `uses:` actions; see [Integrations](integrations.md#credentials).

## Runs

- **Manual runs.** `icaro run NAME` takes the `trigger.*` payload from `--set key=value` (numbers, booleans and JSON are parsed), `--trigger-json` or `--trigger-file`. Fields the workflow reads outside `has()` are required, unless the read sits behind a `has()` check of the same field (`has(trigger.label) && trigger.label == 'bug'`, `!has(trigger.x) || trigger.x == 1`): the CLI prompts for missing ones (unless `--no-prompt`), and the API answers 400 with the list. `icaro workflow apply` prints them as `manual runs need: --set who=...`.
- **Watching.** `--wait` streams the logs and exits non-zero unless the run succeeds; with `--json` it prints only the final run, and the exit status is the same. `icaro workflow validate --json` likewise prints the issues and exits non-zero for an invalid file. `icaro runs get ID`, `icaro runs logs ID [STEP] [-f]` and `icaro runs cancel ID` inspect and stop runs, `icaro runs approve` / `reject` decide [approval steps](#approvals-and-waits), and `icaro runs deliver` resolves [await steps](#await-steps) by hand. Cancelling kills the step containers. `icaro runs rerun ID` runs a run again on the workflow version it used, with the same trigger payload, even after the workflow has changed.
- **Streaming API.** `GET /api/v1/runs/{id}/events?logs=1` is a Server-Sent Events stream with one stream per run. It sends a `snapshot` (with the log backlog), then `step` and `log` events, and finally `end`. The web UI uses it, so it never polls.
- **Restarts.** A step's container id is recorded before the container starts. After a daemon restart, a running step re-attaches to its container. If the container is gone, the attempt fails and `retry` decides. `uses` steps are therefore at-least-once across restarts.
- **Versions.** Every apply stores a version (`icaro workflow versions NAME [N]`), and a run always executes the version it was started with.
- **Deleting.** `icaro workflow delete NAME` cancels the workflow's queued, running and waiting runs. Its runs are kept, and so are the versions they executed, so their history stays readable.

## Concurrency

| Policy | While a run of the workflow is active… |
|---|---|
| `allow` (default) | Start another run |
| `forbid` | Skip the new run; webhook deliveries record the reason |
| `queue` | Wait until the active run finishes |
| `replace` | Cancel the active runs; the new run starts once they have stopped |

The policy is checked and the run created in one transaction, so concurrent triggers cannot both slip past `forbid`. Webhook and cron runs carry an idempotency key, so a retried delivery or a repeated cron tick never starts a second run.

### One run per issue

`concurrency_key` applies the policy among runs with the same rendered key, not the whole workflow, and `limits.runs_per_key` caps how many runs one key starts in 24 hours ([ADR 0063](../blueprint/docs/adr/0063-software-factory.md)):

```yaml workflow
version: 1
name: triage-issue
concurrency: forbid
concurrency_key: "${{ trigger.repo }}#${{ trigger.issue_number }}"
limits: { runs_per_key: 5 }
triggers:
  - integration: github
    event: issues.labeled
    filter: trigger.label == 'icaro:triage'
steps:
  - id: ack
    uses: github.create-issue-comment
    input: { repo: "${{ trigger.repo }}", number: "${{ trigger.issue_number }}", body: "Looking at it." }
```

- Labeling issue 7 twice in a second starts one run; issues 7 and 8 run side by side. `queue` and `replace` work per key the same way.
- The key is rendered when the run is enqueued, from `trigger`, `workflow` and workflow `env` values that read only those; never `secrets`, since it is stored and shown with the run. It is cut to 200 bytes. A key that renders empty covers the whole workflow, as without one.
- A run past `runs_per_key` is skipped, and the webhook delivery records why (`limits.runs_per_key: 5 runs of key "acme/app#7" in the last 24h0m0s`). The cap needs a `concurrency_key`; without `limits` there is no cap.
- `icaro runs list --key 'acme/app#7'` lists one key's runs; `icaro runs get` and the run page show a run's key.

## Finally steps

`finally` steps run once every step of the DAG is final, whatever the outcome: to label an issue blocked, comment with the run's id, or clean up after a failure.

```yaml workflow
version: 1
name: build-issue
triggers:
  - integration: github
    event: issues.labeled
    filter: trigger.label == 'icaro:build'
steps:
  - id: build
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: make build
finally:
  - id: blocked
    when: run.status != 'succeeded'
    uses: github.add-issue-labels
    input: { repo: "${{ trigger.repo }}", number: "${{ trigger.issue_number }}", labels: [icaro:blocked] }
  - id: comment
    needs: [blocked]
    when: run.status != 'succeeded'
    uses: github.create-issue-comment
    input:
      repo: "${{ trigger.repo }}"
      number: "${{ trigger.issue_number }}"
      body: "Run ${{ run.id }} ${{ run.status }}: build ${{ steps.build.status }}."
```

- `run.status` reads `running` in the DAG and the DAG's outcome in `finally`: `succeeded`, `failed` or `cancelled`. A finally step reads any step's `steps.<id>.status`; a step that did not run has no outputs, so read them with `has()` or `coalesce()`.
- Finally steps are `image` or `uses` steps. They `needs` only other finally steps, and no DAG step can read them. They form their own graph, with retries, timeouts and logs as usual, and are drawn after the DAG on the run page.
- **Outcome.** A failed finally step fails a run whose DAG succeeded. A failed or cancelled run keeps its status.
- **Cancel.** Cancelling a run stops its DAG, then runs `finally` within `limits.finally_timeout` (default `5m`, at most `1h`). Cancelling it again stops `finally` too.
- **Restarts.** A daemon restart re-attaches to finally steps like any other. Commit checks report the run's state once `finally` is done.

## Recovering failed steps

`recover` lets an agent look at a failed step before it fails for good, fix what it can in the workspace, and decide whether the step runs again:

```yaml workflow
version: 1
name: test-with-recovery
triggers:
  - type: manual
steps:
  - id: test
    repository: { ref: "${{ trigger.repo }}" }
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: make test
    retry: 1
    recover:
      max: 2
      prompt: |
        Flaky network tests may be retried as they are.
        Never change a test to make it pass.
  - id: report
    needs: [test]
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: echo "passed after ${{ run.recoveries }} recoveries"
```

- **When.** Once `retry` is spent and the last attempt failed. Not on cancel, shutdown, or a failure that no retry can fix (an expired login). Only on `image`, `uses` and `agent` steps of the DAG.
- **What runs.** One headless turn of an agent profile, `recover.profile` or the first of `workflows.agent_profiles`, in the step's workspace, with the step's `timeout`. It gets built-in instructions, your `prompt`, and, inside an untrusted-data envelope, the failure: the step, its error and the end of its log (64 KiB, redacted). It gets no memory, no workflow env and no secrets.
- **What it decides.** It writes `{"decision": "retry", "note": "…"}` or `"fail"` to `/icaro/output.json`. `retry` gives the step one more attempt; anything else, no decision, or a recovery that fails, fails the step with the reason recorded.
- **What the retry knows.** `run.recovery_note` is the last note (empty before any) and `run.recoveries` how many recoveries ran. An agent step also gets the note as untrusted input named `recovery`.
- **Bounds.** `max` (1 to 3, default 1) recoveries per step. The decision is recorded on the step before it is acted on, so a restart never asks twice. The recovery's tokens count on the step.
- **Where to look.** `icaro runs get` lists each recovery with its decision, note and log (`icaro runs logs RUN STEP --attempt 1001`), and the run page shows them on the step.

## Parallelism

Three config keys bound how much runs at once. A workflow cannot change them.

| Key | Default | Caps |
|---|---|---|
| `workflows.concurrency` | `4` | Step containers and actions running at once, across all runs |
| `workflows.max_runs` | `0` (= `workflows.concurrency`) | Runs executing at once; further runs wait in the queue |
| `workflows.run_parallelism` | `0` (no extra cap) | Parallel steps within one run, so one wide DAG cannot take every slot |

```yaml
workflows:
  concurrency: 8
  max_runs: 4
  run_parallelism: 2
```

## Scheduling

```yaml workflow
version: 1
name: nightly
concurrency: forbid
triggers:
  - type: cron
    cron: "15 3 * * *"
  - type: manual
steps:
  - id: sweep
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    command: echo "sweeping"
```

Cron expressions have five fields (minute, hour, day of month, month, day of week) or use an `@daily`-style descriptor. A cron run's `trigger` holds only `scheduled_at`, `fired_at` (RFC 3339) and `late` (fired more than a minute after its time), so a workflow with a cron trigger can read other `trigger.*` fields only behind `has()`; validation rejects it otherwise. The scheduler persists each trigger's next fire time. A fire missed while the daemon was down runs **once** on restart, however many ticks were missed. `icaro schedules` lists the triggers with their next fire times.

## More examples

[`examples/`](../examples/) has a parallel DAG with outputs and `when` (`dag.yaml`), the greeting above (`hello.yaml`), and a cron workflow (`nightly.yaml`).
