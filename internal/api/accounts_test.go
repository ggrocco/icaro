package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"icaro/internal/accounts"
	"icaro/internal/crypto"
	"icaro/internal/oidc/oidctest"
	"icaro/internal/service"
	"icaro/internal/service/accountsvc"
	"icaro/internal/store"
	"icaro/internal/webauthn"
	wt "icaro/internal/webauthn/webauthntest"
)

const acctOrigin = "http://localhost:8787"

type acctEnv struct {
	*uiEnv
	s   *Server
	m   *accounts.Manager
	now time.Time
}

func newAcctEnv(t *testing.T, trusted bool, providers ...accounts.Provider) *acctEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.NewKey()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := service.New(service.Options{Store: st, Key: key, LogsDir: t.TempDir(), Log: quiet})
	s := New(svc, quiet)
	e := &acctEnv{s: s, now: time.Now()}
	e.m = accounts.New(accounts.Options{Store: st, Key: key, Log: quiet, Now: func() time.Time { return e.now },
		RP: webauthn.RP{ID: "localhost", Origins: []string{acctOrigin}}, Providers: providers})
	RegisterAccounts(s, accountsvc.New(e.m, acctOrigin+"/"))
	s.RegisterUI(UIOptions{Assets: fstest.MapFS{"index.html": {Data: []byte("x")}}, TrustLoopback: trusted,
		Open: func() (string, error) { return "http://127.0.0.1:1", nil }})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	plain, hash, _ := crypto.NewToken()
	if _, err := st.CreateToken(ctx, "admin-tok", hash, store.ScopeAdmin); err != nil {
		t.Fatal(err)
	}
	e.uiEnv = &uiEnv{t: t, srv: srv, svc: svc, token: plain}
	return e
}

// bearer sends a request with the admin token.
func (e *acctEnv) bearer(method, path, body string) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (e *acctEnv) totp(secret []byte) string {
	e.now = e.now.Add(30 * time.Second)
	return accountsTOTP(secret, e.now)
}

// enroll creates a user over the API and enrolls them in browser b.
func (e *acctEnv) enroll(b *http.Client, name, scope string) (*wt.Authenticator, []byte, []string) {
	e.t.Helper()
	code, body := e.bearer("POST", "/api/v1/users", mustJSON(map[string]string{"name": name, "scope": scope}))
	if code != http.StatusCreated {
		e.t.Fatalf("create = %d %s", code, body)
	}
	created := decode[accountsvc.Created](e.t, body)
	if !strings.HasPrefix(created.EnrollURL, acctOrigin+"/ui/#/enroll/ice_") || created.ExpiresIn != 86400 {
		e.t.Fatalf("created: %+v", created)
	}
	code, body = e.do(b, "POST", "/api/v1/auth/enroll/begin", mustJSON(map[string]string{"code": created.EnrollCode}), true)
	if code != http.StatusOK {
		e.t.Fatalf("begin = %d %s", code, body)
	}
	st := decode[accountsvc.EnrollStart](e.t, body)
	secret, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(st.TOTPSecret)
	a := wt.New("localhost", acctOrigin, webauthn.AlgES256)
	fin := accountsvc.EnrollFinish{Code: created.EnrollCode, Flow: st.Flow, Credential: a.Create(st.Options), PasskeyName: "Laptop", TOTP: accountsTOTP(secret, e.now)}
	code, body = e.do(b, "POST", "/api/v1/auth/enroll/finish", mustJSON(fin), true)
	if code != http.StatusOK {
		e.t.Fatalf("finish = %d %s", code, body)
	}
	out := decode[struct {
		Name          string   `json:"name"`
		Method        string   `json:"method"`
		RecoveryCodes []string `json:"recovery_codes"`
	}](e.t, body)
	if out.Name != name || out.Method != accounts.MethodPasskey || len(out.RecoveryCodes) != accounts.RecoveryCodes {
		e.t.Fatalf("enrolled: %+v", out)
	}
	return a, secret, out.RecoveryCodes
}

func TestAccountsSignInOverHTTP(t *testing.T) {
	e := newAcctEnv(t, false)
	if code, body := e.do(http.DefaultClient, "GET", "/api/v1/auth/mode", "", false); code != 200 || !strings.Contains(body, `"accounts"`) {
		t.Fatalf("mode = %d %s", code, body)
	}
	// A token no longer opens a browser session.
	if code, body := e.do(e.browser(), "POST", "/api/v1/ui/login", mustJSON(map[string]string{"token": e.token}), true); code != http.StatusForbidden || !strings.Contains(body, "passkey") {
		t.Fatalf("token login = %d %s", code, body)
	}
	// Every ceremony route needs the CSRF header.
	for _, p := range []string{"/api/v1/auth/enroll/begin", "/api/v1/auth/enroll/finish", "/api/v1/auth/passkey/begin", "/api/v1/auth/passkey/finish", "/api/v1/auth/fallback"} {
		if code, _ := e.do(http.DefaultClient, "POST", p, "{}", false); code != http.StatusForbidden {
			t.Fatalf("%s without CSRF = %d", p, code)
		}
	}

	b := e.browser()
	auth, secret, recovery := e.enroll(b, "alice", "write")
	if code, body := e.do(b, "GET", "/api/v1/ui/me", "", false); code != 200 || !strings.Contains(body, `"alice"`) || !strings.Contains(body, `"write"`) {
		t.Fatalf("me = %d %s", code, body)
	}
	if code, body := e.do(b, "GET", "/api/v1/account", "", false); code != 200 || !strings.Contains(body, `"Laptop"`) || !strings.Contains(body, `"recent": true`) {
		t.Fatalf("account = %d %s", code, body)
	}
	// A write user is not an admin.
	if code, _ := e.do(b, "GET", "/api/v1/users", "", false); code != http.StatusForbidden {
		t.Fatalf("users as write = %d", code)
	}

	// Passkey sign-in in a new browser.
	b2 := e.browser()
	code, body := e.do(b2, "POST", "/api/v1/auth/passkey/begin", "", true)
	if code != 200 {
		t.Fatalf("passkey begin = %d %s", code, body)
	}
	ps := decode[accountsvc.PasskeyStart](t, body)
	if ps.Options.UserVerification != "required" || len(ps.Options.AllowCredentials) != 0 {
		t.Fatalf("options: %+v", ps.Options)
	}
	code, body = e.do(b2, "POST", "/api/v1/auth/passkey/finish", mustJSON(map[string]any{"flow": ps.Flow, "credential": auth.Get(ps.Options)}), true)
	if code != 200 || !strings.Contains(body, `"passkey"`) {
		t.Fatalf("passkey finish = %d %s", code, body)
	}
	if code, _ := e.do(b2, "GET", "/api/v1/ui/me", "", false); code != 200 {
		t.Fatalf("me after passkey = %d", code)
	}
	// A replayed assertion: the flow is spent.
	if code, _ := e.do(e.browser(), "POST", "/api/v1/auth/passkey/finish", mustJSON(map[string]any{"flow": ps.Flow, "credential": auth.Get(ps.Options)}), true); code != http.StatusBadRequest {
		t.Fatalf("replayed flow = %d", code)
	}

	// Fallback: every failure is the same 401.
	b3 := e.browser()
	for _, in := range []map[string]string{
		{"name": "alice", "code": recovery[0], "totp": "000000"},
		{"name": "alice", "code": "wrong-wrong", "totp": e.totp(secret)},
		{"name": "nobody", "code": recovery[0], "totp": e.totp(secret)},
	} {
		code, body := e.do(b3, "POST", "/api/v1/auth/fallback", mustJSON(in), true)
		if code != http.StatusUnauthorized || !strings.Contains(body, "sign-in failed") {
			t.Fatalf("fallback %v = %d %s", in, code, body)
		}
	}
	if code, _ := e.do(b3, "POST", "/api/v1/auth/fallback", `{"name":"alice"}`, true); code != http.StatusBadRequest {
		t.Fatalf("incomplete fallback = %d", code)
	}
	code, body = e.do(b3, "POST", "/api/v1/auth/fallback", mustJSON(map[string]string{"name": "alice", "code": recovery[0], "totp": e.totp(secret)}), true)
	if code != 200 || !strings.Contains(body, accounts.MethodRecovery) {
		t.Fatalf("fallback = %d %s", code, body)
	}

	// The signed-in user's own routes.
	e.now = time.Now() // the enrollment session is recent again
	code, body = e.do(b, "POST", "/api/v1/account/passkeys/begin", "", true)
	if code != 200 {
		t.Fatalf("add begin = %d %s", code, body)
	}
	pc := decode[accountsvc.PasskeyCreate](t, body)
	phone := wt.New("localhost", acctOrigin, webauthn.AlgEdDSA)
	code, body = e.do(b, "POST", "/api/v1/account/passkeys/finish", mustJSON(map[string]any{"flow": pc.Flow, "name": "Phone", "credential": phone.Create(pc.Options)}), true)
	if code != 200 || !strings.Contains(body, `"Phone"`) {
		t.Fatalf("add finish = %d %s", code, body)
	}
	pk := decode[accountsvc.Passkey](t, body)
	if code, _ := e.do(b, "DELETE", "/api/v1/account/passkeys/"+pk.ID, "", true); code != http.StatusNoContent {
		t.Fatalf("remove = %d", code)
	}
	acct := decode[accountsvc.Account](t, func() string { _, b := e.do(b, "GET", "/api/v1/account", "", false); return b }())
	if code, body := e.do(b, "DELETE", "/api/v1/account/passkeys/"+acct.PasskeyList[0].ID, "", true); code != http.StatusConflict || !strings.Contains(body, "last passkey") {
		t.Fatalf("remove last = %d %s", code, body)
	}
	code, body = e.do(b, "POST", "/api/v1/account/totp/begin", "", true)
	if code != 200 {
		t.Fatalf("totp begin = %d", code)
	}
	ts := decode[accountsvc.TOTPStart](t, body)
	ns, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(ts.Secret)
	if code, _ := e.do(b, "POST", "/api/v1/account/totp/finish", mustJSON(map[string]string{"flow": ts.Flow, "code": accountsTOTP(ns, e.now)}), true); code != http.StatusNoContent {
		t.Fatalf("totp finish = %d", code)
	}
	if code, _ := e.do(b, "POST", "/api/v1/account/totp/finish", mustJSON(map[string]string{"flow": ts.Flow, "code": "1"}), true); code != http.StatusBadRequest {
		t.Fatalf("spent totp flow = %d", code)
	}
	if code, body := e.do(b, "POST", "/api/v1/account/recovery-codes", "", true); code != 200 || len(decode[map[string][]string](t, body)["recovery_codes"]) != accounts.RecoveryCodes {
		t.Fatalf("regenerate = %d %s", code, body)
	}
	// Changes need a recent sign-in.
	e.now = e.now.Add(time.Hour)
	if code, body := e.do(b, "POST", "/api/v1/account/recovery-codes", "", true); code != http.StatusForbidden || !strings.Contains(body, "sign in again") {
		t.Fatalf("stale = %d %s", code, body)
	}
	// Bad bodies.
	for _, p := range []string{"/api/v1/account/passkeys/finish", "/api/v1/account/totp/finish"} {
		if code, _ := e.do(b, "POST", p, "{", true); code != http.StatusBadRequest {
			t.Fatalf("%s bad JSON = %d", p, code)
		}
	}
	// A bearer token is no user account.
	if code, _ := e.bearer("GET", "/api/v1/account", ""); code != http.StatusUnauthorized {
		t.Fatalf("account with a token = %d", code)
	}
}

func TestAccountsAdminOverHTTP(t *testing.T) {
	e := newAcctEnv(t, false)
	if code, body := e.bearer("POST", "/api/v1/users", `{"name":"Bad Name"}`); code != http.StatusBadRequest || !strings.Contains(body, "must match") {
		t.Fatalf("bad name = %d %s", code, body)
	}
	if code, _ := e.bearer("POST", "/api/v1/users", `{`); code != http.StatusBadRequest {
		t.Fatal(code)
	}
	b := e.browser()
	_, secret, _ := e.enroll(b, "alice", "admin")
	// The admin user can manage users from the browser.
	if code, body := e.do(b, "GET", "/api/v1/users", "", false); code != 200 || !strings.Contains(body, `"alice"`) {
		t.Fatalf("list = %d %s", code, body)
	}
	if code, _ := e.bearer("POST", "/api/v1/users", `{"name":"alice"}`); code != http.StatusConflict {
		t.Fatalf("duplicate = %d", code)
	}
	if code, _ := e.bearer("POST", "/api/v1/users", `{"name":"bob"}`); code != http.StatusCreated {
		t.Fatal(code)
	}
	if code, body := e.bearer("GET", "/api/v1/users/bob", ""); code != 200 || !strings.Contains(body, `"pending"`) {
		t.Fatalf("get = %d %s", code, body)
	}
	if code, _ := e.bearer("GET", "/api/v1/users/nobody", ""); code != http.StatusNotFound {
		t.Fatal(code)
	}
	if code, body := e.bearer("PATCH", "/api/v1/users/bob", `{"scope":"write","display_name":"Bob"}`); code != 200 || !strings.Contains(body, `"Bob"`) {
		t.Fatalf("update = %d %s", code, body)
	}
	if code, _ := e.bearer("PATCH", "/api/v1/users/bob", `{`); code != http.StatusBadRequest {
		t.Fatal(code)
	}
	if code, body := e.bearer("POST", "/api/v1/users/bob/disable", ""); code != 200 || !strings.Contains(body, `"disabled"`) {
		t.Fatalf("disable = %d %s", code, body)
	}
	if code, body := e.bearer("POST", "/api/v1/users/bob/enable", ""); code != 200 || !strings.Contains(body, `"pending"`) {
		t.Fatalf("enable = %d %s", code, body)
	}
	if code, body := e.bearer("POST", "/api/v1/users/alice/reset", ""); code != 200 || !strings.Contains(body, "enroll_url") {
		t.Fatalf("reset = %d %s", code, body)
	}
	if code, _ := e.do(b, "GET", "/api/v1/ui/me", "", false); code != http.StatusUnauthorized {
		t.Fatal("reset must end the session")
	}
	if code, _ := e.bearer("DELETE", "/api/v1/users/bob", ""); code != http.StatusNoContent {
		t.Fatal(code)
	}
	if code, _ := e.bearer("DELETE", "/api/v1/users/bob", ""); code != http.StatusNotFound {
		t.Fatal(code)
	}
	_ = secret
	// Bad ceremony bodies.
	for _, p := range []string{"/api/v1/auth/enroll/begin", "/api/v1/auth/enroll/finish", "/api/v1/auth/passkey/finish", "/api/v1/auth/fallback"} {
		if code, _ := e.do(e.browser(), "POST", p, "{", true); code != http.StatusBadRequest {
			t.Fatalf("%s bad JSON = %d", p, code)
		}
	}
	if code, _ := e.do(e.browser(), "POST", "/api/v1/auth/enroll/begin", `{"code":""}`, true); code != http.StatusBadRequest {
		t.Fatal(code)
	}
}

// TestAccountsLoginLink: the socket mints a login code for a user;
// together with a TOTP code it signs in.
func TestAccountsLoginLink(t *testing.T) {
	e := newAcctEnv(t, true)
	_, secret, _ := e.enroll(e.browser(), "alice", "read")
	link := func(body string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ui/link", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), localKey, true))
		rec := httptest.NewRecorder()
		e.s.Handler().ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	code, out := link("")
	if code != 200 || out["url"] != acctOrigin+"/ui/#/" || out["accounts"] != true || out["trusted"] != true {
		t.Fatalf("plain link = %d %v", code, out)
	}
	if code, _ := link(`{"user":"nobody"}`); code != http.StatusNotFound {
		t.Fatalf("unknown user = %d", code)
	}
	if code, _ := link(`{`); code != http.StatusBadRequest {
		t.Fatal(code)
	}
	code, out = link(`{"user":"alice"}`)
	u, _ := out["url"].(string)
	if code != 200 || !strings.HasPrefix(u, acctOrigin+"/ui/#/signin/icu_") {
		t.Fatalf("user link = %d %v", code, out)
	}
	lc := strings.TrimPrefix(u, acctOrigin+"/ui/#/signin/")
	if code, body := e.do(e.browser(), "POST", "/api/v1/auth/fallback", mustJSON(map[string]string{"name": "alice", "code": lc, "totp": e.totp(secret)}), true); code != 200 || !strings.Contains(body, accounts.MethodLoginCode) {
		t.Fatalf("login code = %d %s", code, body)
	}
}

// accountsTOTP is the RFC 6238 code (SHA-1, 6 digits, 30 s) at now.
func accountsTOTP(secret []byte, now time.Time) string {
	m := hmac.New(sha1.New, secret)
	_ = binary.Write(m, binary.BigEndian, uint64(now.Unix()/30)) //nolint:gosec // positive
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:off+4])&0x7fffffff)%1_000_000)
}

// newOIDCEnv is newAcctEnv with the fake IdP as provider "okta", and an
// enrolled admin ana linked to it.
func newOIDCEnv(t *testing.T) (*acctEnv, *oidctest.IdP, *wt.Authenticator) {
	t.Helper()
	idp := oidctest.New(t)
	client := *idp.Provider(accountsvc.CallbackURL(acctOrigin, "okta"))
	e := newAcctEnv(t, false, accounts.Provider{Name: "okta", Label: "Okta", Client: client})
	a, _, _ := e.enroll(e.browser(), "ana", store.ScopeAdmin)
	if code, body := e.bearer("POST", "/api/v1/users/ana/identities", `{"provider":"okta","email":"ana@example.com"}`); code != 200 || !strings.Contains(body, `"provider": "okta"`) {
		t.Fatalf("link = %d %s", code, body)
	}
	return e, idp, a
}

// noFollow is a browser that shows redirects instead of following them.
func (e *acctEnv) noFollow() *http.Client {
	b := e.browser()
	b.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return b
}

// get sends a GET and returns the status and Location.
func (e *acctEnv) get(b *http.Client, u string) (int, string) {
	e.t.Helper()
	if strings.HasPrefix(u, acctOrigin) {
		u = e.srv.URL + strings.TrimPrefix(u, acctOrigin)
	}
	resp, err := b.Get(u)
	if err != nil {
		e.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// oidcSignIn runs start, the IdP and the callback in browser b, and
// returns where the callback sent it.
func (e *acctEnv) oidcSignIn(b *http.Client, idp *oidctest.IdP) string {
	e.t.Helper()
	code, to := e.get(b, e.srv.URL+"/api/v1/auth/oidc/okta/start")
	if code != http.StatusFound || !strings.HasPrefix(to, idp.URL) {
		e.t.Fatalf("start = %d %s", code, to)
	}
	back, err := idp.Authorize(to)
	if err != nil {
		e.t.Fatal(err)
	}
	code, to = e.get(b, back.String())
	if code != http.StatusSeeOther {
		e.t.Fatalf("callback = %d %s", code, to)
	}
	return to
}

func TestOIDCOverHTTP(t *testing.T) {
	e, idp, a := newOIDCEnv(t)
	if code, body := e.do(http.DefaultClient, "GET", "/api/v1/auth/mode", "", false); code != 200 || !strings.Contains(body, `"label": "Okta"`) {
		t.Fatalf("mode = %d %s", code, body)
	}
	// With MFA at the IdP: signed in straight away.
	b := e.noFollow()
	if to := e.oidcSignIn(b, idp); to != acctOrigin+"/ui/#/" {
		t.Fatal(to)
	}
	if code, body := e.do(b, "GET", "/api/v1/account", "", false); code != 200 || !strings.Contains(body, `"method": "oidc:okta"`) {
		t.Fatalf("account = %d %s", code, body)
	}
	// Without: the passkey step-up page.
	idp.Next.AMR = []string{"pwd"}
	b = e.noFollow()
	to := e.oidcSignIn(b, idp)
	prefix := acctOrigin + "/ui/#/oidc/stepup/"
	if !strings.HasPrefix(to, prefix) {
		t.Fatal(to)
	}
	if code, _ := e.do(b, "GET", "/api/v1/account", "", false); code != http.StatusUnauthorized {
		t.Fatalf("signed in before the step-up: %d", code)
	}
	tok := strings.TrimPrefix(to, prefix)
	code, body := e.do(b, "POST", "/api/v1/auth/oidc/stepup/begin", mustJSON(map[string]string{"token": tok}), true)
	if code != 200 {
		t.Fatalf("stepup begin = %d %s", code, body)
	}
	st := decode[accountsvc.PasskeyStart](t, body)
	code, body = e.do(b, "POST", "/api/v1/auth/oidc/stepup/finish", mustJSON(map[string]any{"flow": st.Flow, "credential": a.Get(st.Options)}), true)
	if code != 200 || !strings.Contains(body, `"method": "oidc:okta+passkey"`) {
		t.Fatalf("stepup finish = %d %s", code, body)
	}
	if code, body := e.do(b, "GET", "/api/v1/account", "", false); code != 200 || !strings.Contains(body, `"oidc:okta+passkey"`) {
		t.Fatalf("account = %d %s", code, body)
	}
	for _, c := range []struct{ path, body string }{
		{"/api/v1/auth/oidc/stepup/begin", `{`},
		{"/api/v1/auth/oidc/stepup/finish", `{`},
		{"/api/v1/auth/oidc/stepup/begin", `{"token":"icf_nope"}`},
	} {
		if code, _ := e.do(b, "POST", c.path, c.body, true); code < 400 || code >= 500 {
			t.Errorf("%s %s = %d", c.path, c.body, code)
		}
	}
	if code, _ := e.do(b, "POST", "/api/v1/auth/oidc/stepup/begin", `{"token":"x"}`, false); code != http.StatusForbidden {
		t.Fatalf("step-up without the CSRF header = %d", code)
	}

	// The callback in another browser (no binding cookie) is refused.
	idp.Next.AMR = []string{"mfa"}
	b = e.noFollow()
	_, start := e.get(b, e.srv.URL+"/api/v1/auth/oidc/okta/start")
	back, _ := idp.Authorize(start)
	other := e.noFollow()
	if code, to := e.get(other, back.String()); code != http.StatusSeeOther || to != acctOrigin+"/ui/#/oidc/failed" {
		t.Fatal(code, to)
	}
	if code, _ := e.do(other, "GET", "/api/v1/account", "", false); code != http.StatusUnauthorized {
		t.Fatal(code)
	}
	if code, to := e.get(b, e.srv.URL+"/api/v1/auth/oidc/nope/start"); code != http.StatusSeeOther || to != acctOrigin+"/ui/#/oidc/failed" {
		t.Fatal(code, to)
	}

	// Admin routes.
	if code, body := e.bearer("POST", "/api/v1/users/ana/identities", `{`); code != 400 {
		t.Fatal(code, body)
	}
	if code, body := e.bearer("DELETE", "/api/v1/users/ana/identities/okta", ""); code != 200 || strings.Contains(body, `"okta"`) {
		t.Fatal(code, body)
	}
	if code, _ := e.do(b, "GET", "/api/v1/account", "", false); code != http.StatusUnauthorized {
		t.Fatalf("unlink kept the session it opened: %d", code)
	}
	if code, _ := e.bearer("DELETE", "/api/v1/users/ana/identities/okta", ""); code != 404 {
		t.Fatal(code)
	}

	// The IdP down: the unavailable page.
	idp.Close()
	if code, to := e.get(e.noFollow(), e.srv.URL+"/api/v1/auth/oidc/okta/start"); code != http.StatusSeeOther || to != acctOrigin+"/ui/#/oidc/unavailable" {
		t.Fatal(code, to)
	}
}
