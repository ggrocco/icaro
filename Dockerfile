# Ícaro daemon image (ADR 0062): `icaro serve` with the web UI embedded,
# published as ghcr.io/ggrocco/icaro by release.yml (a version and
# `latest`) and edge.yml (`edge` and `edge-<sha>` from main).
#
# The daemon drives the host's Docker engine and bind-mounts host paths
# (worktrees, profile homes, sockets) into the containers it starts, so it
# must see ICARO_HOME and your repositories at the same paths as the host.
# On Linux:
#
#   docker run -d --name icaro --network host \
#     --user "$(id -u):$(id -g)" --group-add "$(stat -c %g /var/run/docker.sock)" \
#     -v /var/run/docker.sock:/var/run/docker.sock \
#     -v "$HOME/.icaro:$HOME/.icaro" -e ICARO_HOME="$HOME/.icaro" \
#     -v "$HOME/src:$HOME/src" -e ICARO_PASSWORD \
#     ghcr.io/ggrocco/icaro:latest
#
# On macOS (experimental) the daemon listens on TCP instead, published on
# the Mac's loopback: docs/docker.md#macos-experimental. docs/docker.md has
# the whole procedure. Build from the repository root:
#   make image-daemon
#
# Every base image is pinned by digest (Dependabot bumps them). The UI and
# the binary build on the builder's platform and cross-compile, so the arm64
# image needs no emulation but for its last stage.

FROM --platform=$BUILDPLATFORM node:24-trixie-slim@sha256:fc3d17e5f2086c620cceb5410af6a7b1e44e6e3079865fbd991101784c896fe6 AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26-trixie@sha256:b2c8c53becd3d01a624909c470eb30447fd04bbdd6785b24dfc6ec9842f73045 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist/ web/dist/
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X icaro/internal/cli.version=${VERSION}" -o /out/icaro ./cmd/icaro

# Debian rather than distroless: the daemon runs git for worktrees, the
# project identity and integration packs. The docker CLI is for the
# commands that open a terminal in a container (icaro login, sh, claude,
# session attach): run through `docker exec -it`, they reach the engine by
# the same mounted socket as the daemon.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates docker-cli git tini \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/icaro /usr/local/bin/icaro
# The marker makes the daemon never replace this binary, and tell the user
# to pull a newer image instead (internal/update, ContainerMarkerFile).
RUN touch /usr/local/bin/.icaro-container
# Run it as the host user (--user uid:gid), who owns the repositories and
# has no passwd entry here: HOME only gives git a writable place.
ENV HOME=/tmp
USER 65532:65532
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/icaro"]
CMD ["serve"]
