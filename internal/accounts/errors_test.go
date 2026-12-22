package accounts

import (
	"errors"
	"testing"

	"icaro/internal/crypto"
	"icaro/internal/store"
	"icaro/internal/webauthn"
	wt "icaro/internal/webauthn/webauthntest"
)

// calls drives every Manager method that reads or writes the store.
func (f *fixture) calls(e *enrolled) map[string]func() error {
	w := store.ScopeWrite
	d := "x"
	return map[string]func() error{
		"Prepare": func() error { return f.m.Prepare(f.ctx) },
		"Create":  func() error { _, _, err := f.m.Create(f.ctx, NewUser{Name: "zed"}); return err },
		"List":    func() error { _, err := f.m.List(f.ctx); return err },
		"Get":     func() error { _, err := f.m.Get(f.ctx, e.name); return err },
		"UpdateScope": func() error {
			_, err := f.m.Update(f.ctx, e.name, Update{Scope: &w})
			return err
		},
		"UpdateName": func() error {
			_, err := f.m.Update(f.ctx, e.name, Update{DisplayName: &d})
			return err
		},
		"Disable":   func() error { _, err := f.m.Disable(f.ctx, e.name); return err },
		"Reset":     func() error { _, _, err := f.m.Reset(f.ctx, e.name); return err },
		"Delete":    func() error { return f.m.Delete(f.ctx, e.name) },
		"LoginCode": func() error { _, err := f.m.LoginCode(f.ctx, e.name); return err },
		"EnrollBegin": func() error {
			_, err := f.m.EnrollBegin(f.ctx, "ice_x")
			return err
		},
		"PasskeyBegin": func() error { _, err := f.m.PasskeyBegin(f.ctx); return err },
		"PasskeyFinish": func() error {
			_, err := f.passkeySignIn(e)
			return err
		},
		"Fallback": func() error {
			_, _, err := f.m.Fallback(f.ctx, e.name, e.recovery[0], f.code(e.secret))
			return err
		},
		"Account":         func() error { _, err := f.m.Account(f.ctx, e.cookie); return err },
		"AddPasskeyBegin": func() error { _, err := f.m.AddPasskeyBegin(f.ctx, e.cookie); return err },
		"RemovePasskey":   func() error { return f.m.RemovePasskey(f.ctx, e.cookie, "x") },
		"TOTPBegin":       func() error { _, err := f.m.TOTPBegin(f.ctx, e.cookie); return err },
		"Regenerate":      func() error { _, err := f.m.RegenerateRecovery(f.ctx, e.cookie); return err },
	}
}

func TestClosedStore(t *testing.T) {
	f := newFixture(t)
	e := f.enroll("alice", store.ScopeRead)
	_ = f.st.Close()
	for name, call := range f.calls(e) {
		if err := call(); err == nil {
			t.Errorf("%s on a closed store succeeded", name)
		}
	}
}

// TestTableGone breaks one table at a time under every call; nothing may
// panic, and a sign-in must never succeed.
func TestTableGone(t *testing.T) {
	for _, tbl := range []string{"user_passkeys", "user_totp", "user_codes", "auth_flows", "ui_sessions"} {
		t.Run(tbl, func(t *testing.T) {
			names := newFixture(t).calls(&enrolled{recovery: []string{""}})
			for name := range names {
				f := newFixture(t)
				e := f.enroll("alice", store.ScopeRead)
				if _, err := f.st.DB().ExecContext(f.ctx, `DROP TABLE `+tbl); err != nil {
					t.Fatal(err)
				}
				err := f.calls(e)[name]()
				needs := map[string]bool{"PasskeyFinish": tbl != "user_totp" && tbl != "user_codes", "Fallback": tbl != "user_passkeys" && tbl != "auth_flows"}
				if needs[name] && err == nil {
					t.Fatalf("%s signed in without %s", name, tbl)
				}
			}
		})
	}
}

// TestWrongKey: secrets sealed under another master key never open.
func TestWrongKey(t *testing.T) {
	f := newFixture(t)
	e := f.enroll("alice", store.ScopeRead)
	_, code, _ := f.m.Create(f.ctx, NewUser{Name: "bob"})
	st, _ := f.m.EnrollBegin(f.ctx, code)
	ts, _ := f.m.TOTPBegin(f.ctx, e.cookie)
	other, _ := crypto.NewKey()
	f.m.key = other
	if _, _, err := f.m.Fallback(f.ctx, "alice", e.recovery[0], f.code(e.secret)); err == nil || errors.Is(err, ErrSignIn) {
		t.Fatalf("fallback: %v", err)
	}
	a := wt.New("localhost", origin, webauthn.AlgES256)
	if _, err := f.m.EnrollFinish(f.ctx, EnrollFinish{Code: code, Flow: st.Flow, Credential: a.Create(st.Options), TOTP: "123456"}); err == nil || errors.Is(err, ErrInvalid) {
		t.Fatalf("enroll: %v", err)
	}
	if err := f.m.TOTPFinish(f.ctx, e.cookie, ts.Flow, "123456"); err == nil || errors.Is(err, ErrInvalid) {
		t.Fatalf("totp: %v", err)
	}
}

// TestEnrollUserGone: the user is deleted between begin and finish.
func TestEnrollUserGone(t *testing.T) {
	f := newFixture(t)
	_, code, _ := f.m.Create(f.ctx, NewUser{Name: "bob"})
	st, _ := f.m.EnrollBegin(f.ctx, code)
	secret, _ := b32.DecodeString(st.TOTPSecret)
	a := wt.New("localhost", origin, webauthn.AlgES256)
	in := EnrollFinish{Code: code, Flow: st.Flow, Credential: a.Create(st.Options), TOTP: totpCode(secret, totpStep(f.now))}
	// Disable after begin: the code is still there, activation finds the
	// user no longer pending.
	_, _ = f.m.Disable(f.ctx, "bob")
	if _, err := f.m.EnrollFinish(f.ctx, in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("disabled during enrollment: %v", err)
	}
	// A passkey whose user row vanished.
	e := f.enroll("alice", store.ScopeRead)
	if _, err := f.st.DB().ExecContext(f.ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.DB().ExecContext(f.ctx, `DELETE FROM users WHERE name = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.passkeySignIn(e); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
}
