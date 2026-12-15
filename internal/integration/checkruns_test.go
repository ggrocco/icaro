package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"icaro/internal/config"
)

// checkRunsFixture runs the bundled github manifest against the fake
// server, with the App provider faked.
func checkRunsFixture(t *testing.T) (*execFixture, *fakeApps, *[]sent) {
	t.Helper()
	f := newExecFixtureWith(t, nil)
	f.exec.Resolver = fakeResolver{"api.github.com": "140.82.112.6", "ghe.corp.example": "93.184.216.40"}
	apps := &fakeApps{}
	f.exec.Apps = apps
	var got []sent
	f.respond = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		got = append(got, sent{r.Method + " " + r.URL.Path, body})
		if r.Method == http.MethodPost {
			w.WriteHeader(201)
		}
		_, _ = w.Write([]byte(`{"id": 4, "status": "queued", "html_url": "https://github.com/acme/app/runs/4"}`))
	}
	return f, apps, &got
}

// Without the App, a check reports commit statuses and says why; with it,
// check runs. A reporter without a fallback, or one named, is kept.
func TestPickReporterFallsBackWithoutTheApp(t *testing.T) {
	f, _, _ := checkRunsFixture(t)
	ctx := context.Background()
	picked, note, err := f.exec.PickReporter(ctx, "github", "")
	if err != nil || picked != "statuses" || !strings.Contains(note, "check-runs needs the GitHub App (github.app_id and github.app_private_key)") {
		t.Fatalf("%q %q %v", picked, note, err)
	}
	if picked, note, err := f.exec.PickReporter(ctx, "github", "statuses"); err != nil || picked != "statuses" || note != "" {
		t.Fatalf("named statuses: %q %q %v", picked, note, err)
	}
	if picked, _, err := f.exec.PickReporter(ctx, "gitlab", ""); err != nil || picked != "statuses" {
		t.Fatalf("gitlab has no fallback: %q %v", picked, err)
	}
	// Bound to another host, the App is configured but misbound: the
	// check keeps check runs, whose reports then fail and say why.
	if err := f.secrets.Set(ctx, "github.app_id", "2345", []string{"ghe.corp.example"}); err != nil {
		t.Fatal(err)
	}
	if picked, note, err := f.exec.PickReporter(ctx, "github", "check-runs"); err != nil || picked != "check-runs" || note != "" {
		t.Fatalf("app bound elsewhere: %q %q %v", picked, note, err)
	}
	f.settings["github"] = config.IntegrationConfig{BaseURL: "https://ghe.corp.example/api/v3"}
	if picked, note, err := f.exec.PickReporter(ctx, "github", "check-runs"); err != nil || picked != "check-runs" || note != "" {
		t.Fatalf("app on GHES: %q %q %v", picked, note, err)
	}
	delete(f.settings, "github")
	if err := f.secrets.Set(ctx, "github.app_id", "2345", []string{"api.github.com"}); err != nil {
		t.Fatal(err)
	}
	if picked, note, err := f.exec.PickReporter(ctx, "github", ""); err != nil || picked != "check-runs" || note != "" {
		t.Fatalf("with the app: %q %q %v", picked, note, err)
	}
	for _, c := range []struct{ integ, name string }{{"nope", ""}, {"slack", ""}} {
		if _, _, err := f.exec.PickReporter(ctx, c.integ, c.name); err == nil {
			t.Errorf("%s: no reporter", c.integ)
		}
	}
	f.exec.Secrets = nil
	if _, _, err := f.exec.PickReporter(ctx, "github", ""); err == nil {
		t.Fatal("no secret store")
	}
}

func annotationsN(n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = map[string]any{"path": "a.go", "start_line": float64(i + 1), "end_line": float64(i + 1), "annotation_level": "warning", "message": fmt.Sprint("m", i)}
	}
	return out
}

// A check run is created with its state and output, updated by id, and a
// finished run's 120 annotations arrive in three requests.
func TestCheckRunsReport(t *testing.T) {
	f, apps, got := checkRunsFixture(t)
	ctx := context.Background()
	if err := f.secrets.Set(ctx, "github.app_id", "2345", []string{"api.github.com"}); err != nil {
		t.Fatal(err)
	}
	rep := CheckReport{Integration: "github", Reporter: "check-runs", Name: "icaro / ci", State: CheckQueued, Title: "Queued", Summary: "s",
		ExternalID: "icaro:r1", Target: map[string]any{"repo": "acme/app", "sha": "ce58745"}}
	res, err := f.exec.Report(ctx, rep)
	if err != nil || res.ID != "4" || res.URL != "https://github.com/acme/app/runs/4" || res.Warning != "" {
		t.Fatalf("%+v %v", res, err)
	}
	req := <-f.last
	if !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ghs_") || len(apps.reqs) != 1 || apps.reqs[0].Permissions["checks"] != "write" {
		t.Fatalf("check runs use the App: %q %+v", req.Header.Get("Authorization"), apps.reqs)
	}
	s := (*got)[0]
	out, _ := s.body["output"].(map[string]any)
	if s.path != "POST /repos/acme/app/check-runs" || s.body["status"] != "queued" || s.body["head_sha"] != "ce58745" || s.body["external_id"] != "icaro:r1" ||
		s.body["name"] != "icaro / ci" || out["title"] != "Queued" || out["summary"] != "s" {
		t.Fatalf("%+v", s)
	}
	for _, k := range []string{"conclusion", "details_url"} {
		if _, ok := s.body[k]; ok {
			t.Fatalf("absent %s is left out: %v", k, s.body)
		}
	}
	if _, ok := out["annotations"]; ok {
		t.Fatalf("no annotations, no member: %v", out)
	}

	rep.ID, rep.State, rep.Annotations, rep.DetailsURL = res.ID, CheckFailed, annotationsN(120), "https://icaro.example/#/runs/r1"
	res, err = f.exec.Report(ctx, rep)
	if err != nil || res.ID != "4" || res.Warning != "" {
		t.Fatalf("%+v %v", res, err)
	}
	var sizes []int
	for _, s := range (*got)[1:] {
		<-f.last
		out, _ := s.body["output"].(map[string]any)
		list, _ := out["annotations"].([]any)
		sizes = append(sizes, len(list))
		if s.path != "PATCH /repos/acme/app/check-runs/4" || s.body["status"] != "completed" || s.body["conclusion"] != "failure" || s.body["details_url"] != "https://icaro.example/#/runs/r1" {
			t.Fatalf("%+v", s)
		}
	}
	if fmt.Sprint(sizes) != "[50 50 20]" {
		t.Fatalf("batches %v", sizes)
	}

	// A batch after the first that fails is a warning: the state landed.
	*got = nil
	n := 0
	f.respond = func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 2 {
			w.WriteHeader(422)
			_, _ = w.Write([]byte(`{"message": "Invalid annotation"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id": 4, "status": "completed", "html_url": "https://github.com/acme/app/runs/4"}`))
	}
	res, err = f.exec.Report(ctx, rep)
	if err != nil || res.ID != "4" || !strings.Contains(res.Warning, "annotations batch 2 of 3") || res.URL == "" {
		t.Fatalf("%+v %v", res, err)
	}
	<-f.last
	<-f.last
}

// A reporter's link must be an https URL to be kept.
func TestReportLinkMustBeHTTPS(t *testing.T) {
	f, _, _ := checkRunsFixture(t)
	ctx := context.Background()
	if err := f.secrets.Set(ctx, "github.app_id", "2345", []string{"api.github.com"}); err != nil {
		t.Fatal(err)
	}
	f.respond = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id": 4, "status": "queued", "html_url": "javascript:alert(1)"}`))
	}
	res, err := f.exec.Report(ctx, CheckReport{Integration: "github", Reporter: "check-runs", Name: "n", State: CheckQueued, Title: "t", Summary: "s",
		Target: map[string]any{"repo": "acme/app", "sha": "ce58745"}})
	if err != nil || res.URL != "" || res.ID != "4" {
		t.Fatalf("%+v %v", res, err)
	}
	<-f.last
}

func TestBatches(t *testing.T) {
	for _, c := range []struct {
		n, per, max int
		want        string
	}{
		{0, 50, 1000, "[]"}, {1, 50, 1000, "[1]"}, {50, 50, 1000, "[50]"}, {51, 50, 1000, "[50 1]"},
		{120, 50, 100, "[50 50]"}, {7, 3, 7, "[3 3 1]"}, {5, 0, 10, "[]"}, {5, -1, 10, "[]"},
		{6, 3, 10, "[3 3]"}, {2, 5, 10, "[2]"}, {9, 1, 3, "[1 1 1]"}, {4, 2, 0, "[]"},
	} {
		var sizes []int
		for _, b := range Batches(annotationsN(c.n), c.per, c.max) {
			sizes = append(sizes, len(b))
		}
		if got := fmt.Sprint(sizes); got != c.want && (c.want != "[]" || sizes != nil) {
			t.Errorf("%d/%d/%d: %s, want %s", c.n, c.per, c.max, got, c.want)
		}
	}
}

func TestValidateReporterExtras(t *testing.T) {
	base := reporterBase + `
checks:
  runs:
    target: { repo: { type: string, required: true } }
    create: set-status
    inputs: { repo: "${{ check.target.repo }}", state: "${{ check.state }}" }
    states: { queued: q, running: r, waiting: w, succeeded: s, failed: f, cancelled: c, skipped: k }
    default: true
  plain:
    target: { repo: { type: string, required: true }, sha: { type: string, required: true } }
    create: set-status
    inputs: { repo: "${{ check.target.repo }}", state: "${{ check.state }}" }
    states: { queued: q, running: r, waiting: w, succeeded: s, failed: f, cancelled: c, skipped: k }
`
	cases := []struct{ name, edit, want string }{
		{"self", "    default: true\n", "    default: true\n    fallback: runs\n"},
		{"unknown", "    default: true\n", "    default: true\n    fallback: plan\n"},
		{"target", "    default: true\n", "    default: true\n    fallback: plain\n"},
		{"no update", "    default: true\n", "    default: true\n    annotations: { per_request: 5, max: 10 }\n"},
		{"max", "    default: true\n", "    default: true\n    update: patch-status\n    annotations: { per_request: 5, max: 2 }\n"},
		{"link", "    default: true\n", "    default: true\n    link: nope\n"},
		{"annotations field", `state: "${{ check.state }}" }` + "\n    states: { queued: q, running: r, waiting: w, succeeded: s, failed: f, cancelled: c, skipped: k }\n    default: true",
			`state: "${{ check.state }}", label: "${{ check.annotations }}" }` + "\n    states: { queued: q, running: r, waiting: w, succeeded: s, failed: f, cancelled: c, skipped: k }\n    default: true"},
	}
	wants := map[string]string{
		"self": "cannot be its own fallback", "unknown": `unknown reporter "plan"`, "target": `fallback plain needs target field "sha"`,
		"no update": "needs an update action", "max": "max (2) is below per_request (5)", "link": `has no output "nope"`,
		"annotations field": "check.annotations needs the reporter's annotations block",
	}
	for _, c := range cases {
		src := strings.Replace(base, c.edit, c.want, 1)
		if src == base {
			t.Fatalf("%s: edit did not apply", c.name)
		}
		_, issues, _ := Parse([]byte(src))
		if !strings.Contains(fmt.Sprint(issues), wants[c.name]) {
			t.Errorf("%s: %v", c.name, issues)
		}
	}
	// A fallback with a fallback of its own.
	src := strings.Replace(base, "    default: true\n", "    default: true\n    fallback: plain\n", 1)
	src = strings.Replace(src, "    target: { repo: { type: string, required: true }, sha: { type: string, required: true } }", "    target: { repo: { type: string, required: true } }\n    fallback: runs", 1)
	if _, issues, _ := Parse([]byte(src)); !strings.Contains(fmt.Sprint(issues), "reporter plain has a fallback of its own") {
		t.Errorf("chained: %v", issues)
	}
	// The good form parses.
	good := strings.Replace(base, "    default: true\n", "    default: true\n    update: patch-status\n    fallback: plain\n    annotations: { per_request: 5, max: 10 }\n    link: id\n", 1)
	good = strings.Replace(good, `inputs: { repo: "${{ check.target.repo }}", state: "${{ check.state }}" }`, `inputs: { repo: "${{ check.target.repo }}", state: "${{ check.state }}", id: "${{ check.id }}", label: "${{ check.annotations }}" }`, 1)
	good = strings.Replace(good, "sha: { type: string, required: true }", "sha: { type: string }", 1)
	if _, issues, err := Parse([]byte(good)); err != nil || len(issues) != 0 {
		t.Fatalf("%v %v", issues, err)
	}
}
