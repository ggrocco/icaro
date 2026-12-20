-- +goose Up
-- Software factory (ADR 0062, Phase 27). concurrency_key scopes a
-- workflow's concurrency policy and its runs_per_key cap to the runs
-- whose rendered key is equal ('' is the whole workflow); the index
-- serves both checks. recoveries_json lists a step run's recoveries:
-- the agent turns that decided whether a failed step is retried.
ALTER TABLE runs ADD COLUMN concurrency_key TEXT NOT NULL DEFAULT '';
CREATE INDEX runs_concurrency_key ON runs (workflow_id, concurrency_key, created_at);
ALTER TABLE step_runs ADD COLUMN recoveries_json TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE step_runs DROP COLUMN recoveries_json;
DROP INDEX runs_concurrency_key;
ALTER TABLE runs DROP COLUMN concurrency_key;
