package desktopsvc

import (
	"context"
	"errors"
	"strings"
	"testing"

	"icaro/internal/computer"
	"icaro/internal/service"
	"icaro/internal/session"
	"icaro/internal/vault"
)

// fakeSessions knows s1 (a desktop profile's session), c1 and c2 (a
// profile that names a computer) and plain (neither).
type fakeSessions struct{}

func (fakeSessions) Get(_ context.Context, id string) (*session.Session, error) {
	switch id {
	case "s1":
		return &session.Session{ID: id, Profile: "browser"}, nil
	case "c1", "c2":
		return &session.Session{ID: id, Profile: "coder"}, nil
	case "plain":
		return &session.Session{ID: id, Profile: "claude"}, nil
	case "boom", "cboom":
		return nil, errors.New("db down")
	}
	return nil, session.ErrNotFound
}

type rows struct {
	got  []string
	fail bool
}

func (r *rows) Record(_ context.Context, a vault.Actor, action, outcome, reason string) error {
	if r.fail {
		return errors.New("audit down")
	}
	r.got = append(r.got, a.Principal+" "+a.SessionID+" "+a.Profile+" "+action+" "+outcome+" "+reason)
	return nil
}

// TestDesktop: a session's desktop is its computer (ADR 0053, settled
// question 3), started when it is opened; every open and close is
// audited, and no record means no view.
func TestDesktop(t *testing.T) {
	ctx := context.Background()
	f := newLeaseFixture(t)

	v, err := f.s.Open(ctx, "alice", "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	c, _ := f.comp.Get(ctx, computer.Session("s1"))
	if c.ID == "" || v.what != "computer "+c.ID {
		t.Fatalf("the desktop did not start the computer: %+v %q", c, v.what)
	}
	if f.s.Viewers() != 1 {
		t.Fatalf("viewers: %d", f.s.Viewers())
	}
	var out strings.Builder
	if err := v.Stream(ctx, strings.NewReader(hello), &out); err != nil || out.String() != "RFB 003.008\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	relayed(t, f.comp.got, "RFB 003.008\n\x01\x01")
	v.Close(ctx, nil)
	v.Close(ctx, errors.New("cut"))
	if f.s.Viewers() != 0 {
		t.Fatalf("a view closes once: %d", f.s.Viewers())
	}
	if len(f.audit.got) != 3 || f.audit.got[0] != "alice s1 browser desktop_open ok computer "+c.ID ||
		!strings.HasPrefix(f.audit.got[1], "alice s1 browser desktop_close ok computer "+c.ID+", open 0s") ||
		!strings.HasSuffix(f.audit.got[2], "error computer "+c.ID+", open 0s: cut") {
		t.Fatalf("%q", f.audit.got)
	}

	if _, err := f.s.Open(ctx, "alice", "nope", ""); !errors.Is(err, service.ErrNotFound) {
		t.Fatal(err)
	}
	var br *service.BadRequest
	if _, err := f.s.Open(ctx, "alice", "plain", ""); !errors.As(err, &br) ||
		br.Msg != "session plain has no desktop: its profile claude has none and names no computer profile" {
		t.Fatal(err)
	}
	if _, err := f.s.Open(ctx, "alice", "boom", ""); err == nil || err.Error() != "db down" {
		t.Fatal(err)
	}
	// Without computers there is no desktop.
	var un *service.Unavailable
	if _, err := New(fakeSessions{}, f.audit).Open(ctx, "alice", "s1", ""); !errors.As(err, &un) {
		t.Fatal(err)
	}
	// No record, no view.
	f.audit.fail = true
	if _, err := f.s.Open(ctx, "alice", "s1", ""); err == nil || !strings.Contains(err.Error(), "audit the desktop open") {
		t.Fatal(err)
	}
}
