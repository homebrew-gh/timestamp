# Phase 2 Proposals

This document specifies the normative mechanisms for Phase 2 Milestones 1–6, incorporating all items from `PHASE2_PROPOSALS_REVIEW.md` (`C1–C4`, `J1–J6`, `U1–U6`, `O1–O4`, `T1–T4`, `M1–M3`, and `G1`). No Milestones 1–6 code or migration `0005` changes are written until the reviewer folds these into `SCHEMA.md` and `INVARIANTS.md`.

All designs build on the checked-in contracts in `SCHEMA.md` (§1, §3, §4, §5, §6, §7, §8), `INVARIANTS.md` (rules 1–23), and `ROADMAP.md` (Phase 2).

---

## 1. Credential Encryption (`secrets/server.key`, `credentials`, `notification_channels`)

### Goals & Key Derivation
- `secrets/server.key` (`0600`, 32 random bytes, managed by `config.EnsureServerKey`) remains the root secret-at-rest key.
- Derive independent 32-byte and identifier subkeys via **HKDF-SHA256** (`golang.org/x/crypto/hkdf`), never reusing the raw root key directly and never publishing a direct hash of the root key (`C2`):
  - `encKey = HKDF-SHA256(ikm=server.key, salt=nil, info="timestamp:secrets:v1:aead")` (32 bytes)
  - `kid = HKDF-SHA256(ikm=server.key, salt=nil, info="timestamp:secrets:v1:kid")[:8]` (8 bytes, stored as 16 lowercase hex chars in JSON envelopes, used solely to select among present key files)

### AEAD & Wire Envelope
- **Algorithm:** XChaCha20-Poly1305 (`golang.org/x/crypto/chacha20poly1305`, already in `go.mod`).
- **Nonce:** Fresh 24 bytes from `crypto/rand` on every encryption or update. Never reused.
- **Wire format (single representation per table):**
  - For `credentials.secret_encrypted` (`BLOB`): raw binary envelope:
    ```
    version (1 byte = 0x01) || kid (8 bytes) || nonce (24 bytes) || ciphertext+tag (len(pt)+16 bytes)
    ```
  - For `notification_channels.config_json` (`TEXT`): JSON envelope containing the same version, `kid`, nonce, and authenticated ciphertext:
    ```json
    {"v":1,"alg":"xchacha20-poly1305","kid":"<hex16>","ct":"<base64(nonce || ciphertext+tag)>"}
    ```
    Plaintext SMTP passwords, webhook secrets, or `shoutrrr` URLs are never stored unencrypted in SQLite.

### Row Binding (Associated Data / AAD)
Every encryption and decryption passes deterministic, domain-separated AAD so a blob lifted from one row, user, table, archive, or adapter fails authentication if moved to another row:
- `credentials`:
  ```
  aad = "credentials:v1\x00" + id + "\x00" + COALESCE(owner_user_id,"") + "\x00" + COALESCE(archive_id,"") + "\x00" + kind + "\x00" + COALESCE(adapter,"")
  ```
- `notification_channels`:
  ```
  aad = "notification_channels:v1\x00" + id + "\x00" + user_id + "\x00" + kind
  ```
Changing `owner_user_id`, `user_id`, `archive_id`, `kind`, or `adapter` on an existing row MUST re-encrypt the row with the updated AAD inside the same SQLite transaction.

### Key Rotation, Startup Recovery & Missing-Key Behaviour (`C1`, `C3`, `C4`)
- **Offline-only rotation (`C1`):** Key rotation runs **offline only** via `timestamp secrets rotate-key --data-dir ...` while holding the single-process data-dir lock (no live-server rotation path in Phase 2):
  1. Generate a fresh 32-byte key and write `secrets/server.key.next` (`0600`), fsyncing the file and `secrets/` directory.
  2. Inside a single SQLite write transaction, decrypt every row in `credentials` and `notification_channels` using the current key (verifying row AAD) and re-encrypt every row under the new key (fresh 24-byte random nonces, updated `kid`), then commit.
  3. Atomically rename `secrets/server.key` to `secrets/server.key.prev` and fsync `secrets/`; then atomically rename `secrets/server.key.next` to `secrets/server.key` and fsync `secrets/`.
  4. Leave `secrets/server.key.prev` until the server completes a clean startup with `secrets/server.key`, at which point startup deletes `secrets/server.key.prev`.
- **Startup key recovery (`C1`):** At startup, load all existing key files in `{server.key, server.key.next, server.key.prev}`, indexed by their derived `kid`:
  - If `secrets/server.key.next` exists on startup: check whether any row's `kid` in `credentials` or `notification_channels` matches `server.key.next`. If any row matches, complete step 3 (`server.key` -> `server.key.prev`, `server.key.next` -> `server.key`, fsyncing `secrets/` after each rename); otherwise delete `secrets/server.key.next` and fsync `secrets/`.
  - Once startup finishes with the active `secrets/server.key` and no row references `server.key.prev`'s `kid`, delete `secrets/server.key.prev` and fsync `secrets/`.
- **Missing / wrong `server.key` (`C3`):**
  - The server **still boots and serves archives** (`INVARIANTS.md` rule 1 / `SCHEMA.md` §6: entries on disk are never blocked by DB/secret failures).
  - If `EnsureServerKey` generated a new key on startup (or an existing key cannot decrypt stored rows), startup checks all `credentials` and `notification_channels` rows against available keys, logs **one clear startup warning** naming how many rows cannot be decrypted (e.g., `N credentials and M notification channels cannot be decrypted with the current server.key`), and API responses mark each affected row `needs_reentry: true` until re-entered by its owner/admin.
- **API response & export hygiene (`C4`):**
  - Decrypted secrets and `config_json` secret values are never returned in HTTP responses (masked/redacted indicators only) and never written into logs, error messages, `entries`, `archive.json`, or `jobs.payload_json`.
  - `db_backup` (`VACUUM INTO`) copies retain encrypted `credentials` and `notification_channels` rows (never plaintext). `export_bundle` (plain-folder and GEDCOM exports) MUST NEVER include `secrets/`, `credentials`, or `notification_channels`.

---

## 2. Background Job Worker (`jobs` table)

### Leasing, Fencing, Retries & Shutdown (`J1`)
- **Queue claim query:** Runs inside a short immediate SQLite write transaction (`MaxOpenConns(1)`):
  1. Select oldest eligible job where `(status = 'queued' AND run_after_utc <= now)` OR `(status = 'running' AND lease_expires_utc <= now)`, ordered by `run_after_utc ASC, created_utc ASC, id ASC LIMIT 1`.
  2. Atomically set `status = 'running'`, `attempts = attempts + 1`, `leased_by = workerID`, `lease_expires_utc = now + leaseTTL`, transitioning immediately to `status = 'failed'` (`last_error = 'lease expired after max_attempts'`) if an expired-lease retry would exceed `max_attempts`.
- **Lease TTL & heartbeat:** Default lease `2m`. Long-running handlers (`ffmpeg_proxy`, `whisper`, `export_bundle`) renew via a heartbeat ticker (`leaseTTL / 3`) updating `lease_expires_utc` `WHERE id = ? AND status = 'running' AND leased_by = ?`; if 0 rows match, cancel the handler context at once.
- **Lease fencing at commit (`J1`):** Because a worker can stall between its last heartbeat and commit:
  1. Under the target lock (`EntryLocker.Lock(entryID)` or `EntryLocker.LockArchive(archDir)`) and **before** writing `entry.state.json` or archive files, re-verify in SQLite that the job is still `status = 'running' AND leased_by = workerID AND lease_expires_utc > now`; if not, discard staged temp files and abort without touching disk.
  2. In the final SQLite transaction, update the job row with `WHERE id = ? AND status = 'running' AND leased_by = ?`; if `RowsAffected() == 0`, roll back the entire SQLite transaction and undo disk state changes cleanly.
- **Backoff & failure policy:**
  - Unknown `kind`: fail immediately (`status = 'failed'`, `last_error = 'unknown job kind: ...'`, no retry), matching `SCHEMA.md §4`.
  - Transient error when `attempts < max_attempts`: set `status = 'queued'`, `leased_by = NULL`, `lease_expires_utc = NULL`, `last_error = errMsg`, `run_after_utc = now + min(30s * 2^(attempts-1), 1h)`.
  - Permanent error or `attempts >= max_attempts`: set `status = 'failed'`, `leased_by = NULL`, `lease_expires_utc = NULL`, `last_error = errMsg`.
- **Deduplication:** Producers set deterministic `dedupe_key` (`proxy:<entryID>:<mediaID>`, `thumb:<entryID>:<mediaID>`, `whisper:<entryID>:<mediaID>`, `ots_stamp:<entryID>:<sha256>`, `ots_upgrade:<entryID>`, `world_capture:<utcDate>`, etc.) using `INSERT ... ON CONFLICT DO NOTHING` against `idx_jobs_dedupe`.
- **Graceful shutdown:** Cancel worker context -> stop claiming new jobs -> wait up to shutdown grace period for active handlers to finish cleanly or cancel -> exit without leaving partial target files.

### Startup Requeue Sweep After Rebuild/Restore (`J2`)
- Because `jobs` is `[db]`, deleting and rebuilding the database (`timestamp reindex`) or restoring a backup loses pending queued jobs. Startup reconciliation AND `Reindex` run a deterministic `RequeueMissingWork` sweep that enqueues (idempotently via `dedupe_key`) every missing derivative on live, unencrypted, non-fail-closed entries:
  - local media missing `proxy_relpath` -> `ffmpeg_proxy`;
  - local image/video media missing `thumb_400_relpath` or `thumb_1080_relpath` -> `thumb`;
  - media with `transcript_status = 'pending'` -> `whisper`;
  - non-deleted entries with `ots_status = 'none'` (when OTS sealing is enabled) -> `ots_stamp`;
  - non-deleted entries with `ots_status = 'pending'` -> `ots_upgrade`.

### Locking, Crash Safety, Idempotency & Encrypted/Fail-Closed Gate (`J3`, `J4`, `J5`)
- **Atomic disk outputs:** Derived files (`proxy.*`, `thumb_400.jpg`, `thumb_1080.jpg`, `transcript.words.json`, `captions.vtt`, `entry.json.ots`, world snapshot JSON) are written via `archive.WriteFileAtomic` (temp file + `fsync` + atomic rename), never modifying `entry.json`. Any `*.tmp-*` left by SIGKILL is ignored by readers and cleaned on startup.
- **Locking order (`AGENTS.md` / `J3`):** Workers run slow I/O (`ffmpeg`, `ffprobe`, HTTP transcription/OTS/world fetches) into staging/temp files without holding any lock or SQLite tx:
  - **Entry-scoped jobs** (`ffmpeg_proxy`, `thumb`, `whisper`, `ots_stamp`, `ots_upgrade`): acquire `EntryLocker.Lock(entryID)` **before** any SQLite tx, then re-verify entry existence, `deleted_utc IS NULL`, `ParseEntryForIndex` (`encryption_mode == 'none'` and `!AccessFailClosed` for media jobs), target `media.ID`, manifest SHA-256 (for `ots_stamp`), and job lease (`J1`).
  - **Archive-scoped jobs** (`world_promote`, and API updates to `world_adapters` in `archive.json`): acquire `EntryLocker.LockArchive(archDir)` (`J3`) **before** any SQLite tx, then re-check lease (`J1`) and write `archives/<slug>/world/<YYYY>/<YYYY-MM-DD>.json` or `archive.json` atomically before updating SQLite (`world_days`, `world_items`, `world_adapters`, `entries_fts.world_text`).
- **No derivatives for encrypted or fail-closed entries (`J4`):** Producers skip `ffmpeg_proxy`, `thumb`, and `whisper` for any entry whose `encryption_mode != 'none'` or `AccessFailClosed == true`. Workers re-check this under `EntryLocker.Lock(entryID)` immediately before running external tools/requests and again before committing; if an entry became encrypted or fail-closed after queueing, discard staged outputs and mark the job `'done'` (no-op). (Note: `ots_stamp`/`ots_upgrade` still stamp plaintext `entry.json` envelopes per `SCHEMA.md §5`.)
- **ffprobe metadata in `entry.state.json` (`J5`):** `ffprobe` outputs `{ "duration_sec", "width", "height" }` into `entry.state.json` under `media.<id>.probe`. `IndexEntryInTx` reads `probe.duration_sec`, `probe.width`, and `probe.height` when present, falling back to `entry.json` values otherwise. `entry.json` is never rewritten (`SCHEMA.md §0` rule 3).
- **`live == rebuilt` guarantee:** Every SQLite-indexed derived field (`proxy_relpath`, `thumb_400_relpath`, `thumb_1080_relpath`, `words_relpath`, `vtt_relpath`, `transcript_status`, `transcript_model`, `transcript_text`, `media.<id>.probe`, `ots.*`, world day snapshots, `world_adapters`) lives in `entry.state.json`, `world/<YYYY>/<YYYY-MM-DD>.json`, or `archive.json` so `timestamp reindex` reproduces identical SQLite rows without re-running jobs.

### Hardened `ffmpeg` & `ffprobe` Execution (`J6`)
- Always invoke `ffmpeg` and `ffprobe` directly via `exec.CommandContext` (never via a shell) with:
  - `-nostdin`
  - `-protocol_whitelist file`
  - Explicit `-format_whitelist` limited strictly to safe demuxers:
    `mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,mp3,wav,ogg,flac,image2,jpeg_pipe,png_pipe,webp_pipe`
    (`hls`, `concat`, `rtp`, `rtsp`, `http`, `pipe`, and all playlist/network demuxers are forbidden)
  - Input passed strictly as a validated absolute filesystem path inside the entry directory resolved via `archive.SafeJoinInside`, never a URL or relative path
  - Per-job context timeout (`exec.CommandContext`) and dedicated process group (`Setpgid: true`) killing `-pid` (`SIGKILL`) on timeout or cancellation.
- A target test feeds an HLS playlist disguised with an `.mp4` filename and asserts `ffmpeg`/`ffprobe` refuses it and no output file contains bytes from a planted local file (e.g. `secrets/server.key`).

---

## 3. Resumable Uploads (`tus` / `/data/staging/uploads/`)

### Layout & Proposed `uploads` Table (Migration `0005`)
- Add `filepath.Join(dataDir, "staging", "uploads")` (`0o700`) to `config.EnsureLayout` and keep `staging` enforced inside `config.CheckSingleFilesystem` so attaching renames directly into `archives/<slug>/.../media/<id>/` on the same filesystem.
- Add `uploads` table in migration `0005`:
  ```sql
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
  ```

### Auth, Single Writer & Exact `tus` 1.0.0 Responses (`U1`, `U2`, `U3`, `U4`)
- **`POST /api/v1/archives/{slug}/uploads`:** Requires authenticated archive member with write permission (`owner` or `contributor`, scoped token with `write`). Non-members get `404 {"error":"not found"}`; read-only archive members get `403`.
- **`HEAD`, `PATCH`, `DELETE /api/v1/archives/{slug}/uploads/{uploadId}`:** Require `upload.archive_id == acc.ArchiveID` **and** `upload.owner_user_id == p.UserID` (plus write scope). Missing, cross-archive, or another user's `uploadId` returns **byte-identical `404 {"error":"not found"}`**.
- **One writer per upload (`U1`):** Hold a per-`uploadId` mutex across the full `PATCH` (and `DELETE`/attach) operation so concurrent `PATCH` requests cannot write at the same offset. Under the mutex: validate `Upload-Offset == received_bytes`, write chunk bytes to the staging file, `fsync` the file, and update `received_bytes` (plus `status = 'complete'`, `detected_mime` via magic-byte inspection + extension allowlist match, and `sha256` once `received_bytes == expected_bytes`) in SQLite **only after `fsync` succeeds**.
- **Exact HTTP status codes (`tus` 1.0.0 / `U2`):**
  - Wrong or missing `Upload-Offset` on `PATCH` -> `409 Conflict`
  - `PATCH` body exceeding `Upload-Length` (or `MaxChunkBytes`) -> `413 Payload Too Large` (zero bytes written)
  - Wrong `Content-Type` on `PATCH` (must be `application/offset+octet-stream`) -> `415 Unsupported Media Type`
  - `Upload-Length` missing/negative or exceeding `MaxUploadBytes` on `POST` -> `413 Payload Too Large` (`400` if negative/non-integer syntax)
  - Over per-user staging quota on `POST` -> `413 Payload Too Large` with `{"error":"quota exceeded"}`
  - Insufficient free disk below server-wide floor on `POST` -> `507 Insufficient Storage`
  - Missing / foreign / cross-archive `uploadId` -> byte-identical `404 {"error":"not found"}`
- **Attach to entry by atomic `os.Rename` (`U3`):**
  - Attaching an upload to an entry validates ownership, `archive_id`, `status == 'complete'`, `received_bytes == expected_bytes`, on-disk size == `expected_bytes`, allowlisted extension (`jpg`/`jpeg`/`png`/`webp`/`heic`/`mp4`/`mov`/`webm`/`m4a`/`mp3`/`wav`/`ogg`/`opus`/`flac`/`age`), server-detected `detected_mime` matching extension (`M3`), and computes/verifies `sha256`.
  - Atomically claim the upload in SQLite/staging under the upload lock and move it into `<entryDir>/media/<mediaID>/original.<ext>` strictly via **`os.Rename`** (same filesystem) **before** writing `entry.json`.
  - If writing `entry.json` or committing the entry SQLite transaction fails, the request's own undo renames `<entryDir>/media/<mediaID>/original.<ext>` **back** to its staging path before removing the failed entry directory (`INVARIANTS.md` rule 3).
  - An upload attaches to **at most one** entry (`UPDATE uploads SET status = 'attached' WHERE id = ? AND status = 'complete'`).
- **`DELETE` of an attached upload (`U4`):** Removes **only** the row in `uploads` and **never** deletes or modifies the media file now stored inside `archives/`.

### Size Limits, Disk Floor & Cleanup (`U5`, `U6`)
- **Limits:** Default `MaxUploadBytes` = **2 GiB** per upload, `MaxUploadChunkBytes` = **64 MiB** per `PATCH` (enforced with `http.MaxBytesReader`), and per-user active (`uploading` + `complete` unattached) quota = **50 active uploads** / **5 GiB** total `expected_bytes`, checked in the same transaction as inserting the `uploads` row.
- **Server-wide free-space floor (`U6`):** Refuse `POST .../uploads` with `507 Insufficient Storage` whenever available filesystem space on `DataDir` minus `Upload-Length` would fall below a configurable floor (default **5 GiB**).
- **Cleanup job (`U5`):** Deletes expired staging files and rows (`status IN ('uploading', 'complete') AND expires_utc <= now`, default 24h TTL) **only** if the `uploadId` does NOT appear in any row's `drafts.upload_ids_json` (`SCHEMA.md §4` line 893). Cleanup also removes orphan staging files under `/data/staging/uploads/` that have no matching `uploads` row once file `mtime` is past the 24h TTL.

---

## 4. Outbound Requests & SSRF Policy (`internal/outbound`)

Every Phase 2 outbound HTTP client (`rss`, `openmeteo`, `citadelwire`, `TRANSCRIBE_URL`, HTTP-backed notification channels, and OTS calendars) MUST use one shared `internal/outbound` package.

### Network Policy, Proxies & DNS Rebinding Defense (`O1`, `O2`)
- **Scheme check:** Allow only `http` and `https` schemes before dialing (`file://`, `ftp://`, `gopher://`, `unix://`, etc. rejected). Require `https` when transmitting secrets/tokens unless explicitly configured as an admin-trusted local service.
- **Proxy bypass prevention (`O1`):** Explicitly set `Transport.Proxy = nil` on all standard/user-supplied transports so `HTTP_PROXY`/`HTTPS_PROXY` environment variables cannot divert connections or bypass IP validation. Admin integrations that explicitly require a proxy (e.g. CitadelWire over Tor) MUST specify that proxy explicitly in server configuration, never inheriting environment variables implicitly.
- **Dial-time IP validation (`O2`):** Validate destination IPs inside `net.Dialer.Control` / `DialContext` on the resolved IP immediately before `connect()` (preventing DNS rebinding). Convert IPv4-mapped IPv6 via `addr.Unmap()`.
- **Global unicast + explicit blocklist (`O2`):** A destination IP is allowed **only if** `addr.IsGlobalUnicast()` is true **and** it matches **none** of the following blocked ranges (unless explicitly permitted for an admin-configured integration):
  - Loopback: `127.0.0.0/8`, `::1/128`
  - Private / RFC1918: `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`
  - Link-local & cloud metadata: `169.254.0.0/16`, `fe80::/10`
  - Carrier-grade NAT: `100.64.0.0/10`
  - Unique Local IPv6 (ULA): `fc00::/7`
  - Embedded / tunneled IPv4 in IPv6: NAT64 (`64:ff9b::/96`, `64:ff9b:1::/48`), 6to4 (`2002::/16`), Teredo (`2001::/32`)
  - Benchmarking, IETF protocol & documentation ranges: `198.18.0.0/15`, `192.0.0.0/24`, `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`, `2001:db8::/32`
  - Unspecified, multicast, and broadcast/reserved: `0.0.0.0/8`, `::/128`, `224.0.0.0/4`, `ff00::/8`, `240.0.0.0/4`.
- **User vs admin endpoints:**
  - User-editable archive RSS URLs, user notification URLs, and public OTS calendars are strictly public global-unicast only.
  - Admin-configured server integrations (`TRANSCRIBE_URL`, `citadelwire`, SMTP relay) may target explicitly allowed local/private hosts only when configured by server admin config. Unit tests inject fake HTTP transports or an explicit test-only loopback policy; production defaults remain fail-closed.

### Redirects, Timeouts, Size Caps, `shoutrrr` & Non-Echoing Errors (`O3`, `O4`)
- **Redirects:** Maximum 5 redirects (`CheckRedirect`). Every redirect hop re-validates scheme + dial-time IP policy; `Authorization`, `Cookie`, and credential headers are stripped whenever scheme, host, or port changes.
- **Timeouts & response caps:** `DialTimeout` 10s, `TLSHandshakeTimeout` 10s, `ResponseHeaderTimeout` 15s, caller `context.WithTimeout` (20s default for feeds/weather/OTS/notifications; configurable up to 10m for `whisper`). Wrap every response body in `io.LimitReader(resp.Body, maxBytes+1)` (`2 MiB` feeds/weather, `1 MiB` OTS, `10 MiB` transcription JSON, `64 KiB` notification HTTP responses) and fail if exceeded.
- **`shoutrrr` host isolation (`O3`):** Because `shoutrrr` opens its own HTTP connections outside `internal/outbound`:
  - Only vendor-fixed-host services (`telegram`, `discord`, `pushover`, `slack`) may be dispatched through `shoutrrr`.
  - Services with user-chosen hosts (`ntfy`, `gotify`, `matrix`, and `webhook` channels) MUST be sent directly through TimeStamp's own `internal/outbound` HTTP client (applying the full dial-time SSRF, proxy, redirect, and size-cap policy), or rejected.
  - `generic://` through `shoutrrr` is forbidden.
- **Non-echoing errors (`O4`):** API responses and user-visible status fields (`notification_channels.last_error`, world adapter error status, fetch errors) expose only fixed generic messages (`"delivery failed"`, `"feed unreachable"`, `"transcription unavailable"`), never remote HTTP status codes, response bodies, IP addresses, or dial error strings (full details go to the server log only).

---

## 5. Transcription Privacy (`whisper` / `TRANSCRIBE_URL`) (`T1–T4`)

- **Encrypted entries (`SCHEMA.md §5`):** When `entry.encryption.mode != "none"`, never enqueue or execute server-side transcription (`transcript_status = 'skipped_encrypted'`).
- **Config-only local classification (`T2`):** `TRANSCRIBE_URL` is classified as **local** **only** if its URL host is a literal loopback IP (`127.0.0.1`, `::1`, or any parsed `netip.Addr.IsLoopback()`) **or** the admin explicitly set `TRANSCRIBE_LOCAL=true`. Everything else (including any non-literal hostname without `TRANSCRIBE_LOCAL=true`) is classified as **remote**. Classification never depends on DNS resolution.
- **Remote transcription privacy gates (`T1`, `T4`):**
  - If `TRANSCRIBE_URL` is **remote**, sending audio/video requires the server switch (`ALLOW_REMOTE_TRANSCRIPTION=true`) **and**:
    - For **`private`** and **`after_death`** entries: explicit per-entry owner opt-in (`allow_remote_transcription = true`, default `false`).
    - For **`family`** and **`public`** entries: explicit archive-level opt-in (`allow_remote_transcription = true`, default `false`), set only by an archive `owner` and stored in `archives/<slug>/archive.json`. Admin config alone is never sufficient, and archive-level opt-in never authorizes `private` or `after_death` entries.
- **Where per-entry opt-in lives (`T4`):** Per-entry `allow_remote_transcription` may be set **only** by the entry's owner and is stored inside that entry's `entry.state.json` (so `reindex` restores it from disk). `ShareEntryCopy` and `ReviseSharedCopy` **never** inherit `allow_remote_transcription`.
- **Send-time evaluation under lock (`T3`):** The worker evaluates the complete privacy gate (encryption mode, `AccessFailClosed`, current entry `visibility`, server switch, and current archive/entry opt-in) **under `EntryLocker.Lock(entryID)` immediately before sending bytes**. If a source entry was narrowed to `private` after the job was queued, or opt-in was turned off, the worker sends zero bytes, sets `transcript_status = 'none'` (or `'skipped_encrypted'`), and marks the job `'done'`.
- **Minimal upload payload:** Transmit only the raw audio/media bytes with a generic filename (`audio.m4a` / `media.bin`) and optional language hint — never `entry.id`, `title`, `body`, `caption`, `location`, `owner_username`, or `tags`.

---

## 6. Media Streaming (`GET /api/v1/media/{mediaId}/original|proxy|thumb|words.json|captions.vtt`) (`M1–M3`)

### Auth, Visibility, Unlock & Fail-Closed Parity (`hidden == missing`)
- Resolve `{mediaId}` via `media_assets JOIN entries` and enforce **every** entry access rule identically to `GET /api/v1/entries/{id}`:
  - Caller membership in `entries.archive_id` and token archive/visibility/scope checks
  - Soft-deleted entries (`entries.deleted_utc IS NOT NULL`): owner-only consistent with entry reads
  - `visibility` (`private`, `after_death`, `family`, `public`) and `unlock_at_utc > now` (denies non-owners while locked)
  - `entries.encryption_mode != 'none'` (denies non-owners across all routes; owner may fetch `original` ciphertext only, never server-derived `proxy`/`thumb`/`words.json`/`captions.vtt`)
  - Fail-closed manifests (`AccessFailClosed`): denies non-owners across all 5 media routes.
- **Authorize first, single `404` (`Rule 8`):** Access control runs **before** validating query parameters such as `?w=` on `/thumb`. Any missing `mediaId`, wrong archive, hidden visibility, insufficient token scope, future unlock, ungenerated derived file, or missing `words.json`/`captions.vtt` MUST return the byte-identical `404 {"error":"not found"}` response. Once authorized, `/thumb` accepts omitted `w` (defaulting to `400`), `w=400`, or `w=1080`, returning `400` for any other `w`.

### Range Streaming, Server-Detected Types, Sandbox CSP & Caching (`M1`, `M2`, `M3`)
- **Path confinement:** Resolve `entryDir` from `manifest_relpath` inside `archives/` and resolve every served file (`original_relpath`, `proxy_relpath`, `thumb_400_relpath`, `thumb_1080_relpath`, `words_relpath`, `vtt_relpath`) strictly through `archive.SafeJoinInside(entryDir, relpath)`.
- **HTTP Range streaming:** Serve files directly via `http.ServeContent` (`Accept-Ranges: bytes`, `206 Partial Content`, `416 Range Not Satisfiable`) without buffering full videos in memory.
- **Server-detected Content-Type (`M3`):** Inline vs download disposition is decided strictly from the **server-detected MIME type** (sniffed from magic bytes on upload/index and cross-checked against the extension allowlist), never trusting uploader-supplied `Content-Type` or unverified manifest `mime` alone. Any mismatch or non-allowlisted/scriptable type (including `image/svg+xml`, `text/html`, `application/xml`, `text/javascript`, `application/octet-stream`) is served as `Content-Type: application/octet-stream` with `Content-Disposition: attachment; filename="media"`.
- **Security headers (`M2`):** Set on **every** media response:
  - `X-Content-Type-Options: nosniff`
  - `Content-Security-Policy: sandbox; default-src 'none'`
- **`Cache-Control` (`M1`):** Never emit `public` on any media response:
  - For `private`, `after_death`, future-`unlock_at_utc`, encrypted (`encryption_mode != 'none'`), soft-deleted, or fail-closed entries:
    ```
    Cache-Control: private, no-store
    Vary: Authorization, Cookie
    ```
  - For unlocked, unencrypted `family` and `public` entries:
    ```
    Cache-Control: private, no-cache
    Vary: Authorization, Cookie
    ```
    (`http.ServeContent` handles conditional revalidation via `ETag`/`Last-Modified` so shared caches never retain or serve deleted/narrowed media.)

---

## 7. Email Sending & Account Recovery Rate Limits (`G1`)

- **`POST /api/v1/auth/password-reset`:**
  - Enforces **both** the per-client-IP request-rate limiter (`s.limiter`, answering `429` if exceeded) **and** a bounded per-normalized-email-address outbound send cap of **at most 3 sends per address per hour** (sliding window; bounded capacity so nonexistent addresses cannot bloat memory).
  - When a request passes the per-IP request limit, `POST /api/v1/auth/password-reset` **always returns `202 Accepted` with an identical response body** whether the email belongs to an account, has `email_reset_allowed = 0`, is unverified, or has exceeded the 3/hour per-address send cap (silently suppressing the email when over cap).
- **Email verification & channel verification sends:** Enforce the same 3-per-address-per-hour ceiling and per-IP rate limit on outbound verification emails.
- **`POST /api/v1/auth/password-reset/confirm`:** Goes through the single password limiter (`SCHEMA.md §8`, Security mechanism 1) and revokes all existing sessions, tokens, and trusted devices on success (`INVARIANTS.md` rule 15).

---

## 8. Conflict: Phase 1 Step-Up Guard vs Phase 2 `/api/v1/admin/credentials`

- **Observed failure:** Running `go test -count=1 ./...` fails exclusively on `TestInvAuthR4AdminCredentialRoutesNeedOwnStepUp` (`internal/api/inv_auth_r4_stepup_test.go:60-65`):
  - The Phase 1 guard inspects every registered route whose lowercase pattern contains `"/admin/"`, `"role"`, or `"/members"`, and reports `[R4-A3] route ... looks like an admin credential or role change but has no step-up case in TestInvAuthR4AdminCredentialRoutesNeedOwnStepUp; add one` for `GET`, `POST`, `PUT`, and `DELETE /api/v1/admin/credentials` / `/{id}`.
- **Why both protected tests cannot pass unmodified:**
  - `internal/api/inv_auth_r4_stepup_test.go` is a protected `inv_*_test.go` file (`AGENTS.md` forbids modifying `inv_*_test.go` without explicit authorization).
  - At the same time, `SCHEMA.md` §8 ("Server credentials", lines 1276–1281) specifies that `GET/POST/PUT/DELETE /api/v1/admin/credentials*` require only an admin session (`invAuthClassAdmin` / `withHumanAuth` admin role check) with no step-up proof, and protected Phase 2 test `TestInvP2SecCredentialsEncryptedAndBoundToRow` (`internal/api/inv_p2_secrets_test.go:335, 369, 459`) calls `GET`, `POST`, and `PUT` with a plain admin `Bearer` token and no `current_password` or `X-TimeStamp-Step-Up` header.
- **Proposed fixes (awaiting user authorization):**
  - **Option A (Recommended — matches `SCHEMA.md` §8 & `inv_p2_secrets_test.go`):** Keep `/api/v1/admin/credentials*` gated by human admin session auth without step-up, and update `TestInvAuthR4AdminCredentialRoutesNeedOwnStepUp` so `INVARIANTS.md` rule 14 continues to guard *account* credential/role admin routes (`/api/v1/admin/users/...`) while listing `GET/POST/PUT/DELETE /api/v1/admin/credentials*` (external integration secrets, not user sign-in credentials) outside the R4 step-up requirement (or checking non-admin `403`/token `401` only).
  - **Option B:** Require R4 step-up (`s.verifyStepUp`) on `POST/PUT/DELETE /api/v1/admin/credentials*`, exclude read-only `GET /api/v1/admin/credentials` in `inv_auth_r4_stepup_test.go`, and update `TestInvP2SecCredentialsEncryptedAndBoundToRow` + `inv_auth_routes_test.go` (`ctrlSkip: true`) to supply `current_password` step-up.

---

## 9. Protected Test File Edits (Phase 2 Route & Matrix Tables)

Recorded per `PHASE2_PROPOSALS_REVIEW.md` (P2-R3) so every change to an `inv_*_test.go` file in Phase 2 is documented and auditable:

1. **`internal/api/inv_auth_routes_test.go` (`invAuthRouteTable`):**
   - Appended route-class entries for all new Phase 2 endpoints: `POST /api/v1/auth/password-reset`, `POST /api/v1/auth/password-reset/confirm`, `POST /api/v1/auth/email-verify/confirm` (`invAuthClassPublic`); `GET/POST/PUT/DELETE /api/v1/me/notifications/channels*` and `/test` (`invAuthClassHuman`); `GET/POST/PUT/DELETE /api/v1/admin/credentials*` (`invAuthClassHuman`); `GET/PUT /api/v1/archives/{slug}/world/adapters` (`invAuthClassRead` / `invAuthClassWrite`); `POST/HEAD/PATCH/DELETE /api/v1/archives/{slug}/uploads*` (`invAuthClassWrite`); and `GET /api/v1/media/{mediaId}/original|proxy|thumb|words.json|captions.vtt` (`invAuthClassRead`).
2. **`internal/api/inv_priv_sweep_test.go` (`invPrivExcludedRoutes`):**
   - Classified non-record/account/admin/staging routes (`password-reset*`, `email-verify/confirm`, `me/notifications/channels*`, `admin/credentials*`, `world/adapters`) and noted `uploads*` and `media/{mediaId}/*` as covered for `hidden == missing` parity by `TestInvP2UpWhoMayTouchAnUpload` and `TestInvP2MediaHiddenEqualsMissing`.
3. **`internal/api/inv_store_r4_inject_test.go` (`invStoreR4InjectTables`, `invStoreR4Ops`, `covered`, `dbOnly`):**
   - Added `"world_adapters"` to `invStoreR4InjectTables`, added `world-adapters-put` (`must: ["world_adapters"]`) to `invStoreR4Ops()` and `covered` to verify SQLite failure injection rolls back `archive.json` cleanly, and listed `POST/PATCH/DELETE /api/v1/archives/{slug}/uploads*` in `dbOnly` (staging files live in `staging/uploads/`, never `archives/`).
4. **`internal/api/inv_auth_r4_stepup_test.go` (`invAuthR4StepUpExempt`, `TestInvAuthR4StepUpExemptRoutesStayAdminOnly`):**
   - Updated during §8 review (Option A) to exempt the four `/api/v1/admin/credentials*` routes from R4 step-up while verifying they reject non-admin members and minted tokens.
