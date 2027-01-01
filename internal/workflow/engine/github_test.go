package engine

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/session"
	"icaro/internal/store"
)

// fakeGitHub records grants and revocations (tests may hold a mutex).
type fakeGitHub struct {
	mu      sync.Mutex
	grants  []string // run/step/attempt repos perms installation base
	revokes []string
	err     error
}

func (g *fakeGitHub) GrantGitHub(_ context.Context, req *store.StepGitHubGrant, base string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return nil, g.err
	}
	perms := req.Permissions
	profile := req.Profile
	if profile == "" {
		profile = "-"
	}
	g.grants = append(g.grants, strings.Join([]string{req.StepID, itoa(req.Attempt), strings.Join(req.Repositories, ","), perms["contents"] + "/" + perms["metadata"], itoa(int(req.Installation)), base, profile, strings.Join(req.Push, ",")}, " "))
	return []string{"GITHUB_TOKEN=icaro-injected.gh-X.y", "GIT_CONFIG_COUNT=2"}, nil
}

func (g *fakeGitHub) RevokeGitHub(_ context.Context, runID, stepID string, attempt int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.revokes = append(g.revokes, stepID+" "+itoa(attempt))
}

func (g *fakeGitHub) snapshot() (grants, revokes []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.grants...), append([]string(nil), g.revokes...)
}

func itoa(i int) string { return strconv.Itoa(i) }

type relayEgress struct{}

func (relayEgress) Ensure(_ context.Context, profile string, _ []string) (container.Attachment, error) {
	return container.Attachment{Network: "icaro-egress-" + profile, Env: []string{"HTTPS_PROXY=http://icaro-egress:3128", "NO_PROXY=localhost"}, Inject: "http://icaro-egress:3129"}, nil
}

const githubWorkflow = `
version: 1
name: push-it
steps:
  - id: push
    image: img
    retry: 1
    github:
      repositories: ["${{ trigger.repo }}", "acme/lib", "ACME/lib"]
      permissions: {contents: write}
      push: ["icaro/issue-${{ trigger.n }}", "icaro/x-*"]
    env: {GIT_CONFIG_COUNT: "9"}
    command: git push
`

func TestGitHubStepGrantsAndRevokes(t *testing.T) {
	f := newFixture(t)
	gh := &fakeGitHub{}
	f.deps.GitHub, f.deps.Egress = gh, relayEgress{}
	f.cfg.GitHubCeiling = map[string]string{"contents": "write", "metadata": "read"}
	tries := 0
	f.docker.OnStart = func(c *docker.FakeContainer) docker.Behavior {
		tries++
		if tries == 1 {
			return docker.Behavior{ExitCode: 1}
		}
		return docker.Behavior{}
	}
	run := f.enqueue(githubWorkflow, map[string]any{"repo": "acme/app", "installation_id": float64(77), "n": float64(7)})
	_, stop := f.start()
	defer stop()
	if got := f.wait(run.ID, store.RunSucceeded, store.RunFailed); got.Status != store.RunSucceeded {
		t.Fatal(f.dump(run.ID))
	}
	grants, revokes := gh.snapshot()
	if len(grants) != 2 || grants[0] != "push 1 acme/app,acme/lib write/read 77 http://icaro-egress:3129 - icaro/issue-7,icaro/x-*" || !strings.HasPrefix(grants[1], "push 2 ") {
		t.Fatal(grants)
	}
	if strings.Join(revokes, ";") != "push 1;push 2" {
		t.Fatal("each attempt's access is revoked when it ends:", revokes)
	}
	env := strings.Join(f.containersForStep("push")[0].Spec.Env, "\n")
	for _, want := range []string{"GITHUB_TOKEN=icaro-injected.gh-X.y", "GIT_CONFIG_COUNT=2", "NO_PROXY=localhost,icaro-egress", "HTTPS_PROXY=http://icaro-egress:3128"} {
		if !strings.Contains(env, want) {
			t.Fatalf("missing %s in\n%s", want, env)
		}
	}
	if strings.Contains(env, "GIT_CONFIG_COUNT=9") {
		t.Fatal("the relay's git configuration wins over the step's")
	}
}

func TestGitHubStepRefusals(t *testing.T) {
	cases := []struct {
		name, msg string
		gh        GitHubAccess
		ceiling   map[string]string
		trigger   map[string]any
	}{
		{"no access", "not available in this daemon", nil, nil, map[string]any{"repo": "acme/app", "n": 1}},
		{"ceiling", "contents: write exceeds integrations.github.step_permissions (contents: read, metadata: read)", &fakeGitHub{}, nil, map[string]any{"repo": "acme/app", "n": 1}},
		{"bad repo", "github.repositories[0]", &fakeGitHub{}, map[string]string{"contents": "write"}, map[string]any{"repo": "--upload-pack=x", "n": 1}},
		{"secret", "contains a secret value", &fakeGitHub{}, map[string]string{"contents": "write"}, map[string]any{"repo": "acme/s3cr3tvalue", "n": 1}},
		{"bad push", "github.push[0]: push entry \"icaro/issue-a..b\" is not a valid branch name", &fakeGitHub{}, map[string]string{"contents": "write"}, map[string]any{"repo": "acme/app", "n": "a..b"}},
		{"push secret", "github.push[0] contains a secret value", &fakeGitHub{}, map[string]string{"contents": "write"}, map[string]any{"repo": "acme/app", "n": "s3cr3tvalue"}},
		{"push render", "github.push[0]:", &fakeGitHub{}, map[string]string{"contents": "write"}, map[string]any{"repo": "acme/app", "n": map[string]any{"x": 1}}},
		{"grant fails", "github: no relay", &fakeGitHub{err: errors.New("no relay")}, map[string]string{"contents": "write"}, map[string]any{"repo": "acme/app", "n": 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.deps.Egress = relayEgress{}
			if tc.gh != nil {
				f.deps.GitHub = tc.gh
			}
			f.deps.Secrets = fakeSecrets{"TOKEN": "s3cr3tvalue"}
			f.cfg.GitHubCeiling = tc.ceiling
			run := f.enqueue(strings.Replace(githubWorkflow, "    retry: 1\n", "", 1), tc.trigger)
			_, stop := f.start()
			defer stop()
			f.wait(run.ID, store.RunSucceeded, store.RunFailed)
			if st := f.step(run.ID, "push"); st.Status != store.StepFailed || !strings.Contains(st.Error, tc.msg) {
				t.Fatalf("%s: %q", st.Status, st.Error)
			}
			if len(f.containersForStep("push")) != 0 {
				t.Fatal("no container without its access")
			}
		})
	}
}

func TestGitHubStepReattachKeepsItsGrant(t *testing.T) {
	f := newFixture(t)
	gh := &fakeGitHub{}
	f.deps.GitHub, f.deps.Egress = gh, relayEgress{}
	f.cfg.GitHubCeiling = map[string]string{"contents": "write"}
	f.docker.OnStart = func(*docker.FakeContainer) docker.Behavior {
		return docker.Behavior{Duration: 500 * time.Millisecond}
	}
	run := f.enqueue(githubWorkflow, map[string]any{"repo": "acme/app", "n": 1})
	_, stop := f.start()
	for deadline := time.Now().Add(20 * time.Second); ; {
		if time.Now().After(deadline) {
			t.Fatal("the step never started:", f.dump(run.ID))
		}
		if st := f.step(run.ID, "push"); st.Status == store.StepRunning && st.ContainerID != "" {
			if c := f.docker.Container(st.ContainerID); c != nil && c.Started {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop() // daemon shutdown: the container and its grant stay
	if _, revokes := gh.snapshot(); len(revokes) != 0 {
		t.Fatal("a shutdown leaves the running attempt's access alone:", revokes)
	}
	_, stop2 := f.start()
	defer stop2()
	f.wait(run.ID, store.RunSucceeded, store.RunFailed)
	grants, revokes := gh.snapshot()
	if len(grants) != 1 || strings.Join(revokes, ";") != "push 1" {
		t.Fatal("re-attach reuses the grant, and the end revokes it:", grants, revokes)
	}
}

func TestMergeEnv(t *testing.T) {
	got := strings.Join(mergeEnv([]string{"A=1", "NO_PROXY=x,icaro-egress", "no_proxy=", "bad"}, []string{"A=2", "NO_PROXY=icaro-egress", "B=3", "junk"}), " ")
	if got != "A=2 B=3 NO_PROXY=x,icaro-egress no_proxy=icaro-egress" {
		t.Fatal(got)
	}
	if installationOf(map[string]any{"installation_id": "12"}) != 12 || installationOf(map[string]any{"installation_id": float64(-1)}) != 0 || installationOf(nil) != 0 {
		t.Fatal("installationOf")
	}
}

// relayAgents gives agent steps an egress proxy with the relay.
type relayAgents struct{ *fakeAgents }

func (r relayAgents) StartAgentStep(ctx context.Context, req session.AgentStepRequest) (*session.AgentStep, error) {
	as, err := r.fakeAgents.StartAgentStep(ctx, req)
	if as != nil {
		as.Egress.Inject = "http://icaro-egress:3129"
	}
	return as, err
}

const githubAgentWorkflow = `
version: 1
name: implement
steps:
  - id: code
    agent: {profile: coder, prompt: "fix issue ${{ trigger.n }}"}
    github:
      repositories: ["${{ trigger.repo }}"]
      permissions: {contents: write}
      push: ["icaro/issue-${{ trigger.n }}"]
`

func TestGitHubAgentStep(t *testing.T) {
	f, ag := agentFixture(t)
	gh := &fakeGitHub{}
	f.deps.GitHub, f.deps.Agents = gh, relayAgents{ag}
	f.cfg.GitHubCeiling = map[string]string{"contents": "write", "metadata": "read"}
	out := fixtureStream(t, "codex", "step-edit")
	f.docker.OnStart = func(*docker.FakeContainer) docker.Behavior { return docker.Behavior{Stdout: out} }
	run := f.enqueue(githubAgentWorkflow, map[string]any{"repo": "acme/app", "n": float64(7)})
	_, stop := f.start()
	defer stop()
	if got := f.wait(run.ID, store.RunSucceeded, store.RunFailed); got.Status != store.RunSucceeded {
		t.Fatal(f.dump(run.ID))
	}
	grants, revokes := gh.snapshot()
	if len(grants) != 1 || grants[0] != "code 1 acme/app write/read 0 http://icaro-egress:3129 coder icaro/issue-7" {
		t.Fatal("the agent profile's relay serves the grant:", grants)
	}
	if strings.Join(revokes, ";") != "code 1" {
		t.Fatal(revokes)
	}
	env := strings.Join(f.containersForStep("code")[0].Spec.Env, "\n")
	for _, want := range []string{"GITHUB_TOKEN=icaro-injected.gh-X.y", "GIT_CONFIG_COUNT=2", "NO_PROXY=icaro-egress", "HTTPS_PROXY=http://agent-proxy:3128"} {
		if !strings.Contains(env, want) {
			t.Fatalf("missing %s in\n%s", want, env)
		}
	}
}

func TestGitHubAgentStepRefused(t *testing.T) {
	f, ag := agentFixture(t)
	gh := &fakeGitHub{}
	f.deps.GitHub = gh
	f.cfg.GitHubCeiling = map[string]string{"contents": "write"}
	run := f.enqueue(githubAgentWorkflow, map[string]any{"repo": "acme/app", "n": float64(7)})
	_, stop := f.start()
	defer stop()
	f.wait(run.ID, store.RunSucceeded, store.RunFailed)
	// The fake grant refuses nothing; the agent profile's proxy has no
	// relay, so the fake records an empty base.
	grants, revokes := gh.snapshot()
	if len(grants) != 1 || !strings.Contains(grants[0], " 0  coder ") || strings.Join(revokes, ";") != "code 1" {
		t.Fatal(grants, revokes)
	}
	gh.err = errors.New("no relay")
	run = f.enqueue(githubAgentWorkflow, map[string]any{"repo": "acme/app", "n": float64(8)})
	f.wait(run.ID, store.RunSucceeded, store.RunFailed)
	if st := f.step(run.ID, "code"); st.Status != store.StepFailed || !strings.Contains(st.Error, "github: no relay") {
		t.Fatalf("%s %q", st.Status, st.Error)
	}
	if started, finished := ag.counts(); started != 2 || finished != 2 {
		t.Fatal("the step session ends with the refused attempt:", started, finished)
	}
}
