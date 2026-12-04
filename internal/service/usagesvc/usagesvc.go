// Package usagesvc is the service layer of the usage report (ADR 0022):
// what GET /api/v1/usage serves (ADR 0045).
package usagesvc

import (
	"context"
	"errors"

	"icaro/internal/service"
	"icaro/internal/usage"
)

// Report is the usage report.
type Report = usage.Report

// Builder builds the report for a window ("Nd" or YYYY-MM-DD; empty
// means the default).
type Builder func(ctx context.Context, since string) (*Report, error)

// Service serves usage reports.
type Service struct{ build Builder }

// New returns the service over build.
func New(build Builder) *Service { return &Service{build: build} }

// Report builds the report for a window; a bad window is a bad request.
func (s *Service) Report(ctx context.Context, since string) (*Report, error) {
	rep, err := s.build(ctx, since)
	var bad *usage.BadOption
	if errors.As(err, &bad) {
		return nil, &service.BadRequest{Msg: bad.Msg}
	}
	return rep, err
}
