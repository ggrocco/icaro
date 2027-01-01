package workflow

import (
	"strings"
	"testing"
)

const githubYAML = `version: 1
name: open-pr
triggers: [{type: manual}]
steps:
  - id: push
    image: alpine
    repository: {ref: "https://github.com/acme/app"}
    github:
      repositories: ["acme/app", "${{ trigger.repo }}"]
      permissions: {contents: write, pull_requests: write}
      push: [icaro/fix]
    command: git push
`

func TestGitHubStepValid(t *testing.T) {
	ceiling := map[string]string{"contents": "write", "pull_requests": "write", "metadata": "read"}
	spec, issues, err := Parse([]byte(githubYAML), Options{GitHubCeiling: ceiling})
	if err != nil || len(issues) > 0 {
		t.Fatalf("%v %v", err, issues)
	}
	g := spec.Steps[0].GitHub
	if len(g.Repositories) != 2 || g.Permissions["contents"] != "write" {
		t.Fatalf("%+v", g)
	}
	req, _ := TriggerFields(spec)
	if strings.Join(req, ",") != "repo" {
		t.Fatalf("trigger fields from github.repositories: %v", req)
	}
	if w := Warnings(spec, Options{}); len(w) != 0 {
		t.Fatalf("no head checkout, no warning: %v", w)
	}
}

func TestGitHubStepDefaultCeiling(t *testing.T) {
	// The engine re-parses with empty options and checks the ceiling
	// itself when it grants access.
	if _, issues, _ := Parse([]byte(githubYAML), Options{}); len(issues) != 0 {
		t.Fatal(issues)
	}
	_, issues, _ := Parse([]byte(githubYAML), Options{GitHubCeiling: DefaultGitHubStepPermissions()})
	if len(issues) != 1 || issues[0].Path != "/steps/0/github/permissions" ||
		!strings.Contains(issues[0].Message, "contents: write, pull_requests: write exceeds integrations.github.step_permissions (contents: read, metadata: read)") ||
		!strings.Contains(issues[0].Hint, "integrations.github.step_permissions") {
		t.Fatal(issues)
	}
	// A step naming no permissions gets the default, within the default.
	ok := strings.Replace(githubYAML, "      permissions: {contents: write, pull_requests: write}\n      push: [icaro/fix]\n", "", 1)
	if _, issues, _ := Parse([]byte(ok), Options{GitHubCeiling: DefaultGitHubStepPermissions()}); len(issues) != 0 {
		t.Fatal(issues)
	}
}

func TestGitHubStepInvalid(t *testing.T) {
	cases := []struct{ name, step, path, msg string }{
		{"on uses", "id: aa\n    uses: github.create-issue-comment\n    github: {repositories: [acme/app]}", "/steps/0/github", "only valid on image and agent steps; this is a uses step"},
		{"bad repo", "id: aa\n    image: alpine\n    github: {repositories: [acme]}", "/steps/0/github/repositories/0", "not a GitHub repository"},
		{"git suffix", "id: aa\n    image: alpine\n    github: {repositories: [acme/app.git]}", "/steps/0/github/repositories/0", "not a GitHub repository"},
		{"secret", "id: aa\n    image: alpine\n    github: {repositories: [\"${{ secrets.REPO }}\"]}", "/steps/0/github/repositories/0", "cannot read secrets"},
		{"bad expr", "id: aa\n    image: alpine\n    github: {repositories: [\"${{ trigger. }}\"]}", "/steps/0/github/repositories/0", "invalid expression"},
		{"unknown perm", "id: aa\n    image: alpine\n    github: {repositories: [acme/app], permissions: {members: read}}", "/steps/0/github/permissions", "not a GitHub repository permission"},
		{"empty", "id: aa\n    image: alpine\n    github: {repositories: []}", "/steps/0/github/repositories", ""},
		{"write without push", "id: aa\n    image: alpine\n    github: {repositories: [acme/app], permissions: {contents: write}}", "/steps/0/github/push", "contents: write needs a push list"},
		{"push without write", "id: aa\n    image: alpine\n    github: {repositories: [acme/app], push: [icaro/x]}", "/steps/0/github/push", "push needs contents: write"},
		{"star push", "id: aa\n    image: alpine\n    github: {repositories: [acme/app], permissions: {contents: write}, push: [\"*\"]}", "/steps/0/github/push/0", "would allow every branch"},
		{"mid star", "id: aa\n    image: alpine\n    github: {repositories: [acme/app], permissions: {contents: write}, push: [\"a*b\"]}", "/steps/0/github/push/0", "may only end an entry"},
		{"push secret", "id: aa\n    image: alpine\n    github: {repositories: [acme/app], permissions: {contents: write}, push: [\"${{ secrets.B }}\"]}", "/steps/0/github/push/0", "github.push cannot read secrets"},
		{"push bad expr", "id: aa\n    image: alpine\n    github: {repositories: [acme/app], permissions: {contents: write}, push: [\"${{ trigger. }}\"]}", "/steps/0/github/push/0", "invalid expression"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, issues, err := Parse([]byte("version: 1\nname: bad-one\nsteps:\n  - "+tc.step+"\n"), Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, is := range issues {
				if strings.HasPrefix(is.Path, tc.path) && strings.Contains(is.Message, tc.msg) {
					return
				}
			}
			t.Fatalf("want %s %q, got %v", tc.path, tc.msg, issues)
		})
	}
}

func TestGitHubStepEmptyRepositories(t *testing.T) {
	// Bypassing the schema (a spec built in code) still reports it.
	v := &validator{s: &Spec{}, opts: Options{}}
	v.checkGitHubShape(0, &StepSpec{ID: "a", Image: "alpine", GitHub: &GitHubSpec{}})
	if len(v.issues) != 1 || !strings.Contains(v.issues[0].Message, "at least one repository") {
		t.Fatal(v.issues)
	}
	v.issues = nil
	v.checkGitHubRepos(0, &StepSpec{ID: "a", Uses: "x.y", GitHub: &GitHubSpec{Repositories: []string{"bad"}}})
	if len(v.issues) != 0 {
		t.Fatal("repositories of a non-image step are reported once, by the shape check")
	}
}

func TestCheckGitHubPermissions(t *testing.T) {
	if err := CheckGitHubPermissions(map[string]string{"contents": "admin"}); err == nil || !strings.Contains(err.Error(), "use read or write") {
		t.Fatal(err)
	}
	if err := CheckGitHubPermissions(map[string]string{"issues": "write", "metadata": "read"}); err != nil {
		t.Fatal(err)
	}
	got := ExceedsGitHubCeiling(map[string]string{"contents": "write", "issues": "read", "metadata": "read"}, map[string]string{"contents": "read", "metadata": "read"})
	if strings.Join(got, ";") != "contents: write;issues: read" {
		t.Fatal(got)
	}
	if over := ExceedsGitHubCeiling(map[string]string{"contents": "read", "metadata": "read"}, map[string]string{"contents": "write"}); over != nil {
		t.Fatal("read is within write")
	}
	p := GitHubStepPermissions(&GitHubSpec{Permissions: map[string]string{"issues": "write"}})
	if len(p) != 2 || p["metadata"] != "read" || p["issues"] != "write" {
		t.Fatal(p)
	}
	if p := GitHubStepPermissions(&GitHubSpec{Permissions: map[string]string{"metadata": "read"}}); len(p) != 1 {
		t.Fatal(p)
	}
}

func TestCheckGitHubRepository(t *testing.T) {
	for _, ok := range []string{"acme/app", "a/b", "my-org/repo.name_x"} {
		if err := CheckGitHubRepository(ok); err != nil {
			t.Error(ok, err)
		}
	}
	for _, bad := range []string{"", "acme", "acme/app/x", "-acme/app", "acme/.hidden", "acme/app.git", "../x", "acme/a b", "acme/app?x"} {
		if CheckGitHubRepository(bad) == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestGitHubPullRequestWarning(t *testing.T) {
	y := `version: 1
name: pr-fix
triggers: [{type: manual}]
steps:
  - id: build
    image: alpine
    repository: {ref: "https://github.com/acme/app", revision: "${{ trigger.head_sha }}"}
    github: {repositories: [acme/app], permissions: {contents: write}, push: [icaro/a]}
  - id: read-only
    image: alpine
    repository: {ref: "https://github.com/acme/app", revision: "${{ trigger.pull_request.head.sha }}"}
    github: {repositories: [acme/app]}
finally:
  - id: tidy
    image: alpine
    repository: {ref: "https://github.com/acme/app", revision: "${{ trigger.pull_request.head.sha }}"}
    github: {repositories: [acme/app], permissions: {issues: write, contents: write}, push: [icaro/b]}
  - id: base
    image: alpine
    repository: {ref: "https://github.com/acme/app", revision: main}
    github: {repositories: [acme/app], permissions: {contents: write}, push: [icaro/c]}
`
	ceiling := map[string]string{"contents": "write", "issues": "write", "metadata": "read"}
	spec, issues, err := Parse([]byte(y), Options{GitHubCeiling: ceiling})
	if err != nil || len(issues) > 0 {
		t.Fatalf("%v %v", err, issues)
	}
	w := Warnings(spec, Options{})
	if len(w) != 2 || w[0].Path != "/steps/0/github/permissions" || w[1].Path != "/finally/0/github/permissions" ||
		!strings.Contains(w[0].Message, "write access (contents)") || !strings.Contains(w[1].Message, "(contents, issues)") || w[0].Hint == "" {
		t.Fatal(w)
	}
	if readsHeadSHA("${{ trigger. }}") || readsHeadSHA("abc") || readsHeadSHA("${{ trigger.sha }}") {
		t.Fatal("not a head checkout")
	}
}

func TestGitHubOnAgentStep(t *testing.T) {
	y := `version: 1
name: implement
triggers: [{type: manual}]
steps:
  - id: code
    agent: {profile: claude, prompt: "fix it"}
    repository: {ref: "https://github.com/acme/app"}
    github:
      repositories: ["${{ trigger.repo }}"]
      permissions: {contents: write}
      push: ["icaro/issue-${{ trigger.issue_number }}"]
`
	ceiling := map[string]string{"contents": "write", "metadata": "read"}
	spec, issues, err := Parse([]byte(y), Options{GitHubCeiling: ceiling})
	if err != nil || len(issues) > 0 {
		t.Fatalf("%v %v", err, issues)
	}
	if got := spec.Steps[0].GitHub.Push; len(got) != 1 || got[0] != "icaro/issue-${{ trigger.issue_number }}" {
		t.Fatal(got)
	}
	req, _ := TriggerFields(spec)
	if strings.Join(req, ",") != "issue_number,repo" {
		t.Fatalf("trigger fields from github.push: %v", req)
	}
	if w := Warnings(spec, Options{}); len(w) != 0 {
		t.Fatal(w)
	}
}

func TestPushDefaultBranchWarning(t *testing.T) {
	y := `version: 1
name: pusher
triggers: [{type: manual}]
steps:
  - id: aa
    image: alpine
    github: {repositories: [acme/app], permissions: {contents: write}, push: [icaro/x, "ma*", "${{ trigger.b }}"]}
  - id: bb
    image: alpine
    repository: {ref: "https://github.com/acme/app", revision: trunk}
    github: {repositories: [acme/app], permissions: {contents: write}, push: [trunk, master]}
finally:
  - id: cc
    image: alpine
    github: {repositories: [acme/app], permissions: {contents: write}, push: [main]}
`
	spec, issues, err := Parse([]byte(y), Options{})
	if err != nil || len(issues) > 0 {
		t.Fatalf("%v %v", err, issues)
	}
	w := Warnings(spec, Options{})
	var paths []string
	for _, is := range w {
		paths = append(paths, is.Path)
	}
	if strings.Join(paths, " ") != "/steps/0/github/push/1 /steps/1/github/push/0 /steps/1/github/push/1 /finally/0/github/push/0" {
		t.Fatal(w)
	}
	if !strings.Contains(w[0].Message, `"ma*" allows the branch main`) || !strings.Contains(w[1].Message, "branch trunk") || w[0].Hint == "" {
		t.Fatal(w)
	}
}
