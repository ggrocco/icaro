-- +goose Up
-- Commit checks (ADR 0061).
--
-- run_checks holds one row per check a run reports: the run's own (step_id
-- '') and one per step its workflow's checks block lists, idx being the
-- block's entry. name and target_json are rendered once, when the run is
-- first seen. state is the last state the provider accepted ('' before
-- the first); off_reason, when set, says why the check reports nothing.
-- error and failing_since describe the last failed report, until one
-- succeeds. Rows go with their run.
CREATE TABLE run_checks (
    run_id        TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    idx           INTEGER NOT NULL,
    step_id       TEXT NOT NULL DEFAULT '',
    integration   TEXT NOT NULL,
    reporter      TEXT NOT NULL,
    name          TEXT NOT NULL,
    target_json   TEXT NOT NULL DEFAULT '{}',
    external_id   TEXT NOT NULL,
    check_id      TEXT NOT NULL DEFAULT '',
    state         TEXT NOT NULL DEFAULT '',
    off_reason    TEXT NOT NULL DEFAULT '',
    error         TEXT NOT NULL DEFAULT '',
    failing_since TEXT,
    attempts      INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL,
    PRIMARY KEY (run_id, idx, step_id)
);
CREATE INDEX run_checks_state ON run_checks (state, off_reason);

-- +goose Down
DROP TABLE run_checks;
