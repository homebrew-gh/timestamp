# Phase 1 round-3 review (14 Dec 2026)

This reviews Neon's commit `b76923b` against [PHASE1_REREVIEW.md](PHASE1_REREVIEW.md). Method:

- Replayed every round-1 and round-2 exploit against the new code.
- Ran fresh attacks on the new code.
- Ran the real binary with **default flags**, including 220 real `SIGKILL`s with the default `./data`.
- Swept every route (55) against six token types.
- Diffed the live database against a fresh reindex across all 19 tables.
- Ran a sample of Neon's own tests (9 of 9 genuine) against the previous commit `1ce2e91` to confirm they fail there.

**Verdict.** This is the best round so far, but Phase 1 is still not done. The structural work from round 2 is now finished and proven:

- Scope is checked per route class: 0 unexpected successes across 55 routes × 6 tokens.
- One shared indexer: the live DB matches a fresh reindex with **0 differing rows across 19 tables**, and no entry drift across 220 real crashes.
- No private content leaked on any route, for any caller or hidden-entry kind.
- The default setup works.

What's left:

- Two high-severity sign-in holes.
- A new data-safety problem: rebuilding the database moves valid entries out of the archive.
- Several gaps where a fix covered the path named in the review but not the paths next to it.

"Confirmed" means the issue was reproduced against `b76923b`.

## Scorecard: round-2 findings

**Fixed (17):**
- A1 default `./data`
- A3 trust-proxy host spoof
- A4 external_id leak (entries)
- A5 exports in the indexed tree
- B3 one server per data folder
- B4 uniqueness before disk
- B5 restore drill
- B9 reclaim revocation
- B11 encrypted entries
- B12 scope gaps
- B13 admin/owner restore
- C1 validation
- C2 re-share refresh
- C3 login CSRF
- C6 unknown fields in arrays
- C7 live index completeness
- C9 pins and public→family narrowing

**Partly fixed (11):**

| # | What's still open |
|---|---|
| A2 lockout | A shared household or NAT IP still locks the owner out. Behind a local proxy without `--trust-proxy`, all clients share one bucket, and nothing warns about it. |
| B1 password plant | Closed for passwords. Bypassed through key add/remove (N5). |
| B2 email squat | New emails wait in `pending_email`, but no verify route exists. Unverified emails from before the upgrade still squat. Email can't be cleared. |
| B6 reconcile coverage | Entries are fully repaired. `entities.json` and shared events are never reconciled (N8). |
| B7 forgiving reindex | Bad revisions are quarantined correctly. But valid entries are quarantined (N1), and a missing `archive.json` wipes members (N2). |
| B8 CLI parsing | Every flag order works. A mistyped data path still creates a stray folder with an empty DB. |
| B10 limiter | Right-most XFF and the sweep work. A second XFF header line bypasses the limit, and the sweep is quadratic (N13). |
| C4 hard-delete crash | Reconcile restores `.trash`, but `reindex` and `restore` still delete uncommitted `.trash` folders (N6). |
| C5 error leaks | Removing the last key still returns raw SQLite text (`service.go:588`). |
| C8 promote crash | Disk ordering fixed; the DB side can get stuck (N8). |
| C10 leftovers | Done: session expiry backfill, argon2 timeout, `backlink` scope. Not fixed: a Nostr-only user accepting an email invite. It's unreachable without a verify route, and retrying creates a second account (`bob2`). Duplicate-folder handling is still wrong (N3). |

## Must fix

### High

1. **N1. Reindex and restore move valid entries out of the archive.** CONFIRMED.
   - Where: `reindex.go:~345` runs the strict write-time validator and moves any entry that fails into `data/quarantine/`.
   - Repro: entries created by the previous version (`1ce2e91`) were quarantined on upgrade + reindex. Reindex reported 2 of 4 entries and exited 0.
   - Entries with a type, precision, provenance or link ref the validator doesn't know are also moved.
   - This breaks rule 9 ("read forever; unknown is read-only, not invalid") and the core promise that `archives/` is the record. `restore` triggers it too.
   - Fix: quarantine only files that aren't valid JSON or lack id, archive, owner or date. Index everything else read-only, with warnings. Never move a parseable `entry.json` out of `archives/`.
2. **N2. A missing or mistyped `archive.json` locks everyone out.** CONFIRMED.
   - Where: `reindex.go:177-205`. The fallback metadata has no members, then `archive_members` is cleared. Members go from 1 to 0, and even the owner gets 404.
   - Fix: on fallback, keep the existing member rows and regenerate `archive.json` from the DB.
3. **N3. When two folders hold one entry, reindex keeps the stale copy.** CONFIRMED.
   - Where: `reindex.go:~330`, where the first sorted path wins. The DB ends at rev 1, and the next PATCH edits the stale fork.
   - Fix: pick the highest `revision.version` in both reindex and reconcile, and warn.
4. **N4. `/invitations/accept` turns any token into a full session.** CONFIRMED. This undoes round 1's top fix.
   - Where: `handlers_auth.go:191` accepts any authenticated caller, and `service.go:778` then issues an all-scopes session.
   - Repro: Bob's read-only MCP token plus an invite to his verified email gave a session, which minted a private + write token.
   - Fix: count only session or NIP-98 callers here, and for an existing caller add the membership without minting a session. Move this auth into the middleware like every other route.
5. **N5. A stolen session can take over a Nostr-only account through key add/remove.** CONFIRMED.
   - Where: `service.go:507`, `:574`, `:1065`.
   - Repro: the stolen session attached the attacker's key, removed the victim's key, then used the planted key's NIP-98 to set a password. The victim was locked out.
   - Fix: every credential change (add or remove a key, password, email) requires a step-up: a fresh NIP-98 proof from an *existing* key, or `current_password`. Removing a key revokes all of that user's sessions.
6. **N6. `reindex` and `restore` delete uncommitted hard-deletes.** CONFIRMED.
   - Where: `reindex.go:131` deletes `.trash-*` without checking the DB.
   - Fix: use the same DB-aware cleanup as reconcile.

### Medium

7. **N7. Reconcile gets stuck when a reference is missing.** CONFIRMED.
   - Where: `reconcile.go:249`. `IndexEntryInTx` is called without the orphan and dangling-reference handling reindex has.
   - Repro: share an entry, hard-delete the source, crash mid-PATCH on the copy. The FK error repeats on every boot (96 times in the kill loop), and every PATCH returns 409 forever.
   - Fix: move that handling into `IndexEntryInTx` itself.
8. **N8. The entity and event catalog is never reconciled at startup.** CONFIRMED.
   - A crash between the catalog disk write and the DB commit leaves entities or events disk-only. New entries then can't mention them.
   - A promote crash leaves make-archive-wide returning 404 forever.
   - Fix: at startup, diff `entities.json` (archive and private) against the entities, entity_links and shared_events tables.
9. **N9. A failed restore can bring a deleted entry back.** CONFIRMED.
   - Where: `handlers_entries.go:829`. Restore clears `deleted_utc` on disk before the DB step and never undoes it. A 409 on restore leaves disk "not deleted", and the next reindex or restore brings the entry back, visible to the family.
   - The soft-delete path (`:756`) has the same order.
   - Fix: check the external_id uniqueness first, and put the state back on any DB failure.
10. **N10. The entity external_id index is shared across owners.** CONFIRMED.
    - Where: `handlers_entities.go:142-156`.
    - Alex gets 409 vs 201 depending on whether Sam has a private entity with that ID. That reveals it exists, and also lets Alex squat it to block Sam's import.
    - Fix: scope private entities per owner, as entries now are.
11. **N11. Re-share erases other members' transcript corrections on the family copy.** CONFIRMED.
    - Where: `store.go:596-646`.
    - Fix: merge the copy's existing corrections for media still present.
12. **N12. Login rate limiting can still be beaten.** CONFIRMED.
    - The check and the record aren't atomic: 110 concurrent guesses from one IP were all evaluated.
    - Username and email give two buckets.
    - There's no account-wide ceiling or backoff, and no grouping of IPv6 addresses by /64.
    - Fix:
      - reserve the attempt atomically before checking;
      - add exponential backoff per account, plus a global per-account ceiling;
      - key IPv6 by /64;
      - warn at startup when `--trust-proxy` is off but requests arrive from a loopback proxy.
13. **N13. The limiter can be bypassed and slowed down.** CONFIRMED.
    - It reads only the first `X-Forwarded-For` header line (`ratelimit.go:186`); join `Header.Values`.
    - Past 1,024 keys it sweeps the whole map on every request (`:103`): 2.3 ms per request at 32k keys. Sweep on a timer and cap the size.
14. **N14. Export aborts the whole archive on one entry.** CONFIRMED.
    - It runs the strict validator over every entry, so one hand-edited or pre-upgrade entry gives 400 for everything.
    - Fix: skip and warn, and list the skips in the export manifest.
15. **N15. Email is half-built.**
    - There's no verify route, so an email change returns 200 but never takes effect.
    - Unverified emails from before the upgrade still squat.
    - `{"email":""}` can't clear an email.
    - Fix: until SMTP lands (Phase 2), refuse email changes with a clear message, treat existing unverified emails as unverified for invite matching and login, and allow clearing.

### Lower

- **Reconcile churn:** duplicate items in an array (`entity_ids:[X,X]`) cause a re-index and a `change_seq` bump on every restart. Reject duplicates when writing.
- **Reserved names:** a user named `exports` makes their private entries invisible to reindex and export. Skip by exact path or reserve the name.
- **Crash leftovers:** an empty `<date>_<id>/revisions/` folder from a crash mid-create is never cleaned. `data/quarantine` is `0755` and receives private manifests.
- **CLI:** a mistyped `--data` path creates a stray folder. `reclaim` with an empty password prints success.
- **Validation gaps:** a shared event with start > end is accepted. An entity birth with `date_sort` outside its range is accepted. `visibility:"everyone"` returns 403 instead of 400.
- **Conflict wording:** non-revision conflicts are labelled "revision conflict".
- **Hard delete:** an owner can't hard-delete their own soft-deleted entry.
- **Local Origin mismatch:** with the default `--public-url http://127.0.0.1:8765`, a browser on `localhost:8765` gets 403 at login.
- **Small auth leftovers:** a 503 from the argon2 timeout counts as a login failure. The unused `auth.RequestURL` still builds URLs from headers; delete it.
- **Encrypted copies:** re-share into a copy that is already encrypted writes plaintext. Out of model, but refuse it.
- **SCHEMA.md:** not updated for migration 0002 (`pending_email`, and the per-owner `idx_entries_external_id`).

## Done-checks

| # | Check | Status |
|---|---|---|
| 1 | Delete DB, reindex, everything back | Mostly met: 0 diff rows on a rich scenario; fails on N1, N2, N3 |
| 2 | Private isolation while sharing | Met for content (full sweep, no leaks); N10 existence oracle remains |
| 3 | Export produces valid self-describing files | Not met: N14 |
| 4 | Restore drill | Met for the round-2 scenario; inherits N1, N2, N3, N6 |
| 5 | Crash drill | Met for entries (220 real kills, default `./data`); not for the catalog (N7, N8) |
| 6 | Sign-in drill | Partly met: N4, N5, N12 |

## How Neon did this round

- **Trend:** round 2 had 5 critical findings, including a broken default setup and a family-wide privacy leak. Round 3 has no content leaks and a working default setup. The remaining highs are subtler: N4 and N5 need a stolen token or session, and N1 needs an upgrade or a hand-edited file.
- **Structural work:** finished where the review named a mechanism. The route-class gates, the shared indexer, central path resolution, and restore as a full reindex are all built and proven by sweeps.
- **The pattern that remains:** each fix guards the path the review named, and then a neighbouring path does the same thing unguarded:
  - password, but not key add/remove (N5);
  - middleware auth, but not the inline auth in invitation accept (N4);
  - reconcile's `.trash` handling, but not reindex's (N6);
  - entry external_id, but not entity external_id (N10).
- **Two regressions came from fixes:** N1 ("forgiving" became "move files out") and N4.
- **Tests:** genuine (9 of 9 sampled fail on the previous commit), and now including real class sweeps for scopes and real-binary CLI tests. Still single-scenario for concurrency, upgrades from older data, and sibling paths.

## Ask for round 4

1. Fix N1–N6 first. Two rules to apply everywhere, not only at the named lines:
   - **Nothing parseable ever leaves `archives/`.**
   - **Every credential change requires a step-up proof.**
2. For each fix, find and list the sibling paths that do the same thing, and test those too.
3. Add one upgrade test: create data with the previous commit's binary, then upgrade, reindex, export and edit with the new one.
4. Update SCHEMA.md for every migration.
5. Keep "In review".
