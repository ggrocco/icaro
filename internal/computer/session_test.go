package computer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"icaro/internal/config"
	"icaro/internal/mcp"
	"icaro/internal/session"
	"icaro/internal/store"
)

// sessions gives e's config agent profiles: coder names the web computer,
// plain none and ghost one that is not configured; desk has a desktop,
// which is a computer of its own. Routes are the preview routes
// PreviewRoute answers, by session id.
func (e *env) sessions(routes map[string]string, routeErr *error) {
	e.cfg.Profiles = map[string]config.ProfileConfig{
		"coder": {Agent: "claude", Computer: "web"},
		"plain": {Agent: "claude"},
		"ghost": {Agent: "claude", Computer: "gone"},
		"desk": {Agent: "claude", Egress: []string{"example.com", "private:db.internal:5432"},
			Desktop: &config.DesktopConfig{Enabled: true, Resolution: "1280x800", ShmMB: 512}},
	}
	e.m.o.PreviewRoute = func(_ context.Context, id string) (string, error) {
		if routeErr != nil && *routeErr != nil {
			return "", *routeErr
		}
		return routes[id], nil
	}
}

// session creates a session of kind under agent profile, in status.
func (e *env) session(kind, profile, status string) *store.SessionRow {
	e.t.Helper()
	ctx := context.Background()
	p, err := e.st.UpsertProject(ctx, &store.Project{Name: "app", RootPath: "/src/app"})
	if err != nil {
		e.t.Fatal(err)
	}
	row := &store.SessionRow{Kind: kind, ProjectID: p.ID, Profile: profile, Branch: store.NewID(), WorktreePath: "/w/" + store.NewID(), Status: status}
	if err := e.st.CreateSession(ctx, row); err != nil {
		e.t.Fatal(err)
	}
	return row
}

func TestSessionProfileRules(t *testing.T) {
	e := newEnv(t, 2)
	e.sessions(nil, nil)
	ctx := context.Background()
	running := e.session(session.KindAgent, "coder", session.StatusRunning)
	step := e.session(session.KindStep, "coder", session.StatusRunning)
	stopped := e.session(session.KindAgent, "coder", session.StatusStopped)
	for _, c := range []struct {
		name  string
		owner Owner
		want  string
		err   error
		has   bool
	}{
		{"agent", Session(running.ID), "web", nil, true},
		{"step", Session(step.ID), "web", nil, true},
		{"desktop", Session(e.session(session.KindAgent, "desk", session.StatusRunning).ID), "desktop:desk", nil, true},
		{"desktop step", Session(e.session(session.KindStep, "desk", session.StatusRunning).ID), "desktop:desk", nil, true},
		{"desktop assist", Session(e.session(session.KindAssist, "desk", session.StatusRunning).ID), "", ErrNoComputer, false},
		{"stopped", Session(stopped.ID), "", ErrUnavailable, true},
		{"missing", Session("nope"), "", ErrNotFound, false},
		{"assist", Session(e.session(session.KindAssist, "coder", session.StatusRunning).ID), "", ErrNoComputer, false},
		{"bot kind", Session(e.session(session.KindBot, "coder", session.StatusRunning).ID), "", ErrNoComputer, false},
		{"no computer", Session(e.session(session.KindAgent, "plain", session.StatusRunning).ID), "", ErrNoComputer, false},
		{"unknown profile", Session(e.session(session.KindAgent, "ghost", session.StatusRunning).ID), "", ErrNoComputer, false},
		{"unknown agent profile", Session(e.session(session.KindAgent, "other", session.StatusRunning).ID), "", ErrNoComputer, false},
		{"other owners", Owner{Kind: "robot", ID: "x"}, "", ErrNoComputer, false},
	} {
		got, err := e.m.Profile(ctx, c.owner)
		if got != c.want || !errors.Is(err, c.err) || (c.err == nil) != (err == nil) {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
		if has := e.m.HasComputer(ctx, c.owner); has != c.has {
			t.Errorf("%s: HasComputer = %v", c.name, has)
		}
	}
	// A stopped session's computer is still its own, stopped.
	if c, err := e.m.Get(ctx, Session(stopped.ID)); err != nil || c.Profile != "web" || c.Status != store.ComputerStopped || c.ID != "" {
		t.Fatalf("stopped session: %+v %v", c, err)
	}
	if _, err := e.m.Get(ctx, Session("nope")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing session: %v", err)
	}
	if _, err := e.m.Ensure(ctx, Session(stopped.ID)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a stopped session's computer starts: %v", err)
	}
	boom := errors.New("db down")
	e.fs.set("GetSession", boom)
	if _, err := e.m.Profile(ctx, Session(running.ID)); !errors.Is(err, boom) {
		t.Fatalf("store: %v", err)
	}
}

func TestSessionDirs(t *testing.T) {
	e := newEnv(t, 2)
	id := store.NewID()
	base := e.lay.SessionComputer(id)
	browser, downloads, err := e.m.Dirs(Session(id))
	if err != nil || browser != filepath.Join(base, "browser") || downloads != filepath.Join(base, "downloads") {
		t.Fatalf("dirs %q %q %v", browser, downloads, err)
	}
	if up, err := e.m.UploadDir(Session(id)); err != nil || up != filepath.Join(base, "uploads") {
		t.Fatalf("uploads %q %v", up, err)
	}
	if lp, err := e.m.LogPath(Session(id)); err != nil || lp != filepath.Join(base, "browser.log") {
		t.Fatalf("log %q %v", lp, err)
	}
	if lp, err := e.m.LogPath(Bot("scout")); err != nil || lp != e.lay.BotBrowserLog("scout") {
		t.Fatalf("bot log %q %v", lp, err)
	}
	for _, bad := range []Owner{Session("../x"), Session(""), Session("a/b"), Bot("Bad"), {Kind: "robot", ID: "x"}} {
		if _, _, err := e.m.Dirs(bad); !errors.Is(err, ErrNoComputer) {
			t.Errorf("%+v: %v", bad, err)
		}
		if _, err := e.m.LogPath(bad); !errors.Is(err, ErrNoComputer) {
			t.Errorf("log %+v: %v", bad, err)
		}
	}
}

func TestSessionComputerPreviewRoute(t *testing.T) {
	e := newEnv(t, 2)
	routes := map[string]string{}
	var routeErr error
	e.sessions(routes, &routeErr)
	e.run()
	ctx := context.Background()
	s := e.session(session.KindAgent, "coder", session.StatusRunning)
	owner := Session(s.ID)
	routes[s.ID] = "app.localhost:8780=icaro-app-1-web:3000"

	c, err := e.m.Ensure(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != store.ComputerRunning || c.Profile != "web" || c.Preview != "app.localhost:8780" || c.OwnerKind != store.ComputerOwnerSession {
		t.Fatalf("computer %+v", c)
	}
	spec := e.rt.started[0]
	base := e.lay.SessionComputer(s.ID)
	if spec.Route != routes[s.ID] || spec.Browser != filepath.Join(base, "browser") || spec.Uploads != filepath.Join(base, "uploads") {
		t.Fatalf("spec %+v", spec)
	}
	if fi, err := os.Stat(base); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("session computer directory: %v %v", fi, err)
	}
	// The same route: the computer keeps running.
	if _, err := e.m.Ensure(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if starts, stops := e.rt.counts(); starts != 1 || stops != 0 {
		t.Fatalf("starts %d stops %d", starts, stops)
	}
	// A new preview port is a new proxy: stop, then start.
	routes[s.ID] = "app.localhost:8780=icaro-app-1-web:5173"
	if c, err = e.m.Ensure(ctx, owner); err != nil || c.Preview != "app.localhost:8780" {
		t.Fatalf("%+v %v", c, err)
	}
	if starts, stops := e.rt.counts(); starts != 2 || stops != 1 || e.rt.started[1].Route != routes[s.ID] {
		t.Fatalf("starts %d stops %d %+v", starts, stops, e.rt.started)
	}
	// The preview went down: the route goes with a restart.
	delete(routes, s.ID)
	if c, err = e.m.Ensure(ctx, owner); err != nil || c.Preview != "" {
		t.Fatalf("%+v %v", c, err)
	}
	if e.rt.started[2].Route != "" {
		t.Fatalf("route kept %+v", e.rt.started[2])
	}
	routeErr = errors.New("previews down")
	if _, err := e.m.Ensure(ctx, owner); !errors.Is(err, routeErr) {
		t.Fatalf("route error: %v", err)
	}
	routeErr = nil

	// A stop forgets the route; the profile stays for the next start.
	if err := e.m.SessionStopped(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	row, _ := e.st.GetComputerByOwner(ctx, owner.Kind, owner.ID)
	if row.Status != store.ComputerStopped || row.Route != "" {
		t.Fatalf("stopped %+v", row)
	}
	if _, err := os.Stat(filepath.Join(base, "browser")); err != nil {
		t.Fatalf("profile gone at a stop: %v", err)
	}
	// Stopping again, or a session that never had a computer, is a no-op.
	if err := e.m.SessionStopped(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.m.SessionStopped(ctx, store.NewID()); err != nil {
		t.Fatal(err)
	}

	// Removing the session removes its computer and its directory.
	if _, err := e.m.Ensure(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "downloads", "report.pdf"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.SessionRemoved(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.GetComputerByOwner(ctx, owner.Kind, owner.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("row kept: %v", err)
	}
	if _, err := os.Stat(base); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory kept: %v", err)
	}
	if _, stops := e.rt.counts(); stops != 4 {
		t.Fatalf("stops %d", stops)
	}
	// A session that never started one, or is already gone, has nothing
	// to remove.
	if err := e.m.SessionRemoved(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.m.SessionRemoved(ctx, "../x"); !errors.Is(err, ErrNoComputer) {
		t.Fatalf("bad id: %v", err)
	}
}

// TestDesktopSessionComputer: a desktop profile's session gets the
// computer its desktop implies (ADR 0053, settled question 3): the
// profile's own allowlist and the desktop's screen, with its preview
// route like any session's.
func TestDesktopSessionComputer(t *testing.T) {
	e := newEnv(t, 2)
	routes := map[string]string{}
	e.sessions(routes, nil)
	e.run()
	ctx := context.Background()
	s := e.session(session.KindAgent, "desk", session.StatusRunning)
	routes[s.ID] = "desk.localhost:8780=icaro-desk-1-web:3000"
	c, err := e.m.Ensure(ctx, Session(s.ID))
	if err != nil {
		t.Fatal(err)
	}
	if c.Profile != "desktop:desk" || c.Preview != "desk.localhost:8780" || c.Status != store.ComputerRunning {
		t.Fatalf("computer %+v", c)
	}
	spec := e.rt.started[0]
	if !slices.Equal(spec.Egress, []string{"example.com", "private:db.internal:5432"}) || spec.Resolution != "1280x800" || spec.ShmBytes != 512<<20 ||
		spec.Route != routes[s.ID] || spec.Limits.MemoryBytes != e.cfg.Limits.MemoryMB<<20 {
		t.Fatalf("spec %+v", spec)
	}
	// The desktop turned off: the session has no computer any more.
	p := e.cfg.Profiles["desk"]
	p.Desktop = &config.DesktopConfig{}
	e.cfg.Profiles["desk"] = p
	if e.m.HasComputer(ctx, Session(s.ID)) {
		t.Fatal("a profile without a desktop gives a computer")
	}
}

func TestSessionComputerFailures(t *testing.T) {
	e := newEnv(t, 2)
	e.sessions(nil, nil)
	e.run()
	ctx := context.Background()
	boom := errors.New("db down")
	s := e.session(session.KindAgent, "coder", session.StatusRunning)
	if _, err := e.m.Ensure(ctx, Session(s.ID)); err != nil {
		t.Fatal(err)
	}
	e.fs.set("DeleteComputer", boom)
	if err := e.m.SessionRemoved(ctx, s.ID); !errors.Is(err, boom) {
		t.Fatalf("delete: %v", err)
	}
	e.fs.set("DeleteComputer", nil)
	e.fs.set("GetComputerByOwner", boom)
	if err := e.m.SessionRemoved(ctx, s.ID); !errors.Is(err, boom) {
		t.Fatalf("read: %v", err)
	}
	if err := e.m.SessionStopped(ctx, s.ID); !errors.Is(err, boom) {
		t.Fatalf("stop: %v", err)
	}
}

// Before Run, a session's stop has nothing to wait for: Reconcile settles
// the computer at the start.
func TestSessionStoppedBeforeRun(t *testing.T) {
	e := newEnv(t, 2)
	e.sessions(nil, nil)
	ctx := context.Background()
	s := e.session(session.KindAgent, "coder", session.StatusRunning)
	row, err := e.st.EnsureComputer(ctx, store.ComputerOwnerSession, s.ID, "web")
	if err != nil {
		t.Fatal(err)
	}
	row.Status, row.ContainerID = store.ComputerRunning, "live"
	if err := e.st.UpdateComputer(ctx, row, store.ComputerStopped); err != nil {
		t.Fatal(err)
	}
	if err := e.m.SessionStopped(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileSessionComputers(t *testing.T) {
	e := newEnv(t, 4)
	routes := map[string]string{}
	var routeErr error
	e.sessions(routes, &routeErr)
	ctx := context.Background()
	mk := func(s *store.SessionRow, route, ctr string) *store.ComputerRow {
		row, err := e.st.EnsureComputer(ctx, store.ComputerOwnerSession, s.ID, "web")
		if err != nil {
			t.Fatal(err)
		}
		row.Status, row.ContainerID, row.Route = store.ComputerRunning, ctr, route
		if err := e.st.UpdateComputer(ctx, row, store.ComputerStopped); err != nil {
			t.Fatal(err)
		}
		e.rt.alive[ctr] = true
		return row
	}
	same := e.session(session.KindAgent, "coder", session.StatusRunning)
	routes[same.ID] = "a.localhost:8780=a:3000"
	keep := mk(same, routes[same.ID], "same")
	moved := e.session(session.KindAgent, "coder", session.StatusRunning)
	routes[moved.ID] = "b.localhost:8780=b:4000"
	gone := mk(moved, "b.localhost:8780=b:3000", "moved")
	ended := mk(e.session(session.KindAgent, "coder", session.StatusStopped), "", "ended")
	if err := e.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _ := e.st.GetComputer(ctx, keep.ID); c.Status != store.ComputerRunning || c.Route != routes[same.ID] {
		t.Fatalf("kept %+v", c)
	}
	for _, r := range []*store.ComputerRow{gone, ended} {
		if c, _ := e.st.GetComputer(ctx, r.ID); c.Status != store.ComputerStopped || c.Route != "" {
			t.Fatalf("%s not stopped: %+v", r.ID, c)
		}
	}
	// A route that cannot be read is not kept either.
	keep2 := mk(e.session(session.KindAgent, "coder", session.StatusRunning), "", "again")
	routeErr = errors.New("previews down")
	if err := e.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _ := e.st.GetComputer(ctx, keep2.ID); c.Status != store.ComputerStopped {
		t.Fatalf("kept with an unreadable route %+v", c)
	}
}

func TestSessionBrowserTools(t *testing.T) {
	be := newBrowserEnv(t)
	routes := map[string]string{}
	be.sessions(routes, nil)
	ctx := context.Background()
	s := be.session(session.KindAgent, "coder", session.StatusRunning)
	routes[s.ID] = "app.localhost:8780=icaro-app-1-web:3000"
	plain := be.session(session.KindAgent, "plain", session.StatusRunning)
	owner := Session(s.ID)
	srv := mcp.NewServer("icaro", "test", "")
	RegisterSessionBrowserTools(srv, be.b)

	// Only a coding session whose profile names a computer is served the
	// tools, and never browser_handoff.
	for _, c := range []mcp.Caller{{}, {SessionID: plain.ID}, {SessionID: "nope"}} {
		cl := mcp.InProcess(srv, c)
		if tools, err := cl.ListTools(ctx); err != nil || len(tools) != 0 {
			t.Fatalf("%+v: %+v %v", c, tools, err)
		}
		if _, err := cl.CallTool(ctx, ToolBrowserTabs, nil); err == nil {
			t.Fatalf("%+v: a hidden tool answered", c)
		}
	}
	cl := mcp.InProcess(srv, mcp.Caller{SessionID: s.ID})
	tools, err := cl.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name)
	}
	if len(names) != 18 || slices.Contains(names, ToolBrowserHandoff) || !slices.Contains(names, ToolBrowserUpload) {
		t.Fatalf("tools %v", names)
	}
	// A desktop profile's session has them too.
	if tools, err := mcp.InProcess(srv, mcp.Caller{SessionID: be.session(session.KindAgent, "desk", session.StatusRunning).ID}).ListTools(ctx); err != nil || len(tools) != 18 {
		t.Fatalf("desktop session: %d %v", len(tools), err)
	}
	// browser_tabs gives the session its preview's address.
	if res, text := call(t, cl, ToolBrowserTabs, nil); res.IsError || !strings.Contains(text, `"preview": "http://app.localhost:8780/"`) {
		t.Fatalf("tabs %s", text)
	}
	if p := be.b.Preview(ctx, be.c); p != "" {
		t.Fatalf("a bot's preview %q", p)
	}
	if p := be.b.Preview(ctx, SessionCaller("nope")); p != "" {
		t.Fatalf("a missing session's preview %q", p)
	}
	// A stopped session keeps its tools; they answer that its computer
	// does not run.
	stopped := be.session(session.KindAgent, "coder", session.StatusStopped)
	if r, text := call(t, mcp.InProcess(srv, mcp.Caller{SessionID: stopped.ID}), ToolBrowserTabs, nil); !r.IsError || !strings.Contains(text, "does not run") {
		t.Fatalf("stopped session: %s", text)
	}

	// The session's own computer opens the page; its log is the session's.
	res, text := call(t, cl, ToolBrowserOpen, map[string]any{"url": shopURL})
	if res.IsError {
		t.Fatalf("open %s", text)
	}
	c, err := be.m.Get(ctx, owner)
	if err != nil || c.Status != store.ComputerRunning || c.OwnerKind != store.ComputerOwnerSession {
		t.Fatalf("computer %+v %v", c, err)
	}
	logPath, _ := be.m.LogPath(owner)
	raw, err := os.ReadFile(logPath) //nolint:gosec // the test's own temp dir
	if err != nil || !strings.Contains(string(raw), `"tool":"browser_open"`) || !strings.Contains(string(raw), `"thread":"`+s.ID+`"`) || strings.Contains(string(raw), `"delivery"`) {
		t.Fatalf("log %s %v", raw, err)
	}
	if tabs := be.tabs(SessionCaller(s.ID)); len(tabs) != 1 {
		t.Fatalf("tabs %+v", tabs)
	}
	// The bot's thread sees none of the session's tabs: another computer.
	if tabs := be.tabs(be.c); len(tabs) != 0 {
		t.Fatalf("bot tabs %+v", tabs)
	}
	// A handoff is a bot's, inside a turn.
	if _, err := be.b.Handoff(ctx, SessionCaller(s.ID), "t1", "help"); err == nil {
		t.Fatal("a session handed off")
	}

	// Downloads land in, and uploads come from, the session's workspace.
	_, dir, err := be.m.Dirs(owner)
	if err != nil {
		t.Fatal(err)
	}
	guid := "dddddddd-0000-4000-8000-00000000000a"
	if err := os.WriteFile(filepath.Join(dir, guid), []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := be.b.saveDownload(ctx, owner, guid, "report.txt"); err != nil || p != "/workspace/downloads/report.txt" || be.ws.read(s.ID, "downloads/report.txt") != "report" {
		t.Fatalf("download %q %v", p, err)
	}
	be.ws.write(t, s.ID, "cv.pdf", "cv")
	if paths, err := be.b.stageUploads(ctx, owner, []string{"/workspace/cv.pdf"}); err != nil || len(paths) != 1 {
		t.Fatalf("upload %v %v", paths, err)
	}
}
