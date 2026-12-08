# ADR 0059 — Mutation testing on changed code

**Status:** Accepted
- Complements [ADR 0025](0025-coverage-target-and-exceptions.md): coverage says a line ran under a test; mutation testing says a test would notice if the line were wrong.

## Context

The coverage gate (ADR 0025) holds `internal/*` packages at 95% of statements. A statement counts as covered when a test executes it, whether or not any assertion depends on what it did. A test that calls a function and checks nothing raises coverage as much as one that checks every branch, so the gate cannot tell a well-tested package from a merely exercised one.

Mutation testing measures the second thing. A tool makes one small change to the code at a time (a mutant: `<` becomes `<=`, `+` becomes `-`, a condition is negated), runs the tests that cover it, and records whether some test failed (the mutant is *killed*) or all passed (it *lived*). The share of covered mutants killed is the test suite's efficacy for that code.

Running every mutant of the codebase takes far longer than the unit suite, too long for every pull request. A pull request only needs its own changes checked.

## Decision

- **Tools.** Go: [Gremlins](https://gremlins.dev) (`github.com/go-gremlins/gremlins`, Apache-2.0), pinned in the Makefile (`GREMLINS_VERSION`) and run through `go run`, like actionlint and govulncheck, so it is not a module dependency and links into nothing. Its `--diff` mode mutates only the lines changed since a git reference. Web: [StrykerJS](https://stryker-mutator.io) (`@stryker-mutator/core` with `@stryker-mutator/vitest-runner`, Apache-2.0), exact-pinned web devDependencies that Dependabot updates with the rest of `web/`. They ship in no binary and are left out of `web/THIRD_PARTY_LICENSES.md`, which lists production dependencies.
- **Scope in CI.** Two jobs, `mutation-go` and `mutation-web`, run on pull requests only. Each mutates the code the pull request changed against the merge base with its target branch, and fails when fewer than **70%** of those mutants are killed (`MUTATION_THRESHOLD` in the Makefile).
  - Go counts mutants that some test reaches; a mutant no test runs is left to the coverage gate. The score is checked from Gremlins' JSON report (`hack/mutation-changed-go.sh`), because its own threshold fails a diff that reaches no mutant as 0%.
  - Web mutates the lines changed in every `.ts` module, and in a `.tsx` component only when it has its own `.test.tsx` beside it (`hack/mutation-changed-web.sh`). Stryker takes each file with the line ranges its diff adds, as Gremlins' `--diff` does for Go. Components are covered by the Playwright e2e suite, which mutation testing does not run.
  - A pull request that changes no mutable code passes without running a mutant.
- **Out of scope.** `hack/` (tooling), `examples/`, and the desktop module (`desktop/`, cgo, ADR 0027). Its logic lives in `internal/desktop`, which the root module's run covers. Tests tagged `integration`, `e2e` or `load` are not run against mutants.
- **Locally.** `make mutation` runs both tools over the whole codebase and only reports; `make mutation-go-diff` and `make mutation-web-diff` run the CI check. A line that cannot be tested usefully is marked `//nomutant` (Go) or `// Stryker disable next-line all` (TypeScript), with a reason.

## Consequences

- A change whose tests execute it but would not catch a mistake in it fails review in CI, with the surviving mutants listed in the job log (Go) or the uploaded HTML report (web).
- The threshold is a starting point. Raise it as packages reach it; a package that cannot meet it uses `//nomutant` with a reason rather than a lower global number.
- The jobs add minutes to a pull request in proportion to how much mutable code it changes, not to the size of the codebase.
- Gremlins is pre-1.0. Its flags or exit codes may change between releases; it is pinned, and a bump is a deliberate change to the Makefile.
