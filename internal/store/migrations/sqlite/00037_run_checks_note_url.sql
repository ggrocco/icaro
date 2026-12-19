-- +goose Up
-- GitHub check runs (ADR 0061, Phase 26 Part B). note says what the
-- reporter chose for a check, such as reporting commit statuses because
-- check runs need the GitHub App; url is the check's page on the
-- provider, from the reporter's link output.
ALTER TABLE run_checks ADD COLUMN note TEXT NOT NULL DEFAULT '';
ALTER TABLE run_checks ADD COLUMN url TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE run_checks DROP COLUMN url;
ALTER TABLE run_checks DROP COLUMN note;
