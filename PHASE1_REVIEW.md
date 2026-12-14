# Phase 1 review (13 Dec 2026)

Independent review of commits `df79709` (Phase 1A) and `bf16d8c` (Phase 1B) against SCHEMA.md v0.1 and the ROADMAP Phase 1 done-checks.

**Verdict:** a good foundation that is not yet done. It builds, `go vet` is clean, every test passes (including under `-race`), and the migration matches SCHEMA.md exactly, table for table and column for column. The binary works end to end (bootstrap → sign in → draft → Done → timeline → backup → delete the database → reindex). But the review found 4 critical security holes, several ways to lose or corrupt data, and two everyday privacy leaks. ROADMAP's "Completed" should go back to "In review" until the items in **Must fix** are done.

"Confirmed" means the bug was reproduced. Repro tests were written in scratch copies under `/tmp/claude-1000/s/110794269836/scratchpad/review-{auth,storage,api}/`; those folders can be cleared by a reboot, so the scenarios are described here in full.

## What is solid

- Atomic writes: temp file in the same folder, fsync, rename, fsync the folder. The §2 revision order is correct, and `prev_sha256` is the hash of the exact bytes on disk.
- Folder naming `<date_sort>_<full uuid>`. The one-filesystem check covers `archives/`, `staging/` and `backups/`.
- Reindex runs in one transaction with `defer_foreign_keys`. It creates unclaimed placeholders, nulls orphan `shared_from`, and resets `change_seq` / `sync_epoch` / `entry_removals`. In the happy path, every [disk] table came back identical.
- Every read filter is correct: list, get, search, wall, dial and world days all respect archive, soft delete, private/after_death, future unlock and token visibilities. Entity, shared-event and entity-link lists hide private records.
- Sharing semantics: new ID, version 1, `shared_from` without a revision number. Private entities, private events and links the family can't see are stripped; external links are unticked by default; the original is untouched.
- Credentials: argon2id (64 MiB, t=3, p=2) compared in constant time; 32-byte random tokens stored as SHA-256 only.
- Sign-in challenges: single-use, purpose-bound, 5-minute expiry. The NIP-98 replay cache works, events signed before startup are rejected, npub and hex keys normalise to the same value, and usernames are safe as folder names.
- The last-way-in database triggers hold through the API. `server.key` is `0600` inside a `0700` folder, written atomically and never logged.
- Export visibility rules are right.

## Root causes behind most findings

1. **Write to disk only after validating.** Dates, enums, link refs and paths reach `entry.json` before anything checks them. That causes the path traversal, stuck entries and aborted reindexes.
2. **Disk is canonical, so never regenerate disk files from the database.** `entities.json` and `archive.json` are rewritten in full from SQLite. That reverses rule 1, and it destroys data after a restore or a reindex.
3. **One choke point each for authorization and for writes.** Load every record through the visibility filter (anything invisible gets the same 404 as missing), check token kind and scope per route class in middleware, and send every entry change through one function. Today PATCH and draft Done take different paths, and Done skips the checks.
4. **Lock per entry.** Nothing serialises read → check → write, so concurrent edits are lost silently.
5. **Reindex must be forgiving and must leave [db] tables alone.** One bad file shouldn't block recovery, and a reindex shouldn't delete drafts.
6. **Tests cover the happy path.** The sign-in drill uses synthetic events, the crash drill never kills a process, and reindex tests compare counts rather than contents. Adversarial tests are missing throughout.

## Must fix (in this order)

### Security

1. **A read-only token can take over the account.** CONFIRMED.
   - Where: `server.go:61-72`, `handlers_auth.go:204-409`; `service.go:968` `CreateScopedToken`.
   - What happens: `/me/*`, `/auth/tokens`, `/admin/*` and the invitation routes accept any token kind and scope.
   - Repro: a read-only, family-only MCP token
     - minted an `api` token with `[read draft write]` and every visibility, which then read private entries;
     - changed the account password, locking the owner out;
     - attached an attacker's Nostr key;
     - passed the admin check.
   - Fix: only `session` and per-request NIP-98 principals reach account, token, admin and invitation routes. A new token's scopes, visibilities and archives must be a subset of the caller's. Whitelist scope names.
2. **The NIP-98 `u` tag is matched against a URL the attacker controls.** CONFIRMED.
   - Where: `service.go:1142` `RequestURL` builds the expected URL from the client's `Host` and `X-Forwarded-Proto`; `nostr.go:179-200` accepts a relative `u`.
   - Repro: an event signed for `https://evil.example/...` with a real challenge got a session when sent with `Host: evil.example`, so any Nostr site the victim signs in to with NIP-07 can relay the event into a TimeStamp session. A relative `u` also got a session.
   - Fix: add a `--public-url` setting; require an absolute `u` equal to the public URL plus the path; trust forwarded headers only from a configured proxy. (This also fixes honest sign-ins behind nginx, which rewrites `Host`.)
3. **Path traversal through `date_sort`.** CONFIRMED.
   - Where: `store.go:145-146` (also `:304-309`, `:415-416`); `validateEntryBasics` only checks that the field is non-empty.
   - Repro:
     - `"date_sort": "../../../escaped"` → 201, and `entry.json` was written outside the data folder.
     - `"x/../../../samnotes/family/2001/2001-01-01"` injected an entry into an archive the caller isn't a member of, and it appeared there after reindex.
   - Fix: require `YYYY-MM-DD` for `date_sort`, `date_start` and `date_end`, and a UUID for the ID; check that the final path stays inside its bucket (`filepath.IsLocal`). Apply the same check to `owner_username` and media `original_relpath` read from disk (`reindex.go:261-275`, `store.go:447`, `folder.go:217,228`).
4. **Unauthenticated bootstrap can create several admins.** CONFIRMED.
   - Where: `service.go:178-184` counts users outside the transaction; `POST /api/v1/auth/bootstrap` needs no login.
   - Repro: 8 concurrent calls created 8 admins, so on a fresh server whoever reaches it first is admin.
   - Fix: remove the HTTP route (the `bootstrap` CLI command is enough), or require a one-time setup code printed to the console. Do the check and insert inside `BEGIN IMMEDIATE`.

### Data loss and corruption

5. **Concurrent edits are lost silently.** CONFIRMED.
   - Where: `store.go:178-265` `ReviseEntry` and the PATCH handler.
   - Repro: 8 parallel PATCHes with `expected_revision=1` all returned 200; the entry ended at revision 2, and 7 edits vanished with nothing in `revisions/`.
   - Same race (from reading): `entry.state.json` read-modify-write (pins, soft delete) can drop a pin or a `deleted_utc`.
   - Fix: a per-entry lock around read → check → rename and around every `entry.state.json` update.
6. **Disk files are regenerated from the database.** CONFIRMED.
   - Where: `handlers_entities.go:516-715` `syncEntitiesFiles` and `server.go:255` `syncArchiveJSON` rewrite the whole file from SQLite.
   - Repro, restoring an older nightly backup: entity X and an entry mentioning X were created after the backup; after the restore, the next entity create erased X from `entities.json` for good, and reindex then failed on a foreign key.
   - Repro, links: entity links and same-as pairs are written as `[]` on every entity write. They were reindexed, then erased by the next entity create.
   - Fix: read-modify-write the disk file and never rebuild it from the database. Serialise `record_links` and `entity_same_as` back out.
7. **Making your last private entity or shared event archive-wide breaks reindex.** CONFIRMED.
   - Where: `handlers_entities.go:525-536, 700-714` only rewrite `private/<u>/entities.json` for users who still have private rows.
   - Repro: after promotion the item is in both files, and reindex fails with a `UNIQUE` constraint.
   - Fix: rewrite or empty every existing private `entities.json`.
8. **Bad values are written to disk before SQLite rejects them.** CONFIRMED.
   - Where: `handlers_entries.go:202-233, 1076-1156`.
   - Repro:
     - `type: "bogus"` → 500, but an orphan `entry.json` is left behind and the next reindex aborts entirely.
     - PATCH `precision: "fortnight"` → 500 with disk at v2 and the DB at v1; every later edit gets 409 or 500, so the entry is stuck for good.
   - The same happens with provenance, malformed link refs and visibility via Done.
   - Fix: validate every enum, date, ref and unlock time before writing (root cause 1).
9. **Reindex wipes database-only data.** CONFIRMED.
   - Where: `reindex.go:363-391` runs `DELETE FROM archives`, which cascades.
   - Repro: drafts, preferences and invitations went from 1, 1 and 1 to 0, 0 and 0.
   - Fix: upsert archives, delete only archives missing from disk, and clear only the [disk] child tables.
10. **Reindex is all-or-nothing.** CONFIRMED.
    - Where: `reindex.go:189, 233-236, 254-256, 296-297, 604-615`.
    - Repro: one torn `entry.json` stopped the whole rebuild.
    - Only `shared_from` is nulled; any dangling entity, event or link reference fails the commit.
    - Fix: warn and quarantine bad files; null or drop dangling references the same way `shared_from` already is.
11. **No startup reconcile (rule 4).** CONFIRMED.
    - Where: `serve` (`main.go:66-140`) never reconciles; only `reindex` does.
    - Repro: in 150 real kills of the narrowing path, `entry.json` was always readable, but 66 kills left the folder in the wrong visibility folder.
    - From reading: a crash between the rename and the DB commit serves the new content under the old access check.
    - Fix: at startup, reconcile folder placement, clean temp files, and compare `manifest_sha256` and `current_revision` with disk.
12. **Revisions drop unknown fields (rule 9).** CONFIRMED.
    - Where: the manifest round-trips through a Go struct.
    - Repro: unknown fields such as `location.altitude_m` and `certainty` were dropped, and a large integer in `extensions` lost precision.
    - Fix: refuse to revise a `schema_version` newer than the code supports; keep unknown fields (raw-JSON overlay plus `UseNumber`).

### Privacy

13. **Draft Done can widen visibility in place.** CONFIRMED.
    - Where: `handlers_drafts_timeline.go:272-339` skips the no-widening check, the ref checks, the folder move and the removal row that PATCH applies.
    - Repro: a private entry at revision 3 was flipped to `family` by Done. Alex then saw it with all 3 revisions (the "how many drafts" leak) and a private entity ID stamped into it.
    - After_death → family also works, which skips legacy release.
    - Fix: route Done edits through the PATCH code path (root cause 3).
14. **Token visibilities aren't enforced on share, delete or drafts.** CONFIRMED.
    - Where: share `handlers_entries.go:767-783`, delete `:574-589`, drafts `handlers_drafts_timeline.go:20,168,199`, restore `:674`.
    - Repro, share and delete: a family-only token shared a private entry onto the family timeline and hard-deleted another.
    - Repro, drafts: a read-only, family-only token listed private draft content and edited and deleted drafts.
    - Fix: load through the visibility filter, check `AllowsVisibility`, and require the `draft` or `write` scope as appropriate.
15. **403 versus 404 shows that someone's private record exists (rule 10).** CONFIRMED.
    - Where: delete, share and draft Done answer 403 for a real private entry but 404 for a missing one; entity refs answer 404 versus 400.
    - Fix: anything the caller can't see gets the identical 404.

### Operations

16. **No way back in after losing the database.** CONFIRMED by running the binary.
    - After an archives-only recovery every account is an unclaimed placeholder, including the only admin. `bootstrap` refuses because users exist, and the admin API needs a signed-in admin.
    - Fix: a `timestamp reclaim <username> [--password-prompt | --npub]` CLI command that can also grant admin.
17. **Database and backups are world-readable.** CONFIRMED.
    - `timestamp.db` and `backups/*.db` are `0644`, so password and token hashes, emails and private drafts are readable by every user on the machine.
    - Fix: create them `0600`, and fsync the backup before renaming it.
18. **The backup schedule can never fire.** From reading.
    - The ticker first fires 24 hours after each start, so a server restarted daily never backs up.
    - There's no retention and no `timestamp restore` command.
    - Fix: schedule by wall clock, back up at startup if the last backup is over 24 hours old, and add `restore`.
19. **Sessions never expire, there's no logout, and the cookie is weak.** CONFIRMED.
    - The cookie lacks `Secure` and `Max-Age`; there's no CSRF check beyond `SameSite=Lax`.
    - `decodeJSON` ignores `Content-Type`, so a same-site HTML form (another homebrew app on the same host) can create tokens.
    - Fix: server-side expiry, a logout route, `Secure` over HTTPS, and for cookie-authenticated writes require a matching `Origin` and `application/json`.
20. **Changing credentials doesn't end existing access.** CONFIRMED.
    - Tokens minted from a session store no key, so removing the key leaves them alive.
    - Password change and admin reset revoke nothing, and a password change doesn't ask for the current password.
    - Fix: record the parent session's key on minted tokens; revoke other sessions and tokens on password change or reset; require the current password.

## Should fix

- **No rate limiting.** Unauthenticated argon2 at 64 MiB per attempt means about 100 parallel logins use around 6 GB of RAM. Email-invite acceptance hashes the password before checking the token (CONFIRMED). Old challenges are never pruned. Add per-IP and per-account limits and a semaphore around argon2.
- **Login timing shows which accounts exist** (CONFIRMED: about 89 µs for an unknown user versus about 104 ms for a known one). Verify against a dummy hash on the miss path.
- **The archive owner's export includes other people's time-locked entries** (CONFIRMED, `folder.go:117-130`).
- **`unlock.at_utc` isn't validated and is compared as plain text** (CONFIRMED). `"01/01/2099"` is visible immediately. Require RFC 3339 normalised to Z.
- **`drafted_by` is taken from the client** (CONFIRMED). For agent and importer tokens, derive it on the server. This is half-built Phase 4 work.
- **Re-sharing creates a duplicate family entry** (CONFIRMED). It should revise the existing shared copy.
- **Hard delete isn't atomic.** DB commit, then `RemoveAll` with its error ignored, so a crash brings the entry back at the next reindex. Rename to `.trash-<id>` before the commit. Hard delete also leaves drafts that target the entry.
- **Inviting an existing user to a second archive doesn't work** (CONFIRMED for npub). An invited disabled key fails with a 500.
- **Export gaps:**
  - no export manifest or hash list;
  - a private export omits archive-wide `entities.json`;
  - `payload.json.age` isn't copied;
  - a failed export leaves a partial folder;
  - private exports land under the shared `archives/<slug>/exports/`;
  - the response returns an absolute server path;
  - `internal/export` has no tests.
- **Reindex temp-file cleanup is too broad.** It deletes any `.tmp-` file, including a live server's in-flight writes. Match the exact suffix, and add a lock file shared with `serve`.
- `If-Match` accepts only an integer revision, not the manifest hash.
- Transcript corrections accept keys that aren't media IDs on the entry.
- Changing email sends no verification.
- `writeError` passes raw internal error text (such as `UNIQUE constraint failed: users.email`) to clients.
- Removing one key disables all of a user's `nostr_dm` channels.
- `ttl_seconds <= 0` mints a token that never expires.

## Not in Phase 1 but listed in SCHEMA §8

- `password-reset` / `password-reset/confirm` (needs SMTP; Phase 2 per ROADMAP). Nothing reads `email_reset_allowed` yet.
- RFC 8628 device pairing (`device_tv`). Fine to defer, but ROADMAP shouldn't count it as done.

## Done-checks, honestly

| # | Check | Status |
|---|---|---|
| 1 | Delete DB, reindex, everything back | Partly met: the happy path works; fails after items 7, 8 and 10 |
| 2 | Private isolation while sharing | Not met: items 13 and 14 |
| 3 | Export produces valid self-describing files | Partly met: rules right, no export manifest or hashes |
| 4 | Restore drill | Not met in practice: the test copies a fresh backup at the very end; a real older backup hits items 6 and 9, and an archives-only recovery hits item 16 |
| 5 | Crash drill | Partly met: real kills keep `entry.json` readable but misplace folders (item 11); the existing test never kills anything |
| 6 | Sign-in drill | Partly met: only synthetic events; items 1, 2 and 20 |

## Tests to add

Each "Must fix" item should land with a test that fails before the fix. In particular, add tests for:
- token kind and scope on account routes, and minting limited to the caller's own scopes;
- `u` host binding;
- concurrent PATCH;
- a real kill loop;
- reindex comparing table contents, over an existing database, with a corrupt file, and after make-archive-wide;
- malformed input (dates, enums, unlock, refs);
- 404 equivalence;
- restoring a stale backup;
- unknown-field round-trip;
- file permissions;
- export.
