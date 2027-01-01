# Roadmap

## Critical path: the session spine

The wedge is parallel isolated agents ([ADR 0002](adr/0002-session-spine.md)), so the **critical path is the session spine**, not independent tracks. The first shippable milestone is one working session end-to-end:

> create a worktree → run an agent in an isolated container with its profile home and egress allowlist → reach a live preview → read/write scoped memory over MCP.

Phases 1, 5, and 6 converge on this milestone; they are facets of the spine, not parallel products. Breadth work (workflows, canvas UI, native app, distribution) follows once a single session works. The [week-0 spikes](02-decisions-risks.md#feasibility-gate) run before Phase 0.

## Dependencies

```text
0 ── 1 ─┬─ 5 ─┬─ SPINE ─┬─ 2 ── 3 ── 4
        └─ 6 ─┘         ├─ 7 ── 8
                        └─ 9  (optional)
0 ── 10   (runs alongside everything; wraps up at release)

SPINE + 2 + 4 + 7 + 8 + 10 ──> 11
2 + 3 + ADR 0032 accepted ──> 12  (post-GA)
2 + ADR 0033 accepted ──> 13  (post-GA)
4 + ADR 0035 accepted ──> 14  (post-GA; S11 before release)
6 + 14 + ADR 0036 accepted ──> 15  (post-GA; S12 before release)
2 + 14 (agent adapters) + ADR 0037 accepted ──> 16  (post-GA; S11 step mode before release)
2 + ADR 0038 accepted ──> 17  (post-GA)
3 + ADR 0041 accepted (+ S13 for step access) ──> 18  (post-GA)
2 + ADR 0040 accepted ──> 19  (post-GA)
1 + 6 + 21 + ADR 0048/0048 accepted (+ S14 for Kata) ──> 20  (post-GA)
1 + 6 + ADR 0049 accepted ──> 21  (post-GA)
14 (agent adapters) + 17 + ADRs 0051, 0052 accepted + S11 + S16 ──> 22  (post-GA)
20 + 22 + ADRs 0053, 0054, 0056 accepted + S15 ──> 23  (post-GA)
21 + 23 + ADR 0055 accepted + S17 ──> 24  (post-GA)
8 + ADR 0060 accepted ──> 25  (post-GA)
3 + ADR 0061 accepted (+ 18 Part A for check runs) ──> 26  (post-GA)
3 + 16 + ADR 0063 accepted (+ 18 Part C for pushing) ──> 28  (post-GA)
```

| Phase | Track | Depends on |
|---|---|---|
| [0 — Foundation & contracts](phases/00-foundation.md) | Spine | week-0 spikes; blocks every other phase |
| [1 — Container and CLI](phases/01-container-cli.md) | Spine | 0 |
| [5 — Previews per worktree](phases/05-previews.md) | Spine | 1 |
| [6 — Shared memory](phases/06-memory.md) | Spine | 1 (in parallel with 5) |
| [2 — Workflow core](phases/02-workflow-core.md) | Automation | spine |
| [3 — Integrations](phases/03-workflow-integrations.md) | Automation | 2 |
| [4 — Workflow UI and agent authoring](phases/04-workflow-ui.md) | Automation | 3 |
| [7 — macOS app](phases/07-macos.md) | Platform | spine (MVP cut 7) |
| [8 — Distribution and updates](phases/08-distribution.md) | Platform | 7 |
| [9 — Unified usage](phases/09-usage.md) | Optional | spine; not a GA gate |
| [10 — Documentation and landing page](phases/10-docs-landing.md) | Product/docs | 0; documentation tracks the real APIs |
| [11 — Hardening and GA](phases/11-hardening.md) | Quality | spine + 2 + 4 + 7 + 8 + 10 |
| [12 — Await steps](phases/12-await-steps.md) | Automation (post-GA) | 2, 3; [ADR 0032](adr/0032-await-event-steps.md) accepted |
| [13 — Workflow library](phases/13-workflow-library.md) | Automation (post-GA) | 2; [ADR 0033](adr/0033-workflow-library.md) accepted |
| [16 — Agent steps](phases/16-agent-steps.md) | Automation (post-GA) | 2; Phase 14's agent adapters; [ADR 0037](adr/0037-agent-steps.md) accepted; spike S11 |
| [17 — Call steps](phases/17-call-steps.md) | Automation (post-GA) | 2; [ADR 0038](adr/0038-call-workflow-steps.md) accepted |
| [18 — GitHub App mode](phases/18-github-app.md) | Automation (post-GA) | 3; [ADR 0041](adr/0041-github-app-mode.md) accepted; spike S13 before step access |
| [19 — Multi-runner scale-out](phases/19-multi-runner.md) | Platform (post-GA) | 2; [ADR 0040](adr/0040-multi-runner-scale-out.md) accepted |
| [20 — Browser desktop and microVM sessions](phases/20-browser-microvm.md) | Platform (post-GA) | 1, 6, 21; [ADR 0048](adr/0048-microvm-runtime.md) and [ADR 0050](adr/0050-session-desktop.md) accepted; spike S14 before the Kata runtime |
| [21 — Vault](phases/21-vault.md) | Platform (post-GA) | 1, 6; [ADR 0049](adr/0049-vault.md) accepted |
| [22 — Bots](phases/22-bots.md) | Bots (post-GA) | Phase 14's agent adapters; 17 (parking and wake reused by the `bot` step); [ADR 0051](adr/0051-bots.md) and [ADR 0052](adr/0052-bot-inbox-and-delegation.md) accepted; spikes S11 and S16 |
| [23 — Computers, browser tools and takeover](phases/23-computers.md) | Bots (post-GA) | 20, 22; [ADR 0053](adr/0053-computers.md), [ADR 0054](adr/0054-browser-tools.md) and [ADR 0056](adr/0056-computer-takeover.md) accepted; the resolved-address guard in the egress proxy; spike S15 |
| [24 — Vault sign-in](phases/24-vault-sign-in.md) | Bots (post-GA) | 21, 23; [ADR 0055](adr/0055-vault-sign-in.md) accepted; spike S17 |
| [25 — Automatic updates](phases/25-auto-update.md) | Platform (post-GA) | 8; [ADR 0060](adr/0060-automatic-updates.md) accepted |
| [26 — Commit checks](phases/26-commit-checks.md) | Automation (post-GA) | 3; [ADR 0061](adr/0061-commit-checks.md) accepted; Phase 18 Part A before GitHub check runs |
| [27 — User accounts and strong sign-in](phases/27-accounts.md) | Platform (post-GA) | 4; [ADR 0062](adr/0062-accounts-strong-sign-in.md) accepted |
| [28 — Software factory](phases/28-software-factory.md) | Automation (post-GA) | 3, 16; [ADR 0063](adr/0063-software-factory.md) accepted; Phase 18 Part C (and spike S13) before agent steps push |
| [29 — Sign-in with OpenID providers](phases/29-oidc.md) | Platform (post-GA) | 27; [ADR 0064](adr/0064-oidc-sign-in.md) accepted |

## Rules for every phase

Each phase file lists only its objective, deliverables, and acceptance criteria. These rules apply to all of them:

- **Entry:** the phase's dependencies are done, its phase-gated spikes in the [feasibility gate](02-decisions-risks.md#feasibility-gate) have passed, and no [open item](02-decisions-risks.md#open-items) blocks it.
- **Tests:** deliverables ship with unit, integration, E2E (critical flows only), and regression tests as defined in [05-engineering](05-engineering.md#test-strategy).
- **Exit (review checkpoint):** do not advance until every acceptance criterion is green.
- **Decisions:** record new decisions as an ADR in [`adr/`](adr/) and add a row to the [decision index](02-decisions-risks.md#decision-index).

## Status

State of each phase against its acceptance criteria. Each phase file ticks what is done and annotates what is open.

| Phase | State | Open |
|---|---|---|
| [0 — Foundation](phases/00-foundation.md) | Done | — |
| [1 — Container and CLI](phases/01-container-cli.md) | Done on Linux | The macOS half of "`icaro sh` preserves the UID" and the Keychain backend have not run on a Mac; the agent base image is built and pushed by the release workflow but no release has run yet |
| [2 — Workflow core](phases/02-workflow-core.md) | Done | — |
| [3 — Integrations](phases/03-workflow-integrations.md) | Done | Spike S8: the bundled manifests are checked against documented payload fixtures, not the live APIs |
| [4 — Workflow UI and agent authoring](phases/04-workflow-ui.md) | Done | The run graph is read-only; drag/drop editing is deferred, as planned |
| [5 — Previews](phases/05-previews.md) | Done on Linux | An agent-container edit reaching the preview is verified on Linux (`hack/e2e`); macOS is not (spike S1); DNS-01/TLS is deferred |
| [6 — Shared memory](phases/06-memory.md) | Done | The importers are prototypes over assumed export formats |
| [7 — macOS app](phases/07-macos.md) | Built; not run on a Mac | The tray app, notifications, launch at login and tray-only mode are built ([ADR 0027](adr/0027-desktop-app.md)), tested in CI and run on Linux. The clean-install smoke test needs macOS hardware, and notarization needs an Apple Developer ID (spike S9) |
| [8 — Distribution](phases/08-distribution.md) | Done on Linux | A fresh install on macOS |
| [9 — Usage](phases/09-usage.md) (optional) | Done | Only Claude Code transcripts are parsed; other CLIs wait on spike S10 |
| [10 — Docs and landing page](phases/10-docs-landing.md) | Done | — |
| [11 — Hardening and GA](phases/11-hardening.md) | Done on Linux | macOS/Docker Desktop smoke tests and the public beta; a real Docker daemon restart is simulated, not exercised ([ADR 0024](adr/0024-hardening-budget.md) records the budget) |
| [12 — Await steps](phases/12-await-steps.md) | Done | The Docker-backed restart test runs only in the `integration` job; the real-webhook path is tested over HTTP in the unit suite, since it needs no Docker |
| [13 — Workflow library](phases/13-workflow-library.md) | Not started | Waits on [ADR 0033](adr/0033-workflow-library.md) being accepted |
| [14 — Workflow assistant chat](phases/14-workflow-assistant.md) | Built; S11 open | Every deliverable is built and tested end to end with a fake CLI. Open: spike S11 (real Claude/Codex logins: flags, recorded streams, start-up time), and the two acceptance runs that need a real subscription and a real API key |
| [15 — Memory distiller](phases/15-memory-distiller.md) | In progress | [ADR 0036](adr/0036-local-memory-distiller.md) is accepted. Spike S12 passed on the build machine's CPU; the 8 GB laptop, Mac, GPU and person-graded set are still open |
| [16 — Agent steps](phases/16-agent-steps.md) | Built; S11 open | Every deliverable is built and tested, end to end against Docker with a fake CLI. Open: spike S11 in step mode (real Claude/Codex logins: flags, recorded streams, inject) and the acceptance run with a real subscription |
| [17 — Call steps](phases/17-call-steps.md) | Built | Every deliverable is built and tested: the engine and service end to end with a fake Docker, and the store on SQLite and Postgres. [ADR 0038](adr/0038-call-workflow-steps.md) is accepted |
| [18 — GitHub App mode](phases/18-github-app.md) | In progress | Part A (provider and manifests) and Part B (setup: App Manifest flow, UI, status and doctor) built; Spike S13 passed against a fake GitHub ([results](../../hack/spike-s13/RESULTS.md)); Part C (step access: the `github` step field, the relay's GitHub target, the repository cache's read token) built and tested against fakes; the live run with a test App, for S13 and Part C, is open |
| [19 — Multi-runner scale-out](phases/19-multi-runner.md) | Not started | Waits on [ADR 0040](adr/0040-multi-runner-scale-out.md) being accepted |
| [20 — Browser desktop and microVM sessions](phases/20-browser-microvm.md) | Built; S14 open | Parts A–C are built and tested. The browser image and the desktop viewer were checked end to end against Docker. Open: spike S14 on a KVM host (which also pins the opt-in `kata` CI job), the Kata acceptance run, and Claude Code driving the `browser` tools with a real login |
| [21 — Vault](phases/21-vault.md) | Built | Every deliverable is built and tested, the store on SQLite and Postgres, with the web UI's Vault page and `docs/vault.md` |
| [22 — Bots](phases/22-bots.md) | Built; S11 and S16 open | [ADR 0051](adr/0051-bots.md) and [ADR 0052](adr/0052-bot-inbox-and-delegation.md) are accepted. Every deliverable is built and tested, end to end against Docker with a fake CLI, except a bot's computer, which comes with Phase 23. Open: spikes S11 and S16, which must pass on real logins before bots are released |
| [23 — Computers](phases/23-computers.md) | Started | [ADR 0053](adr/0053-computers.md), [ADR 0054](adr/0054-browser-tools.md) and [ADR 0056](adr/0056-computer-takeover.md) are accepted, with coding-session computers, session desktops on computers, snapshot images and `browser_steps` in scope. Built and tested on runc and runsc, with the Bots page's computer panel, takeover cards, the desktop app's handoff notifications, the computer doctor checks and [docs/computers.md](../../docs/computers.md). Open: the acceptance tests, and spike S15, which needs a KVM host and Docker Desktop for macOS, and must pass before computers are released |
| [24 — Vault sign-in](phases/24-vault-sign-in.md) | Not started | Waits on Phase 23, on [ADR 0055](adr/0055-vault-sign-in.md) being accepted, and on spike S17 |
| [25 — Automatic updates](phases/25-auto-update.md) | Done | [ADR 0060](adr/0060-automatic-updates.md) is accepted. The checker, notices, background install, quiet moments (takeovers included, through Phase 23's desktop viewers), handoff watcher, rollback, web UI, desktop app and `release.json` in the release pipeline are built, and the acceptance runs pass in `hack/e2e` |
| [26 — Commit checks](phases/26-commit-checks.md) | Done | Parts A (reporter, GitLab and GitHub commit statuses) and B (GitHub check runs, annotations, rerun) are built, and the acceptance runs pass in `hack/e2e` against a fake GitHub and GitLab. A check created just before a crash is found again by `external_id` (the reporter's `find`), not created twice |
| [27 — User accounts](phases/27-accounts.md) | Built; real-passkey exit open | Built and tested. The exit runs in CI in Chromium with its virtual authenticator (`web/e2e/accounts.spec.ts`): enrollment, passkey and recovery-code sign-in, a refused token, and the lockout. Open: the manual run with real passkeys in Chrome, Safari and Firefox, which the phase file lists |
| [28 — Software factory](phases/28-software-factory.md) | Built; exit open | [ADR 0063](adr/0063-software-factory.md) is accepted. Parts A–D are built: agent steps push through the relay within their `push` list, and `hack/e2e` drives an issue from `icaro:triage` to an open pull request against a fake GitHub. Open: the acceptance runs on a real repository, which the phase file lists |
| [29 — OpenID sign-in](phases/29-oidc.md) | In progress | Built and tested against a fake provider; the exit check against a real Okta tenant is open |

Open spikes:

- S1: macOS file propagation.
- S4: every agent CLI authenticates from the seeded home alone, and accepts the placeholder key and base URL of an `inject` profile ([ADR 0028](adr/0028-credential-injection.md)) without prompting or calling paths outside the allowlist. This needs real logins.
- S5: microVM isolation on macOS (Apple Containerization). Linux passed with gVisor ([ADR 0029](adr/0029-gvisor-runtime.md)).
- S7: `.test` resolution with VPNs.
- S8: manifests against the live APIs.
- S9: Wails v3. The app is built; the clean-install run on a Mac is open.
- S11: a headless chat turn on a subscription login, for the workflow assistant ([ADR 0035](adr/0035-workflow-assistant-chat.md)). The recorder is built ([`hack/spike-s11`](../../hack/spike-s11/main.go)) and runs in the e2e suite with a fake CLI; it has not run on real logins, and it does not cover the step mode Phase 16 needs.
- S12: small local models (CPU tier and up) distilling assistant chats into memory within a time and quality budget ([ADR 0036](adr/0036-local-memory-distiller.md)). Not started.
- S14: Kata Containers under Docker for microVM sessions ([ADR 0048](adr/0048-microvm-runtime.md)). Not started; it needs a host with KVM.
- S15: Chrome on Xvfb under the container baseline on Kata, runsc and runc, driven only through a DevTools pipe over a `docker exec` bridge ([ADR 0053](adr/0053-computers.md)). Not started.
- S16: agent CLIs resume a bot's conversation from a kept home layer across container restarts, upgrades and re-seeds ([ADR 0051](adr/0051-bots.md)). The harness is built ([`hack/spike-s16`](../../hack/spike-s16/main.go)) and runs in the e2e suite with a fake CLI; it has not run on real logins.
- S17: protected vault entry on real login forms, and refusal of hostile ones ([ADR 0055](adr/0055-vault-sign-in.md)). Not started.

S2 (home overlay, on Linux), S3 (MCP transport, [ADR 0019](adr/0019-memory-mcp-transport.md)) and S6 (heterogeneous compose, [ADR 0026](adr/0026-preview-port-discovery.md)) have passed.

## Existing code

The first Go code was built from the superseded `docs/` plan ([ADR 0008](adr/0008-blueprint-supersedes-engine-design.md)). Each phase migrated the rows assigned to it; every row is now migrated:

| Area | Code today | Blueprint target | Phase |
|---|---|---|---|
| Process & transport | **Done (Phase 0):** one daemon per user (`internal/daemon`: flock lock, PID, `0600` Unix socket); TCP only with `--listen` and a token, plus the on-demand loopback UI listener ([ADR 0023](adr/0023-browser-access.md)) | One daemon with lock/socket/PID; Unix socket by default, TCP only with `--listen` + token | 0 |
| Secret storage | **Done (Phase 1):** master key in the macOS Keychain / Secret Service, password-protected file fallback; `ICARO_MASTER_KEY` stays as a headless override | OS keychain / secret store; encrypted-file fallback only after an explicit password | 1 |
| Workspace & sessions | **Done (Phases 1–2):** session worktrees bind-mounted at `/workspace`, `sessions` table with startup reconciliation, one run session per workflow run ([ADR 0010](adr/0010-run-sessions.md)) | Session worktree bind mount; `sessions` table + startup reconciliation | 1 |
| Sandbox selection | **Done (Phases 1–2):** per-profile egress allowlist on an internal network with a proxy ([ADR 0012](adr/0012-egress-proxy-and-home-layers.md)); workflow steps use `workflows.profile` | Per-profile policy with a mandatory egress allowlist (O2) | 1–2 |
| Step forms | **Done (Phase 2):** `image` + `command`; `uses` steps run through the integration action executor; `approval` and `wait` steps park the run ([ADR 0030](adr/0030-approval-wait-steps.md)) | `image` + `command`; `uses:` integration actions | 2 (`image`), 3 (`uses`) |
| Interpolation & gating | **Done (Phase 2):** `${{ }}` and `when` ([ADR 0009](adr/0009-expression-language.md)) | `${{ }}`, `when` (O3) | 2 |
| Step graph & retry | **Done (Phase 2):** DAG with `needs`, integer `retry` ([ADR 0013](adr/0013-workflow-execution-semantics.md)) | DAG with `needs`; integer `retry` per the schema | 2 |
| Schema | **Done (Phase 2):** generated from the Go types, drift-tested against the contract | Generated output equal to the [blueprint contract](schemas/workflow.schema.json) (drift test) | 2 |
| Triggers | ~~`on.webhook` at `/hooks/{workflow}/{token}` with the raw body as input; `on.schedule`~~ Done: `internal/integration` serves `/hooks/<integration>` and `/hooks/webhook/<token>` with normalized `trigger.*`, and `internal/scheduler` fires `cron` triggers ([ADR 0015](adr/0015-manifest-schema-webhook-pipeline.md), [0016](adr/0016-pack-loading-action-execution.md)) | `triggers:` (`manual`, `cron`, integration events) at `/hooks/<integration>` with normalized `trigger.*` | 3 |
| Credentials | ~~Named connections injected as `ICARO_CONN_*`~~ (removed). Done: Phase 1 stores agent credentials in profile homes and Phase 2 resolves `${{ secrets.* }}` in image steps; Phase 3: `icaro credential add` stores host-bound `<integration>.<name>` secrets used only by the action executor | `${{ secrets.* }}`; host-bound integration credentials; agent creds in the profile home | 1 (home), 3 (integrations) |

Kept as is: the SQLite + Postgres store with portable SQL and per-dialect migrations, the sandbox hardening flags, log scrubbing, hashed API tokens, run-lineage columns, and the image-step I/O contract (`hack/spike-io` checks it against a read-only root filesystem).

## Using simpler models

- **Mechanical tasks:** creating scaffolding, table-driven tests, fixtures, API docs, migrations, repetitive components, and lint fixes. Use a cheap/fast model.
- **Critical tasks:** threat model, concurrency model, Docker security policy, DAG executor, schema evolution, post-crash recovery, and releases. Use a more capable model with mandatory human review.
- **Rule:** the simple model does not decide architecture or change security boundaries; it implements tasks whose acceptance criteria are already locked down.
