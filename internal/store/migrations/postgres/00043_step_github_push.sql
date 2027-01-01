-- +goose Up
-- Pushing from agent steps (ADR 0063 §7). A grant keeps the step's
-- rendered push list, which the relay checks every git push against. A
-- step with contents: write gets two tokens per repository: one for git
-- smart HTTP with its permissions (scope ''), and one for the REST API
-- minted without contents: write (scope 'api'), so the API cannot write
-- a branch the push list does not allow.
ALTER TABLE step_github_grants ADD COLUMN push TEXT NOT NULL DEFAULT '[]';
ALTER TABLE step_github_tokens ADD COLUMN scope TEXT NOT NULL DEFAULT '';
ALTER TABLE step_github_tokens DROP CONSTRAINT step_github_tokens_pkey;
ALTER TABLE step_github_tokens ADD PRIMARY KEY (grant_id, repository, scope);

-- +goose Down
DELETE FROM step_github_tokens WHERE scope <> '';
ALTER TABLE step_github_tokens DROP CONSTRAINT step_github_tokens_pkey;
ALTER TABLE step_github_tokens ADD PRIMARY KEY (grant_id, repository);
ALTER TABLE step_github_tokens DROP COLUMN scope;
ALTER TABLE step_github_grants DROP COLUMN push;
