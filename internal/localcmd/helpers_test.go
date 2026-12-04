package localcmd

import (
	"context"
	"icaro/internal/apiclient"
	"icaro/internal/cli"
	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/integration"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOrDot(t *testing.T) {
	if orDot("") != "." || orDot("x") != "x" {
		t.Error("orDot")
	}
}

func TestPasswordPromptWithoutTerminal(t *testing.T) {
	// Without a terminal there is nobody to ask: the prompt returns "" so
	// the caller reports that ICARO_PASSWORD is needed.
	restore := withStdio(t, "")
	pw, err := passwordPrompt(&strings.Builder{}, true)()
	restore()
	if err != nil || pw != "" {
		t.Fatalf("%v %q", err, pw)
	}
}

func TestLoginArgs(t *testing.T) {
	info := &apiclient.LoginInfo{
		Image: "img", SeedDir: "/seed", User: "1000:1000", Command: []string{"claude", "login"},
		Egress: apiclient.Attachment{Network: "icaro-egress-x", Env: []string{"HTTPS_PROXY=http://p:3128"}},
	}
	args := loginArgs(info, "/s.json", true)
	joined := strings.Join(args, " ")
	for _, want := range []string{"run --rm -i -t", "--user 1000:1000", "--read-only", "--cap-drop ALL",
		"--security-opt no-new-privileges", "--security-opt seccomp=/s.json", "--network icaro-egress-x",
		"-v /seed:" + container.HomePath, "-e HTTPS_PROXY=http://p:3128"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if !slices.Equal(args[len(args)-3:], []string{"img", "claude", "login"}) {
		t.Errorf("image and command must come last: %v", args)
	}
	if slices.Contains(loginArgs(info, "/s.json", false), "-t") {
		t.Error("no -t without a terminal")
	}
}

func projectRepo(t *testing.T) string {
	t.Helper()
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "--quiet")
	writeFile(t, repo, "main.go", "package main\n\n// Hello greets.\nfunc Hello() string { return \"hi\" }\n\nfunc main() {}\n")
	if err := os.MkdirAll(filepath.Join(repo, "docs", "adr"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "docs", "adr"), "0001-use-go.md", "# ADR 0001 — Use Go\n\n**Status:** Accepted\n\nWe use Go.\n")
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "--quiet", "-m", "initial commit")
	return repo
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := integration.ExecGit(context.Background(), dir, append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main"}, args...)...); err != nil {
		t.Fatal(err)
	}
}

func layout(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := (&cli.Options{}).LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
