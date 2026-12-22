# Phase 26 — Commit checks

**Objective:** a workflow run reports its status, a summary and annotations to the commit it is about, as GitHub check runs (or commit statuses with a token) and GitLab commit statuses, and a GitHub **Re-run** reruns it, as proposed in [ADR 0061](../adr/0061-commit-checks.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. Entry also needs ADR 0061 **accepted**, with its open questions settled:

- whether a step skipped because a need failed reports `cancelled` or `skipped`;
- whether `summary` and `annotations` may read steps that did not run (empty) or are a validation error;
- whether `rerun` is refused, rather than warned about, on workflows with GitHub write access.

A change to any of them is made in the ADR first, then here.

The phase is built in two parts:
- **Part A**, GitLab statuses and the GitHub commit-status fallback, needs only Phase 3, and can ship alone.
- **Part B**, GitHub check runs, annotations and rerun, needs [Phase 18](18-github-app.md) Part A (the `github-app` provider).

## Deliverables

### Part A — reporter, manifests and statuses

- [x] **Manifest schema v1.** The `checks` section of named reporters: `target`, `create`, optional `update`, `inputs`, `states`, `limits`, `ignore` and `default`. Semantic validation as the ADR lists it, and optional `body.json` inputs left out when absent. The embedded schema, the published [manifest schema](../schemas/integration-manifest.schema.json) and their drift test change together; the manifest `FuzzParse` target covers the new section.
- [x] **Bundled manifests.**
  - `gitlab.yaml`: `create-commit-status`, the `pipeline.updated` event and a `checks` section over commit statuses.
  - `github.yaml`: a `checks.statuses` reporter over the existing `create-commit-status`.

  Payload and request fixtures for both, including GitLab's `400` on a repeated transition.
- [x] **Workflow contract.** The workflow-level `checks` block (`integration`, `reporter`, `name`, `target`, `steps`, `summary`) in the spec types; `annotations` and `rerun` come with Part B. Regenerate `schema/workflow.schema.json` with `go generate ./...`, and update the [blueprint contract](../schemas/workflow.schema.json) so the drift test passes. Validation, with JSON Pointers and nearest-match hints:
  - the integration exists and has the named (or a default) reporter;
  - `target` covers the section's required fields;
  - `steps` names existing steps;
  - no field reads `secrets`;
  - `target`, `name` and `steps` read only `trigger`, `env`, `run` and `workflow`.
- [x] **Reporter.** `internal/checks`, wired in `internal/app`, fed by the engine's run and step events:
  - state mapping, including parked runs and both kinds of skipped step;
  - the title, the step table and the rendered `summary`, redacted and cut to the provider's limits;
  - `details_url` only with `daemon.public_url`;
  - one owner goroutine per daemon, a coalescing queue per check, retry with backoff and `Retry-After` (no mutexes);
  - calls go through the integration action executor, with its SSRF guard and host binding.

  A run is never blocked, failed or delayed by reporting; a fake provider that hangs or answers `500` proves it.
- [x] **Store.** A migration in both dialects adds `run_checks` (run id, step id or null, integration, external id, check id, last state, last error, updated). Tests pass on SQLite and Postgres.
- [x] **Restart.** After a restart, every check not yet `completed` on the provider is sent its current state once; a check created just before a crash is found again by `external_id`, not duplicated. The reporter's `find` action looks it up (settled in [ADR 0061](../adr/0061-commit-checks.md) during the acceptance runs, which found the lookup missing); a create that failed is looked up the same way.
- [x] **Surfacing.** The run's page and `icaro runs get` show each check, its last state and its last error; `icaro doctor` warns when an integration's reports have failed for longer than an hour. Mirror the new fields in `internal/apiclient` so `TestWireMatchesDomain` passes.
- [x] **Docs.** `docs/integrations.md` and `docs/workflows.md` describe the `checks` block and the two manifests' reporting, with a ```` ```yaml workflow ```` example that `hack/docscheck` validates.

### Part B — GitHub check runs

- [x] **Actions.** `create-check-run` and `update-check-run` in `github.yaml`, with `auth: app` and `checks: write`, and the `check_run.rerequested`, `check_run.requested_action` and `check_suite.rerequested` events with `installation_id`. A `check-runs` reporter uses them, `default` once the App is configured, with a new reporter field `fallback: statuses`. Fixtures include an App delivery of each event.
- [x] **Annotations.** The rendered list is checked against the ADR's shape (relative paths, no `..`, known levels), dropped entries are counted in the summary, and batches of 50 are sent as repeated updates, up to the manifest's `max`. A fuzz target covers the annotation decoder.
- [x] **Fallback.** With no App configured, the same workflow reports commit statuses, and says once, as the check's note on the run page and in `icaro runs get`, that check runs need App mode ([ADR 0061](../adr/0061-commit-checks.md), settled while building Part B).
- [x] **Rerun.** A `check_run.rerequested` delivery reruns the run when all hold:
  - the webhook verifies;
  - `check_run.app.id` is the configured App;
  - `external_id` names a run of this daemon;
  - the event's repository and SHA equal the run's recorded target;
  - the workflow sets `rerun: true`.

  Any other delivery is recorded and ignored, with the reason. `check_suite.rerequested` reruns every matching run of that suite. The new run records the GitHub user who asked. Validation warns about `rerun` on a workflow with GitHub write access.
- [x] **UI.** The run page links each check to the provider, and the workflow editor offers the `checks` block with the integration's `target` fields.

## Acceptance criteria

The criteria run as `hack/e2e/checks_accept_test.go`, against the built binary and Docker, with the `github` and `gitlab` integrations' `base_url` pointed at a fake forge (`hack/e2e/forge_test.go`). The forge speaks the REST endpoints the reporters call, with their authentication: it checks the App's RS256 JWT, mints installation tokens and accepts only those on check runs, takes a personal token for commit statuses and a `PRIVATE-TOKEN` on GitLab, and answers GitLab's `400` to a repeated transition. Webhooks are signed with the configured secret and posted to `/hooks/<integration>`. A run against live GitHub and GitLab is not part of CI. Two criteria hold only as far as an emulator can show them: annotations are checked as sent (paths, lines, levels, three requests), not as GitHub draws them on the diff, and the doctor's one-hour threshold is reached by backdating the failure in the database.

- [x] A workflow triggered by `pull_request.opened` with a `checks` block shows `queued`, then `in_progress`, then `failure` on the pull request when its second step fails, with the step table in the summary; the same against a GitLab merge request shows `pending`, `running`, `failed`.
- [x] A run cancelled from the UI, a run that times out, and a run parked on an approval each show their state on the provider.
- [x] The daemon is killed while a run is in progress; after restart the check reaches its final state, and the provider holds one check, not two. A second run kills the daemon while GitHub has kept a new check run but not yet answered, and the restarted daemon finds that check run instead of creating another.
- [x] A lint step's annotations appear on the pull request's changed lines; 120 annotations arrive in three requests.
- [x] Pressing **Re-run** on GitHub starts a new run on the same workflow version and trigger payload, and a forged `check_run.rerequested` (another App, another SHA, an unknown run) starts nothing.
- [x] With only a PAT, the same workflow sets a commit status instead, and the run succeeds.
- [x] A provider that answers `500` for every report leaves the run's own result and duration unchanged, and doctor warns.
- [x] 95% statement coverage holds for `internal/checks` and the changed packages; mutation testing passes on the diff ([ADR 0059](../adr/0059-mutation-testing.md)).
