#!/usr/bin/env bash
# Checks the daemon image under Docker Desktop on macOS (ADR 0062,
# docs/docker.md#macos-experimental). macOS support for the image stays
# experimental until this passes on a Mac.
#
#   hack/docker-macos-check.sh [IMAGE]     # default ghcr.io/ggrocco/icaro:edge
#
# It runs the daemon the way docs/docker.md describes for macOS (bridge
# network, a TCP listener published on 127.0.0.1, ICARO_HOME at its host
# path) in a scratch state root under $HOME, then checks what crosses
# Docker Desktop's VM: the Docker socket as your user, git on a shared
# repository, a session's worktree, the Unix sockets the daemon hands to
# containers, the web UI over TCP, and `icaro sh` through `docker exec`.
# It pulls the agent base image. It removes only what it created; set
# KEEP=1 to leave the state root and the containers for a look.
#
# It also runs on Linux, with the same layout, which is where it was
# written and tested.
set -uo pipefail

IMAGE=${1:-ghcr.io/ggrocco/icaro:edge}
PORT=${PORT:-18787}
NAME=icaro-macos-check
FAILED=0
declare -a RESULTS=()

pass() { RESULTS+=("PASS  $1"); echo "PASS  $1"; }
fail() { RESULTS+=("FAIL  $1${2:+: $2}"); echo "FAIL  $1${2:+: $2}"; FAILED=1; }
info() { echo "....  $*"; }

for bin in docker curl git; do
	command -v "$bin" >/dev/null || { echo "needs $bin" >&2; exit 2; }
done
docker info >/dev/null 2>&1 || { echo "the Docker engine is not running" >&2; exit 2; }

WORK=$(mktemp -d "$HOME/.icaro-macos-check.XXXXXX")
HOMEDIR=$WORK/home
REPO=$WORK/repo
mkdir -p "$HOMEDIR" "$REPO"
PASSWORD=$(LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 32)
before_containers=$(docker ps -aq --no-trunc | sort)
before_networks=$(docker network ls -q --no-trunc | sort)

# shellcheck disable=SC2329 # run by the EXIT trap
cleanup() {
	if [ "${KEEP:-}" = 1 ]; then
		echo "KEEP=1: left $WORK and container $NAME"
		return
	fi
	[ -n "${SID:-}" ] && docker exec "$NAME" icaro session rm "$SID" --yes >/dev/null 2>&1
	docker rm -f "$NAME" >/dev/null 2>&1
	# Only what this run created: egress proxies and their networks.
	comm -13 <(echo "$before_containers") <(docker ps -aq --no-trunc | sort) | while read -r id; do
		case $(docker inspect -f '{{.Name}}' "$id" 2>/dev/null) in /icaro-*) docker rm -f "$id" >/dev/null 2>&1 ;; esac
	done
	comm -13 <(echo "$before_networks") <(docker network ls -q --no-trunc | sort) | while read -r id; do
		case $(docker network inspect -f '{{.Name}}' "$id" 2>/dev/null) in icaro-*) docker network rm "$id" >/dev/null 2>&1 ;; esac
	done
	# A session's home layer keeps the agent image's owner (uid 1000) on
	# copy-up, which is not yours when your uid is not 1000.
	if ! rm -rf "$WORK" 2>/dev/null; then
		docker run --rm --user 0:0 -v "$WORK:$WORK" --entrypoint find "$IMAGE" "$WORK" -mindepth 1 -delete
		rm -rf "$WORK"
	fi
}
trap cleanup EXIT

echo "image $IMAGE, scratch state root $HOMEDIR, $(uname -sm)"
docker pull -q "$IMAGE" >/dev/null 2>&1 || info "could not pull $IMAGE; using a local image of that name"

# 1. The Docker socket, as your user. The socket's group inside a
# container differs between engines, so it is read from one.
SOCK_GID=$(docker run --rm -v /var/run/docker.sock:/var/run/docker.sock --entrypoint stat "$IMAGE" -c %g /var/run/docker.sock 2>/dev/null)
USER_ARGS=(--user "$(id -u):$(id -g)" --group-add "${SOCK_GID:-0}")
if docker run --rm "${USER_ARGS[@]}" -v /var/run/docker.sock:/var/run/docker.sock --entrypoint docker "$IMAGE" version --format '{{.Server.Version}}' >/dev/null 2>&1; then
	pass "the Docker socket as uid $(id -u) with --group-add ${SOCK_GID:-0}"
else
	fail "the Docker socket as uid $(id -u) with --group-add ${SOCK_GID:-0}" "falling back to root for the rest"
	USER_ARGS=()
fi

MOUNTS=(-v /var/run/docker.sock:/var/run/docker.sock -v "$WORK:$WORK" -e ICARO_HOME="$HOMEDIR" -e ICARO_PASSWORD="$PASSWORD")

# 2. A state root on the shared file system.
if docker run --rm "${USER_ARGS[@]}" "${MOUNTS[@]}" "$IMAGE" init >/dev/null 2>&1; then
	pass "icaro init on a state root under \$HOME"
else
	fail "icaro init on a state root under \$HOME"
	exit 1
fi

# 3. The daemon, on a bridge network, with TCP published on loopback.
if ! docker run -d --name "$NAME" "${USER_ARGS[@]}" "${MOUNTS[@]}" -p "127.0.0.1:$PORT:8788" \
	"$IMAGE" serve --listen 0.0.0.0:8788 --allow-remote >/dev/null; then
	fail "the daemon container starts"
	exit 1
fi
for _ in $(seq 30); do curl -sf -o /dev/null "http://127.0.0.1:$PORT/ui/" && break; sleep 1; done
if curl -sf -o /dev/null "http://127.0.0.1:$PORT/ui/"; then
	pass "the web UI on http://127.0.0.1:$PORT/ui/"
else
	fail "the web UI on http://127.0.0.1:$PORT/ui/" "$(docker logs "$NAME" 2>&1 | tail -3)"
	exit 1
fi

# 4. A token, and signing in to the UI with it over TCP.
TOKEN=$(docker exec "$NAME" icaro token create --name macos-check --scope admin 2>&1 | grep -o 'icaro_[A-Za-z0-9_-]*' | head -1)
if [ -n "$TOKEN" ] && curl -sf -o /dev/null -X POST -H 'X-Icaro-CSRF: 1' -H 'Content-Type: application/json' \
	-d "{\"token\":\"$TOKEN\"}" "http://127.0.0.1:$PORT/api/v1/ui/login"; then
	pass "sign-in to the UI with an API token"
else
	fail "sign-in to the UI with an API token"
fi
if [ -n "$TOKEN" ] && curl -sf -o /dev/null -H "Authorization: Bearer $TOKEN" "http://127.0.0.1:$PORT/api/v1/sessions"; then
	pass "the API over TCP with the token (what a host CLI with daemon.url uses)"
else
	fail "the API over TCP with the token"
fi

# 5. Setup and a session: git on a shared repository, a worktree, the
# agent container started by the daemon.
git -C "$REPO" init -q && git -C "$REPO" -c user.email=check@example.com -c user.name=check commit -q --allow-empty -m init
info "icaro setup (pulls the agent base image; this can take a few minutes)"
if docker exec "$NAME" icaro setup --yes >/dev/null 2>&1; then
	pass "icaro setup through docker exec"
else
	fail "icaro setup through docker exec" "$(docker exec "$NAME" icaro setup --yes 2>&1 | tail -2)"
fi
if out=$(docker exec "$NAME" icaro session create check --repo "$REPO" --profile shell 2>&1); then
	pass "a session on a repository under \$HOME (git worktree in the container)"
else
	fail "a session on a repository under \$HOME" "$(echo "$out" | tail -2)"
	exit 1
fi
SID=$(docker exec "$NAME" icaro session list --json 2>/dev/null | grep -o '"id": *"[0-9A-Z]*"' | head -1 | grep -o '[0-9A-Z]\{26\}')
SC=icaro-session-$(echo "$SID" | tr '[:upper:]' '[:lower:]')

# 6. The worktree in the agent container, both ways.
WT=$(docker exec "$NAME" icaro session list 2>/dev/null | awk -v id="$SID" '$1==id {print $NF}')
echo "from the host" >"$WT/probe-host.txt" 2>/dev/null
if [ "$(docker exec "$SC" cat /workspace/probe-host.txt 2>/dev/null)" = "from the host" ] \
	&& docker exec "$SC" sh -c 'echo from the agent > /workspace/probe-agent.txt' \
	&& [ "$(cat "$WT/probe-agent.txt" 2>/dev/null)" = "from the agent" ]; then
	pass "the worktree is shared between the Mac and the agent container"
else
	fail "the worktree is shared between the Mac and the agent container" "worktree $WT"
fi
# ls -n works the same on macOS and Linux, where stat does not.
# shellcheck disable=SC2012
info "files the agent wrote are owned by $(ls -ln "$WT/probe-agent.txt" 2>/dev/null | awk '{print $3":"$4}') on the host (you are $(id -u):$(id -g))"

# 7. The Unix sockets the daemon hands to containers. This is the open
# question: the daemon creates them on the shared file system from inside
# Docker Desktop's VM, and other containers connect to them there.
MCP='{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"check","version":"1"}}}'
reply=$(docker exec "$SC" curl -s --max-time 10 --unix-socket /icaro/mcp.sock -X POST -H 'Content-Type: application/json' -d "$MCP" http://icaro/mcp 2>/dev/null)
if grep -q '"result"' <<<"$reply"; then
	pass "the memory MCP socket answers from the agent container"
else
	fail "the memory MCP socket answers from the agent container"
fi
AGENT_IMAGE=$(docker inspect -f '{{.Config.Image}}' "$SC" 2>/dev/null)
# The sockets are 0600 and belong to the daemon's user, so the sibling
# runs as that user, as the containers the daemon starts do.
if [ ${#USER_ARGS[@]} -gt 0 ]; then SIBLING_USER=$(id -u):$(id -g); else SIBLING_USER=0:0; fi
while read -r sock; do
	[ -n "$sock" ] || continue
	docker run --rm --user "$SIBLING_USER" -v "$HOMEDIR/run:$HOMEDIR/run" --entrypoint curl "$AGENT_IMAGE" \
		-s -o /dev/null --max-time 5 --unix-socket "$sock" http://icaro/ >/dev/null 2>&1
	rc=$?
	# 7 is curl's "could not connect"; anything else reached a listener.
	if [ "$rc" -ne 7 ]; then pass "connect to ${sock#"$HOMEDIR"/} from a sibling container"; else fail "connect to ${sock#"$HOMEDIR"/} from a sibling container"; fi
done < <(docker exec "$NAME" find "$HOMEDIR/run" -type s 2>/dev/null)

# 8. A terminal command through docker exec (the docker CLI in the image).
if [ "$(docker exec "$NAME" icaro sh "$SID" -- echo through-docker-exec 2>/dev/null | tr -d '\000\r')" = "through-docker-exec" ]; then
	pass "icaro sh through docker exec"
else
	fail "icaro sh through docker exec"
fi

echo
echo "== summary ($(uname -sm), $(docker version --format 'engine {{.Server.Version}}' 2>/dev/null))"
printf '%s\n' "${RESULTS[@]}"
exit "$FAILED"
