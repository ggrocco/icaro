package service

import (
	"context"
	"strings"
	"testing"

	"icaro/internal/store"
	"icaro/internal/workflow"
)

func TestEnqueueConcurrencyKeyAndCap(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	y := `version: 1
name: per-issue
concurrency: forbid
concurrency_key: "${{ trigger.repo }}#${{ trigger.issue }}"
limits: {runs_per_key: 2}
steps:
  - { id: s1, image: x }
finally:
  - { id: f1, image: x }
`
	if _, err := svc.ApplyWorkflow(ctx, y, "t"); err != nil {
		t.Fatal(err)
	}
	enq := func(issue float64) workflow.EnqueueResult {
		t.Helper()
		res, err := svc.EnqueueRun(ctx, workflow.EnqueueRequest{Workflow: "per-issue", TriggerKind: workflow.RunTriggerIntegration,
			Trigger: map[string]any{"repo": "o/r", "issue": issue}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	a, b := enq(1), enq(2)
	if a.RunID == "" || b.RunID == "" {
		t.Fatalf("different keys run side by side: %+v %+v", a, b)
	}
	if c := enq(1); c.RunID != "" || !strings.Contains(c.Skipped, "concurrency forbid") {
		t.Fatalf("same key is forbidden: %+v", c)
	}
	info, err := svc.GetRun(ctx, a.RunID)
	if err != nil || info.ConcurrencyKey != "o/r#1" {
		t.Fatalf("%+v %v", info, err)
	}
	if runs, err := svc.ListRunsFiltered(ctx, RunQuery{Key: "o/r#2"}); err != nil || len(runs) != 1 || runs[0].ID != b.RunID {
		t.Fatalf("list by key: %v %+v", err, runs)
	}
	if len(info.Steps) != 2 || info.Steps[0].Finally || !info.Steps[1].Finally || info.Steps[1].ID != "f1" {
		t.Fatalf("steps %+v", info.Steps)
	}
	// Finish run a, start another for key 1, finish it: the cap is reached.
	finish := func(id string) {
		t.Helper()
		if err := svc.store.FinishRun(ctx, id, store.RunSucceeded, ""); err != nil {
			t.Fatal(err)
		}
	}
	finish(a.RunID)
	d := enq(1)
	if d.RunID == "" {
		t.Fatalf("second run of key 1: %+v", d)
	}
	finish(d.RunID)
	if e := enq(1); e.RunID != "" || !strings.Contains(e.Skipped, `limits.runs_per_key: 2 runs of key "o/r#1"`) {
		t.Fatalf("cap: %+v", e)
	}

	// A recovery recorded on a step shows on the run.
	steps, err := svc.store.GetStepRuns(ctx, b.RunID)
	if err != nil {
		t.Fatal(err)
	}
	st := steps[0]
	st.RecoveriesJSON = `[{"attempt":1,"decision":"retry","note":"flaky","at":"2026-12-20T00:00:00Z"}]`
	if err := svc.store.UpdateStepRun(ctx, st); err != nil {
		t.Fatal(err)
	}
	info, _ = svc.GetRun(ctx, b.RunID)
	if r := info.Steps[0].Recoveries; len(r) != 1 || r[0].Decision != workflow.RecoverRetry || r[0].Note != "flaky" {
		t.Fatalf("%+v", info.Steps[0])
	}
}

func TestEnqueueBadConcurrencyKey(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	y := "version: 1\nname: keyed\nconcurrency_key: \"${{ trigger.repo }}\"\nsteps:\n  - { id: s1, image: x }\n"
	if _, err := svc.ApplyWorkflow(ctx, y, "t"); err != nil {
		t.Fatal(err)
	}
	// A manual run without the field the key reads cannot be keyed.
	_, err := svc.EnqueueRun(ctx, workflow.EnqueueRequest{Workflow: "keyed"})
	if err == nil || !strings.Contains(err.Error(), "concurrency_key") {
		t.Fatal(err)
	}
}
