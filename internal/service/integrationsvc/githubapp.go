package integrationsvc

import (
	"context"
	"errors"

	"icaro/internal/githubapp"
	"icaro/internal/service"
)

// The GitHub App setup types the routes serve (ADR 0041).
type (
	AppFlow      = githubapp.Flow
	AppInfo      = githubapp.AppInfo
	AppStatus    = githubapp.Status
	AppStartForm = githubapp.StartForm
	AppBegin     = githubapp.BeginRequest
)

// GitHubApps is the GitHub App setup the service drives.
type GitHubApps interface {
	Begin(ctx context.Context, req githubapp.BeginRequest) (*githubapp.Flow, error)
	Flow(ctx context.Context, id string) (*githubapp.Flow, error)
	Start(ctx context.Context, state string) (githubapp.StartForm, error)
	Complete(ctx context.Context, state, code string) (*githubapp.Flow, error)
	UseExisting(ctx context.Context, integration, appID, privateKey string) (*githubapp.AppInfo, error)
	Status(ctx context.Context, integration string) (*githubapp.Status, error)
}

// ErrSetupState is a setup page or redirect whose state is unknown, used
// or expired.
var ErrSetupState = errors.New("this GitHub App setup link is unknown, already used or expired; start again with icaro integration github-app create")

func (s *Service) apps() (GitHubApps, error) {
	if s.o.GitHubApps == nil {
		return nil, &service.Unavailable{Msg: "GitHub App setup needs the daemon's secret store"}
	}
	return s.o.GitHubApps, nil
}

// BeginGitHubApp starts the App Manifest flow for an integration.
func (s *Service) BeginGitHubApp(ctx context.Context, integration string, req AppBegin) (*AppFlow, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	req.Integration = integration
	return wrapApp(a.Begin(ctx, req))
}

// GitHubAppFlow returns a setup flow by id.
func (s *Service) GitHubAppFlow(ctx context.Context, id string) (*AppFlow, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	return wrapApp(a.Flow(ctx, id))
}

// GitHubAppStart returns the form the start page posts to GitHub.
func (s *Service) GitHubAppStart(ctx context.Context, state string) (AppStartForm, error) {
	a, err := s.apps()
	if err != nil {
		return AppStartForm{}, err
	}
	return wrapApp(a.Start(ctx, state))
}

// CompleteGitHubApp handles GitHub's redirect back to the daemon.
func (s *Service) CompleteGitHubApp(ctx context.Context, state, code string) (*AppFlow, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	f, err := a.Complete(ctx, state, code)
	if errors.Is(err, githubapp.ErrState) {
		return nil, ErrSetupState
	}
	return f, err
}

// UseGitHubApp stores an App made by hand, after GitHub accepts its key.
func (s *Service) UseGitHubApp(ctx context.Context, integration, appID, privateKey string) (*AppInfo, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	return wrapApp(a.UseExisting(ctx, integration, appID, privateKey))
}

// GitHubAppStatus reports an integration's auth mode, App and
// installations.
func (s *Service) GitHubAppStatus(ctx context.Context, integration string) (*AppStatus, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	return wrapApp(a.Status(ctx, integration))
}

func wrapApp[T any](v T, err error) (T, error) {
	switch {
	case err == nil:
		return v, nil
	case errors.Is(err, githubapp.ErrState):
		return v, ErrSetupState
	case errors.Is(err, githubapp.ErrNotFound):
		return v, service.ErrNotFound
	case errors.Is(err, githubapp.ErrInvalid):
		return v, &service.BadRequest{Msg: err.Error()}
	}
	return v, mapErr(err)
}
