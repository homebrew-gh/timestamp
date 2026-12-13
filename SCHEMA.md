# TimeStamp Backend Specification & Schema

Target stack: **Go** single binary + **SQLite (`WAL` + `FTS5`, via pure-Go `modernc.org/sqlite`)** + **self-describing plain files on disk** + **`/api/v1/...`** + **MCP (`stdio` / scoped HTTP)**.

Design rule: **Zero UI or presentation state lives in canonical archival files or core SQLite tables.** Any frontend (Recordist 3D, Heirloom Book, mobile PWA, desktop Wails app, Apple TV, Roku, or AI agents) consumes pure archival primitives and stores theme and display settings separately in `user_preferences` / `archive_preferences`.

---

## 0. Core Rules

These rules settle what is true when two copies disagree. Everything below follows from them.

1. **Disk is canonical for content; SQLite is an index.** Entries, media, entities, links, shared events, world snapshots, archive membership and legacy settings all live in plain files. SQLite can rebuild every content table from disk (`timestamp reindex`).
2. **Some state lives only in SQLite, and the database is backed up.** Accounts, password hashes, sessions, tokens, device pairings, jobs and display preferences are not written to the archive folders. The server writes a nightly `VACUUM INTO` copy to `/data/backups/`, and that folder is part of every backup. After a total database loss, accounts are recreated and reattached to archives by username from `archive.json`.
3. **A stamped file is never rewritten.** `entry.json` holds only what the author wrote plus hashes of original media. Anything that changes later (transcripts, proxies, thumbnails, proof status) lives in `entry.state.json` and SQLite, never in the stamped file.
4. **The manifest wins over the folder path.** An entry's `visibility` in `entry.json` is authoritative; its folder (`family/`, `private/`, `legacy/`) is placement derived from it. On startup the server reconciles any mismatch by moving the folder to match the manifest and logging it.
5. **Folder names are hints, not data.** Nothing parses meaning out of a folder name; every fact is inside the files.
6. **Deleting has two levels.** A normal delete sets `deleted_utc` and keeps the files (recoverable by an admin). A hard delete, which only the entry's owner can request, removes the entry folder and its media for good. Its proof files go with it; a proof without its file proves nothing, so nothing leaks.

---

## 1. Plain-Folder Layout on Disk

`timestamp.db` stays on local disk/SSD (never SMB/NFS). Media, canonical `entry.json` manifests, and `.ots` proofs live in plain directories so SQLite's content tables can be rebuilt from disk if the database file is ever lost.

```text
/data/
├── timestamp.db                     # Local SSD SQLite index (WAL + FTS5)
├── backups/
│   └── timestamp-2026-12-13.db      # Nightly VACUUM INTO copy (accounts, tokens, prefs live only in the DB)
├── staging/
│   └── world/                       # Nightly source-adapter captures (Citadel Wire Daily, weather, prices)
│       └── 2026-12-12/
│           ├── citadelwire.json
│           └── openmeteo.json       # Promoted to archives/<slug>/world/ only if an entry lands on that date
└── archives/
    └── <archive-slug>/              # e.g., "family", "sam-research", "case-2026"
        ├── archive.json             # Archive metadata, kind, members (by username + role), adapter settings
        ├── entities.json            # Entities, entity_links, same_as links, shared_events
        ├── legacy.json              # Per-person legacy settings + stewards (see §6)
        ├── README.md                # Self-describing layout guide for 50-year recovery
        ├── family/                  # Visibility: family | public (safe to export/sync together)
        │   └── 1969/
        │       └── 1969-07-20_0195a8b2-7c4e-7f10-9a3b-1c8d4e5f6a7b/
        │           ├── entry.json                 # Stamped, never rewritten (current revision)
        │           ├── entry.json.ots
        │           ├── entry.state.json           # Derived, rewritable: transcripts, proxies, proof status
        │           ├── revisions/
        │           │   ├── v1_2026-03-03T194210Z.json
        │           │   └── v1_2026-03-03T194210Z.json.ots
        │           └── media/
        │               └── 0195a8b3-1111-7000-8000-000000000001/
        │                   ├── original.flac      # Hashed into entry.json; never modified
        │                   ├── proxy.opus         # Derived (video: proxy.mp4, H.264/AAC)
        │                   ├── transcript.words.json
        │                   ├── captions.vtt
        │                   └── thumb_400.jpg      # Derived (video/photo only)
        ├── private/
        │   └── <username>/          # Strictly isolated; never included in family exports
        │       └── 2012/
        │           └── 2012-08-17_0195a8c4-…/
        │               ├── entry.json             # Plaintext envelope; content may be in payload.json.age
        │               ├── payload.json.age       # Only if opt-in encrypted (see §5)
        │               └── ...
        ├── legacy/
        │   └── <username>/          # Visibility: after_death (released via steward request + veto window)
        │       └── ...
        ├── world/                   # Permanently promoted snapshots ONLY for dates with entries
        │   ├── 1969/1969-07-20.json
        │   └── 2026/2026-12-12.json
        └── exports/                 # Generated self-contained plain-folder & GEDCOM bundles
```

**Folder naming:** `<date_sort>_<full entry id>`. The full UUIDv7 is required: its first characters are a clock reading, so a shortened ID collides when many entries are created in the same minute (bulk imports of letters or old videos). The date prefix is only for humans browsing the folder; if an entry's date is later refined, the folder may be renamed or left as is, and nothing depends on it.

**Media folders** are named by media ID, so an entry can hold several files (a video plus photo attachments) without name clashes. Each media file's transcript and captions sit with that file.

---

## 2. Canonical `entry.json` (stamped, never rewritten)

Every entry writes a canonical UTF-8 `entry.json`. It contains only authored content and the hashes of original media, so its OpenTimestamps proof stays valid forever.

- **Edits** create a new revision: the old `entry.json` (and its `.ots`) moves to `revisions/`, a new `entry.json` is written with `revision.version + 1` and `prev_sha256` set to the old file's hash, and it is stamped again.
- **Changing visibility** is an edit like any other (new revision, then the folder moves to match).
- **Correcting a transcript** makes the corrected text authored content: the correction is saved as a new revision with the transcript text included in `entry.json`.

```json
{
  "schema_version": 1,
  "id": "0195a8b2-7c4e-7f10-9a3b-1c8d4e5f6a7b",
  "archive_id": "0195a8a0-0000-7000-8000-000000000001",
  "revision": {
    "version": 1,
    "prev_sha256": null,
    "created_utc": "2026-03-03T19:42:10Z",
    "created_by_username": "sam"
  },
  "type": "audio",
  "provenance": "dictated",
  "owner_username": "sam",
  "author_entity_id": "0195a8a1-0000-7000-8000-000000000010",
  "visibility": "family",
  "unlock": {
    "at_utc": null,
    "btc_height": null
  },
  "encryption": null,
  "times": {
    "recorded_utc": "2026-03-03T19:42:10Z",
    "recorded_timezone": "America/New_York",
    "date_about": {
      "date_sort": "1969-07-20",
      "date_start": "1969-07-20",
      "date_end": "1969-07-20",
      "precision": "exact",
      "timezone": "America/New_York",
      "display_label": null
    }
  },
  "title": "The night of the landing",
  "body": "",
  "caption": "Grandpa Arthur remembers watching Apollo 11 at the neighbors' house.",
  "location": {
    "label": "Oak Ridge Living Room",
    "lat": null,
    "lon": null
  },
  "tags": ["apollo-11", "living-room", "television"],
  "entity_ids": [
    "0195a8a1-0000-7000-8000-000000000010",
    "0195a8a1-0000-7000-8000-000000000011"
  ],
  "shared_event_id": "0195a8af-0000-7000-8000-000000000101",
  "sources": [
    {
      "url": "https://www.nasa.gov/mission/apollo-11/",
      "archive_url": "https://web.archive.org/web/20260303/...",
      "citation": "NASA Apollo 11 mission page",
      "note": "Landing at 20:17 UTC"
    }
  ],
  "media": [
    {
      "id": "0195a8b3-1111-7000-8000-000000000001",
      "role": "primary",
      "origin": "local",
      "external_ref": null,
      "original_relpath": "media/0195a8b3-1111-7000-8000-000000000001/original.flac",
      "mime": "audio/flac",
      "bytes": 4128904,
      "sha256": "8a4f2c91e7b03d14...",
      "duration_sec": 38.4,
      "width": null,
      "height": null,
      "capture_note": "Desktop condenser mic · 48kHz"
    }
  ],
  "transcript_corrections": null
}
```

**Field notes**
- `type`: `text | audio | video | photo`. `provenance` says how it came to exist: `typed | dictated | recorded | transcribed_letter | imported`. A transcribed letter is a `text` entry with `provenance: "transcribed_letter"`.
- `owner_username` is in the manifest so a rebuild knows whose private entry it is without trusting the folder path. Usernames, not user IDs, because user IDs live only in the database (rule 2).
- `date_about.timezone` is the time zone of the event the entry is about. It defaults to the writer's, and differs when someone recording in New York describes an event elsewhere.
- `transcript_corrections`: `null` until someone corrects the machine transcript; then `{ "<media id>": "<corrected full text>" }`, and that text becomes the authoritative transcript.
- `origin` other than `local` (Immich, NAS, Google Drive) means the original isn't in the archive folder yet: `original_relpath` is `null`, `external_ref` points to it, and `sha256` is the hash of the file as it was when attached. Exports copy the file in, and the hash proves it is the same file.
- Proxies, thumbnails, word timings and captions are **not** listed here; they are derived and can be regenerated. They live in `entry.state.json`.

**Fuzzy date rules (`date_about`)**

One list of precisions, used identically in `entry.json` and SQLite: `exact | month | season | year | range | approx`.

| Example | `date_sort` | `date_start` | `date_end` | `precision` | `display_label` |
|---|---|---|---|---|---|
| 20 July 1969 | 1969-07-20 | 1969-07-20 | 1969-07-20 | `exact` | `null` |
| July 1987 | 1987-07-15 | 1987-07-01 | 1987-07-31 | `month` | `"July 1987"` |
| Summer 1987 | 1987-07-15 | 1987-06-01 | 1987-08-31 | `season` | `"Summer 1987"` |
| 1962 | 1962-07-01 | 1962-01-01 | 1962-12-31 | `year` | `"1962"` |
| 3–9 May 1990 | 1990-05-06 | 1990-05-03 | 1990-05-09 | `range` | `"Early May 1990"` |
| Around 1962 | 1962-07-01 | 1960-01-01 | 1964-12-31 | `approx` | `"Around 1962"` |

`date_sort` is the midpoint, so vague entries sit in the middle of their span. Dates are calendar dates in `date_about.timezone`.

---

## 3. `entry.state.json` (derived, rewritable)

Everything that background jobs produce or update after the entry is written. It is never stamped. If it is lost, every field can be regenerated from `entry.json` and the original media.

```json
{
  "entry_id": "0195a8b2-7c4e-7f10-9a3b-1c8d4e5f6a7b",
  "for_revision": 1,
  "media": {
    "0195a8b3-1111-7000-8000-000000000001": {
      "proxy_relpath": "media/0195a8b3-1111-7000-8000-000000000001/proxy.opus",
      "thumb_400_relpath": null,
      "thumb_1080_relpath": null,
      "transcript": {
        "status": "ready",
        "model": "whisperx-large-v3",
        "words_relpath": "media/0195a8b3-1111-7000-8000-000000000001/transcript.words.json",
        "vtt_relpath": "media/0195a8b3-1111-7000-8000-000000000001/captions.vtt"
      }
    }
  },
  "ots": {
    "status": "verified",
    "stamped_sha256": "e3b0c44298fc1c14...",
    "proof_relpath": "entry.json.ots",
    "btc_block": 938412,
    "verified_utc": "2026-03-04T01:12:00Z"
  }
}
```

`ots.stamped_sha256` is the SHA-256 of the current `entry.json`; it lives here, not in `entry.json`, because a file cannot contain its own hash.

---

## 4. SQLite DDL (`WAL` + `FTS5`)

Comments mark each table **[disk]** (rebuilt from the archive folders) or **[db]** (lives only in SQLite and its nightly backup).

```sql
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
PRAGMA synchronous = NORMAL;

-- [db] Accounts. Reattached to archives by username after a rebuild.
CREATE TABLE users (
  id TEXT PRIMARY KEY,
  username TEXT NOT NULL UNIQUE,
  display_name TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
  created_utc TEXT NOT NULL
);

-- [db] Only token hashes are stored, never tokens.
CREATE TABLE auth_tokens (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  token_hash TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL CHECK (kind IN ('session', 'device_tv', 'mcp', 'api')),
  label TEXT NOT NULL,
  archive_ids_json TEXT NOT NULL DEFAULT '["*"]',
  allowed_visibilities_json TEXT NOT NULL DEFAULT '["family","public"]',
  scopes_json TEXT NOT NULL DEFAULT '["read"]',
  expires_utc TEXT,
  last_used_utc TEXT,
  created_utc TEXT NOT NULL
);

-- [db] TV/device pairing. The TV gets a secret at pair/start that only it knows; poll requires it.
-- The issued token is returned exactly once on the first successful poll and is never stored.
CREATE TABLE device_pairings (
  code TEXT PRIMARY KEY,                         -- shown on screen, e.g. ABCD-1234
  device_secret_hash TEXT NOT NULL,              -- hash of the secret returned only to the device
  device_name TEXT NOT NULL,
  client_kind TEXT NOT NULL CHECK (client_kind IN ('appletv', 'roku', 'mobile', 'desktop')),
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'claimed', 'expired')),
  approved_user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
  issued_token_id TEXT REFERENCES auth_tokens(id) ON DELETE SET NULL,
  failed_polls INTEGER NOT NULL DEFAULT 0,       -- lock the code after too many bad secrets
  expires_utc TEXT NOT NULL,                     -- short, e.g. 10 minutes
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

-- [disk: entities.json]
CREATE TABLE entities (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  kind TEXT NOT NULL DEFAULT 'person' CHECK (kind IN ('person', 'organization', 'place', 'project')),
  name TEXT NOT NULL,
  short_name TEXT,
  birth_date TEXT,
  death_date TEXT,
  linked_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  notes TEXT,
  created_utc TEXT NOT NULL
);

-- [disk: entities.json]
CREATE TABLE entity_links (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  from_entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  to_entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  relation TEXT NOT NULL,                        -- parent_of, spouse_of, worked_at, witness_to, cited_in, ...
  start_date TEXT,
  end_date TEXT,
  notes TEXT
);

-- [disk: entities.json] The same real person or place recorded in two archives
-- (e.g. Grandpa in a personal archive and in the family archive). Used when merging archives.
CREATE TABLE entity_same_as (
  entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  same_as_entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  PRIMARY KEY (entity_id, same_as_entity_id),
  CHECK (entity_id < same_as_entity_id)          -- store each pair once
);

-- [disk: entities.json]
CREATE TABLE shared_events (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  title TEXT NOT NULL,
  date_sort TEXT NOT NULL,
  date_start TEXT NOT NULL,
  date_end TEXT NOT NULL,
  date_precision TEXT NOT NULL DEFAULT 'exact' CHECK (date_precision IN ('exact', 'month', 'season', 'year', 'range', 'approx')),
  summary TEXT
);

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
  unlock_at_utc TEXT,
  unlock_btc_height INTEGER,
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
  -- Content columns are NULL for encrypted entries (see §5).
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
  manifest_relpath TEXT NOT NULL,
  manifest_sha256 TEXT NOT NULL,                 -- hash of the current entry.json (kept here and in entry.state.json)
  current_revision INTEGER NOT NULL DEFAULT 1,
  deleted_utc TEXT,
  CHECK (encryption_mode = 'none' OR encrypted_payload_relpath IS NOT NULL)
);

CREATE INDEX idx_entries_archive_timeline ON entries (archive_id, date_sort, id) WHERE deleted_utc IS NULL;
CREATE INDEX idx_entries_visibility ON entries (archive_id, visibility, owner_user_id) WHERE deleted_utc IS NULL;
CREATE INDEX idx_entries_shared_event ON entries (shared_event_id) WHERE shared_event_id IS NOT NULL;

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
  UNIQUE (entry_id, version)
);

-- [disk: entry.json]
CREATE TABLE entry_entities (
  entry_id TEXT NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
  role TEXT NOT NULL DEFAULT 'mentioned',
  PRIMARY KEY (entry_id, entity_id, role)
);

-- [disk: entry.json (originals) + entry.state.json (derived files, transcript status)]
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
  transcript_text TEXT,                          -- plain text for search; corrections override the model output
  mime TEXT NOT NULL,
  bytes INTEGER NOT NULL,
  sha256 TEXT NOT NULL,                          -- hash of the original as attached (stamped via entry.json)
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

-- [disk: archive.json] Which source adapters each archive uses (Wikipedia is an optional adapter, off by default).
CREATE TABLE world_adapters (
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  adapter TEXT NOT NULL,            -- e.g. 'citadelwire', 'openmeteo', 'fred', 'chroniclingamerica', 'thesportsdb', 'rss', 'gdelt', 'wikipedia'
  enabled INTEGER NOT NULL DEFAULT 1,
  config_json TEXT NOT NULL DEFAULT '{}',   -- feed URL, location, topics, API key reference (never the key itself)
  PRIMARY KEY (archive_id, adapter)
);

-- [disk: archives/<slug>/world/]
CREATE TABLE world_items (
  id TEXT PRIMARY KEY,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  utc_date TEXT NOT NULL,
  item_time TEXT,
  adapter TEXT NOT NULL,            -- which adapter produced it
  edition TEXT,                     -- the source's own label, e.g. Citadel Wire 'daily', 'morning', 'editor'
  topic TEXT NOT NULL,              -- normalized: Geopolitics, Markets, Tech, Culture, Sports, Weather, Local
  headline TEXT NOT NULL,
  summary TEXT,
  ai_generated INTEGER NOT NULL DEFAULT 0,  -- summary written by a model (Citadel Wire, optional summarize step)
  source_name TEXT NOT NULL,
  source_url TEXT,
  archive_url TEXT,
  provenance_json TEXT,             -- e.g. {"nostr_event_id": "...", "pubkey": "...", "sig": "..."}
  FOREIGN KEY (archive_id, utc_date) REFERENCES world_days(archive_id, utc_date) ON DELETE CASCADE
);

-- [disk: written into the day's world snapshot file, not entry.json, so pinning doesn't need a new revision]
-- Pins belong to an entry: "this headline mattered to this memory".
CREATE TABLE entry_world_pins (
  entry_id TEXT NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  world_item_id TEXT NOT NULL REFERENCES world_items(id) ON DELETE CASCADE,
  pinned_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  created_utc TEXT NOT NULL,
  PRIMARY KEY (entry_id, world_item_id)
);

-- [db] Short-lived capture buffer; mirrors /data/staging/world/.
CREATE TABLE world_staging (
  utc_date TEXT NOT NULL,
  adapter TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  fetched_utc TEXT NOT NULL,
  expires_utc TEXT NOT NULL,
  PRIMARY KEY (utc_date, adapter)
);

-- [disk: legacy.json] One settings row per person, so stewards can't disagree on the rules.
CREATE TABLE legacy_config (
  user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  veto_window_days INTEGER NOT NULL DEFAULT 21 CHECK (veto_window_days BETWEEN 7 AND 90),
  required_approvals INTEGER NOT NULL DEFAULT 1 CHECK (required_approvals BETWEEN 1 AND 3),
  release_to_visibility TEXT NOT NULL DEFAULT 'family' CHECK (release_to_visibility IN ('family', 'public')),
  updated_utc TEXT NOT NULL
);

-- [disk: legacy.json]
CREATE TABLE legacy_stewards (
  user_id TEXT NOT NULL REFERENCES legacy_config(user_id) ON DELETE CASCADE,
  steward_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  PRIMARY KEY (user_id, steward_user_id),
  CHECK (user_id <> steward_user_id)
);

-- [disk: legacy.json]
CREATE TABLE legacy_release_requests (
  id TEXT PRIMARY KEY,
  target_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  requested_by_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  status TEXT NOT NULL DEFAULT 'awaiting_approvals'
    CHECK (status IN ('awaiting_approvals', 'pending_veto', 'vetoed', 'released', 'withdrawn')),
  veto_window_ends_utc TEXT,                     -- set when the required approvals are reached
  vetoed_utc TEXT,
  released_utc TEXT,
  created_utc TEXT NOT NULL
);

-- [disk: legacy.json] One row per steward approval; the request reaches pending_veto
-- only when approvals >= legacy_config.required_approvals.
CREATE TABLE legacy_release_approvals (
  request_id TEXT NOT NULL REFERENCES legacy_release_requests(id) ON DELETE CASCADE,
  steward_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  approved_utc TEXT NOT NULL,
  PRIMARY KEY (request_id, steward_user_id)
);

-- [db] Background work. A worker leases a job; a crashed worker's lease expires and the job is retried.
CREATE TABLE jobs (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('ffmpeg_proxy', 'thumb', 'whisper', 'ots_stamp', 'ots_upgrade', 'media_sync', 'world_capture', 'world_promote', 'export_bundle', 'db_backup')),
  dedupe_key TEXT,                               -- e.g. 'whisper:<media id>' so the same work isn't queued twice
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

-- [db] Per-user display settings (theme, colors, monograms, 3D view, topic filters).
CREATE TABLE user_preferences (
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
  prefs_json TEXT NOT NULL DEFAULT '{}',
  updated_utc TEXT NOT NULL,
  PRIMARY KEY (user_id, archive_id)
);

-- [db] Archive-wide display defaults (default theme, entity accent colors and monograms).
CREATE TABLE archive_preferences (
  archive_id TEXT PRIMARY KEY REFERENCES archives(id) ON DELETE CASCADE,
  prefs_json TEXT NOT NULL DEFAULT '{}',
  updated_utc TEXT NOT NULL
);

-- [derived] Full-text index, maintained by the indexer whenever an entry, its transcript
-- or its world snapshot changes, and fully rebuildable. Encrypted entries are never indexed.
-- Queries always join entries to apply visibility and token scope.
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
```

---

## 5. Opt-in Encryption

Encryption is off by default (see PLANNING.md). When a person turns it on for an entry:

- **Plaintext envelope:** `entry.json` keeps only what the server needs to file and place the entry: `id`, `archive_id`, `revision`, `type`, `owner_username`, `visibility`, `unlock`, `times` (including `date_about`), and `encryption: { "mode": "age-scrypt-v1", "payload_relpath": "payload.json.age", "payload_sha256": "..." }`.
- **Encrypted:** everything else (title, body, caption, location, tags, entities, sources, transcript corrections, the media list) in `payload.json.age`, and every original media file as `original.<ext>.age`. Word timings, captions and proxies for encrypted entries are encrypted too, or not made at all.
- **What still leaks:** the date the entry is about, when it was recorded, its type, and its owner. That is the price of placing it on the timeline, and the UI says so when encryption is turned on.
- **The stamp still works:** `entry.json` is stamped as usual, and it includes `payload_sha256`, so the proof covers the encrypted content too.
- **Transcription:** by default, encrypted entries are not transcribed on the server (`transcript_status = 'skipped_encrypted'`); the client can transcribe before encrypting. If a person chooses server-side transcription instead, the server sees the audio in plaintext while it processes it (in memory, never written to disk). That protects the stored files, not the moment of upload, so it is not privacy from the server admin.
- **Search:** encrypted entries are never in `entries_fts`.

**Unlock-on-date** (`unlock.at_utc`, `unlock.btc_height`) is access control in the app, not cryptography: whoever administers the server can read unencrypted files at any time. Checking the bitcoin block height stops a client from bypassing it by changing its clock, and needs a block-height source (the server's own bitcoin node, or a public API). A real time lock would need encryption with a time-release key and is out of scope.

---

## 6. Legacy Release

1. A person sets their rules once in `legacy_config`: veto window, how many stewards must approve, and what visibility released entries get.
2. A steward requests release (`awaiting_approvals`). Each steward approval adds a row to `legacy_release_approvals`.
3. When approvals reach `required_approvals`, the request moves to `pending_veto` and the owner is alerted on every channel the server has. `veto_window_ends_utc` is set.
4. The owner can veto at any time before the window ends (`vetoed`). Any steward can withdraw (`withdrawn`).
5. When the window ends with no veto, the request is `released`: each of the person's `after_death` entries gets a new revision with `visibility = release_to_visibility`, signed off as a system revision naming the release request, and its folder moves from `legacy/<username>/` to `family/`.

All of this is mirrored to `legacy.json` so it survives a database loss.

---

## 7. `/api/v1/...` HTTP & Streaming Contract

### Auth, Pairing & Scoped Tokens
- `POST /api/v1/auth/login` — username/password → session cookie or Bearer token
- `POST /api/v1/auth/pair/start` — device requests a pairing; returns the on-screen code (`ABCD-1234`) **and a device secret** that only the device keeps
- `POST /api/v1/auth/pair/approve` — logged-in browser approves the code
- `POST /api/v1/auth/pair/poll` — body `{ code, device_secret }`; returns the scoped token **once**, then the pairing is `claimed`. Rate-limited; the code locks after repeated bad secrets and expires in minutes
- `GET/POST/DELETE /api/v1/auth/tokens` — create/revoke scoped API & MCP tokens (the token is shown once at creation)

### Archives & Preferences
- `GET/POST /api/v1/archives` — list accessible archives or create a new `family` / `personal` / `research` / `case` archive
- `GET/PUT  /api/v1/archives/{slug}/preferences` — opaque per-user display settings JSON
- `GET/PUT  /api/v1/archives/{slug}/display-defaults` — opaque archive-wide display defaults (owners only)

### Entries, Timelines & Search
- `GET  /api/v1/archives/{slug}/entries?scope=family|mine|all&type=...&entity=...&from=...&to=...&q=...` — chronological timeline + FTS5 search (including transcripts)
- `POST /api/v1/archives/{slug}/entries` — create entry (writes `entry.json` + `entry.state.json`, queues Whisper/ffmpeg/OTS/world-promotion jobs)
- `GET  /api/v1/archives/{slug}/entries/{id}` — full entry, revisions, entities, media URLs, proof status, and "The World That Day"
- `PATCH /api/v1/archives/{slug}/entries/{id}` — new revision (content, visibility or transcript correction); previous manifest moves to `revisions/`, fresh OTS stamp
- `GET  /api/v1/archives/{slug}/timeline/wall?year=1969` — 365-day counts for Matrix Wall & Cube Strip
- `GET  /api/v1/archives/{slug}/timeline/dial?year=1969|ALL` — lightweight coordinates per entity ring + shared events

### Media Upload & Multi-Client Streaming
- `POST /api/v1/archives/{slug}/media/upload` — multipart or chunked resumable upload (`Upload-Offset` / `Content-Range`)
- `GET  /api/v1/media/{mediaId}/original` — exact master recording (with `Accept-Ranges: bytes`)
- `GET  /api/v1/media/{mediaId}/proxy` — transcoded H.264/AAC MP4 or Opus audio with **HTTP Range (`206 Partial Content`)** for web, Apple TV, and Roku
- `GET  /api/v1/media/{mediaId}/thumb?w=400|1080` — server-resized JPEG/WebP thumbnail
- `GET  /api/v1/media/{mediaId}/words.json` — word-level karaoke timings (`[{ word, start, end }]`)
- `GET  /api/v1/media/{mediaId}/captions.vtt` — standard WebVTT captions for Apple TV / Roku / `<track>`

### Entities, Shared Events, World Context & Exports
- `GET/POST /api/v1/archives/{slug}/entities` & `/entity-links` & `/entity-same-as` & `/shared-events`
- `GET  /api/v1/archives/{slug}/world/{date}` — returns attached world snapshot (or `[]` if no entries exist on that date)
- `POST /api/v1/archives/{slug}/entries/{id}/pins` & `DELETE .../pins/{worldItemId}` — pin/unpin a headline to an entry
- `GET/PUT /api/v1/archives/{slug}/world/adapters` — list, enable/disable and configure source adapters
- `GET  /api/v1/archives/{slug}/export/gedcom` — standard GEDCOM 5.5.1/7.0 family tree export
- `POST /api/v1/archives/{slug}/export/folder` — builds self-contained plain-folder archive (copying in Immich/NAS/Drive originals and checking their hashes, excluding `private/` unless explicitly requested by owner)

### Legacy & Recovery
- `GET/PUT  /api/v1/legacy/config` — configure veto window, required approvals, release visibility and stewards
- `POST     /api/v1/legacy/requests` — a steward requests release
- `POST     /api/v1/legacy/requests/{id}/approve` — a steward approves
- `POST     /api/v1/legacy/requests/{id}/veto` — the owner vetoes
- `POST     /api/v1/legacy/requests/{id}/withdraw` — a steward withdraws
- `GET      /api/v1/legacy/recovery-kit` — printable Paper Recovery Kit HTML/PDF template (Passphrase QR + offline instructions; passphrase never stored server-side)

---

## 8. MCP (Model Context Protocol) Surface & Security

- **Transports:**
  - `timestamp mcp` (`stdio`) for local desktop AI assistants.
  - Optional `/mcp` Streamable HTTP endpoint authenticated via scoped Bearer token (`kind = 'mcp'`).
- **Core Tools:**
  - `list_archives` — list archives permitted by the token
  - `search_entries` — FTS5 + date/entity/type search (never exposes `private` or `after_death` entries unless explicitly permitted by token)
  - `get_entry` — fetch entry metadata, transcript, citations, and world context
  - `create_entry` / `update_entry_revision` — ingest notes/transcripts/citations via append-only revisions
  - `list_entities` / `link_entities` / `link_shared_event` — organize people, organizations, relationships, and shared moments
  - `get_world_context` — inspect attached historical news/weather for an entry's date
  - `verify_ots` — verify `entry.json` (and, through it, the hashes of original media) against `.ots` proofs
  - `trigger_export` — generate GEDCOM or self-contained plain-folder export
- **Security Invariants:**
  1. Every MCP token is scoped to explicit `archive_ids` and `allowed_visibilities` (e.g., `["family"]` only, or read-only).
  2. Encrypted payloads (`encryption_mode != 'none'`) are never decrypted by the server and never returned in plaintext to MCP tools; tools see only the plaintext envelope (§5).
  3. Hard deletion is disabled over MCP by default; edits always append a traceable revision.
