-- +goose Up
-- Why an approved gated call never produced its result (ADR 0035): the
-- run was refused when it was started, or the daemon restarted between
-- the decision and the start. An approval settles once, with a result
-- (the run id) or an error, never both.
ALTER TABLE chat_approvals ADD COLUMN error TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE chat_approvals DROP COLUMN error;
