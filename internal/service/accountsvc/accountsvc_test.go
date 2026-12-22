package accountsvc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"icaro/internal/accounts"
	"icaro/internal/service"
)

// fake answers every call with err, or with a zero value.
type fake struct {
	err    error
	result *OIDCResult
}

func (f *fake) Create(context.Context, NewUser) (*User, string, error) {
	return &User{Name: "a"}, "ice_x/y", f.err
}
func (f *fake) List(context.Context) ([]User, error)                  { return nil, f.err }
func (f *fake) Get(context.Context, string) (*User, error)            { return &User{}, f.err }
func (f *fake) Update(context.Context, string, Update) (*User, error) { return &User{}, f.err }
func (f *fake) Disable(context.Context, string) (*User, error)        { return &User{}, f.err }
func (f *fake) Enable(context.Context, string) (*User, error)         { return &User{}, f.err }
func (f *fake) Reset(context.Context, string) (*User, string, error)  { return &User{}, "ice_r", f.err }
func (f *fake) Delete(context.Context, string) error                  { return f.err }
func (f *fake) LoginCode(context.Context, string) (string, error)     { return "icu_c", f.err }
func (f *fake) EnrollBegin(context.Context, string) (*EnrollStart, error) {
	return &EnrollStart{}, f.err
}
func (f *fake) EnrollFinish(context.Context, EnrollFinish) (*accounts.Enrolled, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &accounts.Enrolled{Cookie: "c", Principal: Principal{Name: "a"}, RecoveryCodes: []string{"r"}}, nil
}
func (f *fake) PasskeyBegin(context.Context) (*PasskeyStart, error) { return &PasskeyStart{}, f.err }
func (f *fake) PasskeyFinish(context.Context, string, *AssertionResponse) (string, *Principal, error) {
	return "c", &Principal{Name: "a"}, f.err
}
func (f *fake) Fallback(context.Context, string, string, string) (string, *Principal, error) {
	return "c", &Principal{Name: "a"}, f.err
}
func (f *fake) Account(context.Context, string) (*Account, error) { return &Account{}, f.err }
func (f *fake) AddPasskeyBegin(context.Context, string) (*PasskeyCreate, error) {
	return &PasskeyCreate{}, f.err
}
func (f *fake) AddPasskeyFinish(context.Context, string, string, string, *RegistrationResponse) (*Passkey, error) {
	return &Passkey{}, f.err
}
func (f *fake) RemovePasskey(context.Context, string, string) error          { return f.err }
func (f *fake) TOTPBegin(context.Context, string) (*TOTPStart, error)        { return &TOTPStart{}, f.err }
func (f *fake) TOTPFinish(context.Context, string, string, string) error     { return f.err }
func (f *fake) RegenerateRecovery(context.Context, string) ([]string, error) { return nil, f.err }
func (f *fake) Providers() []ProviderInfo                                    { return []ProviderInfo{{Name: "okta"}} }
func (f *fake) Link(context.Context, string, string, string) (*User, error)  { return &User{}, f.err }
func (f *fake) Unlink(context.Context, string, string) (*User, error)        { return &User{}, f.err }
func (f *fake) OIDCBegin(context.Context, string) (*OIDCStart, error)        { return &OIDCStart{}, f.err }
func (f *fake) OIDCFinish(context.Context, OIDCCallback) (*OIDCResult, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.result, nil
}
func (f *fake) StepUpBegin(context.Context, string) (*PasskeyStart, error) {
	return &PasskeyStart{}, f.err
}
func (f *fake) StepUpFinish(context.Context, string, *AssertionResponse) (string, *Principal, error) {
	return "c", &Principal{Name: "a"}, f.err
}

func calls(s *Service) []func() error {
	ctx := context.Background()
	return []func() error{
		func() error { _, err := s.Create(ctx, NewUser{}); return err },
		func() error { _, err := s.List(ctx); return err },
		func() error { _, err := s.Get(ctx, "a"); return err },
		func() error { _, err := s.Update(ctx, "a", Update{}); return err },
		func() error { _, err := s.Disable(ctx, "a"); return err },
		func() error { _, err := s.Enable(ctx, "a"); return err },
		func() error { _, err := s.Reset(ctx, "a"); return err },
		func() error { return s.Delete(ctx, "a") },
		func() error { _, err := s.LoginLink(ctx, "a"); return err },
		func() error { _, err := s.EnrollBegin(ctx, "ice_x"); return err },
		func() error { _, err := s.EnrollFinish(ctx, EnrollFinish{}); return err },
		func() error { _, err := s.PasskeyBegin(ctx); return err },
		func() error { _, err := s.PasskeyFinish(ctx, "f", nil); return err },
		func() error { _, err := s.Fallback(ctx, "a", "c", "1"); return err },
		func() error { _, err := s.Account(ctx, "c"); return err },
		func() error { _, err := s.AddPasskeyBegin(ctx, "c"); return err },
		func() error { _, err := s.AddPasskeyFinish(ctx, "c", "f", "n", nil); return err },
		func() error { return s.RemovePasskey(ctx, "c", "id") },
		func() error { _, err := s.TOTPBegin(ctx, "c"); return err },
		func() error { return s.TOTPFinish(ctx, "c", "f", "1") },
		func() error { _, err := s.RegenerateRecovery(ctx, "c"); return err },
		func() error { _, err := s.Link(ctx, "a", "okta", "a@x.com"); return err },
		func() error { _, err := s.Unlink(ctx, "a", "okta"); return err },
		func() error { _, err := s.OIDCBegin(ctx, "okta"); return err },
		func() error { _, err := s.StepUpBegin(ctx, "icf_x"); return err },
		func() error { _, err := s.StepUpFinish(ctx, "f", nil); return err },
	}
}

func TestPassThrough(t *testing.T) {
	s := New(&fake{}, "http://localhost:8787/")
	for i, c := range calls(s) {
		if err := c(); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	ctx := context.Background()
	c, _ := s.Create(ctx, NewUser{})
	if c.EnrollURL != "http://localhost:8787/ui/#/enroll/ice_x%2Fy" || c.ExpiresIn != 86400 {
		t.Fatalf("%+v", c)
	}
	if l, _ := s.LoginLink(ctx, "a"); l != "http://localhost:8787/ui/#/signin/icu_c" || s.Base() != "http://localhost:8787" {
		t.Fatal(l)
	}
	if us, _ := s.List(ctx); us == nil {
		t.Fatal("list must be an empty slice, not null")
	}
	if e, _ := s.EnrollFinish(ctx, EnrollFinish{}); e.Cookie != "c" || e.Principal.Name != "a" || len(e.RecoveryCodes) != 1 {
		t.Fatalf("%+v", e)
	}
}

func TestRequired(t *testing.T) {
	s := New(&fake{}, "")
	var br *service.BadRequest
	if _, err := s.EnrollBegin(context.Background(), " "); !errors.As(err, &br) {
		t.Fatal(err)
	}
	if _, err := s.Fallback(context.Background(), "a", "", "1"); !errors.As(err, &br) {
		t.Fatal(err)
	}
}

func TestMapErr(t *testing.T) {
	cases := []struct {
		in    error
		check func(error) bool
		msg   string
	}{
		{accounts.ErrSignIn, func(e error) bool { return errors.Is(e, service.ErrUnauthorized) }, "sign-in failed"},
		{accounts.ErrUnauthorized, func(e error) bool { return errors.Is(e, service.ErrUnauthorized) }, "user account"},
		{accounts.ErrStale, func(e error) bool { return errors.Is(e, service.ErrForbidden) }, "sign in again"},
		{accounts.ErrNotFound, func(e error) bool { return errors.Is(e, service.ErrNotFound) }, "not found"},
		{accounts.ErrConflict, func(e error) bool { return errors.Is(e, service.ErrConflict) }, "exists"},
		{accounts.ErrLastPasskey, func(e error) bool { return errors.Is(e, service.ErrConflict) }, "add another"},
		{fmt.Errorf("%w: bad name", accounts.ErrInvalid), func(e error) bool { var br *service.BadRequest; return errors.As(e, &br) }, "bad name"},
		{errors.New("disk"), func(e error) bool { return e.Error() == "disk" }, "disk"},
	}
	for _, c := range cases {
		for i, call := range calls(New(&fake{err: c.in}, "")) {
			err := call()
			if !c.check(err) || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("%v call %d: %v", c.in, i, err)
			}
		}
	}
	if strings.Contains(mapErr(fmt.Errorf("%w: bad", accounts.ErrInvalid)).Error(), "accounts:") {
		t.Fatal("the package prefix must not reach the client")
	}
}

func TestOIDC(t *testing.T) {
	ctx := context.Background()
	if u := CallbackURL("https://icaro.example.com/", "okta"); u != "https://icaro.example.com/api/v1/auth/oidc/okta/callback" {
		t.Fatal(u)
	}
	f := &fake{result: &OIDCResult{Cookie: "c", Principal: &Principal{Name: "a"}}}
	s := New(f, "http://localhost:8787")
	if p := s.Providers(); len(p) != 1 || p[0].Name != "okta" {
		t.Fatal(p)
	}
	if to, sess := s.OIDCFinish(ctx, OIDCCallback{}); to != "http://localhost:8787/ui/#/" || sess.Cookie != "c" || sess.Principal.Name != "a" {
		t.Fatal(to, sess)
	}
	f.result = &OIDCResult{StepUp: "icf_a/b"}
	if to, sess := s.OIDCFinish(ctx, OIDCCallback{}); to != "http://localhost:8787/ui/#/oidc/stepup/icf_a%2Fb" || sess != nil {
		t.Fatal(to, sess)
	}
	f.err = accounts.ErrSignIn
	if to, sess := s.OIDCFinish(ctx, OIDCCallback{}); to != "http://localhost:8787/ui/#/oidc/failed" || sess != nil {
		t.Fatal(to, sess)
	}
	f.err = fmt.Errorf("%w: okta", accounts.ErrProvider)
	if to, _ := s.OIDCFinish(ctx, OIDCCallback{}); to != "http://localhost:8787/ui/#/oidc/unavailable" {
		t.Fatal(to)
	}
	var up *service.Upstream
	if _, err := s.OIDCBegin(ctx, "okta"); !errors.As(err, &up) || !strings.Contains(err.Error(), "passkey") {
		t.Fatal(err)
	}
	var br *service.BadRequest
	if _, err := s.Link(ctx, "a", "", "a@x.com"); !errors.As(err, &br) {
		t.Fatal(err)
	}
	if _, err := s.StepUpBegin(ctx, " "); !errors.As(err, &br) {
		t.Fatal(err)
	}
}
