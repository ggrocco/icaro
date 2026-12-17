package bots

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"icaro/internal/mcp"
	"icaro/internal/session"
	"icaro/internal/store"
)

// fakeFiles copies nothing: it names where the copies would be.
type fakeFiles struct {
	err     error
	rmErr   error
	removed chan string
}

func (f *fakeFiles) CopyBotFiles(_, _, dir string, files []string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := make([]string, 0, len(files))
	for _, x := range files {
		out = append(out, dir+"/"+path.Base(x))
	}
	return out, nil
}

func (f *fakeFiles) RemoveBotFiles(botID, dir string) error {
	f.removed <- botID + ":" + dir
	return f.rmErr
}

type toolsTest struct {
	*inboxTest
	tools *Tools
	files *fakeFiles
}

// echoCaller is a tool that returns the caller the server derived.
const echoCaller = "echo_caller"

func newToolsTest(t *testing.T, depth, budget int) *toolsTest {
	t.Helper()
	it := newInboxTest(t, func(o *InboxOptions) {
		o.Config.Bots.MaxThreads = 4
		o.Config.Bots.MaxDelegationDepth = depth
		o.Config.Bots.MaxDeliveriesPerRoot = budget
	})
	srv := mcp.NewServer("icaro-bot", "test", BotInstructions)
	srv.AddTool(mcp.Tool{Name: echoCaller, Description: "caller", InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(ctx context.Context, _ json.RawMessage) (*mcp.ToolResult, error) {
			c, _ := mcp.CallerFrom(ctx)
			return mcp.JSONResult(c), nil
		}})
	files := &fakeFiles{removed: make(chan string, 4)}
	return &toolsTest{inboxTest: it, tools: NewTools(srv, it.in, it.db, files), files: files}
}

func identity(b *Bot) session.Identity {
	return session.Identity{SessionID: "s-" + b.ID, BotID: b.ID, Agent: "claude"}
}

// client is an MCP client of bot b's server, naming turn (if any).
func (tt *toolsTest) client(t *testing.T, b *Bot, turn string) *mcp.Client {
	t.Helper()
	h, err := tt.tools.BotHandler(identity(b))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	hdr := http.Header{}
	if turn != "" {
		hdr.Set(mcp.HeaderTurn, turn)
	}
	c := mcp.HTTPClient(srv.Client(), srv.URL, hdr)
	if _, err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

func call(t *testing.T, c *mcp.Client, tool string, args, out any) string {
	t.Helper()
	res, err := c.CallTool(context.Background(), tool, args)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		return res.Content[0].Text
	}
	if out != nil {
		if err := mcp.Structured(res, out); err != nil {
			t.Fatal(err)
		}
	}
	return ""
}

func callerOf(t *testing.T, c *mcp.Client) mcp.Caller {
	t.Helper()
	var got mcp.Caller
	if msg := call(t, c, echoCaller, map[string]any{}, &got); msg != "" {
		t.Fatal(msg)
	}
	return got
}

func send(t *testing.T, c *mcp.Client, bot, text string, files ...string) *SentMessage {
	t.Helper()
	var out SentMessage
	args := map[string]any{"bot": bot, "text": text}
	if len(files) > 0 {
		args["attachments"] = files
	}
	if msg := call(t, c, ToolSendMessage, args, &out); msg != "" {
		t.Fatalf("send_message: %s", msg)
	}
	return &out
}

func refused(t *testing.T, c *mcp.Client, tool string, args map[string]any, want string) {
	t.Helper()
	if msg := call(t, c, tool, args, nil); !strings.Contains(msg, want) {
		t.Fatalf("%s %v: %q, want %q", tool, args, msg, want)
	}
}

// TestBotTools walks a delegation chain: a person asks alpha, alpha asks
// beta, beta asks gamma. Each call is scoped to its socket's bot and
// trusted no more than the bot's running deliveries; the brakes hold; an
// interrupt reaches only what the caller started; and every end is
// answered to the thread that asked.
func TestBotTools(t *testing.T) {
	ctx := context.Background()
	tt := newToolsTest(t, 2, 32)
	alpha, beta, gamma := tt.bot(t, "alpha"), tt.bot(t, "beta"), tt.bot(t, "gamma")
	sleepy := tt.bot(t, "sleepy")
	if _, err := tt.m.Pause(ctx, sleepy.Name); err != nil {
		t.Fatal(err)
	}

	asked := tt.send(t, "alpha", "Find out about invoice 42.")
	ft1 := tt.turn(t)
	if ft1.BotID != alpha.ID {
		t.Fatalf("%+v", ft1.Turn)
	}
	a := tt.client(t, alpha, ft1.ID)
	if c := callerOf(t, a); c.Bot != alpha.ID || c.Turn != ft1.ID || c.Input != OriginPerson || c.ProjectID != MemoryScope(alpha.ID) ||
		c.SessionID != "s-"+alpha.ID || c.Principal != "session:s-"+alpha.ID || c.Scope != "write" || c.Agent != "claude" {
		t.Fatalf("a person's turn: %+v", c)
	}
	// No turn, or one that is not the bot's, is trusted as the bot itself
	// and cannot send.
	for _, turn := range []string{"", "d_unknown"} {
		x := tt.client(t, alpha, turn)
		if c := callerOf(t, x); c.Turn != "" || c.Input != "bot:"+alpha.ID {
			t.Fatalf("turn %q: %+v", turn, c)
		}
		refused(t, x, ToolSendMessage, map[string]any{"bot": "beta", "text": "hi"}, "only inside one of your turns")
		refused(t, x, ToolInterrupt, map[string]any{"delivery": "d_x"}, "only inside one of your turns")
	}

	var listed struct{ Bots []BotInfo }
	if msg := call(t, a, ToolListBots, map[string]any{}, &listed); msg != "" ||
		!slices.Equal(names(listed.Bots), []string{"beta", "gamma"}) {
		t.Fatalf("list_bots: %q %+v", msg, listed)
	}
	refused(t, a, ToolListBots, map[string]any{"x": 1}, "invalid arguments")
	refused(t, a, ToolSendMessage, map[string]any{"bot": "alpha", "text": "hi"}, "itself")
	refused(t, a, ToolSendMessage, map[string]any{"bot": "sleepy", "text": "hi"}, "is paused")
	refused(t, a, ToolSendMessage, map[string]any{"bot": "nobody", "text": "hi"}, "not found")
	refused(t, a, ToolSendMessage, map[string]any{"bot": "beta", "text": "  "}, "empty")
	refused(t, a, ToolSendMessage, map[string]any{"bot": "beta", "text": strings.Repeat("x", MaxMessage+1)}, "at most")
	refused(t, a, ToolSendMessage, map[string]any{"bot": "beta"}, "") // the schema's required text is checked as empty
	refused(t, a, ToolSendMessage, map[string]any{"bot": "beta", "text": "hi", "cc": "x"}, "invalid arguments")

	d1 := send(t, a, "beta", "What is the status of invoice 42?", "notes/a.txt")
	if d1.Bot != "beta" || d1.Note != sentNote || !slices.Equal(d1.Attachments, []string{"/workspace/inbox/" + d1.Delivery + "/a.txt"}) {
		t.Fatalf("%+v", d1)
	}
	ft2 := tt.turn(t)
	if ft2.BotID != beta.ID || ft2.ID != d1.Delivery ||
		!strings.HasPrefix(ft2.Text, "Bot alpha sent you this with send_message.") || !strings.Contains(ft2.Text, d1.Attachments[0]) {
		t.Fatalf("beta's turn %s:\n%s", ft2.ID, ft2.Text)
	}
	del, err := tt.in.Delivery(ctx, "beta", d1.Delivery)
	if err != nil || del.ParentDeliveryID != asked.Delivery.ID || del.RootDeliveryID != asked.Delivery.ID || del.Depth != 1 ||
		del.Message.Origin != "bot:"+alpha.ID || del.Message.Actor != "alpha" {
		t.Fatalf("%+v %v", del, err)
	}
	th, err := tt.in.Thread(ctx, "beta", d1.Thread)
	if err != nil || th.Kind != ThreadTask || th.Key != "bot:"+alpha.ID+"/"+asked.Delivery.ID || th.Title != "From alpha: What is the status of invoice 42?" ||
		th.OpenedBy != "bot:"+alpha.ID {
		t.Fatalf("%+v %v", th, err)
	}
	// beta's calls carry alpha's origin; alpha's still a person's.
	b := tt.client(t, beta, ft2.ID)
	if c := callerOf(t, b); c.Turn != ft2.ID || c.Input != "bot:"+alpha.ID {
		t.Fatalf("beta: %+v", c)
	}
	if c := callerOf(t, a); c.Input != OriginPerson {
		t.Fatalf("alpha: %+v", c)
	}

	// A follow-up of the same chain continues the thread, queued behind
	// the running turn; alpha can interrupt it, and beta cannot.
	d1b := send(t, a, "beta", "Also invoice 43.")
	if d1b.Thread != d1.Thread {
		t.Fatalf("a chain keeps its thread: %+v", d1b)
	}
	refused(t, b, ToolInterrupt, map[string]any{"delivery": d1b.Delivery}, "not one you started")
	refused(t, a, ToolInterrupt, map[string]any{"delivery": asked.Delivery.ID}, "not one you started")
	refused(t, a, ToolInterrupt, map[string]any{"delivery": "d_nope"}, "not one you started")
	var stopped Delivery
	if msg := call(t, a, ToolInterrupt, map[string]any{"delivery": d1b.Delivery}, &stopped); msg != "" ||
		stopped.Status != DeliveryCancelled || stopped.Error != "interrupted by bot alpha" {
		t.Fatalf("%q %+v", msg, stopped)
	}
	refused(t, a, ToolInterrupt, map[string]any{"delivery": d1b.Delivery}, "is cancelled and cannot be interrupted")

	// beta asks gamma, one deeper; gamma, at the depth limit, cannot ask.
	d2 := send(t, b, "gamma", "Look up invoice 42 in the ledger.")
	ft3 := tt.turn(t)
	if ft3.BotID != gamma.ID {
		t.Fatalf("%+v", ft3.Turn)
	}
	g := tt.client(t, gamma, ft3.ID)
	if c := callerOf(t, g); c.Input != "bot:"+beta.ID {
		t.Fatalf("gamma: %+v", c)
	}
	refused(t, g, ToolSendMessage, map[string]any{"bot": "alpha", "text": "help"}, "max_delegation_depth is 2")

	// alpha interrupts beta's running turn: the turn is cancelled and
	// alpha's thread is told.
	if msg := call(t, a, ToolInterrupt, map[string]any{"delivery": d1.Delivery}, &stopped); msg != "" || stopped.ID != d1.Delivery {
		t.Fatalf("%q %+v", msg, stopped)
	}
	tt.wait(t, "beta", d1.Delivery, DeliveryCancelled)

	// gamma ends with no reply: a delegated delivery fails, and beta is
	// answered in the thread that asked.
	ft3.end <- Outcome{Status: TurnCompleted}
	if got := tt.wait(t, "gamma", d2.Delivery, DeliveryFailed); got.Error != emptyReply {
		t.Fatalf("%+v", got)
	}
	ft4 := tt.turn(t)
	if ft4.BotID != beta.ID || !strings.HasPrefix(ft4.Text, "Bot gamma answered a message you sent it with send_message:") ||
		!strings.Contains(ft4.Text, "did not answer") {
		t.Fatalf("beta's answer turn:\n%s", ft4.Text)
	}
	// An answer is not a request: it completes without a reply.
	ft4.end <- Outcome{Status: TurnCompleted}
	tt.wait(t, "beta", ft4.ID, DeliveryCompleted)

	// alpha finishes its own turn, then reads both answers together.
	ft1.end <- Outcome{Status: TurnCompleted, Reply: "Asked beta."}
	tt.wait(t, "alpha", asked.Delivery.ID, DeliveryCompleted)
	ft5 := tt.turn(t)
	if ft5.BotID != alpha.ID || strings.Count(ft5.Text, "Bot beta answered") != 2 || !strings.Contains(ft5.Text, "interrupted by bot alpha") {
		t.Fatalf("alpha's answers:\n%s", ft5.Text)
	}
	// Its turn on bots' answers carries their origin.
	a5 := tt.client(t, alpha, ft5.ID)
	if c := callerOf(t, a5); c.Input != "bot:"+beta.ID {
		t.Fatalf("%+v", c)
	}
	ft5.end <- Outcome{Status: TurnCompleted}
	tt.wait(t, "alpha", ft5.ID, DeliveryCompleted)
	// Its turn has ended: the client can no longer act for it.
	refused(t, a5, ToolSendMessage, map[string]any{"bot": "beta", "text": "hi"}, "only inside one of your turns")
}

func names(bs []BotInfo) []string {
	var out []string
	for _, b := range bs {
		out = append(out, b.Name)
	}
	return out
}

// TestBotToolsBudget: a chain stops at bots.max_deliveries_per_root, and
// the attachments of the refused message are removed again.
func TestBotToolsBudget(t *testing.T) {
	ctx := context.Background()
	tt := newToolsTest(t, 3, 3)
	alpha, _ := tt.bot(t, "alpha"), tt.bot(t, "beta")
	tt.send(t, "alpha", "Go.")
	ft := tt.turn(t)
	a := tt.client(t, alpha, ft.ID)
	send(t, a, "beta", "one")
	tt.turn(t) // beta's
	send(t, a, "beta", "two")
	var out SentMessage
	msg := call(t, a, ToolSendMessage, map[string]any{"bot": "beta", "text": "three", "attachments": []string{"f.txt"}}, &out)
	if !strings.Contains(msg, "bots.max_deliveries_per_root allows") {
		t.Fatalf("%q", msg)
	}
	beta, _ := tt.m.Get(ctx, "beta")
	if got := <-tt.files.removed; !strings.HasPrefix(got, beta.ID+":inbox/d_") {
		t.Fatal(got)
	}
	// Removing them can fail too; the refusal stands.
	tt.files.rmErr = errors.New("busy")
	refused(t, a, ToolSendMessage, map[string]any{"bot": "beta", "text": "four", "attachments": []string{"f.txt"}}, "max_deliveries_per_root")
	<-tt.files.removed

	// Attachments that cannot be copied post nothing.
	tt.files.err = &session.ErrInvalid{Msg: `attachment "x" is not a file in /workspace`}
	refused(t, a, ToolSendMessage, map[string]any{"bot": "beta", "text": "x", "attachments": []string{"x"}}, "not a file in /workspace")
	tt.files.err = errors.New("disk full")
	refused(t, a, ToolSendMessage, map[string]any{"bot": "beta", "text": "x", "attachments": []string{"x"}}, "disk full")

	// An archived caller sends nothing.
	if _, err := tt.m.Archive(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	refused(t, a, ToolSendMessage, map[string]any{"bot": "beta", "text": "x"}, "")
}

// TestBotToolsServing: the server is served on a socket and over the
// relay only for a bot session, and a store it cannot read refuses the
// call rather than guess its trust.
func TestBotToolsServing(t *testing.T) {
	ctx := context.Background()
	tt := newToolsTest(t, 3, 32)
	alpha := tt.bot(t, "alpha")
	for _, id := range []session.Identity{{SessionID: "s1"}, {BotID: alpha.ID}} {
		if _, err := tt.tools.BotHandler(id); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v: %v", id, err)
		}
		if _, err := tt.tools.ServeBot(ctx, id, filepath.Join(t.TempDir(), "s")); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v: %v", id, err)
		}
	}
	sock := filepath.Join(t.TempDir(), "mcp.sock")
	stop, err := tt.tools.ServeBot(ctx, identity(alpha), sock)
	if err != nil {
		t.Fatal(err)
	}
	stop()

	// Tools need a bot caller.
	plain := mcp.InProcess(tt.tools.server, mcp.Caller{ProjectID: "p"})
	for _, tool := range []string{ToolListBots, ToolSendMessage, ToolInterrupt} {
		res, err := plain.CallTool(ctx, tool, map[string]any{})
		if err != nil || !res.IsError || !strings.Contains(res.Content[0].Text, "served to bots only") {
			t.Fatalf("%s: %+v %v", tool, res, err)
		}
	}

	tt.send(t, "alpha", "Go.")
	ft := tt.turn(t)
	a := tt.client(t, alpha, ft.ID)
	refused(t, a, ToolInterrupt, map[string]any{"cc": 1}, "invalid arguments")
	restore := hide(t, tt.db, "bot_messages")
	if _, err := a.CallTool(ctx, echoCaller, map[string]any{}); err == nil {
		t.Fatal("a caller whose trust is unknown must be refused")
	}
	restore()
	restore = hide(t, tt.db, "bot_deliveries")
	if _, err := a.CallTool(ctx, echoCaller, map[string]any{}); err == nil {
		t.Fatal("a caller whose turn is unknown must be refused")
	}
	restore()
	restore = hide(t, tt.db, "bots")
	refused(t, a, ToolListBots, map[string]any{}, "no such table")
	restore()
}

// TestTurnDelivery: the turn's own delivery is its parent in a chain.
func TestBotToolsBrowserCaller(t *testing.T) {
	ctx := context.Background()
	tt := newToolsTest(t, 2, 32)
	alpha := tt.bot(t, "alpha")
	asked := tt.send(t, "alpha", "Check the vendor portal.")
	ft := tt.turn(t)
	as := func(c mcp.Caller) context.Context { return mcp.WithCaller(ctx, c) }
	bot, thread, delivery, err := tt.tools.BrowserCaller(as(mcp.Caller{Bot: alpha.ID, Turn: ft.ID}), "browser_open")
	if err != nil || bot != alpha.ID || thread != asked.Delivery.ThreadID || delivery != asked.Delivery.ID {
		t.Fatalf("caller %s %s %s %v", bot, thread, delivery, err)
	}
	if _, _, _, err := tt.tools.BrowserCaller(as(mcp.Caller{Bot: alpha.ID}), "browser_open"); err == nil || !strings.Contains(err.Error(), "browser_open works only inside") {
		t.Fatalf("no turn: %v", err)
	}
	// Only a bot with a computer is served the browser tools.
	if tt.tools.HasComputer(ctx) || tt.tools.HasComputer(as(mcp.Caller{Bot: alpha.ID})) || tt.tools.HasComputer(as(mcp.Caller{Bot: "b_gone"})) {
		t.Fatal("no computer")
	}
	row, err := tt.db.GetBot(ctx, alpha.ID)
	if err != nil {
		t.Fatal(err)
	}
	row.Computer = "web"
	if err := tt.db.UpdateBot(ctx, row); err != nil {
		t.Fatal(err)
	}
	if !tt.tools.HasComputer(as(mcp.Caller{Bot: alpha.ID})) {
		t.Fatal("a computer")
	}
}

func TestTurnDelivery(t *testing.T) {
	ds := []*store.BotDelivery{{ID: "d_3", TurnID: "d_1"}, {ID: "d_1", TurnID: "d_1"}}
	if turnDelivery(ds).ID != "d_1" {
		t.Fatal("the turn's delivery")
	}
	if turnDelivery(ds[:1]).ID != "d_3" {
		t.Fatal("the oldest")
	}
	if boolOrder(true, false) != 1 || boolOrder(false, true) != -1 || boolOrder(true, true) != 0 {
		t.Fatal("boolOrder")
	}
}

// TestBotToolsPersonCancels: a person who cancels a bot's queued request
// answers the bot that sent it, which is woken to read the answer.
func TestBotToolsPersonCancels(t *testing.T) {
	ctx := context.Background()
	tt := newToolsTest(t, 3, 32)
	alpha, _ := tt.bot(t, "alpha"), tt.bot(t, "beta")
	tt.send(t, "alpha", "Go.")
	ft := tt.turn(t)
	a := tt.client(t, alpha, ft.ID)
	send(t, a, "beta", "one")
	busy := tt.turn(t) // beta's thread is busy, so the next one queues
	queued := send(t, a, "beta", "two")
	ft.end <- Outcome{Status: TurnCompleted, Reply: "Asked."}
	tt.wait(t, "alpha", ft.ID, DeliveryCompleted)
	if d, err := tt.in.Cancel(ctx, "beta", queued.Delivery, "ana"); err != nil || d.Status != DeliveryCancelled {
		t.Fatalf("%+v %v", d, err)
	}
	answer := tt.turn(t)
	if answer.BotID != alpha.ID || !strings.Contains(answer.Text, "cancelled by ana") {
		t.Fatalf("%+v:\n%s", answer.Turn, answer.Text)
	}
	answer.end <- Outcome{Status: TurnCompleted}
	busy.end <- Outcome{Status: TurnCompleted, Reply: "One."}
}
