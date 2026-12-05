// Package chatsvc is the service layer of the workflow assistant's chats
// (ADR 0035, ADR 0036, ADR 0045).
package chatsvc

import (
	"context"
	"errors"
	"fmt"

	"icaro/internal/assist"
	"icaro/internal/service"
	"icaro/internal/workflow/events"
)

// The types the chat routes serve.
type (
	CreateRequest = assist.CreateRequest
	ChatInfo      = assist.ChatInfo
	ChatDetail    = assist.ChatDetail
	MessageInfo   = assist.MessageInfo
	DraftInfo     = assist.DraftInfo
	ApprovalInfo  = assist.ApprovalInfo
	ChatMemories  = assist.ChatMemories
	Stats         = assist.Stats
	WorkflowNote  = assist.WorkflowNote
	LogLine       = assist.LogLine
)

// Assistant is the workflow assistant as the service uses it
// (implemented by assist.Service).
type Assistant interface {
	CreateChat(ctx context.Context, req CreateRequest, actor string) (*ChatDetail, error)
	ListChats(ctx context.Context) ([]ChatInfo, error)
	GetChat(ctx context.Context, id string) (*ChatDetail, error)
	Send(ctx context.Context, chatID, text, actor string) ([]MessageInfo, error)
	Retry(ctx context.Context, chatID, messageID, actor string) ([]MessageInfo, error)
	Cancel(ctx context.Context, chatID string) error
	PutDraft(ctx context.Context, chatID, yaml string) (*DraftInfo, error)
	Decide(ctx context.Context, chatID, approvalID string, approve bool, actor string) (*ApprovalInfo, error)
	Apply(ctx context.Context, chatID, yaml, actor string) (*service.WorkflowInfo, error)
	Memories(ctx context.Context, chatID string) (*ChatMemories, error)
	RemoveMemory(ctx context.Context, chatID, memoryID string) error
	Distill(ctx context.Context, chatID string) error
	Stats(ctx context.Context) (*Stats, error)
	WorkflowNotes(ctx context.Context, workflow string) ([]WorkflowNote, error)
	Delete(ctx context.Context, chatID string) error
	Entries(ctx context.Context, chatID string, offset int64) ([]LogLine, int64, error)
}

// Bus says when a chat's log grows (the daemon's event bus).
type Bus interface {
	Subscribe(topic string) *events.Subscription
}

// Service serves the chats.
type Service struct {
	a   Assistant
	bus Bus
}

// New returns the service over the assistant and the bus its chats
// announce new log entries on.
func New(a Assistant, bus Bus) *Service { return &Service{a: a, bus: bus} }

// Create starts a chat on behalf of actor.
func (s *Service) Create(ctx context.Context, req CreateRequest, actor string) (*ChatDetail, error) {
	return wrap(s.a.CreateChat(ctx, req, actor))
}

// List lists the chats.
func (s *Service) List(ctx context.Context) ([]ChatInfo, error) { return wrap(s.a.ListChats(ctx)) }

// Get returns a chat.
func (s *Service) Get(ctx context.Context, id string) (*ChatDetail, error) {
	return wrap(s.a.GetChat(ctx, id))
}

// Delete removes a chat.
func (s *Service) Delete(ctx context.Context, id string) error { return mapErr(s.a.Delete(ctx, id)) }

// Send queues a message from actor.
func (s *Service) Send(ctx context.Context, id, text, actor string) ([]MessageInfo, error) {
	return wrap(s.a.Send(ctx, id, text, actor))
}

// Retry queues a failed turn again.
func (s *Service) Retry(ctx context.Context, id, messageID, actor string) ([]MessageInfo, error) {
	return wrap(s.a.Retry(ctx, id, messageID, actor))
}

// Cancel stops the running turn.
func (s *Service) Cancel(ctx context.Context, id string) error { return mapErr(s.a.Cancel(ctx, id)) }

// PutDraft saves the editor's document as the chat's draft.
func (s *Service) PutDraft(ctx context.Context, id, yaml string) (*DraftInfo, error) {
	return wrap(s.a.PutDraft(ctx, id, yaml))
}

// Apply saves a document as a workflow version attributed to actor via
// the chat.
func (s *Service) Apply(ctx context.Context, id, yaml, actor string) (*service.WorkflowInfo, error) {
	return wrap(s.a.Apply(ctx, id, yaml, actor))
}

// Decide approves or declines a gated call; an anonymous decision is
// recorded as someone's.
func (s *Service) Decide(ctx context.Context, id, approvalID string, approve bool, actor string) (*ApprovalInfo, error) {
	if actor == "" {
		actor = "someone"
	}
	return wrap(s.a.Decide(ctx, id, approvalID, approve, actor))
}

// Entries returns a chat's log entries from offset, and the offset after
// them.
func (s *Service) Entries(ctx context.Context, id string, offset int64) ([]LogLine, int64, error) {
	lines, next, err := s.a.Entries(ctx, id, offset)
	return lines, next, mapErr(err)
}

// Subscribe says when a chat's log grows. The log is the source of truth;
// the subscription only wakes the reader.
func (s *Service) Subscribe(id string) *service.EventSubscription {
	return s.bus.Subscribe(assist.Topic(id))
}

// Memories returns what a chat remembered and used (ADR 0036).
func (s *Service) Memories(ctx context.Context, id string) (*ChatMemories, error) {
	return wrap(s.a.Memories(ctx, id))
}

// RemoveMemory forgets one of a chat's memories.
func (s *Service) RemoveMemory(ctx context.Context, id, memoryID string) error {
	return mapErr(s.a.RemoveMemory(ctx, id, memoryID))
}

// Distill summarizes a chat into memories now.
func (s *Service) Distill(ctx context.Context, id string) error { return mapErr(s.a.Distill(ctx, id)) }

// Stats compares chats with and without memory.
func (s *Service) Stats(ctx context.Context) (*Stats, error) { return wrap(s.a.Stats(ctx)) }

// WorkflowNotes lists what chats remembered about a workflow.
func (s *Service) WorkflowNotes(ctx context.Context, workflow string) ([]WorkflowNote, error) {
	return wrap(s.a.WorkflowNotes(ctx, workflow))
}

func wrap[T any](v T, err error) (T, error) { return v, mapErr(err) }

// mapErr maps the assistant's errors to the service vocabulary.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, assist.ErrNotFound):
		return fmt.Errorf("%w: %v", service.ErrNotFound, err)
	case errors.Is(err, assist.ErrInvalid):
		return &service.BadRequest{Msg: err.Error()}
	case errors.Is(err, assist.ErrBusy):
		return &service.Conflict{Msg: err.Error()}
	}
	return err
}
