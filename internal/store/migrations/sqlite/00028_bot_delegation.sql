-- +goose Up
-- Delegation between bots (ADR 0052): a send_message counts the
-- deliveries its chain made, looking them up by root.
CREATE INDEX bot_deliveries_root ON bot_deliveries(root_delivery_id);

-- +goose Down
DROP INDEX bot_deliveries_root;
