//go:build !unix

package update

import (
	"context"
	"errors"
	"time"

	"icaro/internal/autostart"
	"icaro/internal/paths"
)

// Supervisor is the login service that may own the daemon.
type Supervisor interface {
	Status(ctx context.Context) (autostart.Status, error)
	Restart(ctx context.Context) error
}

// RestartDaemon reports false: no daemon runs on this platform (ADR 0039),
// so there is none to restart.
func RestartDaemon(context.Context, paths.Layout, string, []string, Supervisor) (bool, error) {
	return false, nil
}

// errNoDaemon: no daemon runs on this platform (ADR 0039).
var errNoDaemon = errors.New("no daemon runs on this platform")

// StartDaemon fails: no daemon runs on this platform.
func StartDaemon(context.Context, string, []string) error { return errNoDaemon }

// StopDaemon does nothing: no daemon runs on this platform.
func StopDaemon(context.Context, paths.Layout, time.Duration) error { return nil }

// SpawnWatcher fails: no daemon runs on this platform.
func SpawnWatcher(string, []string, string, bool) error { return errNoDaemon }
