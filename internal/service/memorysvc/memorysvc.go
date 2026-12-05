// Package memorysvc is the service layer of shared project memory for
// clients outside a session: the REST fallback of the memory MCP tools
// (architecture §8, ADR 0045).
package memorysvc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"icaro/internal/memory"
	"icaro/internal/project"
	"icaro/internal/service"
)

// The requests and results of the memory routes.
type (
	Memory        = memory.Memory
	Provenance    = memory.Provenance
	QueryResponse = memory.QueryResponse
	ImportReport  = memory.ImportReport
	IngestReport  = memory.IngestReport
	WriteRequest  = memory.RESTWrite
	AcceptRequest = memory.RESTAccept
	IngestRequest = memory.RESTIngest
	ImportRequest = memory.RESTImport
)

// IngestResult is an ingest's report and the project it went to.
type IngestResult struct {
	Project string        `json:"project"`
	Report  *IngestReport `json:"report"`
}

// QueryParams are a query's filters as a client sends them.
type QueryParams struct {
	Text, Branch, Agent, Source, Status string
	// Kinds is a comma-separated list; Since an RFC 3339 time.
	Kinds, Since string
	Limit        int
	// IncludeSuperseded is a boolean ("true"); empty means false.
	IncludeSuperseded string
}

// Engine is what the service needs of memory.Engine.
type Engine interface {
	Write(ctx context.Context, scope memory.Scope, req memory.WriteRequest) (*Memory, error)
	Query(ctx context.Context, scope memory.Scope, q memory.Query) ([]*Memory, error)
	PendingHandoffs(ctx context.Context, scope memory.Scope, branch string) ([]*Memory, error)
	Provenance(ctx context.Context, scope memory.Scope, id string) (*Provenance, error)
	AcceptHandoff(ctx context.Context, scope memory.Scope, id string) (*Memory, error)
	Ingest(ctx context.Context, scope memory.Scope, root string, opts memory.IngestOptions) (*IngestReport, error)
	Import(ctx context.Context, scope memory.Scope, format string, data []byte) (*ImportReport, error)
}

// Service serves project memory.
type Service struct {
	eng Engine
	now func() time.Time
}

// New returns the service over eng.
func New(eng Engine) *Service { return &Service{eng: eng, now: time.Now} }

var projectIDRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// ValidProjectID reports whether id can name a project.
func ValidProjectID(id string) bool { return projectIDRe.MatchString(id) }

// scopeOf builds the scope of a request; the project is mandatory.
func scopeOf(project, branch, worktree, agent, sessionID string) (memory.Scope, error) {
	if !ValidProjectID(project) {
		return memory.Scope{}, &service.BadRequest{Msg: "project is required (a project id, see `icaro memory project`)"}
	}
	return memory.Scope{ProjectID: project, Branch: branch, Worktree: worktree, Agent: agent, SessionID: sessionID, Origin: memory.OriginAPI}, nil
}

// Write stores a memory. A write from the CLI is recorded as such.
func (s *Service) Write(ctx context.Context, in WriteRequest) (*Memory, error) {
	scope, err := scopeOf(in.Project, in.Branch, in.Worktree, in.Agent, in.SessionID)
	if err != nil {
		return nil, err
	}
	if in.Origin == memory.OriginCLI {
		scope.Origin = memory.OriginCLI
	}
	return wrap(s.eng.Write(ctx, scope, memory.WriteRequest{
		Kind: in.Kind, Title: in.Title, Body: in.Body, Source: in.Source, SourceLine: in.SourceLine,
		TTL: time.Duration(in.TTLSeconds) * time.Second, Supersedes: in.Supersedes, Metadata: in.Metadata,
	}))
}

// Query searches a project's memories.
func (s *Service) Query(ctx context.Context, project string, p QueryParams) (*QueryResponse, error) {
	scope, err := scopeOf(project, "", "", "", "")
	if err != nil {
		return nil, err
	}
	q := memory.Query{Text: p.Text, Branch: p.Branch, Agent: p.Agent, SourcePrefix: p.Source, Status: p.Status, Limit: p.Limit}
	for _, k := range strings.Split(p.Kinds, ",") {
		if k = strings.TrimSpace(k); k != "" {
			q.Kinds = append(q.Kinds, k)
		}
	}
	if p.Since != "" {
		t, err := time.Parse(time.RFC3339, p.Since)
		if err != nil {
			return nil, &service.BadRequest{Msg: "since must be RFC 3339"}
		}
		q.Since = &t
	}
	if p.IncludeSuperseded != "" {
		inc, err := strconv.ParseBool(p.IncludeSuperseded)
		if err != nil {
			return nil, &service.BadRequest{Msg: "include_superseded must be true or false"}
		}
		q.IncludeSuperseded = inc
	}
	res, err := s.eng.Query(ctx, scope, q)
	if err != nil {
		return nil, mapErr(err)
	}
	return s.response(scope, res), nil
}

// Handoffs lists a project's pending handoffs, for a branch or all.
func (s *Service) Handoffs(ctx context.Context, project, branch string) (*QueryResponse, error) {
	scope, err := scopeOf(project, "", "", "", "")
	if err != nil {
		return nil, err
	}
	res, err := s.eng.PendingHandoffs(ctx, scope, branch)
	if err != nil {
		return nil, mapErr(err)
	}
	return s.response(scope, res), nil
}

func (s *Service) response(scope memory.Scope, res []*Memory) *QueryResponse {
	return &QueryResponse{Scope: memory.Scope{ProjectID: scope.ProjectID}, Count: len(res), Results: res, Timestamp: s.now().UTC()}
}

// Provenance returns where a memory came from.
func (s *Service) Provenance(ctx context.Context, project, id string) (*Provenance, error) {
	scope, err := scopeOf(project, "", "", "", "")
	if err != nil {
		return nil, err
	}
	return wrap(s.eng.Provenance(ctx, scope, id))
}

// Accept accepts a handoff on behalf of the CLI.
func (s *Service) Accept(ctx context.Context, id string, in AcceptRequest) (*Memory, error) {
	scope, err := scopeOf(in.Project, "", "", in.Agent, in.SessionID)
	if err != nil {
		return nil, err
	}
	scope.Origin = memory.OriginCLI
	return wrap(s.eng.AcceptHandoff(ctx, scope, id))
}

// Ingest indexes a repository's docs (and optionally commits) into its
// project, or into the one the request names.
func (s *Service) Ingest(ctx context.Context, in IngestRequest) (*IngestResult, error) {
	if in.Path == "" {
		return nil, &service.BadRequest{Msg: "path is required"}
	}
	if in.Project == "" {
		id, err := project.IDForPath(in.Path)
		if err != nil {
			return nil, &service.BadRequest{Msg: err.Error()}
		}
		in.Project = id
	}
	scope, err := scopeOf(in.Project, "", "", "", "")
	if err != nil {
		return nil, err
	}
	scope.Origin = memory.OriginIngest
	rep, err := s.eng.Ingest(ctx, scope, in.Path, memory.IngestOptions{Commits: in.Commits})
	if err != nil {
		return nil, mapErr(err)
	}
	return &IngestResult{Project: in.Project, Report: rep}, nil
}

// Import loads another tool's export into a project.
func (s *Service) Import(ctx context.Context, in ImportRequest) (*ImportReport, error) {
	scope, err := scopeOf(in.Project, "", "", "", "")
	if err != nil {
		return nil, err
	}
	return wrap(s.eng.Import(ctx, scope, in.Format, []byte(in.Data)))
}

func wrap[T any](v T, err error) (T, error) { return v, mapErr(err) }

// mapErr maps memory errors to the service vocabulary.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, memory.ErrNotFound):
		return fmt.Errorf("%w: %s", service.ErrNotFound, err.Error())
	case errors.Is(err, memory.ErrConflict), errors.Is(err, memory.ErrInvalid):
		return &service.BadRequest{Msg: err.Error()}
	}
	return err
}
