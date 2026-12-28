package engine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"icaro/internal/expr"
	"icaro/internal/workflow"
)

// githubEnv grants an image step's attempt its GitHub access (ADR 0041)
// and returns the container's variables: the repositories rendered and
// checked, the permissions within the operator's ceiling, and the relay
// of the run's egress proxy.
func (rx *runExec) githubEnv(ctx context.Context, st *workflow.StepSpec, env expr.Env, attempt int) ([]string, error) {
	e := rx.e
	if e.d.GitHub == nil {
		return nil, errors.New("github: GitHub step access is not available in this daemon (configure the GitHub App)")
	}
	repos := make([]string, 0, len(st.GitHub.Repositories))
	seen := map[string]bool{}
	for i, tmpl := range st.GitHub.Repositories {
		r, err := expr.RenderString(tmpl, env)
		if err != nil {
			return nil, fmt.Errorf("github.repositories[%d]: %w", i, err)
		}
		r = strings.TrimSpace(r)
		if rx.redact.RedactString(r) != r {
			return nil, fmt.Errorf("github.repositories[%d] contains a secret value", i)
		}
		if err := workflow.CheckGitHubRepository(r); err != nil {
			return nil, fmt.Errorf("github.repositories[%d]: %w", i, err)
		}
		if k := strings.ToLower(r); !seen[k] {
			seen[k] = true
			repos = append(repos, r)
		}
	}
	perms := workflow.GitHubStepPermissions(st.GitHub)
	ceiling := e.cfg.GitHubCeiling
	if ceiling == nil {
		ceiling = workflow.DefaultGitHubStepPermissions()
	}
	if over := workflow.ExceedsGitHubCeiling(perms, ceiling); len(over) > 0 {
		return nil, fmt.Errorf("github: %s exceeds integrations.github.step_permissions (%s); %s", strings.Join(over, ", "), workflow.PermString(ceiling), workflow.CeilingHint)
	}
	trigger, _ := env["trigger"].(map[string]any)
	genv, err := e.d.GitHub.GrantGitHub(ctx, rx.run.ID, st.ID, attempt, repos, perms, installationOf(trigger), rx.attach.Inject)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}
	if rx.attach.Inject != "" {
		if u, err := url.Parse(rx.attach.Inject); err == nil && u.Hostname() != "" {
			genv = append(genv, "NO_PROXY="+u.Hostname())
		}
	}
	return genv, nil
}

// installationOf reads trigger.installation_id, as a number or a string.
func installationOf(trigger map[string]any) int64 {
	var id int64
	switch v := trigger["installation_id"].(type) {
	case float64:
		id = int64(v)
	case string:
		_, _ = fmt.Sscan(v, &id)
	}
	if id < 0 {
		return 0
	}
	return id
}

// mergeEnv sets more over env (KEY=VALUE lists): later keys win, except
// NO_PROXY and no_proxy, whose hosts are joined. The result is sorted.
func mergeEnv(env, more []string) []string {
	vars := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k] = v
		}
	}
	for _, kv := range more {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if k == "NO_PROXY" {
			for _, name := range []string{"NO_PROXY", "no_proxy"} {
				if old := vars[name]; old != "" && !hasHost(old, v) {
					vars[name] = old + "," + v
				} else if old == "" {
					vars[name] = v
				}
			}
			continue
		}
		vars[k] = v
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+vars[k])
	}
	return out
}

func hasHost(list, host string) bool {
	for _, h := range strings.Split(list, ",") {
		if strings.TrimSpace(h) == host {
			return true
		}
	}
	return false
}
