-- +goose Up
-- Bot steps (ADR 0052): the delivery a bot step posted, booked on its
-- step run in the transaction that posts it, and the idempotency key it
-- was posted under, so a restart in between finds the same delivery,
-- never a second one. The index serves the wake when a delivery ends.
ALTER TABLE step_runs ADD COLUMN bot_delivery_id TEXT NOT NULL DEFAULT '';
ALTER TABLE bot_deliveries ADD COLUMN idempotency_key TEXT;
CREATE UNIQUE INDEX bot_deliveries_idempotency_key ON bot_deliveries(idempotency_key);
CREATE INDEX step_runs_bot_delivery ON step_runs(bot_delivery_id) WHERE bot_delivery_id <> '';

-- +goose Down
DROP INDEX step_runs_bot_delivery;
DROP INDEX bot_deliveries_idempotency_key;
ALTER TABLE bot_deliveries DROP COLUMN idempotency_key;
ALTER TABLE step_runs DROP COLUMN bot_delivery_id;
