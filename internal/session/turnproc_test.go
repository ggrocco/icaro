//go:build linux

package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The turn launcher and cancel script run in the agent container; here they
// run on the host's sh, which is what they need: a cancel stops the CLI
// with the processes it started, and only the turn it names.

func groupsAvailable() bool { return exec.Command("setsid", "-w", "true").Run() == nil }

// startTurn starts a turn whose command leaves a child running, and
// returns the command and the child's pid.
func startTurn(t *testing.T, dir, id string) (*exec.Cmd, int) {
	t.Helper()
	childFile := filepath.Join(dir, id+".child")
	args := turnCommand(turnPIDFile(dir, id), []string{"sh", "-c", "sleep 300 & echo $! > " + childFile + "; wait"})
	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec // the test's own script
	cmd.Env = append(os.Environ(), turnEnv+"="+id)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(childFile) //nolint:gosec // under t.TempDir
		_, perr := os.Stat(turnPIDFile(dir, id))
		if err == nil && perr == nil && strings.TrimSpace(string(b)) != "" {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			return cmd, pid
		}
		if time.Now().After(deadline) {
			t.Fatal("the turn did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// alive reports whether pid runs; a zombie (no reaper in some sandboxes)
// has ended.
func alive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	return len(f) > 0 && f[0] != "Z"
}

func waitExit(t *testing.T, cmd *exec.Cmd) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(15 * time.Second):
		t.Fatal("the turn did not end")
		return nil
	}
}

func cancel(t *testing.T, dir, id string) {
	t.Helper()
	if out, err := exec.Command("sh", "-c", cancelScript(dir, id)).CombinedOutput(); err != nil { //nolint:gosec // the test's own script
		t.Fatalf("cancel: %v %s", err, out)
	}
}

func TestTurnCancelStopsItsProcessGroup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	one, child := startTurn(t, dir, "one")
	other, otherChild := startTurn(t, dir, "other")

	cancel(t, dir, "one")
	if err := waitExit(t, one); err == nil {
		t.Fatal("a cancelled turn exited cleanly")
	}
	if groupsAvailable() && alive(child) {
		t.Fatal("the CLI's child outlived the cancel")
	}
	if _, err := os.Stat(turnPIDFile(dir, "one")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("pid file left", err)
	}
	if !alive(otherChild) || other.ProcessState != nil {
		t.Fatal("cancelling one turn stopped another")
	}

	// A pid file with anything but digits is skipped, and removed.
	junk := turnPIDFile(dir, "junk")
	if err := os.WriteFile(junk, []byte("1; echo pwned"), 0o600); err != nil {
		t.Fatal(err)
	}
	cancel(t, dir, "") // every turn
	if err := waitExit(t, other); err == nil {
		t.Fatal("cancel all left a turn")
	}
	if groupsAvailable() && alive(otherChild) {
		t.Fatal("the other CLI's child outlived the cancel")
	}
	if _, err := os.Stat(junk); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("junk pid file left", err)
	}
	cancel(t, dir, "gone") // nothing to stop

	// A stale pid file whose pid now names another process: not signalled.
	bystander := exec.Command("sleep", "300")
	if err := bystander.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bystander.Process.Kill(); _ = bystander.Wait() })
	stale := turnPIDFile(dir, "stale")
	if err := os.WriteFile(stale, []byte(strconv.Itoa(bystander.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	cancel(t, dir, "stale")
	cancel(t, dir, "")
	if !alive(bystander.Process.Pid) {
		t.Fatal("a cancel stopped a process that is not the turn's")
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale pid file left", err)
	}
}

func TestTurnExitCodeAndPIDFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pid := turnPIDFile(dir, "x")
	args := turnCommand(pid, []string{"sh", "-c", "test -s " + pid + " || exit 9; read line; [ \"$line\" = hi ] || exit 8; exit 7"})
	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec // the test's own script
	cmd.Stdin = strings.NewReader("hi\n")
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 7 {
		t.Fatalf("exit: %v", err)
	}
	if _, err := os.Stat(pid); groupsAvailable() && !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the leader left its pid file", err)
	}
}
