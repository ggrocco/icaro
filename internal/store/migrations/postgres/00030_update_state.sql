-- +goose Up
-- Automatic updates (ADR 0060): one row of daemon state. state is the
-- last check's result as JSON (versions, times, last error, skipped and
-- failed versions). handoff names the step an install is at ('' when
-- none) and moves only by compare-and-set; pending is that install's
-- JSON (version, staged path, snapshot path).
CREATE TABLE update_state (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    state      TEXT NOT NULL DEFAULT '{}',
    handoff    TEXT NOT NULL DEFAULT '',
    pending    TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE update_state;
