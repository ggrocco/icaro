-- +goose Up
-- The vault (ADR 0043): passwords and tokens for agents, separate from
-- workflow secrets.
--
-- vault_entries holds each entry's fields as one sealed JSON object
-- (master key); kind is login, token or note.
CREATE TABLE vault_entries (
    name       TEXT PRIMARY KEY,
    kind       TEXT NOT NULL,
    url        TEXT NOT NULL DEFAULT '',
    fields_ct  BYTEA NOT NULL,
    field_names_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    created_by TEXT NOT NULL DEFAULT ''
);

-- vault_grants lets the sessions of one profile read an entry, optionally
-- only in one project ('' = any project). No grant: no session reads it.
CREATE TABLE vault_grants (
    entry      TEXT NOT NULL REFERENCES vault_entries(name) ON DELETE CASCADE,
    profile    TEXT NOT NULL,
    project    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (entry, profile, project)
);

-- vault_audit is append-only: one row per read, refusal and admin write.
-- It never holds a value. entry has no foreign key, so the trail outlives
-- a deleted entry; only retention pruning deletes rows.
CREATE TABLE vault_audit (
    id         TEXT PRIMARY KEY,
    at         TEXT NOT NULL,
    action     TEXT NOT NULL,
    entry      TEXT NOT NULL DEFAULT '',
    field      TEXT NOT NULL DEFAULT '',
    principal  TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    profile    TEXT NOT NULL DEFAULT '',
    project    TEXT NOT NULL DEFAULT '',
    outcome    TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX vault_audit_at ON vault_audit (at);
CREATE INDEX vault_audit_entry ON vault_audit (entry, at);
CREATE INDEX vault_audit_session ON vault_audit (session_id, at);

-- +goose Down
DROP TABLE vault_audit;
DROP TABLE vault_grants;
DROP TABLE vault_entries;
