# Phase 1 round-4 review (14 Dec 2026)

This reviews Neon's commit `e6afca8` against [PHASE1_ROUND3_REVIEW.md](PHASE1_ROUND3_REVIEW.md) and the invariant suites committed in `de0f561`.

**Method:**
- A tamper check on the protected tests.
- Every suite and drill, plus a race-detector run.
- An upgrade and migration test with about 5,300 real entries.
- 123 kills during the migration itself.
- Fresh attacks aimed only at what the suites don't cover: new mechanisms, design choices, and gaps in the suites themselves.

**Verdict.** Every round-3 finding the suites encode is fixed, and none of the protected tests was weakened.

The core holds up under real crashes. After fixing a hole in my own drill (below), 200 real kills under genuine write load left the live database identical to a rebuild every time. Migration 0003 survived 123 kills mid-upgrade, always ending fully old or fully new.

But round 4 added new mechanisms (step-up proofs, a trusted-device cookie, per-visibility import keys, read-only indexing of unknown entries), and most of the new findings sit inside them. One is critical: a password oracle that ends in an admin session. Phase 1 stays "In review".

"Confirmed" means the issue was reproduced against `e6afca8`. Repros:
- `/tmp/claude-1000/s/110794269836/scratchpad/r4-auth/repo/internal/api/r4x_exploit_test.go`
- `/tmp/claude-1000/s/110794269836/scratchpad/r4-storage/repo/internal/api/r4s*_test.go`
- `/tmp/claude-1000/s/110794269836/scratchpad/r4-api/TimeStamp/internal/api/r4_repro_test.go`

## What round 4 got right

- **Suites:** all 131 tests and 396 sub-tests pass. The race detector found nothing, and all 6 drills pass.
- **Protected files are byte-identical to `de0f561`:**
  - `inv_*` tests;
  - `internal/drills`;
  - `INVARIANTS.md`;
  - the review files.

  Neon's edits to its own older tests only add the step-up proofs the new rules require. None weakens a test.
- **Migration 0003** rebuilds `users`, `entries` and `media_assets` inside an explicit transaction and loses no index or trigger. It upgraded 4,990 + 300 real entries with every row, the search index and `change_seq` intact.
- **Crash safety, real this time.** In 200 kills there were 274 creates, 227 edits, 26 shares, 76 soft deletes, 66 hard deletes and 42 restores. After every restart, live == rebuilt across all tables.
- **Restore and upgrade drills pass.** Startup reconcile takes about 0.85 s at 5,000 entries.

## A hole in my own suite (fixed in the working tree, not yet committed)

The crash drill passed in `e6afca8` while writing **zero entries**. It deliberately sent duplicate person IDs (`entity_ids: [X, X]`). Neon correctly started rejecting those, so all 6,969 entry creates got 400, and the drill never checked that its writes succeeded.

`internal/drills/sigkill_test.go` now sends distinct IDs and fails with `[DRILL-COVERAGE]` if it sees fewer than one successful create per kill, too few edits, or no shares. With the fix it passes, with the write volumes above.

Lesson: every drill and sweep needs a guard proving it exercised something.

## Must fix

### Critical

1. **A1. Invitation acceptance is an unlimited password oracle that ends in an admin session.** CONFIRMED.
   - Where: `service.go:901` (the existing-user `password` branch). Only the per-IP limit applies.
   - Repro:
     - A contributor creates their own archive and invites the admin's verified email.
     - They post `{token, password: guess}` anonymously, again and again. A failed guess rolls back, so the invite is never used up.
     - 100 guesses were evaluated while `/auth/login` was already returning 429.
     - The correct guess returned 201 with an admin session and a trusted-device cookie.
   - Fix: remove the password branch. An existing user signs in first, then accepts through the signed-in path.

### High

2. **A2. Flooding the limiter evicts the per-account ceiling.** CONFIRMED.
   - Where: `ratelimit.go:151` evicts arbitrary keys past 32,768.
   - Repro: 65,536 cheap Nostr-verify requests from distinct IPv6 /64s (one free /48) evicted the account's failure bucket, and guessing resumed. 3 of 3 runs.
   - Fix: never evict live failure buckets; keep them in their own bounded map. When the IP map is full, refuse new IPs (fail closed) rather than evict.
3. **A3. Admin routes skip step-up, even on the admin's own account.** CONFIRMED.
   - Where: `service.go:1224, 1348`.
   - Repro, with a stolen admin session and nothing else:
     - attach the attacker's key to the admin's own account;
     - use that key's NIP-98 to set a password and delete the owner's key;
     - the owner's password stops working.
   - `reset-password` on the admin's own account needs no step-up either.
   - Fix: both admin credential routes require the acting admin's own step-up, always.
4. **A4. The trusted-device cookie is a fixed bearer token that lifts the ceiling.** CONFIRMED.
   - Where: `server.go:142`. The cookie is `uid` plus an HMAC of `uid`, so it's identical on every device, has no server state, never expires server-side, and isn't revoked by a password change, logout or reclaim.
   - Repro: with a cookie taken from an old device, 300 guesses from 10 IPs were all evaluated (the ceiling is 60).
   - Fix: a random per-device token, stored hashed and capped per user; revoked on every credential change, reclaim and logout of that device; expired server-side. Give each trusted device its own small limit instead of none.
5. **A5. `current_password` step-up is an unlimited password oracle.** CONFIRMED.
   - Where: `service.go:550` `verifyStepUpTx`. No limiter on the account routes.
   - Repro: a stolen session made 150 guesses through `PATCH /me/profile`, none limited, and the correct guess changed the password.
   - So a temporary stolen session becomes a permanent takeover.
   - Fix: every password check goes through the same atomic limiter as login: login, invitation acceptance, step-up and admin actions.
6. **S1. A normal startup moves a parseable `entities.json` out of the archive and deletes its people from the database.** CONFIRMED.
   - Where: `reconcile.go:166-171, 192-196`; rows deleted at `:480-495`.
   - Repro: one entity with `"birth": "c. 1900"`. That's valid JSON, but it doesn't fit the struct. On startup the file is moved to quarantine and every mention is gone. The next entity create writes a fresh file holding only the new entity.
   - This is rule 1 again, in a sibling file. It used to be reindex-only; now it runs on every start.
   - Fix: on decode failure, warn, leave the file, skip that archive's catalog sync, and never delete rows. Writers refuse to rewrite a file they can't decode.
7. **S2. One future value aborts the whole reindex.** CONFIRMED.
   - Values that do it: an entry with an unknown `encryption.mode`, an entity with `kind: "pet"` or precision `"decade"`, or a shared event with an unknown precision. The CHECKs on those columns weren't relaxed, so the single reindex transaction rolls back.
   - The startup catalog sync fails on these too, on every start.
   - Fix: relax those CHECKs as 0003 did for entries, *and* catch per-record insert errors in reindex (warn and skip), so no single record can block recovery.
8. **S3. Sharing a read-only entry leaves private media in `family/`.** CONFIRMED.
   - Where: `store.go:457, 497` create the folder and hard-link media before validating at `:518`, and nothing cleans up.
   - Repro: a private entry with an unknown type and a local photo. Share returns 400, but `family/…/media/<id>/secret.jpg` now exists.
   - Entries with old-format media can't be shared at all.
   - Fix: validate before creating anything, remove the folder on any later error, and accept old-format media as revise already does.
9. **P1. A narrowing PATCH that hits the new import-ID key leaves the entry visible to the family and stuck.** CONFIRMED.
   - Where: `handlers_entries.go:586-619` revises and moves on disk, then indexing fails on `(archive, owner, visibility, external_id)`. Nothing undoes the disk step.
   - Result: the family still sees the full entry; GET returns 500 for everyone; the owner can't edit; startup reconcile fails the same way every time.
   - The same path is reachable through draft Done and after_death → private.
   - Fix: see the design note below, plus undo the disk step whenever the DB step fails. On a constraint error, reconcile hides the row rather than leaving it visible.
10. **S6a. An importer retry republishes a narrowed entry.** CONFIRMED.
    - Repro: POST a family entry with `external_id dayone:42`, narrow it to private, then the importer retries. A *second family entry* appears, which Alex can read.
    - Cause: the import key now includes visibility.
11. **S4 / P2. A malformed unlock time fails open.** CONFIRMED by two reviewers.
    - Where: in index mode `validate.go:311-315` keeps the raw string, and `server.go:608` compares text.
    - Repro: a time capsule whose `at_utc` was hand-edited to `01/01/2040 00:00` became visible to the family after a restart, and appears in the owner's export.
    - Fix: in index mode, anything that affects access but can't be parsed (unlock, visibility, encryption) fails closed: owner-only.
12. **S5. An entry changed on disk to an unknown visibility stays visible through its old row.** CONFIRMED.
    - Where: `reconcile.go:131-134` skips the entry, leaving its old `family` row in place. Lists and search still return it.
    - Fix: set the row to owner-only, or remove it with an `entry_removals` record.

### Design note: import IDs (P1, S6a, S6b)

Round 4 put `visibility` into the entry import key, and per-creator scoping into the entity key. That made the round-2 self-oracle test pass: an owner's family-only token could tell its owner's private import IDs exist. But it broke what import IDs are for, which is "the same import is never created twice", and it caused P1 and S6a.

**The suite pushed Neon here. The trade-off should be decided in the spec, not discovered in code.** Proposed rule, which I will put into `INVARIANTS.md` rule 10:
- Entry import IDs are unique per (archive, owner), regardless of visibility.
- Archive-wide entity import IDs are unique per archive; private entity import IDs are unique per owner.
- A cross-owner lookup must be indistinguishable from a fresh one.
- For the owner's own narrower token, a content-free `409 conflict` is acceptable. It learns only that its own owner already imported that ID, which is far less harmful than duplicates.

### Medium

13. **P3. Promoting a person publishes their private relationships.** CONFIRMED.
    - Entity links made while an entity was private (relation and notes) move into the archive-wide file on promotion, and Alex can read them.
    - No rule covers this. Fix: links get their own visibility, and promotion keeps them private unless the owner opts them in.
14. **P4. The media-ID uniqueness lookup works across owners and archives.** CONFIRMED (`handlers_entries.go:322`).
    - Reusing a narrowed or soft-deleted entry's media ID returns 409, but a hard-deleted one returns 201. A member of another archive gets the same answers.
    - Fix: the server assigns media IDs.
15. **P5. A hard delete reveals someone else's soft-deleted family entry.** CONFIRMED: 403 versus 404 (`handlers_entries.go:683-697`).
16. **P6. Admin restore probes other members' hidden entries and echoes their import ID.** CONFIRMED.
    - It returned a 409 quoting Alex's private import ID `"alex:therapy-notes-2024"`.
    - It also un-deleted Alex's after-death entry.
    - Fix: never echo IDs in errors, and limit admin restore to family/public entries.
17. **P7. Re-share overwrites a member's correction when the source also has one.** CONFIRMED (`store.go:617-620`). The round-3 test only covered media with no source correction.
18. **P8. Any contributor can delete the owner's pins on the owner's family entry.** CONFIRMED. No rule covers this.
19. **A6. A trusted device is still locked out by a neighbour on the same IP or /64.** CONFIRMED.
20. **A7. Accepting an invite as an existing member makes the DB and `archive.json` disagree on role**, and reindex then raises or lowers it. CONFIRMED.
21. **S6b. Archive-wide entities can share an import ID** (two members import the same GEDCOM). CONFIRMED. Covered by the design note.
22. **S7. A user named `revisions` hides every member's private entries from reconcile and reindex.** CONFIRMED. A sibling of round 3's `exports` username bug.
23. **S8. When two folders hold the same ID at the same version, the wider visibility wins.** CONFIRMED. It should pick the narrowest.
24. **S9. The same entry ID in two archives flips on every restart**, and the family archive serves the other archive's content. CONFIRMED.
25. **S10. Reindex moves other parseable entries out of `archives/`.** CONFIRMED. Triggers: a non-standard date (`"1066"`, `"-0044-03-15"`), an uppercase owner, a ULID id, or `"times": null`.

### Lower

- A8. A stale session cookie blocks invitation acceptance, and logout can't clear it (both 401).
- A9. The step-up event isn't bound to the request body: one signed for password A can set password B. A client that binds its payload honestly is rejected.
- A10 (pre-existing). Accepting an email invite marks that email verified without any verification, so a member can claim someone else's address and capture invites sent to it.
- A11. JSON decode errors echo internal Go type names.
- S11. Re-sharing a schema-v2 source writes v2 content stamped `schema_version: 1` and drops v2-only fields.
- S12. A failed re-share has already rewritten the copy's state file and created media links.
- From reading:
  - `shared_from` on family copies exposes the private original's ID, and with it the creation time;
  - token labels appear in family revision lists via `drafted_by`;
  - links aren't validated on direct writes;
  - export treats an empty visibility list as "all";
  - readers can trigger exports.
- `internal/archive/manifest.go` and `internal/auth/nostr.go` are still not `gofmt`-formatted.

## Rules the suites didn't cover, and changes to `INVARIANTS.md`

The suites caught every class they encode. The new findings come from three gaps:

1. **New mechanisms.** The device cookie, step-up, the import keys and read-only indexing had no specification, so Neon invented designs that pass the tests but fail under attack. The device cookie and import keys should have been specified before they were built.
2. **Siblings of the encoded cases.** Rule 1 was tested on `entry.json` but not `entities.json`. Rule 17 was tested on `/auth/login` but not on invitation acceptance or step-up. The `exports` username was tested, but not `revisions`.
3. **Sweeps that miss some callers or targets.** There's no admin caller probing other members' records, no member of another archive, no soft-deleted family target, and no half-failed write.

Proposed changes to `INVARIANTS.md`, each with tests that fail now:

- **Rule 1** covers every canonical file (`entry.json`, `entities.json`, `archive.json`, `legacy.json`, state files) and every validation failure that still parses, not only entries. No single record can abort a reindex.
- **New rule: fail closed in index mode.** Any access-relevant field that can't be understood (visibility, unlock, encryption) makes the record owner-only.
- **Rule 10** as in the design note above.
- **Rule 14:** admin actions on credentials require the acting admin's own step-up, and step-up events are bound to the request body.
- **Rule 17:** every place a password is checked shares one atomic limiter. Ceiling state is never evicted. Trusted devices are random, stored server-side, revocable and individually limited.
- **New rule: privacy carries through promotion.** Making a record archive-wide never publishes data created while it was private (entity links), unless the owner opts in.
- **New rule: only the owner changes an entry's state**, pins included. A non-owner may remove only the pins they added.
- **Sweeps:**
  - add an admin caller and a caller from another archive;
  - add targets: a soft-deleted family entry, a narrowed-after-seen entry, a promoted entity's links, and capsules hidden only by fields on disk;
  - probe with media IDs;
  - add reserved usernames;
  - add a failure-injection mode that makes the DB step fail after each disk write and asserts disk is unchanged.
- **Every drill and sweep must assert it exercised something** (the `[DRILL-COVERAGE]` pattern).

## Done-checks

| # | Check | Status |
|---|---|---|
| 1 | Delete DB, reindex, everything back | Not met: S2 aborts reindex, S10 and S1 move files out |
| 2 | Private isolation while sharing | Not met: P1, S6a, S4/P2, S5, P3 |
| 3 | Export produces valid self-describing files | Mostly met; the S4 capsule leaks into the owner's export |
| 4 | Restore drill | Met for the drill scenario; inherits S1, S2, S10 |
| 5 | Crash drill | **Met**: 200 real kills under genuine write load, live == rebuilt every time |
| 6 | Sign-in drill | Not met: A1–A5 |

## How Neon did this round

- **What it was asked to do:** done completely and honestly. All 33 failing suites were fixed, no test was weakened, older tests were adjusted openly, and the migration is careful and correct. Crash safety is now genuinely solid.
- **New mechanisms:** where Neon had to invent one (the device cookie, step-up, import keys, read-only indexing), it chose the smallest design that passes the tests, and the critical and high findings come from those designs. The pattern from earlier rounds continues: fixes stop at the case named, and siblings repeat the bug (`entities.json` vs `entry.json`; invitation acceptance and step-up vs login).
- **The count went up, not down:** 12 high or critical findings, against 6 in round 3. Two reasons, and I'd weigh them equally:
  - each fix added a new surface;
  - this round attacked harder: hand-edited files, members acting against each other, limiter floods.

## Ask for round 5

1. **Before Neon codes:** I write the specifications into `INVARIANTS.md` and `SCHEMA.md` for the four mechanisms (trusted-device tokens, step-up challenges, import-ID semantics, fail-closed index mode), and extend the suites for every finding above, including the sweep additions and the failure-injection mode.
2. **Neon** then makes the extended suite and drills pass, with the same rules as round 4.
3. **Process change:** any new security or storage mechanism Neon needs that isn't specified in `INVARIANTS.md` or `SCHEMA.md` gets proposed in writing first, not invented in code.
