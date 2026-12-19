package app

import (
	"context"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"icaro/internal/api"
	"icaro/internal/autostart"
	"icaro/internal/config"
	"icaro/internal/doctor"
	"icaro/internal/service/updatesvc"
	"icaro/internal/store"
	"icaro/internal/update"
)

// Version is the running binary's version, set by `icaro serve` before
// the daemon starts (the CLI owns the build-time version).
var Version = "dev"

// updateFirstCheck is how long after start the first release check runs.
var updateFirstCheck = 2 * time.Minute

// staleUpdateCheck is how old the last successful check may be before
// doctor warns.
const staleUpdateCheck = 7 * 24 * time.Hour

// DaemonArgs are the global flags the daemon was started with (--config,
// --home), set by `icaro serve`; the handoff watcher gets them.
var DaemonArgs []string

// Detached reports whether `icaro serve --background`, the CLI's
// auto-start or the desktop app started this daemon (daemon.DetachedEnv):
// a daemon the handoff watcher can replace with one started the same
// way. Set by the serve command before Serve.
var Detached bool

// updatePoll is how often a staged install looks for a quiet moment.
var updatePoll = 15 * time.Second

// youngStep is how long a step counts as just started: an automatic
// update does not cut a step in its first seconds (ADR 0060).
const youngStep = 30 * time.Second

func init() {
	RegisterWirer(46, "update", func(_ context.Context, a *App) error {
		u := a.Cfg.Update
		hc := update.Client(Version, time.Minute)
		src := update.NewSource(u.BaseURL, hc)
		m := update.NewMonitor(update.MonitorConfig{
			Source:     src,
			Current:    Version,
			Store:      updateStore{a.Store},
			Log:        a.Log.With("component", "update"),
			Check:      u.Checks(),
			Channel:    u.Channel,
			Interval:   u.CheckInterval,
			FirstDelay: updateFirstCheck,
		})
		a.Add(m)
		exe, err := update.Executable()
		install := update.Install{Mode: update.ModeUnsupported, Reason: "cannot find the running binary"}
		if err == nil {
			install = update.DetectInstall(exe, runtime.GOOS, update.OSProbe)
		}
		in := update.NewInstaller(installerConfig(a, m, src, hc, exe, install))
		a.Add(in)
		api.RegisterUpdate(a.API, updatesvc.New(m,
			updatesvc.Policy{Auto: u.Auto, Channel: u.Channel, Checks: u.Checks(), Window: u.Window}, install).WithInstaller(in))
		a.AddCheck(UpdateCheck(a.Cfg.Update, m, time.Now))
		return nil
	})
}

// installerConfig wires the installer to this daemon: its store, its
// in-flight work, the binary and the watcher.
func installerConfig(a *App, m *update.Monitor, src update.Source, hc *http.Client, exe string, install update.Install) update.InstallerConfig {
	u := a.Cfg.Update
	key := u.PublicKey
	if key == "" {
		key = update.DefaultPublicKey
	}
	// A missing or bad key leaves PublicKey nil: staging then refuses,
	// and the install records why.
	pub, _ := update.ParsePublicKey(key)
	up := &update.Updater{Exe: exe, Current: Version, Source: src, PublicKey: pub, HTTP: hc}
	var window func(time.Time) bool
	if start, end, err := config.ParseWindow(u.Window); u.Window != "" && err == nil {
		window = update.Window(start, end)
	}
	viewers, terminals := func() int { return 0 }, func() int { return 0 }
	if a.Desktops != nil {
		viewers = a.Desktops.Viewers
	}
	if a.SessionSvc != nil {
		terminals = a.SessionSvc.Terminals
	}
	service := serviceManaged(runtime.GOOS, os.Getenv, procCgroup)
	return update.InstallerConfig{
		Monitor: m,
		Auto:    u.Auto,
		Install: install,
		// A daemon in a terminal, a container or another supervisor's
		// unit would end with its process: only one the login service
		// or a detached start brings back hands off on its own.
		AutoHandoff: service || Detached,
		Stager:      up,
		Release:     src.At,
		Quiet:       updateQuiet(a.Store, viewers, terminals, time.Now),
		InWindow:    window,
		MaxDefer:    u.MaxDefer,
		Poll:        updatePoll,
		Handoffs:    updateStore{a.Store},
		RunDir:      a.Layout.RunDir(),
		Handoff: func(ctx context.Context, from, to string, check func(context.Context) error) error {
			keepUIOpen(a)
			return update.Handoff(ctx, update.HandoffConfig{
				Store: updateStore{a.Store},
				Snapshot: func(ctx context.Context, from string) (string, error) {
					if a.Store.Dialect() != store.SQLite {
						return "", nil // the operator owns Postgres backups
					}
					return update.Snapshot(ctx, a.Store.VacuumInto, a.Layout.Backups(), from, update.SnapshotKeep)
				},
				Check:    check,
				Swap:     up.Swap,
				Rollback: func() error { return update.Rollback(exe) },
				Spawn: func(rec update.HandoffRecord) error {
					args := watcherArgs(a.Cfg.Home, DaemonArgs, exe, rec, service)
					return update.SpawnWatcher(update.PrevPath(exe), args, filepath.Join(a.Layout.Logs(), "update-watch.log"),
						service && runtime.GOOS == "linux")
				},
				Now: time.Now,
			}, from, to)
		},
		Log: a.Log.With("component", "update"),
	}
}

// keepUIOpen asks the next daemon to open the UI listener if it is open
// now, so a browser that asked for the install reconnects to it. Without
// it, the page needs `icaro ui` again.
func keepUIOpen(a *App) {
	if a.ui == nil {
		return
	}
	if err := a.ui.KeepOpen(); err != nil {
		a.Log.Warn("the UI listener will not reopen after the update", "err", err)
	}
}

// serviceManaged reports whether the login service runs this daemon.
// launchd sets XPC_SERVICE_NAME to the job's label. systemd sets
// INVOCATION_ID for its units, but every process a unit starts inherits
// it, a CI runner's jobs and a shell another service started among them;
// so the daemon must also run in icaro's own unit's cgroup.
func serviceManaged(goos string, getenv func(string) string, cgroup func() (string, error)) bool {
	switch goos {
	case "linux":
		if getenv("INVOCATION_ID") == "" {
			return false
		}
		cg, err := cgroup()
		return err == nil && inUnit(cg, autostart.SystemdUnit)
	case "darwin":
		return getenv("XPC_SERVICE_NAME") == autostart.Label
	}
	return false
}

// inUnit reports whether /proc/self/cgroup (v1 or v2) places the process
// in systemd unit unit: the cgroup path ends with it.
func inUnit(cgroup, unit string) bool {
	for _, line := range strings.Split(cgroup, "\n") {
		f := strings.SplitN(line, ":", 3)
		if len(f) != 3 || (f[0] != "0" && f[1] != "name=systemd") {
			continue
		}
		if path.Base(f[2]) == unit {
			return true
		}
	}
	return false
}

// procCgroup reads this process's cgroup membership.
func procCgroup() (string, error) {
	b, err := os.ReadFile("/proc/self/cgroup")
	return string(b), err
}

// watcherArgs is the command line of `icaro update --watch-handoff`.
// The state root is always passed: a transient systemd unit does not
// inherit the daemon's environment.
func watcherArgs(home string, global []string, exe string, rec update.HandoffRecord, service bool) []string {
	args := append([]string{}, global...)
	if !slices.Contains(global, "--home") {
		args = append(args, "--home", home)
	}
	args = append(args, "update", "--watch-handoff", "--from", rec.From, "--to", rec.To, "--exe", exe)
	if rec.Snapshot != "" {
		args = append(args, "--snapshot", rec.Snapshot)
	}
	if service {
		args = append(args, "--service")
	}
	return args
}

// busyStore counts the work an update waits for (*store.Store).
type busyStore interface {
	UpdateBusy(ctx context.Context, youngSince time.Time) (store.UpdateBusy, error)
}

// updateQuiet is the quiet-moment predicate (ADR 0060): it names the
// work a restart would cut. Parked runs and detached containers re-attach,
// so they do not count.
func updateQuiet(st busyStore, viewers, terminals func() int, now func() time.Time) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		b, err := st.UpdateBusy(ctx, now().Add(-youngStep))
		if err != nil {
			return nil, err
		}
		var busy []string
		for _, c := range []struct {
			n         int
			one, many string
		}{
			{b.ChatTurns, "assistant turn", "assistant turns"},
			{b.BotTurns, "bot turn", "bot turns"},
			{b.AgentSteps, "agent step", "agent steps"},
			{b.YoungSteps, "step that just started", "steps that just started"},
			{viewers(), "desktop viewer", "desktop viewers"},
			{terminals(), "attached terminal", "attached terminals"},
		} {
			switch {
			case c.n == 1:
				busy = append(busy, "1 "+c.one)
			case c.n > 1:
				busy = append(busy, strconv.Itoa(c.n)+" "+c.many)
			}
		}
		return busy, nil
	}
}

// updateStore keeps the monitor's state in the update_state row.
type updateStore struct{ st *store.Store }

func (s updateStore) LoadState(ctx context.Context) (string, error) {
	r, err := s.st.GetUpdateState(ctx)
	if err != nil {
		return "", err
	}
	return r.State, nil
}

func (s updateStore) SaveState(ctx context.Context, state string) error {
	return s.st.PutUpdateState(ctx, state)
}

func (s updateStore) LoadHandoff(ctx context.Context) (string, string, error) {
	r, err := s.st.GetUpdateState(ctx)
	if err != nil {
		return "", "", err
	}
	return r.Handoff, r.Pending, nil
}

func (s updateStore) MoveHandoff(ctx context.Context, from, to, record string) error {
	return s.st.MoveUpdateHandoff(ctx, from, to, record)
}

// updateState is what the doctor check reads of the monitor.
type updateState interface {
	State(ctx context.Context) (update.State, error)
}

// UpdateCheck reports a newer release. It warns when the last automatic
// install was rolled back, when a staged release has waited longer than
// update.max_defer for a quiet moment, and when checks are on but none
// has succeeded for a week.
func UpdateCheck(cfg config.UpdateConfig, m updateState, now func() time.Time) doctor.Check {
	return doctor.Check{Name: "updates", Run: func(ctx context.Context) doctor.Result {
		st, err := m.State(ctx)
		if err != nil {
			return doctor.Result{Severity: doctor.Warning, Detail: "cannot read the update state: " + err.Error()}
		}
		if li := st.LastInstall; li.Outcome == update.OutcomeRolledBack && st.Current != li.Version {
			d := "the install of " + li.Version + " was rolled back to " + st.Current
			if li.Error != "" {
				d += ": " + li.Error
			}
			return doctor.Result{Severity: doctor.Warning, Detail: d + ". It will not be offered again; the watcher's log is logs/update-watch.log under the state root"}
		}
		if st.Pending != "" && cfg.MaxDefer > 0 && !st.PendingSince.IsZero() && now().Sub(st.PendingSince) > cfg.MaxDefer {
			d := "icaro " + st.Pending + " has been staged since " + st.PendingSince.Format(time.DateTime)
			if st.Waiting != "" {
				d += ", waiting for " + st.Waiting
			}
			return doctor.Result{Severity: doctor.Warning, Detail: d + ". Install it with icaro update --yes"}
		}
		if !cfg.Checks() {
			return doctor.Result{Severity: doctor.Skipped, Detail: "update checks are off (update.check or update.auto: off)"}
		}
		if !st.LastSuccess.IsZero() && now().Sub(st.LastSuccess) > staleUpdateCheck {
			d := "no update check has succeeded since " + st.LastSuccess.Format(time.DateOnly)
			if st.LastError != "" {
				d += "; the last one failed: " + st.LastError
			}
			return doctor.Result{Severity: doctor.Warning, Detail: d + ". Check that the daemon can reach the release source (update.base_url)"}
		}
		if st.Pending != "" {
			return doctor.Result{Severity: doctor.OK, Detail: "icaro " + st.Pending + " is staged, waiting for " + st.Waiting}
		}
		if st.Available {
			return doctor.Result{Severity: doctor.OK, Detail: "icaro " + st.Latest + " is available (running " + st.Current + "); run icaro update --yes"}
		}
		if st.LastSuccess.IsZero() {
			return doctor.Result{Severity: doctor.OK, Detail: "no update check has run yet"}
		}
		return doctor.Result{Severity: doctor.OK, Detail: "icaro " + st.Current + " is up to date"}
	}}
}
