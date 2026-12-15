-- +goose Up
-- [db] tus uploads in progress. Never rebuilt from disk; staging files without a row are cleaned up.
CREATE TABLE uploads (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  owner_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  filename TEXT NOT NULL DEFAULT '',
  mime TEXT NOT NULL DEFAULT 'application/octet-stream',
  detected_mime TEXT NOT NULL DEFAULT 'application/octet-stream',
  expected_bytes INTEGER NOT NULL,
  received_bytes INTEGER NOT NULL DEFAULT 0,
  sha256 TEXT,
  status TEXT NOT NULL DEFAULT 'uploading' CHECK (status IN ('uploading', 'complete', 'attached', 'expired')),
  relpath TEXT NOT NULL,
  created_utc TEXT NOT NULL,
  updated_utc TEXT NOT NULL,
  expires_utc TEXT NOT NULL
);

CREATE INDEX idx_uploads_owner ON uploads (archive_id, owner_user_id, status);
CREATE INDEX idx_uploads_expires ON uploads (status, expires_utc);

-- [db] Extend auth_challenges purposes for password reset and email verification.
CREATE TABLE auth_challenges_p2 (
  challenge TEXT PRIMARY KEY,
  purpose TEXT NOT NULL CHECK (purpose IN ('sign_in', 'add_key', 'signup', 'step_up', 'password_reset', 'email_verify')),
  user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
  pubkey TEXT CHECK (pubkey IS NULL OR (length(pubkey) = 64 AND pubkey NOT GLOB '*[^0-9a-f]*')),
  invitation_id TEXT REFERENCES invitations(id) ON DELETE CASCADE,
  expires_utc TEXT NOT NULL,
  used_utc TEXT,
  CHECK (purpose NOT IN ('add_key', 'step_up', 'password_reset', 'email_verify') OR user_id IS NOT NULL),
  CHECK (purpose <> 'signup' OR (pubkey IS NOT NULL AND invitation_id IS NOT NULL))
);

INSERT INTO auth_challenges_p2 (challenge, purpose, user_id, pubkey, invitation_id, expires_utc, used_utc)
SELECT challenge, purpose, user_id, pubkey, invitation_id, expires_utc, used_utc
FROM auth_challenges;

DROP TABLE auth_challenges;
ALTER TABLE auth_challenges_p2 RENAME TO auth_challenges;

-- +goose Down
CREATE TABLE auth_challenges_v4 (
  challenge TEXT PRIMARY KEY,
  purpose TEXT NOT NULL CHECK (purpose IN ('sign_in', 'add_key', 'signup', 'step_up')),
  user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
  pubkey TEXT CHECK (pubkey IS NULL OR (length(pubkey) = 64 AND pubkey NOT GLOB '*[^0-9a-f]*')),
  invitation_id TEXT REFERENCES invitations(id) ON DELETE CASCADE,
  expires_utc TEXT NOT NULL,
  used_utc TEXT,
  CHECK (purpose NOT IN ('add_key', 'step_up') OR user_id IS NOT NULL),
  CHECK (purpose <> 'signup' OR (pubkey IS NOT NULL AND invitation_id IS NOT NULL))
);

INSERT INTO auth_challenges_v4 (challenge, purpose, user_id, pubkey, invitation_id, expires_utc, used_utc)
SELECT challenge, purpose, user_id, pubkey, invitation_id, expires_utc, used_utc
FROM auth_challenges
WHERE purpose IN ('sign_in', 'add_key', 'signup', 'step_up');

DROP TABLE auth_challenges;
ALTER TABLE auth_challenges_v4 RENAME TO auth_challenges;

DROP INDEX IF EXISTS idx_uploads_expires;
DROP INDEX IF EXISTS idx_uploads_owner;
DROP TABLE IF EXISTS uploads;
