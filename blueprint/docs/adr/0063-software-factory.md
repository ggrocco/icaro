# ADR 0063 — Software factory: issues and labels drive agent workflows on GitHub and GitLab

**Status:** Accepted. Open questions settled for [Phase 28](../phases/28-software-factory.md):
- `limits.runs_per_key` has no default: a workflow without it has no cap, and the shipped factory workflows set 5;
- the daemon does not ignore events sent by the configured GitHub App; payloads carry `sender_type`, and each trigger's `filter` decides;
- a failed `finally` step fails a run whose main graph succeeded;
- `finally` steps run after a user cancel, within `limits.finally_timeout`, and a second cancel stops them.

Relations:
- Extends [ADR 0007](0007-integration-manifests.md) and [ADR 0015](0015-manifest-schema-webhook-pipeline.md): the bundled `github` and `gitlab` manifests gain issue and review events and label, pull-request and merge-request actions. Manifests still execute no code.
- Amends [ADR 0009](0009-expression-language.md): two list functions, `pluck` and `without`.
- Amends [ADR 0013](0013-workflow-execution-semantics.md): a workflow gains `concurrency_key`, `limits.runs_per_key` and `finally` steps, and a step gains `recover`, an agent that decides whether a failed step is retried.
- Amends [ADR 0037](0037-agent-steps.md): an agent step gains `untrusted`, text the engine wraps in the untrusted-data envelope of `internal/origin`.
- Extends [ADR 0041](0041-github-app-mode.md) (Phase 18 Part C, step access): the `github` step field is allowed on agent steps, gains `push`, a list of branches the relay lets the step push to, and gives `contents: write` to git only.
- Uses [ADR 0061](0061-commit-checks.md) unchanged: the pull requests the factory opens get commit checks like any other.

## Context

People want to use Ícaro as a **software factory**: issues in GitHub or GitLab are the backlog, labels say what should happen next, and Ícaro's agents do the work. Someone files an issue and labels it; an agent reads the code and proposes a plan as a comment; a person approves it by changing the label; an agent implements it on a branch and opens a pull request; reviewers comment, and an agent answers the review. People stay in the tracker they already use. They never have to open Ícaro to move work along.

Most of the parts exist:
- **Triggers:** verified, deduplicated webhooks with `filter` ([ADR 0015](0015-manifest-schema-webhook-pipeline.md)), and `issue_comment.created` on GitHub and `note.created` on GitLab.
- **Work:** `agent` steps run a profile's agent CLI headless, one container per attempt, under the profile's egress allowlist and credential injection ([ADR 0037](0037-agent-steps.md)). A step's `repository` checks out code.
- **Feedback:** `create-issue-comment` on GitHub, and commit checks on pull and merge requests ([ADR 0061](0061-commit-checks.md)).
- **Auth:** GitHub App mode mints installation tokens per action call ([ADR 0041](0041-github-app-mode.md)).

What is missing:
1. **Issue events.** `github.yaml` has no `issues.*` events and `gitlab.yaml` has no issue events at all, so a label cannot start a workflow. There are no review events either.
2. **Actions.** No action adds or removes labels, creates a label, or opens a pull or merge request.
3. **One run per issue.** `concurrency` applies to the whole workflow. A factory wants issues to run in parallel but one run per issue at a time. Without that, two quick label changes start two agents on the same issue.
4. **Reacting to failure.** A failed step is retried blindly (`retry`) or fails; nothing can look at why it failed, fix the cause and try again.
5. **Reporting failure.** A step runs only when its `needs` succeeded (ADR 0013), so a workflow cannot set an `icaro:blocked` label or comment when its agent step fails. Commit checks report on a commit, but before a pull request exists there is no commit to report to.
6. **Pushing code.** An agent step cannot push a branch. Step access through the relay (Phase 18 Part C) is designed but unbuilt, waits on spike S13, and is for image steps only. Nothing limits which branches a step may push to.
7. **Untrusted text.** Issue bodies and comments are written by anyone who can open an issue. Validation warns when an agent prompt reads `trigger.*`, but gives the author no way to mark that text as data.
8. **Runaway loops.** A workflow that changes a label can trigger itself, or another workflow, again. Each run spends tokens.

## Decision

### 1. Labels are the state machine; the tracker is the source of truth

Ícaro keeps no table of work items. An issue's stage is its labels, which people and the factory both change, and which everyone can see. The labels are a convention that the shipped workflows use, not a daemon feature:

```text
             icaro:triage          icaro:plan-review        icaro:ready          icaro:in-progress        icaro:review
issue ──► (agent writes a plan) ──► (a person reads it) ──► (a person approves) ──► (agent implements) ──► (PR open; agent answers reviews) ──► merged
                                                                                        │
                                                                                        └──► icaro:blocked (the run failed; a person decides)
```

- **People move the work past every gate.** Adding `icaro:ready` approves the plan. The factory moves an issue forward only inside one run (from `icaro:ready` to `icaro:in-progress` to `icaro:review`). It never sets a label that starts the next stage without a person.
- **Each stage is its own workflow**, started by a label event with a `filter`. Small workflows are retried, edited and reasoned about on their own.
- **Labels are already permission-checked.** GitHub lets only people with triage access or more change labels, and GitLab only members with at least the Planner (or Reporter) role. A label trigger therefore starts work only for people the repository trusts. Comments are not: anyone can comment, so a comment command checks the author first (§2, §9).
- **The tracker is GitHub or GitLab first.** Jira and Linear can use the same pattern later through their own manifests, but their issues are not tied to the repository, so they are out of scope here.

### 2. Events and actions in the bundled manifests

**GitHub** (`github.yaml`), every payload with `installation_id`, `sender` and `sender_type` (`User` or `Bot`):
- `issues.opened`, `issues.labeled`, `issues.unlabeled`, `issues.closed`: `repo`, `issue_number`, `title`, `body`, `author`, `author_association`, `label` (the label added or removed, else empty), `labels` (names, through `pluck`), `state`, `url`.
- `pull_request_review.submitted`: `repo`, `pr_number`, `review_id`, `review_state` (`approved`, `changes_requested`, `commented`), `review_body`, `reviewer`, `author_association`, `head_ref`, `head_sha`, `head_repo`, `base_repo`, `url`.
- `issue_comment.created` gains `author_association`, and `pull_request.*` gains `head_repo` and `base_repo`. Both are additions.
- Actions: `add-issue-labels`, `remove-issue-label` (`expect_status` includes `404`, so removing a label that is gone succeeds), `create-label` (`422` for an existing label succeeds), `create-pull-request` (`title`, `head`, `base`, `body`, `draft`; outputs `number`, `url`), `get-issue` and `list-issue-comments` (outputs as JSON), `list-pull-request-review-comments`. Each has its `app.permissions` (`issues: write`, `pull_requests: write`, or read).

**GitLab** (`gitlab.yaml`):
- `issue.opened` and `issue.updated`: `project`, `project_id`, `issue_iid`, `title`, `description`, `author`, `labels`, `previous_labels`, `labels_added`, `labels_removed`, `state`, `url`. GitLab sends label changes as `changes.labels.previous` and `changes.labels.current`, lists of objects, so the payload uses `pluck(…, 'title')` and `without(…)`.
- `note.issue`: a note on an issue, with the issue's iid.
- Actions: `update-issue-labels` (one `PUT` with `add_labels` and `remove_labels`), `create-issue-note`, `create-label`, `create-merge-request`, `get-issue` (the issue's title, description and labels, which a note or a call does not carry), `get-project-member` (the author's access level, for comment commands, since GitLab notes do not carry it).

**Expressions.** Two pure functions join the allow-list: `pluck(list, field)` returns each element's `field`, and `without(a, b)` returns the elements of `a` not in `b`. Both work only on values already in the expression. The `FuzzParse` targets of `internal/expr` and `internal/integration` cover them.

### 3. One run per issue: `concurrency_key` and `limits.runs_per_key`

```yaml
concurrency: forbid
concurrency_key: "${{ trigger.repo }}#${{ trigger.issue_number }}"
limits:
  runs_per_key: 5        # runs started per key in 24 hours
```

- `concurrency_key` is rendered at enqueue, from `trigger`, `env` and `workflow` only, never `secrets`. It is at most 200 characters. The workflow's `concurrency` policy (`allow`, `forbid`, `queue`, `replace`) then applies only among runs of the workflow with the same key. An unset or empty key keeps today's behaviour: the policy covers the whole workflow.
- `limits.runs_per_key` caps how many runs one key starts in 24 hours. It has no default; unset means no cap. An enqueue past the cap is skipped with that reason, like a `forbid` skip, and the delivery record shows it. It stops a label loop or a stuck retry from spending tokens all day.
- The policy check, the cap and the insert stay one transaction (ADR 0013), with `runs.concurrency_key` stored and indexed in both dialects.

### 4. `finally` steps

```yaml
finally:
  - id: blocked
    uses: github.add-issue-labels
    when: run.status != 'succeeded'
    input: { repo: "${{ trigger.repo }}", number: "${{ trigger.issue_number }}", labels: [icaro:blocked] }
```

- `finally` is a list of steps that run once every step of the main graph is in a final state, whatever the outcome. `run.status` reads the main graph's outcome (`succeeded`, `failed` or `cancelled`), and `steps.*` reads its steps. A step that did not run has a status (`skipped` or `cancelled`) but no outputs, so a `finally` step reads its outputs with `has()` or `coalesce()`.
- A `finally` step is a `uses` or `image` step. It may `needs` other `finally` steps only. It cannot park (`approval`, `wait`, `await`, `call`, `bot`) and cannot be an `agent` step: cleanup must not wait on people or spend tokens.
- **Cancel.** After a user cancel, the main graph's steps are stopped, then `finally` runs, bounded by `limits.finally_timeout` (default 5 minutes). A second cancel stops `finally` too.
- **Outcome.** A `finally` step that fails makes a run whose main graph succeeded `failed`: a success nobody was told about is a failure. A run that already failed stays failed.
- Restart re-attach, retries, logs and commit checks work as for other steps. Checks report the run's state once `finally` is done.

This is what [ADR 0061](0061-commit-checks.md) chose not to add for reporting to a commit. That reason holds: reporting a run's state is still the daemon's job. `finally` is for side effects the workflow owns, such as labels and comments on an issue.

### 5. Recovery: an agent decides before a step fails

```yaml
- id: test
  image: ghcr.io/acme/ci@sha256:…
  command: make test
  retry: 1
  recover:
    profile: claude
    max: 2                       # recoveries per step run (1 to 3, default 1)
    prompt: |                    # optional, added to the built-in instructions
      Flaky network tests may be retried as they are. Never change a test to make it pass.
```

A step whose last attempt fails is not failed yet when it has `recover`. The engine first runs a **recovery**: one headless turn of the named agent profile, like an `agent` step, that reads why the step failed and decides what happens next.

- **What it sees.** The built-in instructions, the workflow's `prompt` if any, and, as untrusted input (§6): the step's definition as rendered, the error, the last 64 KiB of the failed attempt's log, its attempt number and the notes of earlier recoveries of this step run. Step output can be written by anything the step ran, so none of it is trusted.
- **What it can change.** It runs in the run's workspace, with the step's checkout writable, under its profile's egress allowlist and home layer, as an agent step does. It can fix a file, a config or a cache before a retry. It gets no `github` access, no secrets and no workflow tools, so it cannot push, merge or change the workflow.
- **What it decides.** It writes `/icaro/output.json` with `decision` (`retry` or `fail`) and `note` (Markdown, at most 4 KiB). `retry` gives the step one more attempt; `fail` lets it fail as it would have. A missing or malformed file, a recovery that fails, times out, or needs a sign-in, all count as `fail`, with the reason on the step.
- **What the retry knows.** The next attempt reads `run.recovery_note` (empty on the first attempt) and `run.recoveries`. An agent step also gets the note as untrusted input named `recovery`, so it can act on "the build failed because X; I changed Y".
- **Bounds.** At most `max` recoveries per step run, each within the step's `timeout`. A recovered attempt can still fail and be recovered again until `max` is spent. A cancelled run, a daemon shutdown and a pause are never recovered. The recovery's tokens count on the step in `icaro usage`.
- **Where it is allowed.** On `image`, `uses` and `agent` steps of the main graph. Not on pause steps (`approval`, `wait`, `await`, `call`, `bot`), whose failures are decisions or timeouts, and not on `finally` steps. `recover.profile` must be in `workflows.agent_profiles`, as for agent steps.
- **Restart.** The step run records each recovery (attempt, decision, note, the attempt number its log is kept under) before acting on it. A recovery in flight when the daemon stops is run again from the start after the restart, and counts once.
- **Visibility.** The run page, `get_run` and `icaro runs get` show each recovery with its decision, note and log. A step that passed after a recovery shows that it was recovered.

`retry` repeats a step blindly; `recover` asks first, and can change something before trying again. `finally` (§4) still runs after the main graph, whatever the recoveries decided.

### 6. Untrusted input in agent steps

```yaml
- id: plan
  agent:
    profile: claude
    prompt: |
      Write an implementation plan for the issue below. Do not change any files.
    untrusted:
      issue: "${{ trigger.title }}\n\n${{ trigger.body }}"
      comments: "${{ steps.comments.outputs.bodies }}"
```

- `untrusted` maps a name to a template with the same roots as `prompt`. The engine renders each value, cuts it to 64 KiB with a note, wraps it with `origin.Wrap` (source `<workflow>/<step>/<name>`), and adds the wrapped values after the prompt, in key order, under a fixed heading that says they are data.
- The warning about `trigger.*` in an agent prompt (ADR 0037) is not raised for references inside `untrusted`. It is still raised for references in `prompt`, with a hint that names `untrusted`.
- This does not make prompt injection impossible. It gives the model a clear line between the workflow's instructions and outside text, as bots already do ([ADR 0052](0052-bot-inbox-and-delegation.md)). The real limits are still the profile's egress allowlist, the step's GitHub permissions (§7) and the human gates (§1).

### 7. Pushing from an agent step

Phase 18 Part C gives image steps scoped GitHub access through the injection relay, without a token in the container. The factory needs it on agent steps, with a tighter limit on writes:

```yaml
- id: implement
  agent: { profile: claude, prompt: "…" }
  repository: { ref: "${{ trigger.repo }}" }
  github:
    repositories: ["${{ trigger.repo }}"]
    permissions: { contents: write }
    push: ["icaro/issue-${{ trigger.issue_number }}"]
```

- **`github` is allowed on agent steps.** The pull-request guard of ADR 0041 applies unchanged.
- **`push` is required when `contents: write` is asked.** It lists branch names, rendered at step start, each with at most one trailing `*`. Validation refuses a pattern that is only `*` and warns when it matches the repository's default branch name.
- **`contents: write` reaches git only.** The relay mints two tokens for the step: one with `contents: write` for git smart HTTP, and one without it for the REST API. The contents, refs and merge endpoints cannot write, so `push` cannot be bypassed through the API.
- **The relay reads the push.** On `git-receive-pack`, it parses the pkt-line command list before the pack and refuses the whole push, with a receive-pack error the client shows, if any command:
  - updates a ref outside `refs/heads/<push>`;
  - deletes a ref;
  - creates or updates a tag.

  The whole push fails, not only the refused commands, so a push never lands half-checked. The relay also refuses what it cannot check: a compressed body (GitHub would decompress it, and act on commands the relay never read), a signed push (`push-cert`), and more than 1 MiB or 1,000 commands before the pack. A body that is only a flush packet is git's probe before a large push; it updates nothing and is forwarded. Ref names must pass git's `check-ref-format` rules before they are matched, and a `*` entry matches a branch with at least one more character, so `icaro/*` does not allow `icaro/`.

  A fuzz target, `FuzzReceivePackCommands` in `internal/inject`, covers the parser.
- **Force pushes** cannot be told apart from ordinary pushes without the object graph. The branches are the factory's own, so the docs recommend a GitHub ruleset that protects the default and release branches as a second line.
- The pull request is opened by the `create-pull-request` action after the step, not by the agent. The step needs no `pull_requests` permission, and the pull request's body comes from the step's `result`, which a person reads before merging.
- **GitLab steps get no push access** in this ADR. GitLab has no installation tokens, and a relay target for project access tokens needs its own amendment to [ADR 0028](0028-credential-injection.md). Until then, a GitLab factory runs triage and planning only.

### 8. Brakes

- **Self-triggering.** Every payload carries `sender` and `sender_type`. The shipped workflows filter on `trigger.sender_type != 'Bot'` for every gate a person must pass, so the factory's own label changes never open a gate. The daemon does not ignore the App's own events: a hidden rule would surprise a workflow that wants them.
- **Cost.** `limits.runs_per_key` (§3), the agent step's `max_turns` param and step `timeout` bound one issue. `sessions.max_active` bounds the whole daemon. `icaro usage` counts tokens per run and step.
- **No automatic retries of a stage.** Inside a run, `recover` (§5) may retry a step up to its `max`. A failed run sets `icaro:blocked` in `finally`. A person relabels the issue or comments `/icaro retry` to run it again.
- **Merging stays with people.** No shipped workflow merges, approves a pull request, or closes an issue. "Closes #N" in the pull request's body closes the issue when a person merges it.

### 9. The factory workflows

Ícaro ships them as examples under `examples/factory/`, validated by `hack/docscheck` and documented in `docs/factory.md`. They move to the workflow library when [ADR 0033](0033-workflow-library.md) is accepted. Each sets `concurrency: forbid` and a `concurrency_key` for its issue or pull request:

| Workflow | Trigger | Does |
|---|---|---|
| `factory-setup` | manual, input `repo` | Creates the `icaro:*` labels with `create-label` |
| `factory-plan` | `issues.labeled` with `icaro:triage`, from a person; or a `call` from `factory-command` | Swaps `icaro:triage` for `icaro:in-progress`, fetches the issue and its comments, runs a read-only agent step over the checkout with them in `untrusted`, posts the plan as a comment, and sets `icaro:plan-review` |
| `factory-implement` | `issues.labeled` with `icaro:ready`, from a person; or a `call` from `factory-command` | Swaps `icaro:plan-review` for `icaro:in-progress`, runs an agent step with the issue, the plan comment and `push: [icaro/issue-<n>]`, opens a pull request against the repository's default branch (`default_branch` in the event) whose body says `Closes #<n>`, and sets `icaro:review` |
| `factory-review` | `pull_request_review.submitted` with `changes_requested`, on a head branch `icaro/issue-*` from the same repository | Runs an agent step with the review and its comments in `untrusted`, pushes to the same branch, and comments with a summary |
| `factory-command` | `issue_comment.created` that is `/icaro plan` or `/icaro retry`, from an `OWNER`, `MEMBER` or `COLLABORATOR` | Removes `icaro:blocked` and calls the stage's workflow with a `call` step. A label the App set would come from a `Bot`, which the stages' triggers ignore, so the command starts the stage itself. `/icaro retry` implements again while the issue has `icaro:ready`, and plans again otherwise |

On GitLab, `gitlab-plan` and `gitlab-command` do the same for planning. A GitLab note carries no author role, so `gitlab-command` asks `get-project-member` and acts only for Developers and above, and `gitlab-plan` reads the issue with `get-issue`, because neither a note nor a call carries its text.

Each workflow has a `finally` step that sets `icaro:blocked` and comments with a link to the run when it does not succeed. The link needs `daemon.public_url`; without one, the comment names the run id.

`factory-review` matches the head branch with `split(trigger.head_ref, 'icaro/issue-')[0] == ''`, since the expression language has no prefix test. The stages' step timeouts (up to an hour, two for `factory-command`'s call of `factory-implement`) are above the default `limits.timeout` of 30 minutes, so the setup raises it.

Webhooks need the daemon to be reachable. On a laptop without `daemon.public_url`, the factory needs a tunnel. Validation already warns about this for integration triggers.

## Alternatives considered

- **One long run per issue, with `await` steps between stages.** A run would plan, await `issues.labeled` for `icaro:ready` with the issue as its key, implement, then await the review. It gives one run per issue with its whole history. It was rejected as the shipped design because runs would stay parked for days, up to the 720-hour `await` limit; an edited workflow would not reach runs already in flight; and retrying one stage would mean rerunning all of them. It remains possible with this ADR's parts, and `docs/factory.md` shows it.
- **Approvals in Ícaro instead of labels.** `approval` steps are decided only by people over the API, CLI and UI ([ADR 0030](0030-approval-wait-steps.md)). The factory's users live in the tracker. A label that only repository members can set is a gate they already use, so the daemon need not decide an approval from an outside event.
- **Bots as the factory's workers.** A bot ([ADR 0051](0051-bots.md)) keeps a conversation and memory across issues. Bots have no worktree and no repository write path, though, and one bot would serialize the backlog. Agent steps are the unit of work. A `bot` step can still answer questions in an issue thread later.
- **A `work_items` table in the daemon.** It would let the daemon show the backlog and enforce stages itself, but it would be a second copy of the tracker's state that drifts as soon as a person changes a label. The tracker stays the source of truth.
- **The daemon pushes the agent's commits after the step**, so the agent container never holds push rights at all. That would need host-side git over a repository an agent just wrote to, which is a new attack surface on the host, and the step still needs GitHub API reads. One relay path for all of a step's GitHub access is easier to audit.
- **Polling the tracker on a cron** instead of webhooks, for laptops. A poll needs fan-out (one run per issue found) and dedupe that triggers already have. It is deferred until a design for fan-out exists.

## Deferred

- **GitLab push access** for steps: a relay target for project access tokens, in its own amendment to ADR 0028.
- **Polling triggers** for daemons without a public URL.
- **Several agents competing on one issue** (two implementations, a person picks one). It needs fan-out and a way to compare results.
- **Jira and Linear as the tracker**, with the repository named in a field of the issue.
- **Merging or approving** by the factory. Not planned: it would let the factory review its own work.

## Consequences

- An issue moves from triage to a reviewed pull request through labels that people set in their tracker, with Ícaro's agents doing the work in hardened containers. No one has to open Ícaro unless a run fails.
- Implementing needs Phase 18 Part C, so spike S13 now gates the factory too. Planning and triage work without it, on GitHub and GitLab.
- The workflow schema gains `concurrency_key`, `limits.runs_per_key`, `finally`, a step's `recover` and the agent step's `untrusted`. The `github` step field gains `push`. The manifests gain events and actions. Both schemas, their published copies, the drift tests and the `FuzzParse` targets change together.
- The store gains `runs.concurrency_key` in both dialects, and step runs record their recoveries. Whether a step is in `finally` comes from the run's workflow version.
- The relay's `git-receive-pack` parser is security-boundary code ([03-security](../03-security.md)) and is reviewed as such.
- Prompt injection through issue text is reduced, not removed. The egress allowlist, the step's GitHub permissions, the push limit and the human gates are the boundaries that hold if the model follows injected text.
- Implementation is [Phase 28](../phases/28-software-factory.md).
