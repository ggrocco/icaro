package integrationsvc

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"icaro/internal/githubapp"
	"icaro/internal/integration"
	"icaro/internal/service"
)

// fakeApps returns err from every call.
type fakeApps struct{ err error }

func (f fakeApps) Begin(_ context.Context, req githubapp.BeginRequest) (*githubapp.Flow, error) {
	return &githubapp.Flow{Integration: req.Integration}, f.err
}
func (f fakeApps) Flow(context.Context, string) (*githubapp.Flow, error) {
	return &githubapp.Flow{}, f.err
}
func (f fakeApps) Start(context.Context, string) (githubapp.StartForm, error) {
	return githubapp.StartForm{}, f.err
}
func (f fakeApps) Complete(context.Context, string, string) (*githubapp.Flow, error) {
	return &githubapp.Flow{Status: "failed"}, f.err
}
func (f fakeApps) UseExisting(context.Context, string, string, string) (*githubapp.AppInfo, error) {
	return &githubapp.AppInfo{}, f.err
}
func (f fakeApps) Status(context.Context, string) (*githubapp.Status, error) {
	return &githubapp.Status{}, f.err
}

// Setup errors map to the service vocabulary; the integration name comes
// from the route.
func TestGitHubAppErrors(t *testing.T) {
	ctx := context.Background()
	ok := New(Options{GitHubApps: fakeApps{}})
	if f, err := ok.BeginGitHubApp(ctx, "github", AppBegin{Integration: "other"}); err != nil || f.Integration != "github" {
		t.Fatalf("%+v %v", f, err)
	}
	for _, c := range []struct {
		err  error
		want func(error) bool
	}{
		{fmt.Errorf("%w: x", githubapp.ErrNotFound), func(e error) bool { return errors.Is(e, service.ErrNotFound) }},
		{fmt.Errorf("%w: x", integration.ErrNotFound), func(e error) bool { return errors.Is(e, service.ErrNotFound) }},
		{fmt.Errorf("%w: x", githubapp.ErrInvalid), func(e error) bool { var b *service.BadRequest; return errors.As(e, &b) }},
		{githubapp.ErrState, func(e error) bool { return errors.Is(e, ErrSetupState) }},
		{errors.New("boom"), func(e error) bool { return e.Error() == "boom" }},
	} {
		s := New(Options{GitHubApps: fakeApps{err: c.err}})
		errs := []error{}
		_, err := s.BeginGitHubApp(ctx, "github", AppBegin{})
		errs = append(errs, err)
		_, err = s.GitHubAppFlow(ctx, "x")
		errs = append(errs, err)
		_, err = s.GitHubAppStart(ctx, "x")
		errs = append(errs, err)
		_, err = s.UseGitHubApp(ctx, "github", "1", "k")
		errs = append(errs, err)
		_, err = s.GitHubAppStatus(ctx, "github")
		errs = append(errs, err)
		for i, e := range errs {
			if !c.want(e) {
				t.Fatalf("%v: call %d gave %v", c.err, i, e)
			}
		}
	}
	// Complete keeps the failed flow so the page can say why.
	s := New(Options{GitHubApps: fakeApps{err: errors.New("HTTP 422")}})
	if f, err := s.CompleteGitHubApp(ctx, "s", "c"); err == nil || f == nil || f.Status != "failed" {
		t.Fatalf("%+v %v", f, err)
	}
	s = New(Options{GitHubApps: fakeApps{err: githubapp.ErrState}})
	if f, err := s.CompleteGitHubApp(ctx, "s", "c"); !errors.Is(err, ErrSetupState) || f != nil {
		t.Fatalf("%+v %v", f, err)
	}
	none := New(Options{})
	var u *service.Unavailable
	for i, call := range []func() error{
		func() error { _, err := none.GitHubAppStart(ctx, "x"); return err },
		func() error { _, err := none.BeginGitHubApp(ctx, "github", AppBegin{}); return err },
		func() error { _, err := none.GitHubAppFlow(ctx, "x"); return err },
		func() error { _, err := none.UseGitHubApp(ctx, "github", "1", "k"); return err },
		func() error { _, err := none.GitHubAppStatus(ctx, "github"); return err },
	} {
		if err := call(); !errors.As(err, &u) {
			t.Fatal(i, err)
		}
	}
	if _, err := none.CompleteGitHubApp(ctx, "x", "y"); !errors.As(err, &u) {
		t.Fatal(err)
	}
}
