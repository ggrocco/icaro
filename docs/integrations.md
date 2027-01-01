# Integrations

An integration is a declarative YAML **manifest**, not code ([ADR 0007](../blueprint/docs/adr/0007-integration-manifests.md)). A manifest declares:

- **triggers:** how to verify an inbound webhook, which events it carries, and how to normalize each event's payload into `${{ trigger.* }}`;
- **actions:** typed inputs, an HTTP request template, an auth reference, and the outputs to extract from the response;
- **checks:** reporters, which say how the daemon reports a run's state to a commit through those actions ([Commit checks](#commit-checks)).

Workflows use them as `triggers: [{integration, event, filter}]` and `uses: <integration>.<action>` steps. Manifests execute no code.

## Built in

| Integration | Events | Actions |
|---|---|---|
| `github` | `pull_request.opened`, `pull_request.synchronize`, `pull_request.closed`, `pull_request_review.submitted`, `push`, `check_suite.completed`, `check_suite.rerequested`, `check_run.rerequested`, `check_run.requested_action`, `issues.opened/labeled/unlabeled/closed`, `issue_comment.created`, `installation.created/deleted/suspend/unsuspend`, `installation_repositories.added/removed` | `create-issue-comment`, `create-issue`, `get-issue`, `list-issue-comments`, `add-issue-labels`, `remove-issue-label`, `create-label`, `create-pull-request`, `list-pull-request-review-comments`, `create-commit-status`, `create-check-run`, `update-check-run` |
| `gitlab` | `issue.opened/updated/closed`, `merge_request.opened/updated/merged/closed`, `push`, `note.created`, `note.issue`, `note.merge_request`, `pipeline.updated` | `create-issue-note`, `update-issue-labels`, `create-label`, `create-merge-request`, `get-issue`, `get-project-member`, `create-mr-note`, `create-commit-status` |
| `slack` | `app_mention`, `message` | `post-message`, `post-reply`, `update-message` |
| `jira` | `issue.created`, `issue.updated` | `create-issue`, `add-comment`, `transition` |
| `linear` | `issue.created`, `issue.updated`, `comment.created` | `create-issue`, `create-comment` |
| `sentry` | `issue.created`, `issue.resolved`, `alert.triggered` | `resolve-issue` |
| `datadog` | `monitor.triggered`, `monitor.recovered`, `monitor.any` | `post-event` |
| `webhook` | `received` (generic, URL-token authenticated) | — |

`icaro integration show NAME` prints an integration's hosts, auth, verification, every event's `trigger.*` fields, and every action's typed inputs and outputs:

```text
$ icaro integration show github
github (pack builtin, github.yaml)
GitHub repositories, pull requests, issues, labels, reviews, commit statuses and check runs.
hosts:  api.github.com
auth:   app: github-app (credentials github.app_id, github.app_private_key; permissions checks:write, issues:write, pull_requests:write, statuses:write), token: bearer (credential github.token)
verify: hmac-sha256
event  pull_request.opened: trigger.{action, author, base_ref, base_repo, draft, head_ref, head_repo, head_sha, installation_id, merged, pr_number, repo, sender, sender_type, title, url}
...
action github.create-issue-comment(body:string!, number:number!, repo:string!) -> id, url
...
checks github.check-runs (default, fallback statuses, annotations up to 1000, rerun): target{repo:string!, sha:string!}
checks github.statuses: target{repo:string!, sha:string!}
```

Issue events carry the issue's labels as names: on GitHub `trigger.label` is the label an `issues.labeled` or `issues.unlabeled` event added or removed, and on GitLab `issue.updated` gives `trigger.labels_added` and `trigger.labels_removed`. Every GitHub event has `trigger.sender_type`, `Bot` when the change came from an App (Ícaro's own included), so a trigger that a person must start filters on `trigger.sender_type != 'Bot'`. Only people with triage access (GitHub) or the Planner or Reporter role (GitLab) can change labels; anyone can comment, so a comment command checks `trigger.author_association` on GitHub, or calls `gitlab.get-project-member` first. [The software factory](factory.md) builds on these.

The built-in manifests were checked against example payloads written from each provider's documentation. Checking them against the live APIs (spike S8) is still open.

## A webhook-triggered workflow

```yaml workflow
version: 1
name: review-pr
triggers:
  - integration: github
    event: pull_request.opened
    filter: trigger.base_ref == 'main' && !trigger.draft
steps:
  - id: check
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    env:
      TITLE: ${{ trigger.title }}
    command: |
      echo "checking: $TITLE"
  - id: comment
    needs: [check]
    uses: github.create-issue-comment
    input:
      repo: ${{ trigger.repo }}
      number: ${{ trigger.pr_number }}
      body: "Checks passed for ${{ trigger.head_sha }}"
```

Run it by hand with the same fields, for example `icaro run review-pr --set repo=acme/app --set pr_number=42 ...`. A manual run prompts for each `trigger.*` field the workflow reads, so an integration-triggered workflow can always be tested without a webhook.

## Credentials

A credential that an action sends is **host-bound**: it is stored with the hosts it may be sent to, and the executor refuses to attach it to a request for any other host. A malicious pack update gets a refusal, not your token.

```sh
printf %s "$GITHUB_TOKEN" | icaro credential add github token   # bound to api.github.com
printf %s "$WEBHOOK_SECRET" | icaro credential add github webhook_secret
icaro credential list                                           # names and hosts, never values
```

The binding defaults to the manifest's `hosts` plus the host of a `base_url` you configured. Use `--host` to choose it yourself (a hostname, or a wildcard such as `*.example.com`; a top-level wildcard like `*.com` is refused, in a binding and in a manifest's `hosts`), and `--yes` to skip the confirmation. `<integration>.webhook_secret` verifies inbound webhooks and is never sent anywhere, so it has no binding. Credentials never enter a container, and a workflow cannot read one through `${{ secrets.NAME }}`: validation and the engine refuse any host-bound secret and any secret named `<integration>.<name>` for an installed integration. Use the integration's `uses:` actions instead.

### GitHub App

The `github` actions can act as a GitHub App instead of your personal token ([ADR 0041](../blueprint/docs/adr/0041-github-app-mode.md)). The quickest way to get one is to let Ícaro create it with GitHub's App Manifest flow:

```sh
icaro integration github-app create                 # an App on your account
icaro integration github-app create --org acme      # or in an organisation
```

The command opens a page served by the daemon that sends GitHub a manifest with exactly the permissions the `github` actions need (`checks`, `issues` and `statuses: write`; `contents`, `pull_requests` and `metadata: read`) and the events its triggers use. Confirm the App on GitHub; GitHub redirects back to the daemon, which exchanges the one-time code for the App's id, private key and webhook secret, stores them as `github.app_id`, `github.app_private_key` and `github.webhook_secret`, bound to the GitHub host, and prints the link that installs the App on your repositories. The App's OAuth client secret is discarded. The link is valid for ten minutes and works once. The redirect goes to `daemon.public_url` when it is set, and otherwise to the UI listener (`icaro ui` starts it), so the browser must reach that address. Without `daemon.public_url` GitHub could not deliver webhooks, so the App is created with its webhook **inactive**: actions and check runs work, triggers do not until you set the webhook URL to `<public_url>/hooks/github` on the App's settings page. The integration's page in the web UI offers the same flow under **GitHub App**.

An App you made by hand works too. `use` checks the id and key with GitHub (`GET /app`) before storing them:

```sh
icaro integration github-app use --app-id 123456 --key-file ./my-app.private-key.pem
```

or, without the check, as plain credentials:

```sh
printf %s "$APP_ID" | icaro credential add github app_id
icaro credential add github app_private_key --file ./my-app.private-key.pem
```

`icaro integration status github` shows which auth the actions use (App, token or none), the App, its install link, the last token error and the installations the daemon recorded; `icaro doctor` reports a half-configured App, a key GitHub refuses, a webhook URL that differs from `daemon.public_url`, and suspended installations.

The daemon checks that `app_id` is a number and that the key is an RSA private key (the PEM GitHub downloads), and binds both to `api.github.com`, or to your GitHub Enterprise host when `integrations.github.base_url` is set. The key never leaves the daemon: for each action it signs a short-lived JWT and mints an installation token for **one repository** with only the permissions that action declares (`create-issue-comment`, `create-issue` and the label actions get `issues: write`, `get-issue` and `list-issue-comments` get `issues: read`, `create-pull-request` gets `pull_requests: write`, `create-commit-status` gets `statuses: write`, `create-check-run` and `update-check-run` get `checks: write`). Tokens are cached in memory until five minutes before they expire; a `401` re-mints once. A run started by an App delivery uses the delivery's `trigger.installation_id`; a manual run looks the installation up once per hour.

Every `github` action lists its auth as `[app, token]`: it uses the App when `github.app_id` is set, and otherwise falls back to `github.token`, so a personal token keeps working unchanged. `installation.*` and `installation_repositories.*` deliveries keep the daemon's record of where the App is installed current.

#### GitHub step access

With the App configured, workflow steps can use it too:

- **Private repositories in `repository:`.** The repository cache fetches `https://github.com/OWNER/NAME` (or your GHES host) with a `contents: read` token for that repository, when the App is installed on it. git gets the token in the fetch's environment only, so it is never written to the cache's config or remotes. A repository the App cannot read is fetched without a token, as before.
- **The `github` step field.** An image or agent step can clone, push and call the REST API for the repositories it names, through the relay on its egress proxy (the workflows profile's for an image step, the agent profile's for an agent step). It never sees a token, and it pushes only to the branches in its `push` list. See [GitHub access](workflows.md#github-access).

A step can ask for no more than the operator allows:

```yaml
integrations:
  github:
    step_permissions:          # the ceiling for steps' `github.permissions`
      contents: write
      pull_requests: write
      metadata: read
```

The default is `contents: read` and `metadata: read`. Names are GitHub's repository permissions, and the daemon refuses to start with an unknown name or a level other than `read` or `write`. The App must also have been granted the permission: the [App Manifest flow](#github-app) asks only for what the bundled actions use, so add `contents: write` on the App's settings page before a step pushes.

## Webhooks

Each integration has one endpoint: `POST /hooks/<integration>`. The generic `webhook` integration uses `POST /hooks/webhook/<token>`, with one random token per workflow that subscribes to it or [awaits](workflows.md#await-steps) it (`icaro integration webhook-tokens`, `--rotate WORKFLOW`). The daemon must be reachable by the provider. The supported way is a TLS-terminating reverse proxy (Caddy, nginx, a tunnel) on the same host in front of a loopback listener: `icaro serve --listen 127.0.0.1:8787`. The daemon speaks plain HTTP, so it refuses a non-loopback `--listen` / `daemon.listen` unless you also pass `--allow-remote` (`daemon.allow_remote: true`), and then logs a warning. Set `daemon.public_url` so the generated URLs are correct. On a laptop, use manual or `cron` triggers instead, and resolve [await steps](workflows.md#await-steps) by hand with `icaro runs deliver`; `icaro doctor` warns about workflows that await events while `daemon.public_url` is unset. A `cron` workflow whose first step checks the source and gates the rest with `when` stands in for polling.

Every request goes through the same pipeline ([ADR 0015](../blueprint/docs/adr/0015-manifest-schema-webhook-pipeline.md)):

1. Rate limit (`webhooks.rate_per_min`) and body cap (`webhooks.max_body_bytes`).
2. Verify the signature as the manifest says (HMAC-SHA256/SHA1, shared-secret header, or URL token), and check the timestamp header when the manifest declares one (`webhooks.max_skew`). A timestamp only stops replays when the signature covers it, as Slack's does.
3. Record the delivery, rejected ones included. A rejected request is unauthenticated, so only its first 4 KiB is kept, with its full size and SHA-256.
4. Deduplicate: a provider retry of a processed delivery starts nothing. A delivery is a duplicate when its delivery id matches, or when its HMAC-signed material does: delivery ids travel in headers the signature does not cover, so a replay with a fresh id is still caught.
5. Normalize the payload into `trigger.*` and store each matched event, so an [await step](workflows.md#await-steps) that starts later can find it.
6. Resume await steps: each step waiting for one of the events is resumed by the first event whose `match` equals its key and whose `filter` holds. Generic `webhook` events count only for the workflow whose token received them.
7. Evaluate each subscribed workflow's `filter`, and enqueue.

A delivery is `processed` when it started a run or resumed a step; its record lists both. A database error in steps 5–7 records it as `error` and answers 503, so the provider retries, and a retry resumes a step only once. Redelivery runs steps 5–7 again, so it can resume a step that is still waiting.

```sh
icaro deliveries list                 # status: processed, duplicate, rejected, no_match, error, challenge
icaro deliveries get ID               # headers (secrets masked), body, matched workflows, runs, resumed steps
icaro deliveries redeliver ID         # re-run the pipeline from the stored record
```

Delivery records, and the events they stored, are kept for `webhooks.retention` (default `720h`, 30 days), which is also how long a replay is recognized as a duplicate and how far back an await step can look; only the newest `webhooks.max_rejected` rejected deliveries are kept (default `1000`). Verified deliveries are only aged out, so a flood of rejected requests cannot push out the records that catch replays. The daemon prunes hourly.

```yaml
webhooks:
  retention: 720h
  max_rejected: 1000
```

A delivery record answers "why didn't my workflow fire?". It shows the verification error, the duplicate, the absence of a matching event, the filter that excluded the run, the concurrency policy that skipped it, or the run id. The web UI's **Deliveries** page shows the same data.

## Actions

`uses` steps run in the daemon. The HTTP executor:

- sends requests only to the manifest's hosts;
- attaches credentials only to hosts inside their binding;
- refuses redirects;
- caps responses at 1 MiB;
- redacts secret values and well-known token formats from outputs and errors.

The executor blocks private and loopback addresses by default, checking the resolved IP at dial time, so a DNS trick cannot reach your LAN ([ADR 0016](../blueprint/docs/adr/0016-pack-loading-action-execution.md)). Self-hosted services need opt-ins that only you can set in the config, never a pack:

```yaml
integrations:
  gitlab:
    base_url: https://gitlab.internal.example
    allow_private: true
```

## Commit checks

A workflow's [`checks` block](workflows.md#commit-checks) reports its runs to commits through a manifest's **reporters** ([ADR 0061](../blueprint/docs/adr/0061-commit-checks.md)). The bundled `gitlab` manifest has one, `statuses`, over its `create-commit-status` action. The bundled `github` manifest has two: `check-runs`, its default, over `create-check-run` and `update-check-run`, and `statuses`, which `check-runs` falls back to. A third-party pack adds reporting for another forge with YAML alone:

```yaml
checks:
  statuses:
    description: Commit statuses.
    default: true                 # the reporter a workflow gets when it names none
    target:                       # the fields the workflow's checks block gives
      project_id: { type: number, required: true }
      sha: { type: string, required: true }
      ref: { type: string }
    create: create-commit-status  # called for every report; add `update` for later ones
    inputs:                       # the action's inputs, as templates over check.*
      project_id: "${{ check.target.project_id }}"
      sha: "${{ check.target.sha }}"
      ref: "${{ check.target.ref }}"
      name: "${{ check.name }}"
      state: "${{ check.state }}"
      description: "${{ check.title }}"
      target_url: "${{ check.details_url }}"
    states:                       # every Ícaro state, mapped to the provider's
      queued: pending
      running: running
      waiting: running
      succeeded: success
      failed: failed
      cancelled: canceled
      skipped: skipped
    limits: { title: 255 }        # cut title and summary to the provider's maxima
    ignore: "error.status == 400 && contains(error.message, 'Cannot transition status')"
```

- `check.*` holds `target.<field>` (null when the workflow did not give it), `name`, `step` (null for the run's own check), `state` (the mapped value), `title`, `summary`, `details_url` (null without `daemon.public_url`), `external_id` (`icaro:<run>[:<step>]`) and `id` (the `id` output of an earlier `create`, null before it).
- Each action gets only the inputs it declares. In an action's `body.json`, a member that is exactly `${{ input.<name> }}` is left out when that optional input was not given and has no default, so an unset `ref` is not sent as an empty string.
- `ignore` is a condition over `error.status` and `error.message`: an action error it matches counts as sent. GitLab answers `400` when a status is posted again in the state it already has, which a restart can cause.
- A state may map to an object instead of a string, which then reads as `check.state.<field>`. GitHub check runs map `succeeded` to `{status: completed, conclusion: success}`.
- `fallback: <reporter>` names a reporter of the same manifest to use when the credentials this one's `create` action needs are not configured for the integration's host. The choice is made once, when the run's checks are created, and shown as the check's note ("reports through statuses: check-runs needs the GitHub App (github.app_id and github.app_private_key), which is not configured"). The fallback has no fallback of its own and needs only target fields the primary declares.
- `annotations: {per_request: 50, max: 1000}` lets a reporter send `check.annotations`, the workflow's file annotations. The first `per_request` go with the report; the rest follow as `update` calls, so a reporter with annotations needs `update`. Entries past `max` are dropped and listed in the summary. A batch that fails after the first is logged and does not fail the report.
- `link: <output>` names an output of `create` that is the check's page on the provider. It is shown on the run page when it is an `https://` URL.
- `find: <action>` names an action whose `checks` output lists the provider's checks, each with an `id` and an `external_id`. A check that may already be on the provider without the daemon knowing its id is looked up by `external_id` before it is created, and updated if it is found. That happens when a create failed (the provider may have kept it) or when an earlier daemon recorded the check and stopped before it heard the answer. A failed lookup is retried like a failed report, and nothing is created meanwhile. A reporter with `find` needs `update`. The bundled `check-runs` reporter uses `find-check-runs`, which lists a commit's check runs by name with a token that can only read them.
- Validation checks that the actions exist, that the inputs cover the actions' required inputs and belong to one of them, that `check.*` references are known fields and declared target fields, that all seven states are mapped, that a manifest with several reporters marks one `default`, and that `fallback`, `find`, `annotations` and `link` are consistent.

### GitHub check runs

With the [GitHub App](#github-app) configured, a `checks` block for `github` reports **check runs**: the run and each listed step get a check with a title, a summary with the step table, a link to the run page, and [file annotations](workflows.md#commit-checks) shown inline on the pull request's diff. With only a token, check runs cannot be created (GitHub allows that to Apps alone), so the same block reports commit statuses and says why on the run page.

The check's **Re-run** button posts `check_run.rerequested` (and "Re-run all checks", `check_suite.rerequested`) to the App's webhook. When the checks entry has `rerun: true`, the daemon starts the run again with the same trigger, as a new run whose delivery shows `rerun of <run>`. It acts only on events that pass all of these:

- the event's `app_id` is the configured App's;
- the check run's `external_id` is `icaro:<run>[:<step>]` and names a run whose check this daemon reported to `github`, for the same repository and commit as the event;
- that workflow's checks entry, in the version that run used, has `rerun: true`.

A suite rerun starts the latest run of each workflow that reported to that commit and allows reruns. Anything else is recorded on the delivery as skipped with the reason. A rerun repeats the run's side effects, so the validator warns about `rerun: true` on a workflow with `github` actions that write.

## Packs

Manifests ship in **packs**, which are git repositories under `~/.icaro/integrations/`:

- `builtin` is embedded in the binary and read-only.
- `icaro integration add <git-url>` clones a third-party pack, prints its complete permission summary (hosts, auth kinds, events, actions), and activates it only after you confirm. `icaro integration update PACK` pulls and shows the new summary, `icaro integration remove PACK --yes` deletes it, and `icaro integration push PACK` pushes its commits.
- `local` is created on first edit. `icaro integration edit NAME -f file.yaml` and the web UI's manifest editor validate the manifest **before** writing it, then commit it to `local` with a structured message. Pushing stays manual.
- A user pack may shadow a builtin of the same name. If two user packs define the same integration, neither loads (the builtin serves, if there is one), and `icaro integration status` reports the collision.
- The daemon watches the packs. A manifest that becomes invalid keeps its last good version serving, and the error shows in `icaro integration status`, the API and `icaro doctor`.

`icaro integration validate FILE` checks a manifest offline, and `icaro integration schema` prints the [manifest JSON Schema](../blueprint/docs/schemas/integration-manifest.schema.json).
