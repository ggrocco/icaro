-- +goose Up
-- Computers (ADR 0053): a bot's or a coding session's desktop and browser,
-- in its own container, network and egress proxy. The row outlives the
-- container. It holds the image digest pinned when the computer first
-- started and what runs now, so startup reconciliation can re-attach or
-- stop it. One computer per owner, never shared.
CREATE TABLE computers (
    id           TEXT PRIMARY KEY,
    owner_kind   TEXT NOT NULL,
    owner_id     TEXT NOT NULL,
    profile      TEXT NOT NULL,
    image        TEXT NOT NULL DEFAULT '',
    runtime      TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL,
    container_id TEXT NOT NULL DEFAULT '',
    proxy_id     TEXT NOT NULL DEFAULT '',
    network      TEXT NOT NULL DEFAULT '',
    error        TEXT NOT NULL DEFAULT '',
    last_used_at TEXT,
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL,
    UNIQUE (owner_kind, owner_id)
);

-- Control leases (ADR 0056): who drove a computer's screen, and when. A
-- row is requested by a bot's browser_handoff, or taken straight away by
-- a person; it is the audit trail of lease starts and ends, so it is kept
-- after it ends. At most one is open per computer, which is what makes
-- taking control a compare-and-set.
CREATE TABLE computer_takeovers (
    id           TEXT PRIMARY KEY,
    computer_id  TEXT NOT NULL REFERENCES computers(id) ON DELETE CASCADE,
    requested_by TEXT NOT NULL,
    delivery_id  TEXT NOT NULL DEFAULT '',
    tab          TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL DEFAULT '',
    actor        TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL,
    outcome      TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    started_at   TEXT,
    ended_at     TEXT
);
CREATE UNIQUE INDEX computer_takeovers_open ON computer_takeovers(computer_id) WHERE status <> 'ended';
CREATE INDEX computer_takeovers_computer ON computer_takeovers(computer_id, created_at);

-- The computer profile a bot's computer is built from; empty: no computer.
ALTER TABLE bots ADD COLUMN computer TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE bots DROP COLUMN computer;
DROP INDEX computer_takeovers_computer;
DROP INDEX computer_takeovers_open;
DROP TABLE computer_takeovers;
DROP TABLE computers;
