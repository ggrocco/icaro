package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Computer owners (ADR 0053): a bot, or a coding session.
const (
	ComputerOwnerBot     = "bot"
	ComputerOwnerSession = "session"
)

// Computer statuses. A stopped computer keeps its row and its browser
// profile; the next use starts it again.
const (
	ComputerStopped  = "stopped"
	ComputerStarting = "starting"
	ComputerRunning  = "running"
)

// ComputerRow is one computer (ADR 0053). It outlives its container.
type ComputerRow struct {
	ID        string
	OwnerKind string
	OwnerID   string
	// Profile is the computer profile it runs under.
	Profile string
	// Image is the digest reference pinned when the computer first
	// started; empty until then, and again after a reset.
	Image string
	// Runtime is the OCI runtime the running container uses.
	Runtime     string
	Status      string
	ContainerID string
	ProxyID     string
	Network     string
	// Error is why the last start failed, cleared by the next one.
	Error string
	// Route is the preview route the running computer's proxy holds
	// ("host:port=service:port"), for a coding session's computer with a
	// preview; empty otherwise.
	Route      string
	LastUsedAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

const computerCols = `id, owner_kind, owner_id, profile, image, runtime, status, container_id, proxy_id, network, error, route, last_used_at, created_at, updated_at`

func scanComputer(sc scanner) (*ComputerRow, error) {
	var c ComputerRow
	var used sql.NullString
	var created, updated string
	err := sc.Scan(&c.ID, &c.OwnerKind, &c.OwnerID, &c.Profile, &c.Image, &c.Runtime, &c.Status, &c.ContainerID, &c.ProxyID,
		&c.Network, &c.Error, &c.Route, &used, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.LastUsedAt = parseTSPtr(used)
	c.CreatedAt, c.UpdatedAt = parseTS(created), parseTS(updated)
	return &c, nil
}

// EnsureComputer returns the owner's computer, creating it stopped under
// profile when it has none. An existing computer keeps its profile: a
// changed one applies when the domain updates it.
func (s *Store) EnsureComputer(ctx context.Context, ownerKind, ownerID, profile string) (*ComputerRow, error) {
	if c, err := s.GetComputerByOwner(ctx, ownerKind, ownerID); !errors.Is(err, ErrNotFound) {
		return c, err
	}
	now := Now()
	c := &ComputerRow{ID: "c_" + strings.ToLower(NewID()), OwnerKind: ownerKind, OwnerID: ownerID, Profile: profile,
		Status: ComputerStopped, CreatedAt: now, UpdatedAt: now}
	_, err := s.exec(ctx, `INSERT INTO computers (`+computerCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.ID, c.OwnerKind, c.OwnerID, c.Profile, c.Image, c.Runtime, c.Status, c.ContainerID, c.ProxyID, c.Network, c.Error,
		c.Route, nil, ts(now), ts(now))
	if isUniqueViolation(err) {
		// Another caller created it first.
		return s.GetComputerByOwner(ctx, ownerKind, ownerID)
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// GetComputer fetches a computer by id.
func (s *Store) GetComputer(ctx context.Context, id string) (*ComputerRow, error) {
	return scanComputer(s.queryRow(ctx, `SELECT `+computerCols+` FROM computers WHERE id = ?`, id))
}

// GetComputerByOwner fetches the owner's computer.
func (s *Store) GetComputerByOwner(ctx context.Context, ownerKind, ownerID string) (*ComputerRow, error) {
	return scanComputer(s.queryRow(ctx, `SELECT `+computerCols+` FROM computers WHERE owner_kind = ? AND owner_id = ?`, ownerKind, ownerID))
}

// ListComputers returns every computer, oldest first; with statuses, only
// those in one of them.
func (s *Store) ListComputers(ctx context.Context, statuses ...string) ([]*ComputerRow, error) {
	q := `SELECT ` + computerCols + ` FROM computers`
	args := make([]any, 0, len(statuses))
	if len(statuses) > 0 {
		q += ` WHERE status IN (` + placeholders(len(statuses)) + `)`
		for _, st := range statuses {
			args = append(args, st)
		}
	}
	rows, err := s.query(ctx, q+` ORDER BY created_at, id`, args...)
	return scanRows(rows, err, scanComputer)
}

// UpdateComputer writes a computer's profile, image, runtime, status,
// container, proxy, network, error and route with a compare-and-set from one of
// from, so a concurrent start or stop cannot be overwritten. A computer
// in another status is ErrConflict; a missing one ErrNotFound.
func (s *Store) UpdateComputer(ctx context.Context, c *ComputerRow, from ...string) error {
	if len(from) == 0 {
		return errors.New("UpdateComputer needs at least one status to move from")
	}
	now := Now()
	args := []any{c.Profile, c.Image, c.Runtime, c.Status, c.ContainerID, c.ProxyID, c.Network, c.Error, c.Route, ts(now), c.ID}
	for _, f := range from {
		args = append(args, f)
	}
	res, err := s.exec(ctx, `UPDATE computers SET profile = ?, image = ?, runtime = ?, status = ?, container_id = ?, proxy_id = ?,
		network = ?, error = ?, route = ?, updated_at = ? WHERE id = ? AND status IN (`+placeholders(len(from))+`)`, args...)
	if err != nil {
		return err
	}
	if err := s.changed(ctx, res, `SELECT 1 FROM computers WHERE id = ?`, c.ID); err != nil {
		return err
	}
	c.UpdatedAt = now
	return nil
}

// TouchComputer records a use of the computer at now; idle stop counts
// from it.
func (s *Store) TouchComputer(ctx context.Context, id string, now time.Time) error {
	res, err := s.exec(ctx, `UPDATE computers SET last_used_at = ? WHERE id = ?`, ts(now), id)
	return wrote(res, err)
}

// DeleteComputer removes a computer with its takeovers; a missing one is
// not an error.
func (s *Store) DeleteComputer(ctx context.Context, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return deleteComputers(ctx, s, tx, `id = ?`, id) })
}

// deleteComputers removes the computers matching where, takeovers and
// tabs first, as DeleteBot removes children first, so both backends
// behave alike.
func deleteComputers(ctx context.Context, s *Store, tx *sql.Tx, where string, args ...any) error {
	for _, child := range []string{"computer_takeovers", "computer_tabs"} {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM `+child+` WHERE computer_id IN (SELECT id FROM computers WHERE `+where+`)`), args...); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM computers WHERE `+where), args...)
	return err
}

// changed turns an update that changed no row into ErrNotFound when exists
// (a query selecting 1 for the row) finds nothing, and ErrConflict when
// the row exists in a state the update excluded.
func (s *Store) changed(ctx context.Context, res sql.Result, exists string, args ...any) error {
	n, err := res.RowsAffected()
	if err != nil || n > 0 {
		return err
	}
	var one int
	switch err := s.queryRow(ctx, exists, args...).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	}
	return ErrConflict
}

// Takeover statuses (ADR 0056): a bot's request waits for a person; a
// person's control is active; either ends with an outcome.
const (
	TakeoverRequested = "requested"
	TakeoverActive    = "active"
	TakeoverEnded     = "ended"
)

// Takeover outcomes.
const (
	TakeoverReturned  = "returned"
	TakeoverCancelled = "cancelled"
	TakeoverExpired   = "expired"
)

// TakeoverRow is one control lease on a computer (ADR 0056).
type TakeoverRow struct {
	ID         string
	ComputerID string
	// RequestedBy is the bot id that handed control over, or the person
	// who took it.
	RequestedBy string
	// DeliveryID is the delivery whose browser_handoff asked; empty when
	// a person took control unasked.
	DeliveryID string
	Tab        string
	Message    string
	// Actor is the person who holds or held control; empty while a
	// request waits.
	Actor     string
	Status    string
	Outcome   string
	CreatedAt time.Time
	StartedAt *time.Time
	EndedAt   *time.Time
}

const takeoverCols = `id, computer_id, requested_by, delivery_id, tab, message, actor, status, outcome, created_at, started_at, ended_at`

func scanTakeover(sc scanner) (*TakeoverRow, error) {
	var t TakeoverRow
	var created string
	var started, ended sql.NullString
	err := sc.Scan(&t.ID, &t.ComputerID, &t.RequestedBy, &t.DeliveryID, &t.Tab, &t.Message, &t.Actor, &t.Status, &t.Outcome,
		&created, &started, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.CreatedAt = parseTS(created)
	t.StartedAt, t.EndedAt = parseTSPtr(started), parseTSPtr(ended)
	return &t, nil
}

func newTakeoverID() string { return "tk_" + strings.ToLower(NewID()) }

func (s *Store) insertTakeover(ctx context.Context, t *TakeoverRow) error {
	t.ID = newTakeoverID()
	_, err := s.exec(ctx, `INSERT INTO computer_takeovers (`+takeoverCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.ComputerID, t.RequestedBy, t.DeliveryID, t.Tab, t.Message, t.Actor, t.Status, t.Outcome,
		ts(t.CreatedAt), tsPtr(t.StartedAt), tsPtr(t.EndedAt))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// RequestTakeover records a bot's handoff request on a computer, waiting
// for a person. ID, status and time are filled in. A computer with an
// open takeover, requested or active, is ErrConflict.
func (s *Store) RequestTakeover(ctx context.Context, t *TakeoverRow) error {
	t.Status, t.Outcome, t.Actor, t.CreatedAt, t.StartedAt, t.EndedAt = TakeoverRequested, "", "", Now(), nil, nil
	return s.insertTakeover(ctx, t)
}

// TakeControl gives actor the control lease on a computer at now: it
// takes the waiting request if there is one, else starts a takeover of
// the person's own. A lease someone already holds is ErrConflict, so two
// people cannot both take control.
func (s *Store) TakeControl(ctx context.Context, computerID, actor string, now time.Time) (*TakeoverRow, error) {
	open, err := s.OpenTakeover(ctx, computerID)
	switch {
	case errors.Is(err, ErrNotFound):
		t := &TakeoverRow{ComputerID: computerID, RequestedBy: actor, Actor: actor, Status: TakeoverActive, CreatedAt: now, StartedAt: &now}
		if err := s.insertTakeover(ctx, t); err != nil {
			return nil, err
		}
		return t, nil
	case err != nil:
		return nil, err
	case open.Status != TakeoverRequested:
		return nil, ErrConflict
	}
	res, err := s.exec(ctx, `UPDATE computer_takeovers SET status = ?, actor = ?, started_at = ? WHERE id = ? AND status = ?`,
		TakeoverActive, actor, ts(now), open.ID, TakeoverRequested)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		// Someone else took it, or it ended, in between.
		return nil, ErrConflict
	}
	open.Status, open.Actor, open.StartedAt = TakeoverActive, actor, &now
	return open, nil
}

// EndTakeover ends a takeover with outcome at now, with a compare-and-set
// from one of from (requested, active, or both), and returns it as ended.
// A takeover in another status is ErrConflict; a missing one ErrNotFound.
func (s *Store) EndTakeover(ctx context.Context, id, outcome string, now time.Time, from ...string) (*TakeoverRow, error) {
	if len(from) == 0 {
		return nil, errors.New("EndTakeover needs at least one status to move from")
	}
	args := []any{TakeoverEnded, outcome, ts(now), id}
	for _, f := range from {
		args = append(args, f)
	}
	res, err := s.exec(ctx, `UPDATE computer_takeovers SET status = ?, outcome = ?, ended_at = ? WHERE id = ? AND status IN (`+placeholders(len(from))+`)`, args...)
	if err != nil {
		return nil, err
	}
	if err := s.changed(ctx, res, `SELECT 1 FROM computer_takeovers WHERE id = ?`, id); err != nil {
		return nil, err
	}
	return s.GetTakeover(ctx, id)
}

// GetTakeover fetches a takeover by id.
func (s *Store) GetTakeover(ctx context.Context, id string) (*TakeoverRow, error) {
	return scanTakeover(s.queryRow(ctx, `SELECT `+takeoverCols+` FROM computer_takeovers WHERE id = ?`, id))
}

// OpenTakeover returns the computer's open takeover, requested or active,
// or ErrNotFound.
func (s *Store) OpenTakeover(ctx context.Context, computerID string) (*TakeoverRow, error) {
	return scanTakeover(s.queryRow(ctx, `SELECT `+takeoverCols+` FROM computer_takeovers WHERE computer_id = ? AND status <> ?`, computerID, TakeoverEnded))
}

// ListTakeovers returns the computer's takeovers, newest first, at most
// limit of them (0: all).
func (s *Store) ListTakeovers(ctx context.Context, computerID string, limit int) ([]*TakeoverRow, error) {
	q := `SELECT ` + takeoverCols + ` FROM computer_takeovers WHERE computer_id = ? ORDER BY created_at DESC, id DESC`
	args := []any{computerID}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.query(ctx, q, args...)
	return scanRows(rows, err, scanTakeover)
}

// ListActiveTakeovers returns every active lease, oldest first: at daemon
// start their viewer connections are gone (ADR 0056).
func (s *Store) ListActiveTakeovers(ctx context.Context) ([]*TakeoverRow, error) {
	rows, err := s.query(ctx, `SELECT `+takeoverCols+` FROM computer_takeovers WHERE status = ? ORDER BY created_at, id`, TakeoverActive)
	return scanRows(rows, err, scanTakeover)
}

// ComputerTabRow is one tab of a computer (ADR 0054).
type ComputerTabRow struct {
	ID         string
	ComputerID string
	// ThreadID is the bot thread that opened the tab, which alone sees
	// and drives it; empty for a tab no thread owns.
	ThreadID string
	// TargetID is the browser target the tab is now; empty while it is
	// closed, after a browser crash or a stop.
	TargetID string
	// URL is the tab's last URL with query, fragment and userinfo removed.
	URL   string
	Title string
	// Fenced marks a tab whose action was in flight when contact was lost;
	// it is not reopened until asked.
	Fenced    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

const computerTabCols = `id, computer_id, thread_id, target_id, url, title, fenced, created_at, updated_at`

func scanComputerTab(sc scanner) (*ComputerTabRow, error) {
	var t ComputerTabRow
	var fenced int
	var created, updated string
	err := sc.Scan(&t.ID, &t.ComputerID, &t.ThreadID, &t.TargetID, &t.URL, &t.Title, &fenced, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.Fenced = fenced != 0
	t.CreatedAt, t.UpdatedAt = parseTS(created), parseTS(updated)
	return &t, nil
}

// CreateComputerTab inserts t, giving it an id and timestamps.
func (s *Store) CreateComputerTab(ctx context.Context, t *ComputerTabRow) error {
	now := Now()
	t.ID, t.CreatedAt, t.UpdatedAt = "t_"+strings.ToLower(NewID()), now, now
	_, err := s.exec(ctx, `INSERT INTO computer_tabs (`+computerTabCols+`) VALUES (?,?,?,?,?,?,?,?,?)`,
		t.ID, t.ComputerID, t.ThreadID, t.TargetID, t.URL, t.Title, boolInt(t.Fenced), ts(now), ts(now))
	return err
}

// ListComputerTabs returns a computer's tabs, oldest first.
func (s *Store) ListComputerTabs(ctx context.Context, computerID string) ([]*ComputerTabRow, error) {
	rows, err := s.query(ctx, `SELECT `+computerTabCols+` FROM computer_tabs WHERE computer_id = ? ORDER BY created_at, id`, computerID)
	return scanRows(rows, err, scanComputerTab)
}

// UpdateComputerTab writes a tab's target, URL, title and fence; a
// missing tab is ErrNotFound.
func (s *Store) UpdateComputerTab(ctx context.Context, t *ComputerTabRow) error {
	now := Now()
	res, err := s.exec(ctx, `UPDATE computer_tabs SET target_id = ?, url = ?, title = ?, fenced = ?, updated_at = ? WHERE id = ?`,
		t.TargetID, t.URL, t.Title, boolInt(t.Fenced), ts(now), t.ID)
	if err := wrote(res, err); err != nil {
		return err
	}
	t.UpdatedAt = now
	return nil
}

// DeleteComputerTab removes a tab; a missing one is not an error.
func (s *Store) DeleteComputerTab(ctx context.Context, id string) error {
	_, err := s.exec(ctx, `DELETE FROM computer_tabs WHERE id = ?`, id)
	return err
}

// DeleteComputerTabs removes every tab of a computer, as a reset does.
func (s *Store) DeleteComputerTabs(ctx context.Context, computerID string) error {
	_, err := s.exec(ctx, `DELETE FROM computer_tabs WHERE computer_id = ?`, computerID)
	return err
}

// boolInt stores a flag as an integer, which both backends read alike.
func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
