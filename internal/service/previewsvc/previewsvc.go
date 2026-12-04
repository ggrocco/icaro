// Package previewsvc is the service layer of previews (ADR 0045).
package previewsvc

import (
	"context"
	"errors"
	"io"

	"icaro/internal/preview"
	"icaro/internal/service"
	"icaro/internal/store"
)

// Instance is a recorded preview; LintResult is a compose lint.
type (
	Instance   = store.PreviewInstance
	LintResult = preview.LintResult
)

// Preview is the API view of a preview.
type Preview struct {
	*Instance
	Curl string `json:"curl,omitempty"`
}

// Manager is what the service needs of preview.Manager.
type Manager interface {
	List(ctx context.Context) ([]*Instance, error)
	Get(ctx context.Context, idOrPath string) (*Instance, error)
	Logs(ctx context.Context, idOrPath string, tail int, w io.Writer) error
	Add(ctx context.Context, req preview.AddRequest) (*Instance, error)
	Down(ctx context.Context, path string) (*Instance, error)
	Remove(ctx context.Context, path string) error
	Lint(ctx context.Context, path string) (*LintResult, error)
	Allow(ctx context.Context, path string, findingIDs []string, actor string) error
	CurlHint(p *Instance) string
}

// Service serves the previews.
type Service struct{ m Manager }

// New returns the service over m.
func New(m Manager) *Service { return &Service{m: m} }

func (s *Service) info(p *Instance) *Preview { return &Preview{Instance: p, Curl: s.m.CurlHint(p)} }

// List lists the previews.
func (s *Service) List(ctx context.Context) ([]*Preview, error) {
	list, err := s.m.List(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]*Preview, 0, len(list))
	for _, p := range list {
		out = append(out, s.info(p))
	}
	return out, nil
}

// Get returns a preview by id or worktree path.
func (s *Service) Get(ctx context.Context, idOrPath string) (*Preview, error) {
	p, err := s.m.Get(ctx, idOrPath)
	if err != nil {
		return nil, mapErr(err)
	}
	return s.info(p), nil
}

// Logs writes a preview's compose logs to w.
func (s *Service) Logs(ctx context.Context, idOrPath string, tail int, w io.Writer) error {
	return s.m.Logs(ctx, idOrPath, tail, w)
}

// Up starts (or restarts) the preview of a worktree and waits for it. A
// preview that failed to start is still a result: its status and error
// say why.
func (s *Service) Up(ctx context.Context, path string, force bool) (*Preview, error) {
	if err := requirePath(path); err != nil {
		return nil, err
	}
	p, err := s.m.Add(ctx, preview.AddRequest{Path: path, Wait: true, Force: force})
	if p == nil {
		return nil, mapErr(err)
	}
	return s.info(p), nil
}

// Down stops a worktree's preview.
func (s *Service) Down(ctx context.Context, path string) (*Preview, error) {
	if err := requirePath(path); err != nil {
		return nil, err
	}
	p, err := s.m.Down(ctx, path)
	if err != nil {
		return nil, mapErr(err)
	}
	return s.info(p), nil
}

// Remove tears a worktree's preview down and forgets it.
func (s *Service) Remove(ctx context.Context, path string) error {
	if err := requirePath(path); err != nil {
		return err
	}
	return mapErr(s.m.Remove(ctx, path))
}

// Lint lints a worktree's compose stack.
func (s *Service) Lint(ctx context.Context, path string) (*LintResult, error) {
	if err := requirePath(path); err != nil {
		return nil, err
	}
	res, err := s.m.Lint(ctx, path)
	return res, mapErr(err)
}

// Allow records lint findings as allowed for a worktree, on behalf of
// actor, and returns the new lint. Allowing weakens the lint, so it
// needs confirm.
func (s *Service) Allow(ctx context.Context, path string, findings []string, confirm bool, actor string) (*LintResult, error) {
	if path == "" || len(findings) == 0 {
		return nil, &service.BadRequest{Msg: "path and findings are required"}
	}
	if !confirm {
		return nil, &service.BadRequest{Msg: "allowing a compose-lint finding needs explicit confirmation (confirm: true / --yes)"}
	}
	if err := s.m.Allow(ctx, path, findings, actor); err != nil {
		return nil, mapErr(err)
	}
	return s.Lint(ctx, path)
}

func requirePath(path string) error {
	if path == "" {
		return &service.BadRequest{Msg: "path is required"}
	}
	return nil
}

// mapErr maps preview errors: the caller's mistakes are bad requests with
// their message, a failed compose command is upstream with compose's
// message, and anything else (a store failure, ...) passes through.
func mapErr(err error) error {
	var ce *preview.ComposeError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return service.ErrNotFound
	case errors.Is(err, preview.ErrInvalid):
		return &service.BadRequest{Msg: err.Error()}
	case errors.As(err, &ce):
		return &service.Upstream{Msg: ce.Error()}
	}
	return err
}
