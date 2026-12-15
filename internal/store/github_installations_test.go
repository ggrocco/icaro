package store

import (
	"context"
	"errors"
	"testing"
)

func TestGitHubInstallations(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		if got, err := s.ListGitHubInstallations(ctx); err != nil || len(got) != 0 {
			t.Fatal(got, err)
		}
		in := &GitHubInstallation{ID: 9_007_199_254, Account: "acme", TargetType: "Organization", RepositorySelection: "selected"}
		if err := s.PutGitHubInstallation(ctx, in); err != nil {
			t.Fatal(err)
		}
		if err := s.PutGitHubInstallation(ctx, &GitHubInstallation{ID: 1, Account: "zed"}); err != nil {
			t.Fatal(err)
		}
		// A later event without the text fields keeps them.
		if err := s.PutGitHubInstallation(ctx, &GitHubInstallation{ID: in.ID, Suspended: true, Removed: true}); err != nil {
			t.Fatal(err)
		}
		got, err := s.ListGitHubInstallations(ctx)
		if err != nil || len(got) != 2 {
			t.Fatal(got, err)
		}
		g := got[1]
		if got[0].ID != 1 || g.ID != in.ID || g.Account != "acme" || g.TargetType != "Organization" || g.RepositorySelection != "selected" ||
			!g.Suspended || !g.Removed || g.UpdatedAt.IsZero() {
			t.Fatalf("%+v", g)
		}
		if err := s.PutGitHubInstallation(ctx, &GitHubInstallation{ID: in.ID, Account: "acme-renamed", RepositorySelection: "all"}); err != nil {
			t.Fatal(err)
		}
		got, _ = s.ListGitHubInstallations(ctx)
		if g := got[1]; g.Account != "acme-renamed" || g.RepositorySelection != "all" || g.TargetType != "Organization" || g.Suspended || g.Removed {
			t.Fatalf("%+v", g)
		}
	})
}

// One App per host: put replaces it, and another host has none.
func TestGitHubApps(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		if _, err := s.GetGitHubApp(ctx, "api.github.com"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		a := &GitHubApp{Host: "api.github.com", AppID: "12", Slug: "icaro-a", Owner: "acme", HTMLURL: "https://github.com/apps/icaro-a"}
		if err := s.PutGitHubApp(ctx, a); err != nil {
			t.Fatal(err)
		}
		if err := s.PutGitHubApp(ctx, &GitHubApp{Host: "api.github.com", AppID: "13", Slug: "icaro-b"}); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetGitHubApp(ctx, "api.github.com")
		if err != nil || got.AppID != "13" || got.Slug != "icaro-b" || got.Owner != "" || got.HTMLURL != "" || got.UpdatedAt.IsZero() {
			t.Fatalf("%+v %v", got, err)
		}
		if _, err := s.GetGitHubApp(ctx, "ghe.example.com"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	})
}
