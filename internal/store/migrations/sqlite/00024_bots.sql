-- +goose Up
-- Bots (ADR 0051): persistent agent identities. A bot is run by a session
-- of kind bot; this row outlives its sessions and holds what only people
-- change: its profile and instructions. name is the stable handle other
-- bots and workflows use, so it cannot change.
CREATE TABLE bots (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL DEFAULT '',
    description  TEXT NOT NULL DEFAULT '',
    profile      TEXT NOT NULL,
    instructions TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL,
    created_by   TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);

-- +goose Down
DROP TABLE bots;
