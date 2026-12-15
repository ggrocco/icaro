package desktopsvc

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"icaro/internal/service"
	"icaro/internal/session"
	"icaro/internal/vault"
)

type fakeSessions struct{}

func (fakeSessions) Desktop(_ context.Context, id string) (*session.DesktopTarget, error) {
	switch id {
	case "s1":
		return &session.DesktopTarget{SessionID: "s1", Profile: "browser"}, nil
	case "plain":
		return nil, &session.ErrInvalid{Msg: "session plain has no desktop"}
	case "boom":
		return nil, errors.New("db down")
	}
	return nil, session.ErrNotFound
}

func (fakeSessions) Get(_ context.Context, id string) (*session.Session, error) {
	switch id {
	case "c1", "c2":
		return &session.Session{ID: id, Profile: "coder"}, nil
	case "cboom":
		return nil, errors.New("db down")
	}
	return nil, session.ErrNotFound
}

func (fakeSessions) DesktopStream(_ context.Context, id string, in io.Reader, out io.Writer) error {
	b, _ := io.ReadAll(in)
	_, err := out.Write(append([]byte(id+":"), b...))
	return err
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

func TestDesktop(t *testing.T) {
	ctx := context.Background()
	audit := &rows{}
	s := New(fakeSessions{}, audit)

	v, err := s.Open(ctx, "alice", "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := v.Stream(ctx, strings.NewReader(hello), &out); err != nil || out.String() != "s1:RFB 003.008\n\x01\x01" {
		t.Fatalf("%q %v", out.String(), err)
	}
	v.Close(ctx, nil)
	v.Close(ctx, errors.New("cut"))
	if len(audit.got) != 3 || audit.got[0] != "alice s1 browser desktop_open ok " ||
		!strings.HasPrefix(audit.got[1], "alice s1 browser desktop_close ok open 0s") ||
		!strings.HasSuffix(audit.got[2], "error open 0s: cut") {
		t.Fatalf("%q", audit.got)
	}

	if _, err := s.Open(ctx, "alice", "nope", ""); !errors.Is(err, service.ErrNotFound) {
		t.Fatal(err)
	}
	var br *service.BadRequest
	if _, err := s.Open(ctx, "alice", "plain", ""); !errors.As(err, &br) {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, "alice", "boom", ""); err == nil || err.Error() != "db down" {
		t.Fatal(err)
	}
	// No record, no view.
	if _, err := New(fakeSessions{}, &rows{fail: true}).Open(ctx, "alice", "s1", ""); err == nil || !strings.Contains(err.Error(), "audit the desktop open") {
		t.Fatal(err)
	}
}
