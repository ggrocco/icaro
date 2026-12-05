package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestVaultCommands(t *testing.T) {
	startDaemon(t)
	const secret = "hunter2-very-secret"

	restore := withStdio(t, secret+"\n")
	out, err := runCLI(t, "", "vault", "set", "gh", "--url", "https://github.com/login", "--field", "username=bot")
	restore()
	if err != nil || !strings.Contains(out, "stored gh (login: password, username)") {
		t.Fatalf("set: %v\n%s", err, out)
	}
	restore = withStdio(t, "tok-abcdef-123456")
	out, err = runCLI(t, "", "vault", "set", "api", "--kind", "token")
	restore()
	if err != nil || !strings.Contains(out, "stored api (token: token)") {
		t.Fatalf("set token: %v\n%s", err, out)
	}

	// Secret fields never come from argv.
	failCLI(t, "never taken from the command line", "vault", "set", "x", "--field", "password="+secret)
	failCLI(t, "want NAME=VALUE", "vault", "set", "x", "--field", "novalue")
	restore = withStdio(t, "a")
	_, err = runCLI(t, "", "vault", "set", "x", "--secret", "password", "--secret", "token")
	restore()
	if err == nil || !strings.Contains(err.Error(), "stdin can carry only one value") {
		t.Fatalf("two secrets on stdin: %v", err)
	}
	failCLI(t, "given twice", "vault", "set", "x", "--field", "notes=a", "--secret", "notes")
	restore = withStdio(t, "\n")
	_, err = runCLI(t, "", "vault", "set", "empty")
	restore()
	if err == nil || !strings.Contains(err.Error(), "empty password") {
		t.Fatalf("empty: %v", err)
	}
	restore = withStdio(t, "v")
	_, err = runCLI(t, "", "vault", "set", "bad name!")
	restore()
	if err == nil {
		t.Fatal("invalid name accepted")
	}

	failCLI(t, "--profile is required", "vault", "grant", "gh")
	// project.Root resolves symlinks (macOS temp dirs live under /var -> /private/var).
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wantCLI(t, []string{"vault", "grant", "gh", "--profile", "browser"}, "gh granted to profile browser (any project)")
	wantCLI(t, []string{"vault", "grant", "gh", "--profile", "codex", "--project", repo}, "gh granted to profile codex ("+repo+")")
	failCLI(t, "not found", "vault", "grant", "missing", "--profile", "browser")

	out = wantCLI(t, []string{"vault", "ls"}, "NAME", "gh", "login", "password,username", "browser", "codex@"+repo, "https://github.com/login", "api")
	if strings.Contains(out, secret) {
		t.Fatal("ls printed a value")
	}
	if out := wantCLI(t, []string{"vault", "list", "--json"}, `"name": "gh"`); strings.Contains(out, secret) {
		t.Fatal("ls --json printed a value")
	}

	wantCLI(t, []string{"vault", "revoke", "gh", "--profile", "codex", "--project", repo}, "gh revoked from profile codex")
	if out, err := runCLI(t, "n\n", "vault", "rm", "api"); err != nil || !strings.Contains(out, "Delete vault entry api?") {
		t.Fatalf("rm declined: %v\n%s", err, out)
	}
	mustCLI(t, "vault", "rm", "api", "--yes")

	out = wantCLI(t, []string{"vault", "audit"}, "TIME", "set", "grant", "revoke", "delete", "list", "local")
	if strings.Contains(out, secret) {
		t.Fatal("audit printed a value")
	}
	wantCLI(t, []string{"vault", "audit", "--entry", "gh", "--action", "grant", "--since", "1h", "--limit", "5", "--session", "", "--json"}, `"action": "grant"`)
}

func TestOrDash(t *testing.T) {
	if orDash("") != "-" || orDash("x") != "x" {
		t.Fatal("orDash")
	}
}
