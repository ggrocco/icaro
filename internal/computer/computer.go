// Package computer runs computers (ADR 0053): for a bot, or a coding
// session whose profile names a computer profile, a desktop and browser in
// its own container, network and egress proxy, which the daemon drives
// over the computer's bridge and people watch through its viewer. The
// agent never reaches it.
//
// The manager starts a computer on first use, at most
// computers.max_active at once, stops it after computers.idle_timeout
// without use, and at daemon start re-attaches the running computers whose
// owner still has them and stops the rest. One goroutine, Run, decides
// every start and stop, so the cap and a computer's state cannot race;
// the starts and stops themselves run beside it and report back.
package computer

import (
	"context"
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

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/sandbox"
	"icaro/internal/paths"
	"icaro/internal/session"
	"icaro/internal/store"
)

// Errors the manager returns.
var (
	// ErrNotFound reports an owner, or a computer, that does not exist.
	ErrNotFound = errors.New("not found")
	// ErrNoComputer reports an owner without a computer profile.
	ErrNoComputer = errors.New("no computer")
	// ErrUnavailable reports an owner that may not run its computer now:
	// a paused or archived bot.
	ErrUnavailable = errors.New("unavailable")
	// ErrNoSlot reports a start that waited SlotWait for one of
	// computers.max_active.
	ErrNoSlot = errors.New("no computer is free")
)

// DefaultSlotWait is how long a start waits for a free slot (ADR 0053).
const DefaultSlotWait = 60 * time.Second

// Owner names who a computer belongs to.
type Owner struct {
	Kind string // store.ComputerOwnerBot or store.ComputerOwnerSession
	ID   string
}

// Bot is the owner of a bot's computer.
func Bot(id string) Owner { return Owner{Kind: store.ComputerOwnerBot, ID: id} }

// Session is the owner of a coding session's computer (ADR 0053, settled
// question 2).
func Session(id string) Owner { return Owner{Kind: store.ComputerOwnerSession, ID: id} }

// Runtime is the container side of computers (container.DockerComputers).
type Runtime interface {
	Pin(ctx context.Context, ref string) (string, error)
	Start(ctx context.Context, s container.ComputerSpec) (container.ComputerAttachment, error)
	Stop(ctx context.Context, att container.ComputerAttachment)
	Alive(ctx context.Context, container string) (bool, error)
	Sweep(ctx context.Context, keep map[string]bool) error
	Bridge(ctx context.Context, container, user string, in io.Reader, out io.Writer) error
	Desktop(ctx context.Context, container, user string, in io.Reader, out io.Writer) error
}

// Store is what the manager needs of the store.
type Store interface {
	GetBot(ctx context.Context, ref string) (*store.BotRow, error)
	GetSession(ctx context.Context, id string) (*store.SessionRow, error)
	EnsureComputer(ctx context.Context, ownerKind, ownerID, profile string) (*store.ComputerRow, error)
	GetComputer(ctx context.Context, id string) (*store.ComputerRow, error)
	GetComputerByOwner(ctx context.Context, ownerKind, ownerID string) (*store.ComputerRow, error)
	ListComputerTabs(ctx context.Context, computerID string) ([]*store.ComputerTabRow, error)
	ListComputers(ctx context.Context, statuses ...string) ([]*store.ComputerRow, error)
	UpdateComputer(ctx context.Context, c *store.ComputerRow, from ...string) error
	TouchComputer(ctx context.Context, id string, now time.Time) error
	OpenTakeover(ctx context.Context, computerID string) (*store.TakeoverRow, error)
	DeleteComputerTabs(ctx context.Context, computerID string) error
	DeleteComputer(ctx context.Context, id string) error
}

// Options configure a Manager.
type Options struct {
	Store   Store
	Config  *config.Config
	Layout  paths.Layout
	Runtime Runtime
	// PickRuntime returns the OCI runtime for a profile's runtime setting
	// (container.ComputerRuntime).
	PickRuntime func(ctx context.Context, configured string) (string, error)
	// PreviewRoute returns the route a session's computer holds to the
	// session's own preview, "host:port=service:port", or "" when it has
	// no running preview (preview.Manager.ComputerRoute). Without it a
	// session's computer reaches no preview.
	PreviewRoute func(ctx context.Context, sessionID string) (string, error)
	// UID and GID the computer runs as, which own its directories; they
	// default to the daemon's user, or 1000 for a root daemon.
	UID, GID int
	Now      func() time.Time
	// Tick is how often idle computers are stopped (default 30s);
	// SlotWait how long a start waits for a free slot (DefaultSlotWait).
	Tick     time.Duration
	SlotWait time.Duration
	Log      *slog.Logger
}

// Computer is a computer as people and tools see it.
type Computer struct {
	ID        string `json:"id"`
	OwnerKind string `json:"owner_kind"`
	OwnerID   string `json:"owner_id"`
	Profile   string `json:"profile"`
	Status    string `json:"status"`
	// Preview is the preview address a session's running computer
	// reaches, "host:port"; empty for a bot's.
	Preview    string     `json:"preview,omitempty"`
	Runtime    string     `json:"runtime,omitempty"`
	Image      string     `json:"image,omitempty"`
	Error      string     `json:"error,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

func toComputer(r *store.ComputerRow) *Computer {
	preview, _, _ := strings.Cut(r.Route, "=")
	return &Computer{ID: r.ID, OwnerKind: r.OwnerKind, OwnerID: r.OwnerID, Profile: r.Profile, Status: r.Status, Preview: preview,
		Runtime: r.Runtime, Image: r.Image, Error: r.Error, LastUsedAt: r.LastUsedAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// op is what a request asks of the loop.
type op int

const (
	opEnsure op = iota // start the computer unless it runs
	opStop             // stop it if it runs
	opReset            // stop it and wipe its browser profile
)

// request is one ensure, stop or reset, answered on reply.
type request struct {
	op      op
	id      string // computer id
	profile string // opEnsure: the profile the owner has now
	route   string // opEnsure: the preview route the owner has now
	ctx     context.Context
	reply   chan error
}

// result is a finished start, stop or reset.
type result struct {
	req *request
	err error
}

// errNotStarted answers a request made before Run started, which it
// does once Docker answers.
var errNotStarted = fmt.Errorf("%w: computers have not started; Docker has not answered yet", ErrUnavailable)

// Manager runs computers. Ensure is answered once Run has started; until
// then it fails with ErrUnavailable, and Stop and Reset settle only a
// computer that is already stopped.
type Manager struct {
	o       Options
	reqs    chan *request
	results chan result
	expired chan *request
	started chan struct{}
	done    chan struct{}
}

// New returns a manager.
func New(o Options) *Manager {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Tick <= 0 {
		o.Tick = 30 * time.Second
	}
	if o.SlotWait <= 0 {
		o.SlotWait = DefaultSlotWait
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.UID == 0 && o.GID == 0 {
		o.UID, o.GID = os.Getuid(), os.Getgid()
	}
	if o.UID == 0 {
		o.UID, o.GID = 1000, 1000
	}
	return &Manager{o: o, reqs: make(chan *request), results: make(chan result), expired: make(chan *request),
		started: make(chan struct{}), done: make(chan struct{})}
}

// User is the uid:gid a computer runs as, and its bridge.
func (m *Manager) User() string { return fmt.Sprintf("%d:%d", m.o.UID, m.o.GID) }

// MaxActive is the cap on running computers.
func (m *Manager) MaxActive() int { return max(m.o.Config.Computers.MaxActive, 1) }

// IdleTimeout is how long a computer runs unused before it stops.
func (m *Manager) IdleTimeout() time.Duration {
	if d := m.o.Config.Computers.IdleTimeout; d > 0 {
		return d
	}
	return 15 * time.Minute
}

// Profile returns the computer profile owner has now: ErrNotFound for an
// owner that does not exist, ErrNoComputer for one without a computer,
// ErrUnavailable for one that may not run it now.
func (m *Manager) Profile(ctx context.Context, owner Owner) (string, error) {
	switch owner.Kind {
	case store.ComputerOwnerBot:
		bot, err := m.o.Store.GetBot(ctx, owner.ID)
		if errors.Is(err, store.ErrNotFound) {
			return "", fmt.Errorf("%w: bot %q", ErrNotFound, owner.ID)
		}
		if err != nil {
			return "", err
		}
		switch {
		case bot.Computer == "":
			return "", fmt.Errorf("%w: bot %s has no computer; give it a computer profile (icaro bot edit %s --computer <profile>)", ErrNoComputer, bot.Name, bot.Name)
		case bot.Status != store.BotActive:
			return "", fmt.Errorf("%w: bot %s is %s, so its computer does not run", ErrUnavailable, bot.Name, bot.Status)
		}
		if _, ok := m.o.Config.Computers.Profiles[bot.Computer]; !ok {
			return "", fmt.Errorf("%w: bot %s's computer profile %q is not in computers.profiles", ErrNoComputer, bot.Name, bot.Computer)
		}
		return bot.Computer, nil
	case store.ComputerOwnerSession:
		row, err := m.o.Store.GetSession(ctx, owner.ID)
		if errors.Is(err, store.ErrNotFound) {
			return "", fmt.Errorf("%w: session %q", ErrNotFound, owner.ID)
		}
		if err != nil {
			return "", err
		}
		profile, err := m.sessionProfile(row)
		if err != nil {
			return "", err
		}
		if row.Status != session.StatusRunning {
			return "", fmt.Errorf("%w: session %s is %s, so its computer does not run", ErrUnavailable, row.ID, row.Status)
		}
		return profile, nil
	}
	return "", fmt.Errorf("%w: computers for %q owners are not supported", ErrNoComputer, owner.Kind)
}

// sessionProfile is the computer profile of a session: the one its agent
// profile names, or the one its desktop implies (ADR 0053, settled
// questions 2 and 3). Only coding sessions, an agent's or an agent
// step's, have one.
func (m *Manager) sessionProfile(row *store.SessionRow) (string, error) {
	if row.Kind != session.KindAgent && row.Kind != session.KindStep {
		return "", fmt.Errorf("%w: session %s is a %s session; only coding sessions have a computer", ErrNoComputer, row.ID, row.Kind)
	}
	name := m.o.Config.SessionComputer(row.Profile)
	if name == "" {
		return "", fmt.Errorf("%w: session %s's profile %s has no desktop and names no computer; set profiles.%s.computer to a computer profile", ErrNoComputer, row.ID, row.Profile, row.Profile)
	}
	if _, ok := m.o.Config.ComputerProfile(name); !ok {
		return "", fmt.Errorf("%w: session %s's computer profile %q is not in computers.profiles", ErrNoComputer, row.ID, name)
	}
	return name, nil
}

// HasComputer reports whether owner has a computer profile, whether or not
// its computer may run now.
func (m *Manager) HasComputer(ctx context.Context, owner Owner) bool {
	_, err := m.Profile(ctx, owner)
	return err == nil || errors.Is(err, ErrUnavailable)
}

// route is the preview route owner's computer holds: a running session's
// own preview, or nothing.
func (m *Manager) route(ctx context.Context, owner Owner) (string, error) {
	if owner.Kind != store.ComputerOwnerSession || m.o.PreviewRoute == nil {
		return "", nil
	}
	return m.o.PreviewRoute(ctx, owner.ID)
}

// botIDRe is the shape of a bot id, and sessionIDRe of a session's;
// anything else never names a directory.
var (
	botIDRe     = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)
)

// ownerDirs are the host directories of an owner's computer.
type ownerDirs struct {
	browser, downloads, uploads, log string
}

// dirs returns owner's directories: a bot's under its own directory, a
// session's under the session's computer directory, removed with it.
func (m *Manager) dirs(owner Owner) (ownerDirs, error) {
	switch {
	case owner.Kind == store.ComputerOwnerBot && botIDRe.MatchString(owner.ID):
		l := m.o.Layout
		return ownerDirs{l.BotBrowser(owner.ID), l.BotDownloads(owner.ID), l.BotUploads(owner.ID), l.BotBrowserLog(owner.ID)}, nil
	case owner.Kind == store.ComputerOwnerSession && sessionIDRe.MatchString(owner.ID):
		d := m.o.Layout.SessionComputer(owner.ID)
		return ownerDirs{filepath.Join(d, "browser"), filepath.Join(d, "downloads"), filepath.Join(d, "uploads"), filepath.Join(d, "browser.log")}, nil
	}
	return ownerDirs{}, fmt.Errorf("%w: no directories for %s %q", ErrNoComputer, owner.Kind, owner.ID)
}

// Dirs returns the host directories of owner's browser profile and
// downloads.
func (m *Manager) Dirs(owner Owner) (browser, downloads string, err error) {
	d, err := m.dirs(owner)
	return d.browser, d.downloads, err
}

// UploadDir returns the host directory where files are staged for owner's
// browser to upload; the computer mounts it read-only.
func (m *Manager) UploadDir(owner Owner) (string, error) {
	d, err := m.dirs(owner)
	return d.uploads, err
}

// LogPath returns owner's browser log (ADR 0054).
func (m *Manager) LogPath(owner Owner) (string, error) {
	d, err := m.dirs(owner)
	return d.log, err
}

// Get returns owner's computer. An owner with a computer profile that
// never started one has a stopped computer with no id.
func (m *Manager) Get(ctx context.Context, owner Owner) (*Computer, error) {
	row, err := m.o.Store.GetComputerByOwner(ctx, owner.Kind, owner.ID)
	if err == nil {
		return toComputer(row), nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	profile, perr := m.Profile(ctx, owner)
	if perr != nil && !errors.Is(perr, ErrUnavailable) {
		return nil, perr
	}
	if profile == "" {
		// A paused bot's, or a stopped session's, profile is still its own.
		switch owner.Kind {
		case store.ComputerOwnerBot:
			if bot, err := m.o.Store.GetBot(ctx, owner.ID); err == nil {
				profile = bot.Computer
			}
		case store.ComputerOwnerSession:
			if row, err := m.o.Store.GetSession(ctx, owner.ID); err == nil {
				profile, _ = m.sessionProfile(row)
			}
		}
	}
	return &Computer{OwnerKind: owner.Kind, OwnerID: owner.ID, Profile: profile, Status: store.ComputerStopped}, nil
}

// Ensure returns owner's running computer, starting it when it is not.
// Over computers.max_active it waits up to SlotWait for a slot, then
// fails with ErrNoSlot.
func (m *Manager) Ensure(ctx context.Context, owner Owner) (*Computer, error) {
	profile, err := m.Profile(ctx, owner)
	if err != nil {
		return nil, err
	}
	route, err := m.route(ctx, owner)
	if err != nil {
		return nil, err
	}
	row, err := m.o.Store.EnsureComputer(ctx, owner.Kind, owner.ID, profile)
	if err != nil {
		return nil, err
	}
	if err := m.ask(ctx, &request{op: opEnsure, id: row.ID, profile: profile, route: route}); err != nil {
		return nil, err
	}
	if row, err = m.o.Store.GetComputer(ctx, row.ID); err != nil {
		return nil, err
	}
	return toComputer(row), nil
}

// Stop stops owner's computer, if it runs; its browser profile stays.
func (m *Manager) Stop(ctx context.Context, owner Owner) error {
	return m.ownerOp(ctx, owner, opStop)
}

// Reset stops owner's computer and wipes its browser profile: cookies,
// storage and signed-in sessions. The next start pins the current image.
func (m *Manager) Reset(ctx context.Context, owner Owner) error {
	return m.ownerOp(ctx, owner, opReset)
}

func (m *Manager) ownerOp(ctx context.Context, owner Owner, o op) error {
	row, err := m.o.Store.GetComputerByOwner(ctx, owner.Kind, owner.ID)
	switch {
	case errors.Is(err, store.ErrNotFound) && o == opReset:
		// Never started, but a profile directory may be left over.
		browser, _, derr := m.Dirs(owner)
		if derr != nil {
			return derr
		}
		return wipe(browser)
	case errors.Is(err, store.ErrNotFound):
		return nil
	case err != nil:
		return err
	}
	err = m.ask(ctx, &request{op: o, id: row.ID})
	if errors.Is(err, errNotStarted) && row.Status == store.ComputerStopped {
		// Nothing runs before Run starts: a stopped computer has nothing
		// to stop, and its reset only wipes.
		if o == opStop {
			return nil
		}
		return m.stop(ctx, row, true)
	}
	return err
}

// StopBot stops a bot's computer (bots.Computers) because the bot
// changed: it was paused, archived, removed or given another computer
// profile. Before Run starts there is nothing to wait for: Reconcile
// stops any computer whose owner may no longer run it.
func (m *Manager) StopBot(ctx context.Context, botID string) error {
	if err := m.Stop(ctx, Bot(botID)); !errors.Is(err, errNotStarted) {
		return err
	}
	return nil
}

// ResetBot stops a bot's computer and wipes its browser profile
// (bots.Computers).
func (m *Manager) ResetBot(ctx context.Context, botID string) error { return m.Reset(ctx, Bot(botID)) }

// SessionStopped stops a coding session's computer because the session
// stopped (session.ComputerHook); its browser profile stays for the
// session's next start. Before Run starts, Reconcile stops it.
func (m *Manager) SessionStopped(ctx context.Context, sessionID string) error {
	if err := m.Stop(ctx, Session(sessionID)); !errors.Is(err, errNotStarted) {
		return err
	}
	return nil
}

// SessionRemoved removes a coding session's computer with the session
// (session.ComputerHook): it stops it, forgets it and deletes its
// directory, browser profile and downloads included (ADR 0053, settled
// question 2).
func (m *Manager) SessionRemoved(ctx context.Context, sessionID string) error {
	owner := Session(sessionID)
	d, err := m.dirs(owner)
	if err != nil {
		return err
	}
	if err := m.SessionStopped(ctx, sessionID); err != nil {
		return err
	}
	row, err := m.o.Store.GetComputerByOwner(ctx, owner.Kind, owner.ID)
	switch {
	case err == nil:
		if err := m.o.Store.DeleteComputer(ctx, row.ID); err != nil {
			return err
		}
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	return wipe(filepath.Dir(d.browser))
}

// Touch records a use of computer id, which postpones its idle stop.
func (m *Manager) Touch(ctx context.Context, id string) error {
	return m.o.Store.TouchComputer(ctx, id, m.o.Now())
}

// Bridge connects in and out to the supervisor of owner's running
// computer (ADR 0053, invariant 5). It returns when the bridge ends.
func (m *Manager) Bridge(ctx context.Context, owner Owner, in io.Reader, out io.Writer) error {
	row, err := m.running(ctx, owner)
	if err != nil {
		return err
	}
	return m.o.Runtime.Bridge(ctx, row.ContainerID, m.User(), in, out)
}

// Desktop relays in and out to the screen of owner's running computer,
// its x11vnc (ADR 0056). The caller filters what a viewer sends. It
// returns when the relay ends.
func (m *Manager) Desktop(ctx context.Context, owner Owner, in io.Reader, out io.Writer) error {
	row, err := m.running(ctx, owner)
	if err != nil {
		return err
	}
	return m.o.Runtime.Desktop(ctx, row.ContainerID, m.User(), in, out)
}

// running returns owner's computer, which must be running.
func (m *Manager) running(ctx context.Context, owner Owner) (*store.ComputerRow, error) {
	row, err := m.o.Store.GetComputerByOwner(ctx, owner.Kind, owner.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s %s has no computer", ErrNotFound, owner.Kind, owner.ID)
	}
	if err != nil {
		return nil, err
	}
	if row.Status != store.ComputerRunning || row.ContainerID == "" {
		return nil, fmt.Errorf("%w: the computer is %s", ErrUnavailable, row.Status)
	}
	return row, nil
}

// ask hands req to the loop and waits for its answer. A start the loop
// queued for a slot that never came answers ErrNoSlot; leaving early
// leaves the start running.
func (m *Manager) ask(ctx context.Context, req *request) error {
	select {
	case <-m.started:
	default:
		return errNotStarted
	}
	req.ctx, req.reply = ctx, make(chan error, 1)
	select {
	case m.reqs <- req:
	case <-ctx.Done():
		return ctx.Err()
	case <-m.done:
		return fmt.Errorf("%w: computers are shutting down", ErrUnavailable)
	}
	select {
	case err := <-req.reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-m.done:
		return fmt.Errorf("%w: computers are shutting down", ErrUnavailable)
	}
}

// loop is the state Run owns.
type loop struct {
	busy    map[string]*request   // the start, stop or reset in flight per computer
	pending map[string][]*request // requests for a busy computer, in order
	waiters map[string][]*request // ensures answered when the start in flight ends
	queue   []*request            // ensures waiting for a slot
}

// Run reconciles, then serves requests and stops idle computers until ctx
// ends.
func (m *Manager) Run(ctx context.Context) error {
	defer close(m.done)
	close(m.started)
	if err := m.Reconcile(ctx); err != nil {
		m.o.Log.Error("computers: reconcile", "err", err)
	}
	l := &loop{busy: map[string]*request{}, pending: map[string][]*request{}, waiters: map[string][]*request{}}
	t := time.NewTicker(m.o.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case req := <-m.reqs:
			m.handle(ctx, l, req)
		case r := <-m.results:
			m.finish(ctx, l, r)
		case req := <-m.expired:
			if i := slices.Index(l.queue, req); i >= 0 {
				l.queue = slices.Delete(l.queue, i, i+1)
				req.reply <- fmt.Errorf("%w: all %d run (computers.max_active); try again later", ErrNoSlot, m.MaxActive())
			}
		case <-t.C:
			m.idle(ctx, l)
		}
	}
}

// handle decides one request.
func (m *Manager) handle(ctx context.Context, l *loop, req *request) {
	if l.busy[req.id] != nil {
		l.pending[req.id] = append(l.pending[req.id], req)
		return
	}
	row, err := m.o.Store.GetComputer(ctx, req.id)
	if errors.Is(err, store.ErrNotFound) {
		req.reply <- fmt.Errorf("%w: computer %s", ErrNotFound, req.id)
		return
	}
	if err != nil {
		req.reply <- err
		return
	}
	switch req.op {
	case opEnsure:
		switch {
		case row.Status == store.ComputerRunning && row.Profile == req.profile && row.Route == req.route:
			req.reply <- m.Touch(ctx, row.ID)
		case row.Status == store.ComputerRunning:
			// A new computer profile is a new boundary, and a new preview
			// route a new proxy: stop, then start.
			l.pending[req.id] = append(l.pending[req.id], req)
			m.begin(ctx, l, &request{op: opStop, id: req.id, ctx: context.WithoutCancel(ctx), reply: make(chan error, 1)}, row)
		case m.active(ctx) >= m.MaxActive():
			l.queue = append(l.queue, req)
			time.AfterFunc(m.o.SlotWait, func() {
				select {
				case m.expired <- req:
				case <-m.done:
				}
			})
		default:
			m.begin(ctx, l, req, row)
		}
	case opStop, opReset:
		if row.Status == store.ComputerStopped && req.op == opStop {
			req.reply <- nil
			return
		}
		m.begin(ctx, l, req, row)
	}
}

// active counts the computers starting or running. Only the loop moves a
// computer between these and stopped, so the count is current.
func (m *Manager) active(ctx context.Context) int {
	rows, err := m.o.Store.ListComputers(ctx, store.ComputerStarting, store.ComputerRunning)
	if err != nil {
		m.o.Log.Error("computers: list", "err", err)
		return m.MaxActive() // assume full rather than over-start
	}
	return len(rows)
}

// begin starts req's work beside the loop and marks its computer busy.
func (m *Manager) begin(ctx context.Context, l *loop, req *request, row *store.ComputerRow) {
	l.busy[req.id] = req
	bg := context.WithoutCancel(ctx)
	if req.op == opEnsure {
		row.Status, row.Profile, row.Route, row.Error = store.ComputerStarting, req.profile, req.route, ""
		if err := m.o.Store.UpdateComputer(ctx, row, store.ComputerStopped); err != nil {
			delete(l.busy, req.id)
			req.reply <- err
			m.next(ctx, l, req.id)
			return
		}
		l.waiters[req.id] = append(l.waiters[req.id], req)
		go func() { m.report(result{req, m.start(bg, row)}) }()
		return
	}
	go func() { m.report(result{req, m.stop(bg, row, req.op == opReset)}) }()
}

// report hands a finished start or stop back to the loop.
func (m *Manager) report(r result) {
	select {
	case m.results <- r:
	case <-m.done:
	}
}

// finish answers a finished start or stop, then what waited on it.
func (m *Manager) finish(ctx context.Context, l *loop, r result) {
	delete(l.busy, r.req.id)
	if r.req.op == opEnsure {
		for _, w := range l.waiters[r.req.id] {
			w.reply <- r.err
		}
		delete(l.waiters, r.req.id)
	} else {
		r.req.reply <- r.err
	}
	m.next(ctx, l, r.req.id)
	m.fill(ctx, l)
}

// next handles the requests that waited for computer id, in order, until
// one makes it busy again.
func (m *Manager) next(ctx context.Context, l *loop, id string) {
	for len(l.pending[id]) > 0 && l.busy[id] == nil {
		req := l.pending[id][0]
		l.pending[id] = l.pending[id][1:]
		m.handle(ctx, l, req)
	}
	if len(l.pending[id]) == 0 {
		delete(l.pending, id)
	}
}

// fill starts queued computers while slots are free, skipping callers
// that gave up.
func (m *Manager) fill(ctx context.Context, l *loop) {
	for len(l.queue) > 0 && m.active(ctx) < m.MaxActive() {
		req := l.queue[0]
		l.queue = l.queue[1:]
		if req.ctx.Err() != nil {
			continue
		}
		m.handle(ctx, l, req)
	}
}

// idle stops running computers unused for IdleTimeout. A computer a
// person holds (an active takeover lease, ADR 0056) is not idle.
func (m *Manager) idle(ctx context.Context, l *loop) {
	rows, err := m.o.Store.ListComputers(ctx, store.ComputerRunning)
	if err != nil {
		m.o.Log.Error("computers: list", "err", err)
		return
	}
	cutoff := m.o.Now().Add(-m.IdleTimeout())
	for _, row := range rows {
		// Every start records a use, so a running computer has one.
		used := row.UpdatedAt
		if row.LastUsedAt != nil {
			used = *row.LastUsedAt
		}
		if l.busy[row.ID] != nil || used.After(cutoff) {
			continue
		}
		if t, err := m.o.Store.OpenTakeover(ctx, row.ID); err == nil && t.Status == store.TakeoverActive {
			continue
		}
		m.o.Log.Info("computers: idle stop", "computer", row.ID, "owner", row.OwnerKind+"/"+row.OwnerID)
		m.begin(ctx, l, &request{op: opStop, id: row.ID, ctx: context.WithoutCancel(ctx), reply: make(chan error, 1)}, row)
	}
}

// start brings up a computer the loop marked starting, and marks it
// running, or stopped with the reason it failed.
func (m *Manager) start(ctx context.Context, row *store.ComputerRow) error {
	att, err := m.bringUp(ctx, row)
	if err != nil {
		row.Status, row.Error = store.ComputerStopped, err.Error()
		row.ContainerID, row.ProxyID, row.Network, row.Route = "", "", "", ""
		if uerr := m.o.Store.UpdateComputer(ctx, row, store.ComputerStarting); uerr != nil {
			m.o.Log.Error("computers: record failed start", "computer", row.ID, "err", uerr)
		}
		return fmt.Errorf("computer %s did not start: %w", row.ID, err)
	}
	row.Status, row.ContainerID, row.ProxyID, row.Network = store.ComputerRunning, att.Container, att.Proxy, att.Network
	if err := m.o.Store.UpdateComputer(ctx, row, store.ComputerStarting); err != nil {
		m.o.Runtime.Stop(ctx, att)
		return err
	}
	return m.Touch(ctx, row.ID)
}

// bringUp pins the image, picks the runtime, prepares the directories
// and starts the containers.
func (m *Manager) bringUp(ctx context.Context, row *store.ComputerRow) (container.ComputerAttachment, error) {
	prof, ok := m.o.Config.ComputerProfile(row.Profile)
	if !ok {
		return container.ComputerAttachment{}, fmt.Errorf("computer profile %q is not in computers.profiles", row.Profile)
	}
	d, err := m.dirs(Owner{Kind: row.OwnerKind, ID: row.OwnerID})
	if err != nil {
		return container.ComputerAttachment{}, err
	}
	browser, downloads, uploads := d.browser, d.downloads, d.uploads
	if row.OwnerKind == store.ComputerOwnerSession {
		// The session's computer directory, made private before what is
		// in it.
		if err := m.ensureDir(filepath.Dir(browser)); err != nil {
			return container.ComputerAttachment{}, err
		}
	}
	// A new browser holds none of the files staged for the last one.
	if err := os.RemoveAll(uploads); err != nil {
		return container.ComputerAttachment{}, err
	}
	for _, d := range []string{browser, downloads, uploads} {
		if err := m.ensureDir(d); err != nil {
			return container.ComputerAttachment{}, err
		}
	}
	// The image is pinned at the first start and kept until a reset, so
	// a computer never changes image under its profile.
	ref := row.Image
	if ref == "" {
		ref = m.o.Config.Computers.Image
	}
	pinned, err := m.o.Runtime.Pin(ctx, ref)
	if err != nil {
		return container.ComputerAttachment{}, err
	}
	if row.Image == "" {
		row.Image = pinned
	}
	rt, err := m.o.PickRuntime(ctx, prof.Runtime)
	if err != nil {
		return container.ComputerAttachment{}, err
	}
	row.Runtime = rt
	lim := m.o.Config.ComputerLimits(row.Profile)
	return m.o.Runtime.Start(ctx, container.ComputerSpec{
		ID: row.ID, Image: row.Image, Runtime: rt, Resolution: prof.ScreenResolution(), ShmBytes: prof.ShmBytes(),
		Limits: sandbox.Limits{MemoryBytes: lim.MemoryMB << 20, NanoCPUs: int64(lim.CPUs * 1e9), Pids: lim.Pids},
		Egress: slices.Clone(prof.Egress), Browser: browser, Downloads: downloads, Uploads: uploads, User: m.User(),
		Route: row.Route,
	})
}

// ensureDir creates a directory the computer owns: 0700, a directory and
// not a link, and owned by the computer's user when the daemon is root.
func (m *Manager) ensureDir(dir string) error {
	_, statErr := os.Lstat(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if errors.Is(statErr, os.ErrNotExist) && daemonUID() == 0 {
		// Created just now, before the computer starts: no container can
		// race it.
		_ = os.Lchown(dir, m.o.UID, m.o.GID) //nolint:gosec // see above
	}
	return nil
}

// daemonUID is the daemon's uid; tests stand in a root daemon with it.
var daemonUID = os.Getuid

// stop removes a computer's containers and marks it stopped; with wipe it
// also empties the browser profile and forgets the pinned image.
func (m *Manager) stop(ctx context.Context, row *store.ComputerRow, wipeProfile bool) error {
	from := row.Status
	if from != store.ComputerStopped {
		m.o.Runtime.Stop(ctx, container.ComputerAttachment{Container: row.ContainerID, Proxy: row.ProxyID, Network: row.Network})
	}
	row.Status, row.ContainerID, row.ProxyID, row.Network, row.Route = store.ComputerStopped, "", "", "", ""
	if wipeProfile {
		browser, _, err := m.Dirs(Owner{Kind: row.OwnerKind, ID: row.OwnerID})
		if err != nil {
			return err
		}
		if err := wipe(browser); err != nil {
			return err
		}
		// Its tabs reopen nowhere: the sites they were signed in to are gone.
		if err := m.o.Store.DeleteComputerTabs(ctx, row.ID); err != nil {
			return err
		}
		row.Image = ""
	}
	if err := m.o.Store.UpdateComputer(ctx, row, from); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

// wipe removes a browser profile directory; the next start creates it
// empty.
func wipe(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("wipe the browser profile: %w", err)
	}
	return nil
}

// Reconcile settles computers after a daemon start (ADR 0006): a start
// that was cut short is undone; a running computer whose owner still has
// it, under the same profile, and whose container still runs is
// re-attached; any other is stopped. Containers and networks no computer
// claims are removed.
func (m *Manager) Reconcile(ctx context.Context) error {
	rows, err := m.o.Store.ListComputers(ctx, store.ComputerStarting, store.ComputerRunning)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, row := range rows {
		if row.Status == store.ComputerRunning && m.keep(ctx, row) {
			keep[row.ID] = true
			continue
		}
		m.o.Log.Info("computers: stop after restart", "computer", row.ID, "status", row.Status)
		if err := m.stop(ctx, row, false); err != nil {
			m.o.Log.Error("computers: stop after restart", "computer", row.ID, "err", err)
		}
	}
	return m.o.Runtime.Sweep(ctx, keep)
}

// keep reports whether a running computer survives a restart.
func (m *Manager) keep(ctx context.Context, row *store.ComputerRow) bool {
	owner := Owner{Kind: row.OwnerKind, ID: row.OwnerID}
	profile, err := m.Profile(ctx, owner)
	if err != nil || profile != row.Profile {
		return false
	}
	if route, err := m.route(ctx, owner); err != nil || route != row.Route {
		return false
	}
	alive, err := m.o.Runtime.Alive(ctx, row.ContainerID)
	return err == nil && alive
}
