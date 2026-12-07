package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/creds"
	"icaro/internal/store"
)

// Execer runs a command inside a running container (docker exec).
type Execer interface {
	Exec(ctx context.Context, containerID string, o docker.ExecOptions, stdout, stderr io.Writer) (int, error)
}

// AssistRequest describes the assist session of one chat.
type AssistRequest struct {
	ChatID string
	// Profile defaults to assistant.profile (or the first profile with a
	// chat-capable agent).
	Profile string
	// ProjectID optionally scopes the assistant's memory reads.
	ProjectID string
}

// CreateAssist makes the assist session of a chat: a scratch workspace
// under ~/.icaro/assist/<chat>/workspace and an idle container. It starts
// at once below assistant.max_active, otherwise it waits as queued.
func (m *Manager) CreateAssist(ctx context.Context, req AssistRequest) (*Session, error) {
	if req.ChatID == "" || strings.ContainsAny(req.ChatID, `/\.`) {
		return nil, invalid("an assist session needs a chat id")
	}
	profile := req.Profile
	if profile == "" {
		profile = m.o.Config.AssistantProfile()
	}
	prof, ok := m.o.Config.Profiles[profile]
	if !ok {
		if profile == "" {
			return nil, invalid("no profile runs claude or codex; set assistant.profile")
		}
		return nil, invalid("unknown profile %q", profile)
	}
	if agent, err := creds.LookupAgent(prof.Agent); err != nil || !agent.CanChat() {
		return nil, invalid("profile %q cannot run the assistant: %v", profile, creds.ErrNoChat)
	}
	if req.ProjectID != "" {
		if _, err := m.o.Store.GetProject(ctx, req.ProjectID); err != nil {
			return nil, invalid("unknown project %q", req.ProjectID)
		}
	}
	pctx, cancel := context.WithTimeout(ctx, pingTimeout)
	err := m.o.Engine.Ping(pctx)
	cancel()
	if err != nil {
		return nil, &ErrUnavailable{Msg: "docker is not reachable, so the assistant cannot start: " + err.Error()}
	}
	dir := filepath.Join(m.layout.Assist(), req.ChatID, "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	m.chownForContainer(filepath.Dir(dir))
	row := &store.SessionRow{ID: store.NewID(), Kind: KindAssist, ProjectID: req.ProjectID, Profile: profile, WorktreePath: dir, Status: StatusQueued}
	if err := m.o.Store.CreateSession(ctx, row); err != nil {
		return nil, err
	}
	if err := m.requestStart(ctx); err != nil {
		return nil, err
	}
	settled, err := m.waitSettled(ctx, row.ID, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	return toSession(settled), nil
}

// TurnRequest is one headless turn: its id, the agent CLI command, its
// extra environment, and the message on stdin.
type TurnRequest struct {
	// ID names the turn among the session's running turns, so CancelTurn
	// stops this one only (a bot runs several at once).
	ID    string
	Cmd   []string
	Env   []string
	Stdin []byte
}

// TurnResult is how a turn's process ended.
type TurnResult struct {
	ExitCode int
	// Stderr is the tail of the process's standard error.
	Stderr string
}

// turnPIDDir holds a pid file per running turn inside the container, so
// CancelTurn can signal it (Docker cannot signal an exec). It is the
// container's tmpfs: a pid file never outlives the container, so a later
// cancel cannot hit a reused pid of an earlier container, even in a bot's
// home layer, which is kept across stops.
const turnPIDDir = "/tmp"

// turnIDRe is the shape of a turn id; it is part of a file name inside the
// container and of the cancel script.
var turnIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// turnLauncher starts a turn's command in its own session and process
// group, where setsid can wait for it (util-linux, in the agent images),
// so a cancel stops the CLI with every process it started. The group
// leader writes its pid, runs the command and removes the file. Without
// such a setsid the command replaces the shell, and a cancel stops the
// CLI alone. Its arguments: the leader's script, the pid file, the
// command.
const turnLauncher = `if setsid -w true >/dev/null 2>&1; then exec setsid -w sh -c "$0" "$@"; fi; ` +
	`f=$1; shift; echo $$ > "$f"; exec "$@"`

// turnLeader runs as the group leader: $0 is the pid file.
const turnLeader = `f=$0; echo $$ > "$f"; "$@"; rc=$?; rm -f "$f"; exit $rc`

// turnPIDFile is the pid file of turn id under dir.
func turnPIDFile(dir, id string) string { return dir + "/icaro-turn-" + id + ".pid" }

// turnCommand wraps cmd so its pid lands in pidFile.
func turnCommand(pidFile string, cmd []string) []string {
	return append([]string{"sh", "-c", turnLauncher, turnLeader, pidFile}, cmd...)
}

// turnEnv marks a turn's processes with its id, so a cancel signals a pid
// only while it is still that turn's: a pid file left by a turn that ended
// without removing it (no process group) may name a reused pid.
const turnEnv = "ICARO_TURN"

// cancelScript stops turn id under dir, or every turn when id is empty:
// TERM to each turn's process group (or its process, without one), up to
// five seconds for them to exit, then KILL. A pid file holds what the
// container wrote, so anything but digits is skipped, and so is a process
// whose environment does not name the turn. It runs as the container's
// own user, which could signal these processes anyway.
func cancelScript(dir, id string) string {
	files := `"` + dir + `"/icaro-turn-*.pid`
	if id != "" {
		files = `"` + turnPIDFile(dir, id) + `"`
	}
	// Each file read is removed at once: a turn that starts meanwhile
	// keeps its own.
	return `ps=; for f in ` + files + `; do [ -f "$f" ] || continue; p=$(cat "$f" 2>/dev/null); rm -f "$f"; ` +
		`case $p in ''|*[!0-9]*) continue;; esac; t=${f##*/icaro-turn-}; t=${t%.pid}; ` +
		`tr '\0' '\n' < /proc/"$p"/environ 2>/dev/null | grep -qxF "` + turnEnv + `=$t" || continue; ps="$ps $p"; ` +
		`kill -s TERM -- -"$p" 2>/dev/null || kill -s TERM "$p" 2>/dev/null; done; ` +
		`i=0; while [ $i -lt 5 ]; do up=; for p in $ps; do if kill -0 -- -"$p" 2>/dev/null || kill -0 "$p" 2>/dev/null; then up=1; fi; done; ` +
		`[ -z "$up" ] && break; sleep 1; i=$((i+1)); done; ` +
		`for p in $ps; do kill -s KILL -- -"$p" 2>/dev/null; kill -s KILL "$p" 2>/dev/null; done; exit 0`
}

// stderrTail is how much of a turn's stderr is kept.
const stderrTail = 4 << 10

// ErrNoExec reports a manager without an Execer.
var ErrNoExec = errors.New("this daemon cannot run commands in containers")

// RunTurn runs one turn in a running assist or bot session, streaming the
// command's stdout to out. Cancelling ctx stops reading; call CancelTurn
// to stop the process.
func (m *Manager) RunTurn(ctx context.Context, sessionID string, req TurnRequest, out io.Writer) (TurnResult, error) {
	row, err := m.turnRow(ctx, sessionID)
	if err != nil {
		return TurnResult{}, err
	}
	if len(req.Cmd) == 0 {
		return TurnResult{}, invalid("a turn needs a command")
	}
	if !turnIDRe.MatchString(req.ID) {
		return TurnResult{}, invalid("turn id %q: want 1-64 letters, digits, '-' or '_'", req.ID)
	}
	if row.Kind == KindBot {
		// A running turn keeps the bot from its idle stop, and counts
		// against bots.max_threads.
		if err := m.beginBotTurn(row.ID); err != nil {
			return TurnResult{}, err
		}
		defer m.endBotTurn(row.ID)
	}
	var errBuf tail
	code, err := m.o.Execer.Exec(ctx, row.ContainerID, docker.ExecOptions{
		Cmd: turnCommand(turnPIDFile(turnPIDDir, req.ID), req.Cmd), User: m.User(), Workdir: container.WorkspacePath,
		Env: append(slices.Clone(req.Env), turnEnv+"="+req.ID), Stdin: req.Stdin,
	}, out, &errBuf)
	_ = m.o.Store.HeartbeatSession(context.WithoutCancel(ctx), row.ID)
	return TurnResult{ExitCode: code, Stderr: errBuf.String()}, err
}

// CancelTurn stops turn turnID running in an assist or bot session, with
// the processes it started; an empty turnID stops every turn of the
// session. A turn that already ended is nothing to stop.
func (m *Manager) CancelTurn(ctx context.Context, sessionID, turnID string) error {
	if turnID != "" && !turnIDRe.MatchString(turnID) {
		return invalid("turn id %q: want 1-64 letters, digits, '-' or '_'", turnID)
	}
	row, err := m.turnRow(ctx, sessionID)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err = m.o.Execer.Exec(cctx, row.ContainerID, docker.ExecOptions{Cmd: []string{"sh", "-c", cancelScript(turnPIDDir, turnID)}, User: m.User()}, io.Discard, io.Discard)
	return err
}

// turnRow is a running session that takes headless turns: an
// assistant's or a bot's.
func (m *Manager) turnRow(ctx context.Context, sessionID string) (*store.SessionRow, error) {
	if m.o.Execer == nil {
		return nil, ErrNoExec
	}
	row, err := m.o.Store.GetSession(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.Kind != KindAssist && row.Kind != KindBot {
		return nil, invalid("session %s is not an assistant or bot session", sessionID)
	}
	if row.Status != StatusRunning || row.ContainerID == "" {
		return nil, invalid("session %s is %s, not running", sessionID, row.Status)
	}
	return row, nil
}

// tail keeps the last stderrTail bytes written to it. One exec goroutine
// writes and the caller reads after the exec returns.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > stderrTail {
		t.b = t.b[len(t.b)-stderrTail:]
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(string(t.b)) }
