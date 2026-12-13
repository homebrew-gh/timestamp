-- +goose Up
-- TimeStamp v0.1 SQLite Schema (SCHEMA.md §4)
-- Connection-level PRAGMAs (journal_mode=WAL, foreign_keys=ON, synchronous=NORMAL)
-- are applied on open via the SQLite DSN rather than inside this transaction.

-- [db] Accounts.
CREATE TABLE users (
  id TEXT PRIMARY KEY,
  username TEXT NOT NULL UNIQUE,
  display_name TEXT NOT NULL,
  email TEXT UNIQUE CHECK (email IS NULL OR (email = lower(email) AND email LIKE '%_@_%')),
  email_verified_utc TEXT,
  email_reset_allowed INTEGER NOT NULL DEFAULT 1 CHECK (email_reset_allowed IN (0, 1)),
  password_hash TEXT,
  backup_age_recipient TEXT CHECK (backup_age_recipient IS NULL OR backup_age_recipient GLOB 'age1*'),
  backup_key_confirmed_utc TEXT,
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'unclaimed', 'disabled')),
  role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
  created_utc TEXT NOT NULL,
  CHECK (backup_age_recipient IS NULL OR backup_key_confirmed_utc IS NOT NULL)
);

-- [db] Nostr keys attached to accounts.
CREATE TABLE user_nostr_keys (
  pubkey TEXT PRIMARY KEY CHECK (length(pubkey) = 64 AND pubkey NOT GLOB '*[^0-9a-f]*'),
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  label TEXT NOT NULL,
  added_utc TEXT NOT NULL,
  last_used_utc TEXT
);

CREATE INDEX idx_user_nostr_keys_user ON user_nostr_keys (user_id);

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

-- [db] One-time Nostr sign-in challenges and signup tickets.
CREATE TABLE auth_challenges (
  challenge TEXT PRIMARY KEY,
  purpose TEXT NOT NULL CHECK (purpose IN ('sign_in', 'add_key', 'signup')),
  user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
  pubkey TEXT CHECK (pubkey IS NULL OR (length(pubkey) = 64 AND pubkey NOT GLOB '*[^0-9a-f]*')),
  invitation_id TEXT REFERENCES invitations(id) ON DELETE CASCADE,
  expires_utc TEXT NOT NULL,
  used_utc TEXT,
  CHECK (purpose <> 'add_key' OR user_id IS NOT NULL),
  CHECK (purpose <> 'signup' OR (pubkey IS NOT NULL AND invitation_id IS NOT NULL))
);

-- [db] Invitation-only account creation.
CREATE TABLE invitations (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  role TEXT NOT NULL DEFAULT 'contributor' CHECK (role IN ('owner', 'contributor', 'reader')),
  email TEXT CHECK (email IS NULL OR email = lower(email)),
  token_hash TEXT UNIQUE,
  nostr_pubkey TEXT CHECK (nostr_pubkey IS NULL OR (length(nostr_pubkey) = 64 AND nostr_pubkey NOT GLOB '*[^0-9a-f]*')),
  invited_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  expires_utc TEXT NOT NULL,
  accepted_utc TEXT,
  accepted_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  created_utc TEXT NOT NULL,
  CHECK ((email IS NOT NULL AND token_hash IS NOT NULL) OR nostr_pubkey IS NOT NULL)
);

-- [db] Hashed tokens.
CREATE TABLE auth_tokens (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  token_hash TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL CHECK (kind IN ('session', 'device_tv', 'mcp', 'api', 'peer_app', 'password_reset', 'email_verify')),
  label TEXT NOT NULL,
  archive_ids_json TEXT NOT NULL DEFAULT '["*"]',
  allowed_visibilities_json TEXT NOT NULL DEFAULT '["family","public"]',
  scopes_json TEXT NOT NULL DEFAULT '["read"]',
  signed_in_with_pubkey TEXT,
  expires_utc TEXT,
  last_used_utc TEXT,
  created_utc TEXT NOT NULL,
  CHECK (kind NOT IN ('mcp', 'peer_app') OR scopes_json NOT LIKE '%"write"%'),
  CHECK (kind NOT IN ('password_reset', 'email_verify') OR (scopes_json = '[]' AND expires_utc IS NOT NULL))
);

CREATE INDEX idx_auth_tokens_pubkey ON auth_tokens (signed_in_with_pubkey) WHERE signed_in_with_pubkey IS NOT NULL;

-- [db] TV/device pairing via RFC 8628.
CREATE TABLE device_pairings (
  user_code TEXT PRIMARY KEY,
  device_code_hash TEXT NOT NULL UNIQUE,
  interval_sec INTEGER NOT NULL DEFAULT 5,
  device_name TEXT NOT NULL,
  client_kind TEXT NOT NULL CHECK (client_kind IN ('appletv', 'roku', 'mobile', 'desktop')),
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'claimed', 'expired')),
  approved_user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
  issued_token_id TEXT REFERENCES auth_tokens(id) ON DELETE SET NULL,
  failed_polls INTEGER NOT NULL DEFAULT 0,
  expires_utc TEXT NOT NULL,
  created_utc TEXT NOT NULL
);

-- [disk: archive.json]
CREATE TABLE archives (
  id TEXT PRIMARY KEY,
  slug TEXT NOT NULL UNIQUE,
  title TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT 'family' CHECK (kind IN ('family', 'personal', 'research', 'case')),
  disk_dir TEXT NOT NULL,
  world_context_enabled INTEGER NOT NULL DEFAULT 1,
  created_utc TEXT NOT NULL
);

-- [disk: archive.json, by username]
CREATE TABLE archive_members (
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  role TEXT NOT NULL DEFAULT 'contributor' CHECK (role IN ('owner', 'contributor', 'reader')),
  PRIMARY KEY (archive_id, user_id)
);

-- [disk: entities.json / private/<username>/entities.json]
CREATE TABLE entities (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  kind TEXT NOT NULL DEFAULT 'person' CHECK (kind IN ('person', 'organization', 'place', 'project')),
  visibility TEXT NOT NULL DEFAULT 'archive' CHECK (visibility IN ('archive', 'private')),
  owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  name TEXT NOT NULL,
  short_name TEXT,
  birth_date_sort TEXT,
  birth_date_start TEXT,
  birth_date_end TEXT,
  birth_date_precision TEXT CHECK (birth_date_precision IN ('exact', 'month', 'season', 'year', 'range', 'approx', 'before', 'after')),
  birth_date_label TEXT,
  death_date_sort TEXT,
  death_date_start TEXT,
  death_date_end TEXT,
  death_date_precision TEXT CHECK (death_date_precision IN ('exact', 'month', 'season', 'year', 'range', 'approx', 'before', 'after')),
  death_date_label TEXT,
  linked_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  nostr_pubkey TEXT CHECK (nostr_pubkey IS NULL OR (length(nostr_pubkey) = 64 AND nostr_pubkey NOT GLOB '*[^0-9a-f]*')),
  notes TEXT,
  external_id TEXT,
  extensions_json TEXT NOT NULL DEFAULT '{}',
  created_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  drafted_by TEXT,
  created_utc TEXT NOT NULL,
  CHECK (visibility = 'archive' OR owner_user_id IS NOT NULL),
  CHECK ((birth_date_precision IS NULL) = (birth_date_sort IS NULL)),
  CHECK (birth_date_precision IS NULL
      OR (birth_date_precision = 'before' AND birth_date_start IS NULL AND birth_date_end IS NOT NULL)
      OR (birth_date_precision = 'after' AND birth_date_start IS NOT NULL AND birth_date_end IS NULL)
      OR (birth_date_precision NOT IN ('before', 'after') AND birth_date_start IS NOT NULL AND birth_date_end IS NOT NULL)),
  CHECK ((death_date_precision IS NULL) = (death_date_sort IS NULL)),
  CHECK (death_date_precision IS NULL
      OR (death_date_precision = 'before' AND death_date_start IS NULL AND death_date_end IS NOT NULL)
      OR (death_date_precision = 'after' AND death_date_start IS NOT NULL AND death_date_end IS NULL)
      OR (death_date_precision NOT IN ('before', 'after') AND death_date_start IS NOT NULL AND death_date_end IS NOT NULL))
);

CREATE UNIQUE INDEX idx_entities_external_id ON entities (archive_id, external_id) WHERE external_id IS NOT NULL;

-- [disk: same file as the more private of its two entities]
CREATE TABLE entity_links (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  from_entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  to_entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  relation TEXT NOT NULL,
  start_date TEXT,
  end_date TEXT,
  notes TEXT
);

-- [disk: entities.json]
CREATE TABLE entity_same_as (
  entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  same_as_entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  PRIMARY KEY (entity_id, same_as_entity_id),
  CHECK (entity_id < same_as_entity_id)
);

-- [disk: entities.json / private/<username>/entities.json]
CREATE TABLE shared_events (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  visibility TEXT NOT NULL DEFAULT 'archive' CHECK (visibility IN ('archive', 'private')),
  owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  title TEXT NOT NULL,
  date_sort TEXT NOT NULL,
  date_start TEXT NOT NULL,
  date_end TEXT NOT NULL,
  date_precision TEXT NOT NULL DEFAULT 'exact' CHECK (date_precision IN ('exact', 'month', 'season', 'year', 'range', 'approx')),
  summary TEXT,
  created_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  drafted_by TEXT,
  CHECK (visibility = 'archive' OR owner_user_id IS NOT NULL)
);

CREATE INDEX idx_shared_events_visibility ON shared_events (archive_id, visibility, owner_user_id);

-- [disk: entry.json + entry.state.json]
CREATE TABLE entries (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  author_entity_id TEXT REFERENCES entities(id) ON DELETE SET NULL,
  shared_event_id TEXT REFERENCES shared_events(id) ON DELETE SET NULL,
  entry_type TEXT NOT NULL CHECK (entry_type IN ('text', 'audio', 'video', 'photo')),
  provenance TEXT NOT NULL DEFAULT 'typed' CHECK (provenance IN ('typed', 'dictated', 'recorded', 'transcribed_letter', 'imported')),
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
  date_precision TEXT NOT NULL DEFAULT 'exact' CHECK (date_precision IN ('exact', 'month', 'season', 'year', 'range', 'approx')),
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

CREATE INDEX idx_entries_archive_timeline ON entries (archive_id, date_sort, id) WHERE deleted_utc IS NULL;
CREATE INDEX idx_entries_visibility ON entries (archive_id, visibility, owner_user_id) WHERE deleted_utc IS NULL;
CREATE INDEX idx_entries_shared_event ON entries (shared_event_id) WHERE shared_event_id IS NOT NULL;
CREATE INDEX idx_entries_shared_from ON entries (shared_from_entry_id) WHERE shared_from_entry_id IS NOT NULL;
CREATE UNIQUE INDEX idx_entries_external_id ON entries (archive_id, external_id) WHERE external_id IS NOT NULL AND deleted_utc IS NULL;
CREATE UNIQUE INDEX idx_entries_change_seq ON entries (archive_id, change_seq);

-- [db] Sync client removal feed.
CREATE TABLE entry_removals (
  change_seq INTEGER PRIMARY KEY,
  entry_id TEXT NOT NULL,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  was_visibility TEXT NOT NULL CHECK (was_visibility IN ('private', 'family', 'after_death', 'public')),
  reason TEXT NOT NULL CHECK (reason IN ('hard_delete', 'narrowed')),
  removed_utc TEXT NOT NULL
);

CREATE INDEX idx_entry_removals_archive ON entry_removals (archive_id, change_seq);

-- [disk: revisions/]
CREATE TABLE entry_revisions (
  id TEXT PRIMARY KEY,
  entry_id TEXT NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  version INTEGER NOT NULL,
  manifest_relpath TEXT NOT NULL,
  manifest_sha256 TEXT NOT NULL,
  ots_proof_relpath TEXT,
  created_utc TEXT NOT NULL,
  created_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  drafted_by TEXT,
  UNIQUE (entry_id, version)
);

-- [db] Unfinished and proposed work.
CREATE TABLE drafts (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  record_type TEXT NOT NULL CHECK (record_type IN ('entry', 'entity', 'shared_event', 'link')),
  target_id TEXT,
  base_revision INTEGER,
  content_json TEXT NOT NULL,
  content_encrypted INTEGER NOT NULL DEFAULT 0 CHECK (content_encrypted IN (0, 1)),
  upload_ids_json TEXT NOT NULL DEFAULT '[]',
  drafted_by TEXT CHECK (drafted_by IS NULL OR drafted_by GLOB 'agent:?*' OR drafted_by GLOB 'importer:?*'),
  drafted_by_token_id TEXT REFERENCES auth_tokens(id) ON DELETE SET NULL,
  note TEXT,
  created_utc TEXT NOT NULL,
  updated_utc TEXT NOT NULL,
  CHECK (record_type = 'entry' OR base_revision IS NULL),
  CHECK (record_type <> 'entry' OR (target_id IS NULL) = (base_revision IS NULL)),
  CHECK (record_type <> 'link' OR target_id IS NULL),
  CHECK (drafted_by IS NULL OR content_encrypted = 0)
);

CREATE INDEX idx_drafts_user ON drafts (user_id, archive_id, updated_utc);
CREATE UNIQUE INDEX idx_drafts_self_edit ON drafts (user_id, record_type, target_id)
  WHERE target_id IS NOT NULL AND drafted_by IS NULL;

-- [disk: entry.json]
CREATE TABLE entry_entities (
  entry_id TEXT NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  role TEXT NOT NULL DEFAULT 'mentioned',
  PRIMARY KEY (entry_id, entity_id, role)
);

-- [disk: entry.json / entities.json]
CREATE TABLE record_links (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  from_entry_id TEXT REFERENCES entries(id) ON DELETE CASCADE,
  from_entity_id TEXT REFERENCES entities(id) ON DELETE CASCADE,
  from_event_id TEXT REFERENCES shared_events(id) ON DELETE CASCADE,
  to_ref TEXT NOT NULL CHECK (to_ref GLOB '?*:?*:?*'),
  relation TEXT NOT NULL DEFAULT 'related',
  created_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  created_utc TEXT NOT NULL,
  CHECK ((from_entry_id IS NOT NULL) + (from_entity_id IS NOT NULL) + (from_event_id IS NOT NULL) = 1)
);

CREATE UNIQUE INDEX idx_record_links_unique ON record_links
  (coalesce(from_entry_id, ''), coalesce(from_entity_id, ''), coalesce(from_event_id, ''), to_ref, relation);
CREATE INDEX idx_record_links_to ON record_links (to_ref);

-- [db] Backlink notices from peer apps.
CREATE TABLE record_backlinks (
  to_ref TEXT NOT NULL CHECK (to_ref GLOB 'timestamp:?*:?*'),
  from_ref TEXT NOT NULL CHECK (from_ref GLOB '?*:?*:?*'),
  relation TEXT NOT NULL DEFAULT 'related',
  received_from_token_id TEXT REFERENCES auth_tokens(id) ON DELETE SET NULL,
  received_utc TEXT NOT NULL,
  PRIMARY KEY (to_ref, from_ref, relation)
);

-- [disk: entry.json + entry.state.json]
CREATE TABLE media_assets (
  id TEXT PRIMARY KEY,
  entry_id TEXT NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  role TEXT NOT NULL DEFAULT 'primary' CHECK (role IN ('primary', 'attachment')),
  origin TEXT NOT NULL DEFAULT 'local' CHECK (origin IN ('local', 'immich', 'nas', 'gdrive')),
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
  capture_note TEXT,
  CHECK ((origin = 'local' AND original_relpath IS NOT NULL AND external_ref IS NULL)
      OR (origin <> 'local' AND external_ref IS NOT NULL))
);

CREATE INDEX idx_media_entry ON media_assets (entry_id);

-- [disk: archives/<slug>/world/]
CREATE TABLE world_days (
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  utc_date TEXT NOT NULL,
  snapshot_relpath TEXT NOT NULL,
  updated_utc TEXT NOT NULL,
  PRIMARY KEY (archive_id, utc_date)
);

-- [disk: archive.json]
CREATE TABLE world_adapters (
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  adapter TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  config_json TEXT NOT NULL DEFAULT '{}',
  PRIMARY KEY (archive_id, adapter)
);

-- [disk: archives/<slug>/world/]
CREATE TABLE world_items (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  utc_date TEXT NOT NULL,
  item_time TEXT,
  adapter TEXT NOT NULL,
  edition TEXT,
  topic TEXT NOT NULL,
  headline TEXT NOT NULL,
  summary TEXT,
  ai_generated INTEGER NOT NULL DEFAULT 0,
  source_name TEXT NOT NULL,
  source_url TEXT,
  archive_url TEXT,
  provenance_json TEXT,
  FOREIGN KEY (archive_id, utc_date) REFERENCES world_days(archive_id, utc_date) ON DELETE CASCADE
);

-- [disk: entry.state.json]
CREATE TABLE entry_world_pins (
  entry_id TEXT NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  world_item_id TEXT NOT NULL REFERENCES world_items(id) ON DELETE CASCADE,
  pinned_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  created_utc TEXT NOT NULL,
  PRIMARY KEY (entry_id, world_item_id)
);

-- [db] Short-lived capture buffer.
CREATE TABLE world_staging (
  utc_date TEXT NOT NULL,
  adapter TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  fetched_utc TEXT NOT NULL,
  expires_utc TEXT NOT NULL,
  PRIMARY KEY (utc_date, adapter)
);

-- [disk: archives/<slug>/legacy.json]
CREATE TABLE legacy_config (
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  veto_window_days INTEGER NOT NULL DEFAULT 21 CHECK (veto_window_days BETWEEN 7 AND 90),
  required_approvals INTEGER NOT NULL DEFAULT 1 CHECK (required_approvals BETWEEN 1 AND 3),
  release_to_visibility TEXT NOT NULL DEFAULT 'family' CHECK (release_to_visibility IN ('family', 'public')),
  updated_utc TEXT NOT NULL,
  PRIMARY KEY (archive_id, user_id)
);

-- [disk: archives/<slug>/legacy.json]
CREATE TABLE legacy_stewards (
  archive_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  steward_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  PRIMARY KEY (archive_id, user_id, steward_user_id),
  FOREIGN KEY (archive_id, user_id) REFERENCES legacy_config(archive_id, user_id) ON DELETE CASCADE,
  CHECK (user_id <> steward_user_id)
);

-- [disk: archives/<slug>/legacy.json]
CREATE TABLE legacy_release_requests (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  target_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  requested_by_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  status TEXT NOT NULL DEFAULT 'awaiting_approvals'
    CHECK (status IN ('awaiting_approvals', 'pending_veto', 'paused', 'vetoed', 'released', 'withdrawn')),
  round INTEGER NOT NULL DEFAULT 1 CHECK (round IN (1, 2)),
  veto_window_ends_utc TEXT,
  paused_utc TEXT,
  pause_reason TEXT,
  remaining_veto_sec INTEGER,
  vetoed_utc TEXT,
  released_utc TEXT,
  created_utc TEXT NOT NULL
);

-- [disk: legacy.json]
CREATE TABLE legacy_release_approvals (
  request_id TEXT NOT NULL REFERENCES legacy_release_requests(id) ON DELETE CASCADE,
  round INTEGER NOT NULL DEFAULT 1 CHECK (round IN (1, 2)),
  steward_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  approved_utc TEXT NOT NULL,
  PRIMARY KEY (request_id, round, steward_user_id)
);

-- [db] Background jobs queue.
CREATE TABLE jobs (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  dedupe_key TEXT,
  payload_json TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
  attempts INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL DEFAULT 5,
  run_after_utc TEXT NOT NULL,
  leased_by TEXT,
  lease_expires_utc TEXT,
  last_error TEXT,
  created_utc TEXT NOT NULL
);

CREATE INDEX idx_jobs_queue ON jobs (status, run_after_utc);
CREATE UNIQUE INDEX idx_jobs_dedupe ON jobs (dedupe_key) WHERE dedupe_key IS NOT NULL AND status IN ('queued', 'running');

-- [db] Encrypted external credentials.
CREATE TABLE credentials (
  id TEXT PRIMARY KEY,
  owner_user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
  archive_id TEXT REFERENCES archives(id) ON DELETE CASCADE,
  adapter TEXT,
  kind TEXT NOT NULL,
  label TEXT NOT NULL,
  secret_encrypted BLOB NOT NULL,
  created_utc TEXT NOT NULL,
  last_used_utc TEXT,
  CHECK (adapter IS NULL OR archive_id IS NOT NULL)
);

CREATE UNIQUE INDEX idx_credentials_adapter ON credentials (archive_id, adapter) WHERE adapter IS NOT NULL;

-- [db] Verified notification channels.
CREATE TABLE notification_channels (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('email', 'nostr_dm', 'shoutrrr', 'webhook')),
  label TEXT NOT NULL,
  config_json TEXT NOT NULL,
  events_json TEXT NOT NULL DEFAULT '["legacy","backup_failure"]',
  enabled INTEGER NOT NULL DEFAULT 1,
  verified_utc TEXT,
  last_success_utc TEXT,
  last_error TEXT,
  created_utc TEXT NOT NULL
);

CREATE INDEX idx_notification_channels_user ON notification_channels (user_id) WHERE enabled = 1;

-- [db] Server-wide metadata (change_seq, sync_epoch, removals_pruned_seq).
CREATE TABLE server_meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- [db] Per-user UI preferences (never touches canonical files).
CREATE TABLE user_preferences (
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  prefs_json TEXT NOT NULL DEFAULT '{}',
  updated_utc TEXT NOT NULL,
  PRIMARY KEY (user_id, archive_id)
);

-- [db] Archive-wide UI defaults (never touches canonical files).
CREATE TABLE archive_preferences (
  archive_id TEXT PRIMARY KEY REFERENCES archives(id) ON DELETE CASCADE,
  prefs_json TEXT NOT NULL DEFAULT '{}',
  updated_utc TEXT NOT NULL
);

-- [derived] Full-text search index.
CREATE VIRTUAL TABLE entries_fts USING fts5(
  entry_id UNINDEXED,
  archive_id UNINDEXED,
  title,
  body,
  caption,
  transcript_text,
  location_label,
  tags_text,
  world_text
);

-- +goose Down
DROP TABLE IF EXISTS entries_fts;
DROP TABLE IF EXISTS archive_preferences;
DROP TABLE IF EXISTS user_preferences;
DROP TABLE IF EXISTS server_meta;
DROP TABLE IF EXISTS notification_channels;
DROP TABLE IF EXISTS credentials;
DROP TABLE IF EXISTS jobs;
DROP TABLE IF EXISTS legacy_release_approvals;
DROP TABLE IF EXISTS legacy_release_requests;
DROP TABLE IF EXISTS legacy_stewards;
DROP TABLE IF EXISTS legacy_config;
DROP TABLE IF EXISTS world_staging;
DROP TABLE IF EXISTS entry_world_pins;
DROP TABLE IF EXISTS world_items;
DROP TABLE IF EXISTS world_adapters;
DROP TABLE IF EXISTS world_days;
DROP TABLE IF EXISTS media_assets;
DROP TABLE IF EXISTS record_backlinks;
DROP TABLE IF EXISTS record_links;
DROP TABLE IF EXISTS entry_entities;
DROP TABLE IF EXISTS drafts;
DROP TABLE IF EXISTS entry_revisions;
DROP TABLE IF EXISTS entry_removals;
DROP TABLE IF EXISTS entries;
DROP TABLE IF EXISTS shared_events;
DROP TABLE IF EXISTS entity_same_as;
DROP TABLE IF EXISTS entity_links;
DROP TABLE IF EXISTS entities;
DROP TABLE IF EXISTS archive_members;
DROP TABLE IF EXISTS archives;
DROP TABLE IF EXISTS device_pairings;
DROP TABLE IF EXISTS auth_tokens;
DROP TABLE IF EXISTS invitations;
DROP TABLE IF EXISTS auth_challenges;
DROP TRIGGER IF EXISTS trg_keep_one_signin_user;
DROP TRIGGER IF EXISTS trg_keep_one_signin_key;
DROP TABLE IF EXISTS user_nostr_keys;
DROP TABLE IF EXISTS users;
