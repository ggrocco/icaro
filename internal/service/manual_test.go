package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const pinV1 = `
version: 1
name: pin-me
triggers:
  - type: manual
steps:
  - { id: one, image: x, command: "echo ${{ trigger.who }}" }
`

// Version 2 reads another trigger field and adds a step.
const pinV2 = `
version: 1
name: pin-me
triggers:
  - type: manual
steps:
  - { id: one, image: x, command: "echo ${{ trigger.where }}" }
  - { id: two, image: x, needs: [one] }
`

// A manual run pinned to a version runs that version, checks the trigger
// fields that version needs, and is refused with a message when the
// version is gone, no longer parses, or is not the document asked for.
func TestStartManualRunPinsTheVersion(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	v1, err := svc.ApplyWorkflow(ctx, pinV1, "t")
	if err != nil {
		t.Fatal(err)
	}
	if v2, err := svc.ApplyWorkflow(ctx, pinV2, "t"); err != nil || v2.Version != 2 {
		t.Fatal(v2, err)
	}

	run, err := svc.StartManualRun(ctx, ManualRun{Workflow: "pin-me", Version: 1, Digest: SpecDigest(v1.YAML), Trigger: map[string]any{"who": "x"}, Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if run.Version != 1 || len(run.Steps) != 1 || run.Actor != "alice" || run.TriggerKind != "manual" {
		t.Fatalf("%+v", run)
	}

	// The trigger fields are those of the pinned version, not the current.
	var missing *MissingTriggerFieldsError
	if _, err := svc.StartManualRun(ctx, ManualRun{Workflow: "pin-me", Version: 1, Trigger: map[string]any{"where": "x"}}); !errors.As(err, &missing) || missing.Fields[0] != "who" {
		t.Fatalf("v1 needs who: %v", err)
	}
	if _, err := svc.StartRun(ctx, "pin-me", map[string]any{"who": "x"}, "t"); !errors.As(err, &missing) || missing.Fields[0] != "where" {
		t.Fatalf("the current version needs where: %v", err)
	}
	if r, err := svc.StartManualRun(ctx, ManualRun{Workflow: "pin-me", Version: 2, Trigger: map[string]any{"where": "x"}}); err != nil || r.Version != 2 {
		t.Fatalf("the current version, by number: %+v %v", r, err)
	}

	// A digest that does not match is refused, and starts nothing.
	before, _ := svc.ListRuns(ctx, "pin-me", "", 100)
	var conflict *Conflict
	if _, err := svc.StartManualRun(ctx, ManualRun{Workflow: "pin-me", Version: 1, Digest: SpecDigest(pinV2), Trigger: map[string]any{"who": "x"}}); !errors.As(err, &conflict) || !strings.Contains(err.Error(), "deleted and saved again") {
		t.Fatalf("another document: %v", err)
	}
	if _, err := svc.StartManualRun(ctx, ManualRun{Workflow: "pin-me", Version: 9}); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "version 9 of pin-me no longer exists") {
		t.Fatalf("an unknown version: %v", err)
	}
	if _, err := svc.store.DB().ExecContext(ctx, `UPDATE workflow_versions SET spec_yaml = 'steps: [' WHERE version = 1`); err != nil {
		t.Fatal(err)
	}
	var bad *BadRequest
	if _, err := svc.StartManualRun(ctx, ManualRun{Workflow: "pin-me", Version: 1, Trigger: map[string]any{"who": "x"}}); !errors.As(err, &bad) || !strings.Contains(err.Error(), "version 1 of pin-me no longer parses") {
		t.Fatalf("a version that no longer parses: %v", err)
	}
	if after, _ := svc.ListRuns(ctx, "pin-me", "", 100); len(after) != len(before) {
		t.Fatalf("a refused run started: %d runs, was %d", len(after), len(before))
	}
	if _, err := svc.StartManualRun(ctx, ManualRun{Workflow: "nope"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// A manual run under an idempotency key starts once: asking again returns
// the first run, even once the workflow changed or was deleted.
func TestStartManualRunIsIdempotent(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	if _, err := svc.ApplyWorkflow(ctx, pinV1, "t"); err != nil {
		t.Fatal(err)
	}
	req := ManualRun{Workflow: "pin-me", Version: 1, Trigger: map[string]any{"who": "x"}, Actor: "alice", IdempotencyKey: "chat-approval:a1"}
	first, err := svc.StartManualRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyWorkflow(ctx, pinV2, "t"); err != nil {
		t.Fatal(err)
	}
	again, err := svc.StartManualRun(ctx, req)
	if err != nil || again.ID != first.ID || again.Version != 1 {
		t.Fatalf("%+v %v", again, err)
	}
	if runs, _ := svc.ListRuns(ctx, "pin-me", "", 100); len(runs) != 1 {
		t.Fatalf("%d runs", len(runs))
	}
	if err := svc.DeleteWorkflow(ctx, "pin-me"); err != nil {
		t.Fatal(err)
	}
	if again, err := svc.StartManualRun(ctx, req); err != nil || again.ID != first.ID {
		t.Fatalf("after a delete: %+v %v", again, err)
	}

	// Another key starts another run.
	if _, err := svc.ApplyWorkflow(ctx, pinV1, "t"); err != nil {
		t.Fatal(err)
	}
	req.IdempotencyKey = "chat-approval:a2"
	if other, err := svc.StartManualRun(ctx, req); err != nil || other.ID == first.ID {
		t.Fatalf("%+v %v", other, err)
	}

	// A store that fails is reported, not taken for a missing key.
	_ = svc.store.Close()
	if _, err := svc.StartManualRun(ctx, req); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("closed store: %v", err)
	}
}
