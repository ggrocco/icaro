package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/service/sessionsvc"
	"icaro/internal/session"
)

// execStub is the slice of the session manager a terminal lease needs.
type execStub struct {
	sessionsvc.Sessions
	err error
}

func (e execStub) Exec(context.Context, string) (*sessionsvc.ExecInfo, error) {
	return &sessionsvc.ExecInfo{}, e.err
}

func TestTerminalLease(t *testing.T) {
	saved := sseKeepAlive
	sseKeepAlive = 10 * time.Millisecond
	t.Cleanup(func() { sseKeepAlive = saved })

	f := newFull(t)
	ss := sessionsvc.New(sessionsvc.Deps{Sessions: execStub{}})
	s := New(f.svc, quietLog())
	s.RegisterSessions(ss, nil)
	c := apiclient.New("http://icaro", "")
	c.HTTP = serveUnix(t, s.Handler())

	ctx, cancel := context.WithCancel(context.Background())
	held := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- c.HoldTerminal(ctx, "s1", func() { close(held) }) }()
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the lease was not held")
	}
	if n := ss.Terminals(); n != 1 {
		t.Fatalf("terminals while held = %d", n)
	}
	time.Sleep(50 * time.Millisecond) // a few keep-alives
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("HoldTerminal = %v", err)
	}
	waitFor(t, func() bool { return ss.Terminals() == 0 })

	// A session that is not running holds nothing.
	bad := sessionsvc.New(sessionsvc.Deps{Sessions: execStub{err: session.ErrNotFound}})
	s2 := New(f.svc, quietLog())
	s2.RegisterSessions(bad, nil)
	c2 := apiclient.New("http://icaro", "")
	c2.HTTP = serveUnix(t, s2.Handler())
	var ae *apiclient.Error
	if err := c2.HoldTerminal(context.Background(), "nope", nil); !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("unknown session: %v", err)
	}
	if bad.Terminals() != 0 {
		t.Fatal("a refused lease was counted")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
