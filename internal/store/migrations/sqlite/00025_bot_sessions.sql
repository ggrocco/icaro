-- +goose Up
-- A bot session (ADR 0051) runs one bot: bot_id names it, and is '' for
-- every other kind. A bot has at most one session row, which its
-- container stops and starts under; its home layer and workspace live in
-- the bot's directory, not in the row, so worktree_path stays ''.
ALTER TABLE sessions ADD COLUMN bot_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX sessions_bot ON sessions(bot_id) WHERE bot_id <> '';

-- +goose Down
DROP INDEX sessions_bot;
ALTER TABLE sessions DROP COLUMN bot_id;
