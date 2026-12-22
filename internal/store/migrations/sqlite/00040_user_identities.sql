-- +goose Up
-- Identities at OpenID providers linked to accounts (ADR 0063). An admin
-- links an account to a provider and an email; the first sign-in whose
-- ID token carries that verified email binds the provider's subject, and
-- later sign-ins match on the subject alone. email is stored lowercased.
CREATE TABLE user_identities (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider     TEXT NOT NULL,
    email        TEXT NOT NULL,
    subject      TEXT,
    created_at   TEXT NOT NULL,
    last_used_at TEXT
);
CREATE UNIQUE INDEX user_identities_user ON user_identities(user_id, provider);
CREATE UNIQUE INDEX user_identities_email ON user_identities(provider, email);
CREATE UNIQUE INDEX user_identities_subject ON user_identities(provider, subject);

-- +goose Down
DROP TABLE user_identities;
