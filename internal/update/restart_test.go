//go:build unix

package update

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"icaro/internal/autostart"
	"icaro/internal/daemon"
	"icaro/internal/paths"
	"icaro/internal/platform"
)

func TestRestartDaemonWithoutDaemon(t *testing.T) {
	l := paths.New(filepath.Join(t.TempDir(), "root"))
	restarted, err := RestartDaemon(context.Background(), l, "/nonexistent", nil, nil)
	if err != nil || restarted {
		t.Fatalf("restarted=%v err=%v", restarted, err)
	}
}

// TestHelperDaemon is not a test: it is the fake daemon process that
// holds the lock until it is terminated.
func TestHelperDaemon(t *testing.T) {
	root := os.Getenv("ICARO_TEST_HELPER_ROOT")
	if root == "" {
		t.Skip("helper process only")
	}
	inst, err := daemon.Acquire(paths.New(root))
	if err != nil {
		os.Exit(2)
	}
	defer func() { _ = inst.Close() }()
	if os.Getenv("ICARO_TEST_HELPER_IGNORE_TERM") != "" {
		signal.Ignore(syscall.SIGTERM)
	}
	_, _ = os.Stdout.WriteString("ready\n")
	time.Sleep(time.Minute)
	os.Exit(1)
}

// TestHelperSession is not a test: it is the watcher SpawnWatcher
// starts, writing its pid and process group.
func TestHelperSession(t *testing.T) {
	out := os.Getenv("ICARO_TEST_HELPER_SESSION")
	if out == "" {
		t.Skip("helper process only")
	}
	_ = os.WriteFile(out, []byte(strconv.Itoa(os.Getpid())+" "+strconv.Itoa(syscall.Getpgrp())), 0o600)
	os.Exit(0)
}

// startDaemon runs a helper that holds l's lock and waits for SIGTERM.
func startDaemon(t *testing.T, l paths.Layout, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperDaemon$") //nolint:gosec // the test binary itself
	cmd.Env = append(append(os.Environ(), "ICARO_TEST_HELPER_ROOT="+l.Root), env...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "ready\n" {
		t.Fatalf("helper did not start: %q", line)
	}
	return cmd
}

func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "icaro")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { //nolint:gosec // fixture binary must be executable
		t.Fatal(err)
	}
	return p
}

func TestRestartDaemonStopsAndStarts(t *testing.T) {
	ctx := context.Background()
	l := paths.New(filepath.Join(t.TempDir(), "r"))
	cmd := startDaemon(t, l)
	argsFile := filepath.Join(t.TempDir(), "args")
	exe := script(t, `echo "$@" > `+argsFile)

	restarted, err := RestartDaemon(ctx, l, exe, []string{"--home", l.Root}, nil)
	if err != nil || !restarted {
		t.Fatalf("restarted=%v err=%v", restarted, err)
	}
	if err := cmd.Wait(); err == nil || !strings.Contains(err.Error(), "terminated") {
		t.Fatalf("the old daemon must be stopped by SIGTERM: %v", err)
	}
	got, _ := os.ReadFile(argsFile)
	if strings.TrimSpace(string(got)) != "--home "+l.Root+" serve --background" {
		t.Fatalf("new daemon args: %q", got)
	}
}

func TestRestartDaemonStartFailure(t *testing.T) {
	l := paths.New(filepath.Join(t.TempDir(), "r"))
	startDaemon(t, l)
	restarted, err := RestartDaemon(context.Background(), l, script(t, "echo cannot start; exit 1"), nil, nil)
	if !restarted || err == nil || !strings.Contains(err.Error(), "cannot start") {
		t.Fatalf("restarted=%v err=%v", restarted, err)
	}
}

// holdLock takes l's lock in this process, with pid written to the PID
// file (0 leaves it absent).
func holdLock(t *testing.T, l paths.Layout, pid int) {
	t.Helper()
	if err := l.Ensure(); err != nil {
		t.Fatal(err)
	}
	lock, err := platform.TryLock(l.Lock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	if pid != 0 {
		if err := os.WriteFile(l.PID(), []byte(strconv.Itoa(pid)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestartDaemonRefusals(t *testing.T) {
	ctx := context.Background()

	t.Run("unknown pid", func(t *testing.T) {
		l := paths.New(filepath.Join(t.TempDir(), "r"))
		holdLock(t, l, 0)
		if restarted, err := RestartDaemon(ctx, l, "/nonexistent", nil, nil); !restarted || err == nil || !strings.Contains(err.Error(), "pid is unknown") {
			t.Fatalf("restarted=%v err=%v", restarted, err)
		}
	})

	t.Run("signal fails", func(t *testing.T) {
		l := paths.New(filepath.Join(t.TempDir(), "r"))
		// A pid no process can have.
		holdLock(t, l, 1<<22+1)
		if _, err := RestartDaemon(ctx, l, "/nonexistent", nil, nil); err == nil || !strings.Contains(err.Error(), "stop daemon") {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("cancelled while waiting", func(t *testing.T) {
		l := paths.New(filepath.Join(t.TempDir(), "r"))
		// The signalled process exits but the lock stays held (by us), so
		// the wait only ends with the context.
		sleeper := exec.Command("sleep", "30")
		if err := sleeper.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }()
		holdLock(t, l, sleeper.Process.Pid)
		cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		if _, err := RestartDaemon(cctx, l, "/nonexistent", nil, nil); err != context.DeadlineExceeded {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("probe fails", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "r")
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		l := paths.New(root)
		if err := os.WriteFile(filepath.Dir(l.Lock()), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := RestartDaemon(ctx, l, "/nonexistent", nil, nil); err == nil {
			t.Fatal("an unprobeable run dir must fail")
		}
	})
}

// fakeSupervisor stands in for the login service.
type fakeSupervisor struct {
	status     autostart.Status
	statusErr  error
	restartErr error
	restarts   int
}

func (f *fakeSupervisor) Status(context.Context) (autostart.Status, error) {
	return f.status, f.statusErr
}

func (f *fakeSupervisor) Restart(context.Context) error {
	f.restarts++
	return f.restartErr
}

// TestRestartDaemonThroughLoginService is the regression test for update
// leaving a service-managed daemon unsupervised: SIGTERM makes it exit 0,
// which the units do not restart, and the replacement ran outside them.
func TestRestartDaemonThroughLoginService(t *testing.T) {
	ctx := context.Background()
	l := paths.New(filepath.Join(t.TempDir(), "r"))
	cmd := startDaemon(t, l)
	sv := &fakeSupervisor{status: autostart.Status{Installed: true, Active: true}}
	restarted, err := RestartDaemon(ctx, l, "/nonexistent", nil, sv)
	if err != nil || !restarted || sv.restarts != 1 {
		t.Fatalf("restarted=%v err=%v restarts=%d", restarted, err, sv.restarts)
	}
	// The service manager does the stopping; RestartDaemon signals nothing.
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("the daemon was signalled directly: %v", err)
	}

	sv.restartErr = errors.New("unit failed")
	if _, err := RestartDaemon(ctx, l, "/nonexistent", nil, sv); err == nil || !strings.Contains(err.Error(), "unit failed") {
		t.Fatalf("err=%v", err)
	}
}

func TestRestartDaemonInactiveServiceFallsBack(t *testing.T) {
	for name, sv := range map[string]*fakeSupervisor{
		"installed, inactive": {status: autostart.Status{Installed: true}},
		"status fails":        {statusErr: errors.New("no systemctl")},
	} {
		t.Run(name, func(t *testing.T) {
			l := paths.New(filepath.Join(t.TempDir(), "r"))
			cmd := startDaemon(t, l)
			restarted, err := RestartDaemon(context.Background(), l, script(t, "exit 0"), nil, sv)
			if err != nil || !restarted || sv.restarts != 0 {
				t.Fatalf("restarted=%v err=%v restarts=%d", restarted, err, sv.restarts)
			}
			if err := cmd.Wait(); err == nil || !strings.Contains(err.Error(), "terminated") {
				t.Fatalf("the daemon must be stopped by SIGTERM: %v", err)
			}
		})
	}
}

func TestStopDaemon(t *testing.T) {
	ctx := context.Background()
	// No daemon: nothing to stop.
	if err := StopDaemon(ctx, paths.New(filepath.Join(t.TempDir(), "r")), time.Second); err != nil {
		t.Fatal(err)
	}
	// A daemon that stops on SIGTERM.
	l := paths.New(filepath.Join(t.TempDir(), "r"))
	cmd := startDaemon(t, l)
	if err := StopDaemon(ctx, l, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || !strings.Contains(err.Error(), "terminated") {
		t.Fatalf("SIGTERM: %v", err)
	}
	// One that ignores it is killed after the grace period.
	l = paths.New(filepath.Join(t.TempDir(), "r"))
	cmd = startDaemon(t, l, "ICARO_TEST_HELPER_IGNORE_TERM=1")
	if err := StopDaemon(ctx, l, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Fatalf("SIGKILL: %v", err)
	}
	// The lock held with no known pid.
	l = paths.New(filepath.Join(t.TempDir(), "r"))
	holdLock(t, l, 0)
	if err := StopDaemon(ctx, l, time.Second); err == nil || !strings.Contains(err.Error(), "pid is unknown") {
		t.Fatal(err)
	}
	// A cancelled wait.
	l = paths.New(filepath.Join(t.TempDir(), "r"))
	startDaemon(t, l, "ICARO_TEST_HELPER_IGNORE_TERM=1")
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := StopDaemon(cctx, l, time.Minute); err == nil {
		t.Fatal("cancelled")
	}
}

func TestStartDaemon(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	if err := StartDaemon(context.Background(), script(t, `echo "$@" > `+argsFile), []string{"--home", "/h"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(argsFile); strings.TrimSpace(string(got)) != "--home /h serve --background" {
		t.Fatalf("args %q", got)
	}
	if err := StartDaemon(context.Background(), script(t, "echo no; exit 1"), nil); err == nil || !strings.Contains(err.Error(), "no") {
		t.Fatal(err)
	}
}

func TestSpawnWatcher(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	log := filepath.Join(dir, "watch.log")
	// Detached: in its own session (its own process group), output to
	// the log.
	t.Setenv("ICARO_TEST_HELPER_SESSION", out)
	if err := SpawnWatcher(os.Args[0], []string{"-test.run=^TestHelperSession$"}, log, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(out)
		if f := strings.Fields(string(b)); len(f) == 2 {
			if f[0] != f[1] {
				t.Fatalf("the watcher must lead its own session: pid, pgrp = %v", f)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("watcher did not run: %q", b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	prev := script(t, "true")
	if err := SpawnWatcher(filepath.Join(dir, "missing"), nil, log, false); err == nil {
		t.Fatal("missing binary")
	}
	if err := SpawnWatcher(prev, nil, filepath.Join(dir, "no", "log"), false); err == nil {
		t.Fatal("unwritable log")
	}

	// Under systemd: a transient unit of its own.
	saved := spawnSystemdRun
	t.Cleanup(func() { spawnSystemdRun = saved })
	argsFile := filepath.Join(dir, "systemd-run-args")
	spawnSystemdRun = script(t, `echo "$@" > `+argsFile)
	if err := SpawnWatcher("/bin/icaro.prev", []string{"update", "--watch-handoff"}, log, true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(argsFile)
	if !strings.HasPrefix(string(got), "--user --collect --quiet --unit icaro-update-watch-") ||
		!strings.HasSuffix(strings.TrimSpace(string(got)), "-- /bin/icaro.prev update --watch-handoff") {
		t.Fatalf("systemd-run args %q", got)
	}
	spawnSystemdRun = script(t, "echo no user manager; exit 1")
	if err := SpawnWatcher("/bin/icaro.prev", nil, log, true); err == nil || !strings.Contains(err.Error(), "no user manager") {
		t.Fatal(err)
	}
}
