package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAccountRows(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		defer func() { Now = time.Now }()
		Now = func() time.Time { return t0 }
		exp := t0.Add(time.Hour)

		u := &UserRow{ID: "u1", Name: "alice", DisplayName: "Alice", Scope: ScopeAdmin, Status: UserPending, Handle: "h1"}
		if err := s.CreateUser(ctx, u, &UserCodeRow{ID: "enroll1", UserID: "u1", Kind: CodeEnroll, ExpiresAt: &exp}); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateUser(ctx, &UserRow{ID: "u2", Name: "alice", Scope: ScopeRead, Status: UserPending, Handle: "h2"}, nil); !errors.Is(err, ErrConflict) {
			t.Fatalf("duplicate name: %v", err)
		}
		if err := s.CreateUser(ctx, &UserRow{ID: "u2", Name: "bob", Scope: ScopeRead, Status: UserPending, Handle: "h2"}, nil); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetUser(ctx, "alice")
		if err != nil || got.ID != "u1" || got.DisplayName != "Alice" || got.Status != UserPending || !got.CreatedAt.Equal(t0) || got.LastLoginAt != nil {
			t.Fatalf("get: %+v %v", got, err)
		}
		if _, err := s.GetUser(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		list, err := s.ListUsers(ctx)
		if err != nil || len(list) != 2 || list[0].Name != "alice" {
			t.Fatalf("list: %v %v", list, err)
		}
		if c, err := s.GetUserCode(ctx, "enroll1", CodeEnroll); err != nil || c.UserID != "u1" || c.ExpiresAt == nil {
			t.Fatalf("code: %+v %v", c, err)
		}

		// Activation is all or nothing.
		sess := &UISessionRow{ID: "s1", Kind: UISession, Name: "alice", Scope: ScopeAdmin, UserID: "u1", Method: "passkey", ExpiresAt: exp}
		act := &Activation{
			UserID: "u1", EnrollCode: "enroll1",
			Passkey:  &PasskeyRow{ID: "pk1", UserID: "u1", Name: "Laptop", PublicKey: []byte{1}, Alg: -7, SignCount: 1, BackupEligible: true, Transports: "internal"},
			TOTP:     &TOTPRow{UserID: "u1", SecretCT: []byte{9}, LastStep: 100},
			Recovery: []string{"r1", "r2"},
			Session:  sess,
		}
		if err := s.ActivateUser(ctx, &Activation{UserID: "u1", EnrollCode: "wrong"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("wrong code: %v", err)
		}
		if err := s.ActivateUser(ctx, act); err != nil {
			t.Fatal(err)
		}
		if err := s.ActivateUser(ctx, act); !errors.Is(err, ErrNotFound) {
			t.Fatalf("second activation: %v", err)
		}
		got, _ = s.GetUserByID(ctx, "u1")
		if got.Status != UserActive || got.LastLoginAt == nil {
			t.Fatalf("activated: %+v", got)
		}
		r, err := s.GetUISession(ctx, "s1", UISession)
		if err != nil || r.UserID != "u1" || r.Method != "passkey" {
			t.Fatalf("session: %+v %v", r, err)
		}
		if n, _ := s.CountUserCodes(ctx, "u1", CodeRecovery); n != 2 {
			t.Fatalf("recovery codes: %d", n)
		}
		pk, err := s.GetPasskey(ctx, "pk1")
		if err != nil || pk.UserID != "u1" || !pk.BackupEligible || pk.BackupState || pk.Transports != "internal" || pk.Alg != -7 {
			t.Fatalf("passkey: %+v %v", pk, err)
		}

		// A pending user (bob) cannot be activated with someone else's code.
		if err := s.ActivateUser(ctx, &Activation{UserID: "u2", EnrollCode: "enroll1"}); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		// A user no longer pending writes nothing even with a valid code.
		exp2 := t0.Add(time.Hour)
		_ = s.CreateUserCode(ctx, &UserCodeRow{ID: "enroll2", UserID: "u1", Kind: CodeEnroll, ExpiresAt: &exp2})
		act.EnrollCode, act.Passkey = "enroll2", &PasskeyRow{ID: "pk-x", UserID: "u1", Name: "x", PublicKey: []byte{1}}
		if err := s.ActivateUser(ctx, act); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if _, err := s.GetUserCode(ctx, "enroll2", CodeEnroll); err != nil {
			t.Fatal("rolled-back activation must keep the code")
		}

		// Passkeys.
		if err := s.AddPasskey(ctx, &PasskeyRow{ID: "pk1", UserID: "u1", Name: "dup", PublicKey: []byte{1}}); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		Now = func() time.Time { return t0.Add(time.Second) }
		if err := s.AddPasskey(ctx, &PasskeyRow{ID: "pk2", UserID: "u1", Name: "Phone", PublicKey: []byte{2}}); err != nil {
			t.Fatal(err)
		}
		pks, err := s.ListPasskeys(ctx, "u1")
		if err != nil || len(pks) != 2 || pks[0].ID != "pk1" {
			t.Fatalf("passkeys: %v %v", pks, err)
		}
		if err := s.PasskeySignIn(ctx, "pk1", 5, 6, false, &UISessionRow{ID: "s2", Kind: UISession, UserID: "u1"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale count: %v", err)
		}
		if err := s.PasskeySignIn(ctx, "pk1", 1, 2, true, &UISessionRow{ID: "s2", Kind: UISession, Name: "alice", Scope: ScopeAdmin, UserID: "u1", Method: "passkey", ExpiresAt: exp}); err != nil {
			t.Fatal(err)
		}
		pk, _ = s.GetPasskey(ctx, "pk1")
		if pk.SignCount != 2 || !pk.BackupState || pk.LastUsedAt == nil {
			t.Fatalf("after use: %+v", pk)
		}
		if err := s.DeletePasskey(ctx, "u2", "pk1"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("other user's passkey: %v", err)
		}
		if err := s.DeletePasskey(ctx, "u1", "pk2"); err != nil {
			t.Fatal(err)
		}
		if err := s.DeletePasskey(ctx, "u1", "pk1"); !errors.Is(err, ErrLastPasskey) {
			t.Fatalf("last passkey: %v", err)
		}
		if _, err := s.GetPasskey(ctx, "pk1"); err != nil {
			t.Fatal("last passkey must survive")
		}

		// Lockout.
		for i := range 2 {
			locked, err := s.RecordLoginFailure(ctx, "u1", 3, 15*time.Minute)
			if err != nil || locked {
				t.Fatalf("failure %d: %v %v", i, locked, err)
			}
		}
		if locked, _ := s.RecordLoginFailure(ctx, "u1", 3, 15*time.Minute); !locked {
			t.Fatal("third failure must lock")
		}
		got, _ = s.GetUserByID(ctx, "u1")
		if got.FailedLogins != 0 || got.LockedUntil == nil || !got.LockedUntil.After(t0) {
			t.Fatalf("locked: %+v", got)
		}

		// TOTP and fallback.
		tt, err := s.GetTOTP(ctx, "u1")
		if err != nil || tt.LastStep != 100 || string(tt.SecretCT) != "\x09" {
			t.Fatalf("totp: %+v %v", tt, err)
		}
		if _, err := s.GetTOTP(ctx, "u2"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		fsess := func(id string) *UISessionRow {
			return &UISessionRow{ID: id, Kind: UISession, Name: "alice", Scope: ScopeAdmin, UserID: "u1", Method: "recovery+totp", ExpiresAt: exp}
		}
		if _, err := s.FallbackSignIn(ctx, "u1", "r1", []string{CodeRecovery}, 100, fsess("s3")); !errors.Is(err, ErrConflict) {
			t.Fatalf("replayed step: %v", err)
		}
		if _, err := s.FallbackSignIn(ctx, "u1", "nope", []string{CodeRecovery}, 101, fsess("s3")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unknown code: %v", err)
		}
		if _, err := s.FallbackSignIn(ctx, "u1", "r1", []string{CodeLogin}, 101, fsess("s3")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("wrong kind: %v", err)
		}
		if tt, _ := s.GetTOTP(ctx, "u1"); tt.LastStep != 100 {
			t.Fatal("a refused fallback must not advance the step")
		}
		kind, err := s.FallbackSignIn(ctx, "u1", "r1", []string{CodeLogin, CodeRecovery}, 101, fsess("s3"))
		if err != nil || kind != CodeRecovery {
			t.Fatalf("fallback: %s %v", kind, err)
		}
		got, _ = s.GetUserByID(ctx, "u1")
		if got.LockedUntil != nil || got.FailedLogins != 0 {
			t.Fatalf("success must clear the lock: %+v", got)
		}
		if n, _ := s.CountUserCodes(ctx, "u1", CodeRecovery); n != 1 {
			t.Fatalf("recovery code not consumed: %d", n)
		}
		short := t0.Add(2 * time.Second)
		_ = s.CreateUserCode(ctx, &UserCodeRow{ID: "login1", UserID: "u1", Kind: CodeLogin, ExpiresAt: &short})
		Now = func() time.Time { return t0.Add(time.Minute) }
		if _, err := s.FallbackSignIn(ctx, "u1", "login1", []string{CodeLogin}, 102, fsess("s4")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expired login code: %v", err)
		}
		if ok, err := s.AdvanceTOTP(ctx, "u1", 101); ok || err != nil {
			t.Fatal("advance to an old step")
		}
		if ok, err := s.AdvanceTOTP(ctx, "u1", 200); !ok || err != nil {
			t.Fatal("advance")
		}
		if err := s.PutTOTP(ctx, &TOTPRow{UserID: "u1", SecretCT: []byte{7}}); err != nil {
			t.Fatal(err)
		}
		if tt, _ := s.GetTOTP(ctx, "u1"); tt.LastStep != 0 || tt.SecretCT[0] != 7 {
			t.Fatalf("replaced totp: %+v", tt)
		}
		if err := s.ReplaceRecoveryCodes(ctx, "u1", []string{"n1", "n2", "n3"}); err != nil {
			t.Fatal(err)
		}
		if n, _ := s.CountUserCodes(ctx, "u1", CodeRecovery); n != 3 {
			t.Fatal(n)
		}

		// Flows.
		f := &AuthFlowRow{ID: "f1", Kind: "login", Challenge: []byte{1, 2}, Data: []byte{3}, UserID: "u1", ExpiresAt: t0.Add(5 * time.Minute)}
		if err := s.CreateAuthFlow(ctx, f); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ConsumeAuthFlow(ctx, "f1", "enroll"); !errors.Is(err, ErrNotFound) {
			t.Fatal("wrong kind")
		}
		gf, err := s.ConsumeAuthFlow(ctx, "f1", "login")
		if err != nil || gf.UserID != "u1" || string(gf.Challenge) != "\x01\x02" || gf.Data[0] != 3 {
			t.Fatalf("flow: %+v %v", gf, err)
		}
		if _, err := s.ConsumeAuthFlow(ctx, "f1", "login"); !errors.Is(err, ErrNotFound) {
			t.Fatal("flow used twice")
		}
		_ = s.CreateAuthFlow(ctx, &AuthFlowRow{ID: "f2", Kind: "login", Challenge: []byte{1}, ExpiresAt: t0.Add(2 * time.Minute)})
		Now = func() time.Time { return t0.Add(10 * time.Minute) }
		if err := s.PurgeAuth(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetUserCode(ctx, "login1", CodeLogin); !errors.Is(err, ErrNotFound) {
			t.Fatal("purged")
		}

		// Scope change, disable and enable end sessions.
		if err := s.SetUserDisplayName(ctx, "u1", "Al"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetUserScope(ctx, "u1", ScopeRead); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetUISession(ctx, "s1", UISession); !errors.Is(err, ErrNotFound) {
			t.Fatal("scope change must end sessions")
		}
		if err := s.SetUserScope(ctx, "nobody", ScopeRead); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if err := s.EnableUser(ctx, "u1"); !errors.Is(err, ErrNotFound) {
			t.Fatal("enable an active user")
		}
		if err := s.DisableUser(ctx, "u1"); err != nil {
			t.Fatal(err)
		}
		if err := s.EnableUser(ctx, "u1"); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetUserByID(ctx, "u1"); got.Status != UserActive || got.Scope != ScopeRead || got.DisplayName != "Al" {
			t.Fatalf("enabled: %+v", got)
		}
		_ = s.DisableUser(ctx, "u2")
		_ = s.EnableUser(ctx, "u2")
		if got, _ := s.GetUserByID(ctx, "u2"); got.Status != UserPending {
			t.Fatalf("bob never enrolled: %+v", got)
		}

		// Reset and delete.
		_ = s.CreateUISession(ctx, &UISessionRow{ID: "s9", Kind: UISession, UserID: "u1", ExpiresAt: t0.Add(time.Hour)})
		exp3 := t0.Add(24 * time.Hour)
		if err := s.ResetUser(ctx, "u1", &UserCodeRow{ID: "enroll3", UserID: "u1", Kind: CodeEnroll, ExpiresAt: &exp3}); err != nil {
			t.Fatal(err)
		}
		if pks, _ := s.ListPasskeys(ctx, "u1"); len(pks) != 0 {
			t.Fatal("reset keeps passkeys")
		}
		if _, err := s.GetTOTP(ctx, "u1"); !errors.Is(err, ErrNotFound) {
			t.Fatal("reset keeps totp")
		}
		if _, err := s.GetUISession(ctx, "s9", UISession); !errors.Is(err, ErrNotFound) {
			t.Fatal("reset keeps sessions")
		}
		if got, _ := s.GetUserByID(ctx, "u1"); got.Status != UserPending {
			t.Fatal("reset must make pending")
		}
		if err := s.ResetUser(ctx, "nobody", &UserCodeRow{ID: "x", UserID: "nobody", Kind: CodeEnroll}); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if err := s.DeleteUserSessions(ctx, "u1"); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteUser(ctx, "u1"); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteUser(ctx, "u1"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if _, err := s.GetUserCode(ctx, "enroll3", CodeEnroll); !errors.Is(err, ErrNotFound) {
			t.Fatal("delete keeps codes")
		}
	})
}

func TestDeleteNonUserUISessions(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		exp := Now().Add(time.Hour)
		_ = s.CreateUser(ctx, &UserRow{ID: "u1", Name: "a", Scope: ScopeRead, Status: UserActive, Handle: "h"}, nil)
		_ = s.CreateUISession(ctx, &UISessionRow{ID: "tok", Kind: UISession, Name: "ci", Scope: ScopeRead, ExpiresAt: exp})
		_ = s.CreateUISession(ctx, &UISessionRow{ID: "code", Kind: UILoginCode, Name: "local", Scope: ScopeWrite, ExpiresAt: exp})
		_ = s.CreateUISession(ctx, &UISessionRow{ID: "user", Kind: UISession, Name: "a", Scope: ScopeRead, UserID: "u1", ExpiresAt: exp})
		n, err := s.DeleteNonUserUISessions(ctx)
		if err != nil || n != 2 {
			t.Fatalf("%d %v", n, err)
		}
		if _, err := s.GetUISession(ctx, "user", UISession); err != nil {
			t.Fatal(err)
		}
	})
}
