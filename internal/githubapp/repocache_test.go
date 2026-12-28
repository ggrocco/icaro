package githubapp

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"icaro/internal/integration"
)

type tokenFunc func(context.Context, integration.AppTokenRequest) (string, error)

func (f tokenFunc) ReadToken(ctx context.Context, r integration.AppTokenRequest) (string, error) {
	return f(ctx, r)
}

func TestRepoAuth(t *testing.T) {
	var got integration.AppTokenRequest
	a := &RepoAuth{
		Tokens: tokenFunc(func(_ context.Context, r integration.AppTokenRequest) (string, error) {
			got = r
			if r.Repository == "acme/gone" {
				return "", errors.New("not installed")
			}
			return "ghs_read", nil
		}),
		Targets: targets{t: integration.AppTarget{APIBase: "https://api.github.com", WebBase: "https://github.com", Host: "api.github.com"}},
	}
	ctx := context.Background()
	h, err := a.FetchHeader(ctx, "https://GitHub.com/acme/app.git")
	want := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_read"))
	if err != nil || h != want || got.Repository != "acme/app" || got.Permissions["contents"] != "read" || len(got.Permissions) != 2 || got.Integration != "github" || got.Host != "api.github.com" {
		t.Fatal(h, err, got)
	}
	for _, src := range []string{"/srv/repo.git", "git@github.com:acme/app.git", "http://github.com/acme/app", "https://gitlab.com/acme/app", "ssh://github.com/acme/app"} {
		if h, err := a.FetchHeader(ctx, src); h != "" || err != nil {
			t.Errorf("%s is not ours: %q %v", src, h, err)
		}
	}
	for _, src := range []string{"https://x:y@github.com/acme/app", "https://github.com/acme/app?x=1", "https://github.com/acme", "https://github.com/acme/app/tree/main", "https://github.com/acme/.hidden", "https://github.com/acme/a%2Fb"} {
		if h, err := a.FetchHeader(ctx, src); h != "" || err == nil {
			t.Errorf("%s: %q %v", src, h, err)
		} else if strings.Contains(err.Error(), "y@") {
			t.Errorf("the password is redacted: %v", err)
		}
	}
	if _, err := a.FetchHeader(ctx, "https://github.com/acme/gone"); err == nil || !strings.Contains(err.Error(), "acme/gone") {
		t.Fatal(err)
	}
	// GitHub Enterprise Server under a path.
	a.Targets = targets{t: integration.AppTarget{APIBase: "https://ghe.example/api/v3", WebBase: "https://ghe.example/git"}}
	if h, err := a.FetchHeader(ctx, "https://ghe.example/git/acme/app"); err != nil || h == "" || got.Host != "ghe.example" {
		t.Fatal(h, err, got)
	}
	a.Targets = targets{t: integration.AppTarget{WebBase: "::"}}
	if h, err := a.FetchHeader(ctx, "https://github.com/acme/app"); h != "" || err != nil {
		t.Fatal(h, err)
	}
	a.Targets = targets{err: errors.New("no github")}
	if h, err := a.FetchHeader(ctx, "https://github.com/acme/app"); h != "" || err != nil {
		t.Fatal(h, err)
	}
}
