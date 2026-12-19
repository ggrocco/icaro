//go:build unix

package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"icaro/internal/autostart"
	"icaro/internal/daemon"
	"icaro/internal/paths"
	"icaro/internal/platform"
)

// Supervisor is the login service that may own the daemon
// (*autostart.Manager; faked in tests).
type Supervisor interface {
	Status(ctx context.Context) (autostart.Status, error)
	Restart(ctx context.Context) error
}

// RestartDaemon restarts a running daemon on the new binary. When the
// login service (sv, may be nil) is installed and active, the service
// manager restarts it, so it stays supervised. Otherwise it stops the
// daemon gracefully (SIGTERM, then waits for the lock) and starts exe in
// the background. Sessions re-attach through the startup reconciliation
// pass (ADR 0006). It reports false when no daemon was running.
func RestartDaemon(ctx context.Context, l paths.Layout, exe string, globalArgs []string, sv Supervisor) (bool, error) {
	st, err := daemon.Probe(ctx, l)
	if err != nil {
		return false, err
	}
	if !st.Running {
		return false, nil
	}
	if sv != nil {
		if s, err := sv.Status(ctx); err == nil && s.Installed && s.Active {
			if err := sv.Restart(ctx); err != nil {
				return true, fmt.Errorf("restart the login service: %w", err)
			}
			return true, nil
		}
	}
	if st.PID <= 0 {
		return true, errors.New("daemon holds the lock but its pid is unknown; restart it manually")
	}
	if err := stopPID(ctx, l, st.PID, 30*time.Second, false); err != nil {
		return true, err
	}
	return true, StartDaemon(ctx, exe, globalArgs)
}

// StartDaemon starts exe's daemon in the background.
func StartDaemon(ctx context.Context, exe string, globalArgs []string) error {
	args := append(append([]string{}, globalArgs...), "serve", "--background")
	out, err := exec.CommandContext(ctx, exe, args...).CombinedOutput() //nolint:gosec // our own binary
	if err != nil {
		return fmt.Errorf("start daemon: %v: %s", err, out)
	}
	return nil
}

// StopDaemon stops the daemon holding l's lock, if any: SIGTERM, and
// SIGKILL when it has not released the lock after grace.
func StopDaemon(ctx context.Context, l paths.Layout, grace time.Duration) error {
	st, err := daemon.Probe(ctx, l)
	if err != nil || !st.Running {
		return err
	}
	if st.PID <= 0 {
		return errors.New("daemon holds the lock but its pid is unknown")
	}
	return stopPID(ctx, l, st.PID, grace, true)
}

func stopPID(ctx context.Context, l paths.Layout, pid int, grace time.Duration, kill bool) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop daemon (pid %d): %w", pid, err)
	}
	deadline := time.Now().Add(grace)
	for {
		held, err := platform.IsLocked(l.Lock())
		if err != nil {
			return err
		}
		if !held {
			return nil
		}
		if time.Now().After(deadline) {
			if !kill {
				return fmt.Errorf("daemon (pid %d) did not stop within %s", pid, grace)
			}
			_ = syscall.Kill(pid, syscall.SIGKILL)
			kill = false
			deadline = time.Now().Add(5 * time.Second)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// SpawnWatcher starts `prev args...` detached from the daemon, so it
// outlives it: in its own session, or, when systemd runs the daemon, as
// a transient unit of its own, outside the daemon's cgroup, which
// systemd kills when the daemon exits. Its output goes to logPath.
func SpawnWatcher(prev string, args []string, logPath string, systemd bool) error {
	if systemd {
		sargs := append([]string{"--user", "--collect", "--quiet", "--unit", fmt.Sprintf("icaro-update-watch-%d", os.Getpid()), "--", prev}, args...)
		if out, err := exec.Command(spawnSystemdRun, sargs...).CombinedOutput(); err != nil { //nolint:gosec // our own binary
			return fmt.Errorf("systemd-run: %v: %s", err, out)
		}
		return nil
	}
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) //nolint:gosec // our log dir
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	cmd := exec.Command(prev, args...) //nolint:gosec // our own binary
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// spawnSystemdRun is the systemd-run binary (replaced in tests).
var spawnSystemdRun = "systemd-run"
