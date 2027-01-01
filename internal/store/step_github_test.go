package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStepGitHubGrants(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		if _, err := s.GetStepGitHubGrant(ctx, "nope"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		g := &StepGitHubGrant{ID: "g1", RunID: "r1", StepID: "push", Attempt: 2, Profile: "workflow", TokenHash: "h",
			Repositories: []string{"acme/app"}, Push: []string{"icaro/issue-7", "icaro/x-*"}, Permissions: map[string]string{"contents": "write"}, Installation: 7}
		if err := s.PutStepGitHubGrant(ctx, g); err != nil {
			t.Fatal(err)
		}
		other := &StepGitHubGrant{ID: "g2", RunID: "r2", StepID: "x", Attempt: 1, Profile: "workflow", TokenHash: "h2",
			Repositories: []string{"acme/b"}, Permissions: map[string]string{}}
		if err := s.PutStepGitHubGrant(ctx, other); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetStepGitHubGrant(ctx, "g1")
		if err != nil || got.StepID != "push" || got.Attempt != 2 || got.Repositories[0] != "acme/app" || got.Permissions["contents"] != "write" || got.Installation != 7 || got.CreatedAt.IsZero() ||
			len(got.Push) != 2 || got.Push[1] != "icaro/x-*" {
			t.Fatalf("%+v %v", got, err)
		}
		all, err := s.ListStepGitHubGrants(ctx, "")
		if err != nil || len(all) != 2 {
			t.Fatal(all, err)
		}
		mine, err := s.ListStepGitHubGrants(ctx, "r2")
		if err != nil || len(mine) != 1 || mine[0].ID != "g2" || mine[0].Push != nil {
			t.Fatal(mine, err)
		}
		exp := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
		for _, tok := range []*StepGitHubToken{
			{GrantID: "g1", Repository: "acme/app", Sealed: "old", ExpiresAt: exp},
			{GrantID: "g1", Repository: "acme/app", Sealed: "new", ExpiresAt: exp},
			{GrantID: "g1", Repository: "acme/lib", Sealed: "x", ExpiresAt: exp},
			{GrantID: "g1", Repository: "acme/app", Scope: TokenScopeAPI, Sealed: "api", ExpiresAt: exp},
		} {
			if err := s.PutStepGitHubToken(ctx, tok); err != nil {
				t.Fatal(err)
			}
		}
		toks, err := s.StepGitHubTokens(ctx, "g1")
		if err != nil || len(toks) != 3 || toks[0].Sealed != "new" || !toks[0].ExpiresAt.Equal(exp) ||
			toks[1].Scope != TokenScopeAPI || toks[1].Sealed != "api" || toks[0].Scope != "" {
			t.Fatal(toks, err)
		}
		// Concurrent mints settle on one token without a lock.
		tok := &StepGitHubToken{GrantID: "g2", Repository: "acme/b", Sealed: "first", ExpiresAt: exp}
		if won, err := s.InsertStepGitHubToken(ctx, tok); err != nil || !won {
			t.Fatal(won, err)
		}
		tok.Sealed = "second"
		if won, err := s.InsertStepGitHubToken(ctx, tok); err != nil || won {
			t.Fatal("the second insert loses:", won, err)
		}
		if gone, err := s.DeleteStepGitHubToken(ctx, tok); err != nil || gone {
			t.Fatal("only the sealed token in place is deleted:", gone, err)
		}
		tok.Sealed = "first"
		if gone, err := s.DeleteStepGitHubToken(ctx, &StepGitHubToken{GrantID: "g2", Repository: "acme/b", Scope: TokenScopeAPI, Sealed: "first"}); err != nil || gone {
			t.Fatal("another scope's token is not this one:", gone, err)
		}
		if gone, err := s.DeleteStepGitHubToken(ctx, tok); err != nil || !gone {
			t.Fatal(gone, err)
		}
		if won, err := s.InsertStepGitHubToken(ctx, tok); err != nil || !won {
			t.Fatal("free again:", won, err)
		}
		if err := s.DeleteStepGitHubGrant(ctx, "g1"); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteStepGitHubGrant(ctx, "g1"); err != nil {
			t.Fatal("deleting twice is fine:", err)
		}
		if toks, _ := s.StepGitHubTokens(ctx, "g1"); len(toks) != 0 {
			t.Fatal("tokens go with the grant")
		}
		if _, err := s.GetStepGitHubGrant(ctx, "g1"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	})
}

func TestStepGitHubErrors(t *testing.T) {
	s := sqliteStore(t)
	_ = s.Close()
	ctx := context.Background()
	if _, err := s.GetStepGitHubGrant(ctx, "x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatal("closed store")
	}
	if err := s.PutStepGitHubToken(ctx, &StepGitHubToken{}); err == nil {
		t.Fatal("closed store")
	}
	if err := s.PutStepGitHubGrant(ctx, &StepGitHubGrant{}); err == nil {
		t.Fatal("closed store")
	}
	if _, err := s.ListStepGitHubGrants(ctx, ""); err == nil {
		t.Fatal("closed store")
	}
	if err := s.DeleteStepGitHubGrant(ctx, "x"); err == nil {
		t.Fatal("closed store")
	}
	if _, err := s.StepGitHubTokens(ctx, "x"); err == nil {
		t.Fatal("closed store")
	}
	if _, err := s.InsertStepGitHubToken(ctx, &StepGitHubToken{}); err == nil {
		t.Fatal("closed store")
	}
	if _, err := s.DeleteStepGitHubToken(ctx, &StepGitHubToken{}); err == nil {
		t.Fatal("closed store")
	}
}

func TestStepGitHubCorruptRows(t *testing.T) {
	s := sqliteStore(t)
	ctx := context.Background()
	for i, cols := range [][3]string{{"not json", "{}", "[]"}, {"[]", "not json", "[]"}, {"[]", "{}", "not json"}} {
		id := string(rune('a' + i))
		if err := s.PutStepGitHubGrant(ctx, &StepGitHubGrant{ID: id, RunID: "r"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.exec(ctx, `UPDATE step_github_grants SET repositories = ?, permissions = ?, push = ? WHERE id = ?`, cols[0], cols[1], cols[2], id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetStepGitHubGrant(ctx, id); err == nil {
			t.Fatal("corrupt", cols)
		}
	}
	if _, err := s.ListStepGitHubGrants(ctx, "r"); err == nil {
		t.Fatal("a corrupt row fails the list")
	}
}
