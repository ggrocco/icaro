package computer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"icaro/internal/computer/cdp"
	"icaro/internal/store"
)

// Browser tool errors (ADR 0054).
var (
	// ErrBrowserInput is a call the agent can correct: a bad URL,
	// reference or argument.
	ErrBrowserInput = errors.New("invalid input")
	// ErrNoTab is a tab that does not exist in the caller's thread.
	ErrNoTab = errors.New("no such tab")
	// ErrStale is a reference from an older revision of the page.
	ErrStale = errors.New("stale reference")
	// ErrHeld is a tab a person or a protected entry holds.
	ErrHeld = errors.New("held")
	// ErrUncertain is an action whose outcome is unknown: contact was lost
	// while it was in flight.
	ErrUncertain = errors.New("uncertain")
	// ErrFenced is a tab whose last action is uncertain; it takes no
	// action until it is navigated again.
	ErrFenced = errors.New("fenced")
)

// Default browser timings (ADR 0054).
const (
	DefaultCallTimeout = 60 * time.Second
	maxWait            = 30 * time.Second
	defaultWait        = 10 * time.Second
	navTimeout         = 15 * time.Second
	// browserWait bounds how long a new connection waits for the
	// computer's browser: the supervisor serves its socket before Chrome
	// runs, refusing commands until then.
	browserWait = 30 * time.Second
)

// BrowserStore is what the browser tools need of the store.
type BrowserStore interface {
	GetComputer(ctx context.Context, id string) (*store.ComputerRow, error)
	ListComputerTabs(ctx context.Context, computerID string) ([]*store.ComputerTabRow, error)
	CreateComputerTab(ctx context.Context, t *store.ComputerTabRow) error
	UpdateComputerTab(ctx context.Context, t *store.ComputerTabRow) error
	DeleteComputerTab(ctx context.Context, id string) error
	OpenTakeover(ctx context.Context, computerID string) (*store.TakeoverRow, error)
	GetComputerByOwner(ctx context.Context, ownerKind, ownerID string) (*store.ComputerRow, error)
	RequestTakeover(ctx context.Context, t *store.TakeoverRow) error
}

// BrowserOptions configures Browsers.
type BrowserOptions struct {
	Computers *Manager
	Store     BrowserStore
	// Dial connects to the supervisor of owner's running computer; it
	// defaults to a bridge through Computers.
	Dial func(ctx context.Context, owner Owner) (io.ReadWriteCloser, error)
	// Secrets are redacted from snapshots and the browser log.
	Secrets interface {
		Values(ctx context.Context) ([]string, error)
	}
	// Workspaces takes finished downloads and gives uploads; without it
	// downloads stay in the computer's downloads directory.
	Workspaces Workspaces
	// CallTimeout bounds a tool call (DefaultCallTimeout).
	CallTimeout time.Duration
	Now         func() time.Time
	Log         *slog.Logger
}

// Browsers drives computers' browsers for the browser tools (ADR 0054):
// one driver goroutine per running computer owns its bridge connection,
// its tabs and their operation queues. Run must be running.
type Browsers struct {
	o       BrowserOptions
	get     chan driverReq
	peek    chan driverReq
	gone    chan *driver
	started chan struct{}
	done    chan struct{}
}

type driverReq struct {
	owner     Owner
	id        string
	container string
	reply     chan *driver
}

// NewBrowsers returns the browser drivers.
func NewBrowsers(o BrowserOptions) *Browsers {
	if o.CallTimeout <= 0 {
		o.CallTimeout = DefaultCallTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Dial == nil {
		o.Dial = o.Computers.dialBridge
	}
	return &Browsers{o: o, get: make(chan driverReq), peek: make(chan driverReq), gone: make(chan *driver), started: make(chan struct{}), done: make(chan struct{})}
}

// Name names the component.
func (b *Browsers) Name() string { return "browsers" }

// Run keeps the drivers until ctx ends.
func (b *Browsers) Run(ctx context.Context) error {
	defer close(b.done)
	close(b.started)
	drivers := map[string]*driver{}
	for {
		select {
		case r := <-b.get:
			d := drivers[r.id]
			if d == nil || d.container != r.container || d.ended() {
				if d != nil {
					d.stop()
				}
				d = newDriver(b, r.owner, r.id, r.container)
				drivers[r.id] = d
				go d.run(ctx)
			}
			r.reply <- d
		case r := <-b.peek:
			d := drivers[r.id]
			if d != nil && d.ended() {
				d = nil
			}
			r.reply <- d
		case d := <-b.gone:
			if drivers[d.id] == d {
				delete(drivers, d.id)
			}
		case <-ctx.Done():
			for _, d := range drivers {
				d.stop()
			}
			for _, d := range drivers {
				<-d.done
			}
			return nil
		}
	}
}

// Invalidate makes every element reference on computer id stale, as a new
// document would: a person drove it (ADR 0056), so the agent must look
// again. A computer without a driver has no references to invalidate.
func (b *Browsers) Invalidate(ctx context.Context, id string) error {
	select {
	case <-b.started:
	default:
		return errNotStarted
	}
	r := driverReq{id: id, reply: make(chan *driver, 1)}
	select {
	case b.peek <- r:
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
		return nil
	}
	d := <-r.reply
	if d == nil {
		return nil
	}
	done := make(chan struct{})
	select {
	case d.stale <- done:
	case <-d.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
	case <-d.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// driverFor returns the driver of owner's computer, which must run.
func (b *Browsers) driverFor(ctx context.Context, owner Owner, row *store.ComputerRow) (*driver, error) {
	select {
	case <-b.started:
	default:
		return nil, errNotStarted
	}
	r := driverReq{owner: owner, id: row.ID, container: row.ContainerID, reply: make(chan *driver, 1)}
	select {
	case b.get <- r:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.done:
		return nil, fmt.Errorf("%w: computers are shutting down", ErrUnavailable)
	}
	return <-r.reply, nil
}

// dialBridge connects to the supervisor of owner's computer through
// `icaro computer-bridge` (ADR 0053, invariant 5).
func (m *Manager) dialBridge(ctx context.Context, owner Owner) (io.ReadWriteCloser, error) {
	toBridge, clientOut := io.Pipe()
	clientIn, fromBridge := io.Pipe()
	go func() {
		err := m.Bridge(ctx, owner, toBridge, fromBridge)
		if err == nil {
			err = io.EOF
		}
		_ = fromBridge.CloseWithError(err)
		_ = toBridge.CloseWithError(err)
	}()
	return pipeConn{Reader: clientIn, WriteCloser: clientOut, in: clientIn}, nil
}

type pipeConn struct {
	io.Reader
	io.WriteCloser
	in *io.PipeReader
}

func (p pipeConn) Close() error {
	_ = p.in.Close()
	return p.WriteCloser.Close()
}

// op is one tool operation on a computer: on a tab, or on the browser
// when tab is empty.
type browserOp struct {
	name   string
	thread string
	tab    string
	// acts marks an action, which is fenced when contact is lost while it
	// is in flight; reading is not.
	acts bool
	// open asks the driver to create the tab first (browser_open).
	open bool
	// navigates lets a fenced or closed tab take the op (browser_navigate,
	// browser_close).
	navigates bool
	run       func(ctx context.Context, x *opEnv) (any, error)
	// local answers an op with no tab from the loop's state.
	local func(d *driver, st *driverState, thread string) any
	ctx   context.Context
	reply chan opResult
	// Owned by the loop.
	cancel context.CancelFunc
	lost   bool
}

type opResult struct {
	val any
	err error
}

// tabView is what an op sees of its tab when it starts.
type tabView struct {
	ID, Target, Session, URL, Title string
	Rev                             int
	Dialog                          string
	Frames                          []string // frame ids by snapshot index
	Last                            string   // the last snapshot's text
	// Began counts the downloads the tab began; Recent names the latest.
	Began  int
	Recent []string
	// Chooser is the file chooser open on the tab; Choosers counts those
	// it opened.
	Chooser  fileChooser
	Choosers int
}

// tabUpdate is what an op changes in its tab's state.
type tabUpdate struct {
	target, session *string
	url, title      *string
	frames          []string
	last            *string
	closed          bool
	// chose is set once the op answered the tab's file chooser.
	chose bool
}

// opEnv is an op's access to the browser and the loop.
type opEnv struct {
	c      *cdp.Client
	tab    tabView
	update tabUpdate
	d      *driver
}

// tab is one tab's state, owned by the driver loop.
type tab struct {
	row      *store.ComputerTabRow
	session  string
	rev      int
	dialog   string
	frames   []string
	last     string
	inflight *browserOp
	queue    []*browserOp
	began    int
	recent   []string
	chooser  fileChooser
	choosers int
}

func (t *tab) view() tabView {
	return tabView{ID: t.row.ID, Target: t.row.TargetID, Session: t.session, URL: t.row.URL, Title: t.row.Title, Rev: t.rev,
		Dialog: t.dialog, Frames: append([]string(nil), t.frames...), Last: t.last, Began: t.began, Recent: slices.Clone(t.recent),
		Chooser: t.chooser, Choosers: t.choosers}
}

// driver owns one computer's bridge connection, tabs and queues.
type driver struct {
	b         *Browsers
	owner     Owner
	id        string
	container string
	ops       chan *browserOp
	results   chan opDone
	waits     chan *eventWait
	views     chan viewReq
	savedc    chan savedDownload
	stale     chan chan struct{}
	quit      chan struct{}
	done      chan struct{}
}

type opDone struct {
	op  *browserOp
	tab string
	res opResult
	upd tabUpdate
}

// viewReq asks the loop for a tab's state as it is now.
type viewReq struct {
	tab   string
	reply chan tabView
}

// eventWait is an op waiting for an event of its tab's session.
type eventWait struct {
	session string
	match   func(cdp.Event) bool
	ctx     context.Context
	ch      chan cdp.Event
}

func newDriver(b *Browsers, owner Owner, id, container string) *driver {
	return &driver{b: b, owner: owner, id: id, container: container, ops: make(chan *browserOp), results: make(chan opDone),
		waits: make(chan *eventWait), views: make(chan viewReq), savedc: make(chan savedDownload), stale: make(chan chan struct{}),
		quit: make(chan struct{}), done: make(chan struct{})}
}

// ended reports whether the driver's loop is over.
func (d *driver) ended() bool {
	select {
	case <-d.done:
		return true
	default:
		return false
	}
}

// stop ends the driver; its ops fail as the computer is gone.
func (d *driver) stop() {
	select {
	case <-d.quit:
	default:
		close(d.quit)
	}
}

// do runs o on the driver and waits for its result.
func (d *driver) do(o *browserOp) (any, error) {
	o.reply = make(chan opResult, 1)
	select {
	case d.ops <- o:
	case <-d.done:
		return nil, fmt.Errorf("%w: the connection to the computer ended; try again", ErrUnavailable)
	case <-o.ctx.Done():
		return nil, o.ctx.Err()
	}
	select {
	case r := <-o.reply:
		return r.val, r.err
	case <-o.ctx.Done():
		// The loop answers the op when it finishes; nobody reads it.
		return nil, o.ctx.Err()
	}
}

// loop is the driver's state.
type driverState struct {
	c         *cdp.Client
	tabs      map[string]*tab // by tab id
	waits     []*eventWait
	downloads []*download
}

func (d *driver) run(parent context.Context) {
	// Done closes first, so the registry can tell an ended driver from a
	// live one before it hears that the driver is gone.
	defer func() {
		select {
		case d.b.gone <- d:
		case <-parent.Done():
		}
	}()
	defer close(d.done)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() {
		select {
		case <-d.quit:
			cancel()
		case <-ctx.Done():
		}
	}()
	conn, err := d.b.o.Dial(ctx, d.owner)
	if err != nil {
		d.b.o.Log.Error("browser: connect", "computer", d.id, "err", err)
		return
	}
	c := cdp.NewClient(conn)
	defer func() { _ = c.Close() }()
	st := &driverState{c: c, tabs: map[string]*tab{}}
	if err := d.attach(ctx, st); err != nil {
		d.b.o.Log.Error("browser: attach", "computer", d.id, "err", err)
		d.fail(ctx, st, err)
		return
	}
	for {
		select {
		case o := <-d.ops:
			d.accept(ctx, st, o)
		case r := <-d.results:
			d.finish(ctx, st, r)
		case w := <-d.waits:
			st.waits = append(st.waits, w)
		case r := <-d.views:
			var v tabView
			if t := st.tabs[r.tab]; t != nil {
				v = t.view()
			}
			r.reply <- v
		case sd := <-d.savedc:
			d.saved(st, sd)
		case done := <-d.stale:
			for _, t := range st.tabs {
				t.rev++
			}
			close(done)
		case ev, ok := <-c.Events():
			if !ok {
				d.fail(ctx, st, c.Err())
				return
			}
			d.event(ctx, st, ev)
		case <-ctx.Done():
			d.fail(context.WithoutCancel(ctx), st, fmt.Errorf("%w: the computer stopped", ErrUnavailable))
			return
		}
	}
}

// attach starts watching targets and settles the saved tabs against the
// browser's: a tab whose target is gone reopens at its saved URL unless
// it is fenced (ADR 0053).
func (d *driver) attach(ctx context.Context, st *driverState) error {
	if err := d.discover(ctx, st); err != nil {
		return err
	}
	d.downloadsTo(ctx, st)
	var targets struct {
		TargetInfos []targetInfo `json:"targetInfos"`
	}
	if err := st.c.Call(ctx, "", "Target.getTargets", nil, &targets); err != nil {
		return err
	}
	live := map[string]bool{}
	for _, t := range targets.TargetInfos {
		if t.Type == "page" {
			live[t.TargetID] = true
		}
	}
	rows, err := d.b.o.Store.ListComputerTabs(ctx, d.id)
	if err != nil {
		return err
	}
	for _, row := range rows {
		t := &tab{row: row}
		st.tabs[row.ID] = t
		if row.TargetID != "" && !live[row.TargetID] {
			row.TargetID = ""
			d.save(ctx, t)
		}
	}
	d.reopen(ctx, st)
	return nil
}

// discover starts watching targets, waiting for a browser that is not
// running yet.
func (d *driver) discover(ctx context.Context, st *driverState) error {
	deadline := time.Now().Add(browserWait)
	for {
		err := st.c.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil)
		if !browserDown(err) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// browserDown reports whether the supervisor refused a command because
// no browser runs (ADR 0053).
func browserDown(err error) bool {
	var e *cdp.Error
	return errors.As(err, &e) && e.Code == cdp.CodeBrowserDown
}

type targetInfo struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	OpenerID string `json:"openerId"`
}

// reopen queues a reopen of every unfenced tab without a target.
func (d *driver) reopen(ctx context.Context, st *driverState) {
	for _, t := range st.tabs {
		if t.row.TargetID != "" || t.row.Fenced {
			continue
		}
		url := t.row.URL
		if CheckURL(url) != nil {
			url = "about:blank"
		}
		d.enqueue(ctx, st, t, &browserOp{name: "reopen", thread: t.row.ThreadID, tab: t.row.ID, navigates: true, ctx: context.WithoutCancel(ctx),
			reply: make(chan opResult, 1), run: func(ctx context.Context, x *opEnv) (any, error) {
				_, err := x.createTarget(ctx, url)
				return nil, err
			}})
	}
}

// accept checks an op against its tab and queues it.
func (d *driver) accept(ctx context.Context, st *driverState, o *browserOp) {
	if o.tab == "" && !o.open {
		// Browser-level: answered from the loop's state.
		o.reply <- opResult{val: o.local(d, st, o.thread)}
		return
	}
	var t *tab
	if o.open {
		row := &store.ComputerTabRow{ComputerID: d.id, ThreadID: o.thread}
		if err := d.b.o.Store.CreateComputerTab(ctx, row); err != nil {
			o.reply <- opResult{err: err}
			return
		}
		t = &tab{row: row}
		st.tabs[row.ID] = t
		o.tab = row.ID
	} else if t = st.tabs[o.tab]; t == nil || t.row.ThreadID != o.thread {
		o.reply <- opResult{err: fmt.Errorf("%w: %q is not one of this conversation's tabs (browser_tabs lists them)", ErrNoTab, o.tab)}
		return
	}
	d.enqueue(ctx, st, t, o)
}

func (d *driver) enqueue(ctx context.Context, st *driverState, t *tab, o *browserOp) {
	if t.inflight != nil {
		t.queue = append(t.queue, o)
		return
	}
	d.start(ctx, st, t, o)
}

// start runs o on t beside the loop.
func (d *driver) start(ctx context.Context, st *driverState, t *tab, o *browserOp) {
	switch {
	case !o.navigates && t.row.Fenced:
		o.reply <- opResult{err: fmt.Errorf("%w: an action on tab %s was in flight when contact with the computer was lost, so it may have taken effect; "+
			"navigate the tab to reopen it and look at the page before repeating anything", ErrFenced, t.row.ID)}
		d.next(ctx, st, t)
		return
	case !o.navigates && !o.open && t.row.TargetID == "":
		o.reply <- opResult{err: fmt.Errorf("%w: tab %s is not open now; navigate it to reopen it", ErrNoTab, t.row.ID)}
		d.next(ctx, st, t)
		return
	}
	opCtx, cancel := context.WithCancel(o.ctx)
	o.cancel = cancel
	t.inflight = o
	x := &opEnv{c: st.c, tab: t.view(), d: d}
	go func() {
		val, err := o.run(opCtx, x)
		select {
		case d.results <- opDone{op: o, tab: t.row.ID, res: opResult{val: val, err: err}, upd: x.update}:
		case <-d.done:
		}
	}()
}

// finish applies a finished op and answers it, then starts the next.
func (d *driver) finish(ctx context.Context, st *driverState, r opDone) {
	r.op.cancel()
	t := st.tabs[r.tab]
	if t == nil || t.inflight != r.op {
		return // the tab went, and the op was answered then
	}
	t.inflight = nil
	if r.op.lost {
		d.next(ctx, st, t)
		return
	}
	u := r.upd
	changed := false
	if u.target != nil && *u.target != t.row.TargetID {
		t.row.TargetID, changed = *u.target, true
		t.rev++
		t.last, t.frames = "", nil
	}
	if u.session != nil {
		t.session = *u.session
	}
	if u.url != nil && (CleanURL(*u.url) != t.row.URL || *u.title != t.row.Title) {
		t.row.URL, t.row.Title, changed = CleanURL(*u.url), *u.title, true
	}
	if u.frames != nil {
		t.frames = u.frames
	}
	if u.last != nil {
		t.last = *u.last
	}
	if u.chose {
		t.chooser = fileChooser{}
	}
	if r.op.navigates && r.res.err == nil && t.row.Fenced {
		t.row.Fenced, changed = false, true
	}
	switch {
	case u.closed || (r.op.open && t.row.TargetID == ""):
		d.drop(ctx, st, t)
	case changed:
		d.save(ctx, t)
	}
	r.op.reply <- r.res
	d.next(ctx, st, t)
}

// next starts t's next queued op. A dropped tab has no queue: drop
// answered it.
func (d *driver) next(ctx context.Context, st *driverState, t *tab) {
	for t.inflight == nil && len(t.queue) > 0 {
		o := t.queue[0]
		t.queue = t.queue[1:]
		d.start(ctx, st, t, o)
	}
}

// drop forgets a closed tab and answers what waited on it.
func (d *driver) drop(ctx context.Context, st *driverState, t *tab) {
	delete(st.tabs, t.row.ID)
	if err := d.b.o.Store.DeleteComputerTab(ctx, t.row.ID); err != nil {
		d.b.o.Log.Error("browser: forget a tab", "tab", t.row.ID, "err", err)
	}
	for _, o := range t.queue {
		o.reply <- opResult{err: fmt.Errorf("%w: tab %s was closed", ErrNoTab, t.row.ID)}
	}
	t.queue = nil
}

func (d *driver) save(ctx context.Context, t *tab) {
	if err := d.b.o.Store.UpdateComputerTab(ctx, t.row); err != nil {
		d.b.o.Log.Error("browser: save a tab", "tab", t.row.ID, "err", err)
	}
}

// lose ends the ops in flight when contact is lost: an action is fenced
// and reported uncertain, never replayed (ADR 0054).
func (d *driver) lose(ctx context.Context, st *driverState, why string) {
	for _, t := range st.tabs {
		o := t.inflight
		if o == nil || o.lost {
			continue
		}
		o.lost = true
		o.cancel()
		if o.acts {
			t.row.Fenced = true
			d.save(ctx, t)
			o.reply <- opResult{err: fmt.Errorf("%w: %s while %s was in flight on tab %s; it may have taken effect, so look at the page before repeating it",
				ErrUncertain, why, o.name, t.row.ID)}
			continue
		}
		o.reply <- opResult{err: fmt.Errorf("%w: %s; try again", ErrUnavailable, why)}
	}
}

// fail ends the driver: actions in flight are fenced, queued ops fail.
func (d *driver) fail(ctx context.Context, st *driverState, err error) {
	why := "contact with the computer was lost"
	if err != nil && errors.Is(err, ErrUnavailable) {
		why = "the computer stopped"
	}
	d.lose(ctx, st, why)
	for _, t := range st.tabs {
		for _, o := range t.queue {
			o.reply <- opResult{err: fmt.Errorf("%w: %s; try again", ErrUnavailable, why)}
		}
		t.queue = nil
	}
	// Ops arriving until the driver is gone fail too.
	for {
		select {
		case o := <-d.ops:
			o.reply <- opResult{err: fmt.Errorf("%w: %s; try again", ErrUnavailable, why)}
		default:
			return
		}
	}
}

// event applies a browser event to the tabs.
func (d *driver) event(ctx context.Context, st *driverState, ev cdp.Event) {
	d.wake(st, ev)
	switch ev.Method {
	case cdp.EventBrowserExited:
		d.lose(ctx, st, "the browser exited")
		for _, t := range st.tabs {
			t.session, t.dialog, t.frames, t.last = "", "", nil, ""
			if t.row.TargetID != "" {
				t.row.TargetID = ""
				t.rev++
				d.save(ctx, t)
			}
		}
	case cdp.EventBrowserStarted:
		if err := st.c.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
			d.b.o.Log.Error("browser: watch targets", "computer", d.id, "err", err)
		}
		d.downloadsTo(ctx, st)
		d.reopen(ctx, st)
	case "Browser.downloadWillBegin", "Browser.downloadProgress":
		d.downloadEvent(ctx, st, ev)
	case "Target.targetCreated":
		var p struct {
			TargetInfo targetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(ev.Params, &p) != nil || p.TargetInfo.Type != "page" || p.TargetInfo.OpenerID == "" {
			return
		}
		// A page a tab opened (a popup or a new window) joins its thread.
		opener := d.byTarget(st, p.TargetInfo.OpenerID)
		if opener == nil || d.byTarget(st, p.TargetInfo.TargetID) != nil {
			return
		}
		row := &store.ComputerTabRow{ComputerID: d.id, ThreadID: opener.row.ThreadID, TargetID: p.TargetInfo.TargetID,
			URL: CleanURL(p.TargetInfo.URL), Title: p.TargetInfo.Title}
		if err := d.b.o.Store.CreateComputerTab(ctx, row); err != nil {
			d.b.o.Log.Error("browser: adopt a tab", "computer", d.id, "err", err)
			return
		}
		st.tabs[row.ID] = &tab{row: row}
	case "Target.targetInfoChanged":
		var p struct {
			TargetInfo targetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(ev.Params, &p) != nil {
			return
		}
		if t := d.byTarget(st, p.TargetInfo.TargetID); t != nil {
			if u := CleanURL(p.TargetInfo.URL); u != t.row.URL || p.TargetInfo.Title != t.row.Title {
				t.row.URL, t.row.Title = u, p.TargetInfo.Title
				d.save(ctx, t)
			}
		}
	case "Target.targetDestroyed":
		var p struct {
			TargetID string `json:"targetId"`
		}
		if json.Unmarshal(ev.Params, &p) != nil {
			return
		}
		// The page closed itself, or a person closed it.
		if t := d.byTarget(st, p.TargetID); t != nil && t.inflight == nil {
			d.drop(ctx, st, t)
		}
	case "Target.attachedToTarget":
		var p struct {
			SessionID  string     `json:"sessionId"`
			TargetInfo targetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			if t := d.byTarget(st, p.TargetInfo.TargetID); t != nil {
				t.session = p.SessionID
			}
		}
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			if t := d.bySession(st, p.SessionID); t != nil {
				t.session = ""
			}
		}
	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				ParentID string `json:"parentId"`
			} `json:"frame"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.Frame.ParentID == "" {
			if t := d.bySession(st, ev.SessionID); t != nil {
				// A new document: older references are stale, and its
				// file chooser went with the old one.
				t.rev++
				t.last, t.frames, t.dialog, t.chooser = "", nil, "", fileChooser{}
			}
		}
	case "Page.javascriptDialogOpening":
		if t := d.bySession(st, ev.SessionID); t != nil {
			if line := dialogLine(ev.Params); line != "" {
				t.dialog = line
			}
		}
	case "Page.javascriptDialogClosed":
		if t := d.bySession(st, ev.SessionID); t != nil {
			t.dialog = ""
		}
	case "Page.fileChooserOpened":
		d.chooserOpened(st, ev)
	}
}

// wake hands ev to the ops waiting for it.
func (d *driver) wake(st *driverState, ev cdp.Event) {
	kept := st.waits[:0]
	for _, w := range st.waits {
		switch {
		case w.ctx.Err() != nil:
		case w.session == ev.SessionID && w.match(ev):
			w.ch <- ev
		default:
			kept = append(kept, w)
		}
	}
	st.waits = kept
}

func (d *driver) byTarget(st *driverState, target string) *tab {
	for _, t := range st.tabs {
		if target != "" && t.row.TargetID == target {
			return t
		}
	}
	return nil
}

func (d *driver) bySession(st *driverState, session string) *tab {
	for _, t := range st.tabs {
		if session != "" && t.session == session {
			return t
		}
	}
	return nil
}

// TabInfo is a tab as browser_tabs lists it.
type TabInfo struct {
	Tab    string `json:"tab"`
	Title  string `json:"title,omitempty"`
	Origin string `json:"origin,omitempty"`
	URL    string `json:"url,omitempty"`
	// State is open, closed (not open now; navigate to reopen) or fenced.
	State string `json:"state"`
}

func (d *driver) list(st *driverState, thread string) []TabInfo {
	var rows []*store.ComputerTabRow
	for _, t := range st.tabs {
		if t.row.ThreadID == thread {
			rows = append(rows, t.row)
		}
	}
	// As they were opened.
	slices.SortFunc(rows, func(a, b *store.ComputerTabRow) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	out := make([]TabInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, tabInfo(r))
	}
	return out
}

func tabInfo(row *store.ComputerTabRow) TabInfo {
	state := "open"
	switch {
	case row.Fenced:
		state = "fenced"
	case row.TargetID == "":
		state = "closed"
	}
	return TabInfo{Tab: row.ID, Title: oneLine(row.Title), Origin: Origin(row.URL), URL: RedactURL(row.URL), State: state}
}

// refresh reads the tab's revision and dialog from the loop, which moves
// them as events arrive while the op runs. It first lets the loop read
// every event that came before, so an answer the op already has is never
// newer than the state it reads, nor than the waits the loop has woken.
func (x *opEnv) refresh(ctx context.Context) {
	if x.c.Flush(ctx) != nil {
		return
	}
	r := viewReq{tab: x.tab.ID, reply: make(chan tabView, 1)}
	select {
	case x.d.views <- r:
	case <-ctx.Done():
		return
	case <-x.d.done:
		return
	}
	if v := <-r.reply; v.ID != "" {
		x.tab.Rev, x.tab.Dialog, x.tab.Began, x.tab.Recent = v.Rev, v.Dialog, v.Began, v.Recent
		x.tab.Chooser, x.tab.Choosers = v.Chooser, v.Choosers
	}
}

// expect registers a wait for an event on the op's tab session before
// the op triggers it; the channel receives the first match.
func (x *opEnv) expect(ctx context.Context, session string, match func(cdp.Event) bool) <-chan cdp.Event {
	w := &eventWait{session: session, match: match, ctx: ctx, ch: make(chan cdp.Event, 1)}
	select {
	case x.d.waits <- w:
	case <-ctx.Done():
	case <-x.d.done:
	}
	return w.ch
}
