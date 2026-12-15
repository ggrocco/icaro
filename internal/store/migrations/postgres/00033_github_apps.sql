-- +goose Up
-- The GitHub App configured for each GitHub host (ADR 0041, Phase 18
-- Part B).
--
-- One row per API host (api.github.com, or a GHES host), written when the
-- App Manifest flow creates an App or an existing App is checked with
-- GET /app. It holds only public facts about the App: its credentials stay
-- in the secret store. The slug gives the install link,
-- https://<web host>/apps/<slug>/installations/new.
CREATE TABLE github_apps (
    host       TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL,
    slug       TEXT NOT NULL DEFAULT '',
    owner      TEXT NOT NULL DEFAULT '',
    html_url   TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE github_apps;
