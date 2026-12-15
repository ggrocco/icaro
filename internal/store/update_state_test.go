package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestUpdateState(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		defer func() { Now = time.Now }()
		Now = func() time.Time { return t0 }

		r, err := s.GetUpdateState(ctx)
		if err != nil || r.State != "{}" || r.Handoff != "" || r.Pending != "" {
			t.Fatalf("empty: %+v %v", r, err)
		}
		if err := s.PutUpdateState(ctx, `{"latest":"v1.0.0"}`); err != nil {
			t.Fatal(err)
		}
		if err := s.MoveUpdateHandoff(ctx, "", "staged", `{"version":"v1.0.0"}`); err != nil {
			t.Fatal(err)
		}
		// A writer that expected another step loses.
		if err := s.MoveUpdateHandoff(ctx, "", "staged", `{}`); !errors.Is(err, ErrHandoffMoved) {
			t.Fatalf("stale move: %v", err)
		}
		Now = func() time.Time { return t0.Add(time.Hour) }
		// Writing the check state keeps the handoff.
		if err := s.PutUpdateState(ctx, `{"latest":"v1.1.0"}`); err != nil {
			t.Fatal(err)
		}
		r, err = s.GetUpdateState(ctx)
		if err != nil || r.State != `{"latest":"v1.1.0"}` || r.Handoff != "staged" || r.Pending != `{"version":"v1.0.0"}` ||
			!r.UpdatedAt.Equal(t0.Add(time.Hour)) {
			t.Fatalf("get: %+v %v", r, err)
		}
		if err := s.MoveUpdateHandoff(ctx, "staged", "", ""); err != nil {
			t.Fatal(err)
		}
		if r, _ = s.GetUpdateState(ctx); r.Handoff != "" || r.Pending != "" {
			t.Fatalf("cleared: %+v", r)
		}
	})
}

func TestUpdateHandoffOnFreshStore(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		// The first move creates the row.
		if err := s.MoveUpdateHandoff(context.Background(), "", "staged", "{}"); err != nil {
			t.Fatal(err)
		}
		r, err := s.GetUpdateState(context.Background())
		if err != nil || r.State != "{}" || r.Handoff != "staged" {
			t.Fatalf("%+v %v", r, err)
		}
	})
}

func TestUpdateBusy(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now()
		if b, err := s.UpdateBusy(ctx, now); err != nil || b != (UpdateBusy{}) {
			t.Fatalf("idle: %+v %v", b, err)
		}
		c := &Chat{Profile: "claude", Agent: "claude", ProjectID: "p1"}
		if err := s.CreateChat(ctx, c); err != nil {
			t.Fatal(err)
		}
		for _, st := range []string{TurnQueued, TurnRunning, TurnDone} {
			if err := s.AddChatMessage(ctx, &ChatMessage{ChatID: c.ID, Role: RoleAssistant, Status: st}); err != nil {
				t.Fatal(err)
			}
		}
		b := &BotRow{Name: "billing", Profile: "claude"}
		if err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
		main, err := s.MainBotThread(ctx, b.ID)
		if err != nil {
			t.Fatal(err)
		}
		post(t, s, main, "queued only", "person", "")
		if c, err := s.ClaimBotTurn(ctx, b.ID, BotClaimLimits{}); err != nil || c == nil {
			t.Fatalf("claim: %+v %v", c, err)
		}
		post(t, s, main, "still queued", "person", "")

		w, _ := s.ApplyWorkflow(ctx, "wf", "x", "{}", "a")
		r := &Run{WorkflowID: w.ID, WorkflowName: w.Name, WorkflowVersion: 1, TriggerKind: "manual"}
		if err := s.CreateRun(ctx, r, []StepInit{
			{StepID: "agent", Idx: 0, Kind: "agent"}, {StepID: "young", Idx: 1, Kind: "image"},
			{StepID: "old", Idx: 2, Kind: "image"}, {StepID: "done", Idx: 3, Kind: "image"},
		}); err != nil {
			t.Fatal(err)
		}
		old, young := now.Add(-time.Minute), now.Add(time.Second)
		for id, set := range map[string]func(*StepRun){
			"agent": func(st *StepRun) { st.Status, st.StartedAt = StepRunning, &old },
			"young": func(st *StepRun) { st.Status, st.StartedAt = StepRunning, &young },
			"old":   func(st *StepRun) { st.Status, st.StartedAt = StepRunning, &old },
			"done":  func(st *StepRun) { st.Status, st.StartedAt = StepSucceeded, &young },
		} {
			row, err := s.GetStepRun(ctx, r.ID, id)
			if err != nil {
				t.Fatal(err)
			}
			set(row)
			if err := s.UpdateStepRun(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.UpdateBusy(ctx, now)
		if want := (UpdateBusy{ChatTurns: 2, BotTurns: 1, AgentSteps: 1, YoungSteps: 1}); err != nil || got != want {
			t.Fatalf("busy: %+v %v, want %+v", got, err, want)
		}
	})
}

func TestVacuumInto(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		p := t.TempDir() + "/snap.db"
		err := s.VacuumInto(ctx, p)
		if s.Dialect() != SQLite {
			if !errors.Is(err, ErrNoSnapshot) {
				t.Fatalf("postgres: %v", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		snap, err := Open(ctx, SQLite, p)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = snap.Close() }()
		if _, err := snap.GetUpdateState(ctx); err != nil {
			t.Fatalf("the snapshot is a database: %v", err)
		}
		if err := s.VacuumInto(ctx, p); err == nil {
			t.Fatal("VACUUM INTO an existing file must fail")
		}
	})
}
