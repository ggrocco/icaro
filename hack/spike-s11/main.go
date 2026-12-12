// Command spike-s11 runs spike S11 (ADR 0035) against a running Ícaro
// daemon. It records each agent CLI's headless event stream as parser
// fixtures, records the exact commands of a first and a resumed turn, and
// times how long a turn takes to start.
//
// It runs turns the way the daemon does (session.Manager.RunTurn): one
// `docker exec` per turn in a session's container, as the container's
// user, with the command internal/creds builds for the agent, the turn's
// environment and ICARO_TURN, and the message on stdin. Chat turns run in
// an assistant chat's container, under the assistant's profile. Bot turns
// run in a bot's container, under each -bots profile.
//
// Run it on the daemon's machine (it uses the daemon's Docker), with the
// profiles signed in (`icaro login <profile>`):
//
//	go run ./hack/spike-s11 -bots claude,codex
//
// The chat cases each write a fixture <agent>/<version>/chat-<case>.jsonl:
//
//   - text: a one-word reply.
//   - tool, tools: one call, then two calls, of the assistant's read-only
//     tools.
//   - resume: a resumed turn recalls a word taught in the first.
//   - cancel: a long turn stopped after its first text, the way `icaro
//     assist cancel` stops one (TERM to the process group).
//   - auth: a turn with an empty home and no key variables, the closest a
//     spike gets to an expired login.
//   - error: a turn that asks for a model that does not exist.
//   - ratelimit: kept only when some turn hit a usage limit.
//
// Two more chat cases are checks without fixtures. restart resumes the
// conversation after the session's container is stopped and started.
// tool-limits checks that Claude Code's init line lists only the icaro
// tools, so the built-ins internal/creds denies cover this version's.
//
// The timing case runs -timing-turns one-word turns. It reports exec →
// session event (the CLI is up and its MCP server connected, before the
// model answers) and exec → first text. S11 passes when the first's p95
// is under 3s.
//
// Bots get text, tool and resume, written as bot-<case>.jsonl. Agent
// steps (Phase 16's step mode of S11) are not recorded.
//
// Fixtures are scrubbed of anything shaped like a key, token or email
// address before they are written; the report counts what was replaced.
// Review each fixture, then write the goldens:
//
//	go test -run TestFixtures -update ./internal/assist/stream
//
// It exits 1 when a case failed.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/assist/stream"
	"icaro/internal/clientconfig"
	"icaro/internal/config"
	"icaro/internal/container/docker"
	"icaro/internal/creds"
	"icaro/internal/daemon"
)

// The prompts. The e2e suite's fake CLI answers these same prompts.
const (
	pong     = "Reply with one word: pong."
	oneTool  = "Call the %s tool once, then reply with one word: done."
	twoTools = "Call the %s tool once, then the %s tool once, then reply with one word: done."
	remember = "Remember the word %s. Reply with one word: Noted."
	recall   = "Which word did I ask you to remember? Reply with that word only."
	count    = "Count slowly from 1 to 300, one number per line, and say nothing else."
	// noModel is a model no provider has.
	noModel = "s11-no-such-model"
	// startBudget is S11's pass mark for a turn's start-up at p95.
	startBudget = 3 * time.Second
)

// Report is the JSON the spike writes.
type Report struct {
	Started      time.Time    `json:"started"`
	IcaroVersion string       `json:"icaro_version"`
	Fixtures     string       `json:"fixtures"`
	Modes        []ModeReport `json:"modes"`
}

// ModeReport is one container's turns: the assistant's or a bot's.
type ModeReport struct {
	Mode       string `json:"mode"` // chat or bot
	Profile    string `json:"profile"`
	Agent      string `json:"agent"`
	CLIVersion string `json:"cli_version"`
	Session    string `json:"session,omitempty"`
	// First and Resumed are the commands of a first and a resumed turn,
	// as internal/creds built them; Env is what the turn adds to the
	// container's environment.
	First   []string `json:"first,omitempty"`
	Resumed []string `json:"resumed,omitempty"`
	Env     []string `json:"env,omitempty"`
	Cases   []Case   `json:"cases"`
	Timing  *Timing  `json:"timing,omitempty"`
	Error   string   `json:"error,omitempty"`
	Pass    bool     `json:"pass"`
}

// Case is one turn, or one check, and how it went.
type Case struct {
	Name         string   `json:"name"`
	Pass         bool     `json:"pass"`
	Skipped      bool     `json:"skipped,omitempty"`
	Note         string   `json:"note,omitempty"`
	Error        string   `json:"error,omitempty"`
	Fixture      string   `json:"fixture,omitempty"`
	ExitCode     int      `json:"exit_code"`
	Terminal     string   `json:"terminal,omitempty"`
	Text         string   `json:"text,omitempty"`
	Conversation string   `json:"conversation,omitempty"`
	Events       []string `json:"events,omitempty"`
	Dropped      int      `json:"dropped,omitempty"`
	Scrubbed     int      `json:"scrubbed,omitempty"`
	Stderr       string   `json:"stderr,omitempty"`
	Millis       Millis   `json:"ms"`
}

// Millis are a turn's times from the exec, in milliseconds; zero when the
// stream never got there.
type Millis struct {
	FirstByte float64 `json:"first_byte,omitempty"`
	Session   float64 `json:"session,omitempty"`
	FirstText float64 `json:"first_text,omitempty"`
	Total     float64 `json:"total"`
}

// Timing sums up the timing turns.
type Timing struct {
	Turns     int         `json:"turns"`
	Session   Percentiles `json:"session"`
	FirstText Percentiles `json:"first_text"`
	Total     Percentiles `json:"total"`
	Pass      bool        `json:"pass"`
}

// Percentiles of one measure, in milliseconds, over the N turns that got
// there.
type Percentiles struct {
	N   int     `json:"n"`
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	Max float64 `json:"max"`
}

// words are what a conversation is asked to remember: plain, unlikely to
// be guessed, one token each.
var words = []string{"kumquat", "quince", "tamarind", "loquat", "persimmon", "rambutan", "mangosteen", "feijoa"}

func main() {
	var (
		bin     = flag.String("icaro", "icaro", "icaro binary that runs every command")
		chat    = flag.Bool("chat", true, "record the assistant's turns, under its profile")
		bots    = flag.String("bots", "", "comma-separated profiles to record bot turns under, each listed in bots.profiles")
		out     = flag.String("out", filepath.Join("internal", "assist", "stream", "testdata"), "where the fixtures go, as <agent>/<version>/<mode>-<case>.jsonl")
		report  = flag.String("report", "s11.json", "report file")
		turns   = flag.Int("timing-turns", 20, "turns the timing case runs")
		timeout = flag.Duration("turn-timeout", 5*time.Minute, "how long one turn may take")
		keep    = flag.Bool("keep", false, "keep the chat and the bots afterwards")
	)
	flag.Parse()
	if !*chat && *bots == "" {
		fail(errors.New("nothing to record: -chat=false and no -bots"))
	}
	if *turns < 1 {
		fail(errors.New("-timing-turns must be at least 1"))
	}
	r, err := newRecorder(*bin, *out, *timeout)
	if err != nil {
		fail(err)
	}
	rep := Report{Started: time.Now().UTC(), IcaroVersion: r.icaroVersion(), Fixtures: *out}
	pass := true
	add := func(m ModeReport) {
		pass = pass && m.Pass
		rep.Modes = append(rep.Modes, m)
		// Each mode writes the report, so an interrupted spike keeps what
		// it found.
		if err := writeReport(*report, rep); err != nil {
			fail(err)
		}
	}
	if *chat {
		add(r.chat(*turns, *keep))
	}
	if *bots != "" {
		for _, p := range strings.Split(*bots, ",") {
			add(r.bot(strings.TrimSpace(p), *keep))
		}
	}
	printReport(os.Stdout, rep)
	fmt.Printf("report: %s\n", *report)
	fmt.Printf("review the fixtures under %s, then: go test -run TestFixtures -update ./internal/assist/stream\n", *out)
	if !pass {
		os.Exit(1)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "spike-s11:", err)
	os.Exit(2)
}

// recorder runs turns in the daemon's containers.
type recorder struct {
	bin     string
	out     string
	timeout time.Duration
	api     *apiclient.Client
	eng     *docker.Engine
	// rateLimited is a rate-limited turn's stream per mode, kept for the
	// ratelimit fixture.
	rateLimited map[string][]byte
}

func newRecorder(bin, out string, timeout time.Duration) (*recorder, error) {
	client, err := clientconfig.Load("")
	if err != nil {
		return nil, err
	}
	if client.Remote() {
		return nil, errors.New("daemon.url names a remote daemon; run the spike on the daemon's machine")
	}
	cfg, err := config.Load("")
	if err != nil {
		return nil, err
	}
	eng, err := docker.New(cfg.Docker.Host)
	if err != nil {
		return nil, err
	}
	api := apiclient.NewWithHTTP(daemon.SocketBaseURL, "", daemon.HTTPClient(client.Layout(), 0))
	return &recorder{bin: bin, out: out, timeout: timeout, api: api, eng: eng, rateLimited: map[string][]byte{}}, nil
}

// target is the container a mode's turns run in.
type target struct {
	mode    string
	session string
	exec    *apiclient.SessionExec
	agent   creds.Agent
	version string
}

// command builds the agent command of one of the mode's turns.
func (t *target) command(ct creds.ChatTurn) ([]string, error) {
	if t.mode == "bot" {
		return t.agent.BotCommand(ct)
	}
	return t.agent.ChatCommand(ct)
}

// first is a new conversation's turn; resumed continues conv.
func (t *target) first(text string) turn {
	cmd, err := t.command(creds.ChatTurn{NewID: newUUID()})
	return turn{cmd: cmd, err: err, env: t.agent.ChatEnv(), stdin: text}
}

func (t *target) resumed(conv, text string) turn {
	cmd, err := t.command(creds.ChatTurn{ConversationID: conv})
	return turn{cmd: cmd, err: err, env: t.agent.ChatEnv(), stdin: text}
}

// chat records the assistant's turns.
func (r *recorder) chat(timingTurns int, keep bool) (m ModeReport) {
	m = ModeReport{Mode: "chat"}
	defer func() { m.Pass = m.Error == "" && allPass(m.Cases) && (m.Timing == nil || m.Timing.Pass) }()
	var created apiclient.ChatDetail
	if err := r.icaroJSON(&created, "assist", "new", "--title", "spike s11", "--json"); err != nil {
		m.Error = err.Error()
		return m
	}
	if !keep {
		defer func() {
			if _, err := r.icaro("assist", "rm", created.ID, "--yes"); err != nil && m.Error == "" {
				m.Error = "remove the chat: " + err.Error()
			}
		}()
	}
	// The chat's first message starts its container, through the daemon.
	if _, err := r.icaro("assist", "send", created.ID, pong); err != nil {
		m.Error = err.Error()
		return m
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	d, err := r.api.GetChat(ctx, created.ID)
	if err != nil {
		m.Error = err.Error()
		return m
	}
	m.Profile = d.Profile
	t, err := r.target("chat", d.SessionID)
	if err != nil {
		m.Error = err.Error()
		return m
	}
	m.Agent, m.CLIVersion, m.Session = t.agent.Name, t.version, t.session
	m.Env = append(t.agent.ChatEnv(), "ICARO_TURN=<turn id>")

	text := r.run(t, t.first(pong))
	m.Cases = append(m.Cases, r.expect(t, "text", text, stream.KindDone, "pong"))
	m.Cases = append(m.Cases, toolLimits(t, text.raw))
	tool := r.run(t, t.first(fmt.Sprintf(oneTool, "list_integrations")))
	m.Cases = append(m.Cases, r.expectTools(t, "tool", tool, "list_integrations"))
	tools := r.run(t, t.first(fmt.Sprintf(twoTools, "list_integrations", "list_workflows")))
	m.Cases = append(m.Cases, r.expectTools(t, "tools", tools, "list_integrations", "list_workflows"))

	resume, conv, word := r.resume(t, &m)
	m.Cases = append(m.Cases, resume)
	if resume.Pass {
		m.Cases = append(m.Cases, r.restart(t, conv, word))
	}
	m.Cases = append(m.Cases, r.cancel(t), r.auth(t), r.badModel(t))
	m.Timing = r.timing(t, timingTurns)
	m.Cases = append(m.Cases, r.rateLimit(t))
	return m
}

// bot records a bot's turns under profile.
func (r *recorder) bot(profile string, keep bool) (m ModeReport) {
	m = ModeReport{Mode: "bot", Profile: profile}
	defer func() { m.Pass = m.Error == "" && allPass(m.Cases) }()
	name := "s11-" + slug(profile) + "-" + randHex(3)
	if _, err := r.icaro("bot", "create", name, "--profile", profile,
		"--instructions", "You are a test bot for Ícaro's spike S11. Answer in one short line."); err != nil {
		m.Error = err.Error()
		return m
	}
	if !keep {
		defer func() {
			if _, err := r.icaro("bot", "rm", name, "--yes"); err != nil && m.Error == "" {
				m.Error = "remove the bot: " + err.Error()
			}
		}()
	}
	// The bot's first message starts its container, through the daemon.
	if _, err := r.icaro("bot", "send", name, pong, "--wait", "--json"); err != nil {
		m.Error = err.Error()
		return m
	}
	var b apiclient.Bot
	if err := r.icaroJSON(&b, "bot", "show", name, "--json"); err != nil {
		m.Error = err.Error()
		return m
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sessions, err := r.api.ListSessions(ctx, "", "bot", "")
	if err != nil {
		m.Error = err.Error()
		return m
	}
	id := ""
	for _, s := range sessions {
		if s.BotID == b.ID && s.Status == "running" {
			id = s.ID
		}
	}
	if id == "" {
		m.Error = "the bot " + name + " has no running session"
		return m
	}
	t, err := r.target("bot", id)
	if err != nil {
		m.Error = err.Error()
		return m
	}
	m.Agent, m.CLIVersion, m.Session = t.agent.Name, t.version, t.session
	m.Env = append(t.agent.ChatEnv(), "ICARO_TURN=<turn id>")
	m.Cases = append(m.Cases, r.expect(t, "text", r.run(t, t.first(pong)), stream.KindDone, "pong"))
	m.Cases = append(m.Cases, r.expectTools(t, "tool", r.run(t, t.first(fmt.Sprintf(oneTool, "list_bots"))), "list_bots"))
	resume, _, _ := r.resume(t, &m)
	m.Cases = append(m.Cases, resume)
	m.Cases = append(m.Cases, r.rateLimit(t))
	return m
}

// target looks a running session up and asks its CLI for its version.
func (r *recorder) target(mode, session string) (*target, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ex, err := r.api.SessionExec(ctx, session)
	if err != nil {
		return nil, err
	}
	agent, err := creds.LookupAgent(ex.Agent)
	if err != nil {
		return nil, err
	}
	if len(agent.Run) == 0 {
		return nil, fmt.Errorf("session %s runs no agent CLI", session)
	}
	t := &target{mode: mode, session: session, exec: ex, agent: agent}
	var o, e bytes.Buffer
	if _, err := r.eng.Exec(ctx, ex.ContainerID, docker.ExecOptions{Cmd: []string{agent.Run[0], "--version"}, User: ex.User, Workdir: ex.Workdir}, &o, &e); err != nil {
		return nil, fmt.Errorf("%s --version: %w", agent.Run[0], err)
	}
	t.version = cliVersion(o.String() + e.String())
	return t, nil
}

var versionRe = regexp.MustCompile(`[0-9]+\.[0-9]+[0-9A-Za-z.+-]*`)

// cliVersion is the first version number in a --version output, which
// names the fixtures' directory.
func cliVersion(out string) string {
	if v := versionRe.FindString(out); v != "" {
		return v
	}
	return "unknown"
}

// resume teaches a word in a first turn and asks for it in a resumed one.
// It returns the conversation and the word for the restart case.
func (r *recorder) resume(t *target, m *ModeReport) (Case, string, string) {
	word := words[randInt(len(words))]
	ft := t.first(fmt.Sprintf(remember, word))
	m.First = ft.cmd
	o := r.run(t, ft)
	if o.terminal() != stream.KindDone {
		c := r.record(t, "resume", o, false)
		c.Note = "the first turn did not complete"
		return c, "", word
	}
	conv := o.conversation()
	rt := t.resumed(conv, recall)
	m.Resumed = rt.cmd
	c := r.expect(t, "resume", r.run(t, rt), stream.KindDone, word)
	if c.Conversation != "" && c.Conversation != conv {
		c.Note = join(c.Note, "the resumed turn reported conversation "+c.Conversation+", the first "+conv)
	}
	return c, conv, word
}

// restart stops and starts the session's container, then resumes conv:
// the conversation lives in the session's kept home layer.
func (r *recorder) restart(t *target, conv, word string) Case {
	c := Case{Name: "restart"}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	before := t.exec.ContainerID
	if _, err := r.api.StopSession(ctx, t.session); err != nil {
		c.Error = "stop: " + err.Error()
		return c
	}
	if _, err := r.api.StartSession(ctx, t.session); err != nil {
		c.Error = "start: " + err.Error()
		return c
	}
	ex, err := r.api.SessionExec(ctx, t.session)
	if err != nil {
		c.Error = err.Error()
		return c
	}
	t.exec = ex
	// The same stream as resume's: no fixture.
	got := r.check(t, "restart", r.run(t, t.resumed(conv, recall)), stream.KindDone, word, false)
	if ex.ContainerID == before {
		got.Note = join(got.Note, "the container did not change")
	}
	return got
}

// cancel stops a long turn once its first text arrives.
func (r *recorder) cancel(t *target) Case {
	tu := t.first(count)
	tu.cancel = true
	o := r.run(t, tu)
	c := r.record(t, "cancel", o, true)
	switch {
	case !o.cancelled:
		c.Note = "no text arrived to cancel after"
	case o.terminal() == stream.KindDone:
		c.Note = "the turn completed before the cancel"
	case o.err != nil:
		c.Note = "the turn did not end after the cancel"
	default:
		c.Pass = true
		c.Note = fmt.Sprintf("ended %.1fs after its first text", (o.total - o.firstText).Seconds())
	}
	return c
}

// noLogin runs a command with an empty home and none of the variables
// that carry a key or point at a login elsewhere. $0 is the home.
const noLogin = `h=$0; mkdir -p "$h" || exit 1; env -u ANTHROPIC_API_KEY -u ANTHROPIC_AUTH_TOKEN -u CLAUDE_CODE_OAUTH_TOKEN ` +
	`-u CLAUDE_CONFIG_DIR -u OPENAI_API_KEY -u CODEX_API_KEY -u CODEX_HOME HOME="$h" "$@"; rc=$?; rm -rf "$h"; exit $rc`

// auth runs a turn with no login at all.
func (r *recorder) auth(t *target) Case {
	tu := t.first(pong)
	tu.cmd = append([]string{"sh", "-c", noLogin, "/tmp/icaro-s11-home-" + randHex(6)}, tu.cmd...)
	c := r.expect(t, "auth", r.run(t, tu), stream.KindAuthRequired, "")
	if c.Terminal == string(stream.KindError) {
		c.Note = join(c.Note, "the parser calls this an error: add its message to the auth patterns in stream.classify")
	}
	return c
}

// badModel runs a turn that asks for a model that does not exist.
func (r *recorder) badModel(t *target) Case {
	tu := t.first(pong)
	switch {
	case t.agent.Name == "claude":
		tu.cmd = append(tu.cmd, "--model", noModel)
	case t.agent.Name == "codex" && len(tu.cmd) > 2:
		tu.cmd = append(append(append([]string(nil), tu.cmd[:2]...), "-c", `model="`+noModel+`"`), tu.cmd[2:]...)
	default:
		return Case{Name: "error", Skipped: true, Pass: true, Note: "no model flag known for " + t.agent.Name}
	}
	return r.expect(t, "error", r.run(t, tu), stream.KindError, "")
}

// timing runs n one-word turns and sums up when each started.
func (r *recorder) timing(t *target, n int) *Timing {
	var session, text, total []time.Duration
	complete := 0
	for range n {
		o := r.run(t, t.first(pong))
		r.noteRateLimit(t, o)
		if o.terminal() == stream.KindDone {
			complete++
		}
		if o.session > 0 {
			session = append(session, o.session)
		}
		if o.firstText > 0 {
			text = append(text, o.firstText)
		}
		total = append(total, o.total)
	}
	tm := &Timing{Turns: n, Session: percentiles(session), FirstText: percentiles(text), Total: percentiles(total)}
	tm.Pass = complete == n && tm.Session.N == n && tm.Session.P95 < float64(startBudget.Milliseconds())
	return tm
}

// rateLimit writes the ratelimit fixture when some turn hit a limit.
func (r *recorder) rateLimit(t *target) Case {
	raw, ok := r.rateLimited[t.mode]
	if !ok {
		return Case{Name: "ratelimit", Skipped: true, Pass: true, Note: "no turn hit a usage limit; the modeled fixture stays"}
	}
	c := Case{Name: "ratelimit", Pass: true}
	c.Fixture, c.Scrubbed, c.Error = r.writeFixture(t, "ratelimit", raw)
	c.Pass = c.Error == ""
	return c
}

// toolLimits checks Claude Code's init line: an assistant turn may see
// only the icaro tools, so any other is a built-in internal/creds does not
// deny yet.
func toolLimits(t *target, raw []byte) Case {
	c := Case{Name: "tool-limits"}
	if t.agent.Name != "claude" {
		c.Skipped, c.Pass = true, true
		c.Note = t.agent.Name + " does not list its tools in its stream; check them by hand"
		return c
	}
	var init struct {
		Type       string   `json:"type"`
		Subtype    string   `json:"subtype"`
		Tools      []string `json:"tools"`
		MCPServers []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"mcp_servers"`
	}
	found := false
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if json.Unmarshal(line, &init) == nil && init.Type == "system" && init.Subtype == "init" {
			found = true
			break
		}
	}
	if !found {
		c.Note = "the text turn had no init line"
		return c
	}
	var extra, servers []string
	for _, tool := range init.Tools {
		if !strings.HasPrefix(tool, creds.ChatTools+"__") {
			extra = append(extra, tool)
		}
	}
	icaro := false
	for _, s := range init.MCPServers {
		if s.Name == "icaro" && s.Status == "connected" {
			icaro = true
			continue
		}
		servers = append(servers, s.Name+" ("+s.Status+")")
	}
	c.Pass = len(extra) == 0 && len(servers) == 0 && icaro
	c.Note = fmt.Sprintf("%d tools", len(init.Tools))
	if len(extra) > 0 {
		c.Note = join(c.Note, "not denied: "+strings.Join(extra, ", "))
	}
	if len(servers) > 0 {
		c.Note = join(c.Note, "other MCP servers: "+strings.Join(servers, ", "))
	}
	if !icaro {
		c.Note = join(c.Note, "the icaro MCP server is not connected")
	}
	return c
}

// expect records a turn that should end with kind and, when want is set,
// name want in its text.
func (r *recorder) expect(t *target, name string, o outcome, kind stream.Kind, want string) Case {
	return r.check(t, name, o, kind, want, true)
}

// check is expect, writing the fixture only when asked.
func (r *recorder) check(t *target, name string, o outcome, kind stream.Kind, want string, fixture bool) Case {
	c := r.record(t, name, o, fixture)
	c.Pass = o.err == nil && o.terminal() == kind && (want == "" || strings.Contains(strings.ToLower(o.text()), strings.ToLower(want)))
	if !c.Pass && c.Note == "" {
		c.Note = fmt.Sprintf("want a %s turn", kind)
		if want != "" {
			c.Note += " naming " + want
		}
	}
	return c
}

// expectTools records a turn that should call each tool and get its
// result.
func (r *recorder) expectTools(t *target, name string, o outcome, tools ...string) Case {
	c := r.expect(t, name, o, stream.KindDone, "")
	called := map[string]string{}
	results := map[string]bool{}
	for _, ev := range o.events {
		switch ev.Kind {
		case stream.KindToolCall:
			called[ev.Tool] = ev.ToolID
		case stream.KindToolResult:
			results[ev.ToolID] = true
		}
	}
	for _, tool := range tools {
		id, ok := called[tool]
		if !ok {
			c.Pass = false
			c.Note = join(c.Note, tool+" was not called")
		} else if !results[id] {
			c.Pass = false
			c.Note = join(c.Note, tool+" got no result")
		}
	}
	return c
}

// record turns an outcome into a case, writing its stream as a fixture.
func (r *recorder) record(t *target, name string, o outcome, fixture bool) Case {
	r.noteRateLimit(t, o)
	c := Case{Name: name, ExitCode: o.code, Terminal: string(o.terminal()), Conversation: o.conversation(),
		Dropped: o.sum.Dropped, Millis: Millis{FirstByte: ms(o.firstByte), Session: ms(o.session), FirstText: ms(o.firstText), Total: ms(o.total)}}
	c.Text, _ = scrub(truncate(o.text(), 200))
	c.Stderr, _ = scrub(truncate(strings.TrimSpace(o.stderr), 1000))
	if o.err != nil {
		c.Error = o.err.Error()
	}
	for _, ev := range o.events {
		if k := string(ev.Kind); len(c.Events) == 0 || c.Events[len(c.Events)-1] != k {
			c.Events = append(c.Events, k)
		}
	}
	if fixture && len(bytes.TrimSpace(o.raw)) > 0 {
		var err string
		c.Fixture, c.Scrubbed, err = r.writeFixture(t, name, o.raw)
		c.Error = join(c.Error, err)
	}
	return c
}

func (r *recorder) noteRateLimit(t *target, o outcome) {
	if _, ok := r.rateLimited[t.mode]; !ok && o.terminal() == stream.KindRateLimited {
		r.rateLimited[t.mode] = o.raw
	}
}

// writeFixture writes a scrubbed stream as <agent>/<version>/<mode>-<name>.jsonl.
func (r *recorder) writeFixture(t *target, name string, raw []byte) (path string, scrubbed int, errText string) {
	clean, n := scrub(string(raw))
	path = filepath.Join(r.out, t.agent.Name, t.version, t.mode+"-"+name+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", n, err.Error()
	}
	if err := os.WriteFile(path, []byte(clean), 0o600); err != nil {
		return "", n, err.Error()
	}
	return path, n, ""
}

// secretRes match what a stream must not carry into the repository: keys,
// bearer tokens, JWTs, token fields and email addresses.
var secretRes = []*regexp.Regexp{
	regexp.MustCompile(`sk-(?:ant-)?[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]{16,}`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`(?i)("(?:access_token|refresh_token|id_token|api_key|apikey)"\s*:\s*")[^"]+`),
	regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`),
}

// scrub replaces what secretRes match and counts it.
func scrub(s string) (string, int) {
	n := 0
	for i, re := range secretRes {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			n++
			if i == 3 {
				return re.ReplaceAllString(m, "${1}[redacted]")
			}
			return "[redacted]"
		})
	}
	return s, n
}

// turn is one exec of an agent command.
type turn struct {
	cmd   []string
	err   error // building cmd
	env   []string
	stdin string
	// cancel stops the turn once its first text arrives.
	cancel bool
}

// outcome is what a turn produced.
type outcome struct {
	raw    []byte
	events []stream.Event
	sum    stream.Summary
	code   int
	stderr string
	err    error
	// cancelled is set once the cancel was sent.
	cancelled                            bool
	firstByte, session, firstText, total time.Duration
}

func (o outcome) terminal() stream.Kind {
	if o.sum.Terminal == nil {
		return ""
	}
	return o.sum.Terminal.Kind
}

func (o outcome) conversation() string {
	for _, ev := range o.events {
		if ev.Kind == stream.KindSession {
			return ev.ConversationID
		}
	}
	return ""
}

func (o outcome) text() string {
	var b strings.Builder
	for _, ev := range o.events {
		if ev.Kind == stream.KindText {
			b.WriteString(ev.Text)
		}
	}
	if b.Len() == 0 && o.sum.Terminal != nil {
		return o.sum.Terminal.Text
	}
	return b.String()
}

// launcher and leader start a turn in its own process group and write the
// group's pid, as the daemon's turn launcher does, so a cancel stops the
// CLI with what it started. Without setsid the command replaces the shell.
const (
	launcher = `if setsid -w true >/dev/null 2>&1; then exec setsid -w sh -c "$0" "$@"; fi; f=$1; shift; echo $$ > "$f"; exec "$@"`
	leader   = `f=$0; echo $$ > "$f"; "$@"; rc=$?; rm -f "$f"; exit $rc`
	// stopper sends TERM to the group in the pid file $0, then KILL after
	// five seconds.
	stopper = `p=$(cat "$0" 2>/dev/null) || exit 0; case $p in ''|*[!0-9]*) exit 0;; esac; ` +
		`kill -s TERM -- -"$p" 2>/dev/null || kill -s TERM "$p" 2>/dev/null; i=0; ` +
		`while [ $i -lt 5 ]; do kill -0 "$p" 2>/dev/null || exit 0; sleep 1; i=$((i+1)); done; ` +
		`kill -s KILL -- -"$p" 2>/dev/null; kill -s KILL "$p" 2>/dev/null; exit 0`
)

// run execs one turn, parsing its stream as it arrives.
func (r *recorder) run(t *target, tu turn) (o outcome) {
	if tu.err != nil {
		o.err = tu.err
		return o
	}
	parser, err := stream.New(t.agent.Name)
	if err != nil {
		o.err = err
		return o
	}
	id := "s11-" + randHex(6)
	pidFile := "/tmp/icaro-s11-" + id + ".pid"
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()

	type parsed struct {
		events        []stream.Event
		sum           stream.Summary
		err           error
		session, text time.Duration
		cancelled     bool
		stopped       chan struct{}
	}
	pr, pw := io.Pipe()
	var raw bytes.Buffer
	fw := &firstWrite{w: io.MultiWriter(&raw, pw)}
	start := time.Now()
	fw.start = start
	done := make(chan parsed, 1)
	go func() {
		var p parsed
		p.sum, p.err = stream.Read(pr, parser, func(ev stream.Event) {
			at := time.Since(start)
			p.events = append(p.events, ev)
			switch ev.Kind {
			case stream.KindSession:
				if p.session == 0 {
					p.session = at
				}
			case stream.KindText:
				if p.text == 0 {
					p.text = at
					if tu.cancel {
						p.cancelled = true
						p.stopped = make(chan struct{})
						go func(stopped chan struct{}) {
							r.stop(t, pidFile)
							close(stopped)
						}(p.stopped)
					}
				}
			}
		})
		// Keep the exec's output flowing after a terminal event.
		_, _ = io.Copy(io.Discard, pr)
		done <- p
	}()
	var errBuf bytes.Buffer
	o.code, o.err = r.eng.Exec(ctx, t.exec.ContainerID, docker.ExecOptions{
		Cmd: append([]string{"sh", "-c", launcher, leader, pidFile}, tu.cmd...), User: t.exec.User, Workdir: t.exec.Workdir,
		Env: append(append([]string(nil), tu.env...), "ICARO_TURN="+id), Stdin: []byte(tu.stdin),
	}, fw, &errBuf)
	o.total = time.Since(start)
	_ = pw.Close()
	p := <-done
	if o.err != nil {
		// A turn that ran out of time is still running.
		r.stop(t, pidFile)
	}
	if p.stopped != nil {
		<-p.stopped
	}
	if p.err != nil && o.err == nil {
		o.err = p.err
	}
	o.raw, o.events, o.sum, o.stderr = raw.Bytes(), p.events, p.sum, errBuf.String()
	o.session, o.firstText, o.cancelled, o.firstByte = p.session, p.text, p.cancelled, fw.first
	return o
}

// stop stops the turn whose group's pid is in pidFile.
func (r *recorder) stop(t *target, pidFile string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _ = r.eng.Exec(ctx, t.exec.ContainerID, docker.ExecOptions{Cmd: []string{"sh", "-c", stopper, pidFile}, User: t.exec.User}, io.Discard, io.Discard)
}

// firstWrite notes when the first output byte arrived. Docker's copy
// writes from one goroutine, and Exec returns after it ends.
type firstWrite struct {
	w     io.Writer
	start time.Time
	first time.Duration
}

func (f *firstWrite) Write(b []byte) (int, error) {
	if f.first == 0 && len(b) > 0 {
		f.first = time.Since(f.start)
	}
	return f.w.Write(b)
}

func percentiles(ds []time.Duration) Percentiles {
	p := Percentiles{N: len(ds)}
	if len(ds) == 0 {
		return p
	}
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	at := func(q float64) float64 {
		i := int(math.Ceil(q*float64(len(s)))) - 1
		return ms(s[max(i, 0)])
	}
	p.P50, p.P95, p.Max = at(0.50), at(0.95), ms(s[len(s)-1])
	return p
}

func ms(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/100) / 10 }

func (r *recorder) icaro(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.bin, args...) //nolint:gosec // the operator's own binary
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("icaro %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(e.String()+o.String()))
	}
	return o.String(), nil
}

func (r *recorder) icaroJSON(v any, args ...string) error {
	out, err := r.icaro(args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("icaro %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func (r *recorder) icaroVersion() string {
	out, err := r.icaro("version")
	if err != nil {
		return "unknown: " + err.Error()
	}
	return strings.TrimSpace(out)
}

func writeReport(path string, rep Report) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// printReport writes a table of the cases and the timing.
func printReport(w io.Writer, rep Report) {
	fmt.Fprintf(w, "\nicaro %s\n", rep.IcaroVersion)
	for _, m := range rep.Modes {
		fmt.Fprintf(w, "\n%s %s (%s %s, profile %s)\n", verdict(m.Pass, false), m.Mode, m.Agent, m.CLIVersion, m.Profile)
		if m.Error != "" {
			fmt.Fprintf(w, "  error: %s\n", m.Error)
		}
		if len(m.First) > 0 {
			fmt.Fprintf(w, "  first:   %s\n", strings.Join(m.First, " "))
		}
		if len(m.Resumed) > 0 {
			fmt.Fprintf(w, "  resumed: %s\n", strings.Join(m.Resumed, " "))
		}
		for _, c := range m.Cases {
			fmt.Fprintf(w, "  %-4s %-12s %-14s %8.0fms  %s\n", verdict(c.Pass, c.Skipped), c.Name, c.Terminal, c.Millis.Total, join(c.Note, c.Error))
		}
		if tm := m.Timing; tm != nil {
			fmt.Fprintf(w, "  %-4s timing over %d turns: session p50 %.0fms p95 %.0fms (budget %s); first text p50 %.0fms p95 %.0fms\n",
				verdict(tm.Pass, false), tm.Turns, tm.Session.P50, tm.Session.P95, startBudget, tm.FirstText.P50, tm.FirstText.P95)
		}
	}
}

func verdict(pass, skipped bool) string {
	switch {
	case skipped:
		return "SKIP"
	case pass:
		return "PASS"
	}
	return "FAIL"
}

func allPass(cs []Case) bool {
	for _, c := range cs {
		if !c.Pass {
			return false
		}
	}
	return len(cs) > 0
}

func join(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// newUUID is a random (version 4) UUID, as Claude Code's --session-id
// wants.
func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randInt(n int) int {
	b := make([]byte, 1)
	_, _ = rand.Read(b)
	return int(b[0]) % n
}
