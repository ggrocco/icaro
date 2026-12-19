package desktop

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"
)

// UI is what the shell provides. Calls may come from any goroutine; the
// shell moves them to its UI thread.
type UI interface {
	SetMenu(items []Item, title string)
	Notify(n Notification)
	// OpenWindow shows the app's window on the web UI at url.
	OpenWindow(url string)
	// OpenBrowser opens a preview in the default browser.
	OpenBrowser(url string)
	Quit()
}

// LoginItem is the platform's launch-at-login registration.
type LoginItem interface {
	Enabled() (bool, error)
	SetEnabled(on bool) error
}

// Controller runs the app: it polls the daemon, renders the menu, posts
// notifications and carries out actions.
type Controller struct {
	Daemon *Daemon
	UI     UI
	// Login is nil where launch at login is not supported.
	Login     LoginItem
	PrefsPath string
	// ForceTrayOnly opens no window at launch whatever the settings say
	// (the --tray-only flag).
	ForceTrayOnly bool
	Interval      time.Duration // default 3s
	UsageInterval time.Duration // default 1m
	Now           func() time.Time

	setup sync.Once
	// st holds the controller's state. A goroutine owns it between
	// receiving it and sending it back; see with.
	st   chan *ctrlState
	poke chan struct{}
}

// ctrlState is what the poll loop and the actions share.
type ctrlState struct {
	prefs     StoredPrefs
	state     State
	watcher   Watcher
	usage     *Usage
	usageAt   time.Time
	lastMenu  []Item
	lastTitle string
}

// init fills in the defaults and makes the channels. Menu clicks can
// arrive before Run, so every entry point calls it.
func (c *Controller) init() {
	c.setup.Do(func() {
		if c.Interval <= 0 {
			c.Interval = 3 * time.Second
		}
		if c.UsageInterval <= 0 {
			c.UsageInterval = time.Minute
		}
		if c.Now == nil {
			c.Now = time.Now
		}
		c.st = make(chan *ctrlState, 1)
		c.st <- &ctrlState{watcher: Watcher{Misses: 2}}
		c.poke = make(chan struct{}, 1)
	})
}

// with runs f as the state's only owner.
func (c *Controller) with(f func(s *ctrlState)) {
	c.init()
	s := <-c.st
	defer func() { c.st <- s }()
	f(s)
}

// Run attaches to (or starts) the daemon, opens the window unless in
// tray-only mode, and polls until ctx ends. It returns ctx's error.
func (c *Controller) Run(ctx context.Context) error {
	c.init()
	prefs, err := LoadPrefs(c.PrefsPath)
	if err != nil {
		c.UI.Notify(Notification{ID: "prefs", Title: "Could not read the app settings", Body: err.Error()})
	}
	c.with(func(s *ctrlState) { s.prefs = prefs })
	c.render()

	started := c.Daemon.Ensure(ctx)
	if started != nil {
		// Say why; the outage notice would only repeat the failed health
		// check, so it is not posted on top of this one.
		c.fail("Could not start the Ícaro daemon", started)
		c.with(func(s *ctrlState) { s.watcher.down = true })
	}
	c.refresh(ctx)
	if started == nil && !c.TrayOnly() {
		if err := c.Do(ctx, Action{Kind: ActOpenUI}); err != nil {
			c.fail("Could not open Ícaro", err)
		}
	}
	t := time.NewTicker(c.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		case <-c.poke:
		}
		c.refresh(ctx)
	}
}

// TrayOnly reports whether launches open no window.
func (c *Controller) TrayOnly() (on bool) {
	c.with(func(s *ctrlState) { on = c.ForceTrayOnly || s.prefs.TrayOnly })
	return on
}

// State returns the last poll.
func (c *Controller) State() (st State) {
	c.with(func(s *ctrlState) { st = s.state })
	return st
}

func (c *Controller) refresh(ctx context.Context) {
	st := Fetch(ctx, c.Daemon)
	now := c.Now()
	var fetchUsage bool
	c.with(func(s *ctrlState) {
		fetchUsage = st.Reachable && (s.usage == nil || now.Sub(s.usageAt) >= c.UsageInterval)
	})
	var u *Usage
	if fetchUsage {
		u = FetchUsage(ctx, c.Daemon, now)
	}
	var notes []Notification
	c.with(func(s *ctrlState) {
		switch {
		case fetchUsage:
			s.usage, s.usageAt = u, now
		case !st.Reachable:
			// Refetch as soon as the daemon is back.
			s.usage = nil
		}
		if st.Reachable {
			st.Usage = s.usage
		}
		s.state = st
		notes = s.watcher.Observe(st)
	})
	for _, n := range notes {
		c.UI.Notify(n)
	}
	c.render()
}

// render pushes the menu to the shell when it changed, so an open menu
// is not rebuilt under the pointer every poll.
func (c *Controller) render() {
	p := Prefs{TrayOnly: c.TrayOnly()}
	if c.Login != nil {
		if on, err := c.Login.Enabled(); err == nil {
			p.LoginItem = &on
		}
	}
	var items []Item
	var title string
	var changed bool
	c.with(func(s *ctrlState) {
		items, title = Menu(s.state, p), Title(s.state)
		changed = title != s.lastTitle || !reflect.DeepEqual(items, s.lastMenu)
		s.lastMenu, s.lastTitle = items, title
	})
	if changed {
		c.UI.SetMenu(items, title)
	}
}

// Act runs an action in the background, as menu clicks do, and reports a
// failure as a notification.
func (c *Controller) Act(ctx context.Context, a Action) {
	go func() {
		if err := c.Do(ctx, a); err != nil {
			c.fail(failTitle(a.Kind), err)
		}
	}()
}

func failTitle(k ActionKind) string {
	switch k {
	case ActOpenUI:
		return "Could not open Ícaro"
	case ActOpenURL:
		return "Could not open the preview"
	case ActCancelRun:
		return "Could not cancel the run"
	case ActRunWorkflow:
		return "Could not start the workflow"
	case ActStartDaemon:
		return "Could not start the Ícaro daemon"
	case ActLoginItem:
		return "Could not change launch at login"
	case ActTrayOnly:
		return "Could not save the setting"
	case ActInstall:
		return "Could not install the update"
	}
	return "Ícaro: " + string(k) + " failed"
}

func (c *Controller) fail(title string, err error) {
	c.UI.Notify(Notification{ID: "error", Title: title, Body: clip(err.Error(), 200)})
}

// Do carries out an action.
func (c *Controller) Do(ctx context.Context, a Action) error {
	defer c.refreshSoon()
	switch a.Kind {
	case ActOpenUI:
		u, err := c.uiURL(ctx, a.Arg)
		if err != nil {
			return err
		}
		c.UI.OpenWindow(u)
	case ActOpenURL:
		u, err := url.Parse(a.Arg)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("not a web URL: %q", a.Arg)
		}
		c.UI.OpenBrowser(a.Arg)
	case ActCancelRun:
		_, err := c.Daemon.Client.CancelRun(ctx, a.Arg)
		return err
	case ActRunWorkflow:
		r, err := c.Daemon.Client.Run(ctx, a.Arg, nil)
		if err != nil {
			return err
		}
		c.UI.Notify(Notification{ID: "run-started-" + r.ID, Title: "Started " + a.Arg, Body: "Run " + r.ID,
			Action: Action{Kind: ActOpenUI, Arg: "runs/" + url.PathEscape(r.ID)}})
	case ActStartDaemon:
		return c.Daemon.Ensure(ctx)
	case ActLoginItem:
		if c.Login == nil {
			return errors.New("launch at login is not supported here")
		}
		on, err := c.Login.Enabled()
		if err != nil {
			return err
		}
		if err := c.Login.SetEnabled(!on); err != nil {
			return err
		}
		c.render()
	case ActTrayOnly:
		var p StoredPrefs
		c.with(func(s *ctrlState) { p = s.prefs })
		p.TrayOnly = !p.TrayOnly
		if err := SavePrefs(c.PrefsPath, p); err != nil {
			return err
		}
		c.with(func(s *ctrlState) { s.prefs = p })
		c.render()
	case ActInstall:
		// The daemon stops for the new binary; the tray shows it as
		// unreachable for a moment, then the new version.
		st, err := c.Daemon.Client.InstallUpdate(ctx)
		if err != nil {
			return err
		}
		v := st.Pending
		if v == "" {
			v = st.Latest
		}
		c.UI.Notify(Notification{ID: "update-installing", Title: "Installing Ícaro " + v, Body: "The daemon restarts on the new version."})
	case ActQuit:
		// The daemon keeps running: it owns the runs, not the app.
		c.UI.Quit()
	default:
		return fmt.Errorf("unknown action %q", a.Kind)
	}
	return nil
}

func (c *Controller) refreshSoon() {
	c.init()
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

// uiURL is a signed-in URL of the web UI at route. A local daemon mints a
// one-time sign-in link over its socket, as `icaro ui` does; a TCP daemon
// cannot, so its UI asks for a token.
func (c *Controller) uiURL(ctx context.Context, route string) (string, error) {
	frag := ""
	if route != "" {
		frag = "#/" + route
	}
	if c.Daemon.Remote {
		return strings.TrimRight(c.Daemon.Client.BaseURL, "/") + "/ui/" + frag, nil
	}
	out, err := c.Daemon.Client.UILink(ctx)
	if err != nil {
		return "", err
	}
	return out.URL + frag, nil
}
