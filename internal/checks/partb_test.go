package checks

import (
	"context"
	"errors"
	"strings"
	"testing"

	"icaro/internal/store"
)

const runsSpec = `
version: 1
name: ci
triggers:
  - type: manual
checks:
  - integration: forge
    reporter: runs
    name: lint
    target: { repo: "${{ trigger.repo }}", sha: "${{ trigger.sha }}" }
    annotations: "${{ fromJSON(steps.build.outputs.lint) }}"
    rerun: true
steps:
  - id: build
    image: alpine
    outputs: { lint: stdout }
  - id: test
    image: alpine
`

const lintOutput = `{"lint": "[` +
	`{\"path\":\"a.go\",\"start_line\":1,\"level\":\"warning\",\"message\":\"uses s3cr3t-value-123\"},` +
	`{\"path\":\"b.go\",\"start_line\":2,\"end_line\":3,\"level\":\"error\",\"title\":\"t\",\"message\":\"m\"},` +
	`{\"path\":\"c.go\",\"start_line\":4,\"level\":\"notice\",\"message\":\"m\"},` +
	`{\"path\":\"../etc/passwd\",\"start_line\":1,\"level\":\"warning\",\"message\":\"m\"},` +
	`{\"path\":\"d.go\",\"start_line\":1,\"level\":\"fatal\",\"message\":\"m\"}` +
	`]"}`

// A finished run's annotations go with its final report, checked, cut to
// the reporter's maximum, redacted, and what was dropped is counted in
// the summary; the check's page is recorded.
func TestAnnotationsGoWithTheFinalReport(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	run := f.run(t, runsSpec, `{"repo":"o/r","sha":"abc"}`)
	f.r.sync(ctx, run.ID)
	if q := f.reports()["lint"]; states(q) != "queued" || q[0].Reporter != "runs" || q[0].Annotations != nil {
		t.Fatalf("%+v", q)
	}
	if _, err := f.st.ClaimRun(ctx, "daemon"); err != nil {
		t.Fatal(err)
	}
	f.step(t, run.ID, "build", store.StepSucceeded, "", lintOutput)
	f.r.sync(ctx, run.ID)
	if r := f.reports()["lint"]; states(r) != "running" || r[0].Annotations != nil {
		t.Fatalf("annotations wait for the end: %+v", r)
	}
	f.step(t, run.ID, "test", store.StepSucceeded, "", "")
	if err := f.st.FinishRun(ctx, run.ID, store.RunSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	f.r.sync(ctx, run.ID)
	final := f.reports()["lint"]
	if states(final) != "succeeded" {
		t.Fatalf("%+v", final)
	}
	a := final[0].Annotations
	if len(a) != 2 || a[0]["path"] != "a.go" || a[1]["annotation_level"] != "failure" || a[1]["end_line"] != float64(3) {
		t.Fatalf("%+v", a)
	}
	if strings.Contains(a[0]["message"].(string), "s3cr3t-value-123") {
		t.Fatal("a secret reached an annotation")
	}
	sum := final[0].Summary
	for _, want := range []string{"3 annotation note(s)", "entry 3: path \"../etc/passwd\" leaves the repository", `entry 4: level "fatal"`, "1 past the reporter's maximum of 2"} {
		if !strings.Contains(sum, want) {
			t.Errorf("summary lacks %q:\n%s", want, sum)
		}
	}
	rows, _ := f.st.ListRunChecks(ctx, run.ID)
	if rows[0].URL != "https://forge.example/checks/succeeded" || rows[0].CheckID != "id-succeeded" {
		t.Fatalf("%+v", rows[0])
	}
}

// Without the reporter's credentials, a check reports through its
// fallback, says so, and sends no annotations, saying that too.
func TestFallbackIsRecorded(t *testing.T) {
	f := newFixture(t)
	f.forge.pick, f.forge.warning = "status", "annotations batch 2 of 2: HTTP 422"
	ctx := context.Background()
	run := f.run(t, runsSpec, `{"repo":"o/r","sha":"abc"}`)
	f.r.sync(ctx, run.ID)
	rows, _ := f.st.ListRunChecks(ctx, run.ID)
	if rows[0].Reporter != "status" || rows[0].Note != "reports through status: no app" || rows[0].OffReason != "" {
		t.Fatalf("%+v", rows[0])
	}
	if q := f.reports()["lint"]; q[0].Reporter != "status" {
		t.Fatalf("%+v", q)
	}
	if _, err := f.st.ClaimRun(ctx, "daemon"); err != nil {
		t.Fatal(err)
	}
	f.step(t, run.ID, "build", store.StepSucceeded, "", lintOutput)
	f.step(t, run.ID, "test", store.StepSucceeded, "", "")
	if err := f.st.FinishRun(ctx, run.ID, store.RunSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	f.r.sync(ctx, run.ID)
	final := f.reports()["lint"]
	if final[0].Annotations != nil || !strings.Contains(final[0].Summary, "all: reporter forge.status sends no annotations") {
		t.Fatalf("%+v", final[0])
	}
	// The warning is logged; the report counts as sent.
	if rows, _ := f.st.ListRunChecks(ctx, run.ID); rows[0].State != store.CheckSucceeded || rows[0].Error != "" {
		t.Fatalf("%+v", rows[0])
	}
}

// A reporter that cannot be picked is kept; annotations of a step that
// did not run are nothing, not a note.
func TestPickErrorAndMissingAnnotations(t *testing.T) {
	f := newFixture(t)
	f.forge.pickErr = errors.New("secret store locked")
	ctx := context.Background()
	run := f.run(t, runsSpec, `{"repo":"o/r","sha":"abc"}`)
	f.r.sync(ctx, run.ID)
	rows, _ := f.st.ListRunChecks(ctx, run.ID)
	if rows[0].Reporter != "runs" || rows[0].Note != "" {
		t.Fatalf("%+v", rows[0])
	}
	if err := f.st.FinishRun(ctx, run.ID, store.RunCancelled, ""); err != nil {
		t.Fatal(err)
	}
	f.reports()
	f.r.sync(ctx, run.ID)
	final := f.reports()["lint"]
	if states(final) != "cancelled" || final[0].Annotations != nil || strings.Contains(final[0].Summary, "annotation") {
		t.Fatalf("%+v", final)
	}
}
