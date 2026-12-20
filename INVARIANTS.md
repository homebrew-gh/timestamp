# Invariants

These are the rules TimeStamp must never break, in any phase. Each one comes from a bug the Phase 1 reviews actually found, and each is enforced by a permanent test. SCHEMA.md §0 says *what* the system is. This file says *what must stay true while it changes*.

**For anyone changing the code (people or agents):**
- A change that adds a route, a writer, a file format or a credential path must still pass every test below.
- If a rule has to change, change this file and its test in the same commit, and say why.
- Never weaken a test to make it pass.

Test files in the default run: `internal/api/inv_*_test.go`, `internal/archive/inv_*_test.go`, `internal/auth/inv_*_test.go`. Slow drills sit behind the `drills` build tag. Run them with `go test -tags drills ./internal/drills ./internal/api -v -timeout 30m`.

A failure message starts with the finding it guards, e.g. `[R3-N1]`. Look that ID up in [PHASE1_REVIEW.md](PHASE1_REVIEW.md) (R1), [PHASE1_REREVIEW.md](PHASE1_REREVIEW.md) (R2), [PHASE1_ROUND3_REVIEW.md](PHASE1_ROUND3_REVIEW.md) (R3) or [PHASE1_ROUND4_REVIEW.md](PHASE1_ROUND4_REVIEW.md) (R4).

**Mechanisms are specified, not invented.** The password limiter, trusted devices, step-up proofs and import IDs are defined in SCHEMA.md §8, "Security mechanisms". How the server reads files it doesn't fully understand is defined in SCHEMA.md §6, "Reading files the server doesn't fully understand". Build them as written there. If a new security or storage mechanism is needed, propose it in writing (in SCHEMA.md and here) before coding it.

## 1. The archive is the record

1. **Nothing readable ever leaves `archives/`.**
   - This applies to every canonical file: `entry.json`, revisions, `entry.state.json`, `entities.json`, `archive.json` and `legacy.json`.
   - No reader (reindex, startup reconcile, restore, export) deletes a file that parses, or moves one anywhere except into the folder its own manifest names (SCHEMA §0 rule 4). Quarantine *copies*, and only files that can't be parsed at all. Leftover `.trash-*` folders from an interrupted hard delete are the one thing a reader removes.
   - A file that parses but doesn't fully validate is indexed read-only (entries) or left alone with its database rows kept (catalog files), as SCHEMA §6 specifies.
   - **No single record can stop recovery:** every per-record failure, constraint violations included, is a warning that skips that record.
   - **No entry is ever skipped or hidden because its import ID collides with another's.** The later one is indexed without the import ID (SCHEMA §6, "Duplicate import IDs on disk").
2. **Live database == rebuilt database.**
   - After any sequence of API operations, deleting the database and running `timestamp reindex` must give identical contents in every disk-derived table (apart from documented fields such as `change_seq` and `sync_epoch`).
   - So every writer must go through the shared indexer.
3. **Disk is written only after validation, and the database never overwrites disk.**
   - Every value is checked before the first byte reaches disk: format, enum, reference, path, and every uniqueness key any migration defines.
   - If the database step fails after a disk write, the disk write is undone. That includes moves, media links and state files.
   - An undo removes only that request's own changes. It never restores a whole-file snapshot over writes that other requests made in the meantime and were already acknowledged.
   - A shared copy is built completely before anything appears in a wider folder.
   - Disk files are read, modified and written back. They are never regenerated from SQLite (the single exception, a missing `archive.json`, is in SCHEMA §6).
4. **Unknown fields survive.** Any field the code doesn't know, at any depth including inside array items, is kept byte-for-byte in meaning through every revision, share and catalog rewrite.
5. **Startup converges, then stays still.**
   - After a crash at any point, the next start brings the database back in line with disk: entries, `entities.json`, shared events, folder placement, `.trash-*` and temp files.
   - A second restart changes nothing: no rewrites, and `change_seq` doesn't move.
6. **Ambiguity never picks the stale or the wider copy.**
   - If two folders hold one entry ID, the highest `revision.version` wins, in reindex and reconcile alike, with a warning. On a tie, the narrowest visibility wins.
   - One entry ID in two archives never flips between copies.
   - A missing or corrupt `archive.json` never removes members.
7. **One server process per data folder, and paths are resolved once.**
   - Relative and absolute `--data` behave identically.
   - No path built from input (dates, usernames, media relpaths, slugs) can resolve outside its bucket.
   - Entry folders are recognised only at their exact depth, and usernames that collide with layout names are refused (SCHEMA §6).
21. **Fail closed when a file isn't understood.**
    - Any access-relevant field the server can't understand makes the record owner-only everywhere it appears. Access-relevant means visibility, `unlock`, `encryption`, or a `schema_version` newer than the server supports.
    - This applies equally to records already indexed with a wider visibility.
    - Read-only records refuse every API write except the owner's delete.

## 2. Privacy

8. **Hidden is the same as missing.**
   - For anyone who can't see a record, every route returns the byte-identical response a nonexistent ID gets.
     - "Anyone" includes other members, readers, members of other archives, admins acting on someone else's private, after-death or time-locked records, and tokens whose allowed visibilities exclude the record.
     - Being an admin never grants sight of someone else's private record.
   - This applies to entries, entities, shared events, entity links, drafts, pins, media and exports, and to private, after-death, time-locked and soft-deleted records (family ones included).
   - It also applies to client-chosen identifiers: no uniqueness check on a client-chosen value may reveal a hidden record. Media IDs are assigned by the server.
   - Error messages never echo another person's identifiers, import IDs or content.
9. **Derived data follows its source (SCHEMA rule 10).** Counts, wall and dial cells, world days, search hits, entity mentions, entity links, pins and export contents appear only to people who can see the record they came from.
10. **Import IDs mean "never import twice", and never cross owners.** The exact rules are in SCHEMA §8, "Security mechanisms", 4:
    - Entry `external_id`s are unique per (archive, owner) whatever the visibility, so changing visibility never creates a duplicate or a collision.
    - Archive-wide entities are unique per archive; private entities per owner.
    - Another owner's identical value is never a match and never an oracle.
    - The owner's own narrower token gets a content-free `409 {"error":"conflict"}`. That deliberate trade-off reveals only that its own owner already imported that ID.
11. **Widening copies, narrowing moves, and only the owner does either.**
    - Every path that changes visibility (PATCH, draft Done, share, re-share, legacy release, restore) applies the same checks.
    - A shared copy carries none of the private history, private entities, private events or unapproved links.
    - Re-sharing never erases what other members added to the copy, even when the owner's source has its own value for the same item.
    - Encrypted entries are never rewritten as plaintext.
    - **Promotion moves only the record promoted:** links and relationships created while it was private stay owner-only until the owner promotes each one.
22. **Only the owner changes an entry; others touch only what they added.** Contributors may correct transcripts and add pins on family entries they can see. A non-owner may remove only the pins they added. Nobody but the owner changes content, visibility or existence; an admin may restore soft-deleted family and public entries only.

## 3. Identity and access

12. **Tokens can't become people.**
    - Only a session or a per-request NIP-98 caller reaches account, token, admin and invitation routes, including any route that authenticates inline.
    - No route turns a token into a session.
    - A minted token is never broader than its caller.
    - Invitation acceptance by an existing account requires that account to be signed in, never checks its password, and mints nothing.
    - Accepting an invitation for an archive you already belong to is refused; it never changes a role.
13. **Every route is gated by its class.**
    - Scope, kind, archive and visibility checks live in middleware per route class.
    - A new route that isn't classified fails the route sweep test.
14. **Every credential change needs a step-up**, exactly as SCHEMA §8, "Security mechanisms", 3 specifies.
    - **What needs it:**
      - adding or removing a key;
      - setting, changing or removing a password;
      - changing an email or `email_reset_allowed`;
      - every admin action on credentials or roles, on anyone's account including the admin's own. These require the acting admin's own step-up.
    - **What counts as a step-up:**
      - a session alone never does;
      - a key being added can't sign its own;
      - a NIP-98 step-up is bound to this request's URL, method and body, and to a single-use `step_up` challenge for this user;
      - failed `current_password` attempts count in the password limiter.
15. **Removing a credential ends what it started.**
    - Removing a key, changing or resetting a password, or reclaiming an account revokes the sessions and minted tokens that depended on it.
    - Every credential change also revokes all of that user's trusted devices except the one making the change.
16. **The server decides its own URL.**
    - NIP-98 `u` must equal the configured public URL exactly.
    - Forwarded headers are trusted only from configured proxies and never override the host.
17. **Every password guess is limited, and the limits can't be dodged or turned against the owner**, as SCHEMA §8, "Security mechanisms", 1 and 2 specify.
    - **One limiter, everywhere:** every place a password is checked goes through the same limiter: login, step-up, and later reset. Invitation acceptance never checks an existing account's password.
    - **Atomic reservations:** failed attempts are reserved before checking.
    - **Keys and ceiling:**
      - limits are keyed by trusted client address (every `X-Forwarded-For` line considered, IPv6 grouped by /64);
      - there is a per-account ceiling for attempts without a trusted device;
      - failure buckets are never evicted before they expire, whatever else floods the limiter;
      - a full request-rate map refuses new clients rather than evicting.
    - **Trusted devices:** a trusted device is a random, server-stored, expiring, revocable token. It never authenticates by itself, and it has its own small failure limit. A device token is valid only for its own account.
    - **What never blocks the owner:** someone else's failures, when the owner signs in with a Nostr signature or with a valid trusted device, even from the same address or /64 as the attacker.
    - **Bounded cost:** limiter state and per-request cost stay bounded.
18. **Cookie-authenticated writes, login included, require a matching `Origin` and `application/json`.** Logout works with an expired or revoked cookie.

## 4. Recovery

19. **A lost database is recoverable from the command line.** Running `reindex` and then `reclaim` restores every account's access. Every CLI command works with flags in any order and refuses, without side effects, a data path that doesn't exist.
20. **The drills pass before any phase closes:**
    - the real-binary crash loop (at least 200 kills, default `./data`, live == rebuilt after every restart);
    - the restore drill with a stale backup;
    - the upgrade drill: data made by an older binary is reindexed, exported and edited by the new one with nothing quarantined or lost.
23. **Every sweep and drill proves it exercised something.**
    - A drill counts its successful operations and fails if they fall below its floor.
    - A sweep fails if it covered fewer routes, callers or targets than its table lists.
    - Failure injection (forcing the database step to fail after each disk write) is part of the default suite.

## 5. Media, background work and the outside world (Phase 2)

24. **Secrets stay encrypted and stay in their row** (SCHEMA §10.1).
    - Every stored secret is encrypted with a key derived from `server.key` and bound to its own row; one copied to another row can't be decrypted.
    - No response, log, job payload or export holds a secret or any part of one.
    - A row that can't be decrypted asks for re-entry; it never stops startup or blocks the archive.
    - Key rotation survives a crash at any step; startup never deletes a key a row still uses.
25. **Background work is never lost and never overwrites newer state** (SCHEMA §10.2).
    - A job commits only while it still holds its lease, re-checked under the lock.
    - Every derived result is on disk, so live == rebuilt holds without re-running jobs; after a rebuild, startup queues again whatever output is missing.
    - Nothing is derived from an encrypted or fail-closed entry.
    - Hostile media can't make ffmpeg read anything but the file it was given.
26. **The server reaches out only where it is allowed** (SCHEMA §10.4, §10.5).
    - URLs people enter never reach loopback, private, link-local or other non-public addresses, by IP, DNS, redirect, IPv6 tunnel prefix or environment proxy.
    - Errors from outside are never echoed to people.
    - Audio goes to a remote transcription service only with the server switch and the right owner's opt-in, checked at the moment of sending.
27. **Uploads and media follow the entry's rules** (SCHEMA §10.3, §10.6).
    - Upload IDs are hidden the same as missing; one writer per upload; an upload attaches to one entry only and its file is never lost or duplicated.
    - Every media route answers exactly as reading its entry would, with one identical `404`.
    - Media is never cached as `public`, and its type comes from its bytes, never from the uploader.
28. **Email can't be used to flood an inbox or find an account** (SCHEMA §10.7). Password reset always answers the same `202`; at most 3 emails per address per hour; a used reset link revokes everything that account had signed in.

## 6. Search by meaning (Phase 4 bolt-on)

29. **Search by meaning never reaches past what a person may see, and never needs the model to stay correct** (SCHEMA §11.10).
    - A hidden entry is never scored, ranked or returned by `match=meaning|both` or by `related`; `related` on a hidden entry is identical to a missing one.
    - Encrypted, deleted, fail-closed and draft text never reaches the embedding service.
    - The vector cache lives outside the database and `archives/`: live == rebuilt holds without it, `reindex` keeps it, and a hard delete removes the entry's vectors.
    - With no service configured, or the service down, search answers with words, never an error.

## 7. The sync feed (Phase 4)

30. **The sync feed mirrors the list and reveals nothing hidden** (SCHEMA §12.2).
    - A copy kept by following the feed always equals what the same caller can list now, through any mix of changes, narrowing, unlocking, soft and hard deletes, at any page size, and paging never skips or repeats an entry.
    - Nothing in an answer or a cursor reveals an entry, or that something changed, that the caller couldn't see: hidden activity leaves the feed an empty page, removals go only to people who could see the entry, and a first full listing never names entries deleted before it.
    - A cursor is opaque, and one made before a reindex, for other access, another archive or person, or past what the database holds answers `410`, never a wrong page.
    - Every write that changes what a client shows for an entry takes a fresh change number.

## 8. Links and cards (Phase 4)

31. **Cards and links reveal nothing hidden, and agents only propose them** (SCHEMA §12.4).
    - A card or link answer for a ref the caller can't see is byte-identical to one for a ref that doesn't exist, and a batch of cards leaves both out alike.
    - A link list never names a record the caller can't see, in either direction, and a card's counts include only entries the caller can see.
    - A link from a record to one narrower than its audience is refused exactly like a link to a missing record, through the link routes, entry revisions and approved proposals alike.
    - A key with only `draft` changes no link, person or event: its proposals change nothing until the person approves them, and Approve runs every check the direct route runs.

## 9. Hiding an entry from agents (Phase 4)

32. **An entry hidden from agents is missing to every key** (SCHEMA §12.5).
    - For a `mcp`, `api` or `peer_app` key, including the owner's own, every route answers for a hidden entry, its media and its ID exactly as for one that doesn't exist, and no list, count, search, card, link, day, world day or feed page names it. People who can see it still do, unchanged.
    - Only the owner, signed in as a person, can set or clear it; a key sending the field writes nothing.
    - Turning it on sends keys that had the entry a removal in the sync feed; nobody else gets one.
    - Search by meaning and related entries never rank or name it for a key, though people still find it by meaning.
    - An unreadable value on disk hides the entry from agents (fail closed), and `live == rebuilt` holds.

## Which tests enforce which rule

Run one rule's tests with `go test ./internal/... -run '<name>'`. Names starting with `TestDrill` or `TestInvAuthDrill` need `-tags drills`.

| Rule | Tests |
|---|---|
| 1 | `TestInvStoreParseableEntriesNeverLeaveArchives` (api and archive), `TestInvStoreOnlyUnparseableIsQuarantined`, `TestInvStoreExportSurvivesOddEntries`, `TestInvStoreExportManifestHashes`, `TestDrillRestore`, `TestDrillUpgrade`, `TestInvStoreUnparseableCanonicalFilesQuarantineCopies`, `TestInvStoreUndecodableCanonicalFilesLeftInPlace`, `TestInvStoreUndecodableCatalogFilesKeptAndWritesRefused`, `TestInvStoreFutureValuesNeverAbortReindex`, `TestInvStoreDuplicateImportIDsOnDiskNeverHideEntries` |
| 2 | `TestInvStoreLiveEqualsRebuiltRichScenario`, `TestInvStoreDBOnlyStateSurvivesReindex`, `TestDrillSIGKILLLoop`, `TestInvStoreFailureInjectionDiskUnchanged`, `TestInvStoreConcurrentCatalogWritesKeepAcknowledged`, `TestInvP2WorldCaptureAttachesToEntryDays`, `TestInvP2OTSStampsAtEveryCalendar`, `TestInvP3NewAudioGetsServerTranscript`, `TestInvP3SuppliedTranscript`, `TestInvP3TranscriptAtCreation`, `TestInvP3CaptureFilesTaggedEntries`, `TestInvP3MCPCaptureFilesAudioWithTranscript` |
| 3 | `TestInvPrivInvalidInputRejectedWithoutDiskChanges`, `TestInvPrivValidFuzzyDatesAccepted`, `TestInvStoreFailureInjectionDiskUnchanged`, `TestInvStoreFailedShareLeavesFamilyTreeUnchanged`, `TestInvStoreConcurrentCatalogWritesKeepAcknowledged`, `TestInvP3SuppliedTranscript`, `TestInvP3TranscriptAtCreation` |
| 4 | `TestInvStoreUnknownFieldsSurviveRewrites`, `TestInvStoreCatalogRewritesKeepUnknownAndLinks`, `TestInvStoreShareKeepsUnknownFields`, `TestInvStoreStateFileKeepsUnknownFields`, `TestInvP2TxOptInNotInheritedByShare` |
| 5 | `TestInvStoreReconcileConvergesEntries`, `TestInvStoreReconcileConvergesCatalog`, `TestInvStoreReconcileNoChurnOnDuplicateArrays`, `TestInvStoreUncommittedTrashSurvivesReindexAndRestore`, `TestInvStoreEmptyRevisionsLeftoverCleaned`, `TestDrillSIGKILLLoop` |
| 6 | `TestInvStoreDuplicateFoldersHighestRevisionWins`, `TestInvStoreDuplicateFolderNextEditHitsCurrent`, `TestInvStoreArchiveJSONFallbackKeepsMembers`, `TestInvStoreDuplicateTieNarrowestWins`, `TestInvStoreSameEntryIDInTwoArchives`, `TestInvStoreDuplicateImportIDsOnDiskNeverHideEntries` |
| 7 | `TestInvStoreOneServeProcessPerDataDir`, `TestInvStoreRelativeAndAbsoluteDataDir`, `TestInvStorePathTraversalRefused`, `TestInvStoreUsernameExports`, `TestInvStorePrivateUserNamedExportsIndexed`, `TestInvStoreExportsNeverIndexed`, `TestInvStoreEntryFoldersOnlyAtExactDepth` |
| 8 | `TestInvPrivHiddenEqualsMissingSweep`, `TestInvPrivSweepCoversEveryRoute`, `TestInvPrivR4MediaIDsServerAssigned`, `TestInvPrivR4HardDeleteOfOthersSoftDeletedIsMissing`, `TestInvAuthR4MalformedJSONHidesGoTypes`, `TestInvP3SuppliedTranscriptAccess`, `TestInvP3FallbackReader`, `TestInvP3PersonalThemes`, `TestInvP3MCPReadToolsFollowTheKey` |
| 9 | `TestInvPrivReadPathsNeverRevealHidden`, `TestInvStoreExportPerPersonRules`, `TestInvPrivR4FamilyEntryLinksNeverExposeHiddenRecords` |
| 10 | `TestInvPrivExternalIDNoCrossOwnerLeakOrOracle`, `TestInvPrivR4NarrowingNeverCollidesOnImportIDs`, `TestInvPrivR4ImporterRetryAfterNarrowing`, `TestInvStoreImportIDsOneArchiveWideEntity` |
| 11 | `TestInvPrivEditRuleOwnerContributorReader`, `TestInvPrivDoneSameChecksAsPatch`, `TestInvPrivShareStripsPrivateMetadata`, `TestInvPrivReshareRevisesSameCopyAndKeepsCorrections`, `TestInvPrivEncryptedEntriesNeverRewrittenAsPlaintext`, `TestInvPrivRestoreOwnerOrAdminStatusOnly`, `TestInvPrivR4PromotionKeepsPrivateLinksPrivate`, `TestInvPrivR4ReshareKeepsMemberCorrectionOverSourceCorrection`, `TestInvStoreFailedShareLeavesFamilyTreeUnchanged` |
| 12 | `TestInvAuthInvitationAcceptNeverTurnsTokensIntoSessions`, `TestInvAuthAcceptWhileSignedInNeverCreatesSecondAccount`, `TestInvAuthTokenMintingRules`, `TestInvAuthR4InviteAcceptNeverChecksExistingPassword`, `TestInvAuthR4AcceptAsExistingMemberIsConflict`, `TestInvAuthR4StaleCookieLogoutAndAccept`, `TestInvAuthR4EmailInviteDoesNotVerifyEmail`, `TestInvAuthDrillInviteAcceptOracleAtDefaults`, `TestInvP3CaptureTokenMinting`, `TestInvP3CaptureCannotDoAnythingElse`, `TestInvP3PersonalThemes`, `TestInvP3MCPOnlyAcceptsMCPKeys` |
| 13 | `TestInvAuthRouteTableCoversEveryRegisteredRoute`, `TestInvAuthRouteClassSweep`, `TestInvP3CaptureCannotDoAnythingElse`, `TestInvP3MCPOnlyAcceptsMCPKeys`, `TestInvP3MCPDraftAndProof` |
| 14 | `TestInvAuthCredentialChangesRequireStepUp`, `TestInvAuthStolenSessionCannotTakeOverNostrOnlyAccount`, `TestInvAuthChallengesAreSingleUseAndPurposeBound`, `TestInvAuthEmailChangeIsRefusedOrVerifiable`, `TestInvAuthPendingEmailNeverActsAsEmail`, `TestInvAuthEmailCanBeCleared`, `TestInvAuthR4StepUpProofBinding`, `TestInvAuthR4AdminCredentialRoutesNeedOwnStepUp`, `TestInvAuthR4StolenAdminSessionCannotPlantKey`, `TestInvAuthR4StepUpExemptRoutesStayAdminOnly` |
| 15 | `TestInvAuthKeyRemovalEndsItsSessionsAndMintedTokens`, `TestInvAuthPasswordChangeRevokesOthersKeepsCurrent`, `TestInvAuthReclaimRevokesAccess`, `TestInvAuthLastKeyRemovalErrorIsClean`, `TestInvAuthR4DeviceRevocation` |
| 16 | `TestInvAuthNIP98SignInURLBinding`, `TestInvAuthNIP98RequestAuth` |
| 17 | `TestInvAuthLoginFailuresReservedAtomically`, `TestInvAuthLoginUsernameAndEmailShareOneBucket`, `TestInvAuthCorrectPasswordFromOtherIPNotLockedOut`, `TestInvAuthNostrJunkNamingVictimDoesNotLockOut`, `TestInvAuthForwardedForHandling`, `TestInvAuthLimiterForgetsExpiredKeys`, `TestInvAuthNostrSignInStillRateLimitedPerIP`, `TestInvAuthDrillPerAccountCeilingAcrossManyIPs`, `TestInvAuthDrillConcurrentGuessesDefaultLimits`, `TestInvAuthDrillLimiterCostDoesNotGrowWithKeys`, `TestInvAuthR4FailureBucketsSurviveFlood`, `TestInvAuthR4StepUpPasswordFailuresAreLimited`, `TestInvAuthR4DeviceTokenIsRandomAndHashed`, `TestInvAuthR4DeviceExpiresServerSide`, `TestInvAuthR4DeviceCapIsTen`, `TestInvAuthR4DeviceNeverAuthenticatesAlone`, `TestInvAuthR4DeviceOnlyForItsOwnAccount`, `TestInvAuthR4DeviceOwnFailureLimit`, `TestInvAuthR4ValidDeviceNotBlockedByNeighbours`, `TestInvAuthR4DevicesRoutes`, `TestInvAuthDrillFloodAtDefaultCapacity`, `TestInvAuthDrillStepUpOracleAtDefaults` |
| 18 | `TestInvAuthCookieWritesRequireOriginAndJSON`, `TestInvAuthLoginAndSignInRejectCrossSite`, `TestInvAuthSessionCookieAttributes`, `TestInvAuthLogoutAndExpiry`, `TestInvAuthR4StaleCookieLogoutAndAccept` |
| 19 | `TestInvStoreCLIRefusesMissingDataDir`, `TestInvAuthReclaimRevokesAccess`, `TestInvAuthBootstrapClosedOverHTTPAndRaceSafe` |
| 20 | `TestDrillSIGKILLLoop`, `TestDrillRestore`, `TestDrillUpgrade`, `TestInvAuthDrill*` |
| 21 | `TestInvPrivR4FailClosedOnDiskFields`, `TestInvPrivR4ReadOnlyEntriesRefuseWrites`, `TestInvStoreReadOnlyEntriesRefuseWritesExceptOwnerDelete`, `TestInvPrivReadPathsNeverRevealHidden`, `TestInvPrivHiddenEqualsMissingSweep` |
| 22 | `TestInvPrivR4PinsRemovedOnlyByAdderOrOwner`, `TestInvPrivR4AdminRestoreFamilyPublicOnly`, `TestInvPrivEditRuleOwnerContributorReader` |
| 23 | `TestInvStoreFailureInjectionCoversEveryWritePath`, `TestInvStoreFailureInjectionDiskUnchanged`, `TestInvAuthRouteClassSweep`, `TestInvPrivSweepCoversEveryRoute`, `TestInvPrivHiddenEqualsMissingSweep`, `TestInvStoreLiveEqualsRebuiltRichScenario`, `TestDrillSIGKILLLoop`, `TestDrillRestore`, `TestDrillUpgrade` |
| 24 | `TestInvP2SecCredentialsEncryptedAndBoundToRow`, `TestInvP2SecMissingServerKeyFailsClosedNotDown`, `TestInvP2SecRotationCrashRecovery`, `TestInvP2SecCLIRotateKey`, `TestInvP2SecExportNeverCarriesSecrets` |
| 25 | `TestInvP2JobRequeueSweep`, `TestInvP2JobProbeFromState`, `TestInvP2JobDerivedResultsOnDisk`, `TestInvP2JobLeaseFencing`, `TestInvP2JobFfmpegHostileInput` (needs ffmpeg), `TestInvP2WorldSchedulerQueuesYesterdayOnce`, `TestInvP2WorldCaptureAttachesToEntryDays`, `TestInvP2OTSNoCalendarsNeverSilentlyDone`, `TestInvP2OTSStampsAtEveryCalendar`, `TestInvP2OTSUpgradeWaitsForBitcoin`, `TestInvP2OTSReferenceClientReadsProof` (needs `TIMESTAMP_OTS_CLI`), `TestOpenMeteoSummaryIsReadableForCapturedDate` |
| 26 | `TestInvP2OutIPAllowedTable`, `TestInvP2OutNoEnvProxy`, `TestInvP2OutUserClientBlocksLoopback`, `TestInvP2OutAdminClientAllowlist`, `TestInvP2OutRedirects`, `TestInvP2OutChannelSchemes`, `TestInvP2OutChannelErrorsDontEcho`, `TestInvP2TxEndpointLocalClassification`, `TestInvP2TxRemoteGate`, `TestInvP2TxSendTimeCheck`, `TestInvP2TxOptInNotInheritedByShare` |
| 27 | `TestInvP2UpProtocolExactCodes`, `TestInvP2UpWhoMayTouchAnUpload`, `TestInvP2UpOneWriterPerUpload`, `TestInvP2UpQuota`, `TestInvP2UpAttachOnceByRename`, `TestInvP2MediaOwnerHeadersAndRange`, `TestInvP2MediaHiddenEqualsMissing`, `TestInvP2MediaTypeFromBytes`, `TestInvP2MediaEncryptedOriginalOnly` |
| 28 | `TestInvP2MailResetAlwaysSame202AndCapsSends`, `TestInvP2MailResetConfirmRevokesEverything` |
| 29 | `TestInvSemSearchNeverRanksHidden`, `TestInvSemRelatedHiddenEqualsMissing`, `TestInvSemOnlyEligibleTextIsSent`, `TestInvSemCacheOutsideRebuild`, `TestInvSemHardDeleteForgetsVectors`, `TestInvSemFallsBackToWords`, `TestInvSemFindsByMeaning`, `TestInvSemStemming` |
| 30 | `TestInvP4SyncCopyMatchesTheList`, `TestInvP4ChangesRevealNothingHidden`, `TestInvP4ChangesCursors`, `TestInvP4ChangesUnlocking`, `TestInvP4ChangesStartNow`, `TestInvP4EntryWritesTakeChangeNumbers`, `TestInvP4EveryEntryWriteTakesANumber`, `TestInvPrivReadPathsNeverRevealHidden`, `TestInvP4MCPLookupToolsFollowTheKey` |
| 31 | `TestInvP4CardsHiddenEqualsMissing`, `TestInvP4CardContents`, `TestInvP4LinksNeverNameHidden`, `TestInvP4LinkAudienceRule`, `TestInvP4ProposalsChangeNothingUntilApproved`, `TestInvP4MCPCardAndLinkTools`, `TestInvPrivSweepCoversEveryRoute` |
| 32 | `TestInvPrivHiddenEqualsMissingSweep`, `TestInvPrivReadPathsNeverRevealHidden`, `TestInvP4AgentHiddenOnlyOwnerSets`, `TestInvP4AgentHiddenFeed`, `TestInvP4AgentHiddenSearchableByMeaning`, `TestInvP4AgentHiddenTranscribedLikeAnyOther`, `TestInvP4AgentHiddenFailsClosedOnDisk`, `TestInvP4AgentHiddenMCP`, `TestShellHideFromAgentsCheckbox` |
