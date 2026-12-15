package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeComputers records what the session manager tells the computer
// manager.
type fakeComputers struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakeComputers) SessionStopped(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stopped "+id)
	return f.err
}

func (f *fakeComputers) SessionRemoved(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "removed "+id)
	return f.err
}

func (f *fakeComputers) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

// withComputer gives the claude profile a computer and attaches hook.
func withComputer(hook ComputerHook) func(*Options) {
	return func(o *Options) {
		p := o.Config.Profiles["claude"]
		p.Computer = "web"
		o.Config.Profiles["claude"] = p
		o.Computers = hook
	}
}

func TestSessionComputerFollowsTheSession(t *testing.T) {
	t.Parallel()
	hook := &fakeComputers{}
	e := newEnv(t, 4, withComputer(hook))
	ctx := context.Background()
	a := e.create(t, "a")
	if got := hook.take(); len(got) != 0 {
		t.Fatalf("a start tells the computer nothing: %v", got)
	}
	if _, err := e.m.Stop(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if got := hook.take(); !slices.Equal(got, []string{"stopped " + a.ID}) {
		t.Fatalf("stop: %v", got)
	}
	// A failing computer manager never fails the session's own work.
	hook.err = errors.New("computers down")
	if err := e.m.Remove(ctx, a.ID, false); err != nil {
		t.Fatal(err)
	}
	// Remove stops the session first; the computer's stop is a no-op then.
	if got := hook.take(); !slices.Equal(got, []string{"stopped " + a.ID, "removed " + a.ID}) {
		t.Fatalf("remove: %v", got)
	}
	hook.err = nil

	// An orphaned session's computer stops too.
	b := e.create(t, "b")
	row, _ := e.st.GetSession(ctx, b.ID)
	if err := e.m.orphan(ctx, row, "probe"); err != nil {
		t.Fatal(err)
	}
	if got := hook.take(); !slices.Equal(got, []string{"stopped " + b.ID}) {
		t.Fatalf("orphan: %v", got)
	}

	// A session whose profile names no computer has none to tell.
	c, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "c", Profile: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Stop(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Remove(ctx, c.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := hook.take(); len(got) != 0 {
		t.Fatalf("no computer: %v", got)
	}
}

func TestSessionComputerWithoutHook(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4, withComputer(nil))
	ctx := context.Background()
	a := e.create(t, "a")
	if _, err := e.m.Stop(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	hook := &fakeComputers{}
	e.m.SetComputerHook(hook)
	if e.m.o.Computers != hook {
		t.Fatal("hook not attached")
	}
}

func TestAgentStepComputerGoesWithTheStep(t *testing.T) {
	t.Parallel()
	hook := &fakeComputers{}
	e := newInjectEnv(t, true, withComputer(hook))
	ctx := context.Background()
	ws, err := e.m.StartRun(ctx, "run-1", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.m.StartAgentStep(ctx, AgentStepRequest{RunSessionID: ws.SessionID, RunID: "run-1", StepID: "review", Attempt: 1, Profile: "claude", Workspace: ws.Dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.FinishAgentStep(ctx, a.SessionID); err != nil {
		t.Fatal(err)
	}
	if got := hook.take(); !slices.Equal(got, []string{"removed " + a.SessionID}) {
		t.Fatalf("finish: %v", got)
	}
}

// A coding session's computer saves downloads into, and uploads from, its
// workspace: the worktree its container sees as /workspace.
func TestSessionWorkspaceFiles(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4)
	ctx := context.Background()
	a := e.create(t, "a")
	if err := os.WriteFile(filepath.Join(a.WorktreePath, "cv.pdf"), []byte("pdf"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"cv.pdf", "/workspace/cv.pdf"} {
		var buf bytes.Buffer
		if n, err := e.m.CopySessionFile(ctx, a.ID, f, &buf, 10); err != nil || n != 3 || buf.String() != "pdf" {
			t.Fatalf("%s: %d %q %v", f, n, buf.String(), err)
		}
	}
	if _, err := e.m.CopySessionFile(ctx, a.ID, "../x", io.Discard, 10); !isInvalid(err) {
		t.Fatalf("outside: %v", err)
	}
	for i, want := range []string{"downloads/report.txt", "downloads/report (2).txt"} {
		rel, err := e.m.SaveSessionFile(ctx, a.ID, "downloads", "report.txt", strings.NewReader("r"+strconv.Itoa(i)), 10)
		if err != nil || rel != want {
			t.Fatalf("save %d: %q %v", i, rel, err)
		}
		if b, _ := os.ReadFile(filepath.Join(a.WorktreePath, want)); string(b) != "r"+strconv.Itoa(i) { //nolint:gosec // the test's worktree
			t.Fatalf("%s: %q", want, b)
		}
	}
	if _, err := e.m.SaveSessionFile(ctx, a.ID, "downloads", "big", strings.NewReader("12345"), 2); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
	if _, err := e.m.SaveSessionFile(ctx, a.ID, "../out", "x", strings.NewReader(""), 2); !isInvalid(err) {
		t.Fatalf("a directory outside: %v", err)
	}
	// Only a coding session that exists has a workspace for its computer.
	if _, err := e.m.SaveSessionFile(ctx, "nope", "downloads", "x", strings.NewReader(""), 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := e.m.CopySessionFile(ctx, "nope", "cv.pdf", io.Discard, 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	run, err := e.m.StartRun(ctx, "run-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.CopySessionFile(ctx, run.SessionID, "cv.pdf", io.Discard, 10); !isInvalid(err) {
		t.Fatalf("a run session: %v", err)
	}
	if _, err := e.m.SaveSessionFile(ctx, run.SessionID, "downloads", "x", strings.NewReader(""), 2); !isInvalid(err) {
		t.Fatalf("a run session: %v", err)
	}
}
