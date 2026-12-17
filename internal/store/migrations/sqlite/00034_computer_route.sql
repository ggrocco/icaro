-- +goose Up
-- A coding session's computer reaches its own preview through one route in
-- its egress proxy (ADR 0053, settled question 2): the preview's address
-- as people open it, mapped to the preview's service. The route a running
-- computer started with is kept, so a changed preview restarts it.
ALTER TABLE computers ADD COLUMN route TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE computers DROP COLUMN route;
