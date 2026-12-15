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
