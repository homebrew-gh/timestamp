# TimeStamp Workspace Rules

## Source of Truth & Spec-First Workflow
- Ground truth lives in checked-in repo docs, not chat history: `BRIEF.md`, `SCHEMA.md`, `ROADMAP.md`, `INVARIANTS.md`, and the latest `PHASE*_REVIEW.md`. Read the relevant sections before designing or changing behavior.
- Build normative mechanisms (especially `SCHEMA.md` §6 and §8) exactly as specified. Do not invent variants.
- If a spec requirement or permanent test appears wrong, incomplete, or impossible, stop and record the problem and proposed fix in a `*_PROPOSALS.md` file instead of coding around it.
- Never mark a phase `Completed` in `ROADMAP.md` or in summaries. Leave it `In review` until the user confirms close-out after review.

## Protected Files & Testing Discipline
- Never weaken, skip, or delete `INVARIANTS.md`, `PHASE*_REVIEW.md`, `internal/drills/*`, or `inv_*_test.go` to make tests pass. Only change a rule and its invariant test together when explicitly authorized.
- **Test first:** write a failing test before implementing a fix or feature, then verify it passes. Test the whole class of bug and sibling code paths (not only one reproducer), include coverage guards so tests cannot pass vacuously, and keep regression tests in the repo.
- Checks are tiered, so small changes iterate quickly (Sam, 18 Dec 2026). Report exact pass/fail results honestly at every tier:
  - **While working**, after each change: `gofmt -l internal/ cmd/` (no output), `go vet ./...`, and `go test -count=1` for the packages you touched (for example `go test -count=1 ./internal/themekit`), with `-run` to narrow it while iterating.
  - **Once before each commit:** `go vet -tags drills ./...`, the full suite `go test -count=1 ./...`, and the race run `go test -race -count=1 -timeout 30m ./...` (the race detector slows the api package to about 20 minutes, over Go's 10-minute default; raised from 20m by Sam, 19 Dec 2026).
  - **Drills** only when a change touches storage, auth, backups, migrations or invariants: `go test -tags drills ./internal/drills ./internal/api -timeout 60m`, once before that commit.

## Core Storage, Concurrency & Migration Invariants
- **Disk (`archives/`) is canonical; SQLite is a disposable index.** Never regenerate disk files from SQLite. Live database state must always equal a fresh `reindex` (`live == rebuilt`).
- **Nothing parseable ever leaves `archives/`.** Quarantine copies (never moves) unparseable files only. Preserve unknown JSON fields at all depths (including shared copies). Fail closed to owner-only read-only on unknown or unreadable access fields.
- **Validate before touching disk; scope rollbacks to the request.** If a database step fails after writing disk, undo only that request's own changes—never roll back a stale snapshot over concurrent acknowledged writes.
- **Locking & SQLite order:** `archive.EntryLocker` mutexes (`Lock`, `LockArchive`) are non-reentrant. Always acquire `EntryLocker` *before* SQLite transactions (never inside a `tx`). When holding `LockArchive(archDir)`, pass `nil` as the locker to internal `archive.*OnDisk` helpers. SQLite uses `MaxOpenConns(1)`, so always close `sql.Rows` before issuing writes on the same connection/transaction.
- **Migrations must be crash-safe and re-runnable.** Either let `goose` own the transaction or make every statement idempotent so a crash between commit and version recording never wedges startup. Update `SCHEMA.md` for every migration.
- **Privacy & Auth:** Hidden records must return byte-identical responses to missing records across all routes; import IDs never cross owners; credential changes require step-up proof through the specified rate-limited path; never auto-accept invitations or overwrite roles for an archive a user already belongs to.

## Git Workflow
- This repository tracks `origin/main` (`https://github.com/homebrew-gh/timestamp`). Commit locally once verified, with commit messages mapping each change to its finding or roadmap item. Do not push unless explicitly asked.
