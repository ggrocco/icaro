package workflow

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"icaro/internal/expr"
	"icaro/internal/gitref"
)

// GitHub step access (ADR 0041). An image step's `github` field names the
// repositories it may reach and the permissions of the installation token
// the relay mints for it; integrations.github.step_permissions caps them.

// GitHubPermissions are the repository permissions a step's installation
// token may be minted with: GitHub's names for repository-level App
// permissions. Organisation and account permissions are left out, since a
// step's token covers its repositories only.
var GitHubPermissions = map[string]bool{
	"actions": true, "administration": true, "attestations": true, "checks": true,
	"contents": true, "deployments": true, "discussions": true, "environments": true,
	"issues": true, "merge_queues": true, "metadata": true, "packages": true,
	"pages": true, "pull_requests": true, "repository_hooks": true, "repository_projects": true,
	"secret_scanning_alerts": true, "secrets": true, "security_events": true,
	"statuses": true, "vulnerability_alerts": true, "workflows": true,
}

// DefaultGitHubStepPermissions is the operator ceiling when
// integrations.github.step_permissions is unset, and what a step gets
// when it names no permissions.
func DefaultGitHubStepPermissions() map[string]string {
	return map[string]string{"contents": "read", "metadata": "read"}
}

// CheckGitHubPermissions checks a permission map's names and levels; it
// serves both the step field and the config ceiling.
func CheckGitHubPermissions(perms map[string]string) error {
	for _, name := range sortedKeys(perms) {
		if !GitHubPermissions[name] {
			return fmt.Errorf("%q is not a GitHub repository permission", name)
		}
		if lvl := perms[name]; lvl != "read" && lvl != "write" {
			return fmt.Errorf("permission %s is %q; use read or write", name, lvl)
		}
	}
	return nil
}

// GitHubStepPermissions are the permissions a step's token is minted
// with: the ones it names, or the default, and always metadata: read,
// which every GitHub App token carries.
func GitHubStepPermissions(g *GitHubSpec) map[string]string {
	out := map[string]string{}
	src := g.Permissions
	if len(src) == 0 {
		src = DefaultGitHubStepPermissions()
	}
	for k, v := range src {
		out[k] = v
	}
	if out["metadata"] == "" {
		out["metadata"] = "read"
	}
	return out
}

// ExceedsGitHubCeiling returns the permissions of perms above ceiling,
// sorted, as name: level. metadata: read comes with every App token, so
// it is always within the ceiling.
func ExceedsGitHubCeiling(perms, ceiling map[string]string) []string {
	var over []string
	for _, name := range sortedKeys(perms) {
		if name == "metadata" && perms[name] == "read" {
			continue
		}
		got, max := perms[name], ceiling[name]
		if max == "" || (got == "write" && max != "write") {
			over = append(over, name+": "+got)
		}
	}
	return over
}

var githubRepoName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)

// CheckGitHubRepository checks a rendered entry of github.repositories:
// owner/name, as GitHub spells them.
func CheckGitHubRepository(s string) error {
	if !githubRepoName.MatchString(s) || strings.HasSuffix(s, ".git") || strings.Contains(s, "/.") {
		return fmt.Errorf("%q is not a GitHub repository (owner/name)", s)
	}
	return nil
}

// CeilingHint says where the ceiling is set.
const CeilingHint = "raise integrations.github.step_permissions in the daemon's config to allow it"

// checkGitHubShape checks the field on non-image steps and the
// permissions against the ceiling.
func (v *validator) checkGitHubShape(i int, st *StepSpec) {
	if st.GitHub == nil {
		return
	}
	base := v.stepPath(i) + "/github"
	if k := st.Kind(); k != KindImage && k != KindAgent {
		v.add(base, fmt.Sprintf("github is only valid on image and agent steps; this is a %s step", k), "uses actions get their GitHub token from the integration")
		return
	}
	if len(st.GitHub.Repositories) == 0 {
		v.add(base+"/repositories", "name at least one repository (owner/name)")
	}
	if err := CheckGitHubPermissions(st.GitHub.Permissions); err != nil {
		v.add(base+"/permissions", err.Error(), "use GitHub's App permission names, such as contents, pull_requests or issues, with read or write")
		return
	}
	writes := st.GitHub.Permissions["contents"] == "write"
	switch {
	case writes && len(st.GitHub.Push) == 0:
		v.add(base+"/push", "contents: write needs a push list: the branches the step may push to", "add push: [icaro/issue-${{ trigger.issue_number }}], or a prefix such as icaro/*")
	case !writes && len(st.GitHub.Push) > 0:
		v.add(base+"/push", "push needs contents: write", "add contents: write to permissions, or remove push")
	}
	ceiling := v.opts.GitHubCeiling
	if ceiling == nil {
		return // a stored version re-parsed by the engine, which checks at grant time
	}
	if over := ExceedsGitHubCeiling(GitHubStepPermissions(st.GitHub), ceiling); len(over) > 0 {
		v.add(base+"/permissions", fmt.Sprintf("%s exceeds integrations.github.step_permissions (%s)", strings.Join(over, ", "), PermString(ceiling)), CeilingHint)
	}
}

// checkGitHubRepos checks each repository: owner/name as written, or a
// template without secrets (the names are stored with the step run), and
// each push entry the same way.
func (v *validator) checkGitHubRepos(i int, st *StepSpec) {
	if st.GitHub == nil || (st.Kind() != KindImage && st.Kind() != KindAgent) {
		return
	}
	for j, p := range st.GitHub.Push {
		path := fmt.Sprintf("%s/github/push/%d", v.stepPath(i), j)
		if !expr.Contains(p) {
			if err := gitref.ValidatePushPattern(p); err != nil {
				v.add(path, err.Error(), "write a branch name, such as icaro/issue-7, or a prefix ending in *, such as icaro/*")
			}
			continue
		}
		t, err := expr.ParseTemplate(p)
		if err != nil {
			v.addExpr(path, "invalid expression: ", err)
			continue
		}
		v.checkRefsNoSecrets(path, t.Refs(), i, "github.push cannot read secrets", "the push list is stored with the step run and shown in refusals")
	}
	for j, r := range st.GitHub.Repositories {
		path := fmt.Sprintf("%s/github/repositories/%d", v.stepPath(i), j)
		if !expr.Contains(r) {
			if err := CheckGitHubRepository(r); err != nil {
				v.add(path, err.Error(), "write owner/name, such as acme/app, or a template such as ${{ trigger.repo }}")
			}
			continue
		}
		t, err := expr.ParseTemplate(r)
		if err != nil {
			v.addExpr(path, "invalid expression: ", err)
			continue
		}
		v.checkRefsNoSecrets(path, t.Refs(), i, "github.repositories cannot read secrets", "the repositories are stored with the step run and shown in errors")
	}
}

// PermString renders permissions as "name: level, ...", sorted.
func PermString(p map[string]string) string {
	parts := make([]string, 0, len(p))
	for _, k := range sortedKeys(p) {
		parts = append(parts, k+": "+p[k])
	}
	return strings.Join(parts, ", ")
}

// defaultBranches are the names a push entry should not match: a step
// that pushes to the default branch skips review.
var defaultBranches = []string{"main", "master"}

// pushWarnings flags a push entry that matches a default branch name:
// main, master, or the step's repository.revision when it names a branch.
func pushWarnings(path string, st *StepSpec) Issues {
	names := append([]string(nil), defaultBranches...)
	if st.Repository != nil && st.Repository.Revision != "" && !expr.Contains(st.Repository.Revision) {
		names = append(names, st.Repository.Revision)
	}
	var out Issues
	for j, p := range st.GitHub.Push {
		if expr.Contains(p) || gitref.ValidatePushPattern(p) != nil {
			continue
		}
		for _, b := range names {
			if gitref.PushMatches(p, b) {
				out = append(out, Issue{
					Path:    fmt.Sprintf("%s/push/%d", path, j),
					Message: fmt.Sprintf("push entry %q allows the branch %s, which is usually the default branch: the step's commits would land without review", p, b),
					Hint:    "push to a branch of the step's own, such as icaro/issue-${{ trigger.issue_number }}, and open a pull request",
				})
				break
			}
		}
	}
	return out
}

// githubWarnings flags a step that may run a pull request's code with a
// write token: a fork's head commit, checked out with GitHub write
// access, is GitHub's pull_request_target risk.
func githubWarnings(s *Spec) Issues {
	var out Issues
	all := append(append([]StepSpec(nil), s.Steps...), s.Finally...)
	for i, st := range all {
		if st.GitHub == nil {
			continue
		}
		base := fmt.Sprintf("/steps/%d/github", i)
		if i >= len(s.Steps) {
			base = fmt.Sprintf("/finally/%d/github", i-len(s.Steps))
		}
		out = append(out, pushWarnings(base, &all[i])...)
		if st.Repository == nil || !readsHeadSHA(st.Repository.Revision) {
			continue
		}
		writes := []string{}
		perms := GitHubStepPermissions(st.GitHub)
		for _, k := range sortedKeys(perms) {
			if perms[k] == "write" {
				writes = append(writes, k)
			}
		}
		if len(writes) == 0 {
			continue
		}
		sort.Strings(writes)
		path := fmt.Sprintf("/steps/%d/github/permissions", i)
		if i >= len(s.Steps) {
			path = fmt.Sprintf("/finally/%d/github/permissions", i-len(s.Steps))
		}
		out = append(out, Issue{
			Path:    path,
			Message: fmt.Sprintf("the step checks out a pull request's head commit, which a fork may have written, and asks for write access (%s); that code runs with the step's GitHub token", strings.Join(writes, ", ")),
			Hint:    "check out the base branch for steps that write, or split the work: a read-only step that runs the pull request's code, and a writing step that runs only trusted code",
		})
	}
	return out
}

// readsHeadSHA reports whether a revision template reads a pull request's
// head commit.
func readsHeadSHA(rev string) bool {
	if !expr.Contains(rev) {
		return false
	}
	t, err := expr.ParseTemplate(rev)
	if err != nil {
		return false
	}
	for _, r := range t.Refs() {
		if len(r.Path) >= 2 && r.Path[0] == "trigger" && strings.Join(r.Path[1:], ".") == "head_sha" {
			return true
		}
		if len(r.Path) >= 4 && r.Path[0] == "trigger" && r.Path[len(r.Path)-2] == "head" && r.Path[len(r.Path)-1] == "sha" {
			return true
		}
	}
	return false
}
