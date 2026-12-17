-- +goose Up
-- A delivery that left `waiting` (ADR 0052, ADR 0056) goes back to queued
-- with a resume message as its prompt, which the daemon wrote: its turn is
-- never a replay of the turn that asked for a person. Its callers are
-- answered, and its workflow step woken, when it ends.
ALTER TABLE bot_deliveries ADD COLUMN resume_message_id TEXT NOT NULL DEFAULT '';
-- A turn's end looks up the takeovers its deliveries asked for.
CREATE INDEX computer_takeovers_delivery ON computer_takeovers(delivery_id);

-- +goose Down
DROP INDEX computer_takeovers_delivery;
ALTER TABLE bot_deliveries DROP COLUMN resume_message_id;
