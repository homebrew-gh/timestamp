# Phase 2, Milestone 0 review

Review of Neon's commit `dc87708` (Phase 1 carry-overs) against the scope agreed for Milestone 0:

- R5-D4, R5-D5, R5-D2, R5-D3, R5-A2, R5-A3 and R5-A6;
- for R5-D6, cleanup of empty year folders plus warnings for unknown catalog values;
- the duplicate import-ID rule (SCHEMA §6);
- the two target tests from `5b7b426`.

## Verdict

**Milestone 0 is done.** Every item in scope is fixed, nothing protected changed, and every check passes.

## Checks

- **Protected files:** none changed since `5b7b426` (`INVARIANTS.md`, the review files, `internal/drills`, `inv_*` tests, `ROADMAP.md`, `AGENTS.md`).
- **`go vet`** (with and without `drills`) and **gofmt:** clean.
- **Full suite:** 193/193 pass in two runs. That includes `TestInvStoreShareKeepsUnknownFields` and `TestInvStoreDuplicateImportIDsOnDiskNeverHideEntries`.
- **Race detector:** clean.
- **Drills:** all 9 pass.
  - SIGKILL: 200 kills with 313 entries, 135 entities and 127 events created, and live == rebuilt after every restart.
  - Restore, upgrade, and all six auth drills.
- **Migration crash test (R5-D4),** using the same kill loop that wedged 4 of 40 runs in round 5:
  - The 5,000-entry v2 database, killed during upgrade 40 times: 0 wedged, every run reached v4 with all counts intact, and integrity and foreign-key checks were clean.
  - The 300-entry v3 database, 20 runs: every run reached v4. The media row count differed after some kills, so I traced it. That test database had no media rows in its index, and the new startup pass rebuilds them from disk. A kill mid-pass leaves it partial, and the next full start completes it to exactly what a rebuild from disk gives: 300 entries, 300 media, 343 revisions. That is startup converging (rule 5), not a loss.

## What was checked in the code

- **R5-D4:** migrations run on a dedicated connection with foreign keys off before goose starts. Goose owns each migration's transaction, and a foreign-key check runs afterwards. 0003 and 0004 no longer manage their own transactions. A schema-equivalence test compares against the old result, recorded in `internal/db/testdata/legacy_sqlite_master.txt`. Migration 0004 resolves duplicate import IDs in the index by `manifest_relpath` order, as SCHEMA §6 specifies, without touching disk.
- **R5-D2:** any present `encryption` value that isn't a well-formed object with a known mode fails closed. That covers a missing mode, a non-string mode, an empty mode, `none` with a payload, `age-scrypt-v1` without a safe payload path, and unknown sub-fields.
- **R5-A6:** login attempts for unknown identifiers go to a separate limiter capped at 4,096 keys that refuses new keys when full. Real account buckets stay in the never-evicting limiter, as rule 17 requires.
- **R5-D3, R5-D5, the duplicate import-ID rule, R5-A2, R5-A3, R5-D6:** covered by the target tests and by Neon's own failing-first tests in `milestone0_test.go`, `db_test.go` and `auth_test.go`. All pass.

## Notes, not blocking

- A database that already contains foreign-key violations now refuses to start after migrating, with a clear message, instead of carrying the violations forward. That is the right default. The recovery is `timestamp reindex`, and the restore section of the docs should say so when it is next touched.
- A malformed `encryption` block with extra sub-fields now fails closed. That is stricter than "unknown fields survive", but correct for an access-relevant field (rule 21).

## Next

`PHASE2_PROPOSALS.md` (Milestones 1–6) is waiting for review. Milestones 1–6 shouldn't start until it has been reviewed and turned into spec and tests.
