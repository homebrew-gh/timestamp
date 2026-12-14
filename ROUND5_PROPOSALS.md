# Round 5 Proposals

This document records cross-suite test omissions and schema clarifications found while implementing `SCHEMA.md` §6, `SCHEMA.md` §8, and `INVARIANTS.md` against the protected test suites at commit `f62d094`.

Per the Round 5 rules, no files in `INVARIANTS.md`, `PHASE1_*.md`, `internal/drills/*`, or `internal/api/inv_*_test.go` / `internal/archive/inv_*_test.go` were modified.

---

## 1. Protected route-table omission for `POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide`

### Problem
There is a direct conflict between the protected privacy sweep and two other protected route-scanning guards when registering `POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide`:

1. `SCHEMA.md` §8 (line 1275), `internal/api/inv_priv_sweep_test.go` (lines 315–318, 371–373, 469–472), and `internal/api/inv_priv_r4_test.go` (lines 350–364) require `internal/api/server.go` to register `POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide` and remove it from `invPrivSpecRoutesPending`. While absent from `server.go`, `TestInvPrivSweepCoversEveryRoute` fails with `[R4-P3]` and `TestInvPrivR4PromotionKeepsPrivateLinksPrivate` fails with 404.
2. However, once `POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide` is registered via `s.mux.HandleFunc(...)` in `internal/api/server.go`:
   - `internal/api/inv_auth_routes_test.go` (`TestInvAuthRouteTableCoversEveryRegisteredRoute`, lines 266–307) scans every `*.go` file in `internal/api` and fails with `[R2-B12]` because `invAuthRouteTable` does not yet include a row for `"POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide"`.
   - `internal/api/inv_store_r4_inject_test.go` (`TestInvStoreFailureInjectionCoversEveryWritePath`, lines 205–256) scans every `internal/api/*.go` file and fails with `[RULE-23]` because `covered` and `invStoreR4Ops()` do not yet include `"POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide"`.

### Action Taken
- Registered and implemented `POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide` cleanly in `internal/api/server.go` and `internal/api/handlers_entities.go` with `withWriteScope` + `CatalogSnapshot` disk rollback.
- Left `inv_priv_sweep_test.go`, `inv_auth_routes_test.go`, and `inv_store_r4_inject_test.go` untouched.
- Added standalone auth-gate and failure-injection coverage for `POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide` in `internal/api/round5_test.go`.

### Proposed Fix to Protected Suites (for Reviewer)
1. In `internal/api/inv_auth_routes_test.go`:
   - Fix `fx.privLink` in fixture setup (if not yet populated) and add to `invAuthRouteTable`:
     ```go
     {"POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide", "promote private entity link", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
     	return invAuthF + "/entity-links/" + fx.privLink + "/make-archive-wide", nil
     }, false},
     ```
2. In `internal/api/inv_store_r4_inject_test.go`:
   - Add `"POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide": true` to `covered` (line 217) and add an `entity-link-promote` op (`must: ["entity_links"]`) to `invStoreR4Ops()`.
3. In `internal/api/inv_priv_sweep_test.go`:
   - Delete `"POST " + invPrivA + "/entity-links/{id}/make-archive-wide": "R4-P3"` from `invPrivSpecRoutesPending` (line 372).

---

## 2. Migration `0004` & `SCHEMA.md §4` Alignments

The following schema details are needed for `SCHEMA.md` §6 and §8 to work together across live writes, startup reconciliation, `reindex`, and upgrades from commit `1ce2e91`:

1. **`auth_challenges.purpose` CHECK**: Add `'step_up'` to `purpose IN ('sign_in', 'add_key', 'signup', 'step_up')` and require `user_id IS NOT NULL` when `purpose IN ('add_key', 'step_up')`, matching `SCHEMA.md` §8 (`POST /api/v1/auth/nostr/challenge { purpose: "step_up" }`).
2. **`entries.read_only` `[disk]` column**: Add `read_only INTEGER NOT NULL DEFAULT 0 CHECK (read_only IN (0, 1))` to `entries` so live writes (`PATCH`, `share`, `pins`, `restore`, `draft/done`) consistently enforce `SCHEMA.md` §6 Case 2 (`409 {"error":"read-only: written by a newer or unknown format"}`) whether the entry arrived via startup reconciliation or `reindex`, while allowing owner soft/hard delete and converging cleanly on `live == rebuilt`.
3. **Relaxed `[disk]` index CHECKs for Rule 1 / `R4-S2`**: Relax `entries.encryption_mode`, `entries.ots_status`, `entities.kind`, `entities.birth_date_precision`, `entities.death_date_precision`, `entities.nostr_pubkey`, and `shared_events.date_precision` CHECK constraints in SQLite so read-only future/unknown values (`age-x25519-v2`, `quantum-v9`, `kind: "pet"`, `precision: "decade"`) index read-only in SQLite instead of failing transaction-wide or forcing `SAVEPOINT` skips that lose entry visibility.
4. **Updated `SCHEMA.md §4`**: Document migration `0004` (`trusted_devices`, `auth_tokens.trusted_device_id`, `auth_challenges.purpose` `'step_up'`, `entries.read_only`, relaxed `R4-S2` CHECKs, 3-column `idx_entries_external_id`, split `idx_entities_external_id_archive` / `idx_entities_external_id_private`, and `entity_links.visibility` / `owner_user_id`).

---

## 3. Protected-Suite Test Bugs Found (Left Untouched per Round 5 Rules)

Per the Round 5 instructions ("Never edit INVARIANTS.md, the review files, internal/drills/*, or any inv_*_test.go file. If you believe one of those tests is wrong, say so in ROUND5_PROPOSALS.md with the reason, and leave the test as it is"), the following two protected tests contain self-inconsistent test bugs and were left untouched:

### 3a. `TestInvAuthCorrectPasswordFromOtherIPNotLockedOut` (`internal/api/inv_auth_ratelimit_test.go:92-95` & `inv_auth_r4_helpers_test.go:103-105`)
- **Problem:** When the server exports `SetPasswordLimits(perAddress, perAccount, perDevice int)` (required by Round 5), `invAuthR4NewEnv` sets `lim.perAddr = 4, lim.perAcct = 10, lim.perDev = 3` (`inv_auth_r4_helpers_test.go:104-105`). Immediately afterward, `TestInvAuthCorrectPasswordFromOtherIPNotLockedOut` asserts:
  ```go
  if e.lim.perAddr+6 >= e.lim.perAcct {
      t.Fatalf("test needs per-address (%d) well below per-account (%d)", e.lim.perAddr, e.lim.perAcct)
  }
  ```
  Because `4 + 6 >= 10` (`10 >= 10`) is true, the test's own precondition fails deterministically before sending any HTTP request whenever `SetPasswordLimits` is implemented.
- **Proposed Fix (for Reviewer):** In `internal/api/inv_auth_r4_helpers_test.go:104` (or `inv_auth_ratelimit_test.go:93`), either use `lim.perAddr, lim.perAcct, lim.perDev = 4, 12, 3` or check `e.lim.perAddr+5 >= e.lim.perAcct`.

### 3b. `invPrivPhotoMedia` prefix leak in `invPrivNormalize` (`internal/api/inv_priv_sweep_test.go:155-157`, `inv_priv_r4_test.go:410`, `inv_priv_sweep_test.go:944`)
- **Problem:** `invPrivPhotoMedia(clientID, sha)` generates `"external_ref": "immich:asset:" + clientID[:8]`. When `TestInvPrivR4MediaIDsServerAssigned` and `TestInvPrivHiddenEqualsMissingSweep/.../POST_entries_media_id` send a previously observed UUIDv7 server media ID `mid` (`"01a2744c-..."`) versus a fresh UUIDv4 `fake` (random 8-char prefix), `createEntry` returns HTTP `201` with newly assigned UUIDv7 media IDs in both cases, echoing the caller-supplied `external_ref` unchanged (`"immich:asset:" + mid[:8]` vs `"immich:asset:" + fake[:8]`). However, `invPrivNormalize(body, probes...)` (`inv_priv_harness_test.go:328`) only replaces full `mid` (`strings.ReplaceAll(body, mid, "<PROBE>")`), leaving the 8-character prefix `"immich:asset:01a2744c"` vs `"immich:asset:<random8>"` unmasked in the normalized comparison. Note that even comparing two nonexistent random UUIDv4 inputs under this helper would differ unless `mid[:8]` is also masked or a constant `external_ref` is used.
- **Proposed Fix (for Reviewer):** In `inv_priv_sweep_test.go:156`, pass a constant `external_ref` (or mask `p[:8]` inside `invPrivNormalize`), since `"client_ref": "cref-" + clientID` already tests correlation preservation without exposing an unmasked 8-char prefix.
