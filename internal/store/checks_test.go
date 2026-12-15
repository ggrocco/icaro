package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Checks are recorded once, keep their first rendering, move by sent and
// failed reports, and leave the open list once final or off.
func TestRunChecks(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		w, _ := s.ApplyWorkflow(ctx, "checks", "x", "{}", "a")
		r := &Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: 1, TriggerKind: "manual"}
		if _, err := s.EnqueueRun(ctx, r, []StepInit{{StepID: "build", Idx: 0, Kind: "image"}}); err != nil {
			t.Fatal(err)
		}
		got, err := s.EnsureRunChecks(ctx, r.ID, []*RunCheck{
			{Idx: 0, Integration: "gitlab", Reporter: "statuses", Name: "ci", TargetJSON: `{"repo":"a/b","sha":"abc1234"}`, ExternalID: "icaro:" + r.ID, Note: "reports through statuses"},
			{Idx: 0, StepID: "build", Integration: "gitlab", Reporter: "statuses", Name: "ci / build", ExternalID: "icaro:" + r.ID + ":build"},
			{Idx: 1, Integration: "github", Reporter: "statuses", Name: "off", OffReason: "target sha renders empty", ExternalID: "x"},
		})
		if err != nil || len(got) != 3 || got[0].StepID != "" || got[1].StepID != "build" || got[1].TargetJSON != "{}" || got[2].OffReason == "" {
			t.Fatalf("%+v %v", got, err)
		}
		again, _ := s.EnsureRunChecks(ctx, r.ID, []*RunCheck{{Idx: 0, Integration: "gitlab", Reporter: "statuses", Name: "renamed", ExternalID: "y"}})
		if len(again) != 3 || again[0].Name != "ci" || again[0].TargetJSON != `{"repo":"a/b","sha":"abc1234"}` || again[0].Note != "reports through statuses" {
			t.Fatalf("first rendering stands: %+v", again[0])
		}
		if open, _ := s.OpenCheckRuns(ctx); len(open) != 1 || open[0] != r.ID {
			t.Fatalf("open %v", open)
		}

		if err := s.CheckFailed(ctx, r.ID, 0, "", "HTTP 500"); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckFailed(ctx, r.ID, 0, "", "HTTP 502"); err != nil {
			t.Fatal(err)
		}
		list, _ := s.ListRunChecks(ctx, r.ID)
		if c := list[0]; c.Error != "HTTP 502" || c.Attempts != 2 || c.FailingSince == nil {
			t.Fatalf("%+v", c)
		}
		if f, _ := s.FailingChecks(ctx, time.Now().Add(time.Minute)); len(f) != 1 {
			t.Fatalf("failing %+v", f)
		}
		if f, _ := s.FailingChecks(ctx, time.Now().Add(-time.Hour)); len(f) != 0 {
			t.Fatalf("not failing that long %+v", f)
		}

		if err := s.CheckSent(ctx, r.ID, 0, "", CheckRunning, "42", "https://example.test/runs/42"); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckSent(ctx, r.ID, 0, "", CheckSucceeded, "", ""); err != nil {
			t.Fatal(err)
		}
		list, _ = s.ListRunChecks(ctx, r.ID)
		if c := list[0]; c.State != CheckSucceeded || c.CheckID != "42" || c.URL != "https://example.test/runs/42" || c.Error != "" || c.Attempts != 0 || c.FailingSince != nil {
			t.Fatalf("%+v", c)
		}
		if open, _ := s.OpenCheckRuns(ctx); len(open) != 1 {
			t.Fatalf("the step's check is still open: %v", open)
		}
		if err := s.CheckSent(ctx, r.ID, 0, "build", CheckSkipped, "", ""); err != nil {
			t.Fatal(err)
		}
		if open, _ := s.OpenCheckRuns(ctx); len(open) != 0 {
			t.Fatalf("final and off checks are not open: %v", open)
		}
		if err := s.CheckSent(ctx, r.ID, 9, "", CheckRunning, "", ""); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if err := s.CheckFailed(ctx, r.ID, 9, "", "x"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if got, err := s.RunChecksForCommit(ctx, "gitlab", "abc1234"); err != nil || len(got) != 1 || got[0].StepID != "" {
			t.Fatalf("run checks for the commit: %+v %v", got, err)
		}
		if got, _ := s.RunChecksForCommit(ctx, "github", "abc1234"); len(got) != 0 {
			t.Fatalf("another integration's: %+v", got)
		}
		for _, bad := range []string{"abc", "%", "ABC1234", "abc1234%"} {
			if _, err := s.RunChecksForCommit(ctx, "gitlab", bad); err == nil {
				t.Fatalf("%q is not a commit id", bad)
			}
		}
		if !CheckDone(CheckCancelled) || CheckDone(CheckWaiting) || CheckDone("") {
			t.Fatal("CheckDone")
		}
	})
}

// A commit matches only the target's sha, whole: not a longer sha it
// prefixes, and not the same hex in another field.
func TestRunChecksForCommitMatchesTheWholeSha(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		w, _ := s.ApplyWorkflow(ctx, "checks", "x", "{}", "a")
		for _, target := range []string{`{"repo":"a/b","sha":"abc12345"}`, `{"repo":"abc1234/x","sha":"0000000"}`} {
			r := &Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: 1, TriggerKind: "manual"}
			if _, err := s.EnqueueRun(ctx, r, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := s.EnsureRunChecks(ctx, r.ID, []*RunCheck{{Integration: "github", Reporter: "check-runs", Name: "ci", TargetJSON: target, ExternalID: "icaro:" + r.ID}}); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := s.RunChecksForCommit(ctx, "github", "abc1234"); err != nil || len(got) != 0 {
			t.Fatalf("a part of a sha or another field matched: %+v %v", got, err)
		}
		if got, err := s.RunChecksForCommit(ctx, "github", "abc12345"); err != nil || len(got) != 1 {
			t.Fatalf("the whole sha: %+v %v", got, err)
		}
	})
}
