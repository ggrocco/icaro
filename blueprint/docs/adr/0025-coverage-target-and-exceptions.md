# ADR 0025 — Coverage target and its exceptions

**Status:** Accepted

## Context

The [engineering standards](../05-engineering.md#coverage) set a 95%+ statement target for the domain `internal/*` packages and require every exclusion to carry a comment and an ADR. Phase 0 reported coverage in CI but did not enforce it: most packages sat at 70–90%, and the adapters at the edge (`cli`, `app`, `container/docker`) were at 0–27% in the unit run. There was no rule a reviewer could point to, and no list of what is allowed to be lower and why.

## Decision

- **The gate.** `hack/covercheck` reads the unit profile of the Linux CI job (`go test -race -coverprofile`) and fails any package under `icaro/internal/` below **95%**. Only packages listed in `hack/covercheck/thresholds.txt` may sit lower. Each line there names the package, a floor, and a reason. The macOS job does not run the gate, because platform files make its numbers differ.
- **Exceptions cannot go stale.** The gate also fails when a listed package reaches 95% (remove the line), when its floor is 5 or more points under real coverage (raise the floor), or when a listed package no longer exists. New packages get the 95% target automatically.
- **Every other package meets 95% today.** That covers the domain and the composition root `internal/app` (96%), which is tested against SQLite and a fake Docker API on a Unix socket.
- **The exceptions:**

  | Package | Floor | Measured | Why it is lower |
  |---|---|---|---|
  | `internal/container/docker` | 0% unit; **75% in the integration job** | 78–79% integration | The Docker SDK adapter. Faking the Docker API to unit-test it would mock exactly the behaviour the integration tests exist to check ([test strategy](../05-engineering.md#pyramid)). The integration job runs with `-coverpkg=./internal/container/docker` and gates the adapter at 75%. What stays uncovered there is pass-through error handling after SDK calls and `PullImage` from a registry. |

- **`internal/cli` meets the target with no exception.** It had one (85%) because what was left read a TTY (`ReadSecret`, confirmations) or launched a browser (`ui`). Those edges now go through one seam, `console` in `term.go` (terminal detection, `stty`, opening a URL), which tests swap. A table test walks every command in the tree, once without a token and once against a daemon that refuses every request, and checks that each one fails instead of printing as if it had worked. That reaches the error return after every client call without a test per command.
- **`internal/localcmd` meets the target with no exception.** It had one (75%) when it split from `cli` ([ADR 0044](0044-thin-cli.md)): what was left started real side effects. Its commands now reach this machine only through one seam, `host` in `machine.go`: running `docker exec`/`docker run` attached to the terminal, terminal detection and secret input, the binary's path, the user's home, the service manager (`launchctl`, `systemctl`) and the image engine. These are the edges the [test strategy](../05-engineering.md#pyramid) lets a test fake. Everything else a command does runs for real in the unit tests: loading settings, a daemon API served by `httptest`, the SQLite store, the docker arguments built for a session, and the launchd/systemd units written under a temp home. The integration TTY test and the e2e suites still run the real edges.
- **Unreachable statements inside packages that meet the target are not annotated.** Examples are `crypto/rand` failures, `json.Marshal` of types that cannot fail, `chmod` failing on a file the process owns, and the other OS's branch of a platform switch. The 5% margin exists for them, and annotating each would cost more than it tells a reader. Where such a branch was simply dead (since Go 1.24, `crypto/rand.Read` never returns an error), it was removed rather than tested.
- **Whole-suite measurement.** `make cover-e2e` builds an instrumented binary, runs the unit, integration and e2e suites with `GOCOVERDIR`, and writes a merged profile. It is a diagnostic for finding untested areas, not a gate.

## Consequences

- A change that drops a package below its target fails CI with the package and the number. Lowering an exception's floor, or adding one, needs this ADR updated, so it gets reviewed as a decision.
- The integration job now also measures coverage. `-coverpkg` adds a few seconds to that job.
- Coverage numbers are statements, not decisions. The [standards](../05-engineering.md#coverage) still ask for every business decision and critical path to be tested; the gate is the floor, not the goal.
- Writing the tests found five product bugs, each fixed with a regression test:
  - `creds`: preparing a session home returned a home that did not exist, with no error, when the seed could not be read for a reason other than "not exist".
  - `expr`: parse errors inside `${{ }}` pointed too early by the amount of leading whitespace.
  - `workflow`: trigger field checks depended on trigger order when one event was not in the catalog.
  - `cli`: `preview logs` missed previews whose path went through a symlink.
  - `cli`: `icaro mcp` treated any directory under a symlink as a repository, because `isRepo` compared a resolved path with an unresolved one. Only the macOS job, whose temp dirs sit under a symlink, caught it.
- One behaviour is recorded by a test but not changed here: the preview and integration handlers return internal errors (such as `sql: database is closed`) as 400 with the raw message, where other handlers return an opaque 500.
