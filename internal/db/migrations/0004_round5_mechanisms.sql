-- +goose Up
-- Round 5 (SCHEMA.md §4, §6, §8 Security mechanisms):
--   1. trusted_devices table + auth_tokens.trusted_device_id
--   2. auth_challenges.purpose += 'step_up'
--   3. entries: read_only flag, relaxed encryption_mode/ots_status CHECKs, 3-column idx_entries_external_id
--   4. entities & shared_events: relaxed CHECKs for Rule 1/R4-S2 + dual archive/private idx_entities_external_id
--   5. entity_links: visibility + owner_user_id columns (Rule 11/R4-P3)

-- 1. Trusted devices (§8, Security mechanisms, 2).
CREATE TABLE IF NOT EXISTS trusted_devices (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  token_hash TEXT NOT NULL UNIQUE,
  label TEXT NOT NULL,
  failed_attempts INTEGER NOT NULL DEFAULT 0,
  window_start_utc TEXT,
  created_utc TEXT NOT NULL,
  last_used_utc TEXT NOT NULL,
  expires_utc TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_trusted_devices_user ON trusted_devices (user_id, last_used_utc);

-- 2. Link sessions to trusted_devices.
ALTER TABLE auth_tokens ADD COLUMN trusted_device_id TEXT REFERENCES trusted_devices(id) ON DELETE SET NULL;

-- 3. Rebuild auth_challenges to allow purpose = 'step_up' (§8, Security mechanisms, 3).
CREATE TABLE auth_challenges_new (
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

INSERT INTO auth_challenges_new (challenge, purpose, user_id, pubkey, invitation_id, expires_utc, used_utc)
SELECT challenge, purpose, user_id, pubkey, invitation_id, expires_utc, used_utc
FROM auth_challenges;

DROP TABLE auth_challenges;
ALTER TABLE auth_challenges_new RENAME TO auth_challenges;

-- 4. Rebuild entries: read_only column, relaxed encryption/ots CHECKs, and 3-column idx_entries_external_id.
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
  encryption_mode TEXT NOT NULL DEFAULT 'none',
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
  ots_status TEXT NOT NULL DEFAULT 'none',
  ots_btc_block INTEGER,
  ots_verified_utc TEXT,
  external_id TEXT,
  extensions_json TEXT NOT NULL DEFAULT '{}',
  manifest_relpath TEXT NOT NULL,
  manifest_sha256 TEXT NOT NULL,
  current_revision INTEGER NOT NULL DEFAULT 1,
  read_only INTEGER NOT NULL DEFAULT 0 CHECK (read_only IN (0, 1)),
  deleted_utc TEXT,
  change_seq INTEGER NOT NULL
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
  current_revision, read_only, deleted_utc, change_seq
)
SELECT
  id, archive_id, owner_user_id, author_entity_id, shared_event_id,
  entry_type, provenance, visibility, shared_from_entry_id, shared_from_sha256,
  unlock_at_utc, encryption_mode, encrypted_payload_relpath,
  recorded_utc, recorded_timezone, date_sort, date_start, date_end,
  date_precision, date_timezone, date_display_label,
  title, body, caption, location_label, location_lat, location_lon,
  tags_json, sources_json, ots_status, ots_btc_block, ots_verified_utc,
  CASE
    WHEN external_id IS NOT NULL AND deleted_utc IS NULL AND EXISTS (
      SELECT 1 FROM entries e2
       WHERE e2.archive_id = entries.archive_id
         AND e2.owner_user_id = entries.owner_user_id
         AND e2.external_id = entries.external_id
         AND e2.deleted_utc IS NULL
         AND (e2.manifest_relpath < entries.manifest_relpath
              OR (e2.manifest_relpath = entries.manifest_relpath AND e2.id < entries.id))
    ) THEN NULL
    ELSE external_id
  END,
  extensions_json, manifest_relpath, manifest_sha256,
  current_revision, 0, deleted_utc, change_seq
FROM entries;

DROP TABLE entries;
ALTER TABLE entries_new RENAME TO entries;

CREATE INDEX idx_entries_archive_timeline ON entries (archive_id, date_sort, id) WHERE deleted_utc IS NULL;
CREATE INDEX idx_entries_visibility ON entries (archive_id, visibility, owner_user_id) WHERE deleted_utc IS NULL;
CREATE INDEX idx_entries_shared_event ON entries (shared_event_id) WHERE shared_event_id IS NOT NULL;
CREATE INDEX idx_entries_shared_from ON entries (shared_from_entry_id) WHERE shared_from_entry_id IS NOT NULL;
CREATE UNIQUE INDEX idx_entries_external_id
    ON entries (archive_id, owner_user_id, external_id)
 WHERE external_id IS NOT NULL AND deleted_utc IS NULL;
CREATE UNIQUE INDEX idx_entries_change_seq ON entries (archive_id, change_seq);

-- 5. Rebuild entities: relax CHECKs for future/read-only catalog values (R4-S2) and split external_id indexes (R4-S6b).
CREATE TABLE entities_new (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  kind TEXT NOT NULL DEFAULT 'person',
  visibility TEXT NOT NULL DEFAULT 'archive' CHECK (visibility IN ('archive', 'private')),
  owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  name TEXT NOT NULL,
  short_name TEXT,
  birth_date_sort TEXT,
  birth_date_start TEXT,
  birth_date_end TEXT,
  birth_date_precision TEXT,
  birth_date_label TEXT,
  death_date_sort TEXT,
  death_date_start TEXT,
  death_date_end TEXT,
  death_date_precision TEXT,
  death_date_label TEXT,
  linked_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  nostr_pubkey TEXT,
  notes TEXT,
  external_id TEXT,
  extensions_json TEXT NOT NULL DEFAULT '{}',
  created_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  drafted_by TEXT,
  created_utc TEXT NOT NULL,
  CHECK (visibility = 'archive' OR owner_user_id IS NOT NULL)
);

INSERT INTO entities_new (
  id, archive_id, kind, visibility, owner_user_id, name, short_name,
  birth_date_sort, birth_date_start, birth_date_end, birth_date_precision, birth_date_label,
  death_date_sort, death_date_start, death_date_end, death_date_precision, death_date_label,
  linked_user_id, nostr_pubkey, notes, external_id, extensions_json,
  created_by_user_id, drafted_by, created_utc
)
SELECT
  id, archive_id, kind, visibility, owner_user_id, name, short_name,
  birth_date_sort, birth_date_start, birth_date_end, birth_date_precision, birth_date_label,
  death_date_sort, death_date_start, death_date_end, death_date_precision, death_date_label,
  linked_user_id, nostr_pubkey, notes,
  CASE
    WHEN external_id IS NOT NULL AND visibility = 'archive' AND EXISTS (
      SELECT 1 FROM entities e2
       WHERE e2.archive_id = entities.archive_id
         AND e2.visibility = 'archive'
         AND e2.external_id = entities.external_id
         AND e2.id < entities.id
    ) THEN NULL
    WHEN external_id IS NOT NULL AND visibility = 'private' AND owner_user_id IS NOT NULL AND EXISTS (
      SELECT 1 FROM entities e2
       WHERE e2.archive_id = entities.archive_id
         AND e2.visibility = 'private'
         AND e2.owner_user_id = entities.owner_user_id
         AND e2.external_id = entities.external_id
         AND e2.id < entities.id
    ) THEN NULL
    ELSE external_id
  END,
  extensions_json,
  created_by_user_id, drafted_by, created_utc
FROM entities;

DROP TABLE entities;
ALTER TABLE entities_new RENAME TO entities;

CREATE UNIQUE INDEX idx_entities_external_id_archive
    ON entities (archive_id, external_id)
 WHERE external_id IS NOT NULL AND visibility = 'archive';
CREATE UNIQUE INDEX idx_entities_external_id_private
    ON entities (archive_id, owner_user_id, external_id)
 WHERE external_id IS NOT NULL AND visibility = 'private';

-- 6. Rebuild shared_events: relax date_precision CHECK for future/read-only values (R4-S2).
CREATE TABLE shared_events_new (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  visibility TEXT NOT NULL DEFAULT 'archive' CHECK (visibility IN ('archive', 'private')),
  owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  title TEXT NOT NULL,
  date_sort TEXT NOT NULL,
  date_start TEXT NOT NULL,
  date_end TEXT NOT NULL,
  date_precision TEXT NOT NULL DEFAULT 'exact',
  summary TEXT,
  created_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  drafted_by TEXT,
  CHECK (visibility = 'archive' OR owner_user_id IS NOT NULL)
);

INSERT INTO shared_events_new (
  id, archive_id, visibility, owner_user_id, title,
  date_sort, date_start, date_end, date_precision, summary,
  created_by_user_id, drafted_by
)
SELECT
  id, archive_id, visibility, owner_user_id, title,
  date_sort, date_start, date_end, date_precision, summary,
  created_by_user_id, drafted_by
FROM shared_events;

DROP TABLE shared_events;
ALTER TABLE shared_events_new RENAME TO shared_events;

CREATE INDEX idx_shared_events_visibility ON shared_events (archive_id, visibility, owner_user_id);

-- 7. Add visibility + owner_user_id to entity_links (Rule 11 / R4-P3) and backfill links touching private entities.
ALTER TABLE entity_links ADD COLUMN visibility TEXT NOT NULL DEFAULT 'archive' CHECK (visibility IN ('archive', 'private'));
ALTER TABLE entity_links ADD COLUMN owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL;

UPDATE entity_links
   SET visibility = 'private',
       owner_user_id = COALESCE(
         (SELECT owner_user_id FROM entities WHERE id = entity_links.from_entity_id AND visibility = 'private'),
         (SELECT owner_user_id FROM entities WHERE id = entity_links.to_entity_id AND visibility = 'private')
       )
 WHERE EXISTS (
   SELECT 1 FROM entities e
    WHERE e.id IN (entity_links.from_entity_id, entity_links.to_entity_id) AND e.visibility = 'private'
 );

-- +goose Down
DROP INDEX IF EXISTS idx_trusted_devices_user;
DROP TABLE IF EXISTS trusted_devices;
