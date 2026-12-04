package desktop

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"icaro/internal/apiclient"
)

func cost(v float64) *float64 { return &v }

func TestFetch(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.set(func(f *fakeAPI) {
		f.runs[apiclient.RunRunning] = []*apiclient.Run{{ID: "r1", Workflow: "fix-ci", Status: apiclient.RunRunning}}
		f.runs[apiclient.RunQueued] = []*apiclient.Run{{ID: "r2", Workflow: "triage", Status: apiclient.RunQueued}}
		f.runs[apiclient.RunWaiting] = []*apiclient.Run{{ID: "r3", Workflow: "ship", Status: apiclient.RunWaiting}}
		f.runs[apiclient.RunFailed] = []*apiclient.Run{{ID: "r0", Workflow: "deploy", Status: apiclient.RunFailed, Error: "exit 1"}}
		f.previews = []apiclient.Preview{{PreviewInstance: apiclient.PreviewInstance{ID: "p1", WorktreePath: "/w/feat-x", Status: apiclient.PreviewRunning, URL: "http://feat-x.localhost"}}}
		f.workflows = []*apiclient.Workflow{
			{Name: "fix-ci", Status: apiclient.WorkflowActive},
			{Name: "triage", Status: apiclient.WorkflowActive, TriggerFields: apiclient.TriggerFields{Required: []string{"issue"}}},
			{Name: "old", Status: apiclient.WorkflowDisabled},
		}
	})
	st := Fetch(context.Background(), remoteDaemon(srv))
	if !st.Reachable || st.Err != "" || !st.Remote {
		t.Fatalf("%+v", st)
	}
	if len(st.Running) != 1 || st.Running[0].Workflow != "fix-ci" || len(st.Queued) != 1 || len(st.Waiting) != 1 || st.Failed[0].Error != "exit 1" {
		t.Fatalf("runs: %+v", st)
	}
	if len(st.Previews) != 1 || st.Previews[0].Name != "feat-x" || st.Previews[0].URL == "" {
		t.Fatalf("previews: %+v", st.Previews)
	}
	if len(st.Workflows) != 2 || st.Workflows[0].NeedsInput || !st.Workflows[1].NeedsInput {
		t.Fatalf("only active workflows, flagged when they need input: %+v", st.Workflows)
	}
	for _, q := range []string{"GET /api/v1/runs", "GET /api/v1/previews", "GET /api/v1/workflows"} {
		if !strings.Contains(strings.Join(f.called(), ","), q) {
			t.Errorf("%s not queried", q)
		}
	}

	// One failed query keeps the rest and says so.
	f.set(func(f *fakeAPI) { f.fail["GET /api/v1/previews"] = http.StatusInternalServerError })
	st = Fetch(context.Background(), remoteDaemon(srv))
	if !st.Reachable || !strings.Contains(st.Err, "injected") || len(st.Running) != 1 {
		t.Fatalf("%+v", st)
	}

	f.set(func(f *fakeAPI) { f.down = true })
	st = Fetch(context.Background(), remoteDaemon(srv))
	if st.Reachable || st.Err == "" || len(st.Running) != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestUsageSummary(t *testing.T) {
	now := time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)
	rep := &apiclient.UsageReport{Timezone: "America/Sao_Paulo", LimitUSD: 5, Records: []apiclient.UsageRecord{
		// 22:30 the previous day in São Paulo is "today" there.
		{Day: "2026-10-24", InputTokens: 1000, OutputTokens: 500, CacheReadTokens: 100, CacheWriteTokens: 50, CostUSD: cost(1.25)},
		{Day: "2026-10-24", InputTokens: 10, Model: "unpriced"},
		{Day: "2026-10-23", InputTokens: 99999, CostUSD: cost(9)},
		{Error: "source unavailable: /h/x"},
	}, Alerts: []apiclient.UsageAlert{{Day: "2026-10-23"}}}
	u := summarize(rep, now)
	if u.Day != "2026-10-24" || u.Tokens != 1660 || u.CostUSD != 1.25 || !u.Unpriced || u.Over || u.Err != "" || u.LimitUSD != 5 {
		t.Fatalf("%+v", u)
	}
	rep.Alerts = append(rep.Alerts, apiclient.UsageAlert{Day: "2026-10-24"})
	if u := summarize(rep, now); !u.Over {
		t.Fatal("today's alert")
	}
	// Nothing today and a broken source: the error is the news.
	rep = &apiclient.UsageReport{Timezone: "bogus/zone", Records: []apiclient.UsageRecord{{Error: "unreadable"}}}
	if u := summarize(rep, now); u.Err != "unreadable" || u.Day != now.In(time.Local).Format(time.DateOnly) {
		t.Fatalf("%+v", u)
	}

	f, srv := newFakeAPI(t)
	f.set(func(f *fakeAPI) {
		f.usage = apiclient.UsageReport{Timezone: "UTC", Records: []apiclient.UsageRecord{{Day: "2026-10-25", OutputTokens: 7, CostUSD: cost(0.01)}}}
	})
	if u := FetchUsage(context.Background(), remoteDaemon(srv), now); u.Tokens != 7 || u.Err != "" {
		t.Fatalf("%+v", u)
	}
	f.set(func(f *fakeAPI) { f.fail["GET /api/v1/usage"] = http.StatusBadRequest })
	if u := FetchUsage(context.Background(), remoteDaemon(srv), now); !strings.Contains(u.Err, "injected") {
		t.Fatalf("%+v", u)
	}
}
