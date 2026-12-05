package usage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"icaro/internal/store"
)

func TestAgentStepsProvider(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := st.ApplyWorkflow(ctx, "review", "x", "{}", "a")
	r := &store.Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: 1, TriggerKind: "manual"}
	if err := st.CreateRun(ctx, r, []store.StepInit{{StepID: "sub", Idx: 0, Kind: "agent"}, {StepID: "api", Idx: 1, Kind: "agent"}, {StepID: "zero", Idx: 2, Kind: "agent"}}); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 10, 15, 0, 0, 0, time.UTC)
	// Claude Code reports a cost on a subscription login too (the
	// regression): only the profile that injects a key shows it.
	for id, u := range map[string]store.StepUsage{"sub": {Input: 100, Output: 20, CostMicro: 3300}, "api": {Input: 50, Output: 5, CacheRead: 7, CostMicro: 12500}, "zero": {}} {
		row, _ := st.GetStepRun(ctx, r.ID, id)
		row.StartedAt, row.Profile, row.Usage = &day, "reviewer", u
		if id == "api" {
			row.Profile = "api-key"
		}
		if err := st.UpdateStepRun(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	inject := map[string]bool{"api-key": true}
	recs, err := (&AgentSteps{Store: st, Inject: inject}).Collect(ctx, day.Add(-time.Hour), time.UTC)
	if err != nil || len(recs) != 2 {
		t.Fatalf("%+v %v", recs, err)
	}
	by := map[string]Record{}
	for _, rec := range recs {
		by[rec.Source] = rec
	}
	sub := by["review run "+r.ID+" step sub"]
	api := by["review run "+r.ID+" step api"]
	if sub.InputTokens != 100 || sub.CostUSD != nil || sub.Day != "2026-11-10" || sub.Model != "profile reviewer" || sub.Provider != "agent-steps" {
		t.Fatalf("subscription step %+v", sub)
	}
	if api.CostUSD == nil || *api.CostUSD != 0.0125 || api.CacheReadTokens != 7 || api.Model != "profile api-key" {
		t.Fatalf("inject step %+v", api)
	}
	// The report includes them when it has a store.
	rep, err := BuildReport(ctx, ReportOptions{Store: st, Since: "2026-11-01", Timezone: "UTC", Now: day.Add(time.Hour), InjectProfiles: inject, LimitUSD: 0.01})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, rec := range rep.Records {
		if rec.Provider == "agent-steps" {
			n++
			if (rec.CostUSD != nil) != (rec.Model == "profile api-key") {
				t.Fatalf("report cost: %+v", rec)
			}
		}
	}
	if n != 2 {
		t.Fatalf("%+v", rep.Records)
	}
	// Only the inject step's 0.0125 counts towards the limit; the day is
	// partial because the subscription step has no price.
	if len(rep.Alerts) != 1 || rep.Alerts[0].SpentUSD != 0.0125 || !rep.Alerts[0].Partial {
		t.Fatalf("alerts: %+v", rep.Alerts)
	}
	_ = st.Close()
	if _, err := (&AgentSteps{Store: st}).Collect(ctx, day, time.UTC); err == nil {
		t.Fatal("closed store")
	}
}
