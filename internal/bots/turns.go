package bots

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"icaro/internal/assist/stream"
	"icaro/internal/config"
	"icaro/internal/creds"
	"icaro/internal/logs"
	"icaro/internal/mcp"
	"icaro/internal/session"
	"icaro/internal/store"
)

// Bot turns (ADR 0051). A turn is one headless run of the bot's agent CLI
// with `docker exec` in the bot's container: unattended, with the agent's
// own tools, continuing the conversation of the delivery's thread by the
// CLI's id. Its event stream is parsed as untrusted input (capped by the
// parser), redacted, and written to the turn's log. Turns know nothing of
// deliveries: the inbox (ADR 0052) decides what a turn is told and
// records how it ended.

// How a turn ended.
const (
	TurnCompleted = "completed"
	TurnFailed    = "failed"
	TurnCancelled = "cancelled"
)

// Why a failed turn failed, when the CLI said.
const (
	ReasonAuthRequired = "auth_required"
	ReasonRateLimited  = "rate_limited"
	ReasonTimeout      = "timeout"
)

// Turn is one turn of a bot's thread.
type Turn struct {
	// ID names the turn: its log file and the process a cancel stops. The
	// inbox uses the delivery's id.
	ID    string
	BotID string
	// ConversationID is the thread's CLI conversation; empty starts one.
	ConversationID string
	// Text is the message, already merged and wrapped by the inbox.
	Text string
	// Previous is how the thread's previous delivery ended, when it did
	// not complete; the turn is told before its message (ADR 0052).
	Previous *Ending
	// OnStart, when set, is called once the bot's container runs, just
	// before the CLI starts.
	OnStart func()
}

// Ending is how a delivery ended.
type Ending struct {
	Status string // failed, cancelled or interrupted
	Error  string
}

// Outcome is how a turn ended.
type Outcome struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
	// Reply is the bot's text, redacted and capped.
	Reply string `json:"reply,omitempty"`
	// ConversationID is the CLI's conversation id, when the stream gave
	// it: the thread resumes it next time.
	ConversationID string        `json:"conversation_id,omitempty"`
	Usage          *stream.Usage `json:"usage,omitempty"`
	ResetAt        *time.Time    `json:"reset_at,omitempty"`
}

// TurnSessions is what turns need of the session spine.
type TurnSessions interface {
	EnsureBot(ctx context.Context, botID string) (*session.Session, error)
	Get(ctx context.Context, id string) (*session.Session, error)
	RunTurn(ctx context.Context, sessionID string, req session.TurnRequest, out io.Writer) (session.TurnResult, error)
	CancelTurn(ctx context.Context, sessionID, turnID string) error
}

// Secrets lists the secret values logs must not show.
type Secrets interface {
	Values(ctx context.Context) ([]string, error)
}

// TurnOptions configures Turns.
type TurnOptions struct {
	Store    Store
	Sessions TurnSessions
	Config   *config.Config
	// Secrets, when set, are redacted from the logs and the reply.
	Secrets Secrets
	// LogsDir holds a directory of turn logs per bot.
	LogsDir string
	Log     *slog.Logger
	// Poll is how often a turn waiting for a bot slot looks again.
	Poll time.Duration
	Now  func() time.Time
}

// Turns runs bot turns.
type Turns struct{ o TurnOptions }

// exitGrace is how long a turn waits for the CLI to exit after its stream
// ended before it stops the process (a variable for tests).
var exitGrace = 15 * time.Second

// NewTurns returns the runner of bot turns.
func NewTurns(o TurnOptions) *Turns {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Poll <= 0 {
		o.Poll = 500 * time.Millisecond
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Turns{o: o}
}

// LogPath is the log of turn id of bot botID.
func (t *Turns) LogPath(botID, id string) string {
	return filepath.Join(t.o.LogsDir, botID, id+".jsonl")
}

// TurnEntry is one line of a turn's log.
type TurnEntry struct {
	Time  time.Time     `json:"time"`
	Type  string        `json:"type"` // note, event or end
	Note  string        `json:"note,omitempty"`
	Event *stream.Event `json:"event,omitempty"`
	End   *Outcome      `json:"end,omitempty"`
}

// Run runs one turn to its end. Cancelling ctx cancels the turn: its CLI
// and every process it started are stopped. Run waits while the bot is
// queued behind bots.max_active.
func (t *Turns) Run(ctx context.Context, turn Turn) Outcome {
	lg := t.openLog(ctx, turn)
	defer lg.close()
	out := t.run(ctx, turn, lg)
	lg.write(TurnEntry{Type: "end", End: &out})
	return out
}

func (t *Turns) run(ctx context.Context, turn Turn, lg *turnLog) Outcome {
	fail := func(format string, a ...any) Outcome {
		if ctx.Err() != nil {
			return Outcome{Status: TurnCancelled, Error: "cancelled"}
		}
		return Outcome{Status: TurnFailed, Error: fmt.Sprintf(format, a...)}
	}
	bot, err := t.o.Store.GetBot(ctx, turn.BotID)
	if err != nil {
		return fail("bot %s: %v", turn.BotID, err)
	}
	agent, err := t.agent(bot.Profile)
	if err != nil {
		return fail("bot %s: %v", bot.Name, err)
	}
	turnCfg := creds.ChatTurn{ConversationID: turn.ConversationID}
	if turnCfg.ConversationID == "" {
		turnCfg.NewID = newUUID()
	}
	cmd, err := agent.BotCommand(turnCfg)
	if err != nil {
		return fail("bot %s: %v", bot.Name, err)
	}
	// The turn is named to the bot's MCP bridge, which sends it with
	// each call (mcp.HeaderTurn).
	env := append(slices.Clone(agent.ChatEnv()), mcp.TurnEnv+"="+turn.ID)
	req := session.TurnRequest{ID: turn.ID, Cmd: cmd, Env: env, Stdin: []byte(Prompt(turn))}
	// An idle stop that races the turn refuses it; the next ensure waits
	// for the stop and starts the container again.
	started := false
	for range 3 {
		sid, err := t.ensure(ctx, bot, lg)
		if err != nil {
			return fail("%v", err)
		}
		if !started && turn.OnStart != nil {
			started = true
			turn.OnStart()
		}
		o, err := t.exec(ctx, sid, agent, req, lg)
		if errors.Is(err, session.ErrBotStopping) {
			continue
		}
		if err != nil {
			return fail("%v", err)
		}
		if o.Reason == ReasonAuthRequired {
			o.Error = strings.TrimSpace(o.Error + fmt.Sprintf(" Sign profile %s in again (icaro login %s), then reset the bot's own login (icaro bot reset-login %s --yes).", bot.Profile, bot.Profile, bot.Name))
		}
		return o
	}
	return fail("bot %s keeps stopping; try again", bot.Name)
}

// agent returns the agent CLI of a profile.
func (t *Turns) agent(profile string) (creds.Agent, error) {
	p, ok := t.o.Config.Profiles[profile]
	if !ok {
		return creds.Agent{}, fmt.Errorf("unknown profile %q", profile)
	}
	return creds.LookupAgent(p.Agent)
}

// ensure returns the bot's running session, starting its container and
// waiting while it is queued.
func (t *Turns) ensure(ctx context.Context, bot *store.BotRow, lg *turnLog) (string, error) {
	sess, err := t.o.Sessions.EnsureBot(ctx, bot.ID)
	if err != nil {
		return "", fmt.Errorf("start bot %s: %w", bot.Name, err)
	}
	noted := false
	for sess.Status != session.StatusRunning {
		switch sess.Status {
		case session.StatusQueued, session.StatusCreating:
			if !noted {
				noted = true
				lg.write(TurnEntry{Type: "note", Note: fmt.Sprintf("Waiting for a free bot slot (bots.max_active is %d).", t.o.Config.Bots.MaxActive)})
			}
		default:
			reason := sess.Error
			if reason == "" {
				reason = "it is " + sess.Status
			}
			return "", fmt.Errorf("bot %s's container did not start: %s", bot.Name, reason)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(t.o.Poll):
		}
		if sess, err = t.o.Sessions.Get(ctx, sess.ID); err != nil {
			return "", err
		}
	}
	return sess.ID, nil
}

// exec runs the CLI and turns its stream into log entries and an outcome.
// An error means the turn did not run at all.
func (t *Turns) exec(ctx context.Context, sid string, agent creds.Agent, req session.TurnRequest, lg *turnLog) (Outcome, error) {
	timeout := t.o.Config.Bots.TurnTimeout
	if timeout <= 0 {
		timeout = time.Hour
	}
	p, err := stream.New(agent.Name)
	if err != nil {
		return Outcome{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	pr, pw := io.Pipe()
	type execResult struct {
		res session.TurnResult
		err error
	}
	done := make(chan execResult, 1)
	go func() {
		res, err := t.o.Sessions.RunTurn(tctx, sid, req, pw)
		_ = pw.CloseWithError(err)
		done <- execResult{res, err}
	}()

	var out Outcome
	var reply strings.Builder
	sum, _ := stream.Read(pr, p, func(ev stream.Event) {
		ev.Text, ev.Result = lg.rx.RedactString(ev.Text), lg.rx.RedactString(ev.Result)
		if len(ev.Args) > 0 {
			if b := lg.rx.Redact(ev.Args); json.Valid(b) {
				ev.Args = b
			} else {
				ev.Args = json.RawMessage(`"[redacted]"`)
			}
		}
		switch ev.Kind {
		case stream.KindText:
			if reply.Len() < stream.MaxText {
				reply.WriteString(ev.Text)
			}
		case stream.KindSession:
			out.ConversationID = ev.ConversationID
		case stream.KindUsage:
			out.Usage = ev.Usage
		}
		lg.write(TurnEntry{Type: "event", Event: &ev})
	})
	go func() { _, _ = io.Copy(io.Discard, pr) }() // let the CLI finish writing

	var res execResult
	select {
	case res = <-done:
	case <-time.After(exitGrace):
		cancel()
		res = <-done
	}
	if errors.Is(res.err, session.ErrBotStopping) || isRefusal(res.err) {
		return out, res.err // nothing ran
	}
	if ctx.Err() != nil || tctx.Err() != nil || res.err != nil {
		// The exec stream is gone but the process may live on: stop it,
		// with what it started.
		if err := t.o.Sessions.CancelTurn(context.WithoutCancel(ctx), sid, req.ID); err != nil {
			t.o.Log.Warn("bots: stop turn process", "session", sid, "turn", req.ID, "err", err)
		}
	}
	out.Reply = reply.String()
	switch {
	case ctx.Err() != nil:
		out.Status, out.Error = TurnCancelled, "cancelled"
	case sum.Terminal != nil:
		term := sum.Terminal
		switch term.Kind {
		case stream.KindDone:
			out.Status = TurnCompleted
		case stream.KindRateLimited:
			out.Status, out.Reason, out.Error, out.ResetAt = TurnFailed, ReasonRateLimited, term.Text, term.ResetAt
		case stream.KindAuthRequired:
			out.Status, out.Reason, out.Error = TurnFailed, ReasonAuthRequired, term.Text
		default:
			out.Status, out.Error = TurnFailed, term.Text
		}
	case tctx.Err() != nil:
		out.Status, out.Reason, out.Error = TurnFailed, ReasonTimeout, fmt.Sprintf("the turn did not finish within %s (bots.turn_timeout)", timeout)
	case res.err != nil:
		out.Status, out.Error = TurnFailed, "run the agent: "+res.err.Error()
	default:
		msg := fmt.Sprintf("the agent exited (code %d) without finishing the turn", res.res.ExitCode)
		if res.res.Stderr != "" {
			msg += ": " + lastLines(lg.rx.RedactString(res.res.Stderr), 5)
		}
		out.Status, out.Error = TurnFailed, msg
	}
	return out, nil
}

// isRefusal reports a turn the session spine refused before running it.
func isRefusal(err error) bool {
	var inv *session.ErrInvalid
	var busy *session.ErrBusy
	return errors.As(err, &inv) || errors.As(err, &busy) || errors.Is(err, session.ErrNotFound) || errors.Is(err, session.ErrNoExec)
}

// Prompt is what a turn sends the CLI: its message, after a note on how
// the thread's previous delivery ended when it did not complete.
func Prompt(t Turn) string {
	if t.Previous == nil {
		return t.Text
	}
	return endingNote(*t.Previous) + "\n\n---\n\n" + t.Text
}

// endingNote tells a turn how the previous one ended (ADR 0052): tools may
// not have finished, so check before repeating anything, and do not
// resume that request unless asked.
func endingNote(e Ending) string {
	var how string
	switch e.Status {
	case "interrupted":
		how = "was interrupted: the daemon restarted before it finished"
	case TurnCancelled:
		how = "was cancelled by a person"
	case TurnFailed:
		how = "failed"
		if e.Error != "" {
			how += ": " + clip(e.Error, 500)
		}
	default:
		how = "ended as " + clip(e.Status, 40)
	}
	return "Note from Ícaro: your previous request in this conversation " + how + ". " +
		"Tools it started may not have finished. Check the page or files before you repeat anything, " +
		"and do not resume that request unless you are asked to."
}

// turnLog appends a turn's entries to its file, redacted as written. A
// log that cannot be opened is logged once and skipped: the turn runs.
type turnLog struct {
	f   *os.File
	rx  *logs.Redactor
	now func() time.Time
}

func (t *Turns) openLog(ctx context.Context, turn Turn) *turnLog {
	var values []string
	if t.o.Secrets != nil {
		if v, err := t.o.Secrets.Values(ctx); err == nil {
			values = v
		}
	}
	lg := &turnLog{rx: logs.NewRedactor(values), now: t.o.Now}
	if !botIDRe.MatchString(turn.BotID) || !turnIDRe.MatchString(turn.ID) {
		return lg // RunTurn refuses the id; nothing names a file
	}
	path := t.LogPath(turn.BotID, turn.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.o.Log.Error("bots: turn log directory", "bot", turn.BotID, "err", err)
		return lg
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // ids checked above, under the daemon's logs
	if err != nil {
		t.o.Log.Error("bots: open turn log", "bot", turn.BotID, "turn", turn.ID, "err", err)
		return lg
	}
	lg.f = f
	return lg
}

func (l *turnLog) write(e TurnEntry) {
	if l.f == nil {
		return
	}
	e.Time = l.now().UTC()
	b, _ := json.Marshal(e) // nil on error, which is not valid either
	// A secret that spans JSON syntax breaks the line: drop it.
	line := l.rx.Redact(b)
	if !json.Valid(line) {
		return
	}
	_, _ = l.f.Write(append(line, '\n'))
}

func (l *turnLog) close() {
	if l.f != nil {
		_ = l.f.Close()
	}
}

// The shapes of a bot id (store.CreateBot) and a turn id
// (session.TurnRequest): only these name a log file.
var (
	botIDRe  = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	turnIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// newUUID returns a random (version 4) UUID, the id Claude Code accepts
// for a new conversation.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
