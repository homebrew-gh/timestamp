# Phase 1, round 6 review

Bar check of Neon's commit `e6c57b7` against the Phase 1 close-out ([ROADMAP.md](ROADMAP.md), done-check 7), as agreed: the round-5 blockers, the recommended fix, the suites and the drills. Not a fresh hunt.

## Verdict

**The bar is met. Phase 1 is complete.**

## Round-5 items

| Item | Result | How it was checked |
|---|---|---|
| **R5-C1** concurrent catalog writes lost acknowledged records | **Fixed, on every path** | Neon chose to hold the archive lock across snapshot, disk write and database step. That is safe only if every writer of the catalog files takes the same lock, so I checked all of them. All six request paths that snapshot now lock first: entity create, entity promote, link create, link promote, shared-event create, shared-event promote. The only other `entities.json` writer is startup reconcile, which runs before the server accepts requests. `reindex` holds the data-folder lock, so it never runs beside a live server. A lost import-ID race now answers through the existing-record `200` path (`409` with `existing_id` for promotion). `TestInvStoreConcurrentCatalogWritesKeepAcknowledged` and Neon's own all-paths test `TestRound6_R5C1_ConcurrentAllCatalogWritePaths` each passed 10 of 10 repeated runs. |
| **R5-C2** link promotion left live ≠ rebuilt | **Fixed** | Promotion clears `owner_user_id`. The failure-injection matrix passes, including the success path. |
| **R5-A7b** Nostr sign-in changed an existing member's role | **Fixed** | Invitations for archives the user already belongs to are skipped, and stay pending rather than being marked accepted. `archive.json` always gets the database's role. |
| **R5-A5** dead password branch in the step-up check | **Removed** | Step-up passwords now go only through the limited API path. |

## Bar

- **Protected files:** none changed since `7a8dce2`. Neon touched five files: two handlers, `snapshot.go`, `service.go` and its own new `round6_test.go`.
- **`go vet`** (with and without `drills`) and **gofmt:** clean.
- **Full suite:** 179/179 pass in two runs.
- **Race detector:** all packages pass, no data races.
- **Drills:** all 9 pass.
  - SIGKILL: 200 kills with 285 entries, 134 entities and 126 events created, and live == rebuilt after every restart.
  - Restore, and upgrade from `1ce2e91`.
  - All six auth drills.

| Done-check | Status |
|---|---|
| 1–6 | Met (unchanged from round 5) |
| 7. Suites and drills pass, mechanisms as specified | **Met** |

## What carries into Phase 2

The deferred items in [PHASE1_ROUND5_REVIEW.md](PHASE1_ROUND5_REVIEW.md), "Not blocking: Phase 2 list", except R5-A7b and R5-A5, which are now fixed. The ones to do first:

- **R5-D4:** make every migration re-runnable after a crash, before the next migration is written.
- **R5-D5:** keep unknown fields in shared copies, and extend the rule-4 test to cover the share path.
- **R5-D2 and R5-D3:** two fail-open cases that need a hand-edited file.

## Six rounds in brief

Each round found less, and the last two found nothing beyond the agreed bar. What made the difference:

- turning every finding into a permanent test;
- writing mechanisms into the spec before they were built;
- coverage guards so a test can't pass by doing nothing;
- Neon writing disagreements down instead of coding around them. In round 5 that caught three bugs in my own suites.

Keep all four for Phase 2.
