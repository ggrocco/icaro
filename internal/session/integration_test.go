//go:build integration

package session

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/creds"
	"icaro/internal/store"
)

const itImage = "mirror.gcr.io/library/busybox:1.36"

func staticIcaro(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	out := filepath.Join(t.TempDir(), "icaro")
	cmd := exec.Command("go", "build", "-o", out, "./cmd/icaro")
	cmd.Dir = filepath.Join(filepath.Dir(file), "..", "..")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	return out
}

func dockerOut(args ...string) (string, error) {
	var b bytes.Buffer
	c := exec.Command("docker", args...)
	c.Stdout, c.Stderr = &b, &b
	err := c.Run()
	return b.String(), err
}

// TestSessionSpineDocker: two sessions on two worktrees run concurrently
// in real containers, exec preserves the session UID and /workspace, and a
// daemon restart re-attaches live sessions and orphans dead ones.
func TestSessionSpineDocker(t *testing.T) {
	eng, err := docker.New("")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := eng.Ping(ctx); err != nil {
		t.Skipf("docker: %v", err)
	}
	if err := eng.EnsureImage(ctx, itImage); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("ICARO_HOME", home)
	t.Setenv("ICARO_CONFIG", "")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	profile := "it" + time.Now().Format("150405")
	cfg.Profiles[profile] = config.ProfileConfig{Agent: "claude", Image: itImage, Egress: []string{"api.anthropic.com"}}
	cfg.Sessions.DefaultProfile = profile
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() }) // runs after the session cleanup below
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(t.TempDir(), "proj")
	_ = os.MkdirAll(repo, 0o755)
	gitInit(t, repo)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	egress := &container.DockerEgress{Engine: eng, HelperBinary: staticIcaro(t), Log: log}
	homes := &creds.Homes{Layout: cfg.Layout(), Volumes: eng}
	// A root daemon hands the worktree to an arbitrary container user; a
	// normal daemon (CI) can only run containers as itself, as in the app.
	uid := 4321
	if os.Getuid() != 0 {
		uid = os.Getuid()
	}
	mk := func() *Manager {
		return New(Options{Store: st, Config: cfg, Engine: eng, Egress: egress, Homes: homes,
			Images: &container.Images{Engine: eng, Pins: st}, Log: log, MaxActive: 4, UID: uid, GID: uid})
	}
	m := mk()
	runCtx, stop := context.WithCancel(ctx)
	go func() { _ = m.Run(runCtx) }()
	var created []*Session
	t.Cleanup(func() {
		for _, s := range created {
			if err := m.Remove(context.Background(), s.ID, false); err != nil {
				t.Errorf("cleanup %s: %v", s.ID, err)
			}
		}
		ids, _ := eng.ListByLabel(context.Background(), map[string]string{container.LabelEgress: profile})
		for _, id := range ids {
			_ = eng.RemoveContainer(context.Background(), id)
		}
		_ = eng.RemoveNetwork(context.Background(), container.NetworkName(profile))
	})
	for _, name := range []string{"one", "two"} {
		s, err := m.Create(ctx, CreateRequest{RepoPath: repo, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, s)
		if s.Status != StatusRunning {
			t.Fatalf("%s: %s %s", name, s.Status, s.Error)
		}
	}
	for i, s := range created {
		info, err := m.Exec(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		script := "id -u; pwd; echo hi > /workspace/from-" + s.ID + " && echo written; ls /icaro >/dev/null && echo icaro-dir; cat /home/icaro/.claude.json 2>/dev/null | grep -c mcp.sock || true"
		out, err := dockerOut(container.ExecArgs(container.ExecOptions{Container: info.ContainerID, User: info.User, Cmd: []string{"sh", "-c", script}})...)
		if err != nil {
			t.Fatalf("session %d exec: %v %s", i, err, out)
		}
		if !strings.HasPrefix(out, strconv.Itoa(uid)+"\n/workspace\nwritten\nicaro-dir") {
			t.Fatalf("session %d: %q", i, out)
		}
		other := created[1-i]
		if _, err := os.Stat(filepath.Join(other.WorktreePath, "from-"+s.ID)); !os.IsNotExist(err) {
			t.Fatal("sessions share a worktree")
		}
		if _, err := os.Stat(filepath.Join(s.WorktreePath, "from-"+s.ID)); err != nil {
			t.Fatal("write did not reach the host worktree")
		}
	}
	// git works inside the container against the worktree.
	info, _ := m.Exec(ctx, created[0].ID)
	if out, err := dockerOut(container.ExecArgs(container.ExecOptions{Container: info.ContainerID, User: info.User, Cmd: []string{"sh", "-c", "test -f /workspace/.git && echo gitfile"}})...); err != nil || !strings.Contains(out, "gitfile") {
		t.Fatalf("%v %s", err, out)
	}

	// Daemon "restart": stop the manager, kill one container, reconcile.
	stop()
	time.Sleep(100 * time.Millisecond)
	if err := eng.RemoveContainer(ctx, created[1].ContainerID); err != nil {
		t.Fatal(err)
	}
	m = mk()
	if err := m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ := m.Get(ctx, created[0].ID)
	b, _ := m.Get(ctx, created[1].ID)
	if a.Status != StatusRunning || b.Status != StatusOrphaned {
		t.Fatalf("after restart: %s / %s (%s)", a.Status, b.Status, b.Error)
	}
	// The orphan restarts cleanly.
	runCtx2, stop2 := context.WithCancel(ctx)
	defer stop2()
	go func() { _ = m.Run(runCtx2) }()
	b2, err := m.Start(ctx, b.ID)
	if err != nil || b2.Status != StatusRunning {
		t.Fatalf("restart orphan: %+v %v", b2, err)
	}
}

// TestBotSessionsDocker: two bots of one profile run at once in real
// containers, neither sees the other's workspace or home layer, and what
// each wrote survives a stop and a daemon restart (ADR 0051).
func TestBotSessionsDocker(t *testing.T) {
	eng, err := docker.New("")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := eng.Ping(ctx); err != nil {
		t.Skipf("docker: %v", err)
	}
	if err := eng.EnsureImage(ctx, itImage); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ICARO_HOME", t.TempDir())
	t.Setenv("ICARO_CONFIG", "")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	profile := "bt" + time.Now().Format("150405")
	cfg.Profiles[profile] = config.ProfileConfig{Agent: "claude", Image: itImage, Egress: []string{"api.anthropic.com"}}
	cfg.Bots.Profiles, cfg.Bots.MaxActive = []string{profile}, 2
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	egress := &container.DockerEgress{Engine: eng, HelperBinary: staticIcaro(t), Log: log}
	homes := &creds.Homes{Layout: cfg.Layout(), Volumes: eng}
	uid := 4321
	if os.Getuid() != 0 {
		uid = os.Getuid()
	}
	mk := func() *Manager {
		return New(Options{Store: st, Config: cfg, Engine: eng, Egress: egress, Homes: homes,
			Images: &container.Images{Engine: eng, Pins: st}, Log: log, UID: uid, GID: uid, Execer: eng})
	}
	m := mk()
	runCtx, stop := context.WithCancel(ctx)
	go func() { _ = m.Run(runCtx) }()
	var bots []*store.BotRow
	t.Cleanup(func() {
		for _, b := range bots {
			if err := m.RemoveBot(context.Background(), b.ID); err != nil {
				t.Errorf("cleanup %s: %v", b.Name, err)
			}
		}
		ids, _ := eng.ListByLabel(context.Background(), map[string]string{container.LabelEgress: profile})
		for _, id := range ids {
			_ = eng.RemoveContainer(context.Background(), id)
		}
		_ = eng.RemoveNetwork(context.Background(), container.NetworkName(profile))
	})
	run := func(s *Session, script string) string {
		t.Helper()
		info, err := m.Exec(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		out, err := dockerOut(container.ExecArgs(container.ExecOptions{Container: info.ContainerID, User: info.User, Cmd: []string{"sh", "-c", script}})...)
		if err != nil {
			t.Fatalf("exec in %s: %v %s", s.BotID, err, out)
		}
		return out
	}
	sessions := map[string]*Session{}
	for _, name := range []string{"ann", "bob"} {
		b := &store.BotRow{Name: name, Profile: profile, Status: store.BotActive}
		if err := st.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
		bots = append(bots, b)
		s, err := m.EnsureBot(ctx, b.ID)
		if err != nil || s.Status != StatusRunning {
			t.Fatalf("%s: %+v %v", name, s, err)
		}
		sessions[name] = s
	}
	// Both write the same paths; each reads back only its own.
	for name, s := range sessions {
		run(s, "echo "+name+" > /workspace/mine && echo "+name+" > /home/icaro/mine")
	}
	for name, s := range sessions {
		if out := run(s, "pwd; cat /workspace/mine /home/icaro/mine"); out != "/workspace\n"+name+"\n"+name+"\n" {
			t.Fatalf("%s: %q", name, out)
		}
	}

	// A stop keeps the bot's home layer and workspace.
	ann := bots[0]
	if err := m.StopBot(ctx, ann.ID); err != nil {
		t.Fatal(err)
	}
	s, err := m.EnsureBot(ctx, ann.ID)
	if err != nil || s.Status != StatusRunning || s.ContainerID == sessions["ann"].ContainerID {
		t.Fatalf("%+v %v", s, err)
	}
	if out := run(s, "cat /workspace/mine /home/icaro/mine"); out != "ann\nann\n" {
		t.Fatalf("after a stop: %q", out)
	}

	// Daemon "restart": the live bot is re-attached.
	stop()
	time.Sleep(100 * time.Millisecond)
	m = mk()
	if err := m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Get(ctx, s.ID); got.Status != StatusRunning || got.ContainerID != s.ContainerID {
		t.Fatalf("after restart: %+v", got)
	}
	if out := run(s, "cat /home/icaro/mine"); out != "ann\n" {
		t.Fatalf("after restart: %q", out)
	}

	// Turns run in /workspace with their message on stdin, several at
	// once; a cancel stops the turn it names and leaves the others. The
	// pid files live in the container's tmpfs /tmp under the read-only
	// root. (busybox's setsid cannot wait, so this exercises the launcher
	// without process groups; the agent images have util-linux's.)
	var out strings.Builder
	if _, err := m.RunTurn(ctx, s.ID, TurnRequest{ID: "T1", Cmd: []string{"sh", "-c", "pwd; cat"}, Stdin: []byte("hi")}, &out); err != nil || out.String() != "/workspace\nhi" {
		t.Fatalf("turn: %v %q", err, out.String())
	}
	type ended struct {
		id  string
		res TurnResult
		err error
	}
	ends := make(chan ended, 2)
	for _, id := range []string{"long", "other"} {
		go func() {
			res, err := m.RunTurn(ctx, s.ID, TurnRequest{ID: id, Cmd: []string{"sleep", "300"}}, io.Discard)
			ends <- ended{id, res, err}
		}()
	}
	deadline := time.Now().Add(20 * time.Second)
	for run(s, "ls /tmp/icaro-turn-long.pid /tmp/icaro-turn-other.pid 2>/dev/null | wc -l") != "2\n" {
		if time.Now().After(deadline) {
			t.Fatal("the turns did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := m.CancelTurn(ctx, s.ID, "long"); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-ends:
		if e.id != "long" || e.res.ExitCode == 0 {
			t.Fatalf("%+v", e)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the cancelled turn kept running")
	}
	// Without a process group the finished T1 cannot remove its pid file;
	// the cancel removed long's.
	if got := run(s, "ls /tmp/icaro-turn-*.pid"); strings.Contains(got, "long") || !strings.Contains(got, "other") {
		t.Fatalf("pid files: %q", got)
	}
	if err := m.CancelTurn(ctx, s.ID, ""); err != nil {
		t.Fatal(err)
	}
	if e := <-ends; e.id != "other" {
		t.Fatalf("%+v", e)
	}
}

// TestDesktopSessionDocker: a desktop profile's session runs an ordinary
// agent container (ADR 0053, settled question 3). Nothing in it listens on
// the DevTools (9222) or VNC (5900) ports the in-container browser of ADR
// 0050 used, it has no display or desktop launcher, and its agent
// configuration has no Playwright MCP server.
func TestDesktopSessionDocker(t *testing.T) {
	eng, err := docker.New("")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := eng.Ping(ctx); err != nil {
		t.Skipf("docker: %v", err)
	}
	if err := eng.EnsureImage(ctx, itImage); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ICARO_HOME", t.TempDir())
	t.Setenv("ICARO_CONFIG", "")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	profile := "desk" + time.Now().Format("150405")
	cfg.Profiles[profile] = config.ProfileConfig{Agent: "claude", Image: itImage, Egress: []string{},
		Desktop: &config.DesktopConfig{Enabled: true, Resolution: "1280x800", ShmMB: 4096}}
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(t.TempDir(), "proj")
	_ = os.MkdirAll(repo, 0o755)
	gitInit(t, repo)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	uid := 4321
	if os.Getuid() != 0 {
		uid = os.Getuid()
	}
	m := New(Options{Store: st, Config: cfg, Engine: eng, Homes: &creds.Homes{Layout: cfg.Layout(), Volumes: eng},
		Egress: &container.DockerEgress{Engine: eng, HelperBinary: staticIcaro(t), Log: log},
		Images: &container.Images{Engine: eng, Pins: st}, Log: log, MaxActive: 2, UID: uid, GID: uid})
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { _ = m.Run(runCtx) }()
	s, err := m.Create(ctx, CreateRequest{RepoPath: repo, Name: "desk", Profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Remove(context.Background(), s.ID, false); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		ids, _ := eng.ListByLabel(context.Background(), map[string]string{container.LabelEgress: profile})
		for _, id := range ids {
			_ = eng.RemoveContainer(context.Background(), id)
		}
		_ = eng.RemoveNetwork(context.Background(), container.NetworkName(profile))
	})
	if s.Status != StatusRunning {
		t.Fatalf("%s %s", s.Status, s.Error)
	}
	out, err := dockerOut("inspect", "-f", "{{json .Config.Entrypoint}} {{.HostConfig.ShmSize}} {{json .Config.Env}}", s.ContainerID)
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if strings.Contains(out, "icaro-desktop") || strings.Contains(out, "ICARO_DESKTOP") || strings.Contains(out, "DISPLAY=") ||
		strings.Contains(out, strconv.Itoa(4096<<20)) || !strings.Contains(out, "sleep 3600") {
		t.Fatalf("the agent container is a desktop: %s", out)
	}
	info, err := m.Exec(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	// /proc/net/tcp* lists listening sockets as hex ports in state 0A.
	script := "cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | awk '$4 == \"0A\" {print $2}'; echo ---; cat \"$HOME/.claude.json\" 2>/dev/null || echo no-config"
	out, err = dockerOut(container.ExecArgs(container.ExecOptions{Container: info.ContainerID, User: info.User, Cmd: []string{"sh", "-c", script}})...)
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	listening, conf, _ := strings.Cut(out, "---")
	if strings.Contains(listening, ":2406") || strings.Contains(listening, ":170C") {
		t.Fatalf("something listens on the DevTools or VNC port: %s", listening)
	}
	if strings.Contains(conf, "playwright") || strings.Contains(conf, "9222") {
		t.Fatalf("the agent has a browser MCP server: %s", conf)
	}
}
