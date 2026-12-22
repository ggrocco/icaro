# Run the daemon in Docker

The `icaro` daemon is published as a container image, so you can run it without installing a binary or building the UI ([ADR 0062](../blueprint/docs/adr/0062-published-daemon-and-edge-images.md)). The image holds `icaro serve` with the web UI embedded, plus `git`. It drives your host's Docker engine through its socket, like the native daemon does.

This is supported on **Linux**. On macOS, install the native binary ([quickstart](quickstart.md)): the daemon's Unix socket cannot cross Docker Desktop's VM, so a host CLI could not reach it.

## Images and tags

Every image is built for `linux/amd64` and `linux/arm64`, and signed with cosign. Each one comes with an SBOM and build provenance.

| Image | What it is | Release tags | Edge tags |
| --- | --- | --- | --- |
| `ghcr.io/ggrocco/icaro` | The daemon (root [`Dockerfile`](../Dockerfile)) | `vX.Y.Z`, `latest` | `edge`, `edge-<sha>` |
| `ghcr.io/ggrocco/icaro-agent-base` | The image agent sessions and workflow steps run in | `vX.Y.Z`, `latest` | `edge`, `edge-<sha>` |
| `ghcr.io/ggrocco/icaro-computer` | A [computer](computers.md): the browser desktop | `vX.Y.Z`, `latest` | `edge`, `edge-<sha>` |

Release tags come from [`release.yml`](../.github/workflows/release.yml) for each version. **Edge** tags come from [`edge.yml`](../.github/workflows/edge.yml) after each push to `main` whose CI passed. `edge` follows `main`, and `edge-<sha>` names one commit by the first 12 characters of its hash. Edge images are untested beyond CI. Use them to try a fix before it is released, not as your daily daemon.

## Why the paths must match

The daemon does not run your agents inside its own container. It asks the host's Docker engine to start them, and passes the paths of your worktrees, profile homes and sockets as bind mounts. The engine resolves those paths **on the host**. So the daemon must see each one at the same path the host does:

- `ICARO_HOME` (default `~/.icaro`) mounted at its host path, with `ICARO_HOME` set to it;
- every repository you start sessions from, mounted at its host path;
- `/var/run/docker.sock`.

Run the container as your own user (`--user "$(id -u):$(id -g)"`), so the files it writes in your worktrees are yours. Add the socket's group with `--group-add`. Use `--network host`, so the web UI's loopback listener and the preview router are on the host's loopback, as they are with the native daemon.

## Start it

Without an OS keychain in the container, the master key lives in an encrypted file. Its password comes from `ICARO_PASSWORD`. Keep it in a file only you can read:

```sh
install -m 600 /dev/null ~/.icaro-password.env
echo 'ICARO_PASSWORD=choose-a-long-password' > ~/.icaro-password.env
mkdir -p ~/.icaro
```

Initialize the state root once:

```sh
docker run --rm --user "$(id -u):$(id -g)" \
  -v "$HOME/.icaro:$HOME/.icaro" -e ICARO_HOME="$HOME/.icaro" \
  --env-file ~/.icaro-password.env \
  ghcr.io/ggrocco/icaro:latest init
```

Then start the daemon. Here, your repositories live under `~/src`:

```sh
docker run -d --name icaro --restart unless-stopped --network host \
  --user "$(id -u):$(id -g)" --group-add "$(stat -c %g /var/run/docker.sock)" \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$HOME/.icaro:$HOME/.icaro" -e ICARO_HOME="$HOME/.icaro" \
  -v "$HOME/src:$HOME/src" \
  --env-file ~/.icaro-password.env \
  ghcr.io/ggrocco/icaro:latest
```

`docker logs icaro` shows `daemon listening` with the socket's path.

## Use it

The daemon's socket is in `~/.icaro/run/icaro.sock`. A native `icaro` CLI on the host finds it there, so every command works as usual:

```sh
cd ~/src/myapp
icaro setup
icaro session create fix-login
icaro ui
```

Without a native CLI, run the one in the container. Name the repository with `--repo`, because the container's working directory is not yours:

```sh
docker exec -it icaro icaro session create fix-login --repo ~/src/myapp
docker exec icaro icaro ui --print
```

Run `icaro setup` before your first session, as with a native install: it writes the profiles and pulls the agent image.

Commands that open a terminal in a session (`icaro sh`, `icaro claude`, `icaro login`) attach with the `docker` CLI, so run them from a native CLI on the host.

If the daemon container is stopped, a native CLI starts a native daemon of its own on the same state root. Stop that one (`icaro service` or `kill`) before you start the container again; the two share a lock, so only one runs at a time.

## Upgrade

The binary in the image never replaces itself, whoever the container runs as. When a release is out, `icaro update --check`, the web UI and the desktop app say so and add that this daemon runs from a container image; `icaro update --yes` and `update.auto: install` refuse with the same reason. To move to a new release, pull and recreate the container:

```sh
docker pull ghcr.io/ggrocco/icaro:latest
docker rm -f icaro
# then the docker run command from "Start it"
```

Sessions re-attach after the restart, as they do after a native daemon restarts.

## Try edge images

Run the daemon from `ghcr.io/ggrocco/icaro:edge`, or pin one commit with `edge-<sha>`. Edge binaries report the version `edge-<sha>`, a development build, so the daemon never offers them a release update.

To run sessions on the edge agent image too, set the profiles' `image` in `~/.icaro/config/icaro.yaml` ([Profiles](sessions.md#profiles)), and `computers.image` for computers:

```yaml
profiles:
  claude:
    image: ghcr.io/ggrocco/icaro-agent-base:edge
computers:
  image: ghcr.io/ggrocco/icaro-computer:edge
```

A computer pins the digest its image resolves to on its first start. Moving `edge` does not change a running computer until you reset it ([The image](computers.md#the-image)).

## Check a signature

Release images are signed by `release.yml`, and edge images by `edge.yml`. Check the identity that matches the tag you pulled:

```sh
# a release
cosign verify ghcr.io/ggrocco/icaro@sha256:DIGEST \
  --certificate-identity-regexp '^https://github.com/ggrocco/icaro/\.github/workflows/release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

# an edge image
cosign verify ghcr.io/ggrocco/icaro@sha256:DIGEST \
  --certificate-identity-regexp '^https://github.com/ggrocco/icaro/\.github/workflows/edge\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Build it yourself

`make image-daemon` builds the daemon image from your checkout, web UI included, with Docker alone. It tags the image `ghcr.io/ggrocco/icaro:<git describe>`; set `DAEMON_IMAGE` to change that.
