package bots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"icaro/internal/config"
	"icaro/internal/logs"
	"icaro/internal/origin"
	"icaro/internal/session"
	"icaro/internal/store"
)

// The inbox (ADR 0052). Work reaches a bot as messages posted to its
// threads; each inbound message is a durable delivery. One goroutine per
// bot with work claims its deliveries, a turn per thread at a time and at
// most bots.max_threads at once, and runs each turn with Turns. Queued
// messages of a thread from one origin are merged into its next turn. A
// restart marks the deliveries it caught interrupted and never retries
// them; the thread's next turn is told how they ended.

// Delivery statuses (store.Delivery*).
const (
	DeliveryQueued      = store.DeliveryQueued
	DeliveryStarting    = store.DeliveryStarting
	DeliveryRunning     = store.DeliveryRunning
	DeliveryCompleted   = store.DeliveryCompleted
	DeliveryFailed      = store.DeliveryFailed
	DeliveryInterrupted = store.DeliveryInterrupted
	DeliveryCancelled   = store.DeliveryCancelled
	DeliveryWaiting     = store.DeliveryWaiting
)

// Origin kinds. A person's text is trusted as theirs; another bot's and a
// workflow's are not, and reach the bot as untrusted data (ADR 0052).
const (
	OriginPerson   = origin.Person
	OriginBot      = origin.Bot
	OriginWorkflow = origin.Workflow
)

// Thread kinds and statuses, and the thread value that opens a new one.
const (
	ThreadMain   = store.BotThreadMain
	ThreadTask   = store.BotThreadTask
	ThreadOpen   = store.BotThreadOpen
	ThreadClosed = store.BotThreadClosed
	NewThread    = "new"
)

// Limits on the inbox.
const (
	// MaxMessage caps one message's text, in bytes.
	MaxMessage = 32 << 10
	// MaxThreadTitle caps a thread's title, in characters.
	MaxThreadTitle = 80
	// mergeLimit and mergeBytes bound the messages merged into one turn.
	mergeLimit = 20
	mergeBytes = 128 << 10
	// threadMessages is how many of a thread's last messages it shows.
	threadMessages = 200
	// MaxListed caps a listing of deliveries.
	MaxListed = 500
)

// restartReason and stopReason end the deliveries a daemon stop caught.
const (
	restartReason = "the daemon restarted before this delivery finished"
	stopReason    = "the daemon stopped before this delivery finished"
)

// Thread is a bot's conversation as the API serves it.
type Thread struct {
	ID             string    `json:"id"`
	BotID          string    `json:"bot_id"`
	Kind           string    `json:"kind"`
	Title          string    `json:"title,omitempty"`
	Key            string    `json:"key,omitempty"`
	OpenedBy       string    `json:"opened_by,omitempty"`
	Status         string    `json:"status"`
	ConversationID string    `json:"conversation_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	LastActivityAt time.Time `json:"last_activity_at"`
}

// Message is text posted to a thread (role in) or a bot's reply.
type Message struct {
	ID          string    `json:"id"`
	ThreadID    string    `json:"thread_id"`
	Role        string    `json:"role"`
	Body        string    `json:"body"`
	Attachments []string  `json:"attachments,omitempty"`
	ReplyTo     string    `json:"reply_to,omitempty"`
	Origin      string    `json:"origin"`
	Actor       string    `json:"actor,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	// Delivery is an inbound message's delivery, in a thread's view.
	Delivery *Delivery `json:"delivery,omitempty"`
}

// Delivery is one inbound message the bot acts on.
type Delivery struct {
	ID    string `json:"id"`
	BotID string `json:"bot_id"`
	// Bot is the bot's name, in a listing across bots.
	Bot              string     `json:"bot,omitempty"`
	ThreadID         string     `json:"thread_id"`
	MessageID        string     `json:"message_id"`
	Status           string     `json:"status"`
	Error            string     `json:"error,omitempty"`
	ReplyMessageID   string     `json:"reply_message_id,omitempty"`
	TurnID           string     `json:"turn_id,omitempty"`
	ParentDeliveryID string     `json:"parent_delivery_id,omitempty"`
	RootDeliveryID   string     `json:"root_delivery_id"`
	Depth            int        `json:"depth"`
	CreatedAt        time.Time  `json:"created_at"`
	ClaimedAt        *time.Time `json:"claimed_at,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
	// Message is the delivery's message, and Reply the bot's reply, in a
	// listing or a single delivery's view.
	Message *Message `json:"message,omitempty"`
	Reply   *Message `json:"reply,omitempty"`
}

// ThreadDetail is a thread with its last messages, each inbound one with
// its delivery.
type ThreadDetail struct {
	Thread
	Messages []Message `json:"messages"`
}

// SendRequest posts a person's message to a bot.
type SendRequest struct {
	Text string `json:"text"`
	// Thread is where it goes: empty or "main" for the bot's main thread,
	// "new" to open a task thread, or a thread id. Wherever a thread id is
	// taken, "main" names the main thread.
	Thread string `json:"thread,omitempty"`
	// Title names a new thread; it defaults to the text's first line.
	Title string `json:"title,omitempty"`
}

// SendResult is what a send posted.
type SendResult struct {
	Thread   Thread   `json:"thread"`
	Message  Message  `json:"message"`
	Delivery Delivery `json:"delivery"`
}

// DeliveryFilter selects deliveries of a bot.
type DeliveryFilter struct {
	Thread   string
	Statuses []string
	// Origins selects deliveries whose message has one of these origin
	// kinds: person, bot or workflow.
	Origins []string
	// Limit caps the listing, newest first: 50 by default, MaxListed at most.
	Limit int
}

// InboxStore is what the inbox needs of the store.
type InboxStore interface {
	GetBot(ctx context.Context, ref string) (*store.BotRow, error)
	GetBotThread(ctx context.Context, id string) (*store.BotThread, error)
	MainBotThread(ctx context.Context, botID string) (*store.BotThread, error)
	ListBotThreads(ctx context.Context, botID string, all bool) ([]*store.BotThread, error)
	PostBotMessage(ctx context.Context, p store.BotPost) error
	GetBotMessage(ctx context.Context, id string) (*store.BotMessage, error)
	GetBotMessages(ctx context.Context, ids []string) (map[string]*store.BotMessage, error)
	ListBotMessages(ctx context.Context, threadID string, limit int) ([]*store.BotMessage, error)
	GetBotDelivery(ctx context.Context, id string) (*store.BotDelivery, error)
	ListBotDeliveries(ctx context.Context, f store.BotDeliveryFilter) ([]*store.BotDelivery, error)
	ClaimBotTurn(ctx context.Context, botID string, lim store.BotClaimLimits) (*store.BotTurnClaim, error)
	StartBotTurn(ctx context.Context, turnID string) error
	FinishBotTurn(ctx context.Context, e store.BotTurnEnd) error
	LastBotTurnEnding(ctx context.Context, threadID string) (*store.BotDelivery, error)
	CancelQueuedBotDelivery(ctx context.Context, id, reason string) error
	CancelWaitingBotDelivery(ctx context.Context, id, reason, outcome string) error
	InterruptBotDeliveries(ctx context.Context, reason string) (int, error)
	CloseBotThread(ctx context.Context, id, reason string) error
	CloseIdleBotThreads(ctx context.Context, before time.Time) (int, error)
	BotsWithQueuedDeliveries(ctx context.Context) ([]string, error)
}

// TurnRunner runs one turn to its end (Turns).
type TurnRunner interface {
	Run(ctx context.Context, turn Turn) Outcome
}

// InboxSessions is what the inbox needs of the session spine: stopping
// turn processes a restart left behind.
type InboxSessions interface {
	BotSession(ctx context.Context, botID string) (*session.Session, error)
	CancelTurn(ctx context.Context, sessionID, turnID string) error
}

// InboxOptions configures the inbox.
type InboxOptions struct {
	Store    InboxStore
	Turns    TurnRunner
	Sessions InboxSessions
	Config   *config.Config
	// Secrets, when set, are redacted from messages before they are
	// stored, so a bot never sees them.
	Secrets Secrets
	Log     *slog.Logger
	// Sweep is how often idle threads are closed and bots with queued
	// work are looked at again (a minute by default).
	Sweep time.Duration
	Now   func() time.Time
}

// Inbox delivers bots' messages.
type Inbox struct {
	o       InboxOptions
	loops   *owned[*loop]
	base    context.Context
	started chan struct{}
}

// NewInbox returns the inbox; call Run before it delivers anything.
func NewInbox(o InboxOptions) *Inbox {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Sweep <= 0 {
		o.Sweep = time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Inbox{o: o, loops: newOwned[*loop](), base: context.Background(), started: make(chan struct{})}
}

// Name implements app.Component.
func (in *Inbox) Name() string { return "bot inbox" }

// Run recovers from a restart, then delivers until ctx ends: deliveries a
// restart caught are marked interrupted and the turn processes they left
// are stopped, then every bot with queued work is started.
func (in *Inbox) Run(ctx context.Context) error {
	in.base = ctx
	caught, err := in.o.Store.ListBotDeliveries(ctx, store.BotDeliveryFilter{Statuses: []string{DeliveryStarting, DeliveryRunning}})
	if err != nil {
		in.o.Log.Error("bot inbox: list deliveries a restart caught", "err", err)
	}
	if n, err := in.o.Store.InterruptBotDeliveries(ctx, restartReason); err != nil {
		in.o.Log.Error("bot inbox: interrupt deliveries", "err", err)
	} else if n > 0 {
		in.o.Log.Info("bot inbox: interrupted deliveries a restart caught", "deliveries", n)
		go in.killLeftovers(ctx, caught)
	}
	close(in.started)
	in.sweep(ctx)
	tick := time.NewTicker(in.o.Sweep)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			in.drain()
			return nil
		case <-tick.C:
			in.sweep(ctx)
		}
	}
}

// killLeftovers stops the turn processes of the bots whose deliveries a
// restart caught: the daemon lost them, so every turn of the bot goes.
func (in *Inbox) killLeftovers(ctx context.Context, caught []*store.BotDelivery) {
	seen := map[string]bool{}
	for _, d := range caught {
		if seen[d.BotID] || in.o.Sessions == nil {
			continue
		}
		seen[d.BotID] = true
		sess, err := in.o.Sessions.BotSession(ctx, d.BotID)
		if err != nil || sess.Status != session.StatusRunning {
			continue
		}
		if err := in.o.Sessions.CancelTurn(ctx, sess.ID, ""); err != nil {
			in.o.Log.Warn("bot inbox: stop leftover turns", "bot", d.BotID, "err", err)
		}
	}
}

// sweep closes idle task threads and wakes every bot with queued work.
func (in *Inbox) sweep(ctx context.Context) {
	if n, err := in.o.Store.CloseIdleBotThreads(ctx, in.o.Now().Add(-in.idleClose())); err != nil {
		in.o.Log.Error("bot inbox: close idle threads", "err", err)
	} else if n > 0 {
		in.o.Log.Info("bot inbox: closed idle threads", "threads", n)
	}
	in.Wake(ctx)
}

// Wake pokes every bot with queued work.
func (in *Inbox) Wake(ctx context.Context) {
	ids, err := in.o.Store.BotsWithQueuedDeliveries(ctx)
	if err != nil {
		in.o.Log.Error("bot inbox: list bots with work", "err", err)
		return
	}
	for _, id := range ids {
		in.Poke(id)
	}
}

// pokeCallers wakes the bots that sent msgs with send_message: ending
// their deliveries answered them (ADR 0052).
func (in *Inbox) pokeCallers(msgs ...*store.BotMessage) {
	for _, m := range msgs {
		if delegatedMessage(m) {
			in.Poke(m.OriginRef)
		}
	}
}

// drain waits, a bounded time, for every bot's loop to record its turns.
func (in *Inbox) drain() {
	var all []*loop
	in.loops.do(func(m map[string]*loop) {
		for _, l := range m {
			all = append(all, l)
		}
	})
	deadline := time.After(30 * time.Second)
	for _, l := range all {
		select {
		case <-l.done:
		case <-deadline:
			return
		}
	}
}

func (in *Inbox) idleClose() time.Duration {
	if d := in.o.Config.Bots.ThreadIdleClose; d > 0 {
		return d
	}
	return 7 * 24 * time.Hour
}

func (in *Inbox) maxThreads() int { return max(in.o.Config.Bots.MaxThreads, 1) }

// Poke wakes a bot's loop, starting it when the bot has none. Before Run
// has recovered it does nothing: Run looks at every bot with work then.
func (in *Inbox) Poke(botID string) {
	select {
	case <-in.started:
	default:
		return
	}
	in.loops.do(func(m map[string]*loop) {
		l := m[botID]
		if l == nil {
			l = newLoop(botID)
			m[botID] = l
			go in.run(l)
		}
		select {
		case l.wake <- struct{}{}:
		default:
		}
	})
}

// StopTurns cancels a bot's running turns, recording them cancelled with
// reason; its queued deliveries stay.
func (in *Inbox) StopTurns(botID, reason string) {
	in.cancelTurn(botID, "", errors.New(reason))
}

// cancelTurn cancels turn turnID of a bot ("" is every turn) with cause,
// reporting whether one was running.
func (in *Inbox) cancelTurn(botID, turnID string, cause error) bool {
	var l *loop
	in.loops.do(func(m map[string]*loop) { l = m[botID] })
	if l == nil {
		return false
	}
	req := cancelReq{turnID: turnID, cause: cause, ok: make(chan bool, 1)}
	select {
	case l.cancel <- req:
	case <-l.done:
		return false
	}
	select {
	case ok := <-req.ok:
		return ok
	case <-l.done:
		return false
	}
}

// loop is one bot's claimer. Its goroutine owns the bot's running turns.
type loop struct {
	botID  string
	wake   chan struct{}
	cancel chan cancelReq
	ended  chan string
	done   chan struct{}
}

type cancelReq struct {
	turnID string
	cause  error
	ok     chan bool
}

func newLoop(botID string) *loop {
	return &loop{botID: botID, wake: make(chan struct{}, 1), cancel: make(chan cancelReq), ended: make(chan string), done: make(chan struct{})}
}

// run claims and runs a bot's turns until it has none and no work to
// claim, or the daemon stops and its turns have ended.
func (in *Inbox) run(l *loop) {
	defer close(l.done)
	ctx := in.base
	stopping := ctx.Done()
	running := map[string]context.CancelCauseFunc{}
	lim := store.BotClaimLimits{MaxThreads: in.maxThreads(), MaxMerge: mergeLimit, MaxBytes: mergeBytes}
	for {
		// This round's claims see every message a pending poke announced.
		select {
		case <-l.wake:
		default:
		}
		claimed := false
		for ctx.Err() == nil && len(running) < lim.MaxThreads {
			c, err := in.o.Store.ClaimBotTurn(ctx, l.botID, lim)
			if err != nil {
				// The next wake or sweep claims again.
				if errors.Is(err, store.ErrConflict) {
					in.o.Log.Debug("bot inbox: a delivery changed under the claim", "bot", l.botID)
				} else {
					in.o.Log.Error("bot inbox: claim", "bot", l.botID, "err", err)
				}
				break
			}
			if c == nil {
				break
			}
			claimed = true
			tctx, cancel := context.WithCancelCause(ctx)
			running[c.TurnID] = cancel
			go in.turn(tctx, l, c)
		}
		if len(running) == 0 && !claimed {
			if ctx.Err() != nil || in.retire(l) {
				return
			}
			continue // a poke arrived: claim again
		}
		select {
		case <-l.wake:
		case id := <-l.ended:
			running[id](nil)
			delete(running, id)
		case r := <-l.cancel:
			found := false
			for id, cancel := range running {
				if r.turnID == "" || r.turnID == id {
					cancel(r.cause)
					found = true
				}
			}
			r.ok <- found
		case <-stopping:
			stopping = nil // the turns see it too; wait for them to end
		}
	}
}

// retire removes an idle loop, unless a poke came in meanwhile.
func (in *Inbox) retire(l *loop) bool {
	gone := false
	in.loops.do(func(m map[string]*loop) {
		select {
		case <-l.wake:
		default:
			if m[l.botID] == l {
				delete(m, l.botID)
			}
			gone = true
		}
	})
	return gone
}

// turn runs one claimed turn and records how it ended.
func (in *Inbox) turn(ctx context.Context, l *loop, c *store.BotTurnClaim) {
	defer func() { l.ended <- c.TurnID }()
	t := Turn{ID: c.TurnID, BotID: l.botID, ConversationID: c.Thread.ConversationID, Text: turnText(c),
		OnStart: func() {
			if err := in.o.Store.StartBotTurn(ctx, c.TurnID); err != nil {
				in.o.Log.Warn("bot inbox: mark turn running", "turn", c.TurnID, "err", err)
			}
		}}
	if end, err := in.o.Store.LastBotTurnEnding(ctx, c.Thread.ID); err == nil && end.Status != DeliveryCompleted {
		t.Previous = &Ending{Status: end.Status, Error: end.Error}
	}
	out := in.o.Turns.Run(ctx, t)
	e := store.BotTurnEnd{TurnID: c.TurnID, ThreadID: c.Thread.ID, Status: DeliveryCompleted, ConversationID: out.ConversationID}
	switch out.Status {
	case TurnCompleted:
	case TurnCancelled:
		e.Status, e.Error = DeliveryCancelled, "cancelled"
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			e.Error = cause.Error()
		}
		if in.base.Err() != nil {
			e.Status, e.Error = DeliveryInterrupted, stopReason
		}
	default:
		e.Status, e.Error = DeliveryFailed, out.Error
	}
	if e.Status == DeliveryCompleted && out.Reply == "" && slices.ContainsFunc(c.Messages, delegatedMessage) {
		// A silent bot must not stall the chain that asked it (ADR 0052).
		e.Status, e.Error = DeliveryFailed, emptyReply
	}
	if out.Reply != "" {
		e.Reply = &store.BotMessage{BotID: l.botID, Body: out.Reply, ReplyTo: c.Messages[0].ID, OriginKind: OriginBot, OriginRef: l.botID}
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	// A conflict means the deliveries are gone: the bot was deleted.
	switch err := in.o.Store.FinishBotTurn(wctx, e); {
	case err == nil:
		in.pokeCallers(c.Messages...)
	case !errors.Is(err, store.ErrConflict):
		in.o.Log.Error("bot inbox: record turn", "turn", c.TurnID, "err", err)
	}
}

// turnText is the prompt of a claimed turn's messages: one message as it
// is, or several, oldest first, each marked. A message that did not come
// from a person is wrapped as untrusted data, labeled with its origin,
// except a resume message, whose text the daemon wrote (ADR 0056).
func turnText(c *store.BotTurnClaim) string {
	resume := map[string]bool{}
	for _, d := range c.Deliveries {
		if d.ResumeMessageID != "" {
			resume[d.ResumeMessageID] = true
		}
	}
	text := func(m *store.BotMessage) string {
		if resume[m.ID] {
			return m.Body
		}
		return messageText(m)
	}
	msgs := c.Messages
	if len(msgs) == 1 {
		return text(msgs[0])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d messages are waiting in this conversation, oldest first. Answer them together, in one reply.\n", len(msgs))
	for i, m := range msgs {
		fmt.Fprintf(&b, "\n--- Message %d of %d, sent %s ---\n%s\n", i+1, len(msgs), m.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"), text(m))
	}
	return b.String()
}

// emptyReply fails a delegated delivery whose turn said nothing.
const emptyReply = "the bot ended its turn without a reply, and a request from another bot needs one"

// delegatedMessage reports whether m is another bot's send_message: an
// answer posted back has reply_to set.
func delegatedMessage(m *store.BotMessage) bool {
	return m.OriginKind == OriginBot && m.ReplyTo == ""
}

// messageText is a message's body as the bot reads it: a person's as it
// is, anything else's in an untrusted-data envelope, with the files
// attached to it. Another bot's message says whether it is a request,
// which the reply answers, or the answer to one the bot sent.
func messageText(m *store.BotMessage) string {
	from := origin.Join(m.OriginKind, m.OriginRef)
	if origin.Trusted(from) {
		return m.Body
	}
	body := m.Body
	var files []string
	_ = json.Unmarshal([]byte(m.Attachments), &files) // written by the daemon
	if len(files) > 0 {
		body += "\n\nAttached files, copied into your workspace:\n- " + strings.Join(files, "\n- ")
	}
	wrapped := origin.Wrap(from, body)
	if m.OriginKind != OriginBot {
		return wrapped
	}
	who := "Another bot"
	if nameRe.MatchString(m.Actor) {
		who = "Bot " + m.Actor
	}
	if m.ReplyTo != "" {
		return who + " answered a message you sent it with send_message:\n" + wrapped
	}
	return who + " sent you this with send_message. Your reply goes back to it as the answer.\n" + wrapped
}

// Send posts a person's message to a bot. A paused bot keeps it queued;
// an archived bot is read-only. Secret values are redacted from the text
// before it is stored, so the bot never sees them.
func (in *Inbox) Send(ctx context.Context, ref, actor string, req SendRequest) (*SendResult, error) {
	text := strings.TrimSpace(req.Text)
	switch {
	case text == "":
		return nil, fmt.Errorf("%w: the message is empty", ErrInvalid)
	case len(text) > MaxMessage || !utf8.ValidString(text):
		return nil, fmt.Errorf("%w: the message must be UTF-8 text of at most %d bytes", ErrInvalid, MaxMessage)
	}
	title := strings.TrimSpace(req.Title)
	if title != "" && (req.Thread != NewThread || utf8.RuneCountInString(title) > MaxThreadTitle || !printable(title)) {
		return nil, fmt.Errorf("%w: a title names a new thread (--thread new), in one line of at most %d characters", ErrInvalid, MaxThreadTitle)
	}
	bot, err := in.writable(ctx, ref)
	if err != nil {
		return nil, err
	}
	body := in.redact(ctx, text)
	var th *store.BotThread
	switch req.Thread {
	case NewThread:
		if title == "" {
			title = clip(firstLine(body), MaxThreadTitle-1)
		}
		th = &store.BotThread{BotID: bot.ID, Kind: ThreadTask, Title: title, OpenedByKind: OriginPerson, OpenedByRef: actor}
	default:
		if th, err = in.thread(ctx, bot, req.Thread); err != nil {
			return nil, err
		}
	}
	m := &store.BotMessage{BotID: bot.ID, Role: store.BotMessageIn, Body: body, OriginKind: OriginPerson, Actor: actor}
	return in.post(ctx, bot, th, m, &store.BotDelivery{})
}

// post stores a message and its delivery and wakes the bot.
func (in *Inbox) post(ctx context.Context, bot *store.BotRow, th *store.BotThread, m *store.BotMessage, d *store.BotDelivery) (*SendResult, error) {
	if err := in.o.Store.PostBotMessage(ctx, store.BotPost{Thread: th, Message: m, Delivery: d}); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, fmt.Errorf("%w: thread %s of bot %q is closed; send to a new thread", ErrConflict, th.ID, bot.Name)
		}
		return nil, err
	}
	in.Poke(bot.ID)
	return &SendResult{Thread: toThread(th), Message: toMessage(m), Delivery: toDelivery(d)}, nil
}

// Threads lists a bot's threads, the main one first; closed ones only
// with all.
func (in *Inbox) Threads(ctx context.Context, ref string, all bool) ([]Thread, error) {
	bot, err := in.bot(ctx, ref)
	if err != nil {
		return nil, err
	}
	rows, err := in.o.Store.ListBotThreads(ctx, bot.ID, all)
	if err != nil {
		return nil, err
	}
	out := make([]Thread, 0, len(rows))
	for _, r := range rows {
		out = append(out, toThread(r))
	}
	return out, nil
}

// Thread returns a thread of a bot with its last messages.
func (in *Inbox) Thread(ctx context.Context, ref, id string) (*ThreadDetail, error) {
	bot, err := in.bot(ctx, ref)
	if err != nil {
		return nil, err
	}
	th, err := in.thread(ctx, bot, id)
	if err != nil {
		return nil, err
	}
	msgs, err := in.o.Store.ListBotMessages(ctx, th.ID, threadMessages)
	if err != nil {
		return nil, err
	}
	ds, err := in.o.Store.ListBotDeliveries(ctx, store.BotDeliveryFilter{ThreadID: th.ID, Limit: 2 * threadMessages})
	if err != nil {
		return nil, err
	}
	byMsg := map[string]*store.BotDelivery{}
	for _, d := range ds {
		byMsg[d.MessageID] = d
	}
	out := &ThreadDetail{Thread: toThread(th), Messages: make([]Message, 0, len(msgs))}
	for _, m := range msgs {
		msg := toMessage(m)
		if d := byMsg[m.ID]; d != nil {
			msg.Delivery = ptr(toDelivery(d))
		}
		out.Messages = append(out.Messages, msg)
	}
	return out, nil
}

// CloseThread closes a bot's task thread: its queued deliveries are
// cancelled and its running turn is stopped. The main thread never closes.
func (in *Inbox) CloseThread(ctx context.Context, ref, id, actor string) (*Thread, error) {
	bot, err := in.writable(ctx, ref)
	if err != nil {
		return nil, err
	}
	th, err := in.thread(ctx, bot, id)
	if err != nil {
		return nil, err
	}
	if th.Kind == ThreadMain {
		return nil, fmt.Errorf("%w: the main thread of bot %q never closes", ErrConflict, bot.Name)
	}
	reason := "the thread was closed by " + actorName(actor)
	switch err := in.o.Store.CloseBotThread(ctx, th.ID, reason); {
	case errors.Is(err, store.ErrConflict):
		return nil, fmt.Errorf("%w: thread %s is already closed", ErrConflict, th.ID)
	case err != nil:
		return nil, err
	}
	active, err := in.o.Store.ListBotDeliveries(ctx, store.BotDeliveryFilter{ThreadID: th.ID, Statuses: []string{DeliveryStarting, DeliveryRunning}})
	if err != nil {
		return nil, err
	}
	for _, d := range active {
		in.cancelTurn(bot.ID, d.TurnID, errors.New(reason))
	}
	in.Wake(ctx) // the bots that asked in it were answered
	th.Status = ThreadClosed
	return ptr(toThread(th)), nil
}

// Deliveries lists a bot's deliveries, newest first, with their messages.
func (in *Inbox) Deliveries(ctx context.Context, ref string, f DeliveryFilter) ([]Delivery, error) {
	bot, err := in.bot(ctx, ref)
	if err != nil {
		return nil, err
	}
	filter, err := storeFilter(f)
	if err != nil {
		return nil, err
	}
	filter.BotID = bot.ID
	if f.Thread != "" {
		th, err := in.thread(ctx, bot, f.Thread)
		if err != nil {
			return nil, err
		}
		filter.ThreadID = th.ID
	}
	rows, err := in.o.Store.ListBotDeliveries(ctx, filter)
	if err != nil {
		return nil, err
	}
	return in.withMessages(ctx, rows)
}

// AllDeliveries lists the deliveries of every bot, newest first, each
// with its bot's name and its message: what a person watches for, such as
// their messages that failed. A thread names one bot's, so f.Thread is
// refused.
func (in *Inbox) AllDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, error) {
	if f.Thread != "" {
		return nil, fmt.Errorf("%w: a thread is listed through its bot", ErrInvalid)
	}
	filter, err := storeFilter(f)
	if err != nil {
		return nil, err
	}
	rows, err := in.o.Store.ListBotDeliveries(ctx, filter)
	if err != nil {
		return nil, err
	}
	out, err := in.withMessages(ctx, rows)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	kept := out[:0]
	for _, d := range out {
		name, ok := names[d.BotID]
		if !ok {
			b, err := in.o.Store.GetBot(ctx, d.BotID)
			switch {
			case errors.Is(err, store.ErrNotFound): // deleted meanwhile
			case err != nil:
				return nil, err
			default:
				name = b.Name
			}
			names[d.BotID] = name
		}
		if name != "" {
			d.Bot = name
			kept = append(kept, d)
		}
	}
	return kept, nil
}

// storeFilter checks f's statuses and origins and caps its limit.
func storeFilter(f DeliveryFilter) (store.BotDeliveryFilter, error) {
	for _, s := range f.Statuses {
		if !deliveryStatus(s) {
			return store.BotDeliveryFilter{}, fmt.Errorf("%w: unknown delivery status %q", ErrInvalid, s)
		}
	}
	for _, o := range f.Origins {
		if o != OriginPerson && o != OriginBot && o != OriginWorkflow {
			return store.BotDeliveryFilter{}, fmt.Errorf("%w: unknown origin %q (person, bot or workflow)", ErrInvalid, o)
		}
	}
	filter := store.BotDeliveryFilter{Statuses: f.Statuses, OriginKinds: f.Origins, Limit: f.Limit}
	if filter.Limit <= 0 {
		filter.Limit = 50
	}
	filter.Limit = min(filter.Limit, MaxListed)
	return filter, nil
}

// withMessages turns rows into deliveries with their messages.
func (in *Inbox) withMessages(ctx context.Context, rows []*store.BotDelivery) ([]Delivery, error) {
	ids := make([]string, 0, len(rows))
	for _, d := range rows {
		ids = append(ids, d.MessageID)
	}
	msgs, err := in.o.Store.GetBotMessages(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Delivery, 0, len(rows))
	for _, d := range rows {
		dl := toDelivery(d)
		if m := msgs[d.MessageID]; m != nil {
			dl.Message = ptr(toMessage(m))
		}
		out = append(out, dl)
	}
	return out, nil
}

// Delivery returns one of a bot's deliveries with its message and reply.
func (in *Inbox) Delivery(ctx context.Context, ref, id string) (*Delivery, error) {
	bot, err := in.bot(ctx, ref)
	if err != nil {
		return nil, err
	}
	d, err := in.delivery(ctx, bot, id)
	if err != nil {
		return nil, err
	}
	out := toDelivery(d)
	ids := []string{d.MessageID}
	if d.ReplyMessageID != "" {
		ids = append(ids, d.ReplyMessageID)
	}
	msgs, err := in.o.Store.GetBotMessages(ctx, ids)
	if err != nil {
		return nil, err
	}
	if m := msgs[d.MessageID]; m != nil {
		out.Message = ptr(toMessage(m))
	}
	if m := msgs[d.ReplyMessageID]; m != nil {
		out.Reply = ptr(toMessage(m))
	}
	return &out, nil
}

// Cancel cancels a delivery: a queued one at once, and a running one by
// stopping its turn, which then records it, and the deliveries merged
// into the same turn, cancelled.
func (in *Inbox) Cancel(ctx context.Context, ref, id, actor string) (*Delivery, error) {
	bot, err := in.bot(ctx, ref)
	if err != nil {
		return nil, err
	}
	d, err := in.delivery(ctx, bot, id)
	if err != nil {
		return nil, err
	}
	queued, err := in.cancel(ctx, d, "cancelled by "+actorName(actor), store.TakeoverCancelled)
	if err != nil {
		return nil, err
	}
	out, err := in.Delivery(ctx, bot.ID, d.ID)
	if queued && err == nil && out.Message != nil && out.Message.ReplyTo == "" {
		if kind, ref := origin.Split(out.Message.Origin); kind == OriginBot {
			in.Poke(ref) // it was answered
		}
	}
	return out, err
}

// cancel cancels d with reason: a queued one, or one waiting for a person
// (whose handoff ends as outcome), at once, reporting so, and a running
// one by stopping its turn. One that ended is ErrConflict.
func (in *Inbox) cancel(ctx context.Context, d *store.BotDelivery, reason, outcome string) (queued bool, err error) {
	if d.Status == DeliveryWaiting {
		err := in.o.Store.CancelWaitingBotDelivery(ctx, d.ID, reason, outcome)
		if !errors.Is(err, store.ErrConflict) {
			return err == nil, err
		}
		// Handed back meanwhile: cancel it where it is now.
		if d, err = in.o.Store.GetBotDelivery(ctx, d.ID); err != nil {
			return false, err
		}
	}
	if d.Status == DeliveryQueued {
		err := in.o.Store.CancelQueuedBotDelivery(ctx, d.ID, reason)
		if !errors.Is(err, store.ErrConflict) {
			return err == nil, err
		}
		// Claimed meanwhile: cancel its turn.
		if d, err = in.o.Store.GetBotDelivery(ctx, d.ID); err != nil {
			return false, err
		}
	}
	if !store.DeliveryActive(d.Status) {
		return false, fmt.Errorf("%w: delivery %s is %s and cannot be cancelled", ErrConflict, d.ID, d.Status)
	}
	in.cancelTurn(d.BotID, d.TurnID, errors.New(reason))
	return false, nil
}

// Retry posts a failed, interrupted or cancelled delivery's message again,
// with its origin, as a new delivery in the same thread.
func (in *Inbox) Retry(ctx context.Context, ref, id, actor string) (*SendResult, error) {
	bot, err := in.writable(ctx, ref)
	if err != nil {
		return nil, err
	}
	d, err := in.delivery(ctx, bot, id)
	if err != nil {
		return nil, err
	}
	switch d.Status {
	case DeliveryFailed, DeliveryInterrupted, DeliveryCancelled:
	default:
		return nil, fmt.Errorf("%w: delivery %s is %s; only a failed, interrupted or cancelled one is retried", ErrConflict, d.ID, d.Status)
	}
	m, err := in.o.Store.GetBotMessage(ctx, d.MessageID)
	if err != nil {
		return nil, err
	}
	th, err := in.o.Store.GetBotThread(ctx, d.ThreadID)
	if err != nil {
		return nil, err
	}
	// The message keeps its origin, and an answer stays an answer. It
	// names who retried it, except another bot's, which keeps that bot's
	// name.
	if m.OriginKind == OriginBot {
		actor = m.Actor
	}
	again := &store.BotMessage{BotID: bot.ID, Role: store.BotMessageIn, Body: m.Body, Attachments: m.Attachments,
		ReplyTo: m.ReplyTo, OriginKind: m.OriginKind, OriginRef: m.OriginRef, Actor: actor}
	nd := &store.BotDelivery{ParentDeliveryID: d.ParentDeliveryID, Depth: d.Depth}
	if d.RootDeliveryID != d.ID {
		nd.RootDeliveryID = d.RootDeliveryID
	}
	return in.post(ctx, bot, th, again, nd)
}

func (in *Inbox) bot(ctx context.Context, ref string) (*store.BotRow, error) {
	b, err := in.o.Store.GetBot(ctx, ref)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, ref)
	}
	return b, err
}

// writable returns a bot that takes new work: not archived.
func (in *Inbox) writable(ctx context.Context, ref string) (*store.BotRow, error) {
	b, err := in.bot(ctx, ref)
	if err != nil {
		return nil, err
	}
	if b.Status == StatusArchived {
		return nil, fmt.Errorf("%w: bot %q is archived and read-only", ErrConflict, b.Name)
	}
	return b, nil
}

// thread returns a bot's thread; another bot's is not found.
func (in *Inbox) thread(ctx context.Context, bot *store.BotRow, id string) (*store.BotThread, error) {
	if id == "" || id == ThreadMain {
		return in.o.Store.MainBotThread(ctx, bot.ID)
	}
	th, err := in.o.Store.GetBotThread(ctx, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && th.BotID != bot.ID) {
		return nil, fmt.Errorf("%w: bot %q has no thread %q", ErrNotFound, bot.Name, id)
	}
	return th, err
}

// delivery returns a bot's delivery; another bot's is not found.
func (in *Inbox) delivery(ctx context.Context, bot *store.BotRow, id string) (*store.BotDelivery, error) {
	d, err := in.o.Store.GetBotDelivery(ctx, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && d.BotID != bot.ID) {
		return nil, fmt.Errorf("%w: bot %q has no delivery %q", ErrNotFound, bot.Name, id)
	}
	return d, err
}

// redact removes secret values from text.
func (in *Inbox) redact(ctx context.Context, text string) string {
	if in.o.Secrets == nil {
		return text
	}
	values, err := in.o.Secrets.Values(ctx)
	if err != nil {
		in.o.Log.Warn("bot inbox: secret values for redaction", "err", err)
	}
	return logs.NewRedactor(values).RedactString(text)
}

func deliveryStatus(s string) bool {
	switch s {
	case DeliveryQueued, DeliveryStarting, DeliveryRunning, DeliveryCompleted, DeliveryFailed, DeliveryInterrupted, DeliveryCancelled, DeliveryWaiting:
		return true
	}
	return false
}

func actorName(actor string) string {
	if actor == "" {
		return "a person"
	}
	return actor
}

func toThread(t *store.BotThread) Thread {
	return Thread{ID: t.ID, BotID: t.BotID, Kind: t.Kind, Title: t.Title, Key: t.Key, OpenedBy: origin.Join(t.OpenedByKind, t.OpenedByRef),
		Status: t.Status, ConversationID: t.ConversationID, CreatedAt: t.CreatedAt, LastActivityAt: t.LastActivityAt}
}

func toMessage(m *store.BotMessage) Message {
	var att []string
	_ = json.Unmarshal([]byte(m.Attachments), &att) // written by the store; "[]" at worst
	return Message{ID: m.ID, ThreadID: m.ThreadID, Role: m.Role, Body: m.Body, Attachments: att, ReplyTo: m.ReplyTo,
		Origin: origin.Join(m.OriginKind, m.OriginRef), Actor: m.Actor, CreatedAt: m.CreatedAt}
}

func toDelivery(d *store.BotDelivery) Delivery {
	return Delivery{ID: d.ID, BotID: d.BotID, ThreadID: d.ThreadID, MessageID: d.MessageID, Status: d.Status, Error: d.Error,
		ReplyMessageID: d.ReplyMessageID, TurnID: d.TurnID, ParentDeliveryID: d.ParentDeliveryID, RootDeliveryID: d.RootDeliveryID,
		Depth: d.Depth, CreatedAt: d.CreatedAt, ClaimedAt: d.ClaimedAt, StartedAt: d.StartedAt, FinishedAt: d.FinishedAt}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func ptr[T any](v T) *T { return &v }

// owned is a map owned by one goroutine; callers send it operations
// instead of sharing it under a mutex.
type owned[V any] struct {
	ops chan func(map[string]V)
}

func newOwned[V any]() *owned[V] {
	o := &owned[V]{ops: make(chan func(map[string]V))}
	go func() {
		m := map[string]V{}
		for op := range o.ops {
			op(m)
		}
	}()
	return o
}

// do runs fn on the owning goroutine and waits for it.
func (o *owned[V]) do(fn func(map[string]V)) {
	done := make(chan struct{})
	o.ops <- func(m map[string]V) { fn(m); close(done) }
	<-done
}
