package updatesvc

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"icaro/internal/service"
	"icaro/internal/update"
)

// fakeMonitor answers from its fields.
type fakeMonitor struct {
	st     State
	err    error
	subErr error
	sub    chan State
	skip   string
}

func (f *fakeMonitor) State(context.Context) (State, error) { return f.st, f.err }
func (f *fakeMonitor) Check(context.Context) (State, error) { return f.st, f.err }
func (f *fakeMonitor) Skip(_ context.Context, v string) (State, error) {
	f.skip = v
	return f.st, f.err
}

func (f *fakeMonitor) Subscribe(context.Context) (<-chan State, error) { return f.sub, f.subErr }

var policy = Policy{Auto: "notify", Channel: "stable", Checks: true}

func TestStatusCarriesPolicyAndInstall(t *testing.T) {
	m := &fakeMonitor{st: State{Current: "v1.0.0", Latest: "v1.1.0", Available: true}}
	s := New(m, policy, Install{Mode: update.ModeSelf})
	for _, call := range []func(context.Context) (*Status, error){
		s.Status, s.Check, func(ctx context.Context) (*Status, error) { return s.Skip(ctx, "v1.1.0") },
	} {
		st, err := call(context.Background())
		if err != nil || !st.Available || st.Policy != policy || st.Install.Mode != update.ModeSelf {
			t.Fatalf("%+v %v", st, err)
		}
	}
	if m.skip != "v1.1.0" {
		t.Fatalf("skip passed %q", m.skip)
	}
}

func TestErrorMapping(t *testing.T) {
	ctx := context.Background()
	var (
		conflict *service.Conflict
		upstream *service.Upstream
		bad      *service.BadRequest
		unavail  *service.Unavailable
	)
	s := New(&fakeMonitor{err: update.ErrChecksOff}, policy, Install{})
	if _, err := s.Check(ctx); !errors.As(err, &conflict) {
		t.Fatalf("checks off: %v", err)
	}
	s = New(&fakeMonitor{err: errors.New("dial tcp: refused")}, policy, Install{})
	if _, err := s.Check(ctx); !errors.As(err, &upstream) || upstream.Msg != "check for updates: dial tcp: refused" {
		t.Fatalf("source error: %v", err)
	}
	if _, err := s.Skip(ctx, "x"); !errors.As(err, &bad) {
		t.Fatalf("bad version: %v", err)
	}
	s = New(&fakeMonitor{err: update.ErrStopped}, policy, Install{})
	for _, call := range []func(context.Context) (*Status, error){
		s.Status, s.Check, func(ctx context.Context) (*Status, error) { return s.Skip(ctx, "") },
	} {
		if _, err := call(ctx); !errors.As(err, &unavail) {
			t.Fatalf("stopped: %v", err)
		}
	}
	s = New(&fakeMonitor{err: context.Canceled}, policy, Install{})
	if _, err := s.Check(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := New(&fakeMonitor{err: errors.New("x")}, policy, Install{}).Skip(cctx, ""); err == nil || errors.As(err, &bad) {
		t.Fatalf("a cancelled skip is not a bad request: %v", err)
	}
}

func TestWatch(t *testing.T) {
	sub := make(chan State, 1)
	m := &fakeMonitor{st: State{Current: "v1.0.0"}, sub: sub}
	s := New(m, policy, Install{Mode: update.ModeSelf})
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := s.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first := <-ch; first.Current != "v1.0.0" || first.Policy != policy {
		t.Fatalf("first: %+v", first)
	}
	sub <- State{Current: "v1.0.0", Latest: "v1.1.0", Available: true}
	if next := <-ch; !next.Available || next.Install.Mode != update.ModeSelf {
		t.Fatalf("next: %+v", next)
	}
	close(sub)
	if _, ok := <-ch; ok {
		t.Fatal("the watch ends with the subscription")
	}
	cancel()

	// Ending the context ends the watch.
	ctx, cancel = context.WithCancel(context.Background())
	ch, err = s.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	<-ch
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("the watch ends with ctx")
	}

	// A context that ends while a change waits to be sent.
	sub2 := make(chan State, 1)
	s2 := New(&fakeMonitor{st: State{}, sub: sub2}, policy, Install{})
	ctx, cancel = context.WithCancel(context.Background())
	ch, err = s2.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sub2 <- State{Latest: "v2"}
	cancel()
	for range ch {
	}

	if _, err := New(&fakeMonitor{subErr: update.ErrStopped}, policy, Install{}).Watch(context.Background()); err == nil {
		t.Fatal("subscribe error")
	}
	if _, err := New(&fakeMonitor{sub: make(chan State), err: errors.New("db")}, policy, Install{}).Watch(context.Background()); err == nil {
		t.Fatal("status error")
	}
}

type fakeInstaller struct{ err error }

func (f fakeInstaller) InstallNow(context.Context) error { return f.err }

func TestInstall(t *testing.T) {
	ctx := context.Background()
	m := &fakeMonitor{st: State{Current: "v1.0.0", Latest: "v1.1.0", Pending: "v1.1.0"}}
	var conflict *service.Conflict
	if _, err := New(m, policy, Install{}).Install(ctx); !errors.As(err, &conflict) {
		t.Fatalf("no installer: %v", err)
	}
	st, err := New(m, policy, Install{}).WithInstaller(fakeInstaller{}).Install(ctx)
	if err != nil || st.Pending != "v1.1.0" {
		t.Fatalf("install: %+v %v", st, err)
	}
	none := fakeInstaller{err: fmt.Errorf("%w: no newer release", update.ErrNoInstall)}
	if _, err := New(m, policy, Install{}).WithInstaller(none).Install(ctx); !errors.As(err, &conflict) || conflict.Msg == "" {
		t.Fatalf("nothing to install: %v", err)
	}
	var unavailable *service.Unavailable
	if _, err := New(m, policy, Install{}).WithInstaller(fakeInstaller{err: update.ErrStopped}).Install(ctx); !errors.As(err, &unavailable) {
		t.Fatalf("stopped: %v", err)
	}
}
