package localcmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/app"
	"icaro/internal/cli"
	"icaro/internal/config"
	"icaro/internal/daemon"
	"icaro/internal/update"
)

// handoff is the hidden `icaro update --watch-handoff` flags: the
// daemon starts the watcher with them from the previous binary
// (ADR 0060).
type handoff struct {
	watch    bool
	from, to string
	exe      string
	snapshot string
	service  bool
}

// serviceControl is the login service as the watcher drives it
// (*autostart.Manager).
type serviceControl interface {
	Restart(ctx context.Context) error
	Stop(ctx context.Context) error
}

// watchConfig is the watcher's view of this machine. With sv set the
// login service starts and stops the daemon; otherwise exe is started
// in the background and stopped with a signal.
func watchConfig(opts *cli.Options, cfg *config.Config, h handoff, sv serviceControl, log *slog.Logger) update.WatchConfig {
	l := cfg.Layout()
	wc := update.WatchConfig{
		Exe: h.exe, From: h.from, To: h.to, Snapshot: h.snapshot, RunDir: l.RunDir(), Log: log,
		Locked: func() (bool, error) { return host.locked(l.Lock()) },
		Health: func(ctx context.Context) (string, error) {
			c := apiclient.NewWithHTTP(daemon.SocketBaseURL, "", daemon.HTTPClient(l, 5*time.Second))
			st, err := c.UpdateStatus(ctx)
			if err != nil {
				return "", err
			}
			return st.Current, nil
		},
		Start: func(ctx context.Context) error {
			if sv != nil {
				return sv.Restart(ctx)
			}
			return host.startDaemon(ctx, h.exe, opts.DaemonArgs())
		},
		Stop: func(ctx context.Context) error {
			if sv != nil {
				return sv.Stop(ctx)
			}
			return host.stopDaemon(ctx, l, 15*time.Second)
		},
	}
	if cfg.Database.Driver == "sqlite" {
		wc.DB = cfg.SQLitePath()
	}
	return wc
}

// runWatch is `icaro update --watch-handoff`: the daemon has exited and
// the new binary is in place; start it, or roll back.
func runWatch(ctx context.Context, opts *cli.Options, cfg *config.Config, h handoff, out io.Writer) error {
	if h.from == "" || h.to == "" || h.exe == "" {
		return fmt.Errorf("--watch-handoff needs --from, --to and --exe")
	}
	var sv serviceControl
	if h.service {
		m, err := serviceManager(opts, cfg, h.exe)
		if err != nil {
			return err
		}
		sv = m
	}
	log := slog.New(slog.NewTextHandler(out, nil)).With("component", "update-watch")
	return host.watch(ctx, watchConfig(opts, cfg, h, sv, log))
}

// handOffManually restarts a running daemon on the binary `icaro update
// --yes` just installed, through the watcher: it stops the daemon,
// snapshots a SQLite database, starts the new binary and rolls back
// when it does not come up. It reports false when no daemon ran.
func handOffManually(ctx context.Context, opts *cli.Options, cfg *config.Config, exe, from, to string, out io.Writer) (bool, error) {
	l := cfg.Layout()
	st, err := daemon.Probe(ctx, l)
	if err != nil || !st.Running {
		return false, err
	}
	var sv serviceControl
	if m, err := serviceManager(opts, cfg, exe); err == nil {
		if s, err := m.Status(ctx); err == nil && s.Installed && s.Active {
			sv = m
		}
	}
	if sv != nil {
		err = sv.Stop(ctx)
	} else {
		err = host.stopDaemon(ctx, l, 30*time.Second)
	}
	if err != nil {
		return true, fmt.Errorf("stop the daemon: %w", err)
	}
	h := handoff{from: from, to: to, exe: exe}
	if h.snapshot, err = snapshotStopped(ctx, cfg, from); err != nil {
		return true, fmt.Errorf("snapshot the database: %w", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return true, host.watch(ctx, watchConfig(opts, cfg, h, sv, log))
}

// snapshotStopped copies a SQLite database while no daemon holds it.
func snapshotStopped(ctx context.Context, cfg *config.Config, from string) (string, error) {
	if cfg.Database.Driver != "sqlite" {
		return "", nil
	}
	st, err := app.OpenStore(ctx, cfg)
	if err != nil {
		return "", err
	}
	defer func() { _ = st.Close() }()
	return update.Snapshot(ctx, st.VacuumInto, cfg.Layout().Backups(), from, update.SnapshotKeep)
}
