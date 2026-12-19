package update

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// HandoffTimeout is how long the watcher waits for the new daemon.
const HandoffTimeout = 60 * time.Second

// StopGrace is how long the watcher keeps waiting for an old daemon that
// did not stop within HandoffTimeout, so it can start it again.
const StopGrace = 5 * time.Minute

// WatchConfig configures Watch. The functions are the edges to the
// machine: the daemon lock, the service manager or the binary, and the
// daemon's API.
type WatchConfig struct {
	Exe      string // the binary the new release was swapped into
	From, To string
	Snapshot string // the database snapshot, "" when there is none
	DB       string // the SQLite database to restore it to
	RunDir   string // where the rollback marker goes
	// Locked reports whether a daemon holds the lock.
	Locked func() (bool, error)
	// Start starts the daemon on whatever binary Exe now is; Stop stops
	// a running one.
	Start func(ctx context.Context) error
	Stop  func(ctx context.Context) error
	// Health returns the version the running daemon reports.
	Health func(ctx context.Context) (string, error)
	// Rollback puts the previous binary back (default: Rollback(Exe)).
	Rollback func() error
	Timeout  time.Duration // default HandoffTimeout
	// StopGrace is how long, after a rollback because the old daemon
	// had not stopped, the watcher still waits for it to stop so it can
	// start it again; default StopGrace.
	StopGrace time.Duration
	Interval  time.Duration // between polls; default 250ms
	Now       func() time.Time
	After     func(time.Duration) <-chan time.Time
	Log       *slog.Logger
}

// ErrRolledBack is wrapped by Watch's error after a rollback.
var ErrRolledBack = errors.New("update rolled back")

// Watch runs the handoff from the old daemon to the new binary
// (ADR 0060): it waits for the old daemon to release the lock, starts
// the new one and waits for it to report the new version. When that
// does not happen within the timeout it rolls back: it stops the new
// daemon, restores the previous binary and the database snapshot,
// leaves the rollback marker and starts the old daemon again.
func Watch(ctx context.Context, cfg WatchConfig) error {
	if cfg.Timeout <= 0 {
		cfg.Timeout = HandoffTimeout
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 250 * time.Millisecond
	}
	if cfg.StopGrace <= 0 {
		cfg.StopGrace = StopGrace
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.After == nil {
		cfg.After = time.After
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Rollback == nil {
		cfg.Rollback = func() error { return Rollback(cfg.Exe) }
	}
	deadline := cfg.Now().Add(cfg.Timeout)
	// 1. The old daemon exits by itself once the watcher runs.
	for {
		held, err := cfg.Locked()
		if err == nil && !held {
			break
		}
		if cfg.Now().After(deadline) {
			// The old daemon still runs: put its binary back. Its
			// database was never touched. It is on its way out after the
			// handoff and exits 0, which no service manager restarts, so
			// once it lets go of the lock the watcher starts it again.
			if err != nil {
				return rollback(ctx, cfg, "cannot read the daemon lock: "+err.Error(), false)
			}
			return rollbackSlowStop(ctx, cfg)
		}
		if err := wait(ctx, cfg); err != nil {
			return err
		}
	}
	// 2. Start the new binary and wait for it to answer with its version.
	deadline = cfg.Now().Add(cfg.Timeout)
	cfg.Log.Info("starting the new daemon", "version", cfg.To)
	if err := cfg.Start(ctx); err != nil {
		return rollback(ctx, cfg, "the new daemon did not start: "+err.Error(), true)
	}
	reason := "the new daemon did not answer within " + cfg.Timeout.String()
	for {
		v, err := cfg.Health(ctx)
		if err == nil && SameVersion(v, cfg.To) {
			cfg.Log.Info("the new daemon is up", "version", v)
			return nil
		}
		if err == nil {
			reason = fmt.Sprintf("the new daemon reports version %s, not %s", v, cfg.To)
		}
		if cfg.Now().After(deadline) {
			if err != nil {
				reason += " (last error: " + err.Error() + ")"
			}
			return rollback(ctx, cfg, reason, true)
		}
		if err := wait(ctx, cfg); err != nil {
			return err
		}
	}
}

// rollbackSlowStop rolls back for an old daemon that did not stop in
// time, then waits up to StopGrace for it to stop and starts it again on
// the restored binary.
func rollbackSlowStop(ctx context.Context, cfg WatchConfig) error {
	err := rollback(ctx, cfg, "the old daemon did not stop", false)
	deadline := cfg.Now().Add(cfg.StopGrace)
	for {
		held, lerr := cfg.Locked()
		if lerr == nil && !held {
			break
		}
		if cfg.Now().After(deadline) {
			return errors.Join(err, fmt.Errorf("the old daemon still holds the lock after %s; it was not started again", cfg.Timeout+cfg.StopGrace))
		}
		if werr := wait(ctx, cfg); werr != nil {
			return errors.Join(err, werr)
		}
	}
	cfg.Log.Info("the old daemon stopped; starting it again", "version", cfg.From)
	if serr := cfg.Start(ctx); serr != nil {
		return errors.Join(err, fmt.Errorf("start the previous daemon: %w", serr))
	}
	return err
}

func wait(ctx context.Context, cfg WatchConfig) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-cfg.After(cfg.Interval):
		return nil
	}
}

// rollback restores the previous binary and, when started is set (the
// new daemon may have run its migrations), stops it, restores the
// snapshot and starts the old daemon again.
func rollback(ctx context.Context, cfg WatchConfig, reason string, started bool) error {
	cfg.Log.Warn("rolling back the update", "from", cfg.To, "to", cfg.From, "reason", reason)
	var errs []error
	if started {
		if err := cfg.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop the new daemon: %w", err))
		}
	}
	if err := cfg.Rollback(); err != nil {
		errs = append(errs, fmt.Errorf("restore the previous binary: %w", err))
	}
	if started && cfg.Snapshot != "" && cfg.DB != "" {
		if err := RestoreSnapshot(cfg.Snapshot, cfg.DB); err != nil {
			errs = append(errs, fmt.Errorf("restore the database snapshot: %w", err))
		}
	}
	rec := HandoffRecord{From: cfg.From, To: cfg.To, Snapshot: cfg.Snapshot, Error: reason, At: cfg.Now()}
	if err := WriteRollbackMarker(cfg.RunDir, rec); err != nil {
		errs = append(errs, fmt.Errorf("record the rollback: %w", err))
	}
	if started {
		if err := cfg.Start(ctx); err != nil {
			errs = append(errs, fmt.Errorf("start the previous daemon: %w", err))
		}
	}
	err := fmt.Errorf("%w from %s to %s: %s", ErrRolledBack, cfg.To, cfg.From, reason)
	return errors.Join(append([]error{err}, errs...)...)
}

// SameVersion reports whether a and b name the same version, with or
// without the leading v.
func SameVersion(a, b string) bool {
	return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
}
