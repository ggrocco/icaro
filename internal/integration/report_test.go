package integration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const forgeManifest = reporterBase + `
checks:
  runs:
    target: { repo: { type: string, required: true } }
    create: set-status
    update: patch-status
    inputs:
      repo: "${{ check.target.repo }}"
      state: "${{ check.state.s }}"
      label: "${{ check.name }}|${{ check.title }}|${{ check.summary }}"
      url: "${{ check.details_url }}"
      id: "${{ check.id }}"
    states:
      queued: { s: q }
      running: { s: r }
      waiting: { s: w }
      succeeded: { s: ok }
      failed: { s: no }
      cancelled: { s: c }
      skipped: { s: k }
    limits: { title: 5, summary: 3 }
`

type sent struct {
	path string
	body map[string]any
}

func reportFixture(t *testing.T) (*execFixture, *[]sent) {
	t.Helper()
	f := newExecFixtureWith(t, map[string]string{"forge": forgeManifest})
	f.exec.Resolver = fakeResolver{"gitlab.com": "93.184.216.36", "api.forge.dev": "93.184.216.37"}
	ctx := context.Background()
	if err := f.secrets.Set(ctx, "gitlab.token", "glpat-abcdefghij123456", []string{"gitlab.com"}); err != nil {
		t.Fatal(err)
	}
	var got []sent
	f.respond = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		got = append(got, sent{r.URL.Path, body})
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id": 77, "status": "running"}`))
	}
	return f, &got
}

func TestReportGitLabStatus(t *testing.T) {
	f, got := reportFixture(t)
	ctx := context.Background()
	rep := CheckReport{Integration: "gitlab", Name: "icaro / ci", State: CheckRunning, Title: strings.Repeat("t", 300),
		ExternalID: "icaro:r1", Target: map[string]any{"project_id": float64(15), "sha": "abc"}}
	res, err := f.exec.Report(ctx, rep)
	id := res.ID
	if err != nil || id != "77" {
		t.Fatal(id, err)
	}
	req := <-f.last
	if req.Header.Get("PRIVATE-TOKEN") == "" {
		t.Fatal("the reporter goes through the integration's auth")
	}
	s := (*got)[0]
	if s.path != "/api/v4/projects/15/statuses/abc" {
		t.Fatal(s.path)
	}
	desc, _ := s.body["description"].(string)
	if s.body["state"] != "running" || s.body["name"] != "icaro / ci" || len([]rune(desc)) != 255 || !strings.HasSuffix(desc, "…") {
		t.Fatalf("%v", s.body)
	}
	for _, k := range []string{"ref", "target_url", "coverage"} {
		if _, ok := s.body[k]; ok {
			t.Fatalf("absent %s is left out: %v", k, s.body)
		}
	}

	rep.State, rep.DetailsURL, rep.Target["ref"] = CheckCancelled, "https://icaro.example/#/runs/r1", "feature"
	if _, err := f.exec.Report(ctx, rep); err != nil {
		t.Fatal(err)
	}
	<-f.last
	if b := (*got)[1].body; b["state"] != "canceled" || b["ref"] != "feature" || b["target_url"] != "https://icaro.example/#/runs/r1" {
		t.Fatalf("%v", b)
	}

	// A repeated transition is what a restart sends; it counts as sent.
	f.respond = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"message": "Cannot transition status via :run from :running"}`))
	}
	if res, err := f.exec.Report(ctx, CheckReport{Integration: "gitlab", State: CheckRunning, ID: "5", Target: map[string]any{"project_id": 15.0, "sha": "abc"}}); err != nil || res.ID != "5" {
		t.Fatal(id, err)
	}
	<-f.last
	f.respond = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(503)
	}
	_, err = f.exec.Report(ctx, CheckReport{Integration: "gitlab", State: CheckRunning, Target: map[string]any{"project_id": 15.0, "sha": "abc"}})
	var ae *ActionError
	if !errors.As(err, &ae) || ae.Status != 503 || ae.RetryAfter != 30*time.Second {
		t.Fatalf("%#v", err)
	}
	<-f.last
}

func TestReportCreateThenUpdate(t *testing.T) {
	f, got := reportFixture(t)
	ctx := context.Background()
	rep := CheckReport{Integration: "forge", Name: "n", State: CheckQueued, Title: "abcdefgh", Summary: "xyz", Target: map[string]any{"repo": "o/r"}}
	res, err := f.exec.Report(ctx, rep)
	id := res.ID
	if err != nil || id != "77" {
		t.Fatal(id, err)
	}
	<-f.last
	if s := (*got)[0]; s.path != "/s/o/r" || s.body["state"] != "q" {
		t.Fatalf("%+v", s)
	}
	rep.ID, rep.State = id, CheckSucceeded
	f.respond = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		*got = append(*got, sent{r.URL.Path, body})
		_, _ = w.Write([]byte(`{}`))
	}
	if res, err := f.exec.Report(ctx, rep); err != nil || res.ID != "77" {
		t.Fatal(res, err)
	}
	req := <-f.last
	if s := (*got)[1]; req.Method != http.MethodPatch || s.path != "/s/77" || s.body["state"] != "ok" {
		t.Fatalf("%s %+v", req.Method, s)
	}

	for _, bad := range []CheckReport{
		{Integration: "nope"},
		{Integration: "forge", Reporter: "nope"},
		{Integration: "forge", State: "bogus"},
	} {
		if _, err := f.exec.Report(ctx, bad); err == nil {
			t.Errorf("%+v: want an error", bad)
		}
	}
}

func TestReportInputErrorsAndIgnore(t *testing.T) {
	src := reporterBase + `
checks:
  bad:
    target: { repo: { type: string, required: true } }
    create: set-status
    inputs: { repo: "${{ check.target.repo }}", state: "${{ fromJSON(check.title) }}" }
` + reporterStates + `    ignore: "error.status == 409"
`
	f := newExecFixtureWith(t, map[string]string{"forge": src})
	f.exec.Resolver = fakeResolver{"api.forge.dev": "93.184.216.37"}
	ctx := context.Background()
	if _, err := f.exec.Report(ctx, CheckReport{Integration: "forge", State: CheckQueued, Title: "{", Target: map[string]any{"repo": "x"}}); err == nil || !strings.Contains(err.Error(), "input state") {
		t.Fatal(err)
	}
	f.respond = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(409) }
	if _, err := f.exec.Report(ctx, CheckReport{Integration: "forge", State: CheckQueued, Title: `"s"`, Target: map[string]any{"repo": "x"}}); err != nil {
		t.Fatal(err)
	}
	<-f.last
	if ignored("bogus ((", &ActionError{}) || ignored("true", errors.New("not an action error")) {
		t.Fatal("ignored")
	}
}

func TestCutAndRetryAfter(t *testing.T) {
	if Cut("héllo", 5) != "héllo" || Cut("héllo!", 5) != "héll…" || Cut("abc", 1) != "a" {
		t.Fatal(Cut("héllo!", 5))
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if retryAfter("", now) != 0 || retryAfter("x", now) != 0 || retryAfter("0", now) != 0 || retryAfter("7", now) != 7*time.Second {
		t.Fatal("seconds")
	}
	if d := retryAfter(now.Add(time.Minute).Format(http.TimeFormat), now); d != time.Minute {
		t.Fatal(d)
	}
	if retryAfter(now.Add(-time.Minute).Format(http.TimeFormat), now) != 0 {
		t.Fatal("past date")
	}
}
