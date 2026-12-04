package previewsvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"icaro/internal/preview"
	"icaro/internal/service"
	"icaro/internal/store"
)

var errBoom = errors.New("boom")

// fakeManager fails every call with err; Add returns a preview even then
// when started is set (a preview that failed to start).
type fakeManager struct {
	err     error
	started bool
	allowed []string
}

func (f *fakeManager) List(context.Context) ([]*Instance, error) {
	return []*Instance{{ID: "p1"}}, f.err
}
func (f *fakeManager) Get(context.Context, string) (*Instance, error) {
	return &Instance{ID: "p1"}, f.err
}
func (f *fakeManager) Logs(_ context.Context, _ string, _ int, w io.Writer) error {
	_, _ = io.WriteString(w, "log line")
	return f.err
}
func (f *fakeManager) Add(_ context.Context, req preview.AddRequest) (*Instance, error) {
	if f.err != nil && !f.started {
		return nil, f.err
	}
	return &Instance{ID: "p1", WorktreePath: req.Path}, f.err
}
func (f *fakeManager) Down(context.Context, string) (*Instance, error) {
	return &Instance{ID: "p1"}, f.err
}
func (f *fakeManager) Remove(context.Context, string) error { return f.err }
func (f *fakeManager) Lint(context.Context, string) (*LintResult, error) {
	return &LintResult{}, f.err
}
func (f *fakeManager) Allow(_ context.Context, _ string, ids []string, actor string) error {
	f.allowed = append(ids, actor)
	return f.err
}
func (f *fakeManager) CurlHint(p *Instance) string { return "curl " + p.ID }

func TestPreviews(t *testing.T) {
	ctx := context.Background()
	f := &fakeManager{}
	s := New(f)
	if l, err := s.List(ctx); err != nil || len(l) != 1 || l[0].Curl != "curl p1" {
		t.Fatalf("list: %+v %v", l, err)
	}
	if p, err := s.Get(ctx, "p1"); err != nil || p.Curl != "curl p1" {
		t.Fatalf("get: %+v %v", p, err)
	}
	var b strings.Builder
	if err := s.Logs(ctx, "p1", 10, &b); err != nil || b.String() != "log line" {
		t.Fatalf("logs: %q %v", b.String(), err)
	}
	if p, err := s.Up(ctx, "/w", false); err != nil || p.WorktreePath != "/w" {
		t.Fatalf("up: %+v %v", p, err)
	}
	if p, err := s.Down(ctx, "/w"); err != nil || p.ID != "p1" {
		t.Fatalf("down: %+v %v", p, err)
	}
	if err := s.Remove(ctx, "/w"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Allow(ctx, "/w", []string{"f1"}, true, "me"); err != nil || strings.Join(f.allowed, ",") != "f1,me" {
		t.Fatalf("allow: %v %v", f.allowed, err)
	}
	// A preview that failed to start is still a result.
	if p, err := New(&fakeManager{err: errBoom, started: true}).Up(ctx, "/w", false); err != nil || p == nil {
		t.Fatalf("failed start: %+v %v", p, err)
	}
}

func TestPreviewRequestsNeedAPath(t *testing.T) {
	ctx := context.Background()
	s := New(&fakeManager{})
	var br *service.BadRequest
	_, e1 := s.Up(ctx, "", false)
	_, e2 := s.Down(ctx, "")
	e3 := s.Remove(ctx, "")
	_, e4 := s.Lint(ctx, "")
	_, e5 := s.Allow(ctx, "", []string{"f"}, true, "me")
	_, e6 := s.Allow(ctx, "/w", nil, true, "me")
	for i, err := range []error{e1, e2, e3, e4, e5, e6} {
		if !errors.As(err, &br) {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if _, err := s.Allow(ctx, "/w", []string{"f"}, false, "me"); !errors.As(err, &br) || !strings.Contains(br.Msg, "confirmation") {
		t.Fatalf("allow without confirm: %v", err)
	}
}

func TestPreviewErrors(t *testing.T) {
	ctx := context.Background()
	var br *service.BadRequest
	var up *service.Upstream
	for _, tc := range []struct {
		err   error
		check func(error) bool
	}{
		{store.ErrNotFound, func(err error) bool { return errors.Is(err, service.ErrNotFound) }},
		{fmt.Errorf("%w: no compose file", preview.ErrInvalid), func(err error) bool { return errors.As(err, &br) }},
		{&preview.ComposeError{}, func(err error) bool { return errors.As(err, &up) }},
		{errBoom, func(err error) bool { return err == errBoom }},
	} {
		s := New(&fakeManager{err: tc.err})
		var errs []error
		add := func(_ any, err error) { errs = append(errs, err) }
		add(s.List(ctx))
		add(s.Get(ctx, "p1"))
		add(s.Up(ctx, "/w", false))
		add(s.Down(ctx, "/w"))
		add(nil, s.Remove(ctx, "/w"))
		add(s.Lint(ctx, "/w"))
		add(s.Allow(ctx, "/w", []string{"f"}, true, "me"))
		for i, err := range errs {
			if !tc.check(err) {
				t.Errorf("%v (call %d): got %v", tc.err, i, err)
			}
		}
	}
}
