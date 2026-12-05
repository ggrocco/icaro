package memorysvc

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"icaro/internal/memory"
	"icaro/internal/service"
	"icaro/internal/store"
)

func newService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return New(memory.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")), st
}

func TestMemoryRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	m, err := s.Write(ctx, WriteRequest{Project: "p1", Kind: memory.KindDecision, Title: "use sqlite", Body: "pure go", Origin: memory.OriginCLI})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Query(ctx, "p1", QueryParams{Text: "sqlite", Kinds: " decision, ,task", Since: "2000-01-01T00:00:00Z", Limit: 5})
	if err != nil || res.Count != 1 || res.Results[0].ID != m.ID || res.Scope.ProjectID != "p1" {
		t.Fatalf("query: %+v %v", res, err)
	}
	if p, err := s.Provenance(ctx, "p1", m.ID); err != nil || p == nil {
		t.Fatalf("provenance: %+v %v", p, err)
	}
	// A superseded memory is hidden unless the query asks for it.
	succ, err := s.Write(ctx, WriteRequest{Project: "p1", Kind: memory.KindDecision, Title: "use sqlite in WAL mode", Supersedes: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := s.Query(ctx, "p1", QueryParams{Text: "sqlite"}); err != nil || res.Count != 1 || res.Results[0].ID != succ.ID {
		t.Fatalf("superseded memory listed: %+v %v", res, err)
	}
	if res, err := s.Query(ctx, "p1", QueryParams{Text: "sqlite", IncludeSuperseded: "true"}); err != nil || res.Count != 2 {
		t.Fatalf("include_superseded: %+v %v", res, err)
	}
	// A write holding a secret is the caller's mistake.
	var br *service.BadRequest
	tok := "ghp_" + strings.Repeat("a", 36)
	if _, err := s.Write(ctx, WriteRequest{Project: "p1", Kind: memory.KindFinding, Title: "CI", Body: "uses " + tok}); !errors.As(err, &br) ||
		!strings.Contains(err.Error(), "a GitHub token") || strings.Contains(err.Error(), tok) {
		t.Fatalf("secret write: %v", err)
	}
	h, err := s.Write(ctx, WriteRequest{Project: "p1", Branch: "feat", Kind: memory.KindHandoff, Title: "pick up the tests"})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := s.Handoffs(ctx, "p1", "feat"); err != nil || res.Count != 1 {
		t.Fatalf("handoffs: %+v %v", res, err)
	}
	if _, err := s.Accept(ctx, h.ID, AcceptRequest{Project: "p1", Agent: "me"}); err != nil {
		t.Fatal(err)
	}
	// Accepting again is the caller's mistake.
	if _, err := s.Accept(ctx, h.ID, AcceptRequest{Project: "p1"}); !errors.As(err, &br) {
		t.Fatalf("second accept: %v", err)
	}
	if _, err := s.Provenance(ctx, "p1", "nope"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("unknown memory: %v", err)
	}
	if rep, err := s.Import(ctx, ImportRequest{Project: "p1", Format: "ai-memory", Data: `{"memories":[{"id":7,"content":"x"}]}`}); err != nil || rep.Imported != 1 {
		t.Fatalf("import: %+v %v", rep, err)
	}
	if _, err := s.Import(ctx, ImportRequest{Project: "p1", Format: "nope", Data: "{}"}); !errors.As(err, &br) {
		t.Fatalf("unknown format: %v", err)
	}
}

func TestMemoryRequestsNeedAProject(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	var br *service.BadRequest
	var errs []error
	add := func(_ any, err error) { errs = append(errs, err) }
	add(s.Write(ctx, WriteRequest{Kind: memory.KindDecision, Title: "t"}))
	add(s.Query(ctx, "", QueryParams{}))
	add(s.Query(ctx, "p1", QueryParams{Since: "yesterday"}))
	add(s.Query(ctx, "p1", QueryParams{IncludeSuperseded: "maybe"}))
	add(s.Handoffs(ctx, "bad id!", ""))
	add(s.Provenance(ctx, "", "m"))
	add(s.Accept(ctx, "m", AcceptRequest{}))
	add(s.Ingest(ctx, IngestRequest{}))
	add(s.Ingest(ctx, IngestRequest{Path: "/r", Project: "bad id!"}))
	add(s.Import(ctx, ImportRequest{}))
	for i, err := range errs {
		if !errors.As(err, &br) {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if !ValidProjectID("p_0123") || ValidProjectID("") || ValidProjectID("a b") {
		t.Fatal("ValidProjectID")
	}
}

func TestIngestNamesTheProjectFromThePath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	s, _ := newService(t)
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil { //nolint:gosec // test git
		t.Fatalf("%v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# app\n\nDocs.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := s.Ingest(ctx, IngestRequest{Path: dir})
	if err != nil || res.Project == "" || res.Report == nil {
		t.Fatalf("ingest: %+v %v", res, err)
	}
}

// A store failure is not the caller's: it passes through unmapped.
func TestStoreFailuresPassThrough(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	_ = st.Close()
	var br *service.BadRequest
	var errs []error
	add := func(_ any, err error) { errs = append(errs, err) }
	add(s.Write(ctx, WriteRequest{Project: "p1", Kind: memory.KindDecision, Title: "t"}))
	add(s.Query(ctx, "p1", QueryParams{}))
	add(s.Handoffs(ctx, "p1", ""))
	add(s.Ingest(ctx, IngestRequest{Path: t.TempDir(), Project: "p1"}))
	for i, err := range errs {
		if err == nil || errors.As(err, &br) || errors.Is(err, service.ErrNotFound) {
			t.Errorf("call %d: %v", i, err)
		}
	}
}
