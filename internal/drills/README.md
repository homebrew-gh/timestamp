# Durability drills

Slow drills that run the real `timestamp` binary. INVARIANTS.md §4.20 requires them
to pass before any phase closes. They are behind the `drills` build tag, so
`go test ./...` skips them.

```sh
go test -tags drills ./internal/drills -v -timeout 30m
```

Run a single drill with `-run`, for example `-run TestDrillRestore`.

| Drill | What it does | Knobs |
|---|---|---|
| `TestDrillSIGKILLLoop` | Builds `./cmd/timestamp` and runs `bootstrap` and `serve` from a temp working directory with the default relative `./data`. Two writers create, patch, share, narrow, soft-delete, hard-delete and restore entries, and create entities and shared events. The server is SIGKILLed at a random point (30 to 280 ms) and then restarted, which runs the startup reconcile. After every restart the live DB is diffed against a brand-new DB rebuilt from a copy of `archives/`, across every `[disk]` table. Every 25 kills it also checks that a clean restart with no writes changes nothing. | `TIMESTAMP_DRILL_KILLS` (default 200) |
| `TestDrillRestore` | Restore drill from PHASE1_REREVIEW.md B5, using the real CLI. It runs `backup`, then keeps working: a new entity, a new event and a mention, an edit, a hard delete and a soft delete. It also leaves an uncommitted `.trash-<id>` folder, a hand-edited entry with an unknown type (read-only: PATCH must answer 409) and a torn revision file (a copy must land in quarantine while the original stays in place). It then runs `restore <backup>` and checks the API, the quarantine folder, the `sync_epoch` rotation, minimum row counts per table (`[DRILL-COVERAGE]`), and that the live DB equals a rebuild from disk. | none |
| `TestDrillUpgrade` | Builds the binary from an older commit, using `git archive <ref>` into a temp dir and `go build`. The old binary writes entries, media (including shapes it accepted that HEAD's validator rejects), entities, events, edits, a share and deletes. Then HEAD's `reindex`, export, `serve` and PATCH run over that data. Nothing may be quarantined, dropped, left out of the export, or become uneditable. Minimum row counts per table guard against a drill that silently exercised nothing (`[DRILL-COVERAGE]`). | `TIMESTAMP_UPGRADE_FROM` (default `1ce2e91`) |

Every failure message starts with the review finding it guards, for example
`[R3-N1]`, `[R2-B5]` or `[R3-N8]`. `[NEW]` marks a violation that no review
mentions. The drills need `go` and `git` on `PATH`. The upgrade drill needs the
module cache, or network access, to build the old commit.
