// Package botsvc is the service layer of bots (ADR 0051, ADR 0045). Only
// people manage bots: these methods are served on the authenticated API,
// never as agent tools.
package botsvc

import (
	"context"
	"errors"

	"icaro/internal/bots"
	"icaro/internal/computer"
	"icaro/internal/service"
)

// The types the bot routes serve.
type (
	Bot           = bots.Bot
	CreateRequest = bots.CreateRequest
	UpdateRequest = bots.UpdateRequest
	LoginReset    = bots.LoginReset
	Computer      = computer.Computer
	Tab           = computer.Tab
	LogLine       = computer.LogLine

	Thread         = bots.Thread
	ThreadDetail   = bots.ThreadDetail
	Message        = bots.Message
	Delivery       = bots.Delivery
	SendRequest    = bots.SendRequest
	SendResult     = bots.SendResult
	DeliveryFilter = bots.DeliveryFilter
)

// Bots is what the service needs of bots.Manager.
type Bots interface {
	Create(ctx context.Context, actor string, req bots.CreateRequest) (*bots.Bot, error)
	Get(ctx context.Context, ref string) (*bots.Bot, error)
	List(ctx context.Context, all bool) ([]bots.Bot, error)
	Update(ctx context.Context, ref string, req bots.UpdateRequest) (*bots.Bot, error)
	Pause(ctx context.Context, ref string) (*bots.Bot, error)
	Resume(ctx context.Context, ref string) (*bots.Bot, error)
	Archive(ctx context.Context, ref string) (*bots.Bot, error)
	Remove(ctx context.Context, ref string) error
	ResetLogin(ctx context.Context, ref string) (*bots.LoginReset, error)
	ResetComputer(ctx context.Context, ref string) error
	Profiles() []string
	ComputerProfiles() []string
}

// Computers is what the service needs of computer.Manager (ADR 0053).
type Computers interface {
	Get(ctx context.Context, owner computer.Owner) (*computer.Computer, error)
	Stop(ctx context.Context, owner computer.Owner) error
	Tabs(ctx context.Context, owner computer.Owner) ([]computer.Tab, error)
	ReadLog(owner computer.Owner, n int, thread string) ([]computer.LogLine, error)
}

// Inbox is what the service needs of bots.Inbox (ADR 0052).
type Inbox interface {
	Send(ctx context.Context, ref, actor string, req bots.SendRequest) (*bots.SendResult, error)
	Threads(ctx context.Context, ref string, all bool) ([]bots.Thread, error)
	Thread(ctx context.Context, ref, id string) (*bots.ThreadDetail, error)
	CloseThread(ctx context.Context, ref, id, actor string) (*bots.Thread, error)
	Deliveries(ctx context.Context, ref string, f bots.DeliveryFilter) ([]bots.Delivery, error)
	AllDeliveries(ctx context.Context, f bots.DeliveryFilter) ([]bots.Delivery, error)
	Delivery(ctx context.Context, ref, id string) (*bots.Delivery, error)
	Cancel(ctx context.Context, ref, id, actor string) (*bots.Delivery, error)
	Retry(ctx context.Context, ref, id, actor string) (*bots.SendResult, error)
}

// Actions are the status moves Move accepts.
const (
	ActionPause   = "pause"
	ActionResume  = "resume"
	ActionArchive = "archive"
)

// Service serves bots to API callers.
type Service struct {
	b  Bots
	in Inbox
	c  Computers
}

// New returns the service over b and its inbox; without an inbox (no
// session spine to run bots in) the inbox routes are unavailable.
func New(b Bots, in Inbox) *Service { return &Service{b: b, in: in} }

// SetComputers attaches computers; without them the computer routes are
// unavailable.
func (s *Service) SetComputers(c Computers) { s.c = c }

// errNoInbox answers the inbox routes of a daemon that runs no bots.
var errNoInbox = &service.Unavailable{Msg: "bots cannot run on this daemon: it has no session runtime"}

// inbox returns the inbox, or errNoInbox.
func (s *Service) inbox() (Inbox, error) {
	if s.in == nil {
		return nil, errNoInbox
	}
	return s.in, nil
}

// Send posts a person's message to a bot; principal names the caller.
func (s *Service) Send(ctx context.Context, ref, principal string, req SendRequest) (*SendResult, error) {
	in, err := s.inbox()
	if err != nil {
		return nil, err
	}
	r, err := in.Send(ctx, ref, caller(principal), req)
	return r, mapErr(err)
}

// Threads lists a bot's threads; closed ones only with all.
func (s *Service) Threads(ctx context.Context, ref string, all bool) ([]Thread, error) {
	in, err := s.inbox()
	if err != nil {
		return nil, err
	}
	out, err := in.Threads(ctx, ref, all)
	return out, mapErr(err)
}

// Thread returns a bot's thread with its last messages.
func (s *Service) Thread(ctx context.Context, ref, id string) (*ThreadDetail, error) {
	in, err := s.inbox()
	if err != nil {
		return nil, err
	}
	out, err := in.Thread(ctx, ref, id)
	return out, mapErr(err)
}

// CloseThread closes a bot's task thread.
func (s *Service) CloseThread(ctx context.Context, ref, id, principal string) (*Thread, error) {
	in, err := s.inbox()
	if err != nil {
		return nil, err
	}
	out, err := in.CloseThread(ctx, ref, id, caller(principal))
	return out, mapErr(err)
}

// Deliveries lists a bot's deliveries, newest first.
func (s *Service) Deliveries(ctx context.Context, ref string, f DeliveryFilter) ([]Delivery, error) {
	in, err := s.inbox()
	if err != nil {
		return nil, err
	}
	out, err := in.Deliveries(ctx, ref, f)
	return out, mapErr(err)
}

// AllDeliveries lists the deliveries of every bot, newest first, each with
// its bot's name.
func (s *Service) AllDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, error) {
	in, err := s.inbox()
	if err != nil {
		return nil, err
	}
	out, err := in.AllDeliveries(ctx, f)
	return out, mapErr(err)
}

// Delivery returns one of a bot's deliveries with its message and reply.
func (s *Service) Delivery(ctx context.Context, ref, id string) (*Delivery, error) {
	in, err := s.inbox()
	if err != nil {
		return nil, err
	}
	out, err := in.Delivery(ctx, ref, id)
	return out, mapErr(err)
}

// Cancel cancels a queued or running delivery.
func (s *Service) Cancel(ctx context.Context, ref, id, principal string) (*Delivery, error) {
	in, err := s.inbox()
	if err != nil {
		return nil, err
	}
	out, err := in.Cancel(ctx, ref, id, caller(principal))
	return out, mapErr(err)
}

// Retry posts a failed, interrupted or cancelled delivery's message again.
func (s *Service) Retry(ctx context.Context, ref, id, principal string) (*SendResult, error) {
	in, err := s.inbox()
	if err != nil {
		return nil, err
	}
	out, err := in.Retry(ctx, ref, id, caller(principal))
	return out, mapErr(err)
}

// caller is who a request is recorded as: the principal, or "unknown".
func caller(principal string) string {
	if principal == "" {
		return "unknown"
	}
	return principal
}

// Create creates a bot; principal names the caller.
func (s *Service) Create(ctx context.Context, principal string, req CreateRequest) (*Bot, error) {
	b, err := s.b.Create(ctx, caller(principal), req)
	return b, mapErr(err)
}

// Get returns one bot by name or id.
func (s *Service) Get(ctx context.Context, ref string) (*Bot, error) {
	b, err := s.b.Get(ctx, ref)
	return b, mapErr(err)
}

// List returns bots by name; archived ones only with all.
func (s *Service) List(ctx context.Context, all bool) ([]Bot, error) {
	out, err := s.b.List(ctx, all)
	return out, mapErr(err)
}

// Profiles returns the profiles bots may run under (bots.profiles), never
// nil; with none, bots are off.
func (s *Service) Profiles() []string {
	if p := s.b.Profiles(); p != nil {
		return p
	}
	return []string{}
}

// ComputerProfiles returns the computer profiles a bot may name
// (computers.profiles), never nil.
func (s *Service) ComputerProfiles() []string {
	if p := s.b.ComputerProfiles(); p != nil {
		return p
	}
	return []string{}
}

// Update changes a bot's editable fields.
func (s *Service) Update(ctx context.Context, ref string, req UpdateRequest) (*Bot, error) {
	b, err := s.b.Update(ctx, ref, req)
	return b, mapErr(err)
}

// Move pauses, resumes or archives a bot.
func (s *Service) Move(ctx context.Context, ref, action string) (*Bot, error) {
	var op func(context.Context, string) (*bots.Bot, error)
	switch action {
	case ActionPause:
		op = s.b.Pause
	case ActionResume:
		op = s.b.Resume
	case ActionArchive:
		op = s.b.Archive
	default:
		return nil, &service.BadRequest{Msg: "unknown bot action " + action + " (pause, resume, archive)"}
	}
	b, err := op(ctx, ref)
	return b, mapErr(err)
}

// Remove deletes a bot with its files.
func (s *Service) Remove(ctx context.Context, ref string) error {
	return mapErr(s.b.Remove(ctx, ref))
}

// ResetLogin removes the agent's login from a bot's home layer.
func (s *Service) ResetLogin(ctx context.Context, ref string) (*LoginReset, error) {
	r, err := s.b.ResetLogin(ctx, ref)
	return r, mapErr(err)
}

// errNoComputers answers the computer routes of a daemon that runs no
// computers.
var errNoComputers = &service.Unavailable{Msg: "computers cannot run on this daemon: it has no container runtime"}

// computerOf returns a bot that has a computer, and the computers.
func (s *Service) computerOf(ctx context.Context, ref string) (*Bot, Computers, error) {
	b, err := s.b.Get(ctx, ref)
	if err != nil {
		return nil, nil, mapErr(err)
	}
	if b.Computer == "" {
		return nil, nil, &service.BadRequest{Msg: "bot " + b.Name + " has no computer; give it a computer profile (icaro bot edit " + b.Name + " --computer <profile>)"}
	}
	if s.c == nil {
		return nil, nil, errNoComputers
	}
	return b, s.c, nil
}

// Computer returns a bot's computer (ADR 0053).
func (s *Service) Computer(ctx context.Context, ref string) (*Computer, error) {
	b, c, err := s.computerOf(ctx, ref)
	if err != nil {
		return nil, err
	}
	out, err := c.Get(ctx, computer.Bot(b.ID))
	return out, mapComputerErr(err)
}

// StopComputer stops a bot's computer; its browser profile stays.
func (s *Service) StopComputer(ctx context.Context, ref string) error {
	b, c, err := s.computerOf(ctx, ref)
	if err != nil {
		return err
	}
	return mapComputerErr(c.Stop(ctx, computer.Bot(b.ID)))
}

// ResetComputer stops a bot's computer and wipes its browser profile.
func (s *Service) ResetComputer(ctx context.Context, ref string) error {
	if _, _, err := s.computerOf(ctx, ref); err != nil {
		return err
	}
	return mapErr(s.b.ResetComputer(ctx, ref))
}

// Tabs lists every thread's tabs on a bot's computer, as they were
// opened: what its panel shows beside the screen (ADR 0054).
func (s *Service) Tabs(ctx context.Context, ref string) ([]Tab, error) {
	b, c, err := s.computerOf(ctx, ref)
	if err != nil {
		return nil, err
	}
	out, err := c.Tabs(ctx, computer.Bot(b.ID))
	return out, mapComputerErr(err)
}

// LogQuery picks the lines of a browser log a read returns.
type LogQuery struct {
	// Limit is how many of the last lines; 0 means DefaultLogLines, and
	// more than computer.MaxLogLines is that many.
	Limit int
	// Thread keeps one thread's lines.
	Thread string
}

// DefaultLogLines is how many lines a browser log read returns unless
// asked for another number.
const DefaultLogLines = 100

// BrowserLog returns the last lines of a bot's browser log, oldest first:
// what the bot did on which site (ADR 0054).
func (s *Service) BrowserLog(ctx context.Context, ref string, q LogQuery) ([]LogLine, error) {
	if q.Limit < 0 {
		return nil, &service.BadRequest{Msg: "limit must not be negative"}
	}
	b, c, err := s.computerOf(ctx, ref)
	if err != nil {
		return nil, err
	}
	if q.Limit == 0 {
		q.Limit = DefaultLogLines
	}
	out, err := c.ReadLog(computer.Bot(b.ID), q.Limit, q.Thread)
	return out, mapComputerErr(err)
}

// mapComputerErr maps the computer manager's errors.
func mapComputerErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, computer.ErrNotFound):
		return service.ErrNotFound
	case errors.Is(err, computer.ErrNoComputer):
		return &service.BadRequest{Msg: err.Error()}
	case errors.Is(err, computer.ErrUnavailable), errors.Is(err, computer.ErrNoSlot):
		return &service.Unavailable{Msg: err.Error()}
	}
	return err
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, bots.ErrInvalid):
		return &service.BadRequest{Msg: err.Error()}
	case errors.Is(err, bots.ErrNotFound):
		return service.ErrNotFound
	case errors.Is(err, bots.ErrConflict):
		return &service.Conflict{Msg: err.Error()}
	}
	return err
}
