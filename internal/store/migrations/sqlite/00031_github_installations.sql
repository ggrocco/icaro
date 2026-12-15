-- +goose Up
-- GitHub App installations the daemon has heard about (ADR 0041).
--
-- One row per installation id, kept current by the github integration's
-- installation and installation_repositories events. suspended and removed
-- are 0 or 1; a removed installation keeps its row so the doctor and the
-- status page can say what happened to it.
CREATE TABLE github_installations (
    id                   INTEGER PRIMARY KEY,
    account              TEXT NOT NULL DEFAULT '',
    target_type          TEXT NOT NULL DEFAULT '',
    repository_selection TEXT NOT NULL DEFAULT '',
    suspended            INTEGER NOT NULL DEFAULT 0,
    removed              INTEGER NOT NULL DEFAULT 0,
    updated_at           TEXT NOT NULL
);

-- +goose Down
DROP TABLE github_installations;
