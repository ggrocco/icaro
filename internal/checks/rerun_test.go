package checks

import (
	"context"
	"errors"
	"strings"
	"testing"

	"icaro/internal/integration"
	"icaro/internal/store"
	"icaro/internal/workflow"
)

// rerunCatalog has GitHub's two reporters: runs can be asked to rerun,
// status cannot.
type rerunCatalog struct{}

func (rerunCatalog) Reporter(integ, name string) (workflow.ReporterInfo, bool) {
	target := map[string]workflow.InputInfo{"repo": {Type: "string", Required: true}, "sha": {Type: "string", Required: true}}
	switch {
	case integ != "github":
		return workflow.ReporterInfo{}, false
	case name == "" || name == "runs":
		return workflow.ReporterInfo{Integration: "github", Name: "runs", Fallback: "status", Rerun: true, Target: target}, true
	case name == "status":
		return workflow.ReporterInfo{Integration: "github", Name: "status", Target: target}, true
	}
	return workflow.ReporterInfo{}, false
}

type fakeEnqueuer struct {
	reqs []workflow.EnqueueRequest
	err  error
}

func (e *fakeEnqueuer) EnqueueRun(_ context.Context, r workflow.EnqueueRequest) (workflow.EnqueueResult, error) {
	if e.err != nil {
		return workflow.EnqueueResult{}, e.err
	}
	e.reqs = append(e.reqs, r)
	return workflow.EnqueueResult{RunID: "new-" + r.RerunOf}, nil
}

const ghSpec = `
version: 1
name: ci
triggers:
  - type: manual
checks:
  - integration: github
    name: lint
    target: { repo: "${{ trigger.repo }}", sha: "${{ trigger.sha }}" }
    steps: [build]
    rerun: true
steps:
  - id: build
    image: alpine
  - id: test
    image: alpine
`

const sha = "ce587453ced02b1526dfb4cb910479d431683101"

type rerunFixture struct {
	*fixture
	enq *fakeEnqueuer
	rr  *Rerunner
	app string
}

func newRerunFixture(t *testing.T) *rerunFixture {
	f := &rerunFixture{fixture: newFixture(t), enq: &fakeEnqueuer{}, app: "2345"}
	f.r.o.Catalog = rerunCatalog{}
	f.rr = &Rerunner{Store: f.st, Enqueue: f.enq, Catalog: rerunCatalog{}, AppID: func(context.Context) (string, error) { return f.app, nil }}
	return f
}

// reported is a run of spec whose checks were recorded.
func (f *rerunFixture) reported(t *testing.T, spec, trigger string) *store.Run {
	t.Helper()
	run := f.run(t, spec, trigger)
	f.r.sync(context.Background(), run.ID)
	f.reports()
	return run
}

func checkRun(ext, sha string, app any) integration.EventResult {
	return integration.EventResult{Event: "check_run.rerequested", Payload: map[string]any{
		"app_id": app, "external_id": ext, "repo": "acme/app", "head_sha": sha, "sender": "octocat",
	}}
}

func observe(f *rerunFixture, evs ...integration.EventResult) []integration.WorkflowResult {
	return f.rr.ObserveEvents(context.Background(), "github", "d1", evs)
}

// Re-run on a check this daemon reported reruns its run: the same
// version and trigger, attributed to who pressed it.
func TestRerunFromCheckRun(t *testing.T) {
	f := newRerunFixture(t)
	run := f.reported(t, ghSpec, `{"repo":"acme/app","sha":"`+sha+`","n":1}`)
	for _, ext := range []string{"icaro:" + run.ID, "icaro:" + run.ID + ":build"} {
		f.enq.reqs = nil
		res := observe(f, checkRun(ext, sha, float64(2345)))
		if len(res) != 1 || res[0].RunID != "new-"+run.ID || res[0].RerunOf != run.ID || res[0].Workflow != "ci" || res[0].Event != "check_run.rerequested" {
			t.Fatalf("%s: %+v", ext, res)
		}
		r := f.enq.reqs[0]
		if r.Workflow != "ci" || r.Version != run.WorkflowVersion || r.RerunOf != run.ID || r.Actor != "github:octocat" || r.Trigger["n"] != float64(1) ||
			r.DeliveryID != "d1" || r.IdempotencyKey != "rerun:d1:"+run.ID || r.TriggerKind != "manual" {
			t.Fatalf("%+v", r)
		}
	}
}

func TestRerunRefusals(t *testing.T) {
	f := newRerunFixture(t)
	run := f.reported(t, ghSpec, `{"repo":"acme/app","sha":"`+sha+`"}`)
	noRerun := f.reported(t, strings.Replace(ghSpec, "    rerun: true\n", "", 1), `{"repo":"acme/app","sha":"`+sha+`"}`)
	f.forge.pick = "status"
	fellBack := f.reported(t, ghSpec, `{"repo":"acme/app","sha":"`+sha+`"}`)
	f.forge.pick = ""
	other := sha[:39] + "0"
	cases := []struct {
		ev   integration.EventResult
		want string
	}{
		{checkRun("icaro:"+run.ID, sha, float64(999)), "belongs to GitHub App 999"},
		{checkRun("ci-123", sha, float64(2345)), "does not name an icaro run"},
		{checkRun("icaro:", sha, float64(2345)), "does not name an icaro run"},
		{checkRun("icaro:01NOPE", sha, float64(2345)), "is not a run of this daemon"},
		{checkRun("icaro:"+run.ID+":nope", sha, float64(2345)), "reported no github check"},
		{checkRun("icaro:"+run.ID, other, float64(2345)), "not acme/app at " + other},
		{checkRun("icaro:"+noRerun.ID, sha, float64(2345)), "does not set rerun"},
		{checkRun("icaro:"+fellBack.ID, sha, float64(2345)), "reported through status, which cannot be asked to rerun"},
		{integration.EventResult{Event: "check_suite.rerequested", Payload: map[string]any{"app_id": float64(2345), "repo": "acme/app", "head_sha": "zz"}}, "is not a hex id"},
		{integration.EventResult{Event: "check_suite.rerequested", Payload: map[string]any{"app_id": float64(2345), "repo": "other/app", "head_sha": sha}}, "no run with rerun reported to other/app"},
	}
	for _, c := range cases {
		res := observe(f, c.ev)
		if len(res) != 1 || res[0].RunID != "" || !strings.HasPrefix(res[0].Skipped, "rerun refused: ") || !strings.Contains(res[0].Skipped, c.want) {
			t.Errorf("%v: %+v", c.ev.Payload, res)
		}
	}
	if len(f.enq.reqs) != 0 {
		t.Fatalf("refusals start nothing: %+v", f.enq.reqs)
	}
	// Not github, not a rerun event, or a failed event: nothing to say.
	if res := f.rr.ObserveEvents(context.Background(), "gitlab", "d1", []integration.EventResult{checkRun("icaro:"+run.ID, sha, float64(2345))}); res != nil {
		t.Fatal(res)
	}
	if res := observe(f, integration.EventResult{Event: "push"}, integration.EventResult{Event: "check_run.rerequested", Error: "bad"}); res != nil {
		t.Fatal(res)
	}

	f.app = ""
	if res := observe(f, checkRun("icaro:"+run.ID, sha, float64(2345))); !strings.Contains(res[0].Skipped, "the GitHub App is not configured") {
		t.Fatal(res)
	}
	f.rr.AppID = func(context.Context) (string, error) { return "", errors.New("store locked") }
	if res := observe(f, checkRun("icaro:"+run.ID, sha, float64(2345))); res[0].Error != "rerun: store locked" || res[0].Workflow != "(rerun)" {
		t.Fatal(res)
	}
	f.rr.AppID = func(context.Context) (string, error) { return "2345", nil }
	f.enq.err = errors.New("workflow ci is disabled")
	if res := observe(f, checkRun("icaro:"+run.ID, sha, float64(2345))); res[0].Error != "workflow ci is disabled" || res[0].RerunOf != run.ID {
		t.Fatal(res)
	}
	if res := (&Rerunner{}).ObserveEvents(context.Background(), "github", "d1", []integration.EventResult{checkRun("x", sha, 1.0)}); !strings.Contains(res[0].Skipped, "not available") {
		t.Fatal(res)
	}
}

// check_suite.rerequested reruns, per workflow, the latest run that
// reported to the suite's commit with rerun set.
func TestRerunFromCheckSuite(t *testing.T) {
	f := newRerunFixture(t)
	trigger := `{"repo":"acme/app","sha":"` + sha + `"}`
	f.reported(t, ghSpec, trigger)
	latest := f.reported(t, ghSpec, trigger)
	res := observe(f, integration.EventResult{Event: "check_suite.rerequested", Payload: map[string]any{"app_id": float64(2345), "repo": "acme/app", "head_sha": sha}})
	if len(res) != 1 || res[0].RerunOf != latest.ID {
		t.Fatalf("%+v", res)
	}
	if r := f.enq.reqs[0]; r.Actor != "github" || r.RerunOf != latest.ID {
		t.Fatalf("no sender, attributed to github: %+v", r)
	}
}
