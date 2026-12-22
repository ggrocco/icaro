package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestIdentityRows(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		seedAccount(t, s)
		if err := s.CreateUser(ctx, &UserRow{ID: "u2", Name: "b", Scope: ScopeRead, Status: UserActive, Handle: "h2"}, nil); err != nil {
			t.Fatal(err)
		}
		exp := Now().Add(time.Hour)
		sess := func(id, user string) *UISessionRow {
			return &UISessionRow{ID: id, Kind: UISession, Name: "a", Scope: ScopeRead, UserID: user, Method: "oidc:okta", ExpiresAt: exp}
		}
		if err := s.LinkIdentity(ctx, &IdentityRow{ID: "i1", UserID: "u1", Provider: "okta", Email: "a@x.com"}); err != nil {
			t.Fatal(err)
		}
		// One link per user and provider; one user per email at a provider.
		for _, r := range []*IdentityRow{
			{ID: "i2", UserID: "u1", Provider: "okta", Email: "other@x.com"},
			{ID: "i3", UserID: "u2", Provider: "okta", Email: "a@x.com"},
		} {
			if err := s.LinkIdentity(ctx, r); !errors.Is(err, ErrConflict) {
				t.Fatalf("%+v: %v", r, err)
			}
		}
		if err := s.LinkIdentity(ctx, &IdentityRow{ID: "i4", UserID: "u2", Provider: "okta", Email: "b@x.com"}); err != nil {
			t.Fatal(err)
		}
		if err := s.LinkIdentity(ctx, &IdentityRow{ID: "i5", UserID: "u1", Provider: "entra", Email: "a@x.com"}); err != nil {
			t.Fatal(err)
		}
		l, err := s.ListIdentities(ctx, "u1")
		if err != nil || len(l) != 3 || l[0].Provider != "entra" || l[2].Provider != "okta" || l[2].Subject != "" || l[2].LastUsedAt != nil {
			t.Fatal(l, err)
		}

		// Unbound: found by email. Bound: found by subject only.
		r, err := s.FindIdentity(ctx, "okta", "sub-a", "a@x.com")
		if err != nil || r.ID != "i1" {
			t.Fatal(r, err)
		}
		if _, err := s.FindIdentity(ctx, "okta", "sub-a", ""); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if err := s.IdentitySignIn(ctx, "i1", "sub-a", nil, sess("s1", "u1")); err != nil {
			t.Fatal(err)
		}
		if r, err := s.FindIdentity(ctx, "okta", "sub-a", "changed@x.com"); err != nil || r.ID != "i1" || r.Subject != "sub-a" || r.LastUsedAt == nil {
			t.Fatal(r, err)
		}
		if _, err := s.FindIdentity(ctx, "okta", "sub-z", "a@x.com"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a bound email still matched: %v", err)
		}
		// The same subject signs in again; another subject cannot take the link.
		if err := s.IdentitySignIn(ctx, "i1", "sub-a", nil, sess("s2", "u1")); err != nil {
			t.Fatal(err)
		}
		if err := s.IdentitySignIn(ctx, "i1", "sub-b", nil, sess("s3", "u1")); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		// One subject cannot be bound to two links at a provider.
		if err := s.IdentitySignIn(ctx, "i4", "sub-a", nil, sess("s4", "u2")); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		if _, err := s.GetUISession(ctx, "s4", UISession); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a refused sign-in opened a session: %v", err)
		}
		// A step-up records the passkey by compare-and-set, all or nothing.
		if err := s.IdentitySignIn(ctx, "i5", "sub-e", &PasskeyUse{ID: "pk1", OldCount: 7, NewCount: 8}, sess("s5", "u1")); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		if r, _ := s.FindIdentity(ctx, "entra", "sub-e", ""); r != nil {
			t.Fatal("a failed step-up bound the subject")
		}
		if err := s.IdentitySignIn(ctx, "i5", "sub-e", &PasskeyUse{ID: "pk1", OldCount: 0, NewCount: 8}, sess("s5", "u1")); err != nil {
			t.Fatal(err)
		}
		if pk, _ := s.GetPasskey(ctx, "pk1"); pk.SignCount != 8 {
			t.Fatal(pk)
		}
		// Unlinking ends the sessions that link opened, and only those.
		if err := s.UnlinkIdentity(ctx, "u1", "okta"); err != nil {
			t.Fatal(err)
		}
		for id, alive := range map[string]bool{"s1": false, "s2": false, "s0": true} {
			if _, err := s.GetUISession(ctx, id, UISession); (err == nil) != alive {
				t.Errorf("session %s: %v", id, err)
			}
		}
		if err := s.UnlinkIdentity(ctx, "u1", "okta"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if err := s.IdentitySignIn(ctx, "i1", "sub-a", nil, sess("s6", "u1")); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		// Deleting the user removes their links.
		if err := s.DeleteUser(ctx, "u1"); err != nil {
			t.Fatal(err)
		}
		if l, _ := s.ListIdentities(ctx, "u1"); len(l) != 0 {
			t.Fatal(l)
		}
	})
}
