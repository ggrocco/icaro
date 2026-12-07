package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Regression: no query consulted memory_edges, so a memory another one
// supersedes was listed, searched and counted like any other.
func TestMemorySupersession(t *testing.T) {
	forEachDriverInSchema(t, "test_store_supersede", func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now().UTC()
		past := now.Add(-time.Hour)
		t0 := now.Add(-10 * time.Minute)
		mk := func(id, project string, at time.Time, exp *time.Time) *MemoryRow {
			return &MemoryRow{ID: id, ProjectID: project, Origin: "agent", Kind: "decision", Title: id, Source: "s", DocLen: 1, CreatedAt: at, ExpiresAt: exp}
		}
		sup := func(to string) []MemoryEdge { return []MemoryEdge{{ToRef: to, Kind: "supersedes"}} }
		term := []MemoryTerm{{"sqlite", 1}}
		err := s.PutMemories(ctx, []MemoryBundle{
			{Memory: mk("old", "pa", t0, nil), Terms: term},
			{Memory: mk("new", "pa", t0.Add(time.Minute), nil), Terms: term, Edges: sup("old")},
			{Memory: mk("alt", "pa", t0.Add(2*time.Minute), nil), Terms: term, Edges: sup("old")},
			// Other edge kinds do not hide their target.
			{Memory: mk("rel", "pa", t0, nil), Terms: term, Edges: []MemoryEdge{{ToRef: "kept", Kind: "related"}}},
			{Memory: mk("kept", "pa", t0, nil), Terms: term},
			// An expired successor no longer hides what it replaced.
			{Memory: mk("tmp", "pa", t0, &past), Terms: term, Edges: sup("back")},
			{Memory: mk("back", "pa", t0, nil), Terms: term},
			// An edge recorded in another project never hides this one's memory.
			{Memory: mk("foreign", "pb", t0, nil), Terms: term, Edges: sup("kept")},
		})
		if err != nil {
			t.Fatal(err)
		}
		all := []string{"alt", "back", "kept", "new", "old", "rel", "tmp"}
		f := MemoryFilter{ProjectID: "pa", Now: now}
		inc := f
		inc.IncludeSuperseded = true
		for _, tc := range []struct {
			name string
			f    MemoryFilter
			want string
		}{
			{"default", f, "alt,back,kept,new,rel"},
			{"include_superseded", inc, "alt,back,kept,new,old,rel"},
		} {
			list, err := s.ListMemories(ctx, tc.f)
			if err != nil {
				t.Fatal(err)
			}
			byID, err := s.FilterMemoryIDs(ctx, tc.f, all)
			if err != nil {
				t.Fatal(err)
			}
			hits, err := s.SearchMemoryTerms(ctx, tc.f, []string{"sqlite"})
			if err != nil {
				t.Fatal(err)
			}
			hitIDs := make([]*MemoryRow, len(hits))
			for i, h := range hits {
				hitIDs[i] = &MemoryRow{ID: h.MemoryID}
			}
			n, _, err := s.MemoryCorpusStats(ctx, tc.f)
			if err != nil {
				t.Fatal(err)
			}
			for what, got := range map[string]string{"ListMemories": memoryIDs(list), "FilterMemoryIDs": memoryIDs(byID), "SearchMemoryTerms": memoryIDs(hitIDs)} {
				if got != tc.want {
					t.Errorf("%s %s = %q, want %q", tc.name, what, got, tc.want)
				}
			}
			if want := len(strings.Split(tc.want, ",")); n != want {
				t.Errorf("%s MemoryCorpusStats = %d, want %d", tc.name, n, want)
			}
		}
		// A lookup by id returns superseded memories too.
		if got, err := s.GetMemoriesByIDs(ctx, "pa", []string{"old"}); err != nil || len(got) != 1 {
			t.Fatalf("GetMemoriesByIDs: %v %v", got, err)
		}

		succ, err := s.MemorySuccessors(ctx, "pa", []string{"old", "new", "kept", "back", "missing"}, now)
		if err != nil {
			t.Fatal(err)
		}
		if want := map[string][]string{"old": {"new", "alt"}}; !reflect.DeepEqual(succ, want) {
			t.Fatalf("MemorySuccessors = %v, want %v", succ, want)
		}
		// Before tmp expired, it was back's successor.
		if succ, _ := s.MemorySuccessors(ctx, "pa", []string{"back"}, past.Add(-time.Minute)); !reflect.DeepEqual(succ, map[string][]string{"back": {"tmp"}}) {
			t.Fatalf("successor before expiry: %v", succ)
		}
		if succ, err := s.MemorySuccessors(ctx, "pa", nil, now); err != nil || len(succ) != 0 {
			t.Fatalf("no ids: %v %v", succ, err)
		}
		if _, err := s.MemorySuccessors(ctx, "", []string{"old"}, now); !errors.Is(err, ErrMemoryScope) {
			t.Fatalf("unscoped: %v", err)
		}
		// Deleting the successors brings the old memory back.
		if err := s.DeleteMemories(ctx, "pa", []string{"new", "alt"}); err != nil {
			t.Fatal(err)
		}
		if list, _ := s.ListMemories(ctx, f); !strings.Contains(memoryIDs(list), "old") {
			t.Fatalf("after deleting the successors: %s", memoryIDs(list))
		}
	})
	closed := sqliteStore(t)
	_ = closed.Close()
	if _, err := closed.MemorySuccessors(context.Background(), "pa", []string{"old"}, time.Now()); err == nil {
		t.Fatal("a failed query must surface")
	}
}

// The supersession check is a seek on a covering index of memory_edges,
// not a scan, so it stays cheap per candidate row (ADR 0020 budget).
func TestSupersessionUsesCoveringIndex(t *testing.T) {
	s := sqliteStore(t)
	rows, err := s.query(context.Background(), `EXPLAIN QUERY PLAN SELECT m.id FROM memories m WHERE m.project_id = ? AND `+notSuperseded, "p", ts(Now()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	got := strings.Join(plan, "\n")
	if !strings.Contains(got, "COVERING INDEX memory_edges_to_kind") {
		t.Fatalf("supersession lookup is not a covering-index seek:\n%s", got)
	}
}
