package accounts

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"icaro/internal/oidc/oidctest"
	"icaro/internal/store"
)

const callbackURL = origin + "/api/v1/auth/oidc/okta/callback"

type oidcFixture struct {
	*fixture
	idp *oidctest.IdP
	ana *enrolled
}

// newOIDCFixture is a manager with the fake IdP as provider "okta" and an
// enrolled admin ana linked to it as ana@example.com.
func newOIDCFixture(t *testing.T, secret func(context.Context) (string, error)) *oidcFixture {
	f := newFixture(t)
	f.now = time.Now().UTC().Truncate(time.Second) // the IdP signs with the real clock
	idp := oidctest.New(t)
	client := *idp.Provider(callbackURL)
	client.ClientSecret = ""
	if secret == nil {
		secret = func(context.Context) (string, error) { return idp.ClientSecret, nil }
	}
	f.m = New(Options{Store: f.st, Key: f.m.key, Log: f.m.log, Now: func() time.Time { return f.now }, RP: f.m.rp,
		Providers: []Provider{{Name: "okta", Label: "Okta", Client: client, Secret: secret}, {Name: "entra", Client: client}}})
	o := &oidcFixture{fixture: f, idp: idp}
	o.ana = f.enroll("ana", store.ScopeAdmin)
	if _, err := f.m.Link(f.ctx, "ana", "okta", " Ana@Example.com "); err != nil {
		t.Fatal(err)
	}
	return o
}

// signIn runs a whole sign-in at the IdP in one browser.
func (o *oidcFixture) signIn(provider string) (*OIDCResult, error) {
	o.t.Helper()
	st, err := o.m.OIDCBegin(o.ctx, provider)
	if err != nil {
		return nil, err
	}
	back := o.authorize(st.URL)
	return o.m.OIDCFinish(o.ctx, OIDCCallback{Provider: provider, State: back.Get("state"), Code: back.Get("code"), Binding: st.Binding})
}

func (o *oidcFixture) authorize(authURL string) url.Values {
	o.t.Helper()
	back, err := o.idp.Authorize(authURL)
	if err != nil {
		o.t.Fatal(err)
	}
	return back.Query()
}

func TestOIDCSignInWithProviderMFA(t *testing.T) {
	o := newOIDCFixture(t, nil)
	res, err := o.signIn("okta")
	if err != nil || res.Cookie == "" || res.StepUp != "" || res.Principal.Name != "ana" || res.Principal.Method != "oidc:okta" {
		t.Fatalf("%+v %v", res, err)
	}
	acct, err := o.m.Account(o.ctx, res.Cookie)
	if err != nil || acct.Method != "oidc:okta" || len(acct.Identities) != 1 || !acct.Identities[0].Bound || acct.Identities[0].Email != "ana@example.com" {
		t.Fatalf("%+v %v", acct, err)
	}
	// Bound: the subject alone matches, whatever the email says now.
	o.idp.Next.Email, o.idp.Next.EmailVerified = "renamed@example.com", false
	if res, err := o.signIn("okta"); err != nil || res.Cookie == "" {
		t.Fatal(res, err)
	}
	// Another subject with ana's email no longer matches a bound link.
	o.idp.Next = oidctest.User{Subject: "00u-other", Email: "ana@example.com", EmailVerified: true, AMR: []string{"mfa"}}
	if _, err := o.signIn("okta"); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	if p := o.m.Providers(); len(p) != 2 || p[0].Name != "entra" || p[0].Label != "entra" || p[1].Label != "Okta" {
		t.Fatal(p)
	}
	if MethodOIDC("okta", true) != "oidc:okta+passkey" {
		t.Fatal(MethodOIDC("okta", true))
	}
}

func TestOIDCStepUp(t *testing.T) {
	o := newOIDCFixture(t, nil)
	o.idp.Next.AMR = []string{"pwd"}
	res, err := o.signIn("okta")
	if err != nil || res.StepUp == "" || res.Cookie != "" || res.Principal != nil {
		t.Fatalf("%+v %v", res, err)
	}
	st, err := o.m.StepUpBegin(o.ctx, res.StepUp)
	if err != nil || len(st.Options.AllowCredentials) != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := o.m.StepUpBegin(o.ctx, res.StepUp); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a step-up token used twice: %v", err)
	}
	cookie, p, err := o.m.StepUpFinish(o.ctx, st.Flow, o.ana.auth.Get(st.Options))
	if err != nil || cookie == "" || p.Method != "oidc:okta+passkey" {
		t.Fatal(p, err)
	}
	if _, _, err := o.m.StepUpFinish(o.ctx, st.Flow, o.ana.auth.Get(st.Options)); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, _, err := o.m.StepUpFinish(o.ctx, st.Flow, nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}

	// Another account's passkey cannot finish ana's step-up, and counts
	// as a failure of ana's.
	bob := o.enroll("bob", store.ScopeRead)
	res, _ = o.signIn("okta")
	st, _ = o.m.StepUpBegin(o.ctx, res.StepUp)
	if _, _, err := o.m.StepUpFinish(o.ctx, st.Flow, bob.auth.Get(st.Options)); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	if u, _ := o.st.GetUser(o.ctx, "ana"); u.FailedLogins != 1 {
		t.Fatal(u.FailedLogins)
	}
	// A bad assertion fails too.
	res, _ = o.signIn("okta")
	st, _ = o.m.StepUpBegin(o.ctx, res.StepUp)
	a := o.ana.auth.Get(st.Options)
	a.Response.Signature[3] ^= 1
	if _, _, err := o.m.StepUpFinish(o.ctx, st.Flow, a); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	// Disabled between the provider and the passkey: refused.
	res, _ = o.signIn("okta")
	st, _ = o.m.StepUpBegin(o.ctx, res.StepUp)
	if _, err := o.m.Disable(o.ctx, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.m.StepUpFinish(o.ctx, st.Flow, o.ana.auth.Get(st.Options)); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	if _, err := o.signIn("okta"); !errors.Is(err, ErrSignIn) {
		t.Fatalf("a disabled user signed in: %v", err)
	}
}

func TestOIDCStepUpRace(t *testing.T) {
	o := newOIDCFixture(t, nil)
	o.idp.Next.AMR = nil
	res, _ := o.signIn("okta")
	st, _ := o.m.StepUpBegin(o.ctx, res.StepUp)
	// The link changes between the provider and the passkey.
	if _, err := o.m.Unlink(o.ctx, "ana", "okta"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.m.StepUpFinish(o.ctx, st.Flow, o.ana.auth.Get(st.Options)); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	// A user without a passkey cannot step up.
	if _, err := o.m.Link(o.ctx, "ana", "okta", "ana@example.com"); err != nil {
		t.Fatal(err)
	}
	pks, _ := o.st.ListPasskeys(o.ctx, o.mustUserID("ana"))
	if _, err := o.st.DB().ExecContext(o.ctx, `DELETE FROM user_passkeys WHERE id = ?`, pks[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.signIn("okta"); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	// A step-up flow whose user is gone.
	o.idp.Next.AMR = nil
	if _, err := o.st.DB().ExecContext(o.ctx, `INSERT INTO user_passkeys (id, user_id, name, public_key, alg, created_at) VALUES ('!!', ?, 'x', x'01', -7, '2026-01-01T00:00:00Z')`, o.mustUserID("ana")); err != nil {
		t.Fatal(err)
	}
	res, err := o.signIn("okta")
	if err != nil {
		t.Fatal(err)
	}
	st, err = o.m.StepUpBegin(o.ctx, res.StepUp)
	if err != nil || len(st.Options.AllowCredentials) != 0 {
		t.Fatalf("a stored ID that is not base64url was offered: %+v %v", st, err)
	}
	if err := o.m.Delete(o.ctx, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.m.StepUpFinish(o.ctx, st.Flow, o.ana.auth.Get(st.Options)); err == nil {
		t.Fatal("a deleted user's step-up finished")
	}
}

func (o *oidcFixture) mustUserID(name string) string {
	u, err := o.st.GetUser(o.ctx, name)
	if err != nil {
		o.t.Fatal(err)
	}
	return u.ID
}

func TestOIDCRefusals(t *testing.T) {
	o := newOIDCFixture(t, nil)
	begin := func() (*OIDCStart, url.Values) {
		st, err := o.m.OIDCBegin(o.ctx, "okta")
		if err != nil {
			t.Fatal(err)
		}
		return st, o.authorize(st.URL)
	}
	st, back := begin()
	cb := OIDCCallback{Provider: "okta", State: back.Get("state"), Code: back.Get("code"), Binding: st.Binding}
	for name, c := range map[string]OIDCCallback{
		"another browser": {Provider: cb.Provider, State: cb.State, Code: cb.Code, Binding: "attacker"},
	} {
		if _, err := o.m.OIDCFinish(o.ctx, c); !errors.Is(err, ErrSignIn) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The state was consumed by the refused attempt: it cannot be replayed.
	if _, err := o.m.OIDCFinish(o.ctx, cb); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	st, back = begin()
	if _, err := o.m.OIDCFinish(o.ctx, OIDCCallback{Provider: "entra", State: back.Get("state"), Code: back.Get("code"), Binding: st.Binding}); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	st, back = begin()
	if _, err := o.m.OIDCFinish(o.ctx, OIDCCallback{Provider: "okta", State: back.Get("state"), Error: "access_denied", Binding: st.Binding}); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	// A code that is not the IdP's: the token endpoint refuses it.
	st, back = begin()
	if _, err := o.m.OIDCFinish(o.ctx, OIDCCallback{Provider: "okta", State: back.Get("state"), Code: "forged", Binding: st.Binding}); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	// An expired state.
	st, back = begin()
	o.advance(OIDCFlowTTL + time.Second)
	if _, err := o.m.OIDCFinish(o.ctx, OIDCCallback{Provider: "okta", State: back.Get("state"), Code: back.Get("code"), Binding: st.Binding}); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	o.now = time.Now().UTC()
	// Nobody linked to this email, or the email is not verified.
	o.idp.Next = oidctest.User{Subject: "00u9", Email: "eve@example.com", EmailVerified: true, AMR: []string{"mfa"}}
	if _, err := o.signIn("okta"); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	o.idp.Next = oidctest.User{Subject: "00u9", Email: "ana@example.com", EmailVerified: false, AMR: []string{"mfa"}}
	if _, err := o.signIn("okta"); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	// Linked at okta only: entra signs no one in.
	o.idp.Next.EmailVerified = true
	if _, err := o.signIn("entra"); !errors.Is(err, ErrSignIn) {
		t.Fatal(err)
	}
	if _, err := o.m.OIDCBegin(o.ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	// None of this locked ana out: provider failures are not hers.
	if u, _ := o.st.GetUser(o.ctx, "ana"); u.FailedLogins != 0 {
		t.Fatal(u.FailedLogins)
	}
}

func TestOIDCProviderDown(t *testing.T) {
	broken := false
	o := newOIDCFixture(t, func(context.Context) (string, error) {
		if broken {
			return "", errors.New("no such secret")
		}
		return "s3cret", nil
	})
	st, err := o.m.OIDCBegin(o.ctx, "okta")
	if err != nil {
		t.Fatal(err)
	}
	back := o.authorize(st.URL)
	broken = true
	if _, err := o.m.OIDCFinish(o.ctx, OIDCCallback{Provider: "okta", State: back.Get("state"), Code: back.Get("code"), Binding: st.Binding}); !errors.Is(err, ErrProvider) {
		t.Fatal(err)
	}
	if _, err := o.m.OIDCBegin(o.ctx, "okta"); !errors.Is(err, ErrProvider) {
		t.Fatal(err)
	}
	broken = false
	st, _ = o.m.OIDCBegin(o.ctx, "okta")
	back = o.authorize(st.URL)
	o.idp.Close()
	if _, err := o.m.OIDCFinish(o.ctx, OIDCCallback{Provider: "okta", State: back.Get("state"), Code: back.Get("code"), Binding: st.Binding}); !errors.Is(err, ErrProvider) {
		t.Fatal(err)
	}
	if _, err := o.m.OIDCBegin(o.ctx, "entra"); !errors.Is(err, ErrProvider) {
		t.Fatal(err)
	}
}

func TestLinkAdmin(t *testing.T) {
	o := newOIDCFixture(t, nil)
	u, err := o.m.Get(o.ctx, "ana")
	if err != nil || len(u.Identities) != 1 || u.Identities[0].Bound || u.Identities[0].Provider != "okta" {
		t.Fatal(u, err)
	}
	o.enroll("bob", store.ScopeRead)
	for want, call := range map[error]func() error{
		ErrInvalid:  func() error { _, err := o.m.Link(o.ctx, "bob", "nope", "b@x.com"); return err },
		ErrConflict: func() error { _, err := o.m.Link(o.ctx, "bob", "okta", "ANA@example.com"); return err },
		ErrNotFound: func() error { _, err := o.m.Link(o.ctx, "nobody", "okta", "n@x.com"); return err },
	} {
		if err := call(); !errors.Is(err, want) {
			t.Errorf("%v: %v", want, err)
		}
	}
	for _, e := range []string{"", "x", "@x.com", "x@", "a b@x.com", strings.Repeat("a", 250) + "@x.com"} {
		if _, err := o.m.Link(o.ctx, "bob", "okta", e); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", e, err)
		}
	}
	if _, err := o.m.Unlink(o.ctx, "bob", "okta"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := o.m.Unlink(o.ctx, "nobody", "okta"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	// Unlinking signs out the sessions the link opened.
	res, err := o.signIn("okta")
	if err != nil {
		t.Fatal(err)
	}
	if u, err := o.m.Unlink(o.ctx, "ana", "okta"); err != nil || len(u.Identities) != 0 {
		t.Fatal(u, err)
	}
	if _, err := o.m.Account(o.ctx, res.Cookie); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
}

// TestOIDCTableGone breaks one table at a time under each OIDC call:
// nothing panics, and no sign-in succeeds without the table it needs.
func TestOIDCTableGone(t *testing.T) {
	for _, tbl := range []string{"user_identities", "auth_flows", "user_passkeys", "ui_sessions", "users"} {
		t.Run(tbl, func(t *testing.T) {
			for _, call := range []string{"Link", "Unlink", "Get", "Begin", "Finish", "FinishStepUp", "StepUpBegin", "StepUpFinish"} {
				o := newOIDCFixture(t, nil)
				// Prepare what each call needs before breaking the table.
				st, _ := o.m.OIDCBegin(o.ctx, "okta")
				back := o.authorize(st.URL)
				cb := OIDCCallback{Provider: "okta", State: back.Get("state"), Code: back.Get("code"), Binding: st.Binding}
				o.idp.Next.AMR = nil
				st2, _ := o.m.OIDCBegin(o.ctx, "okta")
				back2 := o.authorize(st2.URL)
				cb2 := OIDCCallback{Provider: "okta", State: back2.Get("state"), Code: back2.Get("code"), Binding: st2.Binding}
				res, _ := o.signIn("okta")
				res2, _ := o.signIn("okta")
				su, _ := o.m.StepUpBegin(o.ctx, res2.StepUp)
				q := `DROP TABLE ` + tbl
				if tbl == "users" {
					q = `ALTER TABLE users RENAME TO users_gone`
				}
				if _, err := o.st.DB().ExecContext(o.ctx, q); err != nil {
					t.Fatal(err)
				}
				var err error
				signedIn := false
				switch call {
				case "Link":
					_, err = o.m.Link(o.ctx, "ana", "entra", "a@x.com")
				case "Unlink":
					_, err = o.m.Unlink(o.ctx, "ana", "okta")
				case "Get":
					_, err = o.m.Get(o.ctx, "ana")
				case "Begin":
					_, err = o.m.OIDCBegin(o.ctx, "okta")
				case "Finish":
					var r *OIDCResult
					r, err = o.m.OIDCFinish(o.ctx, cb)
					signedIn = err == nil && r.Cookie != ""
				case "FinishStepUp":
					_, err = o.m.OIDCFinish(o.ctx, cb2)
				case "StepUpBegin":
					_, err = o.m.StepUpBegin(o.ctx, res.StepUp)
				case "StepUpFinish":
					var c string
					c, _, err = o.m.StepUpFinish(o.ctx, su.Flow, o.ana.auth.Get(su.Options))
					signedIn = c != ""
				}
				// A sign-in with the provider's MFA needs no passkey.
				if signedIn && (call != "Finish" || tbl != "user_passkeys") {
					t.Errorf("%s signed in without %s", call, tbl)
				}
				_ = err
			}
		})
	}
}
