// Package vault keeps passwords and tokens for agents (ADR 0049).
//
// Entries are sealed with the master key and are separate from workflow
// secrets: no workflow reads a vault entry, and no agent reads a workflow
// secret. An entry is readable only by running agent or step sessions of a
// profile it is granted to, optionally narrowed to one project. Every read,
// refusal and admin write is recorded in the append-only audit trail, and
// a value is returned only after its audit row is written.
package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"icaro/internal/crypto"
	"icaro/internal/store"
)

// The session kinds and status the vault serves. They mirror
// internal/session's constants (a test checks), without importing the
// session spine.
const (
	sessionKindAgent     = "agent"
	sessionKindStep      = "step"
	sessionStatusRunning = "running"
)

// Kinds of entry.
const (
	KindLogin = "login"
	KindToken = "token"
	KindNote  = "note"
)

// Audit actions.
const (
	ActionList   = "list"
	ActionGet    = "get"
	ActionSet    = "set"
	ActionDelete = "delete"
	ActionGrant  = "grant"
	ActionRevoke = "revoke"
	ActionDenied = "denied"
	// ActionDesktop records a person opening a session's desktop
	// (ADR 0050), which shows the browser the vault's logins are typed into.
	ActionDesktop = "desktop_open"
	// ActionDesktopClose records the end of that view.
	ActionDesktopClose = "desktop_close"
	// ActionDesktopControl records a person taking control of a desktop
	// (ADR 0056): their keyboard and mouse reach its browser.
	ActionDesktopControl = "desktop_control"
	// ActionDesktopControlEnd records that control ending: returned,
	// cancelled or expired, and why.
	ActionDesktopControlEnd = "desktop_control_end"
)

// Outcomes recorded on audit rows.
const (
	OutcomeOK     = "ok"
	OutcomeDenied = "denied"
	OutcomeError  = "error"
)

// MaxValue bounds one field's value.
const MaxValue = 64 << 10

// MaxFields bounds the fields of one entry.
const MaxFields = 32

var (
	// ErrInvalid reports a malformed name, kind, field or value.
	ErrInvalid = errors.New("invalid vault entry")
	// ErrNotFound reports an entry, field or grant that does not exist.
	ErrNotFound = errors.New("vault entry not found")
	// ErrDenied reports a read the caller may not make. Agents get the
	// same error for a missing entry and for one they are not granted, so
	// they cannot enumerate names; the audit row has the real reason.
	ErrDenied = errors.New("not granted to this session")
	// ErrAudit reports an audit write that failed; no value is returned.
	ErrAudit = errors.New("vault audit write failed")
)

var (
	nameRe  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,127}$`)
	fieldRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	kinds   = []string{KindLogin, KindToken, KindNote}
)

// ValidName reports whether name can name an entry.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// ValidField reports whether name can name a field.
func ValidField(name string) bool { return fieldRe.MatchString(name) }

// Kinds returns the entry kinds.
func Kinds() []string { return slices.Clone(kinds) }

// Actor is who performs an operation, as recorded on the audit row.
type Actor struct {
	// Principal names the caller: a token name, "local", "session:<id>".
	Principal string
	SessionID string
	Profile   string
	Project   string
}

// Entry is an entry with its values, as written by Set.
type Entry struct {
	Name   string
	Kind   string
	URL    string
	Fields map[string]string
}

// Grant is one grant on an entry. Project is a repository root, or empty
// for any project.
type Grant struct {
	Profile   string    `json:"profile"`
	Project   string    `json:"project,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by,omitempty"`
}

// Info describes an entry without its values.
type Info struct {
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	URL       string    `json:"url,omitempty"`
	Fields    []string  `json:"fields"`
	Grants    []Grant   `json:"grants,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	CreatedBy string    `json:"created_by,omitempty"`
}

// AuditRecord is one audit row as the API returns it.
type AuditRecord struct {
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	Action    string    `json:"action"`
	Entry     string    `json:"entry,omitempty"`
	Field     string    `json:"field,omitempty"`
	Principal string    `json:"principal,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Profile   string    `json:"profile,omitempty"`
	Project   string    `json:"project,omitempty"`
	Outcome   string    `json:"outcome"`
	Reason    string    `json:"reason,omitempty"`
}

// AuditFilter narrows Audit.
type AuditFilter = store.VaultAuditFilter

// Service is the vault.
type Service struct {
	db  *store.Store
	key *crypto.Key
}

// New returns the vault over db, sealing with key.
func New(db *store.Store, key *crypto.Key) *Service { return &Service{db: db, key: key} }

// Set creates or replaces an entry. Replacing keeps its grants.
func (s *Service) Set(ctx context.Context, a Actor, e Entry) error {
	if err := validate(e); err != nil {
		_ = s.audit(ctx, a, ActionSet, e.Name, "", OutcomeError, err.Error())
		return err
	}
	plain, _ := json.Marshal(e.Fields) // a map[string]string always encodes
	names := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		names = append(names, k)
	}
	sort.Strings(names)
	ct, err := s.key.Seal(plain)
	if err != nil {
		return err
	}
	row := &store.VaultEntryRow{Name: e.Name, Kind: e.Kind, URL: e.URL, FieldsCT: ct, FieldNames: names, CreatedBy: a.Principal}
	if err := s.db.PutVaultEntry(ctx, row); err != nil {
		_ = s.audit(ctx, a, ActionSet, e.Name, "", OutcomeError, err.Error())
		return err
	}
	return s.audit(ctx, a, ActionSet, e.Name, strings.Join(names, ","), OutcomeOK, "")
}

func validate(e Entry) error {
	if !ValidName(e.Name) {
		return fmt.Errorf("%w: name %q must start with a letter and use letters, digits, '_', '.' or '-' (at most 128)", ErrInvalid, e.Name)
	}
	if !slices.Contains(kinds, e.Kind) {
		return fmt.Errorf("%w: kind %q must be one of %s", ErrInvalid, e.Kind, strings.Join(kinds, ", "))
	}
	if strings.ContainsAny(e.URL, "\r\n") || len(e.URL) > 2048 {
		return fmt.Errorf("%w: url", ErrInvalid)
	}
	if len(e.Fields) == 0 {
		return fmt.Errorf("%w: an entry needs at least one field", ErrInvalid)
	}
	if len(e.Fields) > MaxFields {
		return fmt.Errorf("%w: at most %d fields", ErrInvalid, MaxFields)
	}
	for k, v := range e.Fields {
		if !ValidField(k) {
			return fmt.Errorf("%w: field %q must be lower-case letters, digits or '_', starting with a letter", ErrInvalid, k)
		}
		if v == "" || len(v) > MaxValue {
			return fmt.Errorf("%w: field %s must be 1 to %d bytes", ErrInvalid, k, MaxValue)
		}
	}
	return nil
}

// Delete removes an entry and its grants. Its audit rows stay.
func (s *Service) Delete(ctx context.Context, a Actor, name string) error {
	err := s.db.DeleteVaultEntry(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		_ = s.audit(ctx, a, ActionDelete, name, "", OutcomeError, "no such entry")
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if err != nil {
		return err
	}
	return s.audit(ctx, a, ActionDelete, name, "", OutcomeOK, "")
}

// Grant lets the sessions of profile read the entry, in project only when
// it is set (a repository root; it is cleaned).
func (s *Service) Grant(ctx context.Context, a Actor, name, profile, project string) error {
	project, err := grantArgs(profile, project)
	if err != nil {
		_ = s.audit(ctx, a, ActionGrant, name, "", OutcomeError, err.Error())
		return err
	}
	err = s.db.PutVaultGrant(ctx, &store.VaultGrantRow{Entry: name, Profile: profile, Project: project, CreatedBy: a.Principal})
	if errors.Is(err, store.ErrNotFound) {
		_ = s.audit(ctx, a, ActionGrant, name, "", OutcomeError, "no such entry")
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if err != nil {
		return err
	}
	return s.audit(ctx, a, ActionGrant, name, "", OutcomeOK, grantReason(profile, project))
}

// Revoke removes one grant.
func (s *Service) Revoke(ctx context.Context, a Actor, name, profile, project string) error {
	project, err := grantArgs(profile, project)
	if err != nil {
		_ = s.audit(ctx, a, ActionRevoke, name, "", OutcomeError, err.Error())
		return err
	}
	err = s.db.DeleteVaultGrant(ctx, name, profile, project)
	if errors.Is(err, store.ErrNotFound) {
		_ = s.audit(ctx, a, ActionRevoke, name, "", OutcomeError, "no such grant: "+grantReason(profile, project))
		return fmt.Errorf("%w: no grant for %s", ErrNotFound, grantReason(profile, project))
	}
	if err != nil {
		return err
	}
	return s.audit(ctx, a, ActionRevoke, name, "", OutcomeOK, grantReason(profile, project))
}

func grantArgs(profile, project string) (string, error) {
	if !ValidName(profile) {
		return "", fmt.Errorf("%w: profile %q", ErrInvalid, profile)
	}
	if project == "" {
		return "", nil
	}
	if !filepath.IsAbs(project) {
		return "", fmt.Errorf("%w: project %q must be an absolute path", ErrInvalid, project)
	}
	return filepath.Clean(project), nil
}

func grantReason(profile, project string) string {
	if project == "" {
		return "profile=" + profile
	}
	return "profile=" + profile + " project=" + project
}

// List returns every entry's metadata and grants. The read is audited.
func (s *Service) List(ctx context.Context, a Actor) ([]Info, error) {
	rows, err := s.db.ListVaultEntries(ctx)
	if err != nil {
		return nil, err
	}
	grants, err := s.db.ListVaultGrants(ctx, "")
	if err != nil {
		return nil, err
	}
	by := map[string][]Grant{}
	for _, g := range grants {
		by[g.Entry] = append(by[g.Entry], Grant{Profile: g.Profile, Project: g.Project, CreatedAt: g.CreatedAt, CreatedBy: g.CreatedBy})
	}
	out := make([]Info, 0, len(rows))
	for _, r := range rows {
		i := info(r)
		i.Grants = by[r.Name]
		out = append(out, i)
	}
	if err := s.audit(ctx, a, ActionList, "", "", OutcomeOK, fmt.Sprintf("%d entries", len(out))); err != nil {
		return nil, err
	}
	return out, nil
}

func info(r *store.VaultEntryRow) Info {
	return Info{Name: r.Name, Kind: r.Kind, URL: r.URL, Fields: r.FieldNames, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, CreatedBy: r.CreatedBy}
}

// sessionScope is what a grant is matched against.
type sessionScope struct {
	actor Actor
	ok    bool
	why   string
}

// scope resolves a session to its profile and project root. A session
// that may not read the vault at all comes back with ok false and the
// reason.
func (s *Service) scope(ctx context.Context, sessionID string) (sessionScope, error) {
	sc := sessionScope{actor: Actor{Principal: "session:" + sessionID, SessionID: sessionID}}
	if sessionID == "" {
		sc.why = "no session"
		return sc, nil
	}
	row, err := s.db.GetSession(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		sc.why = "no such session"
		return sc, nil
	}
	if err != nil {
		return sc, err
	}
	sc.actor.Profile = row.Profile
	if p, err := s.db.GetProject(ctx, row.ProjectID); err == nil {
		sc.actor.Project = p.RootPath
	} else if !errors.Is(err, store.ErrNotFound) {
		return sc, err
	}
	switch {
	case row.Kind != sessionKindAgent && row.Kind != sessionKindStep:
		sc.why = "session kind " + row.Kind + " cannot read the vault"
	case row.Status != sessionStatusRunning:
		sc.why = "session is " + row.Status
	default:
		sc.ok = true
	}
	return sc, nil
}

// granted reports whether one of grants covers the session's scope.
func granted(grants []*store.VaultGrantRow, a Actor) bool {
	for _, g := range grants {
		if g.Profile == a.Profile && (g.Project == "" || g.Project == filepath.Clean(a.Project)) {
			return true
		}
	}
	return false
}

// ListForSession returns the entries the session may read, without values.
// The read is audited.
func (s *Service) ListForSession(ctx context.Context, sessionID string) ([]Info, error) {
	sc, err := s.scope(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !sc.ok {
		_ = s.audit(ctx, sc.actor, ActionDenied, "", "", OutcomeDenied, "list: "+sc.why)
		return nil, ErrDenied
	}
	rows, err := s.db.ListVaultEntries(ctx)
	if err != nil {
		return nil, err
	}
	grants, err := s.db.ListVaultGrants(ctx, "")
	if err != nil {
		return nil, err
	}
	by := map[string][]*store.VaultGrantRow{}
	for _, g := range grants {
		by[g.Entry] = append(by[g.Entry], g)
	}
	out := []Info{}
	for _, r := range rows {
		if granted(by[r.Name], sc.actor) {
			out = append(out, info(r))
		}
	}
	if err := s.audit(ctx, sc.actor, ActionList, "", "", OutcomeOK, fmt.Sprintf("%d entries", len(out))); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAudit, err)
	}
	return out, nil
}

// Get returns one field of an entry to a session. It writes the audit row
// first and returns no value if that write fails.
func (s *Service) Get(ctx context.Context, sessionID, name, field string) (string, error) {
	sc, err := s.scope(ctx, sessionID)
	if err != nil {
		return "", err
	}
	deny := func(why string) (string, error) {
		_ = s.audit(ctx, sc.actor, ActionDenied, name, field, OutcomeDenied, why)
		return "", ErrDenied
	}
	if !sc.ok {
		return deny(sc.why)
	}
	row, err := s.db.GetVaultEntry(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return deny("no such entry")
	}
	if err != nil {
		return "", err
	}
	grants, err := s.db.ListVaultGrants(ctx, name)
	if err != nil {
		return "", err
	}
	if !granted(grants, sc.actor) {
		return deny("no grant for profile " + sc.actor.Profile + " in " + orAny(sc.actor.Project))
	}
	plain, err := s.key.Open(row.FieldsCT)
	if err != nil {
		_ = s.audit(ctx, sc.actor, ActionGet, name, field, OutcomeError, "cannot open the entry (wrong master key?)")
		return "", fmt.Errorf("vault entry %s cannot be opened: %w", name, err)
	}
	var fields map[string]string
	if err := json.Unmarshal(plain, &fields); err != nil {
		return "", fmt.Errorf("vault entry %s: %w", name, err)
	}
	v, ok := fields[field]
	if !ok {
		_ = s.audit(ctx, sc.actor, ActionGet, name, field, OutcomeError, "no such field")
		return "", fmt.Errorf("%w: entry %s has no field %q (it has %s)", ErrNotFound, name, field, strings.Join(row.FieldNames, ", "))
	}
	if err := s.audit(ctx, sc.actor, ActionGet, name, field, OutcomeOK, ""); err != nil {
		return "", fmt.Errorf("%w: %w", ErrAudit, err)
	}
	return v, nil
}

func orAny(project string) string {
	if project == "" {
		return "no project"
	}
	return project
}

// Values returns every field value of every entry, for log redaction only.
func (s *Service) Values(ctx context.Context) ([]string, error) {
	rows, err := s.db.ListVaultEntries(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		plain, err := s.key.Open(r.FieldsCT)
		if err != nil {
			continue
		}
		var fields map[string]string
		if json.Unmarshal(plain, &fields) != nil {
			continue
		}
		for _, v := range fields {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Record writes an audit row for an access that is not a vault read, such
// as a person opening a session's desktop.
func (s *Service) Record(ctx context.Context, a Actor, action, outcome, reason string) error {
	return s.audit(ctx, a, action, "", "", outcome, reason)
}

// Audit returns audit rows, newest first.
func (s *Service) Audit(ctx context.Context, f AuditFilter) ([]AuditRecord, error) {
	rows, err := s.db.ListVaultAudit(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]AuditRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, AuditRecord{ID: r.ID, At: r.At, Action: r.Action, Entry: r.Entry, Field: r.Field, Principal: r.Principal,
			SessionID: r.SessionID, Profile: r.Profile, Project: r.Project, Outcome: r.Outcome, Reason: r.Reason})
	}
	return out, nil
}

// Prune deletes audit rows older than retention. Zero keeps everything.
func (s *Service) Prune(ctx context.Context, retention time.Duration) (int64, error) {
	if retention <= 0 {
		return 0, nil
	}
	return s.db.PruneVaultAudit(ctx, store.Now().Add(-retention))
}

// Ungranted returns the names of entries no session can read.
func (s *Service) Ungranted(ctx context.Context) ([]string, error) {
	rows, err := s.db.ListVaultEntries(ctx)
	if err != nil {
		return nil, err
	}
	grants, err := s.db.ListVaultGrants(ctx, "")
	if err != nil {
		return nil, err
	}
	has := map[string]bool{}
	for _, g := range grants {
		has[g.Entry] = true
	}
	var out []string
	for _, r := range rows {
		if !has[r.Name] {
			out = append(out, r.Name)
		}
	}
	return out, nil
}

func (s *Service) audit(ctx context.Context, a Actor, action, entry, field, outcome, reason string) error {
	return s.db.AppendVaultAudit(ctx, &store.VaultAuditRow{
		Action: action, Entry: entry, Field: field, Principal: a.Principal, SessionID: a.SessionID,
		Profile: a.Profile, Project: a.Project, Outcome: outcome, Reason: reason,
	})
}
