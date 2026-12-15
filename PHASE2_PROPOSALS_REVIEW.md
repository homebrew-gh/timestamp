# Review of PHASE2_PROPOSALS.md

Review of Neon's `PHASE2_PROPOSALS.md` (commit `7ca8111`), written against `SCHEMA.md`, `INVARIANTS.md`, `ROADMAP.md` Phase 2, and the current code.

## Verdict

**Approved with changes.** All six mechanisms asked for are covered, and most of the design can go into the spec as written. The items under "Changes required" must be folded in first. Each is either a gap that would become a real bug or a place where the proposal offers two options instead of one mechanism. After that, the reviewer turns the result into `SCHEMA.md` text, `INVARIANTS.md` rules and failing target tests, the same way round 5 worked. Milestones 1–6 code starts after that.

Severity in this review follows the Phase 1 bar: **(must)** = data loss, a privacy leak or account takeover reachable through ordinary use, or an unspecified choice that would otherwise be invented in code; **(should)** = cheap hardening worth taking now.

---

## 1. Credential encryption

**Accepted as written:**
- XChaCha20-Poly1305 with a fresh random 24-byte nonce per write.
- An HKDF subkey per purpose.
- The binary and JSON envelopes.
- Associated data binding each secret to its row.
- Fail closed when the key is missing or wrong.
- Secrets never returned by the API or written to logs.
- `credentials` and `notification_channels` stay `[db]` (SCHEMA already marks them so). A rebuild from disk doesn't bring them back, and that is expected.

**Changes required:**
- **C1 (must): one rotation mechanism, with crash recovery.** Step 4 offers two endings (delete `.prev`, or keep it and finish lazily), and nothing says what startup does after a crash between the SQLite commit and the key rename. Specify:
  1. Write `server.key.next` (fsync file and directory).
  2. Re-encrypt every row in one transaction and commit.
  3. Rename `server.key` to `server.key.prev`, then `server.key.next` to `server.key`, fsyncing the directory after each rename.
  4. Delete `server.key.prev` only after a successful start with the new key.

  At startup, decryption picks the key by the envelope's `kid` from {`server.key`, `server.key.next`, `server.key.prev`}. If `server.key.next` exists, startup finishes the rename when any row's `kid` matches it, and deletes it otherwise. Rotation runs offline only (the data-dir lock is held); no live-server rotation path in Phase 2.
- **C2 (should): don't publish a hash of the root key.** Use `kid = HKDF(server.key, info="timestamp:secrets:v1:kid")[:8]`, not `SHA256(server.key)[:8]`. It costs nothing and keeps the raw key out of every row.
- **C3 (must): `EnsureServerKey` generates a new key when the file is missing.** Today that is silent. After a restore without `secrets/`, every secret becomes undecryptable with no explanation. The server must log one clear startup warning naming how many rows can't be decrypted, and show `needs_reentry` on each one, as the proposal says.
- **C4 (should): the database backup job and exports.** `db_backup` copies hold encrypted secrets; `export_bundle` must never include `secrets/`, the `credentials` table or `notification_channels`. Say so.

## 2. Background job worker

**Accepted as written:**
- The claim query.
- Lease TTL plus heartbeat that cancels the handler when the lease is lost.
- The backoff formula; unknown kinds fail at once.
- `dedupe_key` producers.
- Slow work outside every lock, then lock, re-check and commit.
- Writing every derived file atomically.

**Changes required:**
- **J1 (must): fence the commit on the lease.** The heartbeat stops a stale worker most of the time, but not between its last heartbeat and its commit. The final transaction must update the job with `WHERE id = ? AND status = 'running' AND leased_by = ?`, and roll back everything in that transaction if 0 rows match. The disk step under `EntryLocker` must re-check the lease too before writing `entry.state.json`.
- **J2 (must): a rebuild loses the queue.** `jobs` is `[db]`, so after `reindex` or a restore, pending proxies, transcripts and OTS upgrades are simply forgotten, and entries stay *Sealing…* forever. Specify a startup sweep (also run after `reindex`) that enqueues, by `dedupe_key`, every job whose output is missing:
  - media with no proxy or thumbnail;
  - transcript status `pending`;
  - OTS status not `sealed`;
  - and so on.
- **J3 (must): use the right lock for archive-level files.** World snapshots (`world/<YYYY>/<date>.json`) and `world_adapters` in `archive.json` are not inside an entry, so `EntryLocker.Lock(entryID)` doesn't protect them. Those writes take `LockArchive`, and the rest of the commit order is unchanged.
- **J4 (must): never generate derivatives for encrypted or fail-closed entries.** Producers skip entries whose encryption mode isn't `none` and entries marked `AccessFailClosed`. The worker re-checks this under the lock, in case the entry changed after queueing.
- **J5 (must): `MediaState` lacks `duration_sec`, `width` and `height`.** The proposal noticed this. Decision: ffprobe results go into `entry.state.json` as `media.<id>.probe {duration_sec, width, height}`. The index takes the probe value when present, otherwise what `entry.json` says. `entry.json` is never rewritten (SCHEMA §0 rule 3).
- **J6 (must): harden ffmpeg and ffprobe against hostile files.** A family member's "video" can be an HLS or concat playlist that makes ffmpeg read other local files into a thumbnail or proxy, which would leak, for example, `/data/secrets/server.key`. Always run with:
  - `-nostdin`;
  - `-protocol_whitelist file`;
  - an explicit `-format_whitelist` of the allowed demuxers (mov/mp4/m4a, matroska/webm, mp3, wav, ogg, flac, image2/jpeg/png/webp; never hls, concat or any playlist demuxer);
  - the input given as an absolute path inside the entry folder, never a URL;
  - a per-job timeout and a killed process group on cancel.

  A target test feeds an HLS playlist disguised as `.mp4` and asserts that no output contains the bytes of a planted file.

## 3. Resumable uploads

**Accepted as written:**
- The `uploads` table, `[db]`.
- Upload IDs answer the same 404 when missing, in another archive or another user's.
- Checks on attach (complete, sizes match, hash checked).
- The extension allowlist.
- The 2 GiB per-upload limit, chunk cap, and per-user quota checked in the same transaction as the insert.
- Cleanup never deletes an upload a draft still lists.

**Changes required:**
- **U1 (must): one writer per upload.** Two `PATCH` requests at the same offset would both write. Hold a per-upload mutex for the whole `PATCH`. The offset check and the append happen under it, and `received_bytes` is updated only after the bytes are fsynced.
- **U2 (must): exact status codes, per tus 1.0.0.**
  - Wrong `Upload-Offset` → `409`.
  - A body that would pass `Upload-Length` → `413`, nothing written.
  - Wrong `Content-Type` on `PATCH` → `415`.
  - `Upload-Length` over the limit on create → `413`.
  - Over quota → `413` with `{"error":"quota exceeded"}`.

  Replace the "(`400`/`409`/`413`)" list with this table.
- **U3 (must): attaching uses one mechanism, rename.** Drop "`LinkOrCopy` (or atomic rename)". Attaching renames the staging file into the entry's media folder (same filesystem, already required) before `entry.json` is written. If the database step then fails, the request's own undo renames it back (INVARIANTS rule 3). An upload is attached to at most one entry, so there is never a second copy to keep.
- **U4 (must): `DELETE` of an attached upload removes only the row.** It never touches the file, which belongs to the entry now.
- **U5 (should): orphans in staging.** After a rebuild, or after a crash between creating the file and inserting the row, staging files exist without a row. Cleanup also removes staging files with no row whose modification time is past the TTL.
- **U6 (should): a server-wide floor.** Refuse new uploads (`507`) when free space on the data filesystem would drop below a configured floor (default 5 GiB), so several users within quota can't fill the disk the archive lives on.

## 4. Outbound requests (SSRF)

**Accepted as written:**
- One shared `internal/outbound` client.
- Only http and https.
- The IP check inside the dialer, not before the DNS lookup.
- The blocked ranges listed.
- User-supplied URLs public-only; admin-configured integrations may name local targets.
- Redirects capped and re-checked, with credentials stripped on a host change.
- Timeouts and response-size caps.

**Changes required:**
- **O1 (must): ignore proxy environment variables.** Go's default transport honours `HTTP_PROXY`/`HTTPS_PROXY`. With a proxy set, the dialer checks the proxy's address, not the destination, and every rule above is bypassed. Set `Transport.Proxy = nil` for user-supplied URLs. Admin integrations that need a proxy (Citadel Wire over Tor) name it explicitly in server config.
- **O2 (must): IPv6 prefixes that carry an IPv4 address.** Block NAT64 `64:ff9b::/96` and `64:ff9b:1::/48`, 6to4 `2002::/16` and Teredo `2001::/32`, or decode the embedded IPv4 address and check that. Add `198.18.0.0/15`, `192.0.0.0/24`, `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24` and `2001:db8::/32`. Safest shape: allow only addresses that are global unicast and in none of the blocked ranges.
- **O3 (must): shoutrrr can't be held to the policy.** It makes its own HTTP connections, so checking the URL first is still open to DNS rebinding. For user-supplied channels:
  - services whose host is fixed by the vendor (Telegram, Discord, Pushover, Slack) may go through shoutrrr;
  - services with a user-chosen host (ntfy, Gotify, Matrix, generic webhook) must be sent by TimeStamp's own `internal/outbound` client, or be refused.
  - `generic://` through shoutrrr is not allowed.
- **O4 (should): errors don't echo.** What a user sees after a failed fetch or webhook is a fixed message (`"delivery failed"`, `"feed unreachable"`), never the remote status, body or connection error. Those go to the server log only. Otherwise the error text becomes a way to scan the home network.

## 5. Transcription privacy

**Accepted as written:**
- Never transcribe encrypted entries (`skipped_encrypted` is already in the schema's CHECK).
- `private` and `after_death` audio goes to a remote service only with both the server switch and the owner's opt-in.
- Send only the audio with a generic file name and no entry data.

**Changes required:**
- **T1 (must): family audio leaves the house too.** A family entry's audio belongs to the whole family. Remote transcription of `family` and `public` entries needs the server switch **and** an archive-level setting the archive owner turns on (stored in `archive.json`). Admin config alone isn't enough.
- **T2 (must): decide "local" from config only.** Classifying by "resolves to loopback" changes with DNS. `TRANSCRIBE_URL` is local only if its host is a literal loopback IP or the admin set `TRANSCRIBE_LOCAL=true`. Everything else is remote.
- **T3 (must): check at send time.** The gate is evaluated when the worker is about to send, under the entry lock, against the entry's current visibility, encryption and opt-in, not when the job was queued. An entry narrowed to private after queueing must not be sent.
- **T4 (must): where the opt-in lives.** `allow_remote_transcription` is set only by the entry's owner. It is stored in that entry's `entry.state.json`, so it is rebuilt from disk. A shared copy never inherits it.

## 6. Media streaming

**Accepted as written:**
- Every media route uses exactly the same access check as reading the entry: visibility, scopes, time lock, encryption, fail closed, soft delete.
- One identical 404 for every hidden or missing case, derived files not generated yet included.
- Authorize before validating `?w=` (resolve the open question in the proposal as "yes, authorize first").
- Path confinement through `SafeJoinInside`.
- `http.ServeContent` for ranges.
- `nosniff`, and download-only for anything scriptable.

**Changes required:**
- **M1 (must): no `public` caching.** `Cache-Control: public, max-age=3600` lets a shared cache keep serving a photo for an hour after its owner deletes it or narrows it. Use `private, no-cache` with `Vary: Authorization, Cookie` for every visibility, and `private, no-store` where the proposal already says so.
- **M2 (should): a sandbox header on every media response.** `Content-Security-Policy: sandbox; default-src 'none'`. Even if a file's type is mislabelled, nothing in it can run as a page from the app's origin.
- **M3 (must): the served type comes from the server, not the uploader.** Inline serving is decided from the type the server detected on arrival (magic bytes checked against the extension allowlist), never the client's `Content-Type` or the stored `mime` alone. A mismatch is served as a download.

---

## Gap not covered by the proposals

- **G1 (must): email sending needs limits.** Phase 2 turns on password-reset links and email verification. `POST /auth/password-reset` always answers `202`, so without a limit anyone can make the server mail a family member's inbox thousands of times. Limit sends to at most 3 per address per hour, and use the request-rate limiter per client address. Over the limit, the endpoint still answers `202` and silently sends nothing. Reset confirm goes through the one password limiter (§8, mechanism 1), as already specified.

## Next steps

1. Neon folds C1–C4, J1–J6, U1–U6, O1–O4, T1–T4, M1–M3 and G1 into `PHASE2_PROPOSALS.md`, or answers any item it disagrees with in writing there.
2. The reviewer turns the agreed text into `SCHEMA.md` (a new "Phase 2 mechanisms (normative)" section), `INVARIANTS.md` rules, and failing target tests.
3. Milestones 1–6 start against those.
