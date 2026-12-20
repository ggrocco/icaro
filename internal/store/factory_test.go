package store

import (
	"context"
	"testing"
	"time"
)

// A concurrency key scopes the policy to runs with the same key (ADR
// 0062): two issues run side by side, one issue runs once at a time.
func TestEnqueueRunConcurrencyKey(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		w, _ := s.ApplyWorkflow(ctx, "keyed", "x", "{}", "a")
		steps := []StepInit{{StepID: "one", Idx: 0, Kind: "image"}}
		enq := func(policy, key string, cap int) (*Run, PolicyOutcome) {
			t.Helper()
			r := &Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: 1, TriggerKind: "manual", Concurrency: policy,
				ConcurrencyKey: key, RunsPerKey: cap}
			out, err := s.EnqueueRun(ctx, r, steps)
			if err != nil {
				t.Fatal(err)
			}
			return r, out
		}
		a1, out := enq("forbid", "acme/app#7", 0)
		if out.Blocking != nil {
			t.Fatalf("first: %+v", out)
		}
		if got, _ := s.GetRun(ctx, a1.ID); got.ConcurrencyKey != "acme/app#7" {
			t.Fatalf("key stored: %q", got.ConcurrencyKey)
		}
		if runs, err := s.ListRuns(ctx, RunFilter{ConcurrencyKey: "acme/app#7"}); err != nil || len(runs) != 1 || runs[0].ID != a1.ID {
			t.Fatalf("list by key: %v %d", err, len(runs))
		}
		if _, out := enq("forbid", "acme/app#7", 0); out.Blocking == nil || out.Blocking.ID != a1.ID {
			t.Fatalf("same key is forbidden: %+v", out)
		}
		b1, out := enq("forbid", "acme/app#8", 0)
		if out.Blocking != nil {
			t.Fatalf("another key runs side by side: %+v", out)
		}
		// An empty key still sees every run of the workflow.
		if _, out := enq("forbid", "", 0); out.Blocking == nil {
			t.Fatalf("no key covers the workflow: %+v", out)
		}

		// queue waits only for its own key.
		if c, err := s.ClaimRun(ctx, "d"); err != nil || c.ID != a1.ID {
			t.Fatalf("claim a1: %v %+v", err, c)
		}
		if c, err := s.ClaimRun(ctx, "d"); err != nil || c.ID != b1.ID {
			t.Fatalf("claim b1: %v %+v", err, c)
		}
		a2, _ := enq("queue", "acme/app#7", 0)
		c1, _ := enq("queue", "acme/app#9", 0)
		if c, err := s.ClaimRun(ctx, "d"); err != nil || c.ID != c1.ID {
			t.Fatalf("a queued run of a free key is claimed past a waiting one: %v %+v", err, c)
		}
		_ = s.FinishRun(ctx, a1.ID, RunSucceeded, "")
		if c, err := s.ClaimRun(ctx, "d"); err != nil || c.ID != a2.ID {
			t.Fatalf("claim a2 once a1 is done: %v %+v", err, c)
		}

		// replace cancels only its own key's runs.
		_, out = enq("replace", "acme/app#8", 0)
		if len(out.Replaced) != 1 || out.Replaced[0].ID != b1.ID {
			t.Fatalf("replace: %+v", out.Replaced)
		}
	})
}

// runs_per_key caps the runs one key starts in 24 hours; older runs
// and other keys do not count, and without a key there is no cap.
func TestEnqueueRunRunsPerKey(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		w, _ := s.ApplyWorkflow(ctx, "capped", "x", "{}", "a")
		now := Now()
		enq := func(key string, at time.Time) PolicyOutcome {
			t.Helper()
			r := &Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: 1, TriggerKind: "manual", Concurrency: "allow",
				ConcurrencyKey: key, RunsPerKey: 2, CreatedAt: at}
			out, err := s.EnqueueRun(ctx, r, nil)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		if out := enq("k", now.Add(-25*time.Hour)); out.CapReached != 0 {
			t.Fatalf("old: %+v", out)
		}
		for i := 0; i < 2; i++ {
			if out := enq("k", now.Add(time.Duration(i)*time.Minute)); out.CapReached != 0 {
				t.Fatalf("run %d: %+v", i, out)
			}
		}
		if out := enq("k", now.Add(time.Hour)); out.CapReached != 2 {
			t.Fatalf("third run within a day is capped: %+v", out)
		}
		if out := enq("other", now); out.CapReached != 0 {
			t.Fatalf("other key: %+v", out)
		}
		for i := 0; i < 3; i++ {
			if out := enq("", now); out.CapReached != 0 {
				t.Fatalf("no key, no cap: %+v", out)
			}
		}
		runs, _ := s.ListRuns(ctx, RunFilter{WorkflowID: w.ID})
		if len(runs) != 7 {
			t.Fatalf("a capped enqueue stores nothing: %d runs", len(runs))
		}
	})
}

// A step run's recoveries round-trip, and default to an empty list.
func TestStepRecoveriesJSON(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		w, _ := s.ApplyWorkflow(ctx, "rec", "x", "{}", "a")
		r := &Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: 1, TriggerKind: "manual"}
		if err := s.CreateRun(ctx, r, []StepInit{{StepID: "one", Kind: "image"}}); err != nil {
			t.Fatal(err)
		}
		st, err := s.GetStepRun(ctx, r.ID, "one")
		if err != nil || st.RecoveriesJSON != "[]" {
			t.Fatalf("%v %q", err, st.RecoveriesJSON)
		}
		st.RecoveriesJSON = `[{"n":1,"decision":"retry"}]`
		if err := s.UpdateStepRun(ctx, st); err != nil {
			t.Fatal(err)
		}
		if st, _ := s.GetStepRun(ctx, r.ID, "one"); st.RecoveriesJSON != `[{"n":1,"decision":"retry"}]` {
			t.Fatalf("%q", st.RecoveriesJSON)
		}
		st.RecoveriesJSON = ""
		_ = s.UpdateStepRun(ctx, st)
		if st, _ := s.GetStepRun(ctx, r.ID, "one"); st.RecoveriesJSON != "[]" {
			t.Fatalf("empty is []: %q", st.RecoveriesJSON)
		}
	})
}

// A failing count refuses the enqueue rather than skipping the cap.
func TestEnqueueRunRunsPerKeyFault(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		w, _ := s.ApplyWorkflow(ctx, "fault", "x", "{}", "a")
		if _, err := s.DB().ExecContext(ctx, `ALTER TABLE runs RENAME COLUMN concurrency_key TO ck`); err != nil {
			t.Fatal(err)
		}
		r := &Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: 1, TriggerKind: "manual", ConcurrencyKey: "k", RunsPerKey: 1}
		if _, err := s.EnqueueRun(ctx, r, []StepInit{{StepID: "one", Kind: "image"}}); err == nil {
			t.Fatal("the count failed")
		}
	})
}
