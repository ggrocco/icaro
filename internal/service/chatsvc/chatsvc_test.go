package chatsvc

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"icaro/internal/assist"
	"icaro/internal/service"
	"icaro/internal/workflow/events"
)

// fakeAssistant fails every call with err and records the last actor.
type fakeAssistant struct {
	err   error
	actor string
}

func (f *fakeAssistant) CreateChat(context.Context, CreateRequest, string) (*ChatDetail, error) {
	return &ChatDetail{}, f.err
}
func (f *fakeAssistant) ListChats(context.Context) ([]ChatInfo, error)        { return nil, f.err }
func (f *fakeAssistant) GetChat(context.Context, string) (*ChatDetail, error) { return nil, f.err }
func (f *fakeAssistant) Send(context.Context, string, string, string) ([]MessageInfo, error) {
	return nil, f.err
}
func (f *fakeAssistant) Retry(context.Context, string, string, string) ([]MessageInfo, error) {
	return nil, f.err
}
func (f *fakeAssistant) Cancel(context.Context, string) error { return f.err }
func (f *fakeAssistant) PutDraft(context.Context, string, string) (*DraftInfo, error) {
	return nil, f.err
}
func (f *fakeAssistant) Decide(_ context.Context, _, _ string, _ bool, actor string) (*ApprovalInfo, error) {
	f.actor = actor
	return &ApprovalInfo{Actor: actor}, f.err
}
func (f *fakeAssistant) Apply(context.Context, string, string, string) (*service.WorkflowInfo, error) {
	return nil, f.err
}
func (f *fakeAssistant) Memories(context.Context, string) (*ChatMemories, error) { return nil, f.err }
func (f *fakeAssistant) RemoveMemory(context.Context, string, string) error      { return f.err }
func (f *fakeAssistant) Distill(context.Context, string) error                   { return f.err }
func (f *fakeAssistant) Stats(context.Context) (*Stats, error)                   { return nil, f.err }
func (f *fakeAssistant) WorkflowNotes(context.Context, string) ([]WorkflowNote, error) {
	return nil, f.err
}
func (f *fakeAssistant) Delete(context.Context, string) error { return f.err }
func (f *fakeAssistant) Entries(_ context.Context, _ string, offset int64) ([]LogLine, int64, error) {
	return nil, offset, f.err
}

func calls(ctx context.Context, s *Service) []error {
	var errs []error
	add := func(_ any, err error) { errs = append(errs, err) }
	add(s.Create(ctx, CreateRequest{}, "me"))
	add(s.List(ctx))
	add(s.Get(ctx, "c1"))
	add(nil, s.Delete(ctx, "c1"))
	add(s.Send(ctx, "c1", "hi", "me"))
	add(s.Retry(ctx, "c1", "m1", "me"))
	add(nil, s.Cancel(ctx, "c1"))
	add(s.PutDraft(ctx, "c1", "y"))
	add(s.Apply(ctx, "c1", "y", "me"))
	add(s.Decide(ctx, "c1", "a1", true, "me"))
	_, _, err := s.Entries(ctx, "c1", 0)
	add(nil, err)
	add(s.Memories(ctx, "c1"))
	add(nil, s.RemoveMemory(ctx, "c1", "m1"))
	add(nil, s.Distill(ctx, "c1"))
	add(s.Stats(ctx))
	add(s.WorkflowNotes(ctx, "wf"))
	return errs
}

func TestChatErrors(t *testing.T) {
	ctx := context.Background()
	var br *service.BadRequest
	var conflict *service.Conflict
	errBoom := errors.New("boom")
	for _, tc := range []struct {
		err   error
		check func(error) bool
	}{
		{nil, func(err error) bool { return err == nil }},
		{fmt.Errorf("%w: c1", assist.ErrNotFound), func(err error) bool { return errors.Is(err, service.ErrNotFound) }},
		{assist.ErrInvalid, func(err error) bool { return errors.As(err, &br) }},
		{assist.ErrBusy, func(err error) bool { return errors.As(err, &conflict) }},
		{errBoom, func(err error) bool { return err == errBoom }},
	} {
		for i, err := range calls(ctx, New(&fakeAssistant{err: tc.err}, nil)) {
			if !tc.check(err) {
				t.Errorf("%v (call %d): got %v", tc.err, i, err)
			}
		}
	}
}

func TestAnonymousDecisionsAreSomeones(t *testing.T) {
	f := &fakeAssistant{}
	if _, err := New(f, nil).Decide(context.Background(), "c1", "a1", false, ""); err != nil || f.actor != "someone" {
		t.Fatalf("actor %q %v", f.actor, err)
	}
}

func TestSubscribeFollowsTheChatTopic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bus := events.New(ctx)
	sub := New(&fakeAssistant{}, bus).Subscribe("c1")
	defer sub.Cancel()
	bus.Publish(service.Event{RunID: assist.Topic("c1"), Type: "chat"})
	if ev := <-sub.C; ev.RunID != assist.Topic("c1") {
		t.Fatalf("event %+v", ev)
	}
}
