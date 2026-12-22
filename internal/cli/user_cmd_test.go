package cli

import (
	"strings"
	"testing"
)

const userJSON = `{"name":"alice","scope":"write","status":"active","created_at":"2026-12-20T10:00:00Z","last_login_at":"2026-12-20T11:00:00Z","locked_until":"2026-12-20T12:00:00Z","passkeys":2,"totp":true,"recovery_codes":9,"identities":[{"provider":"okta","email":"alice@example.com","bound":true},{"provider":"entra","email":"a@x.com","bound":false}]}`
const createdJSON = `{"user":{"name":"bob","scope":"read","status":"pending","created_at":"2026-12-20T10:00:00Z"},"enroll_code":"ice_x","enroll_url":"http://localhost:8787/ui/#/enroll/ice_x","expires_in_seconds":86400}`

func TestUserCommands(t *testing.T) {
	fakeAPI(t, map[string]string{
		"GET /api/v1/users":                          `{"users":[` + userJSON + `]}`,
		"POST /api/v1/users":                         createdJSON,
		"PATCH /api/v1/users/alice":                  userJSON,
		"POST /api/v1/users/alice/disable":           userJSON,
		"POST /api/v1/users/alice/enable":            userJSON,
		"POST /api/v1/users/alice/reset":             createdJSON,
		"DELETE /api/v1/users/alice":                 ``,
		"POST /api/v1/users/alice/identities":        userJSON,
		"DELETE /api/v1/users/alice/identities/okta": userJSON,
		"POST /api/v1/ui/link":                       `{"url":"http://localhost:8787/ui/#/","accounts":true}`,
	})
	wantCLI(t, []string{"user", "list"}, "NAME", "alice", "write", "locked until", "2", "yes", "9")
	wantCLI(t, []string{"user", "list", "--json"}, `"recovery_codes": 9`)
	wantCLI(t, []string{"user", "list"}, "LINKED", "okta:alice@example.com, entra:a@x.com (not yet used)")
	wantCLI(t, []string{"user", "link", "alice", "--provider", "okta", "--email", "alice@example.com"}, "okta:alice@example.com")
	failCLI(t, "required flag", "user", "link", "alice", "--provider", "okta")
	wantCLI(t, []string{"user", "unlink", "alice", "--provider", "okta", "--yes"}, "alice")
	if out, err := runCLI(t, "n\n", "user", "unlink", "alice", "--provider", "okta"); err != nil || strings.Contains(out, "LINKED") {
		t.Fatalf("declined unlink: %v\n%s", err, out)
	}
	wantCLI(t, []string{"user", "add", "bob", "--scope", "read"}, "created user bob (read)", "single use, valid for 24h0m0s", "#/enroll/ice_x", "channel you trust")
	wantCLI(t, []string{"user", "add", "bob", "--json"}, `"enroll_url"`)
	wantCLI(t, []string{"user", "set", "alice", "--scope", "write", "--display-name", "A"}, "alice")
	failCLI(t, "nothing to change", "user", "set", "alice")
	wantCLI(t, []string{"user", "disable", "alice"}, "alice")
	wantCLI(t, []string{"user", "enable", "alice", "--json"}, `"name": "alice"`)
	wantCLI(t, []string{"user", "reset", "alice", "--yes"}, "reset user bob")
	wantCLI(t, []string{"user", "remove", "alice", "--yes"}, "deleted user alice")
	if out, err := runCLI(t, "n\n", "user", "remove", "alice"); err != nil || strings.Contains(out, "deleted") {
		t.Fatalf("declined remove: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "n\n", "user", "reset", "alice"); err != nil || strings.Contains(out, "enrollment link") {
		t.Fatalf("declined reset: %v\n%s", err, out)
	}
	failCLI(t, "not found", "user", "disable", "nobody")
	failCLI(t, "not found", "user", "enable", "nobody")
	failCLI(t, "not found", "user", "reset", "nobody", "--yes")
	failCLI(t, "not found", "user", "remove", "nobody", "--yes")
}

func TestUIUserLink(t *testing.T) {
	fakeAPI(t, map[string]string{"POST /api/v1/ui/link": `{"url":"http://localhost:8787/ui/#/signin/icu_x","accounts":true,"expires_in_seconds":120}`})
	wantCLI(t, []string{"ui", "--user", "alice", "--print"}, "#/signin/icu_x", "valid for 120s; alice also enters their authenticator code")
	fakeAPI(t, map[string]string{"POST /api/v1/ui/link": `{"url":"http://localhost:8787/ui/#/","accounts":true}`})
	wantCLI(t, []string{"ui", "--print"}, "http://localhost:8787/ui/#/\n", "sign in with your passkey")
	fakeAPI(t, map[string]string{
		"GET /api/v1/sessions/s1": `{"id":"s1","status":"running"}`,
		"POST /api/v1/ui/link":    `{"url":"http://localhost:8787/ui/#/","accounts":true,"trusted":true}`,
	})
	wantCLI(t, []string{"session", "desktop", "s1", "--print"}, "http://localhost:8787/ui/#/sessions/s1/desktop\n", "no sign-in needed")
	fakeAPI(t, map[string]string{"POST /api/v1/ui/link": `{"url":"http://127.0.0.1:8787/ui/?token=abc","expires_in_seconds":60}`})
	failCLI(t, "needs auth.mode: accounts", "ui", "--user", "alice", "--print")
}
