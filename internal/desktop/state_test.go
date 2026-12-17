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

	if len(st.BotFailed) != 0 || st.BotErr != "" {
		t.Fatalf("no bot failures: %+v", st)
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

func TestFetchBotFailures(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.set(func(f *fakeAPI) {
		f.botFailed = []apiclient.BotDelivery{
			{ID: "d2", Bot: "billing", ThreadID: "t1", Status: apiclient.DeliveryInterrupted, Message: &apiclient.BotMessage{Body: "  Why was it charged twice?\nInvoice 1042"}},
			{ID: "d1", Bot: "support", ThreadID: "t2", Status: apiclient.DeliveryFailed, Error: "start bot support: docker is not reachable"},
		}
	})
	st := Fetch(context.Background(), remoteDaemon(srv))
	if st.Err != "" || st.BotErr != "" || len(st.BotFailed) != 2 {
		t.Fatalf("%+v", st)
	}
	want := BotDelivery{ID: "d2", Bot: "billing", Thread: "t1", Status: apiclient.DeliveryInterrupted, Text: "Why was it charged twice?"}
	if st.BotFailed[0] != want || st.BotFailed[1].Error == "" || st.BotFailed[1].Text != "" {
		t.Fatalf("%+v", st.BotFailed)
	}
	var q string
	f.set(func(f *fakeAPI) { q = f.botQuery })
	if q != "limit=10&origin=person&status=failed%2Cinterrupted" {
		t.Fatalf("query %q", q)
	}

	// A daemon that runs no bots (503) or predates them (404) has none.
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusNotFound} {
		f.set(func(f *fakeAPI) { f.fail["GET /api/v1/bot-deliveries"] = code })
		st = Fetch(context.Background(), remoteDaemon(srv))
		if st.BotErr != "" || st.BotFailed != nil || st.Err != "" {
			t.Fatalf("%d: %+v", code, st)
		}
	}
	// Any other failure is the bots' own error, not the poll's.
	f.set(func(f *fakeAPI) { f.fail["GET /api/v1/bot-deliveries"] = http.StatusInternalServerError })
	st = Fetch(context.Background(), remoteDaemon(srv))
	if !strings.Contains(st.BotErr, "injected") || st.Err != "" || st.BotFailed != nil {
		t.Fatalf("%+v", st)
	}
}

func TestFetchHandoffs(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.set(func(f *fakeAPI) {
		f.waiting = []apiclient.BotDelivery{
			// One turn of scout's: its request names the second delivery.
			{ID: "d1", Bot: "scout", ThreadID: "t1", Status: apiclient.DeliveryWaiting, Error: "handoff"},
			{ID: "d2", Bot: "scout", ThreadID: "t2", Status: apiclient.DeliveryWaiting, Error: "handoff"},
			{ID: "d3", Bot: "buyer", ThreadID: "t3", Status: apiclient.DeliveryWaiting, Error: "handoff"},
			{ID: "d4", Bot: "gone", ThreadID: "t4", Status: apiclient.DeliveryWaiting, Error: "handoff"},
			{ID: "d5", Bot: "done", ThreadID: "t5", Status: apiclient.DeliveryWaiting, Error: "handoff"},
			{ID: "d6", Bot: "idle", ThreadID: "t6", Status: apiclient.DeliveryWaiting, Error: "handoff"},
		}
		f.takeovers = map[string]*apiclient.Takeover{
			"scout": {ID: "k1", Delivery: "d2", Message: "Solve the captcha", Status: apiclient.TakeoverRequested},
			"buyer": {ID: "k2", Delivery: "d9", Status: apiclient.TakeoverActive, Actor: "token:ana"},
			"done":  {ID: "k3", Status: apiclient.TakeoverEnded},
			"idle":  nil,
		}
	})
	st := Fetch(context.Background(), remoteDaemon(srv))
	if st.HandoffErr != "" || st.Err != "" {
		t.Fatalf("%+v", st)
	}
	want := []Handoff{
		{ID: "k1", Bot: "scout", Thread: "t2", Message: "Solve the captcha", Status: apiclient.TakeoverRequested},
		{ID: "k2", Bot: "buyer", Thread: "t3", Status: apiclient.TakeoverActive},
	}
	if len(st.Handoffs) != len(want) || st.Handoffs[0] != want[0] || st.Handoffs[1] != want[1] {
		t.Fatalf("handoffs %+v", st.Handoffs)
	}
	if n := strings.Count(strings.Join(f.called(), "\n"), "/api/v1/bots/scout/computer/takeover"); n != 1 {
		t.Errorf("scout's takeover asked %d times", n)
	}

	// A daemon that runs no bots has none; any other failure is the
	// handoffs' own error.
	f.set(func(f *fakeAPI) { f.fail["GET /api/v1/bot-deliveries"] = http.StatusServiceUnavailable })
	if st = Fetch(context.Background(), remoteDaemon(srv)); st.HandoffErr != "" || st.Handoffs != nil {
		t.Fatalf("no bots: %+v", st)
	}
	f.set(func(f *fakeAPI) {
		delete(f.fail, "GET /api/v1/bot-deliveries")
		f.fail["GET /api/v1/bots/scout/computer/takeover"] = http.StatusInternalServerError // the first status not skipped
	})
	if st = Fetch(context.Background(), remoteDaemon(srv)); !strings.Contains(st.HandoffErr, "injected") || st.Handoffs != nil || st.BotErr != "" {
		t.Fatalf("takeover failure: %+v", st)
	}
	f.set(func(f *fakeAPI) { f.fail["GET /api/v1/bot-deliveries"] = http.StatusInternalServerError })
	if st = Fetch(context.Background(), remoteDaemon(srv)); !strings.Contains(st.HandoffErr, "injected") || st.Handoffs != nil {
		t.Fatalf("listing failure: %+v", st)
	}
}
