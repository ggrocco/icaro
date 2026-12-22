//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/store"
)

// The Phase 26 acceptance criteria (ADR 0061), against a fake forge that
// speaks GitHub's and GitLab's REST APIs: the daemon's github and gitlab
// integrations point their base_url at it.

const (
	ghRepo  = "acme/app"
	ghSHA   = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	glProj  = 12
	glSHA   = "9fceb02d0ae598e95dc970b74767f19372d61af8"
	glMRRef = "feature"
)

// pullRequest is a pull_request.<action> delivery from the App.
func pullRequest(action, sha string) map[string]any {
	return map[string]any{
		"action": action, "number": 7,
		"pull_request": map[string]any{
			"number": 7, "title": "Add a feature", "user": map[string]any{"login": "ana"},
			"head": map[string]any{"ref": "feature", "sha": sha}, "base": map[string]any{"ref": "main"},
			"html_url": "https://github.test/" + ghRepo + "/pull/7", "draft": false, "merged": false,
		},
		"repository":   map[string]any{"full_name": ghRepo},
		"sender":       map[string]any{"login": "ana"},
		"installation": map[string]any{"id": forgeInstall},
	}
}

// mergeRequest is a merge_request open delivery.
func mergeRequest(sha string) map[string]any {
	return map[string]any{
		"object_kind": "merge_request",
		"user":        map[string]any{"username": "ana"},
		"project":     map[string]any{"id": glProj, "path_with_namespace": ghRepo},
		"object_attributes": map[string]any{
			"action": "open", "iid": 3, "title": "Add a feature", "source_branch": glMRRef, "target_branch": "main",
			"last_commit": map[string]any{"id": sha}, "url": "https://gitlab.test/" + ghRepo + "/-/merge_requests/3",
		},
	}
}

// checksWorkflow is a workflow on trigger with a checks block on integ,
// over steps.
func checksWorkflow(name, integ, event, extraChecks, steps string) string {
	target := "{repo: \"${{ trigger.repo }}\", sha: \"${{ trigger.head_sha }}\"}"
	if integ == "gitlab" {
		target = "{project_id: \"${{ trigger.project_id }}\", sha: \"${{ trigger.sha }}\", ref: \"${{ trigger.source_branch }}\"}"
	}
	return fmt.Sprintf(`version: 1
name: %s
triggers:
  - integration: %s
    event: %s
checks:
  - integration: %s
    name: "icaro / %s"
    target: %s
%ssteps:
%s`, name, integ, event, integ, name, target, extraChecks, steps)
}

// blocker is a manual workflow that holds the only run slot for a while,
// so the next run is seen queued.
const blocker = `version: 1
name: blocker
triggers: [{type: manual}]
steps:
  - id: hold
    image: ` + busybox + `
    command: sleep 8
`

const failingSteps = `  - id: build
    image: ` + busybox + `
    command: sleep 3; echo built
  - id: test
    needs: [build]
    image: ` + busybox + `
    command: echo "2 tests failed"; exit 1
`

// waitCheck waits until the fake forge holds a check run of this name
// whose latest state is want, and returns it.
func waitCheck(t *testing.T, f *forge, name, want string) fakeCheckRun {
	t.Helper()
	var c fakeCheckRun
	waitFor(t, "check run "+name+" "+want, func() bool {
		runs := f.checkRunsNamed(name)
		if len(runs) == 0 {
			return false
		}
		c = runs[len(runs)-1]
		return len(c.States) > 0 && c.States[len(c.States)-1] == want
	})
	return c
}

// waitStatus waits until a commit status's latest state is want.
func waitStatus(t *testing.T, f *forge, key, want string) []string {
	t.Helper()
	var h []string
	waitFor(t, "status "+key+" "+want, func() bool {
		h = f.statusHistory(key)
		return len(h) > 0 && h[len(h)-1] == want
	})
	return h
}

func TestChecksReportAFailingPullRequest(t *testing.T) {
	f := newForge(t)
	d := newChecksDaemon(t, f, credsApp, 1)
	d.apply("blocker", blocker)
	d.apply("pr-github", checksWorkflow("pr-github", "github", "pull_request.opened", "    steps: [build, test]\n", failingSteps))
	d.apply("mr-gitlab", checksWorkflow("mr-gitlab", "gitlab", "merge_request.opened", "", failingSteps))

	// GitHub: queued behind the blocker, then in progress, then failed at
	// its second step.
	d.icaro(context.Background(), "run", "blocker")
	d.hook("github", "pull_request", pullRequest("opened", ghSHA))
	gh := d.runOf("pr-github", 1)
	d.waitRun(gh, "failed")
	c := waitCheck(t, f, "icaro / pr-github", "completed/failure")
	if want := []string{"queued", "in_progress", "completed/failure"}; !slices.Equal(c.States, want) {
		t.Fatalf("run check states %v, want %v", c.States, want)
	}
	if c.Repo != ghRepo || c.SHA != ghSHA || c.ExternalID != "icaro:"+gh {
		t.Fatalf("run check %+v", c)
	}
	if !strings.Contains(c.Title, "test") || !strings.Contains(c.Summary, "| `build` | succeeded") || !strings.Contains(c.Summary, "| `test` | failed") {
		t.Fatalf("title %q, summary:\n%s", c.Title, c.Summary)
	}
	if b := waitCheck(t, f, "icaro / pr-github / build", "completed/success"); b.States[0] != "queued" {
		t.Fatalf("build check states %v", b.States)
	}
	waitCheck(t, f, "icaro / pr-github / test", "completed/failure")
	if len(f.checkRuns()) != 3 {
		t.Fatalf("check runs: %+v", f.checkRuns())
	}
	// The run shows each check as the provider accepted it.
	var run runJSON
	waitFor(t, "the run's checks recorded", func() bool {
		run = d.run(gh)
		return len(run.Checks) == 3 && run.Checks[0].State != "" && run.Checks[1].State != "" && run.Checks[2].State != ""
	})
	for _, ch := range run.Checks {
		want := "failed"
		if ch.Step == "build" {
			want = "succeeded"
		}
		if ch.State != want || ch.Error != "" || !strings.HasPrefix(ch.URL, "https://github.test/") {
			t.Fatalf("checks on the run: %+v", run.Checks)
		}
	}

	// GitLab: pending, running, failed.
	d.icaro(context.Background(), "run", "blocker")
	d.hook("gitlab", "Merge Request Hook", mergeRequest(glSHA))
	gl := d.runOf("mr-gitlab", 1)
	d.waitRun(gl, "failed")
	key := fmt.Sprintf("gl %d %s icaro / mr-gitlab", glProj, glSHA)
	if h := waitStatus(t, f, key, "failed"); !slices.Equal(h, []string{"pending", "running", "failed"}) {
		t.Fatalf("gitlab status %v", h)
	}
}

func TestChecksReportCancelledTimedOutAndParkedRuns(t *testing.T) {
	f := newForge(t)
	d := newChecksDaemon(t, f, credsApp, 4)
	d.apply("pr-cancel", checksWorkflow("pr-cancel", "github", "pull_request.opened", "", `  - id: long
    image: `+busybox+`
    command: sleep 120
`))
	d.apply("pr-timeout", checksWorkflow("pr-timeout", "github", "pull_request.opened", "", `  - id: slow
    image: `+busybox+`
    command: sleep 120
    timeout: 3s
`))
	d.apply("pr-approval", checksWorkflow("pr-approval", "github", "pull_request.opened", "", `  - id: review
    approval: {message: "Ship it?"}
  - id: ship
    needs: [review]
    image: `+busybox+`
    command: echo shipped
`))
	d.apply("mr-approval", checksWorkflow("mr-approval", "gitlab", "merge_request.opened", "", `  - id: review
    approval: {message: "Ship it?"}
`))

	// One delivery starts the three GitHub workflows.
	d.hook("github", "pull_request", pullRequest("opened", ghSHA))
	cancel, timeout, approval := d.runOf("pr-cancel", 1), d.runOf("pr-timeout", 1), d.runOf("pr-approval", 1)

	// Cancelled from the UI's API, while its step runs.
	waitCheck(t, f, "icaro / pr-cancel", "in_progress")
	d.icaro(context.Background(), "runs", "cancel", cancel)
	d.waitRun(cancel, "cancelled")
	waitCheck(t, f, "icaro / pr-cancel", "completed/cancelled")

	// Timed out: the step's timeout fails the run.
	d.waitRun(timeout, "failed")
	if c := waitCheck(t, f, "icaro / pr-timeout", "completed/failure"); !strings.Contains(c.Summary, "| `slow` | failed") {
		t.Fatalf("timeout summary:\n%s", c.Summary)
	}

	// Parked on an approval: in progress, saying it waits, until approved.
	d.waitRun(approval, "waiting")
	waitFor(t, "the parked run's check says it waits", func() bool {
		c := f.checkRunsNamed("icaro / pr-approval")
		return len(c) == 1 && slices.Contains(c[0].States, "in_progress") && strings.Contains(strings.ToLower(c[0].Title), "wait")
	})
	d.icaro(context.Background(), "runs", "approve", approval, "review")
	d.waitRun(approval, "succeeded")
	waitCheck(t, f, "icaro / pr-approval", "completed/success")

	// GitLab: the parked run shows running, and cancelling it canceled.
	d.hook("gitlab", "Merge Request Hook", mergeRequest(glSHA))
	gl := d.runOf("mr-approval", 1)
	d.waitRun(gl, "waiting")
	key := fmt.Sprintf("gl %d %s icaro / mr-approval", glProj, glSHA)
	waitStatus(t, f, key, "running")
	d.icaro(context.Background(), "runs", "cancel", gl)
	d.waitRun(gl, "cancelled")
	if h := waitStatus(t, f, key, "canceled"); h[0] != "pending" && h[0] != "running" {
		t.Fatalf("gitlab status %v", h)
	}
}

func TestChecksSurviveADaemonKill(t *testing.T) {
	f := newForge(t)
	d := newChecksDaemon(t, f, credsApp, 1)
	d.apply("pr-kill", checksWorkflow("pr-kill", "github", "pull_request.opened", "    steps: [work]\n", `  - id: work
    image: `+busybox+`
    command: sleep 15; echo done
`))
	d.hook("github", "pull_request", pullRequest("opened", ghSHA))
	id := d.runOf("pr-kill", 1)
	waitCheck(t, f, "icaro / pr-kill", "in_progress")
	waitCheck(t, f, "icaro / pr-kill / work", "in_progress")

	// SIGKILL: nothing is flushed or said goodbye to.
	pid := daemonPID(t, d.harness)
	if err := command("kill", "-9", pid).Run(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the daemon to die", func() bool { return command("kill", "-0", pid).Run() != nil })
	d.icaro(context.Background(), "serve", "--background")

	d.waitRun(id, "succeeded")
	waitCheck(t, f, "icaro / pr-kill", "completed/success")
	waitCheck(t, f, "icaro / pr-kill / work", "completed/success")
	// One check each on the provider, not two.
	if got := len(f.checkRuns()); got != 2 {
		t.Fatalf("%d check runs on the provider, want 2: %+v", got, f.checkRuns())
	}
}

func TestChecksSurviveACrashDuringCreate(t *testing.T) {
	f := newForge(t)
	d := newChecksDaemon(t, f, credsApp, 1)
	d.apply("pr-crash", checksWorkflow("pr-crash", "github", "pull_request.opened", "", `  - id: work
    image: `+busybox+`
    command: sleep 10; echo done
`))
	// GitHub keeps the check run, but the daemon dies before it hears its id.
	release := f.holdCreates()
	d.hook("github", "pull_request", pullRequest("opened", ghSHA))
	id := d.runOf("pr-crash", 1)
	waitFor(t, "the check run to be created", func() bool { return len(f.checkRunsNamed("icaro / pr-crash")) == 1 })
	pid := daemonPID(t, d.harness)
	if err := command("kill", "-9", pid).Run(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the daemon to die", func() bool { return command("kill", "-0", pid).Run() != nil })
	release()
	d.icaro(context.Background(), "serve", "--background")

	d.waitRun(id, "succeeded")
	c := waitCheck(t, f, "icaro / pr-crash", "completed/success")
	if got := f.checkRunsNamed("icaro / pr-crash"); len(got) != 1 {
		t.Fatalf("%d check runs on the provider, want 1: %+v", len(got), got)
	}
	if c.ExternalID != "icaro:"+id {
		t.Fatalf("check run %+v", c)
	}
}

// lintSteps writes 120 warnings on src/app.go, one per line.
const lintSteps = `  - id: lint
    image: ` + busybox + `
    command: |
      s=""; i=1
      while [ $i -le 120 ]; do
        [ -n "$s" ] && s="$s,"
        s="$s{\"path\":\"src/app.go\",\"start_line\":$i,\"level\":\"warning\",\"title\":\"lint\",\"message\":\"line $i is too long\"}"
        i=$((i+1))
      done
      echo "{\"annotations\":[$s]}" > /icaro/output.json
    outputs: {annotations: "json:annotations"}
`

func TestChecksSendAnnotationsInBatches(t *testing.T) {
	f := newForge(t)
	d := newChecksDaemon(t, f, credsApp, 1)
	d.apply("pr-lint", checksWorkflow("pr-lint", "github", "pull_request.opened",
		"    annotations: \"${{ steps.lint.outputs.annotations }}\"\n", lintSteps))
	d.hook("github", "pull_request", pullRequest("opened", ghSHA))
	id := d.runOf("pr-lint", 1)
	d.waitRun(id, "succeeded")
	c := waitCheck(t, f, "icaro / pr-lint", "completed/success")
	waitFor(t, "120 annotations", func() bool {
		c = f.checkRunsNamed("icaro / pr-lint")[0]
		return len(c.Annotations) >= 120
	})
	if c.AnnotationRequests != 3 || len(c.Annotations) != 120 {
		t.Fatalf("%d annotations in %d requests, want 120 in 3", len(c.Annotations), c.AnnotationRequests)
	}
	for i, a := range c.Annotations {
		line := float64(i + 1)
		if a["path"] != "src/app.go" || a["start_line"] != line || a["end_line"] != line || a["annotation_level"] != "warning" || a["message"] != fmt.Sprintf("line %d is too long", i+1) {
			t.Fatalf("annotation %d: %v", i, a)
		}
	}
}

// rerequested is a check_run.rerequested delivery for check run c.
func rerequested(c fakeCheckRun, appID int, sha, external string) map[string]any {
	return map[string]any{
		"action": "rerequested",
		"check_run": map[string]any{
			"id": c.ID, "name": c.Name, "head_sha": sha, "external_id": external,
			"app":      map[string]any{"id": appID},
			"html_url": fmt.Sprintf("https://github.test/%s/runs/%d", ghRepo, c.ID),
		},
		"repository":   map[string]any{"full_name": ghRepo},
		"sender":       map[string]any{"login": "bob"},
		"installation": map[string]any{"id": forgeInstall},
	}
}

func TestChecksRerunFromGitHub(t *testing.T) {
	f := newForge(t)
	d := newChecksDaemon(t, f, credsApp, 1)
	d.apply("pr-rerun", checksWorkflow("pr-rerun", "github", "pull_request.opened", "    rerun: true\n", `  - id: test
    image: `+busybox+`
    command: echo ok
`))
	d.hook("github", "pull_request", pullRequest("opened", ghSHA))
	first := d.runOf("pr-rerun", 1)
	orig := d.waitRun(first, "succeeded")
	c := waitCheck(t, f, "icaro / pr-rerun", "completed/success")

	// A new version of the workflow: the rerun must still run version 1.
	d.apply("pr-rerun", checksWorkflow("pr-rerun", "github", "pull_request.opened", "    rerun: true\n", `  - id: test
    image: `+busybox+`
    command: echo version two
`))

	// Forged or foreign: another App, another SHA, an unknown run.
	for _, forged := range []map[string]any{
		rerequested(c, 999, ghSHA, c.ExternalID),
		rerequested(c, forgeAppID, glSHA, c.ExternalID),
		rerequested(c, forgeAppID, ghSHA, "icaro:01KAAAAAAAAAAAAAAAAAAAAAAA"),
		rerequested(c, forgeAppID, ghSHA, "someone-else:"+first),
	} {
		d.hook("github", "check_run", forged)
	}
	time.Sleep(3 * time.Second)
	if runs := d.runs("pr-rerun"); len(runs) != 1 {
		t.Fatalf("a forged re-run started %d runs", len(runs)-1)
	}

	// Pressing Re-run.
	d.hook("github", "check_run", rerequested(c, forgeAppID, ghSHA, c.ExternalID))
	second := d.runOf("pr-rerun", 2)
	again := d.waitRun(second, "succeeded")
	if again.RerunOf != first || again.Version != orig.Version || string(again.Trigger) != string(orig.Trigger) || !strings.Contains(again.Actor, "bob") {
		t.Fatalf("rerun %+v\nof %+v", again, orig)
	}
	// It reports to a check run of its own.
	waitFor(t, "the rerun's check", func() bool {
		for _, r := range f.checkRunsNamed("icaro / pr-rerun") {
			if r.ExternalID == "icaro:"+second && slices.Contains(r.States, "completed/success") {
				return true
			}
		}
		return false
	})
	if runs := d.runs("pr-rerun"); len(runs) != 2 {
		t.Fatalf("%d runs, want 2", len(runs))
	}
}

func TestChecksFallBackToStatusesWithAToken(t *testing.T) {
	f := newForge(t)
	d := newChecksDaemon(t, f, credsPAT, 1)
	d.apply("pr-pat", checksWorkflow("pr-pat", "github", "pull_request.opened", "", `  - id: test
    image: `+busybox+`
    command: sleep 3; echo ok
`))
	d.hook("github", "pull_request", pullRequest("opened", ghSHA))
	id := d.runOf("pr-pat", 1)
	run := d.waitRun(id, "succeeded")
	h := waitStatus(t, f, "gh "+ghRepo+" "+ghSHA+" icaro / pr-pat", "success")
	if h[0] != "pending" {
		t.Fatalf("statuses %v", h)
	}
	if len(f.checkRuns()) != 0 {
		t.Fatalf("check runs with a token: %+v", f.checkRuns())
	}
	if len(run.Checks) != 1 || run.Checks[0].Note == "" || !strings.Contains(run.Checks[0].Note, "App") {
		t.Fatalf("checks %+v", run.Checks)
	}
	if out := d.icaro(context.Background(), "runs", "get", id); !strings.Contains(out, run.Checks[0].Note) {
		t.Fatalf("runs get does not say why:\n%s", out)
	}
}

// duration is how long a finished run ran.
func duration(t *testing.T, r runJSON) time.Duration {
	t.Helper()
	if r.StartedAt == nil || r.FinishedAt == nil {
		t.Fatalf("run %s has no start or end", r.ID)
	}
	a, err1 := time.Parse(time.RFC3339Nano, *r.StartedAt)
	b, err2 := time.Parse(time.RFC3339Nano, *r.FinishedAt)
	if err1 != nil || err2 != nil {
		t.Fatalf("times %q %q", *r.StartedAt, *r.FinishedAt)
	}
	return b.Sub(a)
}

func TestChecksAFailingProviderDoesNotTouchTheRun(t *testing.T) {
	f := newForge(t)
	d := newChecksDaemon(t, f, credsApp, 1)
	d.apply("pr-500", checksWorkflow("pr-500", "github", "pull_request.opened", "    steps: [work]\n", `  - id: work
    image: `+busybox+`
    command: sleep 3; echo done
`))

	// The same run against a healthy provider, then one that answers 500.
	d.hook("github", "pull_request", pullRequest("opened", ghSHA))
	healthy := d.waitRun(d.runOf("pr-500", 1), "succeeded")
	waitCheck(t, f, "icaro / pr-500", "completed/success")
	f.failReports(true)
	before := f.reportCount()
	d.hook("github", "pull_request", pullRequest("opened", glSHA))
	broken := d.waitRun(d.runOf("pr-500", 2), "succeeded")
	if f.reportCount() == before {
		t.Fatal("no report reached the failing provider")
	}
	if a, b := duration(t, healthy), duration(t, broken); b-a > 2*time.Second || a-b > 2*time.Second {
		t.Fatalf("run took %s against a failing provider, %s against a healthy one", b, a)
	}
	waitFor(t, "the run to show the failed report", func() bool {
		r := d.run(broken.ID)
		return len(r.Checks) > 0 && strings.Contains(r.Checks[0].Error, "500")
	})

	// Doctor warns once the reports have failed for over an hour: the
	// one place this suite moves time, by backdating the failure.
	stopDaemon(daemonPID(t, d.harness))
	waitFor(t, "the daemon to stop", func() bool {
		_, err := os.Stat(filepath.Join(d.home, "run", "icaro.pid"))
		return os.IsNotExist(err)
	})
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(d.home, "config", "icaro.db"))
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * time.Hour).UTC().Format("2006-01-02T15:04:05.000000Z07:00")
	if _, err := st.DB().ExecContext(ctx, `UPDATE run_checks SET failing_since = ? WHERE run_id = ?`, past, broken.ID); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	out, _ := d.icaroErr(ctx, "", "doctor")
	if !strings.Contains(out, "failing to report for over an hour") {
		t.Fatalf("doctor:\n%s", out)
	}
}
