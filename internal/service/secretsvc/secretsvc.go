// Package secretsvc is the service layer of the secret store (ADR 0045).
package secretsvc

import (
	"context"
	"errors"

	"icaro/internal/secrets"
	"icaro/internal/service"
)

// Info describes a secret without its value.
type Info = secrets.Info

// Store is what the service needs of secrets.Store.
type Store interface {
	List(ctx context.Context) ([]Info, error)
	Set(ctx context.Context, name, value string, hosts []string) error
	Delete(ctx context.Context, name string) error
}

// Service serves the secrets.
type Service struct{ st Store }

// New returns the service over st.
func New(st Store) *Service { return &Service{st: st} }

// List lists the secrets without their values.
func (s *Service) List(ctx context.Context) ([]Info, error) { return s.st.List(ctx) }

// Set stores a secret; a refusal is the caller's to fix.
func (s *Service) Set(ctx context.Context, name, value string, hosts []string) error {
	if err := s.st.Set(ctx, name, value, hosts); err != nil {
		return &service.BadRequest{Msg: err.Error()}
	}
	return nil
}

// Delete removes a secret.
func (s *Service) Delete(ctx context.Context, name string) error {
	err := s.st.Delete(ctx, name)
	if errors.Is(err, secrets.ErrNotFound) {
		return service.ErrNotFound
	}
	return err
}
