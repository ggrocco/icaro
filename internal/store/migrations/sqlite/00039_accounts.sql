-- +goose Up
-- User accounts with passkeys, TOTP and recovery codes (ADR 0062).
--
-- users.handle is the WebAuthn user handle: random, base64url, never the
-- name. failed_logins counts consecutive failed sign-ins; locked_until
-- refuses sign-in until then.
CREATE TABLE users (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL UNIQUE,
    display_name  TEXT NOT NULL DEFAULT '',
    scope         TEXT NOT NULL,
    status        TEXT NOT NULL,
    handle        TEXT NOT NULL UNIQUE,
    failed_logins INTEGER NOT NULL DEFAULT 0,
    locked_until  TEXT,
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL,
    last_login_at TEXT
);

-- A user's passkeys. id is the credential ID in base64url; public_key the
-- COSE_Key as the authenticator sent it. sign_count moves by
-- compare-and-set, so two uses of one passkey cannot both succeed.
CREATE TABLE user_passkeys (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    public_key      BLOB NOT NULL,
    alg             INTEGER NOT NULL,
    sign_count      INTEGER NOT NULL DEFAULT 0,
    aaguid          TEXT NOT NULL DEFAULT '',
    backup_eligible INTEGER NOT NULL DEFAULT 0,
    backup_state    INTEGER NOT NULL DEFAULT 0,
    transports      TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    last_used_at    TEXT
);
CREATE INDEX user_passkeys_user ON user_passkeys(user_id);

-- A user's TOTP secret, sealed with the master key. last_step is the last
-- accepted time step: a code is accepted only for a later one.
CREATE TABLE user_totp (
    user_id    TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    secret_ct  BLOB NOT NULL,
    last_step  INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);

-- Single-use codes: enrollment links, socket-minted login codes and
-- recovery codes. id is the SHA-256 of the code; the plaintext is never
-- stored. Recovery codes do not expire.
CREATE TABLE user_codes (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,
    expires_at TEXT,
    created_at TEXT NOT NULL
);
CREATE INDEX user_codes_user ON user_codes(user_id, kind);

-- Ceremonies in progress: a WebAuthn challenge (and, for enrollment and
-- TOTP changes, the sealed pending secret in data), single use and short
-- lived. id is the SHA-256 of the flow token the browser holds.
CREATE TABLE auth_flows (
    id         TEXT PRIMARY KEY,
    kind       TEXT NOT NULL,
    user_id    TEXT,
    challenge  BLOB NOT NULL,
    data       BLOB,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX auth_flows_expires ON auth_flows(expires_at);

-- A browser session opened by an account records the user and the method.
ALTER TABLE ui_sessions ADD COLUMN user_id TEXT;
ALTER TABLE ui_sessions ADD COLUMN method TEXT NOT NULL DEFAULT '';
CREATE INDEX ui_sessions_user ON ui_sessions(user_id);

-- +goose Down
DROP INDEX ui_sessions_user;
ALTER TABLE ui_sessions DROP COLUMN method;
ALTER TABLE ui_sessions DROP COLUMN user_id;
DROP TABLE auth_flows;
DROP TABLE user_codes;
DROP TABLE user_totp;
DROP TABLE user_passkeys;
DROP TABLE users;
