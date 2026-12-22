package accounts

import (
	"context"
	"encoding/base32"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"icaro/internal/crypto"
	"icaro/internal/store"
	"icaro/internal/webauthn"
	wt "icaro/internal/webauthn/webauthntest"
)

const origin = "http://localhost:8787"

var (
	migratedOnce sync.Once
	migratedDB   []byte
	migratedErr  error
)

// migrated is a migrated SQLite database, built once per test binary.
func migrated(t *testing.T) []byte {
	migratedOnce.Do(func() {
		dir, err := os.MkdirTemp("", "accounts-db")
		if err != nil {
			migratedErr = err
			return
		}
		defer func() { _ = os.RemoveAll(dir) }()
		path := filepath.Join(dir, "t.db")
		st, err := store.Open(context.Background(), store.SQLite, path)
		if err != nil {
			migratedErr = err
			return
		}
		migratedErr = st.Migrate(context.Background())
		_ = st.Close()
		if migratedErr == nil {
			migratedDB, migratedErr = os.ReadFile(path)
		}
	})
	if migratedErr != nil {
		t.Fatal(migratedErr)
	}
	return migratedDB
}

type fixture struct {
	t   *testing.T
	m   *Manager
	st  *store.Store
	now time.Time
	ctx context.Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "t.db")
	if err := os.WriteFile(path, migrated(t), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, store.SQLite, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	key, _ := crypto.NewKey()
	f := &fixture{t: t, st: st, now: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC), ctx: ctx}
	store.Now = func() time.Time { return f.now }
	t.Cleanup(func() { store.Now = time.Now })
	f.m = New(Options{Store: st, Key: key, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return f.now },
		RP: webauthn.RP{ID: "localhost", Origins: []string{origin}}})
	return f
}

func (f *fixture) advance(d time.Duration) { f.now = f.now.Add(d) }

// enrolled is an active user with their authenticator, TOTP secret,
// recovery codes and session cookie.
type enrolled struct {
	name     string
	auth     *wt.Authenticator
	secret   []byte
	recovery []string
	cookie   string
}

func (f *fixture) code(secret []byte) string {
	f.advance(totpPeriod * time.Second) // a fresh step for every code
	return totpCode(secret, totpStep(f.now))
}

func (f *fixture) enroll(name, scope string) *enrolled {
	f.t.Helper()
	_, code, err := f.m.Create(f.ctx, NewUser{Name: name, Scope: scope})
	if err != nil {
		f.t.Fatal(err)
	}
	st, err := f.m.EnrollBegin(f.ctx, code)
	if err != nil {
		f.t.Fatal(err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(st.TOTPSecret)
	if err != nil {
		f.t.Fatal(err)
	}
	a := wt.New("localhost", origin, webauthn.AlgES256)
	done, err := f.m.EnrollFinish(f.ctx, EnrollFinish{Code: code, Flow: st.Flow, Credential: a.Create(st.Options), PasskeyName: "Laptop", TOTP: totpCode(secret, totpStep(f.now))})
	if err != nil {
		f.t.Fatal(err)
	}
	return &enrolled{name: name, auth: a, secret: secret, recovery: done.RecoveryCodes, cookie: done.Cookie}
}

func (f *fixture) passkeySignIn(e *enrolled) (string, error) {
	st, err := f.m.PasskeyBegin(f.ctx)
	if err != nil {
		return "", err
	}
	c, _, err := f.m.PasskeyFinish(f.ctx, st.Flow, e.auth.Get(st.Options))
	return c, err
}

func TestEnrollAndSignIn(t *testing.T) {
	f := newFixture(t)
	u, code, err := f.m.Create(f.ctx, NewUser{Name: "alice", DisplayName: "Alice", Scope: store.ScopeAdmin})
	if err != nil || u.Status != store.UserPending || !strings.HasPrefix(code, enrollPrefix) {
		t.Fatalf("%+v %s %v", u, code, err)
	}
	st, err := f.m.EnrollBegin(f.ctx, code)
	if err != nil || st.Name != "alice" || st.DisplayName != "Alice" || !strings.HasPrefix(st.TOTPURI, "otpauth://totp/") {
		t.Fatalf("%+v %v", st, err)
	}
	if st.Options.User.Name != "alice" || string(st.Options.User.ID) == "alice" || len(st.Options.User.ID) != 32 {
		t.Fatalf("user entity must carry the random handle: %+v", st.Options.User)
	}
	secret, _ := b32.DecodeString(st.TOTPSecret)
	a := wt.New("localhost", origin, webauthn.AlgEdDSA)
	cred := a.Create(st.Options)

	// Wrong TOTP: refused, and the flow is spent.
	if _, err := f.m.EnrollFinish(f.ctx, EnrollFinish{Code: code, Flow: st.Flow, Credential: cred, TOTP: "000000"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong totp: %v", err)
	}
	if _, err := f.m.EnrollFinish(f.ctx, EnrollFinish{Code: code, Flow: st.Flow, Credential: cred, TOTP: totpCode(secret, totpStep(f.now))}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("reused flow: %v", err)
	}
	st, _ = f.m.EnrollBegin(f.ctx, code)
	secret, _ = b32.DecodeString(st.TOTPSecret)
	done, err := f.m.EnrollFinish(f.ctx, EnrollFinish{Code: code, Flow: st.Flow, Credential: a.Create(st.Options), TOTP: totpCode(secret, totpStep(f.now))})
	if err != nil || len(done.RecoveryCodes) != RecoveryCodes || done.Principal.Method != MethodPasskey || done.Cookie == "" {
		t.Fatalf("%+v %v", done, err)
	}
	if _, err := f.m.EnrollBegin(f.ctx, code); !errors.Is(err, ErrInvalid) {
		t.Fatalf("used enrollment code: %v", err)
	}
	got, _ := f.m.Get(f.ctx, "alice")
	if got.Status != store.UserActive || got.Passkeys != 1 || !got.TOTP || got.RecoveryCodes != RecoveryCodes || got.LastLoginAt == nil {
		t.Fatalf("after enroll: %+v", got)
	}
	acct, err := f.m.Account(f.ctx, done.Cookie)
	if err != nil || acct.Name != "alice" || len(acct.PasskeyList) != 1 || acct.PasskeyList[0].Name != "Passkey" || !acct.Recent {
		t.Fatalf("account: %+v %v", acct, err)
	}

	// Passkey sign-in.
	e := &enrolled{name: "alice", auth: a, secret: secret, recovery: done.RecoveryCodes}
	cookie, err := f.passkeySignIn(e)
	if err != nil || cookie == "" {
		t.Fatal(err)
	}
	row, _ := f.st.GetUISession(f.ctx, crypto.HashToken(cookie), store.UISession)
	if row.Name != "alice" || row.Scope != store.ScopeAdmin || row.Method != MethodPasskey {
		t.Fatalf("session: %+v", row)
	}

	// Recovery code plus TOTP; the code works once.
	c, p, err := f.m.Fallback(f.ctx, "alice", strings.ToUpper(e.recovery[0]), f.code(secret))
	if err != nil || c == "" || p.Method != MethodRecovery {
		t.Fatalf("recovery: %+v %v", p, err)
	}
	if _, _, err := f.m.Fallback(f.ctx, "alice", e.recovery[0], f.code(secret)); !errors.Is(err, ErrSignIn) {
		t.Fatalf("recovery reused: %v", err)
	}
	// Login code plus TOTP.
	lc, err := f.m.LoginCode(f.ctx, "alice")
	if err != nil || !strings.HasPrefix(lc, loginPrefix) {
		t.Fatal(err)
	}
	_, p, err = f.m.Fallback(f.ctx, "alice", lc, f.code(secret))
	if err != nil || p.Method != MethodLoginCode {
		t.Fatalf("login code: %+v %v", p, err)
	}
	// A TOTP code is accepted once.
	totp := f.code(secret)
	if _, _, err := f.m.Fallback(f.ctx, "alice", e.recovery[1], totp); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.m.Fallback(f.ctx, "alice", e.recovery[2], totp); !errors.Is(err, ErrSignIn) {
		t.Fatalf("replayed totp: %v", err)
	}
	if got, _ := f.m.Get(f.ctx, "alice"); got.RecoveryCodes != RecoveryCodes-2 {
		t.Fatalf("a refused fallback must keep its recovery code: %d", got.RecoveryCodes)
	}
}

func TestSignInRefusals(t *testing.T) {
	f := newFixture(t)
	e := f.enroll("alice", store.ScopeWrite)

	if _, _, err := f.m.Fallback(f.ctx, "nobody", "x", "123456"); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	if _, _, err := f.m.PasskeyFinish(f.ctx, "nope", &webauthn.AssertionResponse{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown flow: %v", err)
	}
	if _, _, err := f.m.PasskeyFinish(f.ctx, "nope", nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	// An unknown passkey.
	other := wt.New("localhost", origin, webauthn.AlgES256)
	other.Create(webauthn.CreationOptions{User: struct {
		ID          webauthn.B64 `json:"id"`
		Name        string       `json:"name"`
		DisplayName string       `json:"displayName"`
	}{ID: []byte("x")}})
	if _, err := f.passkeySignIn(&enrolled{auth: other}); !errors.Is(err, ErrSignIn) {
		t.Fatalf("unknown passkey: %v", err)
	}
	// A bad signature counts as a failure; five lock the account.
	for i := range MaxFailures {
		st, _ := f.m.PasskeyBegin(f.ctx)
		r := e.auth.Get(st.Options)
		r.Response.Signature[len(r.Response.Signature)-1] ^= 1
		if _, _, err := f.m.PasskeyFinish(f.ctx, st.Flow, r); !errors.Is(err, ErrSignIn) {
			t.Fatalf("bad signature %d: %v", i, err)
		}
	}
	u, _ := f.m.Get(f.ctx, "alice")
	if u.LockedUntil == nil {
		t.Fatalf("not locked: %+v", u)
	}
	if _, err := f.passkeySignIn(e); !errors.Is(err, ErrSignIn) {
		t.Fatalf("locked account signed in: %v", err)
	}
	if _, _, err := f.m.Fallback(f.ctx, "alice", e.recovery[0], f.code(e.secret)); !errors.Is(err, ErrSignIn) {
		t.Fatal("locked account signed in with a fallback")
	}
	f.advance(LockFor)
	if _, err := f.passkeySignIn(e); err != nil {
		t.Fatalf("after the lock: %v", err)
	}
	// Wrong TOTP and wrong code both fail and count.
	if _, _, err := f.m.Fallback(f.ctx, "alice", e.recovery[0], "000000"); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	if _, _, err := f.m.Fallback(f.ctx, "alice", "aaaaa-aaaaa", f.code(e.secret)); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	// A cloned authenticator (counter goes back) is refused.
	e.auth.Counter = 1
	if _, err := f.passkeySignIn(e); !errors.Is(err, ErrSignIn) {
		t.Fatalf("cloned: %v", err)
	}
	// An expired login code.
	lc, _ := f.m.LoginCode(f.ctx, "alice")
	f.advance(LoginCodeTTL + time.Second)
	if _, _, err := f.m.Fallback(f.ctx, "alice", lc, f.code(e.secret)); !errors.Is(err, ErrSignIn) {
		t.Fatal("expired login code")
	}
	// A disabled user cannot sign in, and their sessions end.
	if _, err := f.m.Disable(f.ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	e.auth.Counter = 100
	if _, err := f.passkeySignIn(e); !errors.Is(err, ErrSignIn) {
		t.Fatal("disabled user signed in")
	}
	if _, err := f.m.Account(f.ctx, e.cookie); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("disabled user's session survived")
	}
	if _, err := f.m.LoginCode(f.ctx, "alice"); !errors.Is(err, ErrInvalid) {
		t.Fatal("login code for a disabled user")
	}
}

func TestUserTOTPMissing(t *testing.T) {
	f := newFixture(t)
	e := f.enroll("alice", store.ScopeRead)
	u, _ := f.st.GetUser(f.ctx, "alice")
	if _, err := f.st.DB().ExecContext(f.ctx, `DELETE FROM user_totp WHERE user_id = ?`, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.m.Fallback(f.ctx, "alice", e.recovery[0], "123456"); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
}

func TestAdministration(t *testing.T) {
	f := newFixture(t)
	for _, bad := range []NewUser{{Name: "Alice"}, {Name: "1a"}, {Name: "a", Scope: "root"}, {Name: "a", DisplayName: "x\x00"}, {Name: "a", DisplayName: strings.Repeat("x", 129)}} {
		if _, _, err := f.m.Create(f.ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	u, _, err := f.m.Create(f.ctx, NewUser{Name: "bob"})
	if err != nil || u.Scope != store.ScopeRead {
		t.Fatalf("default scope: %+v %v", u, err)
	}
	if _, _, err := f.m.Create(f.ctx, NewUser{Name: "bob"}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.m.LoginCode(f.ctx, "bob"); !errors.Is(err, ErrInvalid) {
		t.Fatal("login code for a pending user")
	}
	e := f.enroll("alice", store.ScopeAdmin)
	list, err := f.m.List(f.ctx)
	if err != nil || len(list) != 2 || list[0].Name != "alice" {
		t.Fatalf("%+v %v", list, err)
	}

	// Update.
	w, d := store.ScopeWrite, "Alice A."
	if got, err := f.m.Update(f.ctx, "alice", Update{Scope: &w, DisplayName: &d}); err != nil || got.Scope != w || got.DisplayName != d {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := f.m.Account(f.ctx, e.cookie); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("a scope change must end sessions")
	}
	bad := "root"
	if _, err := f.m.Update(f.ctx, "alice", Update{Scope: &bad}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	ctl := "\x01"
	if _, err := f.m.Update(f.ctx, "alice", Update{DisplayName: &ctl}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := f.m.Update(f.ctx, "nobody", Update{}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	// Disable / enable.
	if _, err := f.m.Enable(f.ctx, "alice"); !errors.Is(err, ErrInvalid) {
		t.Fatal("enable an active user")
	}
	if got, err := f.m.Disable(f.ctx, "alice"); err != nil || got.Status != store.UserDisabled {
		t.Fatal(err)
	}
	if got, err := f.m.Enable(f.ctx, "alice"); err != nil || got.Status != store.UserActive {
		t.Fatal(err)
	}
	for _, call := range []func() error{
		func() error { _, err := f.m.Disable(f.ctx, "nobody"); return err },
		func() error { _, err := f.m.Enable(f.ctx, "nobody"); return err },
		func() error { _, _, err := f.m.Reset(f.ctx, "nobody"); return err },
		func() error { return f.m.Delete(f.ctx, "nobody") },
		func() error { _, err := f.m.Get(f.ctx, "nobody"); return err },
		func() error { _, err := f.m.LoginCode(f.ctx, "nobody"); return err },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}

	// Reset: factors gone, a new enrollment works.
	got, code, err := f.m.Reset(f.ctx, "alice")
	if err != nil || got.Status != store.UserPending || got.Passkeys != 0 || got.TOTP || !strings.HasPrefix(code, enrollPrefix) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := f.passkeySignIn(e); !errors.Is(err, ErrSignIn) {
		t.Fatal("old passkey after reset")
	}
	if _, err := f.m.EnrollBegin(f.ctx, code); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Delete(f.ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.EnrollBegin(f.ctx, code); !errors.Is(err, ErrInvalid) {
		t.Fatal("enrollment of a deleted user")
	}
}

func TestEnrollRefusals(t *testing.T) {
	f := newFixture(t)
	_, code, _ := f.m.Create(f.ctx, NewUser{Name: "alice"})
	_, code2, _ := f.m.Create(f.ctx, NewUser{Name: "bob"})
	st, _ := f.m.EnrollBegin(f.ctx, code)
	secret, _ := b32.DecodeString(st.TOTPSecret)
	a := wt.New("localhost", origin, webauthn.AlgES256)
	ok := func() EnrollFinish {
		st, _ = f.m.EnrollBegin(f.ctx, code)
		secret, _ = b32.DecodeString(st.TOTPSecret)
		return EnrollFinish{Code: code, Flow: st.Flow, Credential: a.Create(st.Options), TOTP: totpCode(secret, totpStep(f.now))}
	}
	cases := map[string]func(in *EnrollFinish){
		"no credential":   func(in *EnrollFinish) { in.Credential = nil },
		"long name":       func(in *EnrollFinish) { in.PasskeyName = strings.Repeat("x", 65) },
		"control name":    func(in *EnrollFinish) { in.PasskeyName = "a\nb" },
		"other user code": func(in *EnrollFinish) { in.Code = code2 },
		"bad passkey":     func(in *EnrollFinish) { in.Credential.Type = "x" },
	}
	for name, mut := range cases {
		in := ok()
		mut(&in)
		if _, err := f.m.EnrollFinish(f.ctx, in); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// The code expires after EnrollTTL.
	in := ok()
	f.advance(EnrollTTL + time.Second)
	if _, err := f.m.EnrollFinish(f.ctx, in); !errors.Is(err, ErrInvalid) {
		t.Fatal("expired code")
	}
	// A disabled pending user cannot enroll.
	_, code3, _ := f.m.Create(f.ctx, NewUser{Name: "carol"})
	_, _ = f.m.Disable(f.ctx, "carol")
	if _, err := f.m.EnrollBegin(f.ctx, code3); !errors.Is(err, ErrInvalid) {
		t.Fatal("disabled user enrolled")
	}
}

func TestSelfService(t *testing.T) {
	f := newFixture(t)
	e := f.enroll("alice", store.ScopeRead)

	// Add a passkey.
	pc, err := f.m.AddPasskeyBegin(f.ctx, e.cookie)
	if err != nil || len(pc.Options.ExcludeCredentials) != 1 {
		t.Fatalf("%+v %v", pc, err)
	}
	phone := wt.New("localhost", origin, webauthn.AlgRS256)
	phone.Flags |= webauthn.FlagBE
	pk, err := f.m.AddPasskeyFinish(f.ctx, e.cookie, pc.Flow, "Phone", phone.Create(pc.Options))
	if err != nil || pk.Name != "Phone" || !pk.Synced {
		t.Fatalf("%+v %v", pk, err)
	}
	if _, err := f.passkeySignIn(&enrolled{auth: phone}); err != nil {
		t.Fatalf("new passkey: %v", err)
	}
	acct, _ := f.m.Account(f.ctx, e.cookie)
	if len(acct.PasskeyList) != 2 {
		t.Fatalf("%+v", acct)
	}
	if err := f.m.RemovePasskey(f.ctx, e.cookie, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	laptop := acct.PasskeyList[0].ID
	if laptop == pk.ID {
		laptop = acct.PasskeyList[1].ID
	}
	if err := f.m.RemovePasskey(f.ctx, e.cookie, laptop); err != nil {
		t.Fatal(err)
	}
	if err := f.m.RemovePasskey(f.ctx, e.cookie, pk.ID); !errors.Is(err, ErrLastPasskey) {
		t.Fatal(err)
	}
	// Registration refusals.
	pc, _ = f.m.AddPasskeyBegin(f.ctx, e.cookie)
	if _, err := f.m.AddPasskeyFinish(f.ctx, e.cookie, pc.Flow, "x", nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := f.m.AddPasskeyFinish(f.ctx, e.cookie, pc.Flow, strings.Repeat("x", 70), &webauthn.RegistrationResponse{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	r := phone.Create(pc.Options)
	r.Type = "x"
	if _, err := f.m.AddPasskeyFinish(f.ctx, e.cookie, pc.Flow, "x", r); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := f.m.AddPasskeyFinish(f.ctx, e.cookie, "spent", "x", r); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	// The same authenticator credential twice is a conflict.
	pc, _ = f.m.AddPasskeyBegin(f.ctx, e.cookie)
	pc2, _ := f.m.AddPasskeyBegin(f.ctx, e.cookie)
	dup := phone.Create(pc.Options)
	if _, err := f.m.AddPasskeyFinish(f.ctx, e.cookie, pc.Flow, "a", dup); err != nil {
		t.Fatal(err)
	}
	dup.Response.ClientDataJSON = wt.ClientData("webauthn.create", pc2.Options.Challenge, origin)
	if _, err := f.m.AddPasskeyFinish(f.ctx, e.cookie, pc2.Flow, "b", dup); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate credential: %v", err)
	}

	// Replace TOTP.
	ts, err := f.m.TOTPBegin(f.ctx, e.cookie)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.TOTPFinish(f.ctx, e.cookie, ts.Flow, "000000"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	ts, _ = f.m.TOTPBegin(f.ctx, e.cookie)
	ns, _ := b32.DecodeString(ts.Secret)
	if err := f.m.TOTPFinish(f.ctx, e.cookie, ts.Flow, totpCode(ns, totpStep(f.now))); err != nil {
		t.Fatal(err)
	}
	if err := f.m.TOTPFinish(f.ctx, e.cookie, ts.Flow, "1"); !errors.Is(err, ErrInvalid) {
		t.Fatal("spent flow")
	}
	if _, _, err := f.m.Fallback(f.ctx, "alice", e.recovery[0], f.code(e.secret)); !errors.Is(err, ErrSignIn) {
		t.Fatal("old TOTP secret still works")
	}
	// Regenerate recovery codes: old ones stop working.
	codes, err := f.m.RegenerateRecovery(f.ctx, e.cookie)
	if err != nil || len(codes) != RecoveryCodes {
		t.Fatal(err)
	}
	if _, _, err := f.m.Fallback(f.ctx, "alice", e.recovery[1], f.code(ns)); !errors.Is(err, ErrSignIn) {
		t.Fatal("old recovery code")
	}
	if _, _, err := f.m.Fallback(f.ctx, "alice", codes[0], f.code(ns)); err != nil {
		t.Fatal(err)
	}

	// Changes need a recent sign-in.
	f.advance(RecentSignIn + time.Minute)
	acct, _ = f.m.Account(f.ctx, e.cookie)
	if acct.Recent {
		t.Fatal("old session reported recent")
	}
	for name, call := range map[string]func() error{
		"add": func() error { _, err := f.m.AddPasskeyBegin(f.ctx, e.cookie); return err },
		"finish": func() error {
			_, err := f.m.AddPasskeyFinish(f.ctx, e.cookie, "x", "x", &webauthn.RegistrationResponse{})
			return err
		},
		"remove":  func() error { return f.m.RemovePasskey(f.ctx, e.cookie, pk.ID) },
		"totp":    func() error { _, err := f.m.TOTPBegin(f.ctx, e.cookie); return err },
		"totpfin": func() error { return f.m.TOTPFinish(f.ctx, e.cookie, "x", "1") },
		"regen":   func() error { _, err := f.m.RegenerateRecovery(f.ctx, e.cookie); return err },
	} {
		if err := call(); !errors.Is(err, ErrStale) {
			t.Fatalf("%s: %v", name, err)
		}
	}

	// Flows are bound to their user.
	b := f.enroll("bob", store.ScopeRead)
	bpc, _ := f.m.AddPasskeyBegin(f.ctx, b.cookie)
	bts, _ := f.m.TOTPBegin(f.ctx, b.cookie)
	c2, _ := f.passkeySignIn(&enrolled{auth: phone})
	if _, err := f.m.AddPasskeyFinish(f.ctx, c2, bpc.Flow, "x", phone.Create(bpc.Options)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("another user's flow: %v", err)
	}
	if err := f.m.TOTPFinish(f.ctx, c2, bts.Flow, "123456"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("another user's totp flow: %v", err)
	}

	// Sessions that are not an account's.
	for _, c := range []string{"", "nope"} {
		if _, err := f.m.Account(f.ctx, c); !errors.Is(err, ErrUnauthorized) {
			t.Fatal(err)
		}
	}
	_ = f.st.CreateUISession(f.ctx, &store.UISessionRow{ID: crypto.HashToken("tok"), Kind: store.UISession, Name: "ci", Scope: "read", ExpiresAt: f.now.Add(time.Hour)})
	if _, err := f.m.Account(f.ctx, "tok"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("token session as account")
	}
	if err := f.m.Prepare(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.GetUISession(f.ctx, crypto.HashToken("tok"), store.UISession); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("Prepare must end token sessions")
	}
}

func TestDefaults(t *testing.T) {
	m := New(Options{})
	if m.log == nil || m.now == nil || m.rpName() != "Ícaro" {
		t.Fatal("defaults")
	}
	m.rp.Name = "Lab"
	if m.rpName() != "Lab" {
		t.Fatal("rp name")
	}
	if mapStore(errors.New("x")).Error() != "x" {
		t.Fatal("mapStore passes other errors")
	}
}
