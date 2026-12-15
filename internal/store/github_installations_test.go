package store

import (
	"context"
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
