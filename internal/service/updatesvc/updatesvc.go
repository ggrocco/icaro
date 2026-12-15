// Package updatesvc is the service layer of automatic updates (ADR 0060,
// ADR 0045): what GET /api/v1/update and its actions serve.
package updatesvc

import (
	"context"
	"errors"

	"icaro/internal/service"
	"icaro/internal/update"
)

// State is the daemon's knowledge of releases.
type State = update.State

// Install is how the running binary was installed.
type Install = update.Install

// Monitor is what the service needs of update.Monitor.
type Monitor interface {
	State(ctx context.Context) (State, error)
	Check(ctx context.Context) (State, error)
	Skip(ctx context.Context, version string) (State, error)
	Subscribe(ctx context.Context) (<-chan State, error)
}

// Installer is what the service needs of update.Installer.
type Installer interface {
	InstallNow(ctx context.Context) error
}

// Policy is the daemon's update settings as clients see them.
type Policy struct {
	Auto    string `json:"auto"`    // off, notify or install
	Channel string `json:"channel"` // stable or prerelease
	Checks  bool   `json:"checks"`  // whether the daemon asks the source
	Window  string `json:"window,omitempty"`
}

// Status is GET /api/v1/update.
type Status struct {
	State
	Policy  Policy  `json:"policy"`
	Install Install `json:"install"`
}

// Service serves the update state.
type Service struct {
	m         Monitor
	installer Installer
	policy    Policy
	install   Install
}

// New returns the service.
func New(m Monitor, policy Policy, install Install) *Service {
	return &Service{m: m, policy: policy, install: install}
}

// WithInstaller lets the service install releases (POST
// /api/v1/update/install).
func (s *Service) WithInstaller(in Installer) *Service {
	s.installer = in
	return s
}

// Install installs the newest known release now, without waiting for a
// quiet moment. It returns once the install has started: the daemon
// restarts when the new binary takes over. Nothing to install, or a
// binary the daemon may not replace, is a conflict.
func (s *Service) Install(ctx context.Context) (*Status, error) {
	if s.installer == nil {
		return nil, &service.Conflict{Msg: "this daemon cannot install updates"}
	}
	if err := s.installer.InstallNow(ctx); err != nil {
		if errors.Is(err, update.ErrNoInstall) {
			return nil, &service.Conflict{Msg: err.Error()}
		}
		return nil, mapErr(err)
	}
	return s.Status(ctx)
}

func (s *Service) status(st State) *Status {
	return &Status{State: st, Policy: s.policy, Install: s.install}
}

// Status returns the state with the policy and install mode.
func (s *Service) Status(ctx context.Context) (*Status, error) {
	st, err := s.m.State(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	return s.status(st), nil
}

// Check asks the release source now. With checks off it is a conflict; a
// source that cannot be reached is an upstream error.
func (s *Service) Check(ctx context.Context) (*Status, error) {
	st, err := s.m.Check(ctx)
	switch {
	case errors.Is(err, update.ErrChecksOff):
		return nil, &service.Conflict{Msg: err.Error()}
	case errors.Is(err, update.ErrStopped), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return nil, mapErr(err)
	case err != nil:
		return nil, &service.Upstream{Msg: "check for updates: " + err.Error()}
	}
	return s.status(st), nil
}

// Skip stops offering version; an empty version clears the skip.
func (s *Service) Skip(ctx context.Context, version string) (*Status, error) {
	st, err := s.m.Skip(ctx, version)
	if err != nil {
		if errors.Is(err, update.ErrStopped) || ctx.Err() != nil {
			return nil, mapErr(err)
		}
		return nil, &service.BadRequest{Msg: err.Error()}
	}
	return s.status(st), nil
}

// Watch returns the status now and then each time what clients see of it
// changes, until ctx ends.
func (s *Service) Watch(ctx context.Context) (<-chan *Status, error) {
	sub, err := s.m.Subscribe(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	first, err := s.Status(ctx)
	if err != nil {
		return nil, err
	}
	out := make(chan *Status, 1)
	out <- first
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case st, ok := <-sub:
				if !ok {
					return
				}
				select {
				case out <- s.status(st):
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

func mapErr(err error) error {
	if errors.Is(err, update.ErrStopped) {
		return &service.Unavailable{Msg: "the daemon is shutting down"}
	}
	return err
}
