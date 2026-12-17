-- +goose Up
-- A computer's tabs (ADR 0053, ADR 0054): which bot thread opened each, the
-- browser target it is now, its last URL with query, fragment and userinfo
-- removed, and whether it is fenced (contact was lost while an action on it
-- was in flight). The daemon keeps them, not the computer, because only it
-- knows threads and actions; after a browser crash or a computer restart it
-- reopens the unfenced ones at their saved URL.
CREATE TABLE computer_tabs (
    id          TEXT PRIMARY KEY,
    computer_id TEXT NOT NULL REFERENCES computers(id) ON DELETE CASCADE,
    thread_id   TEXT NOT NULL DEFAULT '',
    target_id   TEXT NOT NULL DEFAULT '',
    url         TEXT NOT NULL DEFAULT '',
    title       TEXT NOT NULL DEFAULT '',
    fenced      INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);
CREATE INDEX computer_tabs_computer ON computer_tabs(computer_id, created_at);

-- +goose Down
DROP INDEX computer_tabs_computer;
DROP TABLE computer_tabs;
