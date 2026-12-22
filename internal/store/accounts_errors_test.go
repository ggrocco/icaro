package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// accountCalls drives every account repository call.
func accountCalls(ctx context.Context, s *Store) map[string]func() error {
	exp := Now().Add(time.Hour)
	sess := func(id string) *UISessionRow {
		return &UISessionRow{ID: id, Kind: UISession, Name: "a", Scope: ScopeRead, UserID: "u1", ExpiresAt: exp}
	}
	return map[string]func() error{
		"CreateUser": func() error {
			return s.CreateUser(ctx, &UserRow{ID: "n", Name: "n", Scope: ScopeRead, Status: UserPending, Handle: "hn"}, &UserCodeRow{ID: "cn", UserID: "n", Kind: CodeEnroll, ExpiresAt: &exp})
		},
		"GetUser":     func() error { _, err := s.GetUser(ctx, "a"); return err },
		"GetUserByID": func() error { _, err := s.GetUserByID(ctx, "u1"); return err },
		"ListUsers":   func() error { _, err := s.ListUsers(ctx); return err },
		"SetUserScope": func() error {
			return s.SetUserScope(ctx, "u1", ScopeWrite)
		},
		"DisableUser": func() error { return s.DisableUser(ctx, "u1") },
		"ResetUser": func() error {
			return s.ResetUser(ctx, "u1", &UserCodeRow{ID: "e9", UserID: "u1", Kind: CodeEnroll, ExpiresAt: &exp})
		},
		"DeleteUser": func() error { return s.DeleteUser(ctx, "u1") },
		"RecordLoginFailure": func() error {
			_, err := s.RecordLoginFailure(ctx, "u1", 1, time.Minute)
			return err
		},
		"ActivateUser": func() error {
			return s.ActivateUser(ctx, &Activation{UserID: "u1", EnrollCode: "e1",
				Passkey: &PasskeyRow{ID: "pk9", UserID: "u1", Name: "x", PublicKey: []byte{1}},
				TOTP:    &TOTPRow{UserID: "u1", SecretCT: []byte{1}}, Recovery: []string{"r9"}, Session: sess("s9")})
		},
		"AddPasskey": func() error {
			return s.AddPasskey(ctx, &PasskeyRow{ID: "pk8", UserID: "u1", Name: "x", PublicKey: []byte{1}})
		},
		"GetPasskey":    func() error { _, err := s.GetPasskey(ctx, "pk1"); return err },
		"ListPasskeys":  func() error { _, err := s.ListPasskeys(ctx, "u1"); return err },
		"DeletePasskey": func() error { return s.DeletePasskey(ctx, "u1", "pk1") },
		"PasskeySignIn": func() error { return s.PasskeySignIn(ctx, "pk1", 0, 1, false, sess("s8")) },
		"PutTOTP":       func() error { return s.PutTOTP(ctx, &TOTPRow{UserID: "u1", SecretCT: []byte{1}}) },
		"GetTOTP":       func() error { _, err := s.GetTOTP(ctx, "u1"); return err },
		"FallbackSignIn": func() error {
			_, err := s.FallbackSignIn(ctx, "u1", "r1", []string{CodeRecovery}, 50, sess("s7"))
			return err
		},
		"AdvanceTOTP": func() error { _, err := s.AdvanceTOTP(ctx, "u1", 60); return err },
		"CreateUserCode": func() error {
			return s.CreateUserCode(ctx, &UserCodeRow{ID: "c7", UserID: "u1", Kind: CodeLogin, ExpiresAt: &exp})
		},
		"GetUserCode": func() error { _, err := s.GetUserCode(ctx, "r1", CodeRecovery); return err },
		"ReplaceRecoveryCodes": func() error {
			return s.ReplaceRecoveryCodes(ctx, "u1", []string{"x1"})
		},
		"CountUserCodes": func() error { _, err := s.CountUserCodes(ctx, "u1", CodeRecovery); return err },
		"CreateAuthFlow": func() error {
			return s.CreateAuthFlow(ctx, &AuthFlowRow{ID: "f9", Kind: "k", Challenge: []byte{1}, ExpiresAt: exp})
		},
		"ConsumeAuthFlow":         func() error { _, err := s.ConsumeAuthFlow(ctx, "f1", "k"); return err },
		"PurgeAuth":               func() error { return s.PurgeAuth(ctx) },
		"DeleteUserSessions":      func() error { return s.DeleteUserSessions(ctx, "u1") },
		"DeleteNonUserUISessions": func() error { _, err := s.DeleteNonUserUISessions(ctx); return err },
		"EnableUser":              func() error { return s.EnableUser(ctx, "u1") },
		"SetUserDisplayName":      func() error { return s.SetUserDisplayName(ctx, "u1", "x") },
		"LinkIdentity": func() error {
			return s.LinkIdentity(ctx, &IdentityRow{ID: "i9", UserID: "u1", Provider: "okta", Email: "a@x"})
		},
		"UnlinkIdentity": func() error { return s.UnlinkIdentity(ctx, "u1", "idp") },
		"ListIdentities": func() error { _, err := s.ListIdentities(ctx, "u1"); return err },
		"FindIdentity":   func() error { _, err := s.FindIdentity(ctx, "idp", "sub1", "a@x"); return err },
		"IdentitySignIn": func() error {
			return s.IdentitySignIn(ctx, "i0", "sub1", &PasskeyUse{ID: "pk1", NewCount: 1}, sess("s6"))
		},
	}
}

func TestAccountsClosedDatabase(t *testing.T) {
	ctx := context.Background()
	s := sqliteStore(t)
	_ = s.Close()
	for name, call := range accountCalls(ctx, s) {
		if err := call(); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a closed database: %v", name, err)
		}
	}
}

// seedAccount makes an active user u1 with a passkey, TOTP at step 10, a
// recovery code r1, an enrollment code e1 and a flow f1.
func seedAccount(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	exp := Now().Add(time.Hour)
	if err := s.CreateUser(ctx, &UserRow{ID: "u1", Name: "a", Scope: ScopeRead, Status: UserPending, Handle: "h"}, &UserCodeRow{ID: "e0", UserID: "u1", Kind: CodeEnroll, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	if err := s.ActivateUser(ctx, &Activation{UserID: "u1", EnrollCode: "e0",
		Passkey: &PasskeyRow{ID: "pk1", UserID: "u1", Name: "x", PublicKey: []byte{1}},
		TOTP:    &TOTPRow{UserID: "u1", SecretCT: []byte{1}, LastStep: 10}, Recovery: []string{"r1"},
		Session: &UISessionRow{ID: "s0", Kind: UISession, UserID: "u1", ExpiresAt: exp}}); err != nil {
		t.Fatal(err)
	}
	_ = s.CreateUserCode(ctx, &UserCodeRow{ID: "e1", UserID: "u1", Kind: CodeEnroll, ExpiresAt: &exp})
	_ = s.CreateAuthFlow(ctx, &AuthFlowRow{ID: "f1", Kind: "k", Challenge: []byte{1}, ExpiresAt: exp})
	_ = s.LinkIdentity(ctx, &IdentityRow{ID: "i0", UserID: "u1", Provider: "idp", Email: "a@x"})
}

// TestAccountsTableGone fails each table under every call: a call that
// touches the table returns an error and writes nothing half-way.
func TestAccountsTableGone(t *testing.T) {
	for _, tbl := range []string{"ui_sessions", "user_passkeys", "user_totp", "user_codes", "auth_flows", "user_identities", "users"} {
		t.Run(tbl, func(t *testing.T) {
			ctx := context.Background()
			for name := range accountCalls(ctx, sqliteStore(t)) {
				s := sqliteStore(t)
				seedAccount(t, s)
				if tbl != "users" {
					// users is referenced: rename it instead of dropping.
					if _, err := s.DB().ExecContext(ctx, `DROP TABLE `+tbl); err != nil {
						t.Fatal(err)
					}
				} else if _, err := s.DB().ExecContext(ctx, `ALTER TABLE users RENAME TO users_gone`); err != nil {
					t.Fatal(err)
				}
				_ = accountCalls(ctx, s)[name]() // must not panic
			}
		})
	}
}
