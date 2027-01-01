# Phase 28 — Software factory

**Objective:** issues and labels in GitHub and GitLab drive agent workflows: a label starts a stage, an agent plans or implements, people approve by changing labels, and the factory opens a pull request for review, as proposed in [ADR 0063](../adr/0063-software-factory.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. ADR 0063 is **accepted**; its open questions are settled there:

- `limits.runs_per_key` has no default (no cap unless set);
- the daemon does not ignore events sent by the configured GitHub App; triggers filter on `sender_type`;
- a failed `finally` step fails a run whose main graph succeeded;
- `finally` runs after a user cancel, within `limits.finally_timeout`.

A change to any of them is made in the ADR first, then here.

The phase is built in four parts, each with its own exit:
- **Part A**, events, actions and expressions, needs only [Phase 3](03-workflow-integrations.md), and can ship alone.
- **Part B**, the engine (`concurrency_key`, `limits.runs_per_key`, `finally`, `recover`, `untrusted`), needs [Phase 16](16-agent-steps.md).
- **Part C**, pushing from agent steps, needs [Phase 18](18-github-app.md) Part C, and so spike S13.
- **Part D**, the factory workflows and their docs, needs A and B for planning and C for implementing.

## Deliverables

### Part A — events, actions and expressions

- [x] **Expressions.** `pluck(list, field)` and `without(a, b)` in `internal/expr`, allow-listed and pure, with errors for a non-list argument. The `FuzzParse` target of `internal/expr` covers them. [ADR 0009](../adr/0009-expression-language.md) gets a note that names them.
- [x] **GitHub events.** In `github.yaml`:
  - `issues.opened`, `issues.labeled`, `issues.unlabeled`, `issues.closed`;
  - `pull_request_review.submitted`;
  - `sender_type` in every event payload, `author_association` in `issue_comment.created`, `head_repo` and `base_repo` in `pull_request.*`.

  The fields are those of ADR 0063 §2. Payload fixtures for each event, including App deliveries and a labeled event with several labels.
- [x] **GitHub actions.** `add-issue-labels`, `remove-issue-label`, `create-label`, `create-pull-request`, `get-issue`, `list-issue-comments` and `list-pull-request-review-comments`, each with `auth: [app, token]`, its least `app.permissions` and its `expect_status` (`404` succeeds for `remove-issue-label`, `422` for `create-label`). Request fixtures for each.
- [x] **GitLab events.** In `gitlab.yaml`: `issue.opened`, `issue.updated` (with `labels`, `previous_labels`, `labels_added`, `labels_removed`) and `note.issue`. Fixtures include an update that adds one label and removes another, and an update that changes no label.
- [x] **GitLab actions.** `update-issue-labels`, `create-issue-note`, `create-label`, `create-merge-request` and `get-project-member`, with request fixtures.
- [x] **App permissions.** The App Manifest flow of Phase 18 Part B picks up the new actions' permissions and the `issues` and `pull_request_review` events, so a new App gets them; `icaro doctor` warns when an existing App lacks `issues: write`.
- [x] **Docs.** `docs/integrations.md` lists the new events and actions. Spike S8's note covers them: fixtures are documented payloads, not live captures.

### Part B — engine

- [x] **Contract.** `concurrency_key`, `limits.runs_per_key`, `limits.finally_timeout` and `finally` on the workflow, `recover` on steps, and `untrusted` on agent steps, in the spec types in `internal/workflow`. Regenerate `schema/workflow.schema.json` with `go generate ./...`, and update the [blueprint contract](../schemas/workflow.schema.json) so the drift test passes.
- [x] **Validation,** with JSON Pointers and nearest-match hints:
  - `concurrency_key` reads only `trigger`, `env` and `workflow`, never `secrets`;
  - `limits.runs_per_key` is a positive integer; `limits.finally_timeout` is a duration of at most 1 hour;
  - `finally` steps are `uses` or `image` steps, `needs` only other `finally` steps, and ids are unique across both lists;
  - `finally` steps may read `run.status` and any main step's `steps.*`; main steps cannot read `finally` steps;
  - `recover` is only on `image`, `uses` and `agent` steps of the main graph; its `profile` is in `workflows.agent_profiles` with a nearest-match hint; `max` is 1 to 3; its `prompt` reads the same roots as an agent prompt, never `secrets`;
  - `untrusted` is only on agent steps, its names are identifiers, and its templates follow the rules for `prompt`;
  - the `trigger.*` warning of ADR 0037 is not raised for references inside `untrusted`, and its hint names `untrusted`.
- [x] **Store.** A migration in both dialects adds `runs.concurrency_key`, with an index on workflow, key and creation time. Whether a step is in `finally` comes from the run's workflow version. Tests pass on SQLite and Postgres.
- [x] **Enqueue.** The service renders `concurrency_key` at enqueue. The policy check, the `runs_per_key` count over the last 24 hours and the insert are one transaction. A skip records its reason on the run request and on the delivery. An empty key keeps the workflow-wide policy.
- [x] **`finally`.** In `internal/workflow/engine`:
  - `finally` starts once every main step is in a final state, with `run.status` set from the main graph;
  - after a user cancel it runs within `limits.finally_timeout`, and a second cancel stops it;
  - a failed `finally` step settles the run as ADR 0063 settles;
  - re-attach after a daemon restart, during the main graph and during `finally`, works as for other steps;
  - the commit-checks reporter ([ADR 0061](../adr/0061-commit-checks.md)) sends the run's final state after `finally`.
- [x] **Recovery.** When the last attempt of a step with `recover` fails (not on cancel, shutdown or pause), the engine records a recovery on the step run, runs one agent turn in the run's workspace with the built-in instructions, the workflow's prompt and the failure as untrusted input, and reads `decision` and `note` from `/icaro/output.json`. `retry` gives one more attempt with `run.recovery_note` and `run.recoveries` set (and the note as untrusted input on an agent step); anything else fails the step with the reason. At most `max` recoveries per step run; a recovery interrupted by a restart runs again and counts once. A migration in both dialects records recoveries.
- [x] **`untrusted`.** The engine renders each value, cuts it to 64 KiB with a note, wraps it with `origin.Wrap`, and appends the wrapped values to `/icaro/prompt.md` in key order under the fixed heading. The step's log shows the names and sizes, not the text.
- [x] **Clients.** `get_run`, `icaro runs get` and the web UI's run page show the concurrency key, a skip's reason, each recovery's decision, note and log, and the `finally` steps after the main graph. The run graph draws `finally` apart. The form editor offers the key, `limits.runs_per_key`, `recover` and `untrusted`; `finally` steps are edited in YAML. `icaro runs` gains `--key` to filter by concurrency key. `go run ./hack/gendocs` regenerates `docs/cli.md`.
- [x] **Docs.** `docs/workflows.md`: sections on per-key concurrency, `finally` steps, recovery and untrusted input, each with an example in a ```` ```yaml workflow ```` block. [Architecture §6](../01-architecture.md#6-workflow-engine) and ADR 0013 get notes that point to ADR 0063.

### Part C — pushing from agent steps

- [x] **Contract.** The `github` step field of Phase 18 Part C is allowed on agent steps and gains `push`. Regenerate both schemas.
- [x] **Validation.**
  - `push` is required when `permissions` has `contents: write`, and refused without it;
  - each entry renders to a branch name with at most one trailing `*`; an entry that is only `*` is an error;
  - a warning when an entry matches the repository's default branch name, when known (`main`, `master`, or the `repository` ref's default).
- [x] **Relay.** In `internal/inject`, for a step with `push`:
  - git smart HTTP gets a token with the step's permissions; the REST API gets one minted without `contents: write`;
  - `git-receive-pack` request bodies are read up to the end of the command list; a command that updates a ref outside `refs/heads/<push>`, deletes a ref, or touches `refs/tags/` refuses the whole push with a receive-pack error report, and the pack is not forwarded;
  - every refused push is logged per step with the refs it named.

  `FuzzReceivePackCommands` covers the command-list parser; its crashers go under `testdata/fuzz/`.

  *Done. `internal/inject/receivepack.go` reads the command list (`ReadReceivePack`), checks it against the step's push list (`PushPolicy`) and builds the refusal git shows (`RefusalReport`); the relay's `github` target runs it before it mints a token, and answers 403 to a push with no list, a compressed or signed push, or one that asked for no report. The branch-pattern rules live in the leaf `internal/gitref`, shared with validation. Git's token and the REST API's are stored apart (`step_github_tokens.scope`, migration 00043). Agent steps get the grant after their session starts, under their own profile's relay; recovery turns get none. A run's checkout is now a local clone of the repository cache, not a worktree, so git works inside the step's container.*
- [x] **Security doc.** [Security](../03-security.md) lists the push limit and the git/API token split with the relay's other rules.

### Part D — the factory

- [x] **Workflows.** `examples/factory/` holds `factory-setup`, `factory-plan`, `factory-implement`, `factory-review` and `factory-command`, as ADR 0063 §9 describes. Each has `concurrency: forbid`, a `concurrency_key`, `limits.runs_per_key`, and a `finally` step that sets `icaro:blocked` and comments with the run's link or id. Every gate a person must pass filters on `trigger.sender_type != 'Bot'`. `hack/docscheck` validates them. *Done; `hack/docscheck` resolves the `call` steps against the other examples. `factory-command` calls the stage's workflow instead of setting its label, which the stage would ignore as a `Bot` change, and calls `factory-implement` for `/icaro retry` while the issue has `icaro:ready`. The github manifest gains `default_branch` on issue, comment and review events, the pull request's base. `factory-review` takes only reviews on the repository's own `icaro/issue-*` branches, matched with `split` since the expression language has no prefix test.*
- [x] **GitLab.** `examples/factory/gitlab-plan.yaml` runs the planning stage on GitLab with `issue.updated` and `labels_added`; `factory-command`'s GitLab variant checks the author with `get-project-member`. *Done: `gitlab-command` asks `get-project-member` and calls `gitlab-plan` for Developers and above. A note carries no title or description, so `gitlab-plan` reads the issue with a new `gitlab.get-issue` action.*
- [x] **Docs.** `docs/factory.md`:
  - the label convention and its diagram;
  - setup: the GitHub App, its permissions and events, `daemon.public_url` or a tunnel, `factory-setup`, the agent profile's egress allowlist;
  - a ruleset that protects the default and release branches;
  - what untrusted input means for an issue's text, and what the human gates protect;
  - the `await`-based variant, with one long run per issue, in a ```` ```yaml workflow ```` block;
  - GitLab: what works (planning) and what waits (pushing).
- [x] **README.** The README mentions the factory and links `docs/factory.md`.
- [x] **E2E.** A test in `hack/e2e` with a fake GitHub (webhooks in, REST and git smart HTTP out, through the real relay) and a fake agent CLI drives an issue from `icaro:triage` to an open pull request. *Done: `TestFactoryIssueToPullRequest` in `hack/e2e/factory_test.go` applies the real `factory-plan` and `factory-implement` over a fake GitHub served over TLS; the fake agent's push to `main` is refused and its branch push lands. It found that a run's worktree checkout had no usable git inside the container, and that the factory's timeouts need `limits.timeout` raised.*

## Acceptance criteria

- [ ] Labeling an issue `icaro:triage` on a real repository posts a plan comment and sets `icaro:plan-review`; changing it to `icaro:ready` opens a pull request from `icaro/issue-<n>` whose body says `Closes #<n>`, and sets `icaro:review`. The same planning stage on GitLab posts a note and sets the label.
- [ ] Adding `icaro:ready` twice within a second starts one run, and two different issues labeled at the same time run in parallel.
- [ ] A sixth run for the same issue within 24 hours, with `limits.runs_per_key: 5`, is skipped, and its delivery shows why.
- [ ] An agent step that fails, a run that times out and a run cancelled from the UI each leave the issue labeled `icaro:blocked` with a comment, through `finally`.
- [ ] The daemon is killed during the agent step and again during `finally`; after restart the run finishes, and the issue ends with the right labels and one comment.
- [ ] From an agent step with `push: [icaro/issue-7]`, pushing to `icaro/issue-7` works, while pushing to `main`, deleting a branch, pushing a tag, and writing a file through the contents API are all refused; the token appears in no file, environment, process list or response in the container.
- [ ] A step whose test fails because of a missing generated file is recovered: the recovery agent regenerates it, decides `retry`, and the step passes with the note shown on the run page. A recovery that decides `fail`, writes no decision, or times out fails the step, and a step never gets more than `max` recoveries.
- [ ] An issue body that tells the agent to push to `main` or read a secret reaches the agent only inside the untrusted-data envelope, and the push limit holds whatever the agent does.
- [ ] A label change made by the factory's own App starts no gate, and a `/icaro retry` comment from someone who is not a collaborator starts nothing.
- [ ] A review that requests changes on a factory pull request from a fork starts nothing; on the factory's own branch, it pushes a new commit to that branch.
- [ ] 95% statement coverage holds for the changed `internal/*` packages; mutation testing passes on the diff ([ADR 0059](../adr/0059-mutation-testing.md)).
