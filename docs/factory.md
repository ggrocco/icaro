# The software factory

The software factory turns GitHub or GitLab issues into planned work, using labels and agent workflows ([ADR 0063](../blueprint/docs/adr/0063-software-factory.md)). A person labels an issue. A workflow reads the issue and the code, and an agent writes a plan, which it posts as a comment. A person reads the plan and approves it with another label. Ícaro keeps no list of work items: an issue's stage is its labels, which everyone can see.

The factory is a set of example workflows in [`examples/factory/`](../examples/factory/), built only from features any workflow can use: integration triggers with filters, `uses` actions, agent steps with `untrusted` input, `concurrency_key`, `limits`, `finally` and `recover` ([Workflows](workflows.md)). Copy them, change them, or write your own stages.

**What works today:** triage, planning and the comment commands, on GitHub and GitLab. **What waits:** the stages that implement a plan and answer pull-request reviews need agent steps that can push to a branch, through the injection relay ([Phase 18](../blueprint/docs/phases/18-github-app.md) Part C). They will join `examples/factory/` when that lands.

## Labels

```text
             icaro:triage          icaro:plan-review        icaro:ready          icaro:in-progress        icaro:review
issue ──► (agent writes a plan) ──► (a person reads it) ──► (a person approves) ──► (agent implements) ──► (PR open; agent answers reviews) ──► merged
                                                                                        │
                                                                                        └──► icaro:blocked (the run failed; a person decides)
```

- **People open every gate.** The factory moves an issue forward only inside one run, such as from `icaro:triage` to `icaro:in-progress` to `icaro:plan-review`. It never sets a label that starts the next stage.
- **Labels are permission-checked by the tracker.** Only people with triage access (GitHub), or the Planner or Reporter role or more (GitLab), can add labels. A label trigger therefore starts work only for people the repository trusts.
- **The factory's own changes start nothing.** On GitHub every event carries `sender_type`, which is `Bot` when the change came from an App, Ícaro's included. Every gate filters on `trigger.sender_type != 'Bot'`.
- **A failed run sets `icaro:blocked`** in a `finally` step and comments with the run's id. `icaro runs get <id>` shows what happened. Nothing retries a stage by itself: a person relabels the issue or comments `/icaro retry`.

## The workflows

| Workflow | Starts on | Does |
|---|---|---|
| [`factory-setup`](../examples/factory/factory-setup.yaml) | `icaro run factory-setup --set repo=acme/app` | Creates the `icaro:*` labels |
| [`factory-plan`](../examples/factory/factory-plan.yaml) | A person adds `icaro:triage`, or `factory-command` calls it | Swaps `icaro:triage` for `icaro:in-progress`, reads the issue and its comments, runs a read-only agent step over a checkout with them as untrusted input, posts the plan and sets `icaro:plan-review` |
| [`factory-command`](../examples/factory/factory-command.yaml) | A comment `/icaro plan` or `/icaro retry` from an `OWNER`, `MEMBER` or `COLLABORATOR` | Removes `icaro:blocked` and calls `factory-plan` |
| [`gitlab-plan`](../examples/factory/gitlab-plan.yaml) | A member adds `icaro:triage` on GitLab, or `gitlab-command` calls it | The planning stage on GitLab; it reads the issue with `gitlab.get-issue` |
| [`gitlab-command`](../examples/factory/gitlab-command.yaml) | A note `/icaro plan` or `/icaro retry` on a GitLab issue | Asks GitLab for the author's access level, and for a Developer or above removes `icaro:blocked` and calls `gitlab-plan` |

Each workflow runs one issue at a time and caps how often it runs per issue:

```yaml
concurrency: forbid
concurrency_key: ${{ trigger.repo }}#${{ trigger.issue_number }}
limits:
  runs_per_key: 5
```

A second label event for an issue that is being planned is skipped with the reason; a sixth planning run for the same issue within 24 hours is skipped too. Other issues are planned in parallel, within `workflows.max_runs`. See [One run per issue](workflows.md#one-run-per-issue).

The comment command calls `factory-plan` instead of setting `icaro:triage`. A label set by the App comes from a `Bot`, and the stages ignore those, so the command must start the stage itself.

## Setting it up

1. **Enable an agent profile** for workflows: `workflows: {agent_profiles: [claude]}` in the config, and sign it in with `icaro login claude`. The plan step uses the first profile listed. Keep the profile's egress allowlist narrow: the agent reads text that anyone who can open an issue wrote.
2. **Make the daemon reachable** by GitHub: set `daemon.public_url` behind a TLS-terminating reverse proxy or a tunnel ([Webhooks](integrations.md#webhooks)). Without it the label events never arrive; run `icaro run factory-plan --set repo=acme/app --set issue_number=42` by hand instead.
3. **Create the GitHub App** with `icaro integration github-app create` and install it on the repositories the factory serves ([GitHub App](integrations.md#github-app)). It asks for `issues: write` and `contents: read`, and subscribes to the `issues` and `issue_comment` events. An App created before its webhook was active is subscribed to no events: add `Issues` and `Issue comment` on its settings page.
4. **Add the workflows:**

   ```sh
   icaro workflow apply examples/factory/factory-setup.yaml
   icaro workflow apply examples/factory/factory-plan.yaml
   icaro workflow apply examples/factory/factory-command.yaml
   icaro run factory-setup --set repo=acme/app
   ```

   Apply `factory-plan` before `factory-command`, which calls it.
5. **Try it:** open an issue, add `icaro:triage`, and watch the run with `icaro runs list --key 'acme/app#42'` or on the run page.

For GitLab, add a project access token and webhook as [Integrations](integrations.md) describes, then apply `gitlab-plan` and, after it, `gitlab-command`. The webhook needs **Issues events** and **Comments**. GitLab steps get no push access, so a GitLab factory triages and plans only.

## Untrusted input and human gates

An issue's title, body and comments are written by whoever can open an issue, so prompt injection is the expected case.

- **Untrusted text is data.** The plan step passes the issue and comments in `agent.untrusted`, never in the prompt. The engine wraps each in an envelope labeled with its source, after the prompt, under a heading that says it is data ([Untrusted input](workflows.md#untrusted-input)).
- **The planning agent cannot change anything that matters.** It gets a checkout, its profile's allowlist and no GitHub access. Its only effect is the comment that a later step posts, which a person reads before adding `icaro:ready`.
- **Comment commands check the author.** Anyone can comment, so `factory-command` accepts only `OWNER`, `MEMBER` and `COLLABORATOR` comments. GitLab notes carry no role, so `gitlab-command` asks `gitlab.get-project-member` first and acts only for Developers and above; a note from anyone else ends the run without a reply. Both the remove-label step and the call check the level, because a step skipped by its own `when` lets the steps after it run.
- **Merging stays with people.** No factory workflow merges, approves a pull request or closes an issue.

When the implement stage arrives, protect the default and release branches with a GitHub ruleset as a second line behind the relay's branch limits ([ADR 0063](../blueprint/docs/adr/0063-software-factory.md) §7).

## Recovery and failures

The plan step has a `recover` block: when planning fails, an agent reads the error and the log, and retries it once if the failure looks transient. Otherwise the run fails, and `finally` removes `icaro:in-progress`, sets `icaro:blocked` and comments with the run's id ([Recovering failed steps](workflows.md#recovering-failed-steps), [Finally steps](workflows.md#finally-steps)).

## One workflow instead of several

Separate stages are small and easy to retry. If you prefer one run per issue that waits for the approval, an [await step](workflows.md#await-steps) can wait for the `icaro:ready` label instead of a second workflow:

```yaml workflow
version: 1
name: factory-one-run
concurrency: forbid
concurrency_key: ${{ trigger.repo }}#${{ trigger.issue_number }}
triggers:
  - integration: github
    event: issues.labeled
    filter: trigger.label == 'icaro:triage' && trigger.sender_type != 'Bot'
steps:
  - id: issue
    uses: github.get-issue
    input: { repo: "${{ trigger.repo }}", number: "${{ trigger.issue_number }}" }
  - id: plan
    needs: [issue]
    repository: { ref: "https://github.com/${{ trigger.repo }}.git" }
    agent:
      prompt: Answer with an implementation plan in Markdown. Do not change any files.
      untrusted:
        issue: "${{ steps.issue.outputs.title }}\n\n${{ steps.issue.outputs.body }}"
    timeout: 30m
  - id: post
    needs: [plan]
    uses: github.create-issue-comment
    input: { repo: "${{ trigger.repo }}", number: "${{ trigger.issue_number }}", body: "${{ steps.plan.outputs.result }}" }
  - id: approved
    needs: [post]
    await:
      integration: github
      event: issues.labeled
      key: ${{ trigger.repo }}#${{ trigger.issue_number }}
      match: format('{0}#{1}', event.repo, event.issue_number)
      filter: event.label == 'icaro:ready' && event.sender_type != 'Bot'
    timeout: 168h
finally:
  - id: blocked
    when: run.status != 'succeeded'
    uses: github.add-issue-labels
    input: { repo: "${{ trigger.repo }}", number: "${{ trigger.issue_number }}", labels: [icaro:blocked] }
```

The run holds no slot while it waits, but it holds the issue's `concurrency_key`: a second `icaro:triage` on the same issue is skipped until a person approves or the week runs out.
