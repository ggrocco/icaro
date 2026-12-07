package bots

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/assist/stream"
	"icaro/internal/config"
	"icaro/internal/session"
	"icaro/internal/store"
)

// The CLIs' streams are the modeled fixtures the assistant's parser is
// tested on (spike S11 replaces them with recorded ones).
func fixture(t *testing.T, agent, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "assist", "stream", "testdata", agent, "modeled", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fakeTurnSessions plays the session spine: a running bot session, and
// turns that write a scripted stream.
type fakeTurnSessions struct {
	cancelErr error
	ensure    func() (*session.Session, error)
	gets      chan *session.Session
	run       func(ctx context.Context, req session.TurnRequest, out io.Writer) (session.TurnResult, error)
	reqs      chan session.TurnRequest
	cancels   chan string
}

func newFakeTurnSessions() *fakeTurnSessions {
	return &fakeTurnSessions{
		ensure:  func() (*session.Session, error) { return &session.Session{ID: "S", Status: session.StatusRunning}, nil },
		gets:    make(chan *session.Session, 10),
		reqs:    make(chan session.TurnRequest, 10),
		cancels: make(chan string, 10),
	}
}

func (f *fakeTurnSessions) EnsureBot(context.Context, string) (*session.Session, error) {
	return f.ensure()
}

func (f *fakeTurnSessions) Get(context.Context, string) (*session.Session, error) {
	select {
	case s := <-f.gets:
		return s, nil
	default:
		return nil, errors.New("no session scripted")
	}
}

func (f *fakeTurnSessions) RunTurn(ctx context.Context, _ string, req session.TurnRequest, out io.Writer) (session.TurnResult, error) {
	f.reqs <- req
	return f.run(ctx, req, out)
}

func (f *fakeTurnSessions) CancelTurn(_ context.Context, _, turnID string) error {
	f.cancels <- turnID
	return f.cancelErr
}

// writes plays a CLI that prints stream and exits with code.
func writes(stream string, code int, stderr string) func(context.Context, session.TurnRequest, io.Writer) (session.TurnResult, error) {
	return func(_ context.Context, _ session.TurnRequest, out io.Writer) (session.TurnResult, error) {
		_, _ = io.WriteString(out, stream)
		return session.TurnResult{ExitCode: code, Stderr: stderr}, nil
	}
}

type staticSecrets []string

func (s staticSecrets) Values(context.Context) ([]string, error) { return s, nil }

type turnEnv struct {
	turns *Turns
	sess  *fakeTurnSessions
	db    *store.Store
	cfg   *config.Config
	bot   *store.BotRow
	logs  string
}

func newTurnEnv(t *testing.T) *turnEnv {
	t.Helper()
	m, db := newManager(t, "claude", "codex")
	b, err := m.Create(context.Background(), "ana", CreateRequest{Name: "billing", Profile: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	row, err := db.GetBot(context.Background(), b.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Profiles: map[string]config.ProfileConfig{
		"claude": {Agent: "claude"}, "codex": {Agent: "codex"}, "gemini": {Agent: "gemini"},
	}}
	cfg.Bots.MaxActive, cfg.Bots.TurnTimeout = 2, time.Minute
	e := &turnEnv{sess: newFakeTurnSessions(), db: db, cfg: cfg, bot: row, logs: t.TempDir()}
	e.turns = NewTurns(TurnOptions{Store: db, Sessions: e.sess, Config: cfg, Secrets: staticSecrets{"hunter2-secret", `pre","post`}, LogsDir: e.logs, Poll: time.Millisecond})
	return e
}

func (e *turnEnv) run(t *testing.T, turn Turn) Outcome {
	t.Helper()
	if turn.ID == "" {
		turn.ID = "D1"
	}
	turn.BotID = e.bot.ID
	return e.turns.Run(context.Background(), turn)
}

func (e *turnEnv) entries(t *testing.T, id string) []TurnEntry {
	t.Helper()
	b, err := os.ReadFile(e.turns.LogPath(e.bot.ID, id))
	if err != nil {
		t.Fatal(err)
	}
	var out []TurnEntry
	for line := range strings.Lines(string(b)) {
		var en TurnEntry
		if err := json.Unmarshal([]byte(line), &en); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, en)
	}
	return out
}

func TestTurnCompletes(t *testing.T) {
	t.Parallel()
	e := newTurnEnv(t)
	e.sess.run = writes(fixture(t, "claude", "text"), 0, "")
	o := e.run(t, Turn{Text: "hello"})
	if o.Status != TurnCompleted || o.Reply != "Hi! Tell me what the workflow should do." || o.ConversationID != "3f0c6b2e-8a51-4c1e-9d7a-0d9f1a2b3c4d" || o.Usage == nil {
		t.Fatalf("%+v", o)
	}
	req := <-e.sess.reqs
	cmd := strings.Join(req.Cmd, " ")
	if req.ID != "D1" || string(req.Stdin) != "hello" || !strings.Contains(cmd, "--permission-mode bypassPermissions --session-id ") {
		t.Fatalf("%+v %s", req, cmd)
	}
	// The turn is named to the bot's MCP bridge.
	if !slices.Contains(req.Env, "ICARO_TURN=D1") || !slices.Contains(req.Env, "MCP_TOOL_TIMEOUT=1800000") {
		t.Fatalf("env %v", req.Env)
	}
	en := e.entries(t, "D1")
	if en[0].Type != "event" || en[len(en)-1].Type != "end" || en[len(en)-1].End.Status != TurnCompleted {
		t.Fatalf("%+v", en)
	}

	// A thread's next turn resumes its conversation, told how the last
	// delivery ended.
	e.sess.run = writes(fixture(t, "claude", "text"), 0, "")
	e.run(t, Turn{ID: "D2", Text: "again", ConversationID: o.ConversationID, Previous: &Ending{Status: "interrupted"}})
	req = <-e.sess.reqs
	if !strings.Contains(strings.Join(req.Cmd, " "), "--resume "+o.ConversationID) ||
		!strings.HasPrefix(string(req.Stdin), "Note from Ícaro: your previous request in this conversation was interrupted") ||
		!strings.HasSuffix(string(req.Stdin), "---\n\nagain") {
		t.Fatalf("%q %q", req.Cmd, req.Stdin)
	}

	// Codex bots resume with `exec resume`.
	e.bot.Profile = "codex"
	if err := e.db.UpdateBot(context.Background(), e.bot); err != nil {
		t.Fatal(err)
	}
	e.sess.run = writes(fixture(t, "codex", "text"), 0, "")
	if o := e.run(t, Turn{ID: "D3", Text: "x", ConversationID: "c9"}); o.Status != TurnCompleted || o.ConversationID == "" {
		t.Fatalf("%+v", o)
	}
	if req = <-e.sess.reqs; strings.Join(req.Cmd[:4], " ") != "codex exec resume c9" {
		t.Fatal(req.Cmd)
	}
}

// Secrets never reach the log or the reply.
func TestTurnRedacts(t *testing.T) {
	t.Parallel()
	e := newTurnEnv(t)
	lines := `{"type":"system","subtype":"init","session_id":"s1"}
{"type":"assistant","message":{"content":[{"type":"text","text":"the key is hunter2-secret"},{"type":"tool_use","id":"t1","name":"Bash","input":{"cmd":"echo hunter2-secret"}},{"type":"tool_use","id":"t2","name":"Bash","input":{"a":"x","hunter2-secret":1}},{"type":"tool_use","id":"t3","name":"Bash","input":{"k":"pre","post":1}}]}}
{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"s1"}
`
	e.sess.run = writes(lines, 0, "")
	o := e.run(t, Turn{Text: "hi"})
	if o.Status != TurnCompleted || strings.Contains(o.Reply, "hunter2") || !strings.Contains(o.Reply, "***") {
		t.Fatalf("%+v", o)
	}
	b, err := os.ReadFile(e.turns.LogPath(e.bot.ID, "D1"))
	if err != nil || strings.Contains(string(b), "hunter2") || strings.Contains(string(b), `"post"`) || !strings.Contains(string(b), `"args":"[redacted]"`) {
		t.Fatalf("%v %s", err, b)
	}
	for _, en := range e.entries(t, "D1") {
		if en.Event != nil && en.Event.Kind == stream.KindToolCall && !json.Valid(en.Event.Args) {
			t.Fatalf("args %s", en.Event.Args)
		}
	}
}

func TestTurnFailures(t *testing.T) {
	t.Parallel()
	e := newTurnEnv(t)
	e.sess.run = writes(fixture(t, "claude", "auth"), 1, "")
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnFailed || o.Reason != ReasonAuthRequired || !strings.Contains(o.Error, "icaro bot reset-login billing --yes") {
		t.Fatalf("%+v", o)
	}
	<-e.sess.reqs
	e.sess.run = writes(fixture(t, "claude", "ratelimit"), 1, "")
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnFailed || o.Reason != ReasonRateLimited {
		t.Fatalf("%+v", o)
	}
	<-e.sess.reqs
	e.sess.run = writes(fixture(t, "claude", "error"), 1, "")
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnFailed || o.Reason != "" || o.Error == "" {
		t.Fatalf("%+v", o)
	}
	<-e.sess.reqs
	// A CLI that dies without ending its stream: the stderr tail says why.
	e.sess.run = writes(fixture(t, "claude", "cut"), 2, "one\ntwo\nthree\nboom\nhunter2-secret leaked\nsix\nlast")
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnFailed || !strings.HasSuffix(o.Error, "without finishing the turn: three / boom / *** leaked / six / last") {
		t.Fatalf("%+v", o)
	}
	<-e.sess.reqs
	// An exec that breaks: the process may live on, so it is stopped.
	e.sess.run = func(context.Context, session.TurnRequest, io.Writer) (session.TurnResult, error) {
		return session.TurnResult{}, errors.New("exec gone")
	}
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnFailed || !strings.Contains(o.Error, "run the agent: exec gone") {
		t.Fatalf("%+v", o)
	}
	<-e.sess.reqs
	if id := <-e.sess.cancels; id != "D1" {
		t.Fatal(id)
	}
	// A refusal ran nothing, and stops nothing.
	e.sess.run = func(context.Context, session.TurnRequest, io.Writer) (session.TurnResult, error) {
		return session.TurnResult{}, &session.ErrBusy{Msg: "the bot runs 2 turns already (bots.max_threads)"}
	}
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnFailed || !strings.Contains(o.Error, "bots.max_threads") {
		t.Fatalf("%+v", o)
	}
	<-e.sess.reqs
	if len(e.sess.cancels) != 0 {
		t.Fatal("a refused turn was stopped")
	}
}

func TestTurnCancelAndTimeout(t *testing.T) {
	t.Parallel()
	e := newTurnEnv(t)
	blocked := make(chan struct{}, 1)
	e.sess.run = func(ctx context.Context, _ session.TurnRequest, out io.Writer) (session.TurnResult, error) {
		_, _ = io.WriteString(out, `{"type":"system","subtype":"init","session_id":"s1"}`+"\n")
		blocked <- struct{}{}
		<-ctx.Done()
		return session.TurnResult{ExitCode: -1}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-blocked; cancel() }()
	starts := 0
	o := e.turns.Run(ctx, Turn{ID: "D1", BotID: e.bot.ID, Text: "x", OnStart: func() { starts++ }})
	if o.Status != TurnCancelled || o.ConversationID != "s1" || starts != 1 {
		t.Fatalf("%+v, started %d times", o, starts)
	}
	if id := <-e.sess.cancels; id != "D1" {
		t.Fatal(id)
	}
	<-e.sess.reqs

	e.cfg.Bots.TurnTimeout = 20 * time.Millisecond
	e.sess.cancelErr = errors.New("container gone") // logged; the turn still ends
	o = e.run(t, Turn{ID: "D2", Text: "x"})
	<-blocked
	if o.Status != TurnFailed || o.Reason != ReasonTimeout || !strings.Contains(o.Error, "bots.turn_timeout") {
		t.Fatalf("%+v", o)
	}
	if id := <-e.sess.cancels; id != "D2" {
		t.Fatal(id)
	}
}

// A CLI that ends its stream but not its process is stopped after a
// grace period; the stream's end decides the outcome.
func TestTurnExitGrace(t *testing.T) {
	old := exitGrace
	exitGrace = 10 * time.Millisecond
	t.Cleanup(func() { exitGrace = old })
	e := newTurnEnv(t)
	text := fixture(t, "claude", "text")
	e.sess.run = func(ctx context.Context, _ session.TurnRequest, out io.Writer) (session.TurnResult, error) {
		_, _ = io.WriteString(out, text)
		if c, ok := out.(io.Closer); ok {
			_ = c.Close()
		}
		<-ctx.Done()
		return session.TurnResult{}, ctx.Err()
	}
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnCompleted {
		t.Fatalf("%+v", o)
	}
	if id := <-e.sess.cancels; id != "D1" {
		t.Fatal(id)
	}
}

func TestTurnWaitsForTheBot(t *testing.T) {
	t.Parallel()
	e := newTurnEnv(t)
	e.sess.ensure = func() (*session.Session, error) { return &session.Session{ID: "S", Status: session.StatusQueued}, nil }
	e.sess.gets <- &session.Session{ID: "S", Status: session.StatusCreating}
	e.sess.gets <- &session.Session{ID: "S", Status: session.StatusRunning}
	e.sess.run = writes(fixture(t, "claude", "text"), 0, "")
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnCompleted {
		t.Fatalf("%+v", o)
	}
	if en := e.entries(t, "D1"); en[0].Type != "note" || !strings.Contains(en[0].Note, "bots.max_active is 2") {
		t.Fatalf("%+v", en[0])
	}
	<-e.sess.reqs

	// The container did not start.
	e.sess.ensure = func() (*session.Session, error) {
		return &session.Session{ID: "S", Status: session.StatusError, Error: "no image"}, nil
	}
	if o := e.run(t, Turn{ID: "D2", Text: "x"}); o.Status != TurnFailed || !strings.Contains(o.Error, "did not start: no image") {
		t.Fatalf("%+v", o)
	}
	e.sess.ensure = func() (*session.Session, error) { return &session.Session{ID: "S", Status: session.StatusStopped}, nil }
	if o := e.run(t, Turn{ID: "D3", Text: "x"}); o.Status != TurnFailed || !strings.Contains(o.Error, "it is stopped") {
		t.Fatalf("%+v", o)
	}
	e.sess.ensure = func() (*session.Session, error) { return nil, errors.New("docker is down") }
	if o := e.run(t, Turn{ID: "D4", Text: "x"}); o.Status != TurnFailed || !strings.Contains(o.Error, "start bot billing: docker is down") {
		t.Fatalf("%+v", o)
	}
	// The session vanished while the turn waited.
	e.sess.ensure = func() (*session.Session, error) { return &session.Session{ID: "S", Status: session.StatusQueued}, nil }
	if o := e.run(t, Turn{ID: "D5", Text: "x"}); o.Status != TurnFailed || !strings.Contains(o.Error, "no session scripted") {
		t.Fatalf("%+v", o)
	}
	// Cancelled before it starts, and while it waits.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if o := e.turns.Run(ctx, Turn{ID: "D6", BotID: e.bot.ID, Text: "x"}); o.Status != TurnCancelled {
		t.Fatalf("%+v", o)
	}
	e.turns.o.Poll = time.Hour
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if o := e.turns.Run(ctx, Turn{ID: "D7", BotID: e.bot.ID, Text: "x"}); o.Status != TurnCancelled {
		t.Fatalf("%+v", o)
	}
}

// An idle stop that wins the race refuses the turn; the turn starts the
// container again.
func TestTurnRacesIdleStop(t *testing.T) {
	t.Parallel()
	e := newTurnEnv(t)
	text := fixture(t, "claude", "text")
	e.sess.run = func(context.Context, session.TurnRequest, io.Writer) (session.TurnResult, error) {
		return session.TurnResult{}, session.ErrBotStopping
	}
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnFailed || !strings.Contains(o.Error, "keeps stopping") {
		t.Fatalf("%+v", o)
	}
	for range 3 {
		<-e.sess.reqs
	}
	first := true
	e.sess.run = func(_ context.Context, _ session.TurnRequest, out io.Writer) (session.TurnResult, error) {
		if first {
			first = false
			return session.TurnResult{}, session.ErrBotStopping
		}
		_, _ = io.WriteString(out, text)
		return session.TurnResult{}, nil
	}
	if o := e.run(t, Turn{ID: "D2", Text: "x"}); o.Status != TurnCompleted {
		t.Fatalf("%+v", o)
	}
}

func TestTurnRefusals(t *testing.T) {
	t.Parallel()
	e := newTurnEnv(t)
	if o := e.turns.Run(context.Background(), Turn{ID: "D1", BotID: "b_none", Text: "x"}); o.Status != TurnFailed || !strings.Contains(o.Error, "b_none") {
		t.Fatalf("%+v", o)
	}
	for profile, want := range map[string]string{"ghost": `unknown profile "ghost"`, "gemini": "cannot run bot turns"} {
		e.bot.Profile = profile
		if err := e.db.UpdateBot(context.Background(), e.bot); err != nil {
			t.Fatal(err)
		}
		if o := e.run(t, Turn{Text: "x"}); o.Status != TurnFailed || !strings.Contains(o.Error, want) {
			t.Errorf("%s: %+v", profile, o)
		}
	}
	if len(e.sess.reqs) != 0 {
		t.Fatal("a refused turn ran")
	}
}

// A log that cannot be written does not stop the turn; an id that cannot
// name a file names none.
func TestTurnLogFailures(t *testing.T) {
	t.Parallel()
	e := newTurnEnv(t)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.turns.o.LogsDir = file
	e.sess.run = writes(fixture(t, "claude", "text"), 0, "")
	if o := e.run(t, Turn{Text: "x"}); o.Status != TurnCompleted {
		t.Fatalf("%+v", o)
	}
	e.turns.o.LogsDir = e.logs
	if err := os.MkdirAll(e.turns.LogPath(e.bot.ID, "D2"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.sess.run = writes(fixture(t, "claude", "text"), 0, "")
	if o := e.run(t, Turn{ID: "D2", Text: "x"}); o.Status != TurnCompleted {
		t.Fatalf("%+v", o)
	}
	e.sess.run = writes(fixture(t, "claude", "text"), 0, "")
	e.run(t, Turn{ID: "../x", Text: "x"})
	if _, err := os.Stat(filepath.Join(e.logs, "x.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a bad id named a file", err)
	}
	if NewTurns(TurnOptions{}).o.Poll <= 0 {
		t.Fatal("default poll")
	}

	// A secret that spans JSON syntax would break a line: the line is
	// dropped, not written broken. Without bots.turn_timeout, an hour.
	e.turns.o.Secrets = staticSecrets{`"type"`}
	e.cfg.Bots.TurnTimeout = 0
	e.sess.run = writes(fixture(t, "claude", "text"), 0, "")
	if o := e.run(t, Turn{ID: "D3", Text: "x"}); o.Status != TurnCompleted {
		t.Fatalf("%+v", o)
	}
	if b, err := os.ReadFile(e.turns.LogPath(e.bot.ID, "D3")); err != nil || len(b) != 0 {
		t.Fatalf("%v %q", err, b)
	}
}

func TestPrompt(t *testing.T) {
	t.Parallel()
	if Prompt(Turn{Text: "hi"}) != "hi" {
		t.Fatal("no note without an ending")
	}
	for _, c := range []struct {
		e    Ending
		want string
	}{
		{Ending{Status: TurnCancelled}, "was cancelled by a person."},
		{Ending{Status: TurnFailed, Error: "the agent exited"}, "failed: the agent exited."},
		{Ending{Status: TurnFailed}, "request in this conversation failed."},
		{Ending{Status: TurnFailed, Error: "a" + strings.Repeat("é", 400)}, "é…."},
		{Ending{Status: "waiting"}, "ended as waiting."},
	} {
		p := Prompt(Turn{Text: "hi", Previous: &c.e})
		if !strings.Contains(p, c.want) || !strings.Contains(p, "do not resume that request unless you are asked to") || !strings.HasSuffix(p, "\n\n---\n\nhi") {
			t.Errorf("%+v: %q", c.e, p)
		}
	}
}
