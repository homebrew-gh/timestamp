# Phase 1, round 5 review

Review of Neon's commit `c59c3a1` against the Phase 1 close-out bar ([ROADMAP.md](ROADMAP.md), done-check 7 and the close-out note under it). Per that note, this is a check against the bar, not a fresh hunt for new attacks:

- replay every earlier exploit;
- run the suites and drills;
- confirm no test was weakened and no spec rule was quietly bypassed;
- block only on data loss, a privacy leak or account takeover reachable through ordinary use.

## Verdict

**Very close, not closed yet.** Two things stand between round 5 and closing Phase 1:

- **R5-C1:** concurrent creates of people and places lose records the server already confirmed.
- **R5-C2:** a one-line live-vs-rebuilt mismatch.

Everything else on the bar is met.

## What round 5 got right

- **From 56 failing invariant tests to 5, and all 5 were my bugs.** Neon found and correctly diagnosed all three suite problems in `ROUND5_PROPOSALS.md`:
  - the entity-link promotion route that the privacy suite required but two coverage tables didn't list;
  - a limiter test whose own precondition couldn't hold once the test hooks existed;
  - a media helper that put the probed ID into `external_ref`.

  Neon left the protected tests untouched and wrote the problems up, as the process asks. I've applied all three fixes.
- **No test weakened.** Nothing under `inv_*`, `internal/drills`, `INVARIANTS.md` or the review files changed. Neon's edits to its own older tests only follow spec changes.
- **Every round-4 exploit is dead:** A1–A11, S1–S12 and P1–P8, replayed against `c59c3a1` with only the spec's legitimate changes adapted. The critical one (A1, invitation password oracle → admin session) gives three identical `401`s and never runs argon2.
- **Mechanisms built as specified, with no quiet bypass:**
  - one limiter with atomic reservations that never evicts failure buckets;
  - trusted devices: random, hashed, sliding expiry, a cap of 10, revoked on every credential change;
  - step-up proofs bound to URL, method, body hash, a single-use challenge and an existing key;
  - one file reader shared by reindex, reconcile, restore and export;
  - fail closed on unclear access fields;
  - deferred undo on every entry write path.

  The test hooks are plain Go methods. No route, config field or environment variable reaches them.
- **Drills all pass:**
  - SIGKILL: 200 kills with 327 entries, 121 entities and 116 events created, and live == rebuilt after every restart;
  - restore and upgrade (from `1ce2e91`);
  - all six auth drills, including the 140,000-block flood at default capacity.
- **Clean build:** `go vet` (with and without `drills`), gofmt, the race detector (no data races) and two identical full runs.

## Blocks Phase 1

### R5-C1: concurrent catalog writes lose acknowledged records (data loss)

**Where:**
- `handlers_entities.go:229-248` (entity create), with the same pattern at `:331-342`, `:483-494`, `:537-551`, `:696-707` and `:734-748`;
- `archive/snapshot.go` `CaptureCatalogSnapshot`.

**Cause:** the handler snapshots the whole `entities.json` *before* taking the archive lock, and runs the database insert outside the lock. When the insert fails, the rollback writes the stale snapshot back. The usual reason for a failed insert is the import-ID unique index losing a race. That rollback erases every entity other requests wrote in between, including ones already answered `201`. The next restart follows disk, so the database loses them too.

**Trigger (ordinary use):**
- one importer retrying in parallel;
- two members importing the same GEDCOM at once, which is the case SCHEMA §8.4 was written for.

In `TestInvStoreConcurrentCatalogWritesKeepAcknowledged` (new, below), 29 of 30 acknowledged people are missing from `entities.json` on every run. The racing duplicates also get `409` where the spec says `200`.

**Fix (shape, not code):**
- undo only this request's own change (`RemoveEntityOnDisk` exists), or hold the archive lock across snapshot, disk write and database step;
- answer a lost unique-index race through the existing-entity `200` path;
- apply this to every catalog write: entities, private entities, links, shared events and both promotions.

INVARIANTS rule 3 now says this explicitly: an undo removes only its own request's changes.

### R5-C2: promoting a private link leaves its owner in the live database (live ≠ rebuilt)

**Where:** `handleMakeEntityLinkArchiveWide` (`handlers_entities.go`) runs `UPDATE entity_links SET visibility = 'archive'` and keeps `owner_user_id`. A rebuild from disk gives `owner_user_id = NULL` for archive-wide links.

**Caught by:** `TestInvStoreFailureInjectionDiskUnchanged/entity-link-promote/none`, the success path with no failure injected. It breaks rule 2 rather than causing a leak. It's one line, but the bar is that the suites pass.

## Not blocking: Phase 2 list

Each item below fails the severity test: it can't be triggered by ordinary use, or it doesn't lose data, leak privacy or allow takeover. They go on the Phase 2 list. The first one is worth doing in round 6 anyway because it is a one-route sibling of a fix Neon already made.

| ID | Issue | Why not blocking |
|---|---|---|
| R5-A7b | **Nostr sign-in auto-accepts an npub invitation for an archive the user already belongs to.** The DB keeps the old role but `archive.json` gets the invited role (`service.go:511-533`, `handlers_auth.go:110`), so after a rebuild the role changes. Breaks rules 2 and 12. **Recommend fixing in round 6.** | Only an archive owner can trigger it, on their own archive |
| R5-D2 | An `encryption` object with no `mode` is read as unencrypted, so a hand-edited family entry stays family and writable (`parse.go:150-167`) | Needs a hand-edited or foreign-written file |
| R5-D3 | Unknown visibility combined with a constraint error (duplicate media IDs) keeps the old wider row (`reconcile.go:179-181`); reconcile and reindex disagree on duplicate media IDs | Needs a hand-edited file |
| R5-D4 | Migration 0004 isn't idempotent. A kill between its own `COMMIT` and goose recording the version leaves a database that won't start ("duplicate column", 4 of 40 runs, data intact). Databases from `e6afca8` holding round-4 duplicates can't upgrade. **Lesson for every future migration:** make each statement re-runnable, or let goose own the transaction | Data intact, manual fix; no real deployment has `e6afca8` data |
| R5-D5 | Sharing drops unknown fields from the shared copy (`ShareEntryCopy`). The source keeps them. Breaks rule 4, and my suite's rule-4 test doesn't cover the share path | No data lost from the record |
| R5-D6 | Catalog records with unknown values are indexed with no warning or read-only mark; rollback leaves an empty year folder in the wider bucket | No edit route exists yet; nothing leaks |
| R5-A2 | Admin resetting their own password ends their own session (`service.go:1465`); spec says the acting session survives | Stricter than spec |
| R5-A3 | The per-device failure count has no 15-minute window (`window_start_utc` unused) | Stricter than spec |
| R5-A5 | Dead `current_password` branch in `verifyStepUpTx` (`service.go:709-726`) checks a password without the limiter. Unreachable over HTTP today; delete it | Latent only |
| R5-A6 | Failure-bucket keys for nonexistent accounts are bounded only by the request-rate limiter | Internet-scale memory growth only |
| R5-A7 | Step-up check and credential change run in separate transactions | Small window; not exploitable in ordinary use |

## Spec and suite changes made in this review

- **Applied Neon's three suite fixes:**
  - the limiter hook values are now 4/12/3, so exhausting one address stays under the account ceiling;
  - the media helper's `external_ref` comes from the hash, not the probed ID;
  - the link-promotion route is in the auth route table and the failure-injection matrix, and is no longer listed as pending in the privacy sweep.
- **Added** `TestInvStoreConcurrentCatalogWritesKeepAcknowledged` (R5-C1), covering two members and one importer retrying in parallel. It checks acknowledged IDs on disk, in the live database, after a restart and after a fresh rebuild, plus convergence and coverage guards.
- **INVARIANTS.md:**
  - rule 3 now states that an undo is scoped to its own request;
  - rule 1 now says what readers may legitimately do: move an entry into the folder its own manifest names (SCHEMA §0 rule 4), and remove `.trash-*` leftovers.
- **SCHEMA.md:** a step-up refused by the limiter answers `429`; one that was checked and failed answers `403`.

## Results with the fixes applied

- **Default run (twice):** 1 failing test, R5-C2. The new R5-C1 test fails deterministically (3 of 3 runs).
- **Race detector:** the same single failure, no data races.
- **Drills:** all 9 pass.

## Done-checks

| Check | Status |
|---|---|
| 1. Reindex restores everything | Met |
| 2. Private isolation and selective sharing | Met (all privacy replays dead) |
| 3. Export | Met |
| 4. Restore drill | Met |
| 5. Crash drill | Met |
| 6. Sign-in drill | Met |
| 7. Suites and drills pass, mechanisms as specified | **Not met:** R5-C1, R5-C2 |

## Round 6 ask

1. Fix R5-C1 across every catalog write path, and R5-C2.
2. Fix R5-A7b (same rule as A7, on the Nostr sign-in path).
3. Optional, if small: R5-A5 (delete the dead branch).

Everything else in the Phase 2 table waits. After round 6 the review is the same bar check: these tests pass, the drills pass, nothing weakened.
