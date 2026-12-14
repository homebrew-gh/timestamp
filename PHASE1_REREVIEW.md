# Phase 1 re-review (13 Dec 2026)

Re-review of Neon's commit `1ce2e91` ("Remediate PHASE1_REVIEW.md…") against [PHASE1_REVIEW.md](PHASE1_REVIEW.md).

**Method.** Each original exploit was ported to the new code and run again, without first reading Neon's tests or commit message. Fresh attacks were then aimed at the new code. The real binary was run end to end, including 200 real `SIGKILL`s against the server. For a sample of Neon's own tests, I checked that each one fails on the old commit `bf16d8c`.

**Verdict.** Real progress. Every original exploit now fails, the tests are genuine, and four of the five structural fixes were actually built. But Phase 1 is still not done:

- With the **default `./data` setting, creating any entry fails**. This is a regression.
- One new privacy hole lets any family member read another person's private entries. It was already in `bf16d8c`, and the first review missed it.
- Several fixes opened new holes.

Phase 1 stays "In review".

"Confirmed" means the bug was reproduced against `1ce2e91`.

## Scorecard: original findings

| # | Finding | Status |
|---|---|---|
| 1 | Read-only token takes over the account | **Fixed.** One `withHumanAuth` gate covers account, token, admin and invite routes. |
| 2 | NIP-98 `u` host spoof | **Partly.** Fixed by default, but `--trust-proxy` reopens it (new A3). |
| 3 | Path traversal | **Fixed.** API dates, `owner_username` on disk and media relpaths are all checked. |
| 4 | Open bootstrap | **Fixed.** The HTTP route is gone, and `BEGIN IMMEDIATE` gives 1 admin out of 8 concurrent calls. |
| 5 | Concurrent edits lost | **Fixed within one process.** Not across two `serve` processes (new B3). |
| 6 | Disk rebuilt from DB | **Fixed.** Unknown fields in `entities.json` and `archive.json` are still dropped (C6). |
| 7 | Last private item promoted breaks reindex | **Fixed.** A crash between the two file writes can still leave it in both (C8). |
| 8 | Bad values written to disk first | **Partly.** Fixed for entries. Not for shared events, uniqueness rules, or `recorded_utc` and timezone (B4, C1). |
| 9 | Reindex wipes DB-only data | **Fixed.** New hole: a missing `archive.json` still wipes them (B7). |
| 10 | Reindex all-or-nothing | **Partly.** Only a torn `entry.json` is forgiven. Duplicates still abort, and the forgiveness loses data (B7). |
| 11 | No startup reconcile | **Partly.** Works with an absolute `--data` (200 real kills, clean every time), but repairs only some columns (B6) and breaks with relative paths (A1). |
| 12 | Unknown fields dropped | **Partly.** Top-level and nested objects are kept; fields inside array items are lost (C6). |
| 13 | Draft Done widens visibility | **Fixed.** PATCH and Done share `reviseEntryCore`. |
| 14 | Token visibilities not enforced | **Fixed for entries and drafts.** Not for entities, shared events or export (A4, A5). |
| 15 | 403 vs 404 existence oracle | **Fixed.** Byte-identical 404s across 10 routes and 4 kinds of hidden entry. |
| 16 | No way back in after DB loss | **Fixed.** `reclaim` works, but the documented flag form fails (B8), and it doesn't revoke old access (B9). |
| 17 | World-readable DB and backups | **Fixed** (`0600`, fsync). |
| 18 | Backup schedule and restore | **Fixed.** Startup and hourly checks, 14 kept, `restore` exists. Restore itself is weak (B5). |
| 19 | Sessions, logout, cookie, CSRF | **Fixed.** Login CSRF remains (C3). |
| 20 | Credential changes don't end access | **Fixed.** Nostr-only accounts have a new gap (B1). |

Should-fix items:
- **Fixed:** login timing, rate limiting (with new problems, A2 and B10), owner export of time-locked entries, `unlock.at_utc`, `drafted_by`, re-share duplicates, `If-Match`, transcript-correction keys, drafts surviving hard delete, export manifest and hashes, temp-file cleanup, `ttl_seconds`, `nostr_dm` channels, `writeError` (mostly).
- **Not fixed:** pin date check, public → family narrowing, encrypted entries in share and edit (B11), email-change verification (B2).

## Must fix

### A. Critical

1. **The default data folder breaks entry creation.** CONFIRMED by running the binary.
   - With `--data ./data` (the default), every `POST /entries` returns 500 and leaves an orphan `entry.json` behind. Narrowing moves and startup folder moves fail silently the same way.
   - Cause: `SafeJoinInside` (`validate.go:89`) returns an absolute path, and `filepath.Rel(relative, absolute)` then fails (`handlers_entries.go:980`, `reconcile.go:122`).
   - Fix: make `DataDir` absolute once at startup, and keep path helpers consistent.
   - Neon's tests only used absolute temp folders, so they missed this.
2. **Anyone can lock any account out of signing in.** CONFIRMED.
   - Password: 30 wrong logins from 30 IPs give the owner 429 on the correct password.
   - Nostr is worse: `handlers_auth.go:74` charges the account limit on the unsigned `ev.PubKey` before checking the signature. So junk events naming the victim's key block their real sign-in.
   - Fix: rate-limit Nostr only after the signature verifies; count failures per (account, IP) with backoff; never block a correct credential from a different IP.
3. **`--trust-proxy` reopens the NIP-98 host spoof.** CONFIRMED.
   - `server.go:173-180` lets `X-Forwarded-Host` override the public URL's host, trusted from any peer.
   - Fix: the public URL is authoritative for scheme and host, always. Trust forwarded headers only from configured proxy addresses.
4. **Any contributor can read another person's private entries through `external_id`.** CONFIRMED.
   - Where: `handlers_entries.go:289-305`. The idempotency lookup has no owner or visibility filter.
   - Repro: Alex POSTs an entry with Sam's `external_id` and gets back Sam's private entry, title and body, with 201. It also works through draft Done and on after_death and time-locked entries.
   - This was in `bf16d8c` and the first review missed it.
   - Fix: scope the lookup to `owner_user_id = caller` and add a unique index on (archive, owner, external_id).
5. **Private exports land inside the folder tree that reindex and reconcile scan.** CONFIRMED.
   - Where: exports go to `private/<u>/exports/` (`folder.go:84`).
   - After one private export, reindex aborts with a duplicate entry ID. Worse, startup reconcile re-points the live entry at the export copy: the next PATCH returned 200 and edited the copy, not the real entry.
   - Fix: put exports outside the `family/`, `private/` and `legacy/` folders (e.g. `exports/<user>/`), and skip `exports` in both walks.

### B. High and medium

1. **A stolen session of a Nostr-only user can plant a password the victim can't remove.** CONFIRMED.
   - Where: `service.go:1003-1008` skips the current-password check when the account has none.
   - Fix: require a fresh NIP-98 proof in place of `current_password` when no password exists.
2. **Email changes apply without verification, so addresses can be squatted.** CONFIRMED.
   - Mallory set her email to Bob's address; Bob's real invite then failed with 401.
   - Fix: keep the new email pending until it's verified; match invites only against verified emails. If verification waits for SMTP (Phase 2), refuse email changes until then.
3. **Two `serve` processes can share one data folder.** CONFIRMED.
   - Where: `main.go:96` takes a shared lock.
   - Repro: two servers lost an edit, and each server's startup cleanup can delete the other's in-flight temp files.
   - Fix: `serve` takes an exclusive lock.
4. **Disk is still written before DB uniqueness checks.** CONFIRMED.
   - A duplicate entity `external_id` returns 409 but leaves an orphan in `entities.json`, and reindex then aborts.
   - Duplicate media IDs across entries are accepted live, and then abort reindex.
   - Shared-event `date_precision: "circa"` is written to disk and then returns 500.
   - Fix: check uniqueness before writing, and undo the disk write if the DB step fails.
5. **The restore drill still fails.** CONFIRMED.
   - After restoring a stale backup:
     - entities and mentions created after the backup are missing from the DB;
     - an entry hard-deleted after the backup comes back as a ghost (listed, but GET → 500);
     - an entry soft-deleted after the backup reappears;
     - `sync_epoch` doesn't rotate.
   - Fix: `restore` should run a full reindex (or a full reconcile across all tables, including state and deleted folders) and rotate `sync_epoch`.
6. **Reconcile repairs only some columns.** CONFIRMED.
   - Where: `reconcile.go:223` checks hash, revision, visibility and path only.
   - A crash after a revision that changed mentions, type, location or links leaves the DB wrong, and once the hash matches it's never repaired.
   - Fix: reuse the handlers' full indexing function.
7. **The forgiving reindex drops data it should keep.** CONFIRMED.
   - A corrupt revision file drops the healthy current entry.
   - `schema_version: 2` entries and entries with a null timezone are dropped, which breaks rule 9.
   - A missing `archive.json` cascade-deletes drafts, preferences and invitations.
   - Bad files aren't quarantined, and `serve` discards the warnings (`server.go:51`).
   - Fix:
     - index the current `entry.json` even when a revision is bad;
     - index newer schema versions read-only;
     - never delete an archive row whose folder exists;
     - move bad files to a quarantine folder and keep the warnings.
8. **`reclaim` and `restore` misread their flags.** CONFIRMED.
   - `timestamp reclaim -data /srv/data -username sam` takes the data path as the username. It then creates an empty database in a stray folder called `-username` and says "not found".
   - `restore -data X <backup>` fails with a confusing layout error.
   - `extractFirstPositional` (`main.go:333`) treats a flag's value as the positional argument.
   - Fix: parse flags first, then use `fs.Arg(0)`. Test through the real command line.
9. **`reclaim` leaves old access alive and revives disabled accounts.** CONFIRMED.
   - After a reclaim, old sessions and tokens still work.
   - A `disabled` account is set back to `active` with no new credential.
   - `--password-prompt` echoes the password.
   - Fix: revoke the user's tokens, require an explicit flag to re-enable a disabled account, and read the password without echo.
10. **The rate limiter can be bypassed and never forgets.** CONFIRMED.
    - It uses the left-most, client-controlled `X-Forwarded-For` entry: 50 rotated requests went through with 0 limited.
    - Keys are never evicted: 100,000 keys were all still held after 24 simulated hours.
    - Fix: take the right-most entry not added by a trusted proxy, and sweep old keys.
11. **Encrypted entries.** CONFIRMED.
    - Share copies the `encryption` block without `payload.json.age`, so the family copy is broken.
    - PATCH or Done writes plaintext into an encrypted manifest.
    - Fix: refuse both in Phase 1.
12. **Permission gaps outside entries.** CONFIRMED.
    - A family-only token can make a private entity or shared event archive-wide, and can create private entities (`handlers_entities.go:220, 561`).
    - A family-only token can export private entries: `folder.go:74` forces `IncludeOwnPrivate` after the handler masked it.
    - A read-only token can PUT preferences and archive display defaults and trigger exports (`handlers_archives.go:178, 225, 255`).
    - An archive-limited write token can create new archives (`:118`).
    - Fix: build the other half of root cause 3. Check scope per route class in middleware, add `loadVisibleEntity` and `loadVisibleEvent` helpers with the token check, and check `AllowsVisibility` inside `ExportFolder`.
13. **Restoring soft-deleted private entries regressed.** CONFIRMED.
    - Restore now loads through the reader's visibility filter. An admin restoring someone's soft-deleted private entry gets 404 (it was 200 before), and a non-admin owner gets 403 on their own entry.
    - Fix: allow the owner or an admin, and return only a status.

### C. Lower

1. Validation:
   - `recorded_utc` and `recorded_timezone` accept anything.
   - A PATCH that sends `times` without `recorded_utc` blanks it.
   - Shared-event precision rejects the valid `season` and `approx`.
   - Entity-link `start_date: "1950"` is rejected, although SCHEMA leaves it as free text.
   - An all-null (unknown) entity birth date is rejected, although SCHEMA allows it.
2. Re-share doesn't refresh `media` or `transcript_corrections` on the family copy, and sharing an entry that is already family creates a duplicate.
3. Login CSRF: `/auth/login` skips the Origin and Content-Type check, so a cross-site form can sign a victim into the attacker's account.
4. Hard-delete crash window: if the process dies after the `.trash` rename and before the commit, startup deletes the folder but the DB row stays (GET → 500 forever). If the row still exists, rename the folder back.
5. Error messages leak absolute server paths (the export 400) and raw CHECK text (`service.go:1436`).
6. Unknown fields are dropped inside array items (`store.go:676`) and in `entities.json` / `archive.json` (struct round-trip).
7. The live `entry_revisions` rows for old versions point at the current `entry.json`, and live `media_assets` is never filled (only reindex fills it). Pre-existing; the first review noted the relpaths only in passing.
8. Promoting an item writes `archive entities.json` before the private file, so a crash between the two leaves the item in both.
9. Still open from the first review: the pin date check, and public → family narrowing (rejected with the wrong message).
10. Leftovers:
    - pre-upgrade sessions have NULL expiry, so they never expire;
    - the argon2 semaphore has no timeout;
    - the `backlink` scope can't be minted;
    - email invites can't be accepted by an existing Nostr-only user;
    - two folders holding the same entry ID make reconcile rewrite the DB on every restart.

## Done-checks

| # | Check | Status |
|---|---|---|
| 1 | Delete DB, reindex, everything back | Partly met: happy path passes; aborts on A5, B4 and B7 inputs |
| 2 | Private isolation while sharing | Not met: A4, plus B12 for tokens |
| 3 | Export produces valid self-describing files | Mostly met: manifest and hashes now present; A5 and the path leak remain |
| 4 | Restore drill | Not met: B5 |
| 5 | Crash drill | Met with an absolute `--data` (200 real kills); fails with the default (A1) |
| 6 | Sign-in drill | Partly met: A2, A3 and B1 |

## How Neon did (for the user)

- **Fix rate on what it was shown:** all 20 must-fix exploits now fail, and most should-fix items are done.
- **Test-first:** genuine. 8 of 8 sampled tests fail on the old commit. But they replay only the review's exact scenarios. None test variations: relative paths, the trust-proxy setting, arrays instead of objects, torn revisions, export → reindex, entity routes, or running the CLI.
- **Root causes:**
  - Built properly: the token-kind gate, the single entry visibility filter and shared PATCH/Done path, the central validator, disk-first catalog files, and per-entry locks.
  - Half-built: scope enforcement (still per handler) and the forgiving reindex (symptom patch).
  - The fixes don't extend past the exact routes named in the review.
- **Regressions introduced:** A1 (default setup broken), A2, A3, A5, B3, B13. A1 would have shown up the first time anyone ran `timestamp serve` with default flags.

## Ask for round 3

1. Fix A1 first, then run the real binary with **default flags** end to end before anything else.
2. For every fix, test the class of bug, not only the repro: sweep all routes for scope, kind and visibility; cover relative and absolute data paths, the trust-proxy setting, and the CLI as typed by a person.
3. Keep "In review" until I re-review again.
