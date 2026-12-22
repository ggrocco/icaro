// Package sessionsvc is the service layer of sessions, projects and
// agent profiles (ADR 0002, ADR 0045).
package sessionsvc

import (
	"context"
	"errors"
	"sort"
	"sync/atomic"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/creds"
	"icaro/internal/service"
	"icaro/internal/session"
	"icaro/internal/store"
)

// The types the session routes serve.
type (
	Session       = session.Session
	CreateRequest = session.CreateRequest
	ListFilter    = session.ListFilter
	ExecInfo      = session.ExecInfo
	PushRequest   = session.PushRequest
	PushResult    = session.PushResult
)

// Project is a project as clients see it.
type Project struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RootPath string `json:"root_path"`
	Remote   string `json:"remote"`
}

// ProfileInfo describes a profile for clients.
type ProfileInfo struct {
	Name   string   `json:"name"`
	Agent  string   `json:"agent"`
	Image  string   `json:"image"`
	Egress []string `json:"egress"`
}

// LoginInfo is what `icaro login` needs to run the agent's login with the
// profile seed mounted read-write.
type LoginInfo struct {
	Profile string               `json:"profile"`
	Image   string               `json:"image"`
	SeedDir string               `json:"seed_dir"`
	User    string               `json:"user"`
	Command []string             `json:"command"`
	Egress  container.Attachment `json:"egress"`
}

// Sessions is what the service needs of session.Manager.
type Sessions interface {
	Projects(ctx context.Context) ([]*store.Project, error)
	List(ctx context.Context, f ListFilter) ([]*Session, error)
	Create(ctx context.Context, req CreateRequest) (*Session, error)
	Ensure(ctx context.Context, req CreateRequest) (*Session, error)
	Get(ctx context.Context, id string) (*Session, error)
	Exec(ctx context.Context, id string) (*ExecInfo, error)
	Stop(ctx context.Context, id string) (*Session, error)
	Start(ctx context.Context, id string) (*Session, error)
	Push(ctx context.Context, id string, req PushRequest) (*PushResult, error)
	Remove(ctx context.Context, id string, keepWorktree bool) error
	BeginLogin(ctx context.Context, profile string, force bool) error
	EndLogin(profile string)
	User() string
}

// Deps are what a login needs beside the sessions.
type Deps struct {
	Sessions Sessions
	Config   *config.Config
	Images   interface {
		Resolve(ctx context.Context, ref string) (string, error)
	}
	Egress interface {
		Ensure(ctx context.Context, profile string, allow []string) (container.Attachment, error)
	}
	Homes interface {
		EnsureSeed(profile string) (string, error)
	}
}

// Service serves sessions, projects and profiles.
type Service struct {
	d Deps
	// terminals counts the attached terminals holding a lease: `icaro sh`,
	// `icaro claude` and the like run docker exec themselves, so this is
	// how the daemon knows they are open (ADR 0060).
	terminals atomic.Int64
}

// New returns the service.
func New(d Deps) *Service { return &Service{d: d} }

// AcquireTerminal takes a terminal's lease on a running session; it
// counts as attached until release is called, which the route does when
// its client goes away. A session that is not running is an error and
// takes nothing. release may be called more than once.
func (s *Service) AcquireTerminal(ctx context.Context, id string) (release func(), err error) {
	if _, err := s.d.Sessions.Exec(ctx, id); err != nil {
		return nil, mapErr(err)
	}
	s.terminals.Add(1)
	var once atomic.Bool
	return func() {
		if once.CompareAndSwap(false, true) {
			s.terminals.Add(-1)
		}
	}, nil
}

// Terminals returns how many attached terminals hold a lease: an
// automatic update waits for them to close.
func (s *Service) Terminals() int { return int(s.terminals.Load()) }

// Projects lists the known projects.
func (s *Service) Projects(ctx context.Context) ([]Project, error) {
	ps, err := s.d.Sessions.Projects(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]Project, 0, len(ps))
	for _, p := range ps {
		out = append(out, Project{ID: p.ID, Name: p.Name, RootPath: p.RootPath, Remote: p.Remote})
	}
	return out, nil
}

// List lists sessions; never nil.
func (s *Service) List(ctx context.Context, f ListFilter) ([]*Session, error) {
	out, err := s.d.Sessions.List(ctx, f)
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		out = []*Session{}
	}
	return out, nil
}

// Create starts a session; with ensure it reuses a running one for the
// same worktree.
func (s *Service) Create(ctx context.Context, req CreateRequest, ensure bool) (*Session, error) {
	if req.RepoPath == "" {
		return nil, &service.BadRequest{Msg: "repo_path is required"}
	}
	if ensure {
		return wrap(s.d.Sessions.Ensure(ctx, req))
	}
	return wrap(s.d.Sessions.Create(ctx, req))
}

// Get returns a session.
func (s *Service) Get(ctx context.Context, id string) (*Session, error) {
	return wrap(s.d.Sessions.Get(ctx, id))
}

// Exec returns what a client needs to exec into a session.
func (s *Service) Exec(ctx context.Context, id string) (*ExecInfo, error) {
	return wrap(s.d.Sessions.Exec(ctx, id))
}

// Stop stops a session.
func (s *Service) Stop(ctx context.Context, id string) (*Session, error) {
	return wrap(s.d.Sessions.Stop(ctx, id))
}

// Start starts a stopped session.
func (s *Service) Start(ctx context.Context, id string) (*Session, error) {
	return wrap(s.d.Sessions.Start(ctx, id))
}

// Push pushes a session's branch from the host.
func (s *Service) Push(ctx context.Context, id string, req PushRequest) (*PushResult, error) {
	return wrap(s.d.Sessions.Push(ctx, id, req))
}

// Remove removes a session, optionally keeping its worktree.
func (s *Service) Remove(ctx context.Context, id string, keepWorktree bool) error {
	return mapErr(s.d.Sessions.Remove(ctx, id, keepWorktree))
}

// Profiles lists the configured profiles by name.
func (s *Service) Profiles() []ProfileInfo {
	out := make([]ProfileInfo, 0, len(s.d.Config.Profiles))
	for name, p := range s.d.Config.Profiles {
		eg := p.Egress
		if eg == nil {
			eg = []string{}
		}
		out = append(out, ProfileInfo{Name: name, Agent: p.Agent, Image: p.Image, Egress: eg})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// BeginLogin prepares a profile's login: its image, network and seed, and
// a lease that keeps new sessions of the profile from starting while the
// login rewrites the seed they would use. EndLogin ends the lease.
func (s *Service) BeginLogin(ctx context.Context, name string, force bool) (*LoginInfo, error) {
	p, ok := s.d.Config.Profiles[name]
	if !ok {
		return nil, service.ErrNotFound
	}
	agent, err := creds.LookupAgent(p.Agent)
	if err != nil || len(agent.Login) == 0 {
		return nil, &service.BadRequest{Msg: "profile " + name + " has no agent to log in to"}
	}
	image, err := s.d.Images.Resolve(ctx, p.Image)
	if err != nil {
		return nil, err
	}
	att, err := s.d.Egress.Ensure(ctx, name, p.Egress)
	if err != nil {
		return nil, err
	}
	seed, err := s.d.Homes.EnsureSeed(name)
	if err != nil {
		return nil, err
	}
	if err := s.d.Sessions.BeginLogin(ctx, name, force); err != nil {
		return nil, mapErr(err)
	}
	return &LoginInfo{Profile: name, Image: image, SeedDir: seed, User: s.d.Sessions.User(), Command: agent.Login, Egress: att}, nil
}

// EndLogin ends a profile's login lease: its sessions may start.
func (s *Service) EndLogin(name string) { s.d.Sessions.EndLogin(name) }

func wrap[T any](v T, err error) (T, error) { return v, mapErr(err) }

// mapErr maps session errors to the service vocabulary.
func mapErr(err error) error {
	var inv *session.ErrInvalid
	var unavailable *session.ErrUnavailable
	var busy *session.ErrBusy
	var push *session.ErrPush
	var home *session.ErrHomeLayer
	switch {
	case err == nil:
		return nil
	case errors.As(err, &push):
		return &service.Upstream{Msg: push.Msg}
	case errors.As(err, &busy):
		return &service.Conflict{Msg: busy.Msg}
	case errors.As(err, &home):
		return &service.Conflict{Msg: home.Msg}
	case errors.Is(err, session.ErrNotFound):
		return service.ErrNotFound
	case errors.As(err, &inv):
		return &service.BadRequest{Msg: inv.Msg}
	case errors.As(err, &unavailable):
		return &service.Unavailable{Msg: unavailable.Msg}
	}
	return err
}
