package memory

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"

	"icaro/internal/mcp"
)

func ids(ms []*Memory) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.ID
	}
	sort.Strings(out)
	return out
}

func sorted(s ...string) []string {
	sort.Strings(s)
	return s
}

// Regression: `supersedes` only recorded an edge, so a replaced memory
// ranked like any other and its provenance never said it was replaced. A
// superseded memory is now hidden from queries unless asked for, and its
// provenance names the memories that replace it.
func TestSupersededMemoriesAreHidden(t *testing.T) {
	engines(t, func(t *testing.T, e *Engine) {
		ctx := context.Background()
		now := time.Now().UTC()
		e.SetClock(func() time.Time { return now })
		write := func(req WriteRequest) *Memory {
			t.Helper()
			m, err := e.Write(ctx, scopeA, req)
			if err != nil {
				t.Fatal(err)
			}
			return m
		}
		v1 := write(WriteRequest{Kind: KindDecision, Title: "Use SQLite for the store", Body: "rollback journal"})
		v2 := write(WriteRequest{Kind: KindDecision, Title: "Use SQLite for the store with WAL", Body: "write-ahead log", Supersedes: v1.ID})
		other := write(WriteRequest{Kind: KindFinding, Title: "SQLite busy timeout"})

		// Hidden by default, on the ranked path and the listing path.
		for name, q := range map[string]Query{"ranked": {Text: "sqlite"}, "listed": {}, "filtered": {Text: "sqlite store", Kinds: []string{KindDecision}}} {
			got, err := e.Query(ctx, scopeA, q)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range got {
				if m.ID == v1.ID {
					t.Fatalf("%s: the superseded memory is returned: %v", name, titles(got))
				}
				if len(m.SupersededBy) != 0 {
					t.Fatalf("%s: a current memory is marked superseded: %+v", name, m)
				}
			}
		}
		// Visible with the flag, and marked.
		for name, q := range map[string]Query{"ranked": {Text: "sqlite", IncludeSuperseded: true}, "listed": {IncludeSuperseded: true}} {
			got, err := e.Query(ctx, scopeA, q)
			if err != nil {
				t.Fatal(err)
			}
			if want := sorted(v1.ID, v2.ID, other.ID); !reflect.DeepEqual(ids(got), want) {
				t.Fatalf("%s with include_superseded: %v, want %v", name, ids(got), want)
			}
			for _, m := range got {
				want := []string(nil)
				if m.ID == v1.ID {
					want = []string{v2.ID}
				}
				if !reflect.DeepEqual(m.SupersededBy, want) {
					t.Fatalf("%s: %s superseded_by = %v, want %v", name, m.Title, m.SupersededBy, want)
				}
			}
		}

		// Provenance shows the successor; the successor shows its edge.
		p, err := e.Provenance(ctx, scopeA, v1.ID)
		if err != nil || !reflect.DeepEqual(p.SupersededBy, []string{v2.ID}) {
			t.Fatalf("provenance of the old memory: %+v %v", p, err)
		}
		p, err = e.Provenance(ctx, scopeA, v2.ID)
		if err != nil || len(p.SupersededBy) != 0 || !reflect.DeepEqual(p.Edges, []Edge{{To: v1.ID, Kind: "supersedes"}}) {
			t.Fatalf("provenance of the successor: %+v %v", p, err)
		}

		// A chain hides every earlier version and names the direct successor.
		v3 := write(WriteRequest{Kind: KindDecision, Title: "Use SQLite for the store with WAL and one writer", Supersedes: v2.ID})
		if got, _ := e.Query(ctx, scopeA, Query{Text: "sqlite store", Kinds: []string{KindDecision}}); !reflect.DeepEqual(ids(got), []string{v3.ID}) {
			t.Fatalf("chain: %v", titles(got))
		}
		if p, _ := e.Provenance(ctx, scopeA, v2.ID); !reflect.DeepEqual(p.SupersededBy, []string{v3.ID}) {
			t.Fatalf("chain provenance: %+v", p.SupersededBy)
		}
		// Two successors of one memory are both named, oldest first.
		v3b := write(WriteRequest{Kind: KindDecision, Title: "Alternative: Postgres for the store", Supersedes: v2.ID})
		if p, _ := e.Provenance(ctx, scopeA, v2.ID); !reflect.DeepEqual(p.SupersededBy, []string{v3.ID, v3b.ID}) {
			t.Fatalf("two successors: %v, want %v", p.SupersededBy, []string{v3.ID, v3b.ID})
		}

		// A successor that expires stops hiding what it replaced, even
		// before the purge removes it.
		tmp := write(WriteRequest{Kind: KindFinding, Title: "SQLite busy timeout is 10s for now", TTL: time.Hour, Supersedes: other.ID})
		if got, _ := e.Query(ctx, scopeA, Query{Kinds: []string{KindFinding}}); !reflect.DeepEqual(ids(got), []string{tmp.ID}) {
			t.Fatalf("live successor: %v", titles(got))
		}
		e.SetClock(func() time.Time { return now.Add(2 * time.Hour) })
		if got, _ := e.Query(ctx, scopeA, Query{Kinds: []string{KindFinding}}); !reflect.DeepEqual(ids(got), []string{other.ID}) {
			t.Fatalf("expired successor still hides: %v", titles(got))
		}
		if p, _ := e.Provenance(ctx, scopeA, other.ID); len(p.SupersededBy) != 0 {
			t.Fatalf("an expired successor is listed: %v", p.SupersededBy)
		}
		e.SetClock(func() time.Time { return now })

		// Removing the successor brings the earlier memory back.
		if err := e.Remove(ctx, scopeA, v3.ID, v3b.ID); err != nil {
			t.Fatal(err)
		}
		if got, _ := e.Query(ctx, scopeA, Query{Text: "sqlite store", Kinds: []string{KindDecision}}); !reflect.DeepEqual(ids(got), []string{v2.ID}) {
			t.Fatalf("after removing the successors: %v", titles(got))
		}

		// A superseded handoff is not offered for acceptance.
		h1 := write(WriteRequest{Kind: KindHandoff, Title: "Continue the ingest work"})
		h2 := write(WriteRequest{Kind: KindHandoff, Title: "Continue the ingest work, symbols done", Supersedes: h1.ID})
		if got, _ := e.PendingHandoffs(ctx, scopeA, ""); !reflect.DeepEqual(ids(got), []string{h2.ID}) {
			t.Fatalf("pending handoffs: %v", titles(got))
		}

		// Listings by origin are for managing what an origin wrote, so
		// they keep superseded memories (a person can still remove one).
		if _, err := e.Put(ctx, scopeA, "distill:c1", []ImportItem{{Key: "intent", Kind: KindFinding, Title: "Intent: post bugs"}}); err != nil {
			t.Fatal(err)
		}
		distilled := StableID(scopeA.ProjectID, "distill:c1", "intent")
		write(WriteRequest{Kind: KindFinding, Title: "Intent: post bugs to the tracker", Supersedes: distilled})
		if got, _ := e.ByOrigin(ctx, scopeA, "distill:c1", 10); !reflect.DeepEqual(ids(got), []string{distilled}) {
			t.Fatalf("by origin: %v", titles(got))
		}
	})
}

// memory_query takes include_superseded; memory_provenance returns
// superseded_by.
func TestMCPSupersession(t *testing.T) {
	e, _ := sqliteEngine(t)
	a := mcp.InProcess(e.NewMCPServer(""), mcp.Caller{ProjectID: "pa", SessionID: "s1", Scope: "write"})
	var old, cur Memory
	call(t, a, ToolWrite, map[string]any{"kind": "decision", "title": "Retry webhooks 3 times"}, &old)
	call(t, a, ToolWrite, map[string]any{"kind": "decision", "title": "Retry webhooks 5 times", "supersedes": old.ID}, &cur)
	var q QueryResponse
	call(t, a, ToolQuery, map[string]any{"text": "retry webhooks"}, &q)
	if q.Count != 1 || q.Results[0].ID != cur.ID {
		t.Fatalf("default query: %+v", q.Results)
	}
	call(t, a, ToolQuery, map[string]any{"text": "retry webhooks", "include_superseded": true}, &q)
	if q.Count != 2 {
		t.Fatalf("include_superseded: %+v", q.Results)
	}
	var p Provenance
	call(t, a, ToolProvenance, map[string]any{"id": old.ID}, &p)
	if !reflect.DeepEqual(p.SupersededBy, []string{cur.ID}) {
		t.Fatalf("provenance: %+v", p)
	}
}
