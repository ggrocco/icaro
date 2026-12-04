// Package hostsvc is the service layer of remote hosts (ADR 0034): the
// daemons this one signs in to and lists workflows from (ADR 0045).
package hostsvc

import (
	"context"
	"errors"
	"fmt"

	"icaro/internal/hosts"
	"icaro/internal/service"
)

// The types the host routes serve.
type (
	Host    = hosts.Host
	Login   = hosts.Login
	Listing = hosts.Listing
)

// Registry is what the service needs of hosts.Registry.
type Registry interface {
	List(ctx context.Context) ([]Host, error)
	Login(ctx context.Context, in Login) (*Host, error)
	Logout(ctx context.Context, alias string) error
	Workflows(ctx context.Context, alias string) (*Listing, error)
}

// Service serves the remote hosts.
type Service struct{ reg Registry }

// New returns the service over reg.
func New(reg Registry) *Service { return &Service{reg: reg} }

// List returns the signed-in hosts.
func (s *Service) List(ctx context.Context) ([]Host, error) { return wrap(s.reg.List(ctx)) }

// Login signs in to a host.
func (s *Service) Login(ctx context.Context, in Login) (*Host, error) {
	return wrap(s.reg.Login(ctx, in))
}

// Logout forgets a host.
func (s *Service) Logout(ctx context.Context, alias string) error {
	return mapErr(s.reg.Logout(ctx, alias))
}

// Workflows lists the workflows of every host, or of one.
func (s *Service) Workflows(ctx context.Context, alias string) (*Listing, error) {
	return wrap(s.reg.Workflows(ctx, alias))
}

func wrap[T any](v T, err error) (T, error) { return v, mapErr(err) }

// mapErr maps host errors: a bad request or a refused token is the
// caller's to fix, an unreachable host is upstream.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, hosts.ErrNotFound):
		return fmt.Errorf("%w: %s", service.ErrNotFound, err.Error())
	case errors.Is(err, hosts.ErrInvalid), errors.Is(err, hosts.ErrRefused):
		return &service.BadRequest{Msg: err.Error()}
	case errors.Is(err, hosts.ErrUnreachable):
		return &service.Upstream{Msg: err.Error()}
	}
	return err
}
