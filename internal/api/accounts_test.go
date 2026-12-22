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

func newAcctEnv(t *testing.T, trusted bool) *acctEnv {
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
		RP: webauthn.RP{ID: "localhost", Origins: []string{acctOrigin}}})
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
