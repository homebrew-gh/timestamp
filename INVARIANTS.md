# Invariants

These are the rules TimeStamp must never break, in any phase. Each one comes from a bug the Phase 1 reviews actually found, and each is enforced by a permanent test. SCHEMA.md §0 says *what* the system is. This file says *what must stay true while it changes*.

**For anyone changing the code (people or agents):**
- A change that adds a route, a writer, a file format or a credential path must still pass every test below.
- If a rule has to change, change this file and its test in the same commit, and say why.
- Never weaken a test to make it pass.

Test files in the default run: `internal/api/inv_*_test.go`, `internal/archive/inv_*_test.go`, `internal/auth/inv_*_test.go`. Slow drills sit behind the `drills` build tag. Run them with `go test -tags drills ./internal/drills ./internal/api -v -timeout 30m`. A failure message starts with the finding it guards, e.g. `[R3-N1]`. Look that ID up in [PHASE1_REVIEW.md](PHASE1_REVIEW.md) (R1), [PHASE1_REREVIEW.md](PHASE1_REREVIEW.md) (R2) or [PHASE1_ROUND3_REVIEW.md](PHASE1_ROUND3_REVIEW.md) (R3).

## 1. The archive is the record

1. **Nothing readable ever leaves `archives/`.**
   - Reindex, restore, reconcile and export may warn about a parseable `entry.json`, index it read-only, or skip it. They may never move or delete it.
   - Quarantine is only for files that can't be parsed at all, and it copies rather than moves whenever the original is still useful.
   - Unknown types, precisions, provenance values, link refs and newer `schema_version`s are read-only, not invalid (SCHEMA rule 9).
2. **Live database == rebuilt database.**
   - After any sequence of API operations, deleting the database and running `timestamp reindex` must give identical contents in every disk-derived table (apart from documented fields such as `change_seq` and `sync_epoch`).
   - So every writer must go through the shared indexer.
3. **Disk is written only after validation, and the database never overwrites disk.**
   - Every value is checked before the first byte reaches disk: format, enum, reference, uniqueness and path.
   - If the database step fails after a disk write, the disk write is undone.
   - Disk files are read, modified and written back. They are never regenerated from SQLite.
4. **Unknown fields survive.** Any field the code doesn't know, at any depth including inside array items, is kept byte-for-byte in meaning through every revision, share and catalog rewrite.
5. **Startup converges, then stays still.**
   - After a crash at any point, the next start brings the database back in line with disk: entries, `entities.json`, shared events, folder placement, `.trash-*` and temp files.
   - A second restart changes nothing: no rewrites, and `change_seq` doesn't move.
6. **Ambiguity never picks the stale copy.**
   - If two folders hold one entry ID, the highest `revision.version` wins, in reindex and reconcile alike, with a warning.
   - A missing or corrupt `archive.json` never removes members.
7. **One server process per data folder, and paths are resolved once.** Relative and absolute `--data` behave identically. No path built from input (dates, usernames, media relpaths, slugs) can resolve outside its bucket.

## 2. Privacy

8. **Hidden is the same as missing.**
   - For anyone who can't see a record, every route returns the byte-identical response a nonexistent ID gets. "Anyone" includes other members, readers and tokens whose allowed visibilities exclude it.
   - This applies to entries, entities, shared events, drafts, pins and exports, and to private, after-death, time-locked and soft-deleted records.
9. **Derived data follows its source (SCHEMA rule 10).** Counts, wall and dial cells, world days, search hits, entity mentions, pins and export contents appear only to people who can see the entry they came from.
10. **No lookup crosses owners.** Idempotency and uniqueness lookups (`external_id` on entries, entities and shared events) are scoped per owner, so they can't be used to detect, read or squat on someone else's private record.
11. **Widening copies, narrowing moves, and only the owner does either.**
    - Every path that changes visibility (PATCH, draft Done, share, re-share, legacy release) applies the same checks.
    - A shared copy carries none of the private history, private entities, private events or unapproved links.
    - Re-sharing never erases what other members added to the copy.
    - Encrypted entries are never rewritten as plaintext.

## 3. Identity and access

12. **Tokens can't become people.**
    - Only a session or a per-request NIP-98 caller reaches account, token, admin and invitation routes, including any route that authenticates inline.
    - No route turns a token into a session.
    - A minted token is never broader than its caller.
13. **Every route is gated by its class.**
    - Scope, kind, archive and visibility checks live in middleware per route class.
    - A new route that isn't classified fails the route sweep test.
14. **Every credential change needs a step-up.** Adding or removing a Nostr key, and setting, changing or removing a password or email, all require a fresh proof from an existing credential: `current_password`, or NIP-98 signed by a key already on the account.
15. **Removing a credential ends what it started.** Removing a key, changing or resetting a password, or reclaiming an account revokes the sessions and minted tokens that depended on it.
16. **The server decides its own URL.**
    - NIP-98 `u` must equal the configured public URL exactly.
    - Forwarded headers are trusted only from configured proxies and never override the host.
17. **Limits can't be dodged or turned against the owner.**
    - Failed attempts are reserved atomically before checking.
    - Limits are keyed by trusted client address (every `X-Forwarded-For` line considered, IPv6 grouped by /64), and there is a per-account ceiling on password guesses.
    - Someone else's failures never block the owner when they sign in with a Nostr signature (which can't be guessed) or from a device that has signed in before.
    - A password from an unknown device is subject to the account ceiling. That's the deliberate trade-off between brute force and lockout.
    - Limiter state and per-request cost stay bounded.
18. **Cookie-authenticated writes, login included, require a matching `Origin` and `application/json`.**

## 4. Recovery

19. **A lost database is recoverable from the command line.** Running `reindex` and then `reclaim` restores every account's access. Every CLI command works with flags in any order and refuses, without side effects, a data path that doesn't exist.
20. **The drills pass before any phase closes:**
    - the real-binary crash loop (at least 200 kills, default `./data`, live == rebuilt after every restart);
    - the restore drill with a stale backup;
    - the upgrade drill: data made by an older binary is reindexed, exported and edited by the new one with nothing quarantined or lost.

## Which tests enforce which rule

Run one rule's tests with `go test ./internal/... -run '<name>'`. Names starting with `TestDrill` or `TestInvAuthDrill` need `-tags drills`.

| Rule | Tests |
|---|---|
| 1 | `TestInvStoreParseableEntriesNeverLeaveArchives` (api and archive), `TestInvStoreOnlyUnparseableIsQuarantined`, `TestInvStoreExportSurvivesOddEntries`, `TestInvStoreExportManifestHashes`, `TestDrillRestore`, `TestDrillUpgrade` |
| 2 | `TestInvStoreLiveEqualsRebuiltRichScenario`, `TestInvStoreDBOnlyStateSurvivesReindex`, `TestDrillSIGKILLLoop` |
| 3 | `TestInvPrivInvalidInputRejectedWithoutDiskChanges`, `TestInvPrivValidFuzzyDatesAccepted` |
| 4 | `TestInvStoreUnknownFieldsSurviveRewrites`, `TestInvStoreCatalogRewritesKeepUnknownAndLinks` |
| 5 | `TestInvStoreReconcileConvergesEntries`, `TestInvStoreReconcileConvergesCatalog`, `TestInvStoreReconcileNoChurnOnDuplicateArrays`, `TestInvStoreUncommittedTrashSurvivesReindexAndRestore`, `TestInvStoreEmptyRevisionsLeftoverCleaned`, `TestDrillSIGKILLLoop` |
| 6 | `TestInvStoreDuplicateFoldersHighestRevisionWins`, `TestInvStoreDuplicateFolderNextEditHitsCurrent`, `TestInvStoreArchiveJSONFallbackKeepsMembers` |
| 7 | `TestInvStoreOneServeProcessPerDataDir`, `TestInvStoreRelativeAndAbsoluteDataDir`, `TestInvStorePathTraversalRefused`, `TestInvStoreUsernameExports`, `TestInvStorePrivateUserNamedExportsIndexed`, `TestInvStoreExportsNeverIndexed` |
| 8 | `TestInvPrivHiddenEqualsMissingSweep`, `TestInvPrivSweepCoversEveryRoute` |
| 9 | `TestInvPrivReadPathsNeverRevealHidden`, `TestInvStoreExportPerPersonRules` |
| 10 | `TestInvPrivExternalIDNoCrossOwnerLeakOrOracle` |
| 11 | `TestInvPrivEditRuleOwnerContributorReader`, `TestInvPrivDoneSameChecksAsPatch`, `TestInvPrivShareStripsPrivateMetadata`, `TestInvPrivReshareRevisesSameCopyAndKeepsCorrections`, `TestInvPrivEncryptedEntriesNeverRewrittenAsPlaintext`, `TestInvPrivRestoreOwnerOrAdminStatusOnly` |
| 12 | `TestInvAuthInvitationAcceptNeverTurnsTokensIntoSessions`, `TestInvAuthAcceptWhileSignedInNeverCreatesSecondAccount`, `TestInvAuthTokenMintingRules` |
| 13 | `TestInvAuthRouteTableCoversEveryRegisteredRoute`, `TestInvAuthRouteClassSweep` |
| 14 | `TestInvAuthCredentialChangesRequireStepUp`, `TestInvAuthStolenSessionCannotTakeOverNostrOnlyAccount`, `TestInvAuthChallengesAreSingleUseAndPurposeBound`, `TestInvAuthEmailChangeIsRefusedOrVerifiable`, `TestInvAuthPendingEmailNeverActsAsEmail`, `TestInvAuthEmailCanBeCleared` |
| 15 | `TestInvAuthKeyRemovalEndsItsSessionsAndMintedTokens`, `TestInvAuthPasswordChangeRevokesOthersKeepsCurrent`, `TestInvAuthReclaimRevokesAccess`, `TestInvAuthLastKeyRemovalErrorIsClean` |
| 16 | `TestInvAuthNIP98SignInURLBinding`, `TestInvAuthNIP98RequestAuth` |
| 17 | `TestInvAuthLoginFailuresReservedAtomically`, `TestInvAuthLoginUsernameAndEmailShareOneBucket`, `TestInvAuthCorrectPasswordFromOtherIPNotLockedOut`, `TestInvAuthNostrJunkNamingVictimDoesNotLockOut`, `TestInvAuthForwardedForHandling`, `TestInvAuthLimiterForgetsExpiredKeys`, `TestInvAuthNostrSignInStillRateLimitedPerIP`, `TestInvAuthDrillPerAccountCeilingAcrossManyIPs`, `TestInvAuthDrillConcurrentGuessesDefaultLimits`, `TestInvAuthDrillLimiterCostDoesNotGrowWithKeys` |
| 18 | `TestInvAuthCookieWritesRequireOriginAndJSON`, `TestInvAuthLoginAndSignInRejectCrossSite`, `TestInvAuthSessionCookieAttributes`, `TestInvAuthLogoutAndExpiry` |
| 19 | `TestInvStoreCLIRefusesMissingDataDir`, `TestInvAuthReclaimRevokesAccess`, `TestInvAuthBootstrapClosedOverHTTPAndRaceSafe` |
| 20 | `TestDrillSIGKILLLoop`, `TestDrillRestore`, `TestDrillUpgrade`, `TestInvAuthDrill*` |
