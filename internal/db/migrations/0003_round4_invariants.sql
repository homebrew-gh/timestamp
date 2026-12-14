-- +goose NO TRANSACTION
-- +goose Up
-- Round 4 invariants:
--   R3-N15: partial unique index on verified users.email so unverified rows never squat
--   R3-N1:  relax read-index CHECK constraints on entries & media_assets (Rule 9 read-only)
--   R2-A4:  include visibility in idx_entries_external_id so scoped tokens cannot probe own private/legacy entries
--   R3-N10: scope entities.external_id uniqueness per archive vs (archive, owner) for private

PRAGMA foreign_keys = OFF;
BEGIN IMMEDIATE;

-- 1. Rebuild users without inline UNIQUE on email; recreate trigger and partial unique index.
CREATE TABLE users_new (
  id TEXT PRIMARY KEY,
  username TEXT NOT NULL UNIQUE,
  display_name TEXT NOT NULL,
  email TEXT CHECK (email IS NULL OR (email = lower(email) AND email LIKE '%_@_%')),
  email_verified_utc TEXT,
  email_reset_allowed INTEGER NOT NULL DEFAULT 1 CHECK (email_reset_allowed IN (0, 1)),
  password_hash TEXT,
  backup_age_recipient TEXT CHECK (backup_age_recipient IS NULL OR backup_age_recipient GLOB 'age1*'),
  backup_key_confirmed_utc TEXT,
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'unclaimed', 'disabled')),
  role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
  created_utc TEXT NOT NULL,
  pending_email TEXT,
  CHECK (backup_age_recipient IS NULL OR backup_key_confirmed_utc IS NOT NULL)
);

INSERT INTO users_new (
  id, username, display_name, email, email_verified_utc, email_reset_allowed,
  password_hash, backup_age_recipient, backup_key_confirmed_utc, status, role, created_utc, pending_email
)
SELECT
  id, username, display_name, email, email_verified_utc, email_reset_allowed,
  password_hash, backup_age_recipient, backup_key_confirmed_utc, status, role, created_utc, pending_email
FROM users;

DROP TRIGGER IF EXISTS trg_keep_one_signin_key;
DROP TRIGGER IF EXISTS trg_keep_one_signin_user;
DROP TABLE users;
ALTER TABLE users_new RENAME TO users;

-- +goose StatementBegin
CREATE TRIGGER trg_keep_one_signin_key BEFORE DELETE ON user_nostr_keys
WHEN (SELECT status FROM users WHERE id = OLD.user_id) = 'active'
 AND (SELECT password_hash FROM users WHERE id = OLD.user_id) IS NULL
 AND (SELECT count(*) FROM user_nostr_keys WHERE user_id = OLD.user_id) = 1
BEGIN
  SELECT RAISE(ABORT, 'an active account needs a password or at least one Nostr key');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER trg_keep_one_signin_user BEFORE UPDATE OF password_hash, status ON users
WHEN NEW.password_hash IS NULL AND NEW.status = 'active'
 AND NOT EXISTS (SELECT 1 FROM user_nostr_keys WHERE user_id = NEW.id)
BEGIN
  SELECT RAISE(ABORT, 'an active account needs a password or at least one Nostr key');
END;
-- +goose StatementEnd

CREATE UNIQUE INDEX idx_users_verified_email
    ON users (email)
 WHERE email IS NOT NULL AND email_verified_utc IS NOT NULL;

-- 2. Rebuild entries relaxing entry_type / provenance / date_precision CHECKs for Rule 9 read-only indexing.
CREATE TABLE entries_new (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  author_entity_id TEXT REFERENCES entities(id) ON DELETE SET NULL,
  shared_event_id TEXT REFERENCES shared_events(id) ON DELETE SET NULL,
  entry_type TEXT NOT NULL,
  provenance TEXT NOT NULL DEFAULT 'typed',
  visibility TEXT NOT NULL DEFAULT 'private' CHECK (visibility IN ('private', 'family', 'after_death', 'public')),
  shared_from_entry_id TEXT REFERENCES entries(id) ON DELETE SET NULL,
  shared_from_sha256 TEXT,
  unlock_at_utc TEXT,
  encryption_mode TEXT NOT NULL DEFAULT 'none' CHECK (encryption_mode IN ('none', 'age-scrypt-v1')),
  encrypted_payload_relpath TEXT,
  recorded_utc TEXT NOT NULL,
  recorded_timezone TEXT NOT NULL,
  date_sort TEXT NOT NULL,
  date_start TEXT NOT NULL,
  date_end TEXT NOT NULL,
  date_precision TEXT NOT NULL DEFAULT 'exact',
  date_timezone TEXT NOT NULL,
  date_display_label TEXT,
  title TEXT,
  body TEXT,
  caption TEXT,
  location_label TEXT,
  location_lat REAL,
  location_lon REAL,
  tags_json TEXT,
  sources_json TEXT,
  ots_status TEXT NOT NULL DEFAULT 'none' CHECK (ots_status IN ('none', 'pending', 'verified', 'failed')),
  ots_btc_block INTEGER,
  ots_verified_utc TEXT,
  external_id TEXT,
  extensions_json TEXT NOT NULL DEFAULT '{}',
  manifest_relpath TEXT NOT NULL,
  manifest_sha256 TEXT NOT NULL,
  current_revision INTEGER NOT NULL DEFAULT 1,
  deleted_utc TEXT,
  change_seq INTEGER NOT NULL,
  CHECK (encryption_mode = 'none' OR encrypted_payload_relpath IS NOT NULL)
);

INSERT INTO entries_new (
  id, archive_id, owner_user_id, author_entity_id, shared_event_id,
  entry_type, provenance, visibility, shared_from_entry_id, shared_from_sha256,
  unlock_at_utc, encryption_mode, encrypted_payload_relpath,
  recorded_utc, recorded_timezone, date_sort, date_start, date_end,
  date_precision, date_timezone, date_display_label,
  title, body, caption, location_label, location_lat, location_lon,
  tags_json, sources_json, ots_status, ots_btc_block, ots_verified_utc,
  external_id, extensions_json, manifest_relpath, manifest_sha256,
  current_revision, deleted_utc, change_seq
)
SELECT
  id, archive_id, owner_user_id, author_entity_id, shared_event_id,
  entry_type, provenance, visibility, shared_from_entry_id, shared_from_sha256,
  unlock_at_utc, encryption_mode, encrypted_payload_relpath,
  recorded_utc, recorded_timezone, date_sort, date_start, date_end,
  date_precision, date_timezone, date_display_label,
  title, body, caption, location_label, location_lat, location_lon,
  tags_json, sources_json, ots_status, ots_btc_block, ots_verified_utc,
  external_id, extensions_json, manifest_relpath, manifest_sha256,
  current_revision, deleted_utc, change_seq
FROM entries;

DROP TABLE entries;
ALTER TABLE entries_new RENAME TO entries;

CREATE INDEX idx_entries_archive_timeline ON entries (archive_id, date_sort, id) WHERE deleted_utc IS NULL;
CREATE INDEX idx_entries_visibility ON entries (archive_id, visibility, owner_user_id) WHERE deleted_utc IS NULL;
CREATE INDEX idx_entries_shared_event ON entries (shared_event_id) WHERE shared_event_id IS NOT NULL;
CREATE INDEX idx_entries_shared_from ON entries (shared_from_entry_id) WHERE shared_from_entry_id IS NOT NULL;
CREATE UNIQUE INDEX idx_entries_external_id
    ON entries (archive_id, owner_user_id, visibility, external_id)
 WHERE external_id IS NOT NULL AND deleted_utc IS NULL;
CREATE UNIQUE INDEX idx_entries_change_seq ON entries (archive_id, change_seq);

-- 3. Rebuild media_assets relaxing role/origin/relpath CHECKs so legacy & future read-only shapes index cleanly.
CREATE TABLE media_assets_new (
  id TEXT PRIMARY KEY,
  entry_id TEXT NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  role TEXT NOT NULL DEFAULT 'primary',
  origin TEXT NOT NULL DEFAULT 'local',
  external_ref TEXT,
  original_relpath TEXT,
  proxy_relpath TEXT,
  thumb_400_relpath TEXT,
  thumb_1080_relpath TEXT,
  words_relpath TEXT,
  vtt_relpath TEXT,
  transcript_status TEXT NOT NULL DEFAULT 'none' CHECK (transcript_status IN ('none', 'pending', 'ready', 'failed', 'skipped_encrypted')),
  transcript_model TEXT,
  transcript_text TEXT,
  mime TEXT NOT NULL,
  bytes INTEGER NOT NULL,
  sha256 TEXT NOT NULL,
  duration_sec REAL,
  width INTEGER,
  height INTEGER,
  capture_note TEXT
);

INSERT INTO media_assets_new (
  id, entry_id, role, origin, external_ref, original_relpath,
  proxy_relpath, thumb_400_relpath, thumb_1080_relpath, words_relpath, vtt_relpath,
  transcript_status, transcript_model, transcript_text, mime, bytes, sha256,
  duration_sec, width, height, capture_note
)
SELECT
  id, entry_id, role, origin, external_ref, original_relpath,
  proxy_relpath, thumb_400_relpath, thumb_1080_relpath, words_relpath, vtt_relpath,
  transcript_status, transcript_model, transcript_text, mime, bytes, sha256,
  duration_sec, width, height, capture_note
FROM media_assets;

DROP TABLE media_assets;
ALTER TABLE media_assets_new RENAME TO media_assets;
CREATE INDEX idx_media_entry ON media_assets (entry_id);

-- 4. Scope entities.external_id uniqueness per visibility + owner/creator (Rule 10 / R3-N10).
DROP INDEX IF EXISTS idx_entities_external_id;
CREATE UNIQUE INDEX idx_entities_external_id
    ON entities (archive_id, visibility, COALESCE(owner_user_id, created_by_user_id, ''), external_id)
 WHERE external_id IS NOT NULL;

COMMIT;
PRAGMA foreign_keys = ON;

-- +goose Down
PRAGMA foreign_keys = OFF;
BEGIN IMMEDIATE;

DROP INDEX IF EXISTS idx_entities_external_id;
CREATE UNIQUE INDEX idx_entities_external_id ON entities (archive_id, external_id) WHERE external_id IS NOT NULL;

DROP INDEX IF EXISTS idx_entries_external_id;
CREATE UNIQUE INDEX idx_entries_external_id
    ON entries (archive_id, owner_user_id, external_id)
 WHERE external_id IS NOT NULL AND deleted_utc IS NULL;

DROP INDEX IF EXISTS idx_users_verified_email;

COMMIT;
PRAGMA foreign_keys = ON;
