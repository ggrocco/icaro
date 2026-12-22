package integration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"testing"

	"icaro/internal/config"
	"icaro/internal/workflow"
)

// The label lists of issue events (ADR 0062): GitHub's names, and
// GitLab's before/after lists turned into what was added and removed.
func TestIssueEventLabelLists(t *testing.T) {
	cases := []struct {
		integ, fixture, event string
		headers               func(secret string, body []byte) map[string]string
		want                  map[string]any
	}{
		{"github", "github_issues_labeled.json", "issues.labeled",
			func(s string, b []byte) map[string]string { return ghHeaders("issues", "l1", s, b) },
			map[string]any{"labels": []any{"enhancement", "icaro:triage"}}},
		{"github", "github_issues_opened.json", "issues.opened",
			func(s string, b []byte) map[string]string { return ghHeaders("issues", "l2", s, b) },
			map[string]any{"labels": []any{}}},
		{"gitlab", "gitlab_issue_updated.json", "issue.updated",
			func(s string, _ []byte) map[string]string {
				return map[string]string{"X-Gitlab-Token": s, "X-Gitlab-Event-UUID": "l3"}
			},
			map[string]any{
				"labels":          []any{"enhancement", "icaro:ready"},
				"previous_labels": []any{"enhancement", "icaro:plan-review"},
				"labels_added":    []any{"icaro:ready"},
				"labels_removed":  []any{"icaro:plan-review"},
			}},
		// An update that changes no label adds and removes none.
		{"gitlab", "gitlab_issue_opened.json", "issue.opened",
			func(s string, _ []byte) map[string]string {
				return map[string]string{"X-Gitlab-Token": s, "X-Gitlab-Event-UUID": "l4"}
			},
			map[string]any{"labels": []any{}, "previous_labels": []any{}, "labels_added": []any{}, "labels_removed": []any{}}},
	}
	for _, c := range cases {
		t.Run(c.integ+"/"+c.event, func(t *testing.T) {
			spec := &workflow.Spec{Version: 1, Name: "w", Triggers: []workflow.TriggerSpec{{Integration: c.integ, Event: c.event}}}
			f := newHookFixture(t, fakeSpecs{spec}, config.WebhooksConfig{})
			f.secret(c.integ+".webhook_secret", "fixture-secret-123")
			body := fixture(t, c.fixture)
			if code, _, raw := f.post("/hooks/"+c.integ, body, c.headers("fixture-secret-123", body)); code != http.StatusAccepted {
				t.Fatalf("%d %s", code, raw)
			}
			got := f.engine.last().Trigger
			for k, v := range c.want {
				if !reflect.DeepEqual(got[k], v) {
					t.Errorf("trigger.%s = %#v, want %#v", k, got[k], v)
				}
			}
		})
	}
}

// A label trigger's filter sees the label that was added, so a workflow
// starts only for its own label.
func TestLabelTriggerFilter(t *testing.T) {
	spec := &workflow.Spec{Version: 1, Name: "plan", Triggers: []workflow.TriggerSpec{{Integration: "github", Event: "issues.labeled",
		Filter: "trigger.label == 'icaro:ready' && trigger.sender_type != 'Bot'"}}}
	f := newHookFixture(t, fakeSpecs{spec}, config.WebhooksConfig{})
	f.secret("github.webhook_secret", "fixture-secret-123")
	body := fixture(t, "github_issues_labeled.json") // labels icaro:triage
	if code, _, raw := f.post("/hooks/github", body, ghHeaders("issues", "f1", "fixture-secret-123", body)); code != http.StatusAccepted || f.engine.count() != 0 {
		t.Fatalf("another label starts nothing: %d %s", code, raw)
	}
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	m["label"] = map[string]any{"name": "icaro:ready"}
	body, _ = json.Marshal(m)
	if code, _, raw := f.post("/hooks/github", body, ghHeaders("issues", "f2", "fixture-secret-123", body)); code != http.StatusAccepted || f.engine.count() != 1 {
		t.Fatalf("its label starts it: %d %s", code, raw)
	}
	m["sender"] = map[string]any{"login": "icaro[bot]", "type": "Bot"}
	body, _ = json.Marshal(m)
	if code, _, raw := f.post("/hooks/github", body, ghHeaders("issues", "f3", "fixture-secret-123", body)); code != http.StatusAccepted || f.engine.count() != 1 {
		t.Fatalf("the App's own label change starts nothing: %d %s", code, raw)
	}
}

// Each factory action sends the request its manifest declares, and
// reads its outputs from GitHub's and GitLab's documented answers.
func TestFactoryActions(t *testing.T) {
	f := newExecFixtureWith(t, nil)
	f.exec.Resolver = fakeResolver{"api.github.com": "140.82.112.6", "gitlab.com": "172.65.251.78"}
	ctx := context.Background()
	if err := f.secrets.Set(ctx, "github.token", "ghp_factorytoken0123456789", []string{"api.github.com"}); err != nil {
		t.Fatal(err)
	}
	if err := f.secrets.Set(ctx, "gitlab.token", "glpat-factorytoken0123", []string{"gitlab.com"}); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		status int
		body   string
	}
	cases := []struct {
		ref      string
		input    map[string]any
		answer   answer
		wantReq  string
		wantBody map[string]any
		want     map[string]any
	}{
		{"github.add-issue-labels", map[string]any{"repo": "acme/app", "number": 7, "labels": []any{"icaro:in-progress"}},
			answer{200, `[{"name":"enhancement"},{"name":"icaro:in-progress"}]`},
			"POST /repos/acme/app/issues/7/labels", map[string]any{"labels": []any{"icaro:in-progress"}},
			map[string]any{"labels": []any{"enhancement", "icaro:in-progress"}}},
		{"github.remove-issue-label", map[string]any{"repo": "acme/app", "number": 7, "name": "icaro:ready"},
			answer{404, `{"message":"Label does not exist"}`},
			"DELETE /repos/acme/app/issues/7/labels/icaro:ready", nil, map[string]any{"status": float64(404)}},
		{"github.create-label", map[string]any{"repo": "acme/app", "name": "icaro:ready", "color": "0e8a16"},
			answer{422, `{"message":"Validation Failed","errors":[{"code":"already_exists"}]}`},
			"POST /repos/acme/app/labels", map[string]any{"name": "icaro:ready", "color": "0e8a16", "description": ""},
			map[string]any{"status": float64(422)}},
		{"github.create-pull-request", map[string]any{"repo": "acme/app", "title": "Add dark mode", "head": "icaro/issue-7", "base": "main", "body": "Closes #7"},
			answer{201, `{"number":12,"html_url":"https://github.com/acme/app/pull/12"}`},
			"POST /repos/acme/app/pulls", map[string]any{"title": "Add dark mode", "head": "icaro/issue-7", "base": "main", "body": "Closes #7", "draft": false},
			map[string]any{"number": float64(12), "url": "https://github.com/acme/app/pull/12"}},
		{"github.get-issue", map[string]any{"repo": "acme/app", "number": 7},
			answer{200, `{"title":"Add dark mode","body":null,"user":{"login":"ana"},"labels":[{"name":"icaro:ready"}],"state":"open","html_url":"https://github.com/acme/app/issues/7"}`},
			"GET /repos/acme/app/issues/7", nil,
			map[string]any{"title": "Add dark mode", "body": nil, "author": "ana", "labels": []any{"icaro:ready"}, "state": "open"}},
		{"github.list-issue-comments", map[string]any{"repo": "acme/app", "number": 7},
			answer{200, `[{"body":"plan","user":{"login":"icaro[bot]"},"author_association":"NONE"},{"body":"lgtm","user":{"login":"lead"},"author_association":"MEMBER"}]`},
			"GET /repos/acme/app/issues/7/comments", nil,
			map[string]any{"count": float64(2), "bodies": []any{"plan", "lgtm"}, "authors": []any{"icaro[bot]", "lead"}, "associations": []any{"NONE", "MEMBER"}}},
		{"github.list-pull-request-review-comments", map[string]any{"repo": "acme/app", "number": 12},
			answer{200, `[{"body":"rename this","path":"a.go","line":3,"user":{"login":"rev"}}]`},
			"GET /repos/acme/app/pulls/12/comments", nil,
			map[string]any{"count": float64(1), "bodies": []any{"rename this"}, "paths": []any{"a.go"}, "lines": []any{float64(3)}, "authors": []any{"rev"}}},
		{"gitlab.update-issue-labels", map[string]any{"project_id": 15, "issue_iid": 23, "add": []any{"icaro:in-progress"}, "remove": []any{"icaro:ready", "icaro:blocked"}},
			answer{200, `{"labels":["enhancement","icaro:in-progress"]}`},
			"PUT /api/v4/projects/15/issues/23", map[string]any{"add_labels": "icaro:in-progress", "remove_labels": "icaro:ready,icaro:blocked"},
			map[string]any{"labels": []any{"enhancement", "icaro:in-progress"}}},
		{"gitlab.create-issue-note", map[string]any{"project_id": 15, "issue_iid": 23, "body": "Plan"},
			answer{201, `{"id":1300}`}, "POST /api/v4/projects/15/issues/23/notes", map[string]any{"body": "Plan"}, map[string]any{"id": float64(1300)}},
		{"gitlab.create-label", map[string]any{"project_id": 15, "name": "icaro:ready"},
			answer{409, `{"message":"Label already exists"}`}, "POST /api/v4/projects/15/labels",
			map[string]any{"name": "icaro:ready", "color": "#ededed", "description": ""}, map[string]any{"status": float64(409)}},
		{"gitlab.create-merge-request", map[string]any{"project_id": 15, "source_branch": "icaro/issue-23", "target_branch": "main", "title": "Add dark mode"},
			answer{201, `{"iid":5,"web_url":"https://gitlab.com/acme/app/-/merge_requests/5"}`}, "POST /api/v4/projects/15/merge_requests",
			map[string]any{"source_branch": "icaro/issue-23", "target_branch": "main", "title": "Add dark mode", "description": ""},
			map[string]any{"iid": float64(5), "url": "https://gitlab.com/acme/app/-/merge_requests/5"}},
		{"gitlab.get-issue", map[string]any{"project_id": 15, "issue_iid": 23},
			answer{200, `{"title":"Add dark mode","description":null,"author":{"username":"ana"},"labels":["icaro:ready"],"state":"opened","web_url":"https://gitlab.com/acme/app/-/issues/23"}`},
			"GET /api/v4/projects/15/issues/23", nil,
			map[string]any{"title": "Add dark mode", "description": nil, "author": "ana", "labels": []any{"icaro:ready"}, "state": "opened", "url": "https://gitlab.com/acme/app/-/issues/23"}},
		{"gitlab.get-project-member", map[string]any{"project_id": 15, "user_id": 4},
			answer{200, `{"id":4,"username":"maintainer","access_level":40}`}, "GET /api/v4/projects/15/members/all/4", nil,
			map[string]any{"access_level": float64(40), "username": "maintainer"}},
		{"gitlab.get-project-member", map[string]any{"project_id": 15, "user_id": 99},
			answer{404, `{"message":"404 Not found"}`}, "GET /api/v4/projects/15/members/all/99", nil,
			map[string]any{"access_level": float64(0), "username": nil}},
	}
	for _, c := range cases {
		t.Run(c.ref, func(t *testing.T) {
			var gotReq string
			var gotBody map[string]any
			f.respond = func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				gotBody = nil
				_ = json.Unmarshal(b, &gotBody)
				gotReq = r.Method + " " + r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.answer.status)
				_, _ = w.Write([]byte(c.answer.body))
			}
			out, err := f.exec.Execute(ctx, c.ref, c.input)
			if err != nil {
				t.Fatal(err)
			}
			<-f.last
			if gotReq != c.wantReq {
				t.Fatalf("request %q, want %q", gotReq, c.wantReq)
			}
			if c.wantBody != nil && !reflect.DeepEqual(gotBody, c.wantBody) {
				t.Fatalf("body %#v, want %#v", gotBody, c.wantBody)
			}
			for k, v := range c.want {
				if !reflect.DeepEqual(out[k], v) {
					t.Errorf("output %s = %#v, want %#v", k, out[k], v)
				}
			}
		})
	}
}
