-- +goose Up
-- GitHub step access (ADR 0041). A grant is one attempt of an image step
-- with a github field: the hash of its capability token (the placeholder
-- in GITHUB_TOKEN), the repositories it may reach and the permissions its
-- installation tokens are minted with. The tokens the relay mints for it
-- are kept sealed with the daemon's master key, so they can be revoked
-- when the attempt ends, or on the next start after a crash; the plain
-- token is never stored.
CREATE TABLE step_github_grants (
    id           TEXT PRIMARY KEY,
    run_id       TEXT NOT NULL,
    step_id      TEXT NOT NULL,
    attempt      INTEGER NOT NULL,
    profile      TEXT NOT NULL,
    token_hash   TEXT NOT NULL,
    repositories TEXT NOT NULL,
    permissions  TEXT NOT NULL,
    installation INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT NOT NULL
);
CREATE INDEX step_github_grants_step ON step_github_grants(run_id, step_id);

CREATE TABLE step_github_tokens (
    grant_id   TEXT NOT NULL REFERENCES step_github_grants(id) ON DELETE CASCADE,
    repository TEXT NOT NULL,
    sealed     TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    PRIMARY KEY (grant_id, repository)
);

-- +goose Down
DROP TABLE step_github_tokens;
DROP TABLE step_github_grants;
