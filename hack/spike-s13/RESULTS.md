# Spike S13 — results against a fake GitHub

Run on 2026-12-24 with `go run ./hack/spike-s13 -large 64`, on a Linux x86_64 cloud VM.

**What ran.** The spike stands up two things on loopback:

- **A fake GitHub over TLS.** It serves git smart HTTP through `git http-backend` and a small REST API. Both accept only the minted `ghs_` token, the way github.com does.
- **A prototype of the relay that [ADR 0041](../../blueprint/docs/adr/0041-github-app-mode.md) describes.** It speaks plain HTTP under `/github/git/` and `/github/api/`. It checks the step's placeholder and narrows each request to `acme/app`. It drops client credentials, adds the token, and filters the token out of responses.

The real tools then ran with only the environment a step with `github:` would get:

- the placeholder in `GITHUB_TOKEN` and `GH_TOKEN`;
- `GITHUB_API_URL`;
- the `insteadOf` rewrite in `GIT_CONFIG_COUNT`/`KEY`/`VALUE`;
- a scratch `HOME`;
- `HTTPS_PROXY` pointing at a closed port, so a tool that ignored the overrides could not reach the real GitHub.

**What it does not show.**

- **The real github.com.** It wasn't contacted. The fake speaks the same protocols, but the run against a test App on a scratch repository is still open.
- **A container.** The tools ran as host processes with a clean environment, not inside a step container behind a run's egress proxy.
- **The product relay.** The relay is a prototype in the spike, not `internal/inject`.

**Versions:** git 2.43.0, gh 2.89.0, Node 22.23.5 with `@octokit/rest` 22.0.1, curl 8.5.0, Go 1.26.

## Results

| Client | Case | Result |
|---|---|---|
| git | clone with the rewrite and `http.<relay>.extraHeader` | works; `origin` stays the relay URL |
| git | fetch | works |
| git | push a 64 MiB pack of random data | works (6 s); git sends it chunked, and the relay passes it on chunked |
| git | clone the large pack back | works (2 s) |
| git | push to another repository | refused by the relay (403) |
| git | clone with the rewrite only | refused: git sends a credential only after a 401, and only if a helper gives it one |
| git | clone with a credential helper that reads `GITHUB_TOKEN` | works |
| curl | read and write against `$GITHUB_API_URL` | work |
| curl | a response that names the token | reaches curl with the token replaced by `[REDACTED]` |
| curl | another repository, or `/user` | refused (403) |
| Octokit | `repos.get` and `issues.create` with `baseUrl: GITHUB_API_URL` | work; another repository is refused (403) |
| gh | `GH_HOST=<relay>` | does not work: gh treats any other host as GitHub Enterprise and calls `https://<host>/api/v3` |
| gh | `GITHUB_API_URL` alone | does not work: gh ignores it and calls `api.github.com` |
| gh | `GH_HOST=github.localhost`, `GH_ENTERPRISE_TOKEN` and `HTTP_PROXY` | works, read and write: gh speaks plain HTTP to `api.github.localhost` through the proxy, which can hand the host to the relay; another repository is refused |

**Token:** never seen on the client side, and the placeholder never reached the fake GitHub. The spike searched for the token in three places:

- every case's output;
- every file left in the scratch directory, outside the fake's own repositories;
- the environment and command line of each tool process and its children, sampled every 20 ms while it ran.

Before the cases, a self-check plants the token in a process environment and in a file. The run stops if either search misses it.

**Verdict:** pass. git and all three API clients (curl, Octokit, gh) work through the relay, and the token was never seen.

## What changed because of it

- **git needs the placeholder sent up front.** The `insteadOf` rewrite alone gets a 401 and a prompt, because git sends a credential only after a challenge, and only from a helper. The step's git config therefore also sets `http.<relay>/github/git/.extraHeader` to `Authorization: Bearer <placeholder>`. That header goes only to the relay's prefix. A credential helper also works; it stays a fallback the relay accepts (Basic auth, with the placeholder as the password).
- **The relay must stream request bodies as they come.** Large pushes are chunked, so a git request can arrive with no `Content-Length`. The relay must not drop `Content-Length` from a request that has one. It must drop it from responses it filters, because filtering can change the length.
- **gh works only through its development host.** gh 2.89 has no setting for a plain-HTTP API base URL. It works with `GH_HOST=github.localhost` and `GH_ENTERPRISE_TOKEN=<placeholder>` when the egress proxy hands plain-HTTP requests for `api.github.localhost` to the relay. That host is gh's own development host, not a documented interface, so a gh release could change it. Step access therefore offers it as an extra, and git, curl and Octokit stay the supported clients.
- **No tool needs `github.token_in_env`.** The fallback stays in ADR 0041 for tools that cannot take a base URL, but none of the four tested here needs it.

## Still open

- **The live run.** It needs a test App installed on a scratch repository, and the tools inside a step container behind a run's egress proxy, reaching the injector over the inject listener. It uses the same tools and cases, plus a private repository and a pull request created with `gh pr create`.
- **The real relay.** The checks the prototype made become `internal/inject`'s `github` target in Phase 18 Part C, tested there with this fake.
