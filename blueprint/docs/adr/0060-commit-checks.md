# ADR 0060 — Commit checks: runs report their status to GitHub and GitLab

**Status:** Proposed.
- Extends [ADR 0007](0007-integration-manifests.md) and [ADR 0015](0015-manifest-schema-webhook-pipeline.md): manifest schema v1 gains a `checks` section, which maps Ícaro's run and step states to a provider's actions. Manifests still execute no code.
- Extends [ADR 0013](0013-workflow-execution-semantics.md): a workflow gains a `checks` block, published by the daemon outside the step graph, so a failed or cancelled run still reports.
- GitHub check runs need the GitHub App of [ADR 0041](0041-github-app-mode.md) (Part A). Without it, GitHub falls back to commit statuses, which a token can write.

## Context

CI servers show their result on the commit and the pull request. Jenkins' [GitHub Checks plugin](https://plugins.jenkins.io/github-checks/) is the reference most users know. It:
- creates a **check run** per build, and optionally per stage, and moves it through `queued`, `in_progress` and `completed` with a conclusion;
- fills the check's **output**: a title, a Markdown summary and text, and **annotations** on file lines (from warnings, test failures, coverage);
- links the check to the build (**details URL**);
- reruns the build when someone presses **Re-run** on GitHub (`check_run.rerequested`);
- does the same against GitLab as **commit statuses** through a sibling plugin.

Ícaro today has a piece of it:
- **GitHub:** a `create-commit-status` action, which a step can call, and a `check_suite.completed` trigger, which reads other systems' results. There are no check-run actions and no `check_run` events.
- **GitLab:** nothing. No status action, and no pipeline or status event.

And a step cannot do the job even where an action exists. By ADR 0013, a step runs only when all its `needs` succeeded. A `uses: github/create-commit-status` after a failing step is skipped, so a workflow can report success and nothing else. Cancellation, timeouts, a daemon restart and approval waits are not visible to the run's own steps at all.

Reporting is a property of the run, not a step. It belongs in the daemon, next to the engine that records the states.

## Decision

### 1. Provider actions and events in the bundled manifests

**GitHub** (`github.yaml`):
- `create-check-run` and `update-check-run`, over `POST /repos/{repo}/check-runs` and `PATCH /repos/{repo}/check-runs/{id}`, with `name`, `head_sha`, `status`, `conclusion`, `details_url`, `external_id`, `started_at`/`completed_at`, `output` (`title`, `summary`, `text`, `annotations`) and `actions`. GitHub accepts these from a GitHub App only, so their `auth` is `app`, with `app.permissions: { checks: write }` ([ADR 0041](0041-github-app-mode.md)).
- Events, with `installation_id` like the others: `check_run.rerequested`, `check_run.requested_action` and `check_suite.rerequested`. GitHub sends `check_run` events only to the App that created the check, so they need App mode too.
- `create-commit-status` stays, and remains the PAT path.

**GitLab** (`gitlab.yaml`):
- `create-commit-status`, over `POST /projects/{id}/statuses/{sha}`, with `state` (`pending`, `running`, `success`, `failed`, `canceled`, `skipped`), `name`, `ref`, `target_url`, `description` and `coverage`. A project access token with the `api` scope and the Developer role is enough.
- `pipeline` events (`pipeline.updated`), so a workflow can await or react to a pipeline, as `check_suite.completed` does on GitHub.

These are ordinary actions: a step may call them as it can call any action today.

### 2. A `checks` section in the manifest

A manifest declares how the daemon reports to it, as data:

```yaml
checks:
  target:                       # inputs the workflow's checks block must give
    repo: { type: string, required: true }
    sha: { type: string, required: true }
  create: create-check-run      # first report; output `id` is kept as check.id
  update: update-check-run      # later reports; gets check.id
  annotations: { per_request: 50, max: 1000 }
  states:                       # Ícaro state -> action inputs
    queued:    { status: queued }
    running:   { status: in_progress }
    waiting:   { status: in_progress }   # approval, wait, await, call, bot
    succeeded: { status: completed, conclusion: success }
    failed:    { status: completed, conclusion: failure }
    cancelled: { status: completed, conclusion: cancelled }
    timed_out: { status: completed, conclusion: timed_out }
    skipped:   { status: completed, conclusion: skipped }
  fallback: statuses            # another checks entry, used when create's auth is not configured
```

- The daemon calls the actions with a fixed set of inputs: the `target` fields, `name`, `external_id`, the mapped state fields, `title`, `summary`, `text`, `details_url`, `annotations` and, on update, `check_id`. The action's templates decide what reaches the provider, so a third-party pack (Gitea, Bitbucket, Forgejo) adds reporting with YAML alone.
- Without `update`, `create` is called every time. GitLab's commit statuses work this way: a status is keyed by `name` and `sha`, so posting again replaces it.
- A `checks` section may define named variants (`checks.statuses`), selected by `fallback`. The bundled GitHub manifest's fallback maps to `create-commit-status`, with `pending`, `success`, `failure` and `error`. The fallback has no annotations, and no rerun.
- Validation: the actions exist; every state is mapped; the inputs a state mapping names are inputs of the action; `annotations.per_request` is at least 1.

### 3. A `checks` block in the workflow

```yaml
checks:
  - integration: github
    name: "icaro / ${{ workflow.name }}"
    target:
      repo: "${{ trigger.repo }}"
      sha: "${{ trigger.head_sha }}"
    steps: [build, test]          # optional: one more check per listed step
    summary: "${{ steps.test.outputs.report }}"          # optional Markdown, rendered at the end
    annotations: "${{ fromJSON(steps.lint.outputs.annotations) }}"  # optional
    rerun: true                   # optional, GitHub App only
```

- `target`, `name` and `steps` are rendered when the run is created, from `trigger`, `env`, `run` and `workflow`. A run whose target renders empty (a manual run with no `trigger.head_sha`) reports nothing, and says so in its log once.
- `summary` and `annotations` are rendered when the run ends, and may read `steps.*`. A reference to a step that did not run yields nothing, instead of a missing-key error.
- No field may read `secrets`.
- Validation follows the rules for `uses` inputs: the integration exists and has a `checks` section, `target` covers its fields, listed `steps` exist, and `rerun` needs an integration with a rerun event.

### 4. The reporter

A daemon component, `internal/checks`, wired in `internal/app`. It subscribes to the engine's run and step events, and for every run with a `checks` block:
- **Maps states.** Run and step states map to the manifest's states:
  - parked runs (approval, wait, await, call, bot) are `waiting`;
  - a step skipped by its `when` is `skipped`;
  - a step skipped because a need failed is `cancelled`, with the reason in the summary.
- **Writes the output.**
  - The title is the state in words ("Failed at `test`").
  - The summary is a Markdown table of the steps with their status, duration and attempt, then the workflow's `summary`.
  - `details_url` is the run's page under `daemon.public_url`. Without one, it is left out: a loopback URL would mean nothing to anyone else.
  - Every rendered text goes through the log redactor, and is cut to the provider's limits (65,535 characters on GitHub, 255 for a GitLab description), with a note that it was cut.
- **Annotations.**
  - They are a list of `{path, start_line, end_line, level, title, message}`, checked against that shape; entries that fail are dropped and counted in the summary.
  - Paths must be relative to the repository root, without `..`.
  - They are sent in batches of `per_request`, as repeated updates, up to `max`.
  - Step output is untrusted data. It becomes text on the provider, never a URL, a path outside the repository, or an action.
- **Publishes asynchronously, at most once per state.**
  - One goroutine owns a queue per check and coalesces updates, so only the latest state is sent.
  - Failures retry with backoff, and honour `Retry-After` and GitHub's secondary rate limits.
  - Reporting never blocks, fails or delays a run. Its errors appear on the run's page and in `icaro runs get`, and doctor reports a provider that keeps refusing.
- **Survives restarts.** A new table, `run_checks` (run, step or null, integration, check id, last state sent, last error, updated), in both dialects. After a restart, the reporter re-sends the current state of every run that is not yet `completed` on the provider.
  - `external_id` is `icaro:<run id>[:<step id>]`, so a check is found again even if the daemon died between the provider's answer and the row.
  - GitLab answers `400` to a transition into the state a status already has; the reporter treats that as sent.
- **Uses the integration's own credential path.** Calls go through the action executor of [ADR 0016](0016-pack-loading-action-execution.md) with its SSRF guard and host binding. No credential enters a container.

### 5. Rerun from the provider

With `rerun: true`, a `check_run.rerequested` delivery is handled by the daemon, not by a workflow trigger:
1. The webhook is verified as usual ([ADR 0015](0015-manifest-schema-webhook-pipeline.md)).
2. `check_run.app.id` must be the configured `github.app_id`.
3. `external_id` must name a run of this daemon whose recorded target repository and SHA equal the event's.
4. The daemon reruns it as `icaro runs rerun` does: the same workflow version and trigger payload, a new run, the workflow's concurrency policy applied. The new run reports to a new check with the same name, which GitHub shows as the latest.

`check_suite.rerequested` reruns every run with `rerun: true` that reported to that suite's head SHA in that repository.

Anyone with write access to the repository can press Re-run, so it is opt-in per workflow. The rerun is attributed to the GitHub user in the run's trigger record. Approval steps are asked again: the button skips nothing. Validation warns when `rerun` is set on a workflow with a step that has GitHub write access ([ADR 0041](0041-github-app-mode.md)), since a rerun repeats its side effects.

`requested_action` buttons, and GitLab retries, are not built-in; see below.

## Alternatives considered

- **Leave it to steps, with an `always` step condition.** It would also fix reporting failures, but each workflow would have to call the right action at the right place, get the state mapping right, and could not report cancellation, timeouts or a dead daemon. Jenkins' plugin is popular because none of that is the workflow author's job.
- **Reporters written in Go per provider.** Simpler to write, but adding Gitea or Bitbucket would take a release, against ADR 0007. The `checks` section keeps it declarative; the reporter is generic.
- **Commit statuses everywhere.** They work with a token, but have no output, no annotations, no rerun, and a 140-character description on GitHub. They stay as the fallback.
- **GitLab external status checks.** A GitLab Ultimate feature that gates merge requests on an external service. It needs an inbound API on the daemon and a paid tier; it can come later as another `checks` variant.

## Deferred

- **Buttons on check runs** (`requested_action`). An "Approve deploy" button would be an approval decided outside Ícaro's auth, which [ADR 0030](0030-approval-wait-steps.md) reserves for people over the API, CLI and UI. The event is available as an ordinary trigger, so a workflow can react to it; deciding an approval from it needs its own ADR.
- **GitLab rerun.** GitLab has no rerun event for external statuses. A merge-request note command (`note.merge_request`) can already start a workflow; mapping it to `runs rerun` waits for a use case.
- **Coverage and test reports** in a standard format (JUnit, SARIF, Cobertura) turned into annotations by the daemon. For now, a step produces the annotation list itself.

## Consequences

- Workflows show their result on GitHub pull requests and GitLab merge requests the way CI does, including failures, cancellations and waits, with a link back to the run when the daemon is reachable.
- GitHub check runs, annotations and rerun need GitHub App mode, so this lands after [Phase 18](../phases/18-github-app.md) Part A. Token users get commit statuses meanwhile.
- Manifest schema v1 gains `checks`, and the workflow schema gains `checks`. Both schemas, their published copies, the drift tests and the `FuzzParse` targets change together.
- New daemon code: the reporter, the `run_checks` table in both dialects, and a rerun handler on the webhook path, which starts runs from an external event and is reviewed as security-boundary code ([03-security](../03-security.md)).
- Reporting is best effort. A provider outage leaves a check stale until it recovers, and doctor shows it; the run itself is unaffected.
- Implementation is [Phase 25](../phases/25-commit-checks.md).
