package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/apiclient"
)

const appFlow = `{"id":"f1","integration":"github","start_url":"http://127.0.0.1/github-app/start?state=s","expires_at":"2026-01-01T10:00:00Z","status":"%s"%s}`

func fastPoll(t *testing.T) {
	t.Helper()
	old := pollEvery
	pollEvery = time.Millisecond
	t.Cleanup(func() { pollEvery = old })
}

func appRoutes(status, extra string) map[string]string {
	return map[string]string{
		"POST /api/v1/integrations/github/github-app": strings.Replace(strings.Replace(appFlow, "%s", "pending", 1), "%s", "", 1),
		"GET /api/v1/github-app/flows/f1":             strings.Replace(strings.Replace(appFlow, "%s", status, 1), "%s", extra, 1),
	}
}

func TestGitHubAppCreate(t *testing.T) {
	fastPoll(t)
	var opened []string
	withConsole(t, func(c *consoleEdges) { c.open = func(u string) error { opened = append(opened, u); return nil } })
	fakeAPI(t, appRoutes("done", `,"webhook_active":false,"app":{"app_id":"42","slug":"icaro-x","install_url":"https://github.com/apps/icaro-x/installations/new"}`))

	out := wantCLI(t, []string{"integration", "github-app", "create"},
		"github-app/start?state=s", "GitHub App icaro-x (id 42) is set up",
		"https://github.com/apps/icaro-x/installations/new", "webhook is inactive")
	if len(opened) != 1 || !strings.Contains(opened[0], "state=s") {
		t.Fatalf("browser: %v\n%s", opened, out)
	}
	opened = nil
	wantCLI(t, []string{"integration", "github-app", "create", "--no-browser", "--json"}, `"app_id": "42"`)
	if len(opened) != 0 {
		t.Fatalf("--no-browser opened %v", opened)
	}
}

func TestGitHubAppCreateFails(t *testing.T) {
	fastPoll(t)
	withConsole(t, func(c *consoleEdges) { c.open = func(string) error { return nil } })
	fakeAPI(t, appRoutes("failed", `,"error":"GitHub refused the code"`))
	failCLI(t, "GitHub App setup failed: GitHub refused the code", "integration", "github-app", "create")
}

func TestGitHubAppCreateExpired(t *testing.T) {
	fastPoll(t)
	withConsole(t, func(c *consoleEdges) { c.open = func(string) error { return nil } })
	routes := appRoutes("pending", "")
	delete(routes, "GET /api/v1/github-app/flows/f1")
	fakeAPI(t, routes)
	failCLI(t, "the setup link expired", "integration", "github-app", "create")
}

func TestGitHubAppCreateRefused(t *testing.T) {
	fakeAPI(t, map[string]string{})
	failCLI(t, "not found", "integration", "github-app", "create", "--no-browser")
}

func TestWaitFlowCancelled(t *testing.T) {
	fastPoll(t)
	c := fakeAPI(t, appRoutes("pending", ""))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := waitFlow(ctx, c, &apiclient.GitHubAppFlow{ID: "f1"}); err == nil {
		t.Fatal("waitFlow ignored the cancelled context")
	}
	bad := fakeAPI(t, map[string]string{"GET /api/v1/github-app/flows/f1": `not json`})
	if _, err := waitFlow(context.Background(), bad, &apiclient.GitHubAppFlow{ID: "f1"}); err == nil {
		t.Fatal("waitFlow accepted a bad answer")
	}
}

func TestGitHubAppUse(t *testing.T) {
	key := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(key, []byte("-----BEGIN RSA PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeAPI(t, map[string]string{
		"PUT /api/v1/integrations/github/github-app": `{"app_id":"42","slug":"icaro-x"}`,
	})
	wantCLI(t, []string{"integration", "github-app", "use", "--app-id", "42", "--key-file", key}, "GitHub App icaro-x (id 42) is set up")
	wantCLI(t, []string{"integration", "github-app", "use", "--app-id", "42", "--key-file", key, "--json"}, `"slug": "icaro-x"`)
	failCLI(t, "no such file", "integration", "github-app", "use", "--app-id", "42", "--key-file", key+".missing")
	failCLI(t, "not found", "integration", "github-app", "use", "--app-id", "42", "--key-file", key, "--integration", "nope")
}

func TestIntegrationStatusGitHubApp(t *testing.T) {
	fakeAPI(t, map[string]string{
		"GET /api/v1/integrations/github/github-app": `{"integration":"github","mode":"app","host":"api.github.com","app_id":"42",
			"app":{"app_id":"42","slug":"icaro-x","install_url":"https://github.com/apps/icaro-x/installations/new"},
			"last_token_error":{"error":"401 Bad credentials","at":"2026-01-01T10:00:00Z"},
			"installations":[{"id":7,"account":"acme","target_type":"Organization","repository_selection":"all"},
			{"id":8,"account":"old","suspended":true},{"id":9,"account":"gone","removed":true,"suspended":true}]}`,
		"GET /api/v1/integrations/tok/github-app":  `{"integration":"tok","mode":"token","host":"api.github.com"}`,
		"GET /api/v1/integrations/none/github-app": `{"integration":"none","mode":"none","host":"ghe.example"}`,
	})
	wantCLI(t, []string{"integration", "status", "github"},
		"github: GitHub App (app id 42, icaro-x) on api.github.com",
		"install: https://github.com/apps/icaro-x/installations/new",
		"401 Bad credentials", "acme", "Organization", "suspended", "removed", "active")
	wantCLI(t, []string{"integration", "status", "github", "--json"}, `"mode": "app"`)
	wantCLI(t, []string{"integration", "status", "tok"}, "tok: token (tok.token)", "installations: none recorded")
	wantCLI(t, []string{"integration", "status", "none"}, "none: no credentials on ghe.example")
	failCLI(t, "not found", "integration", "status", "missing")
}
