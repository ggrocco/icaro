# Run the daemon in Docker

The `icaro` daemon is published as a container image, so you can run it without installing a binary or building the UI ([ADR 0062](../blueprint/docs/adr/0062-published-daemon-and-edge-images.md)). The image holds `icaro serve` with the web UI embedded, plus `git` and the `docker` CLI. It drives your host's Docker engine through its socket, like the native daemon does.

This is supported on **Linux**. On macOS it is **experimental**: see [macOS (experimental)](#macos-experimental). The native binary and the desktop app remain the supported way to run Ícaro on a Mac ([quickstart](quickstart.md)).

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

Commands that open a terminal in a session (`icaro sh`, `icaro claude`, `icaro login`, `icaro session attach`) attach with the `docker` CLI. Run them from a native CLI on the host, or through the container's own CLI with a terminal: `docker exec -it icaro icaro login claude`.

If the daemon container is stopped, a native CLI starts a native daemon of its own on the same state root. Stop that one (`icaro service` or `kill`) before you start the container again; the two share a lock, so only one runs at a time.

## macOS (experimental)

On a Mac, the daemon runs in Docker Desktop's Linux VM, not on the Mac itself. Three things change from Linux:

- **The CLI reaches the daemon over TCP, not the Unix socket.** A Unix socket does not cross the VM boundary. The daemon listens on TCP inside the container, Docker publishes that port on the Mac's loopback only, and a host CLI connects with a URL and an API token, as the [Windows client](windows.md#connect-it-to-a-daemon) does.
- **There is no host networking.** `--network host` does not put the daemon on the Mac's loopback, so `icaro ui` cannot open its listener where a browser can reach it. Open the UI at the published port and sign in with a token instead.
- **Host-only commands run in the container.** `setup`, `login`, `sh`, `claude`, `token` and `doctor` act on the daemon's machine, which is now the VM. Run them with `docker exec`.

Paths still have to match. Docker Desktop shares `/Users` with its VM by default, so `~/.icaro` and repositories under your home work as they are. A repository elsewhere needs its folder added in Docker Desktop's **Settings → Resources → File sharing**.

**What is not verified yet.** This layout passes [`hack/docker-macos-check.sh`](../hack/docker-macos-check.sh) on Linux. It has not been run on a Mac. The open questions are:

- whether a container can connect to the Unix sockets the daemon creates in `~/.icaro/run` (the memory MCP, credential injection, computers), since inside a container they are created on Docker Desktop's shared file system;
- which user can reach Docker Desktop's socket from inside a container;
- whether git accepts repositories on the shared file system as owned by the container's user.

Run the check on your Mac before relying on this, and please report its summary:

```sh
hack/docker-macos-check.sh ghcr.io/ggrocco/icaro:edge
```

It uses a scratch state root under your home and removes what it created.

### Start it on macOS

Keep the password file as in [Start it](#start-it), then initialize and start the daemon. The TCP listener uses port 8788 inside the container, because `icaro ui` reserves 8787 there:

```sh
mkdir -p ~/.icaro
docker run --rm --user "$(id -u):$(id -g)" \
  -v "$HOME/.icaro:$HOME/.icaro" -e ICARO_HOME="$HOME/.icaro" \
  --env-file ~/.icaro-password.env \
  ghcr.io/ggrocco/icaro:latest init

docker run -d --name icaro --restart unless-stopped \
  --user "$(id -u):$(id -g)" --group-add 0 \
  -p 127.0.0.1:8787:8788 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$HOME/.icaro:$HOME/.icaro" -e ICARO_HOME="$HOME/.icaro" \
  -v "$HOME/src:$HOME/src" \
  --env-file ~/.icaro-password.env \
  ghcr.io/ggrocco/icaro:latest serve --listen 0.0.0.0:8788 --allow-remote
```

`--allow-remote` is needed because `0.0.0.0` is the container's own interface; the daemon logs a warning about it. What keeps the listener off your network is `-p 127.0.0.1:…`, which publishes it on the Mac's loopback only. Never publish it on another address. Every TCP request needs a token.

`--group-add 0` gives your user Docker Desktop's socket, which belongs to root inside containers. If the check reports that your user cannot reach the socket, leave out `--user` and `--group-add` and run the container as root.

### Use it on macOS

Create a token, then run `icaro setup`:

```sh
docker exec icaro icaro token create --name mac --scope admin
docker exec -it icaro icaro setup
```

Point a native CLI at the daemon with a client config file of its own, **not** `~/.icaro/config/icaro.yaml`. The daemon and the CLI inside its container read that file too, and with `daemon.url` in it, `docker exec icaro icaro …` would look for a daemon on the container's own loopback.

```sh
cat > ~/.icaro-client.yaml <<'EOF'
daemon:
  url: http://127.0.0.1:8787
  token: <the token>
EOF
chmod 600 ~/.icaro-client.yaml
export ICARO_CONFIG=~/.icaro-client.yaml
icaro session create fix-login --repo ~/src/myapp
```

With `daemon.url` set, the CLI never starts a daemon of its own. The [desktop app](desktop.md) takes the same file with `--config`.

Do not run host-only commands (`setup`, `login`, `sh`, `claude`, `token`, `doctor`, `migrate`) from a native CLI on the Mac. They do not go through the daemon: they would act on `~/.icaro` directly, beside the daemon running in the VM.

For the web UI, open `http://127.0.0.1:8787/ui/` and paste a token into the sign-in page.

Run the host-only commands through the container, with a terminal for the interactive ones:

```sh
docker exec -it icaro icaro login claude
docker exec -it icaro icaro sh fix-login
docker exec icaro icaro doctor
```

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
