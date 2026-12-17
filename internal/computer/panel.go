package computer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"time"

	"icaro/internal/store"
)

// What people see of a computer beside its screen (ADR 0054): every
// thread's tabs, and the browser log. Agents see only their own thread's
// tabs, through browser_tabs.

// Tab is a tab as a computer's panel lists it: any thread's, with the
// thread that drives it.
type Tab struct {
	TabInfo
	// Thread is the bot thread that opened the tab; empty for a session's.
	Thread    string    `json:"thread,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Tabs lists owner's tabs as they were opened. An owner whose computer
// never started has none.
func (m *Manager) Tabs(ctx context.Context, owner Owner) ([]Tab, error) {
	row, err := m.o.Store.GetComputerByOwner(ctx, owner.Kind, owner.ID)
	if errors.Is(err, store.ErrNotFound) {
		return []Tab{}, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := m.o.Store.ListComputerTabs(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	out := make([]Tab, 0, len(rows))
	for _, r := range rows {
		out = append(out, Tab{TabInfo: tabInfo(r), Thread: r.ThreadID, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
	}
	return out, nil
}

// MaxLogLines caps the lines one read of a browser log returns.
const MaxLogLines = 500

// logTail is how much of a browser log's end a read looks at: enough for
// MaxLogLines of typical lines, without reading a long log whole.
const logTail = 1 << 20

// ReadLog returns the last n lines of owner's browser log, oldest first,
// only thread's when thread is set. The lines were redacted as they were
// written. A log not written yet has none; a line that does not parse (a
// write cut short) is skipped.
func (m *Manager) ReadLog(owner Owner, n int, thread string) ([]LogLine, error) {
	path, err := m.LogPath(owner)
	if err != nil {
		return nil, err
	}
	n = min(max(n, 0), MaxLogLines)
	f, err := os.Open(path) //nolint:gosec // the path is the owner's own, from its checked id
	if errors.Is(err, fs.ErrNotExist) {
		return []LogLine{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	off := max(st.Size()-logTail, 0)
	buf, err := io.ReadAll(io.NewSectionReader(f, off, logTail)) // to the end: off is at most logTail before it
	if err != nil {
		return nil, err
	}
	raw := bytes.Split(buf, []byte("\n"))
	if off > 0 {
		raw = raw[1:] // the first line starts before the tail
	}
	out := []LogLine{} // at most n, which is at most MaxLogLines
	for i := len(raw) - 1; i >= 0 && len(out) < n; i-- {
		var l LogLine
		if len(bytes.TrimSpace(raw[i])) == 0 || json.Unmarshal(raw[i], &l) != nil || l.Tool == "" {
			continue
		}
		if thread != "" && l.Thread != thread {
			continue
		}
		out = append(out, l)
	}
	slices.Reverse(out)
	return out, nil
}
