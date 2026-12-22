package checks

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/integration"
	"icaro/internal/store"
	"icaro/internal/workflow"
	"icaro/internal/workflow/events"
)

const specYAML = `
version: 1
name: ci
env:
  LABEL: icaro
  TOKEN: "${{ secrets.tok }}"
triggers:
  - type: manual
checks:
  - integration: forge
    name: "${{ env.LABEL }} / ${{ workflow.name }}"
    target: { repo: "${{ trigger.repo }}", sha: "${{ trigger.sha }}" }
    steps: [build, test]
    summary: "Report: ${{ steps.build.outputs.report }}${{ steps.test.outputs.nope }}"
steps:
  - id: build
    image: alpine
    outputs: { report: stdout }
  - id: test
    image: alpine
    needs: [build]
`

// fakeForge is the publisher: it hands every report to the test and
// answers with the next scripted result.
type fakeForge struct {
	got  chan integration.CheckReport
	errs chan error
	// pick, when set, is the reporter PickReporter answers with.
	pick    string
	pickErr error
	warning string
}

func (f *fakeForge) Report(_ context.Context, r integration.CheckReport) (integration.ReportResult, error) {
	f.got <- r
	select {
	case err := <-f.errs:
		return integration.ReportResult{}, err
	default:
	}
	return integration.ReportResult{ID: "id-" + r.State, URL: "https://forge.example/checks/" + r.State, Warning: f.warning}, nil
}

func (f *fakeForge) PickReporter(_ context.Context, _, name string) (string, string, error) {
	if f.pickErr != nil {
		return "", "", f.pickErr
	}
	if f.pick != "" {
		return f.pick, "reports through " + f.pick + ": no app", nil
	}
	return name, "", nil
}

type fakeCatalog struct{}

func (fakeCatalog) Reporter(integ, name string) (workflow.ReporterInfo, bool) {
	if integ == "forge" && name == "runs" {
		// Check runs: a fallback, two annotations at most, and rerun.
		return workflow.ReporterInfo{Integration: "forge", Name: "runs", Fallback: "status", Annotations: 2, Rerun: true, Target: map[string]workflow.InputInfo{
			"repo": {Type: "string", Required: true}, "sha": {Type: "string", Required: true},
		}}, true
	}
	if integ != "forge" || (name != "" && name != "status") {
		return workflow.ReporterInfo{}, false
	}
	return workflow.ReporterInfo{Integration: "forge", Name: "status", Target: map[string]workflow.InputInfo{
		"repo": {Type: "string", Required: true}, "sha": {Type: "string", Required: true}, "ref": {Type: "string", Default: "main"},
	}}, true
}

type fakeSecrets []string

func (s fakeSecrets) Values(context.Context) ([]string, error) { return s, nil }

type fixture struct {
	st    *store.Store
	bus   *events.Bus
	forge *fakeForge
	r     *Reporter
	now   time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	f := &fixture{st: st, bus: events.New(ctx), forge: &fakeForge{got: make(chan integration.CheckReport, 64), errs: make(chan error, 8)}, now: time.Now()}
	f.r = New(Options{
		Store: st, Events: f.bus, Publisher: f.forge, Catalog: fakeCatalog{}, Secrets: fakeSecrets{"s3cr3t-value-123"},
		PublicURL: "https://icaro.example/", Now: func() time.Time { return f.now },
	})
	return f
}

func (f *fixture) run(t *testing.T, yaml, trigger string) *store.Run {
	t.Helper()
	ctx := context.Background()
	w, err := f.st.ApplyWorkflow(ctx, "ci", yaml, "{}", "a")
	if err != nil {
		t.Fatal(err)
	}
	r := &store.Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: w.Version, TriggerKind: "manual", TriggerJSON: trigger}
	if _, err := f.st.EnqueueRun(ctx, r, []store.StepInit{{StepID: "build", Idx: 0, Kind: "image"}, {StepID: "test", Idx: 1, Kind: "image"}}); err != nil {
		t.Fatal(err)
	}
	return r
}

// reports drains what the publisher received, by check name.
func (f *fixture) reports() map[string][]integration.CheckReport {
	out := map[string][]integration.CheckReport{}
	for {
		select {
		case r := <-f.forge.got:
			out[r.Name] = append(out[r.Name], r)
		default:
			return out
		}
	}
}

func states(rs []integration.CheckReport) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.State)
	}
	return strings.Join(s, ",")
}

func (f *fixture) step(t *testing.T, runID, id, status, errMsg, outputs string) {
	t.Helper()
	ctx := context.Background()
	st, err := f.st.GetStepRun(ctx, runID, id)
	if err != nil {
		t.Fatal(err)
	}
	start := f.now.Add(-time.Minute)
	st.Status, st.Error, st.Attempt, st.StartedAt = status, errMsg, 1, &start
	if outputs != "" {
		st.OutputsJSON = outputs
	}
	if status != store.StepRunning {
		st.FinishedAt = &f.now
	}
	if err := f.st.UpdateStepRun(ctx, st); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycle(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	run := f.run(t, specYAML, `{"repo":"o/r","sha":"abc"}`)

	if retry := f.r.sync(ctx, run.ID); retry != 0 {
		t.Fatal(retry)
	}
	got := f.reports()
	own := got["icaro / ci"]
	if states(own) != "queued" || states(got["icaro / ci / build"]) != "queued" || states(got["icaro / ci / test"]) != "queued" {
		t.Fatalf("%v", got)
	}
	r0 := own[0]
	if r0.Integration != "forge" || r0.Reporter != "status" || r0.ExternalID != "icaro:"+run.ID || r0.DetailsURL != "https://icaro.example/#/runs/"+run.ID ||
		r0.Target["repo"] != "o/r" || r0.Target["ref"] != "main" || r0.Title != "Queued" {
		t.Fatalf("%+v", r0)
	}
	if b := got["icaro / ci / build"][0]; b.Step != "build" || b.ExternalID != "icaro:"+run.ID+":build" {
		t.Fatalf("%+v", b)
	}
	// Nothing changed, nothing is sent.
	f.r.sync(ctx, run.ID)
	if len(f.reports()) != 0 {
		t.Fatal("sent twice")
	}

	if _, err := f.st.ClaimRun(ctx, "daemon"); err != nil {
		t.Fatal(err)
	}
	f.step(t, run.ID, "build", store.StepSucceeded, "", `{"report":"all green"}`)
	f.step(t, run.ID, "test", store.StepFailed, "exit 1\nmore", "")
	f.r.sync(ctx, run.ID)
	got = f.reports()
	if states(got["icaro / ci"]) != "running" || got["icaro / ci"][0].Title != "Running (2 of 2 steps done)" {
		t.Fatalf("%+v", got["icaro / ci"])
	}
	if b := got["icaro / ci / build"]; states(b) != "succeeded" || b[0].ID != "id-queued" {
		t.Fatalf("the provider's id from the first report is passed on: %+v", b)
	}
	if tr := got["icaro / ci / test"]; states(tr) != "failed" || tr[0].Title != "Failed: exit 1" || !strings.Contains(tr[0].Summary, "more") {
		t.Fatalf("%+v", tr)
	}

	if err := f.st.FinishRun(ctx, run.ID, store.RunFailed, "step test failed: s3cr3t-value-123"); err != nil {
		t.Fatal(err)
	}
	f.r.sync(ctx, run.ID)
	got = f.reports()
	final := got["icaro / ci"]
	if states(final) != "failed" || final[0].Title != "Failed at test" {
		t.Fatalf("%+v", final)
	}
	sum := final[0].Summary
	for _, want := range []string{"| `build` | succeeded | 1m0s | 1 |", "| `test` | failed |", "Report: all green", "step test failed: "} {
		if !strings.Contains(sum, want) {
			t.Errorf("summary lacks %q:\n%s", want, sum)
		}
	}
	if strings.Contains(sum, "s3cr3t-value-123") {
		t.Fatal("a secret reached the summary")
	}
	rows, _ := f.st.ListRunChecks(ctx, run.ID)
	for _, c := range rows {
		if !store.CheckDone(c.State) {
			t.Fatalf("%+v", c)
		}
	}
	if open, _ := f.st.OpenCheckRuns(ctx); len(open) != 0 {
		t.Fatal(open)
	}
}

func TestCancelledAndSkipped(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	run := f.run(t, specYAML, `{"repo":"o/r","sha":"abc"}`)
	_, _ = f.st.ClaimRun(ctx, "daemon")
	f.step(t, run.ID, "build", store.StepSkipped, "", "")
	f.step(t, run.ID, "test", store.StepSkipped, "not run: needs build failed", "")
	_ = f.st.FinishRun(ctx, run.ID, store.RunCancelled, "")
	f.r.sync(ctx, run.ID)
	got := f.reports()
	if states(got["icaro / ci"]) != "cancelled" || got["icaro / ci"][0].Title != "Cancelled" {
		t.Fatalf("%+v", got["icaro / ci"])
	}
	if b := got["icaro / ci / build"]; states(b) != "skipped" || b[0].Title != "Skipped" {
		t.Fatalf("%+v", b)
	}
	if tr := got["icaro / ci / test"]; states(tr) != "cancelled" || tr[0].Title != "Not run: needs build failed" {
		t.Fatalf("%+v", tr)
	}
}

func TestStateOf(t *testing.T) {
	run := &store.Run{Status: store.RunRunning}
	steps := map[string]*store.StepRun{
		"p": {Status: store.StepPending}, "r": {Status: store.StepRunning}, "w": {Status: store.StepWaiting},
		"c": {Status: store.StepCancelled}, "s": {Status: store.StepSucceeded},
	}
	for step, want := range map[string]string{"": "running", "p": "queued", "r": "running", "w": "waiting", "c": "cancelled", "s": "succeeded", "gone": "queued"} {
		if got := stateOf(run, &store.RunCheck{StepID: step}, steps); got != want {
			t.Errorf("%s: %s, want %s", step, got, want)
		}
	}
	run.Status = store.RunWaiting
	if stateOf(run, &store.RunCheck{}, steps) != "waiting" {
		t.Fatal("waiting run")
	}
	run.Status = store.RunSucceeded
	for step, want := range map[string]string{"": "succeeded", "p": "cancelled", "r": "cancelled", "s": "succeeded", "gone": "cancelled"} {
		if got := stateOf(run, &store.RunCheck{StepID: step}, steps); got != want {
			t.Errorf("done %s: %s, want %s", step, got, want)
		}
	}
}

func TestWaitingTitle(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	run := f.run(t, specYAML, `{"repo":"o/r","sha":"abc"}`)
	_, _ = f.st.ClaimRun(ctx, "daemon")
	f.step(t, run.ID, "build", store.StepWaiting, "", "")
	if err := f.st.ParkRun(ctx, run.ID, nil); err != nil {
		t.Fatal(err)
	}
	f.r.sync(ctx, run.ID)
	got := f.reports()
	if own := got["icaro / ci"]; states(own) != "waiting" || own[0].Title != "Waiting on build" {
		t.Fatalf("%+v", own)
	}
	if b := got["icaro / ci / build"]; states(b) != "waiting" || b[0].Title != "Waiting" {
		t.Fatalf("%+v", b)
	}
}

func TestOffChecks(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	cases := map[string]string{
		// A manual run with no SHA reports nothing.
		`{"repo":"o/r"}`:          "target sha: trigger.sha is not defined",
		`{"repo":"o/r","sha":""}`: "target sha renders empty",
	}
	for trigger, want := range cases {
		run := f.run(t, specYAML, trigger)
		f.r.sync(ctx, run.ID)
		rows, _ := f.st.ListRunChecks(ctx, run.ID)
		if len(rows) != 3 || rows[0].OffReason != want || rows[1].OffReason != want {
			t.Fatalf("%s: %+v", trigger, rows[0])
		}
	}
	other := strings.NewReplacer("integration: forge", "integration: gone", `"${{ env.LABEL }} / ${{ workflow.name }}"`, `"${{ env.TOKEN }}"`).Replace(specYAML)
	run := f.run(t, other, `{"repo":"o/r","sha":"abc"}`)
	f.r.sync(ctx, run.ID)
	rows, _ := f.st.ListRunChecks(ctx, run.ID)
	if !strings.Contains(rows[0].OffReason, "name: env.TOKEN is not defined") {
		t.Fatalf("an env entry that reads a secret is left out: %+v", rows[0])
	}
	unknown := strings.Replace(specYAML, "integration: forge", "integration: gone", 1)
	run = f.run(t, unknown, `{"repo":"o/r","sha":"abc"}`)
	f.r.sync(ctx, run.ID)
	rows, _ = f.st.ListRunChecks(ctx, run.ID)
	if rows[0].OffReason != `integration gone has no reporter ""` {
		t.Fatalf("%+v", rows[0])
	}
	if len(f.reports()) != 0 {
		t.Fatal("off checks send nothing")
	}
	if open, _ := f.st.OpenCheckRuns(ctx); len(open) != 0 {
		t.Fatal(open)
	}
}

func TestRetryAndBackoff(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	run := f.run(t, strings.Replace(specYAML, "    steps: [build, test]\n", "", 1), `{"repo":"o/r","sha":"abc"}`)
	f.forge.errs <- errors.New("HTTP 500")
	if retry := f.r.sync(ctx, run.ID); retry != 2*time.Second {
		t.Fatal(retry)
	}
	rows, _ := f.st.ListRunChecks(ctx, run.ID)
	if rows[0].Error != "HTTP 500" || rows[0].Attempts != 1 || rows[0].State != "" {
		t.Fatalf("%+v", rows[0])
	}
	f.forge.errs <- &integration.ActionError{Status: 429, Msg: "slow down", RetryAfter: 90 * time.Second}
	if retry := f.r.sync(ctx, run.ID); retry != 90*time.Second {
		t.Fatalf("Retry-After wins over a shorter backoff: %v", retry)
	}
	if retry := f.r.sync(ctx, run.ID); retry != 0 {
		t.Fatal(retry)
	}
	rows, _ = f.st.ListRunChecks(ctx, run.ID)
	if rows[0].Error != "" || rows[0].State != store.CheckQueued || rows[0].CheckID != "id-queued" {
		t.Fatalf("%+v", rows[0])
	}
	if len(f.reports()[""]) != 0 {
		t.Fatal("unexpected")
	}
	for attempt, want := range map[int]time.Duration{1: 2 * time.Second, 2: 4 * time.Second, 3: 8 * time.Second, 20: 5 * time.Minute} {
		if got := backoff(2*time.Second, 5*time.Minute, attempt); got != want {
			t.Errorf("attempt %d: %v", attempt, got)
		}
	}
}

// After a restart, the sweep finds runs with open checks and active runs,
// and the flush sends each check's current state once; a retry waits.
func TestSweepAndFlush(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	run := f.run(t, specYAML, `{"repo":"o/r","sha":"abc"}`)
	plain := f.run(t, strings.Replace(specYAML, "checks:", "unused:", 1), `{}`)
	due := map[string]time.Time{}
	f.r.sweep(ctx, due)
	// Every active run is due, with a checks block or not.
	if _, ok := due[plain.ID]; !ok || len(due) != 2 {
		t.Fatalf("%v", due)
	}
	f.forge.errs <- errors.New("down")
	f.r.flush(ctx, due)
	if at, ok := due[run.ID]; !ok || !at.After(f.now) {
		t.Fatalf("a failed report is due again later: %v", due)
	}
	if _, ok := due[plain.ID]; ok {
		t.Fatal("nothing to retry for a run without checks")
	}
	f.reports()
	f.r.flush(ctx, due)
	if len(f.reports()) != 0 {
		t.Fatal("not due yet")
	}
	f.now = f.now.Add(time.Minute)
	f.r.flush(ctx, due)
	if got := f.reports(); states(got["icaro / ci"]) != "queued" {
		t.Fatalf("%v", got)
	}
	// Finished elsewhere (the daemon was down): the sweep sends the end.
	_ = f.st.FinishRun(ctx, run.ID, store.RunSucceeded, "")
	f.r.sweep(ctx, due)
	f.r.flush(ctx, due)
	if got := f.reports(); states(got["icaro / ci"]) != "succeeded" {
		t.Fatalf("%v", got)
	}
	if f.r.sync(ctx, "no-such-run") != 0 {
		t.Fatal("a deleted run is dropped")
	}
}

// The event path: Run reports what the bus announces.
func TestRunFollowsEvents(t *testing.T) {
	f := newFixture(t)
	f.r.o.Now, f.r.o.Tick = time.Now, 10*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.r.Run(ctx) }()
	run := f.run(t, specYAML, `{"repo":"o/r","sha":"abc"}`)
	f.bus.Publish(events.Event{Type: events.TypeLog, RunID: run.ID})
	f.bus.Publish(events.Event{Type: events.TypeRun, RunID: run.ID, Status: store.RunQueued})
	seen := map[string]bool{}
	timeout := time.After(5 * time.Second)
	for len(seen) < 3 {
		select {
		case r := <-f.forge.got:
			seen[r.Name] = true
		case <-timeout:
			t.Fatalf("reports: %v", seen)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRenderHelpers(t *testing.T) {
	if duration(nil, nil) != "–" || firstLine("  a\nb") != "a" {
		t.Fatal("helpers")
	}
	start := time.Now()
	if duration(&start, nil) != "running" {
		t.Fatal("running")
	}
	spec := &workflow.Spec{}
	if out := renderSummary("${{ bad", &store.Run{TriggerJSON: "{}"}, spec, nil); !strings.Contains(out, "could not be rendered") {
		t.Fatal(out)
	}
	if out := renderSummary("${{ fromJSON('{') }}", &store.Run{TriggerJSON: "{}"}, spec, nil); !strings.Contains(out, "could not be rendered") {
		t.Fatal(out)
	}
	if title, _ := stepText(nil, store.CheckQueued, nil); title != "Queued" {
		t.Fatal(title)
	}
	st := &store.StepRun{StepID: "x", Status: store.StepRunning, Attempt: 2}
	if title, _ := stepText(st, store.CheckRunning, nil); title != "Running (attempt 2)" {
		t.Fatal(title)
	}
	if New(Options{}).Name() != "checks" {
		t.Fatal("name")
	}
}

// gatedForge blocks each report until the test releases it.
type gatedForge struct {
	entered chan string
	gate    chan struct{}
}

func (g *gatedForge) Report(_ context.Context, r integration.CheckReport) (integration.ReportResult, error) {
	g.entered <- r.Name
	<-g.gate
	return integration.ReportResult{}, nil
}

func (g *gatedForge) PickReporter(_ context.Context, _, name string) (string, string, error) {
	return name, "", nil
}

// A subscriber that falls behind is dropped by the bus; Run resubscribes
// and sweeps, so the run is still reported, and the sweep ticker runs.
func TestRunResubscribesAfterDrop(t *testing.T) {
	f := newFixture(t)
	g := &gatedForge{entered: make(chan string, 16), gate: make(chan struct{})}
	f.r.o.Publisher, f.r.o.Now, f.r.o.Tick, f.r.o.Sweep = g, time.Now, 5*time.Millisecond, 20*time.Millisecond
	run := f.run(t, strings.Replace(specYAML, "    steps: [build, test]\n", "", 1), `{"repo":"o/r","sha":"abc"}`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.r.Run(ctx) }()
	<-g.entered // Run is blocked inside a report
	for i := 0; i < 2*events.Buffer; i++ {
		f.bus.Publish(events.Event{Type: events.TypeLog, RunID: run.ID})
	}
	close(g.gate)
	_ = f.st.FinishRun(context.Background(), run.ID, store.RunSucceeded, "")
	f.bus.Publish(events.Event{Type: events.TypeRun, RunID: run.ID, Status: store.RunSucceeded})
	deadline := time.After(5 * time.Second)
	for {
		rows, _ := f.st.ListRunChecks(context.Background(), run.ID)
		if len(rows) == 1 && rows[0].State == store.CheckSucceeded {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("%+v", rows[0])
		case <-g.entered:
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestStoreErrors(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	run := f.run(t, specYAML, `{"repo":"o/r","sha":"abc"}`)

	// A version that does not parse is not reported, and not retried.
	w, _ := f.st.ApplyWorkflow(ctx, "broken", "steps: [", "{}", "a")
	bad := &store.Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: w.Version, TriggerKind: "manual"}
	_, _ = f.st.EnqueueRun(ctx, bad, nil)
	if f.r.sync(ctx, bad.ID) != 0 {
		t.Fatal("unparsable version")
	}
	missing := &store.Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: 99, TriggerKind: "manual"}
	_, _ = f.st.EnqueueRun(ctx, missing, nil)
	if f.r.sync(ctx, missing.ID) != 0 {
		t.Fatal("missing version")
	}

	_ = f.st.Close()
	if f.r.sync(ctx, run.ID) != f.r.o.RetryBase {
		t.Fatal("a store error is retried")
	}
	due := map[string]time.Time{}
	f.r.sweep(ctx, due)
	if len(due) != 0 {
		t.Fatal(due)
	}
	if finished(store.StepSkipped) != true || finished(store.StepCancelled) != true || finished(store.StepRunning) {
		t.Fatal("finished")
	}
}

// A check without a provider id may still be on the provider when its
// create failed, or when an earlier daemon recorded it before it heard
// the id. Its report says so, so a reporter with find looks it up rather
// than create a second check; a fresh check, or one with an id, does not.
func TestReportSaysACheckMayExist(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	single := strings.Replace(specYAML, "    steps: [build, test]\n", "", 1)
	run := f.run(t, single, `{"repo":"o/r","sha":"abc"}`)
	f.forge.errs <- errors.New("HTTP 502")
	f.r.sync(ctx, run.ID) // fresh: created without a lookup, and fails
	f.r.sync(ctx, run.ID) // that create may have been kept
	if _, err := f.st.ClaimRun(ctx, "daemon"); err != nil {
		t.Fatal(err)
	}
	f.r.sync(ctx, run.ID) // has its id
	var got []bool
	for _, rs := range f.reports() {
		for _, r := range rs {
			got = append(got, r.MayExist)
		}
	}
	if fmt.Sprint(got) != "[false true false]" {
		t.Fatalf("may exist: %v", got)
	}

	// Recorded, but never sent, by a daemon that then stopped.
	other := f.run(t, single, `{"repo":"o/r","sha":"def"}`)
	spec, err := f.r.spec(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.ensure(ctx, other, spec); err != nil {
		t.Fatal(err)
	}
	later := New(Options{Store: f.st, Events: f.bus, Publisher: f.forge, Catalog: fakeCatalog{},
		Now: func() time.Time { return time.Now().Add(time.Minute) }})
	later.sync(ctx, other.ID)
	rs := f.reports()
	if len(rs) != 1 {
		t.Fatalf("%v", rs)
	}
	for _, r := range rs {
		if len(r) != 1 || !r[0].MayExist {
			t.Fatalf("after a restart: %+v", r)
		}
	}
}
