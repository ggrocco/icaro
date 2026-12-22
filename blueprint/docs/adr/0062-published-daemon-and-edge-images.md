# ADR 0062 — Published daemon image and edge images from main

**Status:** Accepted.

Relations:
- Extends [ADR 0021](0021-release-signing-and-updates.md): releases also publish the daemon as a container image, signed with cosign keyless like the agent images.
- Keeps [ADR 0001](0001-single-daemon.md): the container is the one daemon per user, holding the same lock on the same state root.
- Amends [ADR 0060](0060-automatic-updates.md): install detection gains a container marker, and a daemon in the image never replaces its own binary.

## Context

Releases publish the agent base image, the browser image and the computer image to GHCR. They are built only when a `v*` tag is pushed. Two gaps make Docker-based development slower than it needs to be:

- **The daemon itself is not published.** The root `Dockerfile` existed, but no workflow built it, and it could not have worked: it was distroless, with no `git` for worktrees, it did not build the web UI, and its `serve --listen 0.0.0.0:8787` is refused without `--allow-remote`. Trying Ícaro meant installing a binary, and trying a branch meant a Go and Node toolchain.
- **Nothing is published between releases.** To try a change merged to `main`, a contributor had to build the agent and computer images locally (`make image-agent`, `make image-computer`), which takes minutes and downloads Node and Chrome.

## Decision

### 1. The daemon image

The root `Dockerfile` builds `ghcr.io/ggrocco/icaro`: the web UI (Node stage), a static `icaro` cross-compiled on the builder's platform (Go stage), and a Debian slim runtime with `git`, `ca-certificates` and `tini`. Every stage's base is pinned by digest, and Dependabot bumps them. The default command is `icaro serve`, on the Unix socket only. The default user is unprivileged, and the guide runs it as the host user.

The daemon drives the host's Docker engine and passes host paths as bind mounts. So the supported way to run it (`docs/docker.md`) mounts the Docker socket, `ICARO_HOME` and the repositories **at their host paths**, with `--network host`. The host CLI then reaches the daemon through the socket in the bind-mounted state root, with no TCP listener and no token. This is supported on Linux.

**macOS is experimental.** Under Docker Desktop the daemon runs in a Linux VM, so a Unix socket on the Mac cannot reach it, and `--network host` does not put it on the Mac's loopback. The macOS layout in `docs/docker.md` differs in three ways:

- The daemon listens on TCP inside the container (`--listen 0.0.0.0:8788 --allow-remote`), published only on the Mac's loopback (`-p 127.0.0.1:8787:8788`). Port 8787 inside the container stays free for `icaro ui`'s listener.
- A native CLI connects with `daemon.url` and a token, from a client config file of its own. `~/.icaro/config/icaro.yaml` is shared with the daemon and the CLI in its container, and a `daemon.url` there would send their commands to the container's loopback.
- The browser signs in to the UI with a token, and host-only commands (`setup`, `login`, `sh`, `token`, `doctor`) run through `docker exec`. The image therefore carries Debian's `docker-cli`, which serves `login`, `sh`, `claude` and `session attach` on Linux too.

Docker Desktop shares `/Users` with the VM, so host paths still match. Three things are not verified on a Mac:

- whether a container can connect to a Unix socket the daemon created on that shared file system (the memory MCP, credential injection, computers);
- which user reaches Docker Desktop's socket from inside a container;
- whether git accepts the shared repositories as owned by that user.

`hack/docker-macos-check.sh` checks each of them. It runs in CI on Linux, with the same layout, so it keeps working. Run on a Mac, it settles whether macOS stops being experimental. If the sockets fail, the fix is the socketless transport [ADR 0048](0048-microvm-runtime.md) gives Kata sessions (the memory MCP through the egress proxy's relay, with the session's capability token), applied to a containerized daemon on macOS. That needs its own decision, because it changes how credentials are injected.

`release.yml` gains a `daemon-image` job, gated like the other image jobs (tag on `main`, full CI, the `release` environment). It pushes `vX.Y.Z` and `latest` for amd64 and arm64, with an SBOM and provenance, signed by digest. CI builds the image on every pull request and checks that it starts and serves the embedded UI.

### 2. Edge images

A new workflow, `edge.yml`, runs when a `ci` run for a push to `main` of this repository completes successfully. It builds the daemon, agent base and computer images from that commit and pushes them as `edge` and `edge-<first 12 hex of the sha>`. It never touches `latest` or a version tag.

- **Gate.** The `ci` run must be a push to this repository's `main` and must have succeeded. The commit must still be `main`'s tip: a slow run for an older commit does not move `edge` back. A newer run cancels an older one still building.
- **Privilege.** No environment and no secret: each job holds the workflow's `GITHUB_TOKEN` with `packages: write`, `contents: read` and `id-token: write` for signing. The checkout does not persist credentials.
- **Identity.** Edge images are signed with cosign keyless under `edge.yml`'s identity. A check that pins `release.yml` refuses them, so an edge image cannot pass for a release.
- **Version.** The binaries report `edge-<sha>`. It is not a release version, so the daemon treats it as a development build and never offers it a release update.

The browser image is not built on edge: it is being retired ([ADR 0053](0053-computers.md)), and the computer image replaces it.

## Consequences

- Trying Ícaro, or a commit on `main`, is a `docker pull`. A contributor can test against the published edge agent and computer images instead of building them.
- GHCR gains a package, `icaro`, created private on its first push like the others. A maintainer sets it to public once.
- Every push to `main` builds three multi-arch images. The arm64 daemon image cross-compiles, so only its last stage runs under emulation. The agent and computer images build under emulation, as they do for releases.
- The image puts a marker, `.icaro-container`, next to its binary. `internal/update` reads it before anything else and reports the install as `unsupported`, with the reason "this daemon runs from a container image; pull a newer image and recreate the container". So `icaro update`, `update.auto: install`, the web UI and the desktop app tell the user to pull a new image. None of them offers to replace a binary that the next container start would discard, even when the container runs as root and could write it.
