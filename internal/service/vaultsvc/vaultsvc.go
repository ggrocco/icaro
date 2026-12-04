// Package vaultsvc is the service layer of the vault (ADR 0048, ADR 0045).
// No method returns a value: agents read values only through vault_get on
// their session's MCP server.
package vaultsvc

import (
	"context"
	"errors"

	"icaro/internal/service"
	"icaro/internal/vault"
)

// The types the vault routes serve.
type (
	Info        = vault.Info
	AuditRecord = vault.AuditRecord
	AuditFilter = vault.AuditFilter
)

// Vault is what the service needs of vault.Service.
type Vault interface {
	List(ctx context.Context, a vault.Actor) ([]Info, error)
	Set(ctx context.Context, a vault.Actor, e vault.Entry) error
	Delete(ctx context.Context, a vault.Actor, name string) error
	Grant(ctx context.Context, a vault.Actor, name, profile, project string) error
	Revoke(ctx context.Context, a vault.Actor, name, profile, project string) error
	Audit(ctx context.Context, f AuditFilter) ([]AuditRecord, error)
}

// Service serves the vault to API callers; principal names the caller on
// every audit row.
type Service struct{ v Vault }

// New returns the service over v.
func New(v Vault) *Service { return &Service{v: v} }

func actor(principal string) vault.Actor {
	if principal == "" {
		principal = "unknown"
	}
	return vault.Actor{Principal: principal}
}

// List lists every entry's metadata and grants.
func (s *Service) List(ctx context.Context, principal string) ([]Info, error) {
	return s.v.List(ctx, actor(principal))
}

// Set creates or replaces an entry.
func (s *Service) Set(ctx context.Context, principal, name, kind, url string, fields map[string]string) error {
	return mapErr(s.v.Set(ctx, actor(principal), vault.Entry{Name: name, Kind: kind, URL: url, Fields: fields}))
}

// Delete removes an entry and its grants.
func (s *Service) Delete(ctx context.Context, principal, name string) error {
	return mapErr(s.v.Delete(ctx, actor(principal), name))
}

// Grant adds a grant on an entry, or with add false removes it.
func (s *Service) Grant(ctx context.Context, principal, name, profile, project string, add bool) error {
	op := s.v.Revoke
	if add {
		op = s.v.Grant
	}
	return mapErr(op(ctx, actor(principal), name, profile, project))
}

// Audit returns audit rows, newest first.
func (s *Service) Audit(ctx context.Context, f AuditFilter) ([]AuditRecord, error) {
	return s.v.Audit(ctx, f)
}

func mapErr(err error) error {
	switch {
	case errors.Is(err, vault.ErrInvalid):
		return &service.BadRequest{Msg: err.Error()}
	case errors.Is(err, vault.ErrNotFound):
		return service.ErrNotFound
	}
	return err
}
