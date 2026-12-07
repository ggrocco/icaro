-- +goose Up
-- A bot's inbox (ADR 0052). A thread is one CLI conversation of a bot:
-- every bot has one main thread, which never closes, and task threads a
-- person, another bot or a workflow opens. A message is text posted to a
-- thread (role in) or a bot's reply (role reply), with the origin that
-- decides its authority. A delivery is one inbound message the bot must
-- act on; deliveries of one thread run one turn at a time, and the
-- queued ones of one origin are merged into the thread's next turn,
-- which then shares their turn_id. parent/root/depth are the delegation
-- lineage: a person's or a workflow's delivery is its own root.
CREATE TABLE bot_threads (
    id               TEXT PRIMARY KEY,
    bot_id           TEXT NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    kind             TEXT NOT NULL,
    title            TEXT NOT NULL DEFAULT '',
    thread_key       TEXT NOT NULL DEFAULT '',
    opened_by_kind   TEXT NOT NULL DEFAULT '',
    opened_by_ref    TEXT NOT NULL DEFAULT '',
    conversation_id  TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL,
    created_at       TEXT NOT NULL,
    last_activity_at TEXT NOT NULL
);
CREATE UNIQUE INDEX bot_threads_main ON bot_threads(bot_id) WHERE kind = 'main';
CREATE UNIQUE INDEX bot_threads_key ON bot_threads(bot_id, thread_key) WHERE thread_key <> '' AND status = 'open';
CREATE INDEX bot_threads_bot ON bot_threads(bot_id, status, last_activity_at);

CREATE TABLE bot_messages (
    id               TEXT PRIMARY KEY,
    bot_id           TEXT NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    thread_id        TEXT NOT NULL REFERENCES bot_threads(id) ON DELETE CASCADE,
    role             TEXT NOT NULL,
    body             TEXT NOT NULL,
    attachments_json TEXT NOT NULL DEFAULT '[]',
    reply_to         TEXT NOT NULL DEFAULT '',
    origin_kind      TEXT NOT NULL,
    origin_ref       TEXT NOT NULL DEFAULT '',
    actor            TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL
);
CREATE INDEX bot_messages_thread ON bot_messages(thread_id, created_at);

CREATE TABLE bot_deliveries (
    id                 TEXT PRIMARY KEY,
    message_id         TEXT NOT NULL REFERENCES bot_messages(id) ON DELETE CASCADE,
    bot_id             TEXT NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    thread_id          TEXT NOT NULL REFERENCES bot_threads(id) ON DELETE CASCADE,
    status             TEXT NOT NULL,
    error              TEXT NOT NULL DEFAULT '',
    reply_message_id   TEXT NOT NULL DEFAULT '',
    turn_id            TEXT NOT NULL DEFAULT '',
    parent_delivery_id TEXT NOT NULL DEFAULT '',
    root_delivery_id   TEXT NOT NULL DEFAULT '',
    depth              INTEGER NOT NULL DEFAULT 0,
    created_at         TEXT NOT NULL,
    claimed_at         TEXT,
    started_at         TEXT,
    finished_at        TEXT
);
CREATE INDEX bot_deliveries_bot ON bot_deliveries(bot_id, status, created_at);
CREATE INDEX bot_deliveries_thread ON bot_deliveries(thread_id, status);
CREATE INDEX bot_deliveries_turn ON bot_deliveries(turn_id);

-- Bots created before this migration get their main thread.
INSERT INTO bot_threads (id, bot_id, kind, title, status, created_at, last_activity_at)
SELECT 't_' || id, id, 'main', 'Main', 'open', created_at, created_at FROM bots;

-- +goose Down
DROP TABLE bot_deliveries;
DROP TABLE bot_messages;
DROP TABLE bot_threads;
