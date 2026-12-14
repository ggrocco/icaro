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
		}}
	var b strings.Builder
	printRun(&b, run)
	out := b.String()
	for _, want := range []string{"checks:", "icaro / ci  ", "github.statuses", "running",
		"pending", "last report failed (3 attempts): HTTP 502", "off", "target sha renders empty"} {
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
