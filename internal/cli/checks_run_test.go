package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"icaro/internal/apiclient"
)

func TestPrintRunChecks(t *testing.T) {
	run := &apiclient.Run{ID: "r1", Workflow: "ci", Status: "running", Outputs: json.RawMessage(`{}`),
		Checks: []apiclient.RunCheck{
			{Integration: "github", Reporter: "statuses", Name: "icaro / ci", State: "running"},
			{Integration: "github", Reporter: "statuses", Name: "icaro / ci / test", Step: "test", Error: "HTTP 502", Attempts: 3},
			{Integration: "gitlab", Reporter: "statuses", Name: "other", Off: "target sha renders empty"},
			{Integration: "github", Reporter: "statuses", Name: "fallen back", State: "queued", Note: "reports through statuses: check-runs needs the GitHub App"},
			{Integration: "github", Reporter: "check-runs", Name: "linked", State: "succeeded", URL: "https://github.com/acme/app/runs/4"},
		}}
	var b strings.Builder
	printRun(&b, run)
	out := b.String()
	for _, want := range []string{"checks:", "icaro / ci  ", "github.statuses", "running",
		"pending", "last report failed (3 attempts): HTTP 502", "off", "target sha renders empty",
		"reports through statuses: check-runs needs the GitHub App", "github.check-runs  succeeded  https://github.com/acme/app/runs/4"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	b.Reset()
	printRun(&b, &apiclient.Run{ID: "r", Outputs: json.RawMessage(`{}`)})
	if strings.Contains(b.String(), "checks:") {
		t.Fatal(b.String())
	}
}

func TestResultLine(t *testing.T) {
	for _, c := range []struct {
		r    apiclient.WorkflowResult
		want string
	}{
		{apiclient.WorkflowResult{Workflow: "ci", Event: "push", RunID: "r2"}, "  ci (push): r2"},
		{apiclient.WorkflowResult{Workflow: "ci", Event: "check_run.rerequested", RunID: "r2", RerunOf: "r1"}, "  ci (check_run.rerequested): r2 (rerun of r1)"},
		{apiclient.WorkflowResult{Workflow: "(rerun)", Event: "check_run.rerequested", Skipped: "rerun refused: x", RerunOf: "r1"}, "  (rerun) (check_run.rerequested): rerun refused: x"},
	} {
		if got := resultLine(c.r); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}
