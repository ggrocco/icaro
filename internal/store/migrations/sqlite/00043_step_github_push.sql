-- +goose Up
-- Pushing from agent steps (ADR 0063 §7). A grant keeps the step's
-- rendered push list, which the relay checks every git push against. A
-- step with contents: write gets two tokens per repository: one for git
-- smart HTTP with its permissions (scope ''), and one for the REST API
-- minted without contents: write (scope 'api'), so the API cannot write
-- a branch the push list does not allow.
ALTER TABLE step_github_grants ADD COLUMN push TEXT NOT NULL DEFAULT '[]';

CREATE TABLE step_github_tokens_new (
    grant_id   TEXT NOT NULL REFERENCES step_github_grants(id) ON DELETE CASCADE,
    repository TEXT NOT NULL,
    scope      TEXT NOT NULL DEFAULT '',
    sealed     TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    PRIMARY KEY (grant_id, repository, scope)
);
INSERT INTO step_github_tokens_new (grant_id, repository, scope, sealed, expires_at)
    SELECT grant_id, repository, '', sealed, expires_at FROM step_github_tokens;
DROP TABLE step_github_tokens;
ALTER TABLE step_github_tokens_new RENAME TO step_github_tokens;

-- +goose Down
CREATE TABLE step_github_tokens_old (
    grant_id   TEXT NOT NULL REFERENCES step_github_grants(id) ON DELETE CASCADE,
    repository TEXT NOT NULL,
    sealed     TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    PRIMARY KEY (grant_id, repository)
);
INSERT INTO step_github_tokens_old (grant_id, repository, sealed, expires_at)
    SELECT grant_id, repository, sealed, expires_at FROM step_github_tokens WHERE scope = '';
DROP TABLE step_github_tokens;
ALTER TABLE step_github_tokens_old RENAME TO step_github_tokens;
ALTER TABLE step_github_grants DROP COLUMN push;
