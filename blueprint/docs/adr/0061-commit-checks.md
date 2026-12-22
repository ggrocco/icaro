# ADR 0061 — Commit checks: runs report their status to GitHub and GitLab

**Status:** Accepted. Open questions settled for [Phase 26](../phases/26-commit-checks.md):
- a step skipped because a need failed reports `cancelled`, with the reason in the summary; a step skipped by its own `when` reports `skipped`;
- `summary` and `annotations` render a step that did not run as empty, not as an error;
- `rerun` on a workflow with GitHub write access is a validation warning, not an error.

Settled while building Part B:
- `check-runs` is the GitHub manifest's `default` reporter at all times. "Default once the App is configured" is done by `fallback`: when a run's checks are created, the daemon checks whether the credentials of the reporter's `create` action are configured for the integration's host, and uses the fallback if they are not. The choice is made once per check and stored. If the integration's host is outside the manifest's hosts, the primary is kept and its report fails with that error, rather than a silent fallback.
- The "once in the run log" message about the fallback is the check's **note**, shown with the check on the run page and in `icaro runs get`, where the check's other states already show.
- A reporter declares `annotations: {per_request, max}` (both bounded: 1–100 and 1–10,000) to accept `check.annotations`, and `link: <output>` to name the `create` output that is the check's page on the provider; only an `https://` link is shown. A reporter with annotations needs `update`, which carries every batch after the first. A batch that fails after the first is logged as a warning and does not fail the report.
- `check.annotations` holds the decoded list in GitHub's shape (`path`, `start_line`, `end_line`, `annotation_level`, optional `title`, `message`). The decoder accepts `level` or `annotation_level`, `info` for `notice` and `error` for `failure`, and line numbers given as text.
- `check_suite.rerequested` reruns the **latest** run of each workflow that reported to that commit and allows reruns, not every past run: pressing "Re-run all" twice must not double the runs.
- A rerun refused for any reason is recorded on the delivery as skipped, with the reason, and a rerun started is recorded with `rerun_of`.

Settled by the acceptance runs:
- A check is not created twice when the provider kept a create whose answer the daemon never recorded, after a crash or a failed request. A reporter declares `find: <action>`, whose `checks` output lists the provider's checks with `id` and `external_id`; it needs `update`. A check without an id is looked up by `external_id` before it is created when its last create failed or an earlier daemon recorded it. Found, it is updated; not found, created; a failed lookup creates nothing and is retried. GitHub's `check-runs` reporter uses `find-check-runs` (`GET /repos/{repo}/commits/{sha}/check-runs?check_name=`, `checks: read`). Commit statuses need no `find`: posting again moves the status a name and SHA already have.

Relations:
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

A manifest declares how the daemon reports to it, as data. `checks` is a map of named **reporters**:

```yaml
checks:
  statuses:
    description: Commit statuses.
    default: true                # the reporter a workflow gets when it names none
    target:                      # what the workflow's checks block must give
      project_id: { type: number, required: true }
      sha: { type: string, required: true }
      ref: { type: string }
    create: create-commit-status # every report; a reporter may add `update` for later ones
    inputs:                      # the actions' inputs, as templates over check.*
      project_id: "${{ check.target.project_id }}"
      sha: "${{ check.target.sha }}"
      ref: "${{ check.target.ref }}"
      name: "${{ check.name }}"
      state: "${{ check.state }}"
      description: "${{ check.title }}"
      target_url: "${{ check.details_url }}"
    states:                      # Ícaro state -> check.state
      queued: pending
      running: running
      waiting: running           # approval, wait, await, call, bot
      succeeded: success
      failed: failed
      cancelled: canceled
      skipped: skipped
    limits: { title: 255 }
    ignore: "error.status == 400 && contains(error.message, 'Cannot transition status')"
```

- **`check.*`** is what the daemon knows about the check: `target.<field>` (the workflow's rendered target; a field it did not give is null), `name`, `step` (the step id, or null for the run's own check), `state` (the mapped value, a string or an object such as `{status: completed, conclusion: success}`), `title`, `summary`, `details_url` (null without `daemon.public_url`), `external_id` and `id` (the provider's id from the create action's `id` output, null before it). The templates decide what reaches the provider, so a third-party pack (Gitea, Bitbucket, Forgejo) adds reporting with YAML alone.
- **`create` and `update`.** Without `update`, `create` is called every time. GitLab's commit statuses work this way: a status is keyed by `name` and `sha`, so posting again moves it.
- **`limits`** cut `title` and `summary` to the provider's maxima (in characters, defaults 1,000 and 65,535), with a note that they were cut.
- **`ignore`** is an optional condition over `error.status` and `error.message`: an action error it matches counts as sent. GitLab answers `400` to a transition into the state a status already has, which a restart can cause.
- **Validation:**
  - the actions exist, and every key of `inputs` is an input of `create` (and of `update`);
  - every required input of the actions is covered;
  - `check.*` references name known fields, and `check.target.<field>` a declared target field;
  - all seven states are mapped;
  - at most one reporter is `default`, and a manifest with several reporters marks one.
- **Optional inputs left out.** In an action's `body.json`, a member whose value is exactly `${{ input.<name> }}` is left out of the request when that optional input was not given and has no default. Before, the request failed with a missing key. Reporters rely on it to send no `ref` or `target_url` rather than an empty one, which GitLab reads as a value.

The bundled GitHub manifest's reporter, `statuses`, maps to `create-commit-status` (`pending`, `success`, `failure`, `error`). It has no annotations and no rerun. [Phase 26](../phases/26-commit-checks.md) Part B adds a `check-runs` reporter, `default` once the GitHub App is configured, with `statuses` as its `fallback` (a reporter field that Part B adds).

### 3. A `checks` block in the workflow

```yaml
checks:
  - integration: github
    reporter: statuses            # optional: the manifest's default reporter
    name: "icaro / ${{ workflow.name }}"
    target:
      repo: "${{ trigger.repo }}"
      sha: "${{ trigger.head_sha }}"
    steps: [build, test]          # optional: one more check per listed step
    summary: "${{ steps.test.outputs.report }}"          # optional Markdown, rendered at the end
    annotations: "${{ fromJSON(steps.lint.outputs.annotations) }}"  # optional, Part B
    rerun: true                   # optional, GitHub App only, Part B
```

- `target` and `name` are rendered when the run starts, from `trigger`, `env`, `run` and `workflow`. A run whose target renders empty (a manual run with no `trigger.head_sha`) reports nothing; the check is marked off, with the reason, on the run's page and in `icaro runs get`. A step's check is named `<name> / <step id>`.
- `summary` and `annotations` are rendered when the run ends, and may read `steps.*`. A reference to a step that did not run yields nothing, instead of a missing-key error.
- No field may read `secrets`.
- Validation follows the rules for `uses` inputs: the integration and reporter exist, `target` covers the reporter's required fields and names no other, and listed `steps` exist.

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
- Implementation is [Phase 26](../phases/26-commit-checks.md).
