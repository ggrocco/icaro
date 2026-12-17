package app

import (
	"context"
	"runtime"
	"time"

	"icaro/internal/api"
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

func init() {
	RegisterWirer(46, "update", func(_ context.Context, a *App) error {
		u := a.Cfg.Update
		m := update.NewMonitor(update.MonitorConfig{
			Source:     update.NewSource(u.BaseURL, update.Client(Version, time.Minute)),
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
		api.RegisterUpdate(a.API, updatesvc.New(m,
			updatesvc.Policy{Auto: u.Auto, Channel: u.Channel, Checks: u.Checks(), Window: u.Window}, install))
		a.AddCheck(UpdateCheck(a.Cfg.Update, m, time.Now))
		return nil
	})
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

// updateState is what the doctor check reads of the monitor.
type updateState interface {
	State(ctx context.Context) (update.State, error)
}

// UpdateCheck reports a newer release, and warns when checks are on but
// none has succeeded for a week.
func UpdateCheck(cfg config.UpdateConfig, m updateState, now func() time.Time) doctor.Check {
	return doctor.Check{Name: "updates", Run: func(ctx context.Context) doctor.Result {
		if !cfg.Checks() {
			return doctor.Result{Severity: doctor.Skipped, Detail: "update checks are off (update.check or update.auto: off)"}
		}
		st, err := m.State(ctx)
		if err != nil {
			return doctor.Result{Severity: doctor.Warning, Detail: "cannot read the update state: " + err.Error()}
		}
		if !st.LastSuccess.IsZero() && now().Sub(st.LastSuccess) > staleUpdateCheck {
			d := "no update check has succeeded since " + st.LastSuccess.Format(time.DateOnly)
			if st.LastError != "" {
				d += "; the last one failed: " + st.LastError
			}
			return doctor.Result{Severity: doctor.Warning, Detail: d + ". Check that the daemon can reach the release source (update.base_url)"}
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
