# Phase 2 Proposals

This document specifies the design of every new mechanism required for Phase 2 Milestones 1–6 before implementation begins. No Milestones 1–6 code or migration `0005` changes are written until these proposals are reviewed and incorporated into `SCHEMA.md` and `INVARIANTS.md`.

All designs build on the checked-in contracts in `SCHEMA.md` (§1, §3, §4, §5, §6, §7, §8), `INVARIANTS.md` (rules 1–23), and `ROADMAP.md` (Phase 2).

---

## 1. Credential Encryption (`secrets/server.key`, `credentials`, `notification_channels`)

### Goals & Key Derivation
- `secrets/server.key` (`0600`, 32 random bytes, already managed by `config.EnsureServerKey`) remains the root secret-at-rest key.
- Never use `server.key` raw across independent contexts. Derive purpose-bound 32-byte subkeys via **HKDF-SHA256** (`golang.org/x/crypto/hkdf`):
  - `encKey = HKDF-SHA256(ikm=server.key, salt=nil, info="timestamp:secrets:v1:aead")`
  - `kid = SHA256(server.key)[:8]` (first 8 bytes of the SHA-256 fingerprint of the root key, stored unencrypted in the envelope header solely to select the active vs previous key during rotation — never a secret).

### AEAD & Wire Envelope
- **Algorithm:** XChaCha20-Poly1305 (`golang.org/x/crypto/chacha20poly1305`, already in `go.mod`). 24-byte random nonces eliminate practical nonce-collision risk under pure CSPRNG generation.
- **Nonce:** Fresh 24 bytes from `crypto/rand` on every encryption/update. Never reused.
- **Wire format:**
  - For `credentials.secret_encrypted` (`BLOB`): raw binary envelope:
    ```
    version (1 byte = 0x01) || kid (8 bytes) || nonce (24 bytes) || ciphertext+tag (len(pt)+16 bytes)
    ```
  - For `notification_channels.config_json` (`TEXT` in existing DDL): store a self-describing JSON wrapper or prefixed encoded string holding the exact same AEAD envelope + row binding:
    ```json
    {"v":1,"alg":"xchacha20-poly1305","kid":"<hex8>","ct":"<base64(nonce || ciphertext+tag)>"}
    ```
    This keeps `notification_channels.config_json` valid `TEXT` (matching existing DDL) while never storing plaintext SMTP passwords, webhook secrets, or `shoutrrr` URLs in SQLite.

### Row Binding (Associated Data / AAD)
Every encryption and decryption passes deterministic, domain-separated AAD so a blob lifted from one row, user, table, archive, or adapter cannot be decrypted when swapped into another row:
- `credentials`:
  ```
  aad = "credentials:v1\x00" + id + "\x00" + COALESCE(owner_user_id,"") + "\x00" + COALESCE(archive_id,"") + "\x00" + kind + "\x00" + COALESCE(adapter,"")
  ```
- `notification_channels`:
  ```
  aad = "notification_channels:v1\x00" + id + "\x00" + user_id + "\x00" + kind
  ```
Changing `owner_user_id`, `user_id`, `archive_id`, `kind`, or `adapter` on an existing row without re-encrypting is forbidden (or re-encrypts with the updated AAD inside the same transaction).

### Key Rotation & Missing-Key Behaviour
- **Rotation (`timestamp secrets rotate-key --data-dir ...`):**
  1. Acquires the single-process DB lock / stops or runs offline (or under an exclusive admin maintenance path).
  2. Generates a new 32-byte `newKey`, writes `secrets/server.key.next` (`0600`, fsynced), and atomically writes a backup `secrets/server.key.prev` (`0600`) of the outgoing key.
  3. Inside one SQLite transaction, decrypts every row in `credentials` and `notification_channels` with the old `server.key` (validating row AAD) and re-encrypts with `newKey` (fresh random 24B nonces, updated `kid`).
  4. Commits SQLite, atomically renames `server.key.next` -> `secrets/server.key` (`0600`, fsync dir), removes `server.key.prev` only after success (or keeps `server.key.prev` read-only if an external backup restore still holds older blobs temporarily, matching `kid` during decryption and lazily/CLI-completing rotation).
- **Missing / corrupted `secrets/server.key` (or `kid` mismatch after `reindex`/restore):**
  - The server **still boots and serves archives** (`INVARIANTS.md` rule 1 / `SCHEMA.md` §6: entries on disk are never blocked by DB/secret failures).
  - Any credential or notification channel decryption fails closed with a clear operator/user status (`needs_reentry` / warning log + `adapter_failure` or UI prompt) without panicking or leaking partial bytes.
- **API response hygiene:** Decrypted secrets and `config_json` secret values are **never** returned in HTTP responses (masked summaries/last-4 or redacted fields only) and never written into logs, error messages, `entries`, `archive.json`, or `jobs.payload_json`.

---

## 2. Background Job Worker (`jobs` table)

### Leasing, Retries & Shutdown
- **Queue claim query:** Runs inside a short immediate SQLite write transaction (`MaxOpenConns(1)`):
  1. Select oldest eligible job where `(status = 'queued' AND run_after_utc <= now)` OR `(status = 'running' AND lease_expires_utc <= now)`, `ORDER BY run_after_utc ASC, created_utc ASC, id ASC LIMIT 1`.
  2. Atomically set `status = 'running'`, `attempts = attempts + 1`, `leased_by = workerID`, `lease_expires_utc = now + leaseTTL`, and check `attempts <= max_attempts` (if lease expired and `attempts >= max_attempts`, transition directly to `'failed'` with `last_error = 'lease expired after max_attempts'`).
- **Lease TTL & heartbeat:** Default lease `2m`. Long-running handlers (`ffmpeg_proxy`, `whisper`, `export_bundle`) spawn a lightweight lease-renewal ticker (`leaseTTL / 3`) that updates `lease_expires_utc` **only** `WHERE id = ? AND status = 'running' AND leased_by = ?`; if 0 rows match (e.g. lease was stolen after stall), cancel the handler context immediately.
- **Backoff & failure policy:**
  - Unknown `kind`: fail immediately (`status = 'failed'`, `last_error = 'unknown job kind: ...'`, no retry), matching `SCHEMA.md §4`.
  - Transient error when `attempts < max_attempts`: set `status = 'queued'`, `leased_by = NULL`, `lease_expires_utc = NULL`, `last_error = errMsg`, `run_after_utc = now + min(30s * 2^(attempts-1), 1h)`.
  - Permanent error or `attempts >= max_attempts`: set `status = 'failed'`, `leased_by = NULL`, `lease_expires_utc = NULL`, `last_error = errMsg`.
- **Deduplication:** Producers set deterministic `dedupe_key` (`proxy:<entryID>:<mediaID>`, `thumb:<entryID>:<mediaID>`, `whisper:<entryID>:<mediaID>`, `ots_stamp:<entryID>:<sha256>`, `ots_upgrade:<entryID>`, `world_capture:<utcDate>`, etc.) using `INSERT ... ON CONFLICT DO NOTHING` against `idx_jobs_dedupe`.
- **Graceful shutdown:** Cancel worker context -> stop claiming new jobs -> wait up to shutdown grace period for active handlers to reach a clean commit or cancellation -> release cleanly without corrupting disk files.

### Crash Mid-Job, Concurrency & Idempotency
- **Atomic disk outputs:** Every derived artifact (`proxy.*`, `thumb_400.jpg`, `thumb_1080.jpg`, `transcript.words.json`, `captions.vtt`, `entry.json.ots`, world snapshot JSON) is written to a temp file in its target directory (`fsync` + atomic rename via `archive.WriteFileAtomic`), never touching `entry.json`. Any `*.tmp-*` left after SIGKILL is ignored by readers and swept by `CleanTempFiles`/reconcile.
- **Locking order (`AGENTS.md`):** Workers perform slow I/O (`ffmpeg`, `ffprobe`, HTTP transcription/OTS/world fetch) into staging/temp files **without holding** `EntryLocker` or a SQLite transaction. To commit results:
  1. Acquire `EntryLocker.Lock(entryID)` **first**.
  2. Re-read `entry.json` and `entry.state.json` (and check SQLite inside tx): if the entry was hard-deleted, soft-deleted, read-only/fail-closed changed incompatibly, `media.ID` was removed, or `entry.json` SHA-256 changed since the job was queued (e.g. for `ots_stamp`), discard staged temp outputs cleanly and mark job `'done'` (no-op) so a stale job never overwrites newer state or resurrects deleted files.
  3. Update `entry.state.json` atomically (`UpdateEntryStateAtomic`), then open a short SQLite tx to update `media_assets` / `entries` / `entries_fts` / `change_seq` and mark the job `'done'`.
  4. Release SQLite tx, then release `EntryLocker.Lock(entryID)`.
- **Idempotency:** If a crashed worker wrote `thumb_400.jpg` or `entry.json.ots` before committing `entry.state.json` / `jobs`, the retried worker verifies the file checksum/integrity (or regenerates cleanly via atomic rename) and converges both `entry.state.json` and SQLite on the identical final state.

### `live == rebuilt` Guarantee for Derived Files
Every SQLite column maintained by a background job MUST also exist in a canonical or derived disk file so `timestamp reindex` (which scans only `archives/`) reproduces bit-for-bit identical SQLite tables without re-running jobs:
- Media derived columns (`proxy_relpath`, `thumb_400_relpath`, `thumb_1080_relpath`, `words_relpath`, `vtt_relpath`, `transcript_status`, `transcript_model`, `transcript_text`, `duration_sec`, `width`, `height`) -> stored in `entry.state.json` (`media.<id>.*`) and indexed by shared `IndexEntryInTx` (and read by both startup reconcile and `Reindex`). Note: verify existing `archive.MediaState` in `internal/archive/manifest.go` carries all of these fields (`DurationSec`, `Width`, `Height`, derived relpaths, `Transcript`) so nothing is DB-only.
- OTS sealing (`ots_status`, `ots_btc_block`, `ots_verified_utc`) -> stored in `entry.state.json` (`ots.*`) + `entry.json.ots` proof file.
- World context (`world_days`, `world_items`, `entries_fts.world_text`) -> promoted into `archives/<slug>/world/<YYYY>/<YYYY-MM-DD>.json`.
- World adapter config (`world_adapters`) -> stored in `archives/<slug>/archive.json` (`world_adapters`).

---

## 3. Resumable Uploads (`tus` / `/data/staging/uploads/`)

### Layout & Proposed `uploads` Table (Migration `0005`)
- Add `filepath.Join(dataDir, "staging", "uploads")` (`0o700`) to `config.EnsureLayout` and keep `staging` inside `CheckSingleFilesystem` so attaching an upload moves into `archives/<slug>/.../media/<id>/` atomically on the same filesystem.
- Add `uploads` table in migration `0005`:
  ```sql
  CREATE TABLE uploads (
    id TEXT PRIMARY KEY,
    archive_id TEXT NOT NULL REFERENCES archives(id) ON DELETE CASCADE,
    owner_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    filename TEXT NOT NULL DEFAULT '',
    mime TEXT NOT NULL DEFAULT 'application/octet-stream',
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
  ```

### Auth, Ownership & `hidden == missing`
- `POST /api/v1/archives/{slug}/uploads`: requires authenticated user with write access in `acc.ArchiveID` (returns same `404` as hidden/missing archive if non-member or insufficient archive membership; note read-only archive member gets `403`, non-member gets `404` per Rule 8).
- `HEAD`, `PATCH`, `DELETE /api/v1/archives/{slug}/uploads/{uploadId}`: require `upload.archive_id == acc.ArchiveID` **and** `upload.owner_user_id == p.UserID` (scoped tokens requiring `write` or upload scope). Any missing, cross-archive, or another-user `uploadId` returns **byte-identical `404 {"error":"not found"}`**.
- **Attach to entry / draft:** When an entry or draft references `upload_id`:
  - Reject with byte-identical `404 {"error":"not found"}` if the upload does not exist, belongs to another user or archive, or is already `'attached'` to another committed entry (preventing cross-owner/cross-archive media theft!).
  - Verify `status == 'complete'`, `received_bytes == expected_bytes`, and actual file size == `expected_bytes`. Compute/verify SHA-256 on attach.
  - Validate file extension against an allowlist (`jpg`/`jpeg`/`png`/`webp`/`heic`/`mp4`/`mov`/`webm`/`m4a`/`mp3`/`wav`/`ogg`/`opus`/`flac`/`age`, sanitized basename), stage via `LinkOrCopy` (or atomic rename if unattached), and mark `uploads.status = 'attached'` only when the entry transaction commits.

### Size Limits & Cleanup
- **Per-upload limit:** Reject `Upload-Length` exceeding configurable `MaxUploadBytes` (default **2 GiB**), returning `413 Payload Too Large` on create (`POST`) and rejecting `PATCH` bodies whose offset + body > `expected_bytes` (`400`/`409`/`413`). Enforce `http.MaxBytesReader` on every `PATCH` chunk (e.g. 64 MiB chunk cap) so memory cannot be exhausted.
- **Per-user staging quota:** Limit active (`uploading` + `complete` unattached) uploads per user (default **50 active uploads** / **5 GiB** total `expected_bytes`) checked atomically before creating a new staging file.
- **Cleanup job:** Delete unattached staging files and rows only when `status IN ('uploading', 'complete') AND expires_utc <= now` (default TTL 24h from creation/last PATCH) **AND** the upload ID does **not** appear in any row's `drafts.upload_ids_json` (enforcing `SCHEMA.md §4` line 893: never delete an upload still referenced by a draft).

---

## 4. Outbound Requests & SSRF Policy (`internal/outbound`)

Every outbound HTTP client in Phase 2 (`rss`, `openmeteo`, `citadelwire`, `TRANSCRIBE_URL`, `shoutrrr` HTTP transports, OTS calendars, and Phase 1 `peer-cards` if unified) routes through one shared `internal/outbound` package.

### IP / Network Policy & DNS Rebinding Defense
- Validate URL before dialing: only `http` and `https` schemes allowed (reject `file://`, `gopher://`, `ftp://`, `unix://`, etc.; enforce HTTPS when sending secrets/tokens unless explicitly configured insecure/local).
- Perform IP validation **inside a custom `net.Dialer.Control` / `DialContext`** on the resolved destination IP right before `connect()` — never trust pre-flight DNS lookup alone (eliminates DNS rebinding TOCTOU).
- **Blocked ranges by default:**
  - Loopback (`127.0.0.0/8`, `::1/128`)
  - Private / RFC1918 (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`)
  - Link-local & cloud metadata (`169.254.0.0/16`, `fe80::/10`)
  - Carrier-grade NAT (`100.64.0.0/10`)
  - Unique Local IPv6 (`fc00::/7`), IPv4-mapped IPv6 converted via `netip.Addr.Unmap()` before checking
  - Unspecified (`0.0.0.0/8`, `::/128`), multicast (`224.0.0.0/4`, `ff00::/8`), and broadcast/reserved (`240.0.0.0/4`).
- **Explicit allowlist for self-hosted admin services:**
  - User-editable archive RSS URLs, user notification `webhook` URLs, and remote OTS calendar defaults are **strictly public-IP only** (never allowed to hit loopback/private/link-local unless explicitly opted in via server-level admin config/env flag for local test/Start9 setups).
  - Admin-configured server integrations (`TRANSCRIBE_URL`, `citadelwire` on Start9 LAN/Tor, SMTP relay, admin `OUTBOUND_ALLOW_LOCAL_HOSTS` allowlist of exact hostnames/CIDRs) may connect to explicitly configured local/private targets only when flagged as admin-trusted in server configuration.
  - Test rigs inject fake HTTP test transports or explicit loopback allowlist in `outbound.Policy` for unit tests — production defaults remain fail-closed against private/loopback ranges.

### Redirects, Timeouts, Response Caps & Notification URLs
- **Redirects:** Maximum 5 redirects (`CheckRedirect`). Every redirect `req.URL` is re-validated (scheme check + IP dialer check applies automatically to the next hop — preventing `https://public.example` -> `302 http://127.0.0.1:8765/...`). Strip `Authorization`, `Cookie`, and custom credential headers whenever the redirect target differs in scheme, host, or port.
- **Timeouts & caps:**
  - Explicit `DialTimeout` (10s), `TLSHandshakeTimeout` (10s), `ResponseHeaderTimeout` (15s), and per-caller total `context.WithTimeout` (e.g. 20s RSS/weather/OTS/notifications, configurable up to 10m for `whisper`).
  - Wrap every response body in `io.LimitReader(resp.Body, maxBytes+1)` and fail if `> maxBytes`: e.g. `2 MiB` (RSS / OpenMeteo / CitadelWire), `1 MiB` (OTS calendar proofs), `10 MiB` (transcription JSON), `64 KiB` (notification channel HTTP replies).
- **`shoutrrr` URL hardening:** Before calling `shoutrrr.Send`, parse and validate the channel URL scheme against an explicit supported allowlist (`telegram`, `discord`, `pushover`, `ntfy`, `matrix`, `slack`, `gotify`, `generic`) — explicitly rejecting shell/local schemes — and validate any target host embedded in URLs (`ntfy://`, `gotify://`, `matrix://`, `generic://`) against the outbound SSRF policy (respecting `CheckRedirect` + timeouts via custom transport where `shoutrrr` allows or URL pre-check + blocked non-public hosts).

---

## 5. Transcription Privacy (`whisper` / `TRANSCRIBE_URL`)

- **Encrypted entries (`SCHEMA.md §5`):** When `entry.encryption.mode != "none"`, never enqueue or execute server-side transcription automatically (`transcript_status = 'skipped_encrypted'`). Future opt-in encrypted transcription requires an explicit owner-initiated request with memory-only handling and zero unencrypted disk staging.
- **Local vs remote endpoint classification:**
  - Classify `TRANSCRIBE_URL` as **local** only if its host resolves strictly to loopback or is explicitly marked local by server admin config (`TRANSCRIBE_LOCAL=true`, e.g., a co-located WhisperX/Speaches container on the Start9 host).
  - Any other `TRANSCRIBE_URL` (public internet or non-local host) is classified as **remote**.
- **Privacy gate for `private` and `after_death` audio/video:**
  - `private` and `after_death` entries MUST NEVER send audio or video bytes to a **remote** `TRANSCRIBE_URL` unless **both**:
    1. Server admin config explicitly enables remote transcription (`ALLOW_REMOTE_TRANSCRIPTION=true`), **and**
    2. The entry owner explicitly opts in on that entry/request (`allow_remote_transcription = true`, defaulting to `false`; persisted in `entry.state.json` / request option).
  - If either condition is false on a remote endpoint, mark `transcript_status = 'none'` (or skip without failing the entry) and make **zero** outbound requests.
  - Note: if an archive-level `family` or `public` shared copy exists (or user shares privately -> family), only the shared copy's visibility governs transcription of the shared copy; sharing still never auto-enables remote transcription of the source `private` copy.
- **Minimal payload minimization:** Send only the extracted audio stream / media file over TLS with a generic upload filename (`audio.m4a` / `media.bin`) and optional language hint — never include `entry.id`, `title`, `body`, `caption`, `location`, `owner_username`, or `tags`.

---

## 6. Media Streaming (`GET /api/v1/media/{mediaId}/original|proxy|thumb|words.json|captions.vtt`)

### Auth, Visibility, Unlock & Fail-Closed Parity (`hidden == missing`)
- Resolve `{mediaId}` via `media_assets JOIN entries` and check **every** entry access rule identically to `GET /api/v1/entries/{id}`:
  - Caller membership in `entries.archive_id` (`family` / scoped token checks)
  - Soft-deleted entry (`entries.deleted_utc IS NOT NULL`): inaccessible unless owner (consistent with entry read rules)
  - `visibility` (`private`, `after_death`, `family`, `public`) + token scope (`public_only`, `family_only`, etc.)
  - Future unlock lock (`entries.unlock_at_utc > now` denies non-owners)
  - `entries.encryption_mode != 'none'` (non-owners denied on all routes; owner gets `original` ciphertext only, never server-derived unencrypted `proxy`/`thumb`/`words.json`/`captions.vtt`, which return `404`)
  - Fail-closed / malformed on-disk manifest (`AccessFailClosed`): denies non-owners across all 5 media routes.
- **Byte-identical `404` (`Rule 8`):** Missing `mediaId`, wrong archive, hidden visibility, insufficient token scope, future `unlock_at_utc` for non-owner, or missing derived sub-resource (`proxy` not yet generated, `words.json` on encrypted/untranscribed media) MUST all return the exact same `404 {"error":"not found"}` body and status as a nonexistent UUID — never `403` vs `404`, and never encoding `mediaId` or `entryId` in error bodies.

### Range Requests, Content Safety & Caching Headers
- **Path confinement:** Resolve `entryDir` from `manifest_relpath` inside `archives/`, and resolve each asset (`original_relpath`, `proxy_relpath`, `thumb_400_relpath` / `thumb_1080_relpath` for `?w=400|1080`, `words_relpath`, `vtt_relpath`) strictly through `archive.SafeJoinInside(entryDir, relpath)`. Missing/invalid `w` on `/thumb` defaults cleanly (`400` only if syntactically invalid on an accessible entry? Better: check authorization/visibility FIRST so hidden `mediaId` still returns `404` before validating `?w=`!).
- **HTTP Range streaming:** Serve `original`, `proxy`, `thumb`, `words.json`, and `captions.vtt` via `http.ServeContent` (sets `Accept-Ranges: bytes`, handles `Range` -> `206 Partial Content` + `Content-Range`, multi-byte seek for Safari/Apple TV/Roku, and `416 Range Not Satisfiable` cleanly; streams `os.File` directly without buffering whole videos in RAM).
- **MIME & active content hardening:**
  - Always set `X-Content-Type-Options: nosniff`.
  - Allow inline serving only for safe media/caption/data types (`image/jpeg`, `image/png`, `image/webp`, `video/*`, `audio/*`, `application/json`, `text/vtt`). For any potentially scriptable or unknown type (including `image/svg+xml`, `text/html`, `application/xml`, `text/javascript`, `application/octet-stream`), force `Content-Type: application/octet-stream` (or keep safe raw download type) with `Content-Disposition: attachment; filename="media"`.
- **`Cache-Control` headers:**
  - For any entry that is `private`, `after_death`, future-`unlock_at_utc`, encrypted (`encryption_mode != 'none'`), soft-deleted, or accessed with an auth credential (`Authorization`/`Cookie`) on non-public entries:
    ```
    Cache-Control: private, no-store
    Vary: Authorization, Cookie
    ```
  - For unlocked, unencrypted `family` entries:
    ```
    Cache-Control: private, no-cache
    Vary: Authorization, Cookie
    ```
    (`http.ServeContent` emits `ETag` / `Last-Modified`, allowing client Range scrubbing while forcing revalidation against current access control so visibility narrowing takes effect immediately, and never emitting `public`.)
  - For unlocked, unencrypted `public` entries: `Cache-Control: public, max-age=3600`.
