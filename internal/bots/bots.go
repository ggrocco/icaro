// Package bots keeps persistent agent identities (ADR 0051).
//
// A bot is a name, standing instructions and the operator-listed profile
// it runs under. Only people manage bots, over the authenticated API: no
// agent tool creates, edits or deletes one, and a bot can never change its
// own profile. A bot is active (it claims work), paused (it keeps its
// queue and claims nothing) or archived (stopped and read-only). Its name
// is the handle other bots and workflows use, so it never changes.
package bots

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"icaro/internal/store"
)

// Statuses (store.Bot*).
const (
	StatusActive   = store.BotActive
	StatusPaused   = store.BotPaused
	StatusArchived = store.BotArchived
)

// Limits on a bot's text fields.
const (
	MaxDisplayName  = 80
	MaxDescription  = 500
	MaxInstructions = 64 << 10
)

var (
	// ErrInvalid reports a request the rules refuse.
	ErrInvalid = errors.New("invalid bot")
	// ErrNotFound reports a bot that does not exist.
	ErrNotFound = errors.New("bot not found")
	// ErrConflict reports a request that the bot's state refuses: a name
	// that is taken, a change to an archived bot, or a status move the
	// bot's status does not allow.
	ErrConflict = errors.New("bot conflict")
)

// nameRe is a bot's name: a lowercase slug, at most 63 characters.
var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Bot is a bot as the API serves it.
type Bot struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	DisplayName  string    `json:"display_name,omitempty"`
	Description  string    `json:"description,omitempty"`
	Profile      string    `json:"profile"`
	Instructions string    `json:"instructions,omitempty"`
	Status       string    `json:"status"`
	CreatedBy    string    `json:"created_by,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// CreateRequest creates a bot.
type CreateRequest struct {
	Name         string `json:"name"`
	DisplayName  string `json:"display_name,omitempty"`
	Description  string `json:"description,omitempty"`
	Profile      string `json:"profile"`
	Instructions string `json:"instructions,omitempty"`
}

// UpdateRequest changes a bot's editable fields; a nil field is left as it
// is. The name never changes.
type UpdateRequest struct {
	DisplayName  *string `json:"display_name,omitempty"`
	Description  *string `json:"description,omitempty"`
	Profile      *string `json:"profile,omitempty"`
	Instructions *string `json:"instructions,omitempty"`
}

// Store is what the manager needs of the store.
type Store interface {
	CreateBot(ctx context.Context, b *store.BotRow) error
	GetBot(ctx context.Context, ref string) (*store.BotRow, error)
	ListBots(ctx context.Context, all bool) ([]*store.BotRow, error)
	UpdateBot(ctx context.Context, b *store.BotRow) error
	SetBotStatus(ctx context.Context, id, status string, from ...string) error
	DeleteBot(ctx context.Context, id string) error
}

// Manager applies the rules for bots.
type Manager struct {
	st       Store
	profiles []string
}

// New returns a manager over st. profiles are the profiles bots may run
// under (bots.profiles); with none, no bot can be created.
func New(st Store, profiles []string) *Manager {
	return &Manager{st: st, profiles: slices.Clone(profiles)}
}

// Profiles returns the profiles bots may run under.
func (m *Manager) Profiles() []string { return slices.Clone(m.profiles) }

// Create creates an active bot. actor names who created it.
func (m *Manager) Create(ctx context.Context, actor string, req CreateRequest) (*Bot, error) {
	if !nameRe.MatchString(req.Name) {
		return nil, fmt.Errorf("%w: name %q must be lowercase letters, digits and hyphens, start with a letter, and be at most 63 characters", ErrInvalid, req.Name)
	}
	row := &store.BotRow{Name: req.Name, DisplayName: strings.TrimSpace(req.DisplayName), Description: strings.TrimSpace(req.Description),
		Profile: req.Profile, Instructions: req.Instructions, Status: StatusActive, CreatedBy: actor}
	if err := m.check(row); err != nil {
		return nil, err
	}
	if err := m.st.CreateBot(ctx, row); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, fmt.Errorf("%w: a bot named %q already exists", ErrConflict, req.Name)
		}
		return nil, err
	}
	return toBot(row), nil
}

// Get returns a bot by name or id.
func (m *Manager) Get(ctx context.Context, ref string) (*Bot, error) {
	row, err := m.get(ctx, ref)
	if err != nil {
		return nil, err
	}
	return toBot(row), nil
}

// List returns bots by name; archived ones only with all.
func (m *Manager) List(ctx context.Context, all bool) ([]Bot, error) {
	rows, err := m.st.ListBots(ctx, all)
	if err != nil {
		return nil, err
	}
	out := make([]Bot, 0, len(rows))
	for _, r := range rows {
		out = append(out, *toBot(r))
	}
	return out, nil
}

// Update changes a bot's editable fields. An archived bot is read-only.
func (m *Manager) Update(ctx context.Context, ref string, req UpdateRequest) (*Bot, error) {
	row, err := m.get(ctx, ref)
	if err != nil {
		return nil, err
	}
	if row.Status == StatusArchived {
		return nil, fmt.Errorf("%w: bot %q is archived and read-only", ErrConflict, row.Name)
	}
	if req.DisplayName != nil {
		row.DisplayName = strings.TrimSpace(*req.DisplayName)
	}
	if req.Description != nil {
		row.Description = strings.TrimSpace(*req.Description)
	}
	if req.Profile != nil {
		row.Profile = *req.Profile
	}
	if req.Instructions != nil {
		row.Instructions = *req.Instructions
	}
	if err := m.check(row); err != nil {
		return nil, err
	}
	if err := m.st.UpdateBot(ctx, row); err != nil {
		return nil, m.storeErr(err, row.Name)
	}
	return toBot(row), nil
}

// Pause stops a bot claiming work; it keeps its queue. Pausing a paused
// bot is a no-op.
func (m *Manager) Pause(ctx context.Context, ref string) (*Bot, error) {
	return m.move(ctx, ref, StatusPaused, StatusActive)
}

// Resume lets a paused bot claim work again. Resuming an active bot is a
// no-op; an archived bot cannot be resumed.
func (m *Manager) Resume(ctx context.Context, ref string) (*Bot, error) {
	return m.move(ctx, ref, StatusActive, StatusPaused)
}

// Archive stops a bot for good and makes it read-only; its history stays.
// Archiving an archived bot is a no-op.
func (m *Manager) Archive(ctx context.Context, ref string) (*Bot, error) {
	return m.move(ctx, ref, StatusArchived, StatusActive, StatusPaused)
}

// Remove deletes a bot.
func (m *Manager) Remove(ctx context.Context, ref string) error {
	row, err := m.get(ctx, ref)
	if err != nil {
		return err
	}
	return m.storeErr(m.st.DeleteBot(ctx, row.ID), row.Name)
}

// move changes a bot's status to to, from one of from, with a
// compare-and-set; a bot already in to is returned as it is.
func (m *Manager) move(ctx context.Context, ref, to string, from ...string) (*Bot, error) {
	row, err := m.get(ctx, ref)
	if err != nil {
		return nil, err
	}
	if row.Status == to {
		return toBot(row), nil
	}
	if !slices.Contains(from, row.Status) {
		return nil, fmt.Errorf("%w: bot %q is %s and cannot become %s", ErrConflict, row.Name, row.Status, to)
	}
	if err := m.st.SetBotStatus(ctx, row.ID, to, from...); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, fmt.Errorf("%w: bot %q changed status meanwhile; try again", ErrConflict, row.Name)
		}
		return nil, m.storeErr(err, row.Name)
	}
	return m.Get(ctx, row.ID)
}

func (m *Manager) get(ctx context.Context, ref string) (*store.BotRow, error) {
	row, err := m.st.GetBot(ctx, ref)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, ref)
	}
	return row, err
}

// storeErr maps the store's sentinels for the bot named name.
func (m *Manager) storeErr(err error, name string) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%w: %q", ErrNotFound, name)
	case errors.Is(err, store.ErrConflict):
		return fmt.Errorf("%w: bot %q is archived and read-only", ErrConflict, name)
	}
	return err
}

// check applies the rules every write keeps: a listed profile and bounded,
// printable text.
func (m *Manager) check(b *store.BotRow) error {
	switch {
	case len(m.profiles) == 0:
		return fmt.Errorf("%w: bots are off; list the profiles bots may run under in bots.profiles", ErrInvalid)
	case !slices.Contains(m.profiles, b.Profile):
		return fmt.Errorf("%w: profile %q is not in bots.profiles (%s)", ErrInvalid, b.Profile, strings.Join(m.profiles, ", "))
	case utf8.RuneCountInString(b.DisplayName) > MaxDisplayName || !printable(b.DisplayName):
		return fmt.Errorf("%w: the display name must be one line of at most %d characters", ErrInvalid, MaxDisplayName)
	case utf8.RuneCountInString(b.Description) > MaxDescription || !printable(b.Description):
		return fmt.Errorf("%w: the description must be one line of at most %d characters", ErrInvalid, MaxDescription)
	case len(b.Instructions) > MaxInstructions || !utf8.ValidString(b.Instructions):
		return fmt.Errorf("%w: the instructions must be UTF-8 text of at most %d bytes", ErrInvalid, MaxInstructions)
	}
	return nil
}

// printable reports whether s is valid UTF-8 with no control characters.
func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func toBot(r *store.BotRow) *Bot {
	return &Bot{ID: r.ID, Name: r.Name, DisplayName: r.DisplayName, Description: r.Description, Profile: r.Profile,
		Instructions: r.Instructions, Status: r.Status, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}
