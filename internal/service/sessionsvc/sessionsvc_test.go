package sessionsvc

import (
	"context"
	"errors"
	"strings"
	"testing"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/service"
	"icaro/internal/session"
	"icaro/internal/store"
)

var errBoom = errors.New("boom")

// fakeSessions records calls and fails each with err.
type fakeSessions struct {
	err      error
	projects []*store.Project
	list     []*Session
	calls    []string
	ended    string
}

func (f *fakeSessions) rec(c string) { f.calls = append(f.calls, c) }

func (f *fakeSessions) Projects(context.Context) ([]*store.Project, error) {
	return f.projects, f.err
}
func (f *fakeSessions) List(context.Context, ListFilter) ([]*Session, error) { return f.list, f.err }
func (f *fakeSessions) Create(context.Context, CreateRequest) (*Session, error) {
	f.rec("create")
	return &Session{}, f.err
}
func (f *fakeSessions) Ensure(context.Context, CreateRequest) (*Session, error) {
	f.rec("ensure")
	return &Session{}, f.err
}
func (f *fakeSessions) Get(context.Context, string) (*Session, error)   { return &Session{}, f.err }
func (f *fakeSessions) Exec(context.Context, string) (*ExecInfo, error) { return &ExecInfo{}, f.err }
func (f *fakeSessions) Stop(context.Context, string) (*Session, error)  { return &Session{}, f.err }
func (f *fakeSessions) Start(context.Context, string) (*Session, error) { return &Session{}, f.err }
func (f *fakeSessions) Remove(context.Context, string, bool) error      { return f.err }
func (f *fakeSessions) BeginLogin(context.Context, string, bool) error  { return f.err }
func (f *fakeSessions) EndLogin(p string)                               { f.ended = p }
func (f *fakeSessions) User() string                                    { return "1:2" }
func (f *fakeSessions) Push(context.Context, string, PushRequest) (*PushResult, error) {
	return &PushResult{}, f.err
}

type images struct{ err error }

func (i images) Resolve(_ context.Context, ref string) (string, error) {
	return ref + "@sha256:abc", i.err
}

type egress struct{ err error }

func (e egress) Ensure(context.Context, string, []string) (container.Attachment, error) {
	return container.Attachment{Network: "net"}, e.err
}

type homes struct{ err error }

func (h homes) EnsureSeed(p string) (string, error) { return "/seed/" + p, h.err }

func cfg() *config.Config {
	return &config.Config{Profiles: map[string]config.ProfileConfig{
		"claude": {Agent: "claude", Image: "img", Egress: []string{"api.anthropic.com"}},
		"shell":  {Image: "sh"},
	}}
}

func newSvc(f *fakeSessions) *Service {
	return New(Deps{Sessions: f, Config: cfg(), Images: images{}, Egress: egress{}, Homes: homes{}})
}

func TestSessionCalls(t *testing.T) {
	ctx := context.Background()
	f := &fakeSessions{projects: []*store.Project{{ID: "p1", Name: "app", RootPath: "/r", Remote: "o"}}}
	s := newSvc(f)
	ps, err := s.Projects(ctx)
	if err != nil || len(ps) != 1 || ps[0] != (Project{ID: "p1", Name: "app", RootPath: "/r", Remote: "o"}) {
		t.Fatalf("projects: %+v %v", ps, err)
	}
	if out, err := s.List(ctx, ListFilter{}); err != nil || out == nil || len(out) != 0 {
		t.Fatalf("an empty list is not nil: %#v %v", out, err)
	}
	var br *service.BadRequest
	if _, err := s.Create(ctx, CreateRequest{}, false); !errors.As(err, &br) || br.Msg != "repo_path is required" {
		t.Fatalf("create without a repo: %v", err)
	}
	if _, err := s.Create(ctx, CreateRequest{RepoPath: "/r"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, CreateRequest{RepoPath: "/r"}, true); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.calls, ",") != "create,ensure" {
		t.Fatalf("calls %v", f.calls)
	}
	s.EndLogin("claude")
	if f.ended != "claude" {
		t.Fatal("EndLogin")
	}
	ps2 := s.Profiles()
	if len(ps2) != 2 || ps2[0].Name != "claude" || ps2[1].Egress == nil {
		t.Fatalf("profiles: %+v", ps2)
	}
}

// Every call maps the session errors to the service vocabulary.
func TestSessionErrors(t *testing.T) {
	ctx := context.Background()
	var br *service.BadRequest
	var up *service.Upstream
	var conflict *service.Conflict
	var unavailable *service.Unavailable
	for _, tc := range []struct {
		err   error
		check func(error) bool
	}{
		{session.ErrNotFound, func(err error) bool { return errors.Is(err, service.ErrNotFound) }},
		{&session.ErrInvalid{Msg: "x"}, func(err error) bool { return errors.As(err, &br) && br.Msg == "x" }},
		{&session.ErrPush{Msg: "rejected"}, func(err error) bool { return errors.As(err, &up) && up.Msg == "rejected" }},
		{&session.ErrBusy{Msg: "busy"}, func(err error) bool { return errors.As(err, &conflict) }},
		{&session.ErrUnavailable{Msg: "docker"}, func(err error) bool { return errors.As(err, &unavailable) }},
		{&session.ErrHomeLayer{Msg: "home"}, func(err error) bool { return errors.As(err, &conflict) && conflict.Msg == "home" }},
		{errBoom, func(err error) bool { return err == errBoom }},
	} {
		s := newSvc(&fakeSessions{err: tc.err})
		var errs []error
		add := func(_ any, err error) { errs = append(errs, err) }
		add(s.Projects(ctx))
		add(s.List(ctx, ListFilter{}))
		add(s.Create(ctx, CreateRequest{RepoPath: "/r"}, false))
		add(s.Create(ctx, CreateRequest{RepoPath: "/r"}, true))
		add(s.Get(ctx, "s"))
		add(s.Exec(ctx, "s"))
		add(s.Stop(ctx, "s"))
		add(s.Start(ctx, "s"))
		add(s.Push(ctx, "s", PushRequest{}))
		add(nil, s.Remove(ctx, "s", false))
		add(s.BeginLogin(ctx, "claude", false))
		for i, err := range errs {
			if !tc.check(err) {
				t.Errorf("%v (call %d): got %v", tc.err, i, err)
			}
		}
	}
}

func TestBeginLogin(t *testing.T) {
	ctx := context.Background()
	s := newSvc(&fakeSessions{})
	li, err := s.BeginLogin(ctx, "claude", false)
	if err != nil || li.Image != "img@sha256:abc" || li.SeedDir != "/seed/claude" || li.User != "1:2" ||
		strings.Join(li.Command, " ") != "claude" || li.Egress.Network != "net" {
		t.Fatalf("login: %+v %v", li, err)
	}
	if _, err := s.BeginLogin(ctx, "nope", false); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("unknown profile: %v", err)
	}
	var br *service.BadRequest
	if _, err := s.BeginLogin(ctx, "shell", false); !errors.As(err, &br) {
		t.Fatalf("a profile with no agent: %v", err)
	}
	// A failing image, network or seed is an internal error.
	for name, d := range map[string]Deps{
		"image":  {Images: images{err: errBoom}},
		"egress": {Images: images{}, Egress: egress{err: errBoom}},
		"seed":   {Images: images{}, Egress: egress{}, Homes: homes{err: errBoom}},
	} {
		d.Config, d.Sessions = cfg(), &fakeSessions{}
		if _, err := New(d).BeginLogin(ctx, "claude", false); err != errBoom {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTerminalLeases(t *testing.T) {
	ctx := context.Background()
	f := &fakeSessions{}
	s := newSvc(f)
	r1, err := s.AcquireTerminal(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.AcquireTerminal(ctx, "s2")
	if err != nil || s.Terminals() != 2 {
		t.Fatalf("%v %d", err, s.Terminals())
	}
	r1()
	r1() // a second release counts once
	if s.Terminals() != 1 {
		t.Fatalf("after one release: %d", s.Terminals())
	}
	r2()
	f.err = session.ErrNotFound
	if _, err := s.AcquireTerminal(ctx, "gone"); !errors.Is(err, service.ErrNotFound) || s.Terminals() != 0 {
		t.Fatalf("%v %d", err, s.Terminals())
	}
}
