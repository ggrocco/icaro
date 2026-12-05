package usagesvc

import (
	"context"
	"errors"
	"testing"

	"icaro/internal/service"
	"icaro/internal/usage"
)

func TestReport(t *testing.T) {
	want := &Report{}
	s := New(func(_ context.Context, since string) (*Report, error) {
		switch since {
		case "bad":
			return nil, &usage.BadOption{Msg: "since: bad"}
		case "boom":
			return nil, errors.New("boom")
		}
		return want, nil
	})
	if got, err := s.Report(context.Background(), ""); err != nil || got != want {
		t.Fatalf("report: %v %v", got, err)
	}
	var br *service.BadRequest
	if _, err := s.Report(context.Background(), "bad"); !errors.As(err, &br) || br.Msg != "since: bad" {
		t.Fatalf("bad window: %v", err)
	}
	if _, err := s.Report(context.Background(), "boom"); err == nil || errors.As(err, &br) {
		t.Fatalf("other errors pass through: %v", err)
	}
}
