// Package botsvc is the service layer of bots (ADR 0051, ADR 0045). Only
// people manage bots: these methods are served on the authenticated API,
// never as agent tools.
package botsvc

import (
	"context"
	"errors"

	"icaro/internal/bots"
	"icaro/internal/service"
)

// The types the bot routes serve.
type (
	Bot           = bots.Bot
	CreateRequest = bots.CreateRequest
	UpdateRequest = bots.UpdateRequest
	LoginReset    = bots.LoginReset
)

// Bots is what the service needs of bots.Manager.
type Bots interface {
	Create(ctx context.Context, actor string, req bots.CreateRequest) (*bots.Bot, error)
	Get(ctx context.Context, ref string) (*bots.Bot, error)
	List(ctx context.Context, all bool) ([]bots.Bot, error)
	Update(ctx context.Context, ref string, req bots.UpdateRequest) (*bots.Bot, error)
	Pause(ctx context.Context, ref string) (*bots.Bot, error)
	Resume(ctx context.Context, ref string) (*bots.Bot, error)
	Archive(ctx context.Context, ref string) (*bots.Bot, error)
	Remove(ctx context.Context, ref string) error
	ResetLogin(ctx context.Context, ref string) (*bots.LoginReset, error)
}

// Actions are the status moves Move accepts.
const (
	ActionPause   = "pause"
	ActionResume  = "resume"
	ActionArchive = "archive"
)

// Service serves bots to API callers.
type Service struct{ b Bots }

// New returns the service over b.
func New(b Bots) *Service { return &Service{b: b} }

// Create creates a bot; principal names the caller.
func (s *Service) Create(ctx context.Context, principal string, req CreateRequest) (*Bot, error) {
	if principal == "" {
		principal = "unknown"
	}
	b, err := s.b.Create(ctx, principal, req)
	return b, mapErr(err)
}

// Get returns one bot by name or id.
func (s *Service) Get(ctx context.Context, ref string) (*Bot, error) {
	b, err := s.b.Get(ctx, ref)
	return b, mapErr(err)
}

// List returns bots by name; archived ones only with all.
func (s *Service) List(ctx context.Context, all bool) ([]Bot, error) {
	out, err := s.b.List(ctx, all)
	return out, mapErr(err)
}

// Update changes a bot's editable fields.
func (s *Service) Update(ctx context.Context, ref string, req UpdateRequest) (*Bot, error) {
	b, err := s.b.Update(ctx, ref, req)
	return b, mapErr(err)
}

// Move pauses, resumes or archives a bot.
func (s *Service) Move(ctx context.Context, ref, action string) (*Bot, error) {
	var op func(context.Context, string) (*bots.Bot, error)
	switch action {
	case ActionPause:
		op = s.b.Pause
	case ActionResume:
		op = s.b.Resume
	case ActionArchive:
		op = s.b.Archive
	default:
		return nil, &service.BadRequest{Msg: "unknown bot action " + action + " (pause, resume, archive)"}
	}
	b, err := op(ctx, ref)
	return b, mapErr(err)
}

// Remove deletes a bot with its files.
func (s *Service) Remove(ctx context.Context, ref string) error {
	return mapErr(s.b.Remove(ctx, ref))
}

// ResetLogin removes the agent's login from a bot's home layer.
func (s *Service) ResetLogin(ctx context.Context, ref string) (*LoginReset, error) {
	r, err := s.b.ResetLogin(ctx, ref)
	return r, mapErr(err)
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, bots.ErrInvalid):
		return &service.BadRequest{Msg: err.Error()}
	case errors.Is(err, bots.ErrNotFound):
		return service.ErrNotFound
	case errors.Is(err, bots.ErrConflict):
		return &service.Conflict{Msg: err.Error()}
	}
	return err
}
