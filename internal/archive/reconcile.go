package archive

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ReconcileReport summarizes Rule 4 startup reconciliation work.
type ReconcileReport struct {
	TempFilesCleaned        int
	FoldersMoved            int
	EntriesSynced           int
	NarrowedRemovalsCreated int
	Warnings                []string
}

// ReconcileStartup runs on server start and restore (Rule 4 & Must-Fix #11):
// it removes stale exact temp files, restores or removes .trash-* folders,
// reconciles catalog files (entities, entity_links, entity_same_as, shared_events),
// reconciles misplaced visibility folders to match entry.json, and re-syncs
// SQLite rows whose metadata, state, pins, or relations lag disk.
func ReconcileStartup(ctx context.Context, dataDir string, sqlDB *sql.DB, locker *EntryLocker) (*ReconcileReport, error) {
	rep := &ReconcileReport{}
	absDataDir, err := filepath.Abs(filepath.Clean(dataDir))
	if err != nil {
		return nil, err
	}
	archivesRoot := filepath.Join(absDataDir, "archives")
	if _, err := os.Stat(archivesRoot); errors.Is(err, os.ErrNotExist) {
		return rep, nil
	} else if err != nil {
		return nil, err
	}

	cleaned, err := cleanTempFilesWithDB(ctx, archivesRoot, sqlDB, &rep.Warnings)
	if err != nil {
		return nil, err
	}
	rep.TempFilesCleaned = cleaned

	dirEntries, err := os.ReadDir(archivesRoot)
	if err != nil {
		return nil, err
	}
	sort.Slice(dirEntries, func(i, j int) bool { return dirEntries[i].Name() < dirEntries[j].Name() })
	seenEntryArchInPass := map[string]string{}
	mediaOwnerInPass := map[string]string{}

	for _, de := range dirEntries {
		if !de.IsDir() {
			continue
		}
		archDir := filepath.Join(archivesRoot, de.Name())
		if catWarns, cErr := DeduplicatePromotedCatalogOnDisk(locker, archDir); cErr != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("dedup catalog %s: %v", de.Name(), cErr))
		} else {
			rep.Warnings = append(rep.Warnings, catWarns...)
		}
		var archManifest ArchiveManifest
		archJSONPath := filepath.Join(archDir, "archive.json")
		rawArch, rArchErr := os.ReadFile(archJSONPath)
		if errors.Is(rArchErr, os.ErrNotExist) {
			var dbID, dbTitle, dbKind, dbCreated string
			var wInt int
			if qErr := sqlDB.QueryRowContext(ctx, `SELECT id, title, kind, world_context_enabled, created_utc FROM archives WHERE slug = ?`, de.Name()).Scan(&dbID, &dbTitle, &dbKind, &wInt, &dbCreated); qErr == nil && dbID != "" {
				archManifest = ArchiveManifest{
					ID:                  dbID,
					Slug:                de.Name(),
					Title:               dbTitle,
					Kind:                dbKind,
					WorldContextEnabled: wInt == 1,
					CreatedUTC:          dbCreated,
					Members:             []ArchiveMember{},
					WorldAdapters:       []WorldAdapterManifest{},
				}
				if mRows, mErr := sqlDB.QueryContext(ctx, `SELECT u.username, m.role FROM archive_members m JOIN users u ON u.id = m.user_id WHERE m.archive_id = ? ORDER BY u.username ASC`, dbID); mErr == nil {
					for mRows.Next() {
						var mem ArchiveMember
						if mRows.Scan(&mem.Username, &mem.Role) == nil {
							archManifest.Members = append(archManifest.Members, mem)
						}
					}
					_ = mRows.Close()
				}
				if rawRec, mErr := MarshalCanonical(archManifest); mErr == nil {
					_ = WriteFileAtomic(archJSONPath, rawRec, 0o644)
				}
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: regenerated missing archive.json from database", de.Name()))
			} else {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: missing archive.json: %v", de.Name(), rArchErr))
				continue
			}
		} else if rArchErr != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: read archive.json: %v", de.Name(), rArchErr))
			continue
		} else {
			pc, pcErr := ParseCatalogJSON(rawArch, &archManifest)
			if pc == ParseCaseUnparseable {
				_, _ = QuarantineFile(absDataDir, archJSONPath)
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("quarantined unparseable archive.json in %s: %v", de.Name(), pcErr))
			} else if pc != ParseCaseValid || ValidateUUID(archManifest.ID) != nil || strings.TrimSpace(archManifest.Slug) == "" {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("undecodable archive.json in %s (kept on disk)", de.Name()))
			}
			if pc != ParseCaseValid || ValidateUUID(archManifest.ID) != nil || strings.TrimSpace(archManifest.Slug) == "" {
				var dbID string
				if qErr := sqlDB.QueryRowContext(ctx, `SELECT id FROM archives WHERE slug = ?`, de.Name()).Scan(&dbID); qErr == nil && dbID != "" {
					archManifest = ArchiveManifest{ID: dbID, Slug: de.Name()}
				} else {
					continue
				}
			} else if normKind, okKind := normalizeArchiveKind(archManifest.Kind); !okKind {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("unknown archive.json kind %q in %s; indexing as %s", archManifest.Kind, de.Name(), normKind))
				archManifest.Kind = normKind
			} else {
				archManifest.Kind = normKind
			}
		}

		// Validate legacy.json parseability on startup without mutating disk (Case 1 copies to quarantine; Case 2 leaves in place).
		legPath := filepath.Join(archDir, "legacy.json")
		if rawLeg, lErr := os.ReadFile(legPath); lErr == nil {
			var lf LegacyFile
			if pc, pcErr := ParseCatalogJSON(rawLeg, &lf); pc == ParseCaseUnparseable {
				_, _ = QuarantineFile(absDataDir, legPath)
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("quarantined unparseable legacy.json in %s: %v", de.Name(), pcErr))
			} else if pc != ParseCaseValid {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("undecodable legacy.json in %s (kept on disk): %v", de.Name(), pcErr))
			}
		}

		// R3-N8 / R4-S1 / R4-S2: reconcile archive & private catalog files before entries.
		if cErr := reconcileArchiveCatalog(ctx, absDataDir, archDir, archManifest.ID, sqlDB, rep); cErr != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile catalog %s: %v", de.Name(), cErr))
		}

		// Discover entries ONLY at exact bucket/<YYYY>/<date>_<id>/ depths (SCHEMA.md §6, R4-S7).
		entryDirs := DiscoverEntryDirs(archDir, &rep.Warnings, &rep.TempFilesCleaned)

		// Group duplicate folders claiming the same entry ID and pick highest revision / narrowest vis / latest created (R3-N3, R4-S8).
		byID := map[string][]entryCandidate{}
		var orderedIDs []string
		for _, ed := range entryDirs {
			manifestPath := filepath.Join(ed, "entry.json")
			rawM, rErr := os.ReadFile(manifestPath)
			if rErr != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", ed, rErr))
				continue
			}
			parsed := ParseEntryForIndex(rawM)
			if parsed.Case == ParseCaseUnparseable {
				_, _ = QuarantineFile(absDataDir, manifestPath)
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("quarantined unparseable entry %s: %s", manifestPath, parsed.warnText()))
				continue
			}
			if parsed.Case == ParseCaseNoIdentity {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile skipped entry without identity %s: %s", manifestPath, parsed.warnText()))
				continue
			}
			if _, seen := byID[parsed.Manifest.ID]; !seen {
				orderedIDs = append(orderedIDs, parsed.Manifest.ID)
			}
			byID[parsed.Manifest.ID] = append(byID[parsed.Manifest.ID], entryCandidate{dir: ed, parsed: parsed, raw: rawM})
		}

		type reconciledWinner struct {
			cand               entryCandidate
			dir                string
			relManifest        string
			state              EntryState
			wantExternalID     *string
			extCollisionWinner string
			rawExternalID      string
		}
		var winners []reconciledWinner
		for _, eid := range orderedIDs {
			winner := chooseWinningEntryCandidate(byID[eid], &rep.Warnings)
			var existingArch string
			_ = sqlDB.QueryRowContext(ctx, `SELECT archive_id FROM entries WHERE id = ?`, eid).Scan(&existingArch)
			if existingArch == "" {
				existingArch = seenEntryArchInPass[eid]
			}
			if existingArch != "" && existingArch != archManifest.ID {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile skipped duplicate entry %s in %s (already owned by archive %s)", eid, de.Name(), existingArch))
				continue
			}
			seenEntryArchInPass[eid] = archManifest.ID

			entryDir := winner.dir
			if !winner.parsed.ReadOnly {
				unlockMove := func() {}
				if locker != nil {
					unlockMove = locker.Lock(eid)
				}
				m := winner.parsed.Manifest
				expectedBucket, bErr := VisibilityBucketDir(archDir, m.Visibility, m.OwnerUsername)
				if bErr == nil {
					relBucket, relErr := RelSlash(expectedBucket, entryDir)
					if relErr != nil || relBucket == ".." || strings.HasPrefix(relBucket, "../") {
						if moved, mvErr := MoveEntryForVisibility(archDir, entryDir, m.Visibility, m.OwnerUsername); mvErr == nil {
							entryDir = moved
							rep.FoldersMoved++
						}
					}
				}
				unlockMove()
			}
			relManifest, err := RelSlash(archDir, filepath.Join(entryDir, "entry.json"))
			if err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", entryDir, err))
				continue
			}
			var st EntryState
			statePath := filepath.Join(entryDir, "entry.state.json")
			if rawSt, sErr := os.ReadFile(statePath); sErr == nil {
				parsedSt, stCase, stErr := ParseEntryStateForIndex(rawSt)
				if stCase == ParseCaseUnparseable {
					_, _ = QuarantineFile(absDataDir, statePath)
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("quarantined unparseable entry.state.json %s: %v", statePath, stErr))
				} else if stCase != ParseCaseValid {
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("undecodable entry.state.json %s (kept on disk): %v", statePath, stErr))
					st = parsedSt
				} else {
					st = parsedSt
				}
			}
			winners = append(winners, reconciledWinner{
				cand:        winner,
				dir:         entryDir,
				relManifest: filepath.ToSlash(relManifest),
				state:       st,
			})
		}

		sort.Slice(winners, func(i, j int) bool {
			if winners[i].relManifest != winners[j].relManifest {
				return winners[i].relManifest < winners[j].relManifest
			}
			return winners[i].cand.parsed.Manifest.ID < winners[j].cand.parsed.Manifest.ID
		})

		seenExternalExt := map[string]string{}
		for i := range winners {
			m := winners[i].cand.parsed.Manifest
			if m.ExternalID != nil && *m.ExternalID != "" {
				if winners[i].state.DeletedUTC != nil {
					extVal := *m.ExternalID
					winners[i].wantExternalID = &extVal
				} else {
					extKey := m.OwnerUsername + "\x00" + *m.ExternalID
					if winID, dup := seenExternalExt[extKey]; dup {
						winners[i].extCollisionWinner = winID
						winners[i].rawExternalID = *m.ExternalID
						winners[i].wantExternalID = nil
					} else {
						seenExternalExt[extKey] = m.ID
						extVal := *m.ExternalID
						winners[i].wantExternalID = &extVal
					}
				}
			}
			for _, med := range m.Media {
				if med.ID == "" {
					continue
				}
				if med.OriginalRelpath != nil && strings.TrimSpace(*med.OriginalRelpath) != "" {
					if _, rErr := SafeJoinInside("/__entry__", *med.OriginalRelpath); rErr != nil {
						continue
					}
				}
				if _, owned := mediaOwnerInPass[med.ID]; !owned {
					mediaOwnerInPass[med.ID] = m.ID
				}
			}
		}

		forceResync := map[string]bool{}
		for i := range winners {
			w := winners[i]
			opts := reconcileEntryOpts{
				relManifest:        w.relManifest,
				state:              w.state,
				wantExternalID:     w.wantExternalID,
				extCollisionWinner: w.extCollisionWinner,
				rawExternalID:      w.rawExternalID,
				mediaOwnerInPass:   mediaOwnerInPass,
				forceResync:        forceResync[w.cand.parsed.Manifest.ID],
				displacedEntries:   forceResync,
			}
			if err := reconcileOneEntry(ctx, absDataDir, archDir, archManifest.ID, w.dir, w.cand.parsed, w.cand.raw, opts, sqlDB, locker, rep); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", w.dir, err))
				reconcileFailClosedSafeguard(ctx, archManifest.ID, w.cand.parsed, w.state.DeletedUTC != nil, sqlDB, locker, rep)
			}
		}
		if len(forceResync) > 0 {
			for i := range winners {
				w := winners[i]
				if !forceResync[w.cand.parsed.Manifest.ID] {
					continue
				}
				opts := reconcileEntryOpts{
					relManifest:        w.relManifest,
					state:              w.state,
					wantExternalID:     w.wantExternalID,
					extCollisionWinner: w.extCollisionWinner,
					rawExternalID:      w.rawExternalID,
					mediaOwnerInPass:   mediaOwnerInPass,
					forceResync:        true,
				}
				if err := reconcileOneEntry(ctx, absDataDir, archDir, archManifest.ID, w.dir, w.cand.parsed, w.cand.raw, opts, sqlDB, locker, rep); err != nil {
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile resync %s: %v", w.dir, err))
				}
			}
		}
	}
	return rep, nil
}

func reconcileArchiveCatalog(ctx context.Context, dataDir, archDir, archiveID string, sqlDB *sql.DB, rep *ReconcileReport) error {
	type catSource struct {
		file          EntitiesFile
		forcePrivate  bool
		ownerOverride string
	}
	var sources []catSource
	var digestParts []string
	skipArchCat := false
	skipPrivUsers := map[string]bool{}

	archPath := filepath.Join(archDir, "entities.json")
	if rawArch, err := os.ReadFile(archPath); err == nil {
		var ef EntitiesFile
		pc, pcErr := ParseCatalogJSON(rawArch, &ef)
		if pc == ParseCaseUnparseable {
			_, _ = QuarantineFile(dataDir, archPath)
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("quarantined unparseable %s: %v", archPath, pcErr))
			skipArchCat = true
		} else if pc != ParseCaseValid {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("skipped undecodable %s (kept on disk, keeping DB rows): %v", archPath, pcErr))
			skipArchCat = true
		} else {
			sum := sha256.Sum256(rawArch)
			digestParts = append(digestParts, "arch:"+hex.EncodeToString(sum[:]))
			sources = append(sources, catSource{file: ef})
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	privRoot := filepath.Join(archDir, "private")
	if privUsers, err := os.ReadDir(privRoot); err == nil {
		sort.Slice(privUsers, func(i, j int) bool { return privUsers[i].Name() < privUsers[j].Name() })
		for _, pu := range privUsers {
			if !pu.IsDir() || strings.HasPrefix(pu.Name(), ".") {
				continue
			}
			pPath := filepath.Join(privRoot, pu.Name(), "entities.json")
			rawP, rErr := os.ReadFile(pPath)
			if rErr != nil {
				continue
			}
			var ef EntitiesFile
			pc, pcErr := ParseCatalogJSON(rawP, &ef)
			if pc == ParseCaseUnparseable {
				_, _ = QuarantineFile(dataDir, pPath)
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("quarantined unparseable %s: %v", pPath, pcErr))
				skipPrivUsers[pu.Name()] = true
				continue
			}
			if pc != ParseCaseValid {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("skipped undecodable %s (kept on disk, keeping DB rows): %v", pPath, pcErr))
				skipPrivUsers[pu.Name()] = true
				continue
			}
			sum := sha256.Sum256(rawP)
			digestParts = append(digestParts, "priv:"+pu.Name()+":"+hex.EncodeToString(sum[:]))
			sources = append(sources, catSource{file: ef, forcePrivate: true, ownerOverride: pu.Name()})
		}
	}

	digest := strings.Join(digestParts, ";")
	metaKey := "catalog_digest:" + archiveID
	var prevDigest string
	if !skipArchCat && len(skipPrivUsers) == 0 && digest != "" {
		if sqlDB.QueryRowContext(ctx, `SELECT value FROM server_meta WHERE key = ?`, metaKey).Scan(&prevDigest) == nil && prevDigest == digest {
			var diskEntCnt, diskEvCnt, diskLinkCnt, diskSameCnt int
			for _, src := range sources {
				diskEntCnt += len(src.file.Entities)
				diskEvCnt += len(src.file.SharedEvents)
				diskLinkCnt += len(src.file.EntityLinks)
				diskSameCnt += len(src.file.SameAs)
			}
			var dbEntCnt, dbEvCnt, dbLinkCnt, dbSameCnt int
			if sqlDB.QueryRowContext(ctx,
				`SELECT (SELECT COUNT(*) FROM entities WHERE archive_id = ?),
				        (SELECT COUNT(*) FROM shared_events WHERE archive_id = ?),
				        (SELECT COUNT(*) FROM entity_links WHERE archive_id = ?),
				        (SELECT COUNT(*) FROM entity_same_as WHERE entity_id IN (SELECT id FROM entities WHERE archive_id = ?))`,
				archiveID, archiveID, archiveID, archiveID,
			).Scan(&dbEntCnt, &dbEvCnt, &dbLinkCnt, &dbSameCnt) == nil {
				if dbEntCnt == diskEntCnt && dbEvCnt == diskEvCnt && dbLinkCnt == diskLinkCnt && dbSameCnt == diskSameCnt {
					return nil
				}
			}
		}
	}

	validEntIDs := map[string]bool{}
	neededUsers := map[string]bool{}
	addUser := func(u *string) {
		if u != nil && strings.TrimSpace(*u) != "" {
			neededUsers[*u] = true
		}
	}
	for u := range skipPrivUsers {
		neededUsers[u] = true
	}
	for _, src := range sources {
		if src.forcePrivate && src.ownerOverride != "" {
			neededUsers[src.ownerOverride] = true
		}
		for _, ent := range src.file.Entities {
			if ent.ID != "" {
				validEntIDs[ent.ID] = true
			}
			addUser(ent.OwnerUsername)
			addUser(ent.LinkedUsername)
			addUser(ent.CreatedByUsername)
		}
		for _, ev := range src.file.SharedEvents {
			addUser(ev.OwnerUsername)
			addUser(ev.CreatedByUsername)
		}
	}

	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON;`); err != nil {
		return err
	}

	_, _ = tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc)
		 VALUES (?, ?, ?, 'family', ?, 1, ?)`,
		archiveID, filepath.Base(archDir), filepath.Base(archDir),
		filepath.ToSlash(filepath.Join("archives", filepath.Base(archDir))),
		time.Now().UTC().Format(time.RFC3339),
	)

	userIDs := map[string]string{}
	uRows, err := tx.QueryContext(ctx, `SELECT id, username FROM users`)
	if err != nil {
		return err
	}
	for uRows.Next() {
		var id, name string
		if uRows.Scan(&id, &name) == nil {
			userIDs[name] = id
		}
	}
	_ = uRows.Close()
	nowStr := time.Now().UTC().Format(time.RFC3339)
	for uname := range neededUsers {
		if _, ok := userIDs[uname]; !ok {
			uid, _ := uuid.NewV7()
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO users (id, username, display_name, status, role, created_utc) VALUES (?, ?, ?, 'unclaimed', 'member', ?)`,
				uid.String(), uname, uname, nowStr,
			); err != nil {
				return err
			}
			userIDs[uname] = uid.String()
		}
	}

	skipPrivUIDs := map[string]bool{}
	for uname := range skipPrivUsers {
		if uid := userIDs[uname]; uid != "" {
			skipPrivUIDs[uid] = true
		}
	}
	desiredEntIDs := map[string]bool{}
	desiredEvIDs := map[string]bool{}
	skippedEntIDs := map[string]bool{}
	skippedEvIDs := map[string]bool{}
	// Keep DB entity/event IDs (and their record_links) belonging to skipped catalog files untouched.
	if skipArchCat || len(skipPrivUIDs) > 0 {
		if er, eErr := tx.QueryContext(ctx, `SELECT id, visibility, COALESCE(owner_user_id, '') FROM entities WHERE archive_id = ?`, archiveID); eErr == nil {
			for er.Next() {
				var id, vis, oid string
				if er.Scan(&id, &vis, &oid) == nil {
					if (vis == "archive" && skipArchCat) || (vis == "private" && skipPrivUIDs[oid]) {
						validEntIDs[id] = true
						desiredEntIDs[id] = true
						skippedEntIDs[id] = true
					}
				}
			}
			_ = er.Close()
		}
		if sr, sErr := tx.QueryContext(ctx, `SELECT id, visibility, COALESCE(owner_user_id, '') FROM shared_events WHERE archive_id = ?`, archiveID); sErr == nil {
			for sr.Next() {
				var id, vis, oid string
				if sr.Scan(&id, &vis, &oid) == nil {
					if (vis == "archive" && skipArchCat) || (vis == "private" && skipPrivUIDs[oid]) {
						desiredEvIDs[id] = true
						skippedEvIDs[id] = true
					}
				}
			}
			_ = sr.Close()
		}
	}

	type rcEntityItem struct {
		ent       EntityManifest
		vis       string
		ownerName *string
	}
	var rcEnts []rcEntityItem
	seenEnts := map[string]bool{}
	seenExtEnts := map[string]string{}
	seenEvents := map[string]bool{}
	seenLinks := map[string]bool{}

	for _, src := range sources {
		for _, ent := range src.file.Entities {
			if seenEnts[ent.ID] || ent.ID == "" {
				continue
			}
			seenEnts[ent.ID] = true
			vis := ent.Visibility
			if vis == "" {
				vis = "archive"
			}
			ownerName := ent.OwnerUsername
			if src.forcePrivate {
				vis = "private"
				ownerName = &src.ownerOverride
			}
			rcEnts = append(rcEnts, rcEntityItem{ent: ent, vis: vis, ownerName: ownerName})
		}
	}
	sort.Slice(rcEnts, func(i, j int) bool {
		return rcEnts[i].ent.ID < rcEnts[j].ent.ID
	})
	for _, item := range rcEnts {
		ent := item.ent
		vis := item.vis
		ownerName := item.ownerName
		if ent.ExternalID != nil && *ent.ExternalID != "" {
			var extKey string
			if vis == "archive" {
				extKey = "archive:" + *ent.ExternalID
			} else {
				extKey = "private:" + deref(ownerName) + ":" + *ent.ExternalID
			}
			if winnerID, dup := seenExtEnts[extKey]; dup {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("nulled duplicate entity external_id %q on %s (kept on %s)", *ent.ExternalID, ent.ID, winnerID))
				ent.ExternalID = nil
			} else {
				seenExtEnts[extKey] = ent.ID
				if vis == "archive" {
					var displacedID string
					if qErr := tx.QueryRowContext(ctx,
						`SELECT id FROM entities WHERE archive_id = ? AND visibility = 'archive' AND external_id = ? AND id != ? LIMIT 1`,
						archiveID, *ent.ExternalID, ent.ID,
					).Scan(&displacedID); qErr == nil && displacedID != "" {
						_, _ = tx.ExecContext(ctx, `UPDATE entities SET external_id = NULL WHERE archive_id = ? AND visibility = 'archive' AND external_id = ? AND id != ?`, archiveID, *ent.ExternalID, ent.ID)
					}
				} else if uid := userIDs[deref(ownerName)]; uid != "" {
					var displacedID string
					if qErr := tx.QueryRowContext(ctx,
						`SELECT id FROM entities WHERE archive_id = ? AND visibility = 'private' AND owner_user_id = ? AND external_id = ? AND id != ? LIMIT 1`,
						archiveID, uid, *ent.ExternalID, ent.ID,
					).Scan(&displacedID); qErr == nil && displacedID != "" {
						_, _ = tx.ExecContext(ctx, `UPDATE entities SET external_id = NULL WHERE archive_id = ? AND visibility = 'private' AND owner_user_id = ? AND external_id = ? AND id != ?`, archiveID, uid, *ent.ExternalID, ent.ID)
					}
				}
			}
		}
		if ent.CreatedUTC == "" {
			ent.CreatedUTC = nowStr
		}
		if ent.Kind == "" {
			ent.Kind = "person"
		}
		warnUnknownEntityValues(ent, vis, &rep.Warnings)
		if spErr := withSavepoint(ctx, tx, "sp_rc_ent", func() error {
			return insertEntityRow(ctx, tx, archiveID, ent, vis, ownerName, userIDs)
		}); spErr != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile skipped entity %s: %v", ent.ID, spErr))
			continue
		}
		desiredEntIDs[ent.ID] = true
	}

	for _, src := range sources {
		for _, ev := range src.file.SharedEvents {
			if seenEvents[ev.ID] || ev.ID == "" {
				continue
			}
			seenEvents[ev.ID] = true
			vis := ev.Visibility
			if vis == "" {
				vis = "archive"
			}
			ownerName := ev.OwnerUsername
			if src.forcePrivate {
				vis = "private"
				ownerName = &src.ownerOverride
			}
			warnUnknownSharedEventValues(ev, vis, &rep.Warnings)
			if spErr := withSavepoint(ctx, tx, "sp_rc_ev", func() error {
				return insertSharedEventRow(ctx, tx, archiveID, ev, vis, ownerName, userIDs)
			}); spErr != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile skipped shared_event %s: %v", ev.ID, spErr))
				continue
			}
			desiredEvIDs[ev.ID] = true
		}
	}

	// Sync record_links owned by entities/shared_events cleanly without replacing existing UUIDs or deleting skipped scopes.
	type desiredCatLink struct {
		entityID   *string
		eventID    *string
		ln         RecordLink
		createdBy  *string
		createdUTC string
	}
	desiredRecLinks := map[string]desiredCatLink{}
	for _, src := range sources {
		for _, ent := range src.file.Entities {
			if !desiredEntIDs[ent.ID] {
				continue
			}
			for _, ln := range ent.Links {
				if ValidateSuiteRef(ln.Ref) != nil {
					continue
				}
				rel := ln.Relation
				if rel == "" {
					rel = "related"
				}
				k := ent.ID + "||" + ln.Ref + "|" + rel
				eid := ent.ID
				desiredRecLinks[k] = desiredCatLink{entityID: &eid, ln: ln, createdBy: ent.CreatedByUsername, createdUTC: ent.CreatedUTC}
			}
		}
		for _, ev := range src.file.SharedEvents {
			if !desiredEvIDs[ev.ID] {
				continue
			}
			for _, ln := range ev.Links {
				if ValidateSuiteRef(ln.Ref) != nil {
					continue
				}
				rel := ln.Relation
				if rel == "" {
					rel = "related"
				}
				k := "|" + ev.ID + "|" + ln.Ref + "|" + rel
				evID := ev.ID
				desiredRecLinks[k] = desiredCatLink{eventID: &evID, ln: ln, createdBy: ev.CreatedByUsername, createdUTC: nowStr}
			}
		}
	}
	existingRecLinks := map[string]string{}
	rlRows, rlErr := tx.QueryContext(ctx,
		`SELECT id, COALESCE(from_entity_id, ''), COALESCE(from_event_id, ''), to_ref, relation
		   FROM record_links
		  WHERE archive_id = ? AND (from_entity_id IS NOT NULL OR from_event_id IS NOT NULL)`,
		archiveID,
	)
	if rlErr != nil {
		return rlErr
	}
	for rlRows.Next() {
		var rid, entF, evF, toRef, rel string
		if rlRows.Scan(&rid, &entF, &evF, &toRef, &rel) == nil {
			existingRecLinks[entF+"|"+evF+"|"+toRef+"|"+rel] = rid
		}
	}
	_ = rlRows.Close()
	for k, rid := range existingRecLinks {
		if _, ok := desiredRecLinks[k]; !ok {
			parts := strings.SplitN(k, "|", 4)
			entF, evF := parts[0], parts[1]
			// Preserve links whose owning entity/event belonged to a skipped undecodable catalog file!
			if (entF != "" && skippedEntIDs[entF]) || (evF != "" && skippedEvIDs[evF]) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM record_links WHERE id = ?`, rid); err != nil {
				return err
			}
		}
	}
	for k, d := range desiredRecLinks {
		if _, ok := existingRecLinks[k]; !ok {
			_ = withSavepoint(ctx, tx, "sp_rc_rlink", func() error {
				return insertRecordLink(ctx, tx, archiveID, nil, d.entityID, d.eventID, d.ln, d.createdBy, d.createdUTC, userIDs)
			})
		}
	}

	// Sync entity_links selectively so skipped scopes keep their DB rows.
	if !skipArchCat {
		if _, err := tx.ExecContext(ctx, `DELETE FROM entity_links WHERE archive_id = ? AND visibility = 'archive'`, archiveID); err != nil {
			return err
		}
	}
	elRows, _ := tx.QueryContext(ctx, `SELECT id, COALESCE(owner_user_id, '') FROM entity_links WHERE archive_id = ? AND visibility = 'private'`, archiveID)
	var delLinks []string
	for elRows != nil && elRows.Next() {
		var id, oid string
		if elRows.Scan(&id, &oid) == nil && !skipPrivUIDs[oid] {
			delLinks = append(delLinks, id)
		}
	}
	if elRows != nil {
		_ = elRows.Close()
	}
	for _, id := range delLinks {
		_, _ = tx.ExecContext(ctx, `DELETE FROM entity_links WHERE id = ?`, id)
	}
	for _, src := range sources {
		for _, el := range src.file.EntityLinks {
			if seenLinks[el.ID] || el.ID == "" || !validEntIDs[el.FromEntityID] || !validEntIDs[el.ToEntityID] {
				continue
			}
			seenLinks[el.ID] = true
			linkVis := "archive"
			var linkOwner *string
			if src.forcePrivate {
				linkVis = "private"
				if uid := userIDs[src.ownerOverride]; uid != "" {
					linkOwner = &uid
				}
			}
			if spErr := withSavepoint(ctx, tx, "sp_rc_elink", func() error {
				_, e := tx.ExecContext(ctx,
					`INSERT INTO entity_links (id, archive_id, from_entity_id, to_entity_id, relation, start_date, end_date, notes, visibility, owner_user_id)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					el.ID, archiveID, el.FromEntityID, el.ToEntityID, el.Relation, el.StartDate, el.EndDate, el.Notes, linkVis, linkOwner,
				)
				return e
			}); spErr != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile skipped entity_link %s: %v", el.ID, spErr))
			}
		}
	}

	// Sync entity_same_as when neither archive catalog is skipped.
	if !skipArchCat && len(skipPrivUIDs) == 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM entity_same_as WHERE entity_id IN (SELECT id FROM entities WHERE archive_id = ?) OR same_as_entity_id IN (SELECT id FROM entities WHERE archive_id = ?)`,
			archiveID, archiveID,
		); err != nil {
			return err
		}
	}
	for _, src := range sources {
		for _, sa := range src.file.SameAs {
			if !validEntIDs[sa.EntityID] || !validEntIDs[sa.SameAsEntityID] || sa.EntityID == sa.SameAsEntityID {
				continue
			}
			e1, e2 := sa.EntityID, sa.SameAsEntityID
			if e1 > e2 {
				e1, e2 = e2, e1
			}
			_ = withSavepoint(ctx, tx, "sp_rc_same", func() error {
				_, e := tx.ExecContext(ctx, `INSERT OR IGNORE INTO entity_same_as (entity_id, same_as_entity_id) VALUES (?, ?)`, e1, e2)
				return e
			})
		}
	}

	// Remove DB-only entities/events in non-skipped scopes that no longer exist on disk.
	entRows, err := tx.QueryContext(ctx, `SELECT id FROM entities WHERE archive_id = ?`, archiveID)
	if err == nil {
		var delEnts []string
		for entRows.Next() {
			var id string
			if entRows.Scan(&id) == nil && !desiredEntIDs[id] {
				delEnts = append(delEnts, id)
			}
		}
		_ = entRows.Close()
		for _, id := range delEnts {
			if _, err := tx.ExecContext(ctx, `DELETE FROM entities WHERE id = ?`, id); err != nil {
				return err
			}
		}
	}
	evRows, err := tx.QueryContext(ctx, `SELECT id FROM shared_events WHERE archive_id = ?`, archiveID)
	if err == nil {
		var delEvs []string
		for evRows.Next() {
			var id string
			if evRows.Scan(&id) == nil && !desiredEvIDs[id] {
				delEvs = append(delEvs, id)
			}
		}
		_ = evRows.Close()
		for _, id := range delEvs {
			if _, err := tx.ExecContext(ctx, `DELETE FROM shared_events WHERE id = ?`, id); err != nil {
				return err
			}
		}
	}

	if !skipArchCat && len(skipPrivUsers) == 0 && digest != "" {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO server_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			metaKey, digest,
		); err != nil {
			return err
		}
	} else {
		_, _ = tx.ExecContext(ctx, `DELETE FROM server_meta WHERE key = ?`, metaKey)
	}
	return tx.Commit()
}

type reconcileEntryOpts struct {
	relManifest        string
	state              EntryState
	wantExternalID     *string
	extCollisionWinner string
	rawExternalID      string
	mediaOwnerInPass   map[string]string
	forceResync        bool
	displacedEntries   map[string]bool
}

func reconcileOneEntry(ctx context.Context, dataDir, archDir, archiveID, entryDir string, parsed ParsedEntry, rawM []byte, opts reconcileEntryOpts, sqlDB *sql.DB, locker *EntryLocker, rep *ReconcileReport) error {
	m := parsed.Manifest
	if locker != nil {
		defer locker.Lock(m.ID)()
	}

	mSHA := SHA256Bytes(rawM)
	relManifest := opts.relManifest
	if relManifest == "" {
		var rErr error
		relManifest, rErr = RelSlash(archDir, filepath.Join(entryDir, "entry.json"))
		if rErr != nil {
			return rErr
		}
	}

	st := opts.state
	normalizeEntryState(&st, m.ID, m.Revision.Version, mSHA)

	var dbVis, dbRel, dbSHA, dbType, dbOTS, dbEncMode string
	var dbDel, dbExt, dbVerUTC, dbBodyFmt sql.NullString
	var dbBTC sql.NullInt64
	var dbRev, dbRO, dbAgentHidden int
	var exists bool
	err := sqlDB.QueryRowContext(ctx,
		`SELECT visibility, manifest_relpath, manifest_sha256, current_revision, deleted_utc, entry_type, ots_status, ots_btc_block, ots_verified_utc, read_only, external_id, encryption_mode, hidden_from_agents, body_format
		   FROM entries WHERE id = ?`,
		m.ID,
	).Scan(&dbVis, &dbRel, &dbSHA, &dbRev, &dbDel, &dbType, &dbOTS, &dbBTC, &dbVerUTC, &dbRO, &dbExt, &dbEncMode, &dbAgentHidden, &dbBodyFmt)
	if err == nil {
		exists = true
		diskOTS := st.OTS.Status
		if diskOTS == "" {
			diskOTS = "none"
		}
		otsExtraMatch := nullInt64PtrMatch(dbBTC, st.OTS.BTCBlock) && nullStrPtrMatch(dbVerUTC, st.OTS.VerifiedUTC)
		wantRO := boolToInt(parsed.ReadOnly)
		wantAgentHidden, _ := m.AgentHidden()
		wantBodyFmt := ""
		if m.BodyFormat != nil && *m.BodyFormat == "html" {
			wantBodyFmt = "html"
		}
		bodyFmtMatches := (wantBodyFmt == "" && !dbBodyFmt.Valid) || (wantBodyFmt != "" && dbBodyFmt.Valid && dbBodyFmt.String == wantBodyFmt)
		wantExtStr := ""
		wantExtValid := opts.wantExternalID != nil
		if wantExtValid {
			wantExtStr = *opts.wantExternalID
		}
		extMatches := dbExt.Valid == wantExtValid && (!wantExtValid || dbExt.String == wantExtStr)
		wantEncMode := "none"
		if m.Encryption != nil && m.Encryption.Mode != "" {
			wantEncMode = m.Encryption.Mode
		}
		if !opts.forceResync && extMatches && dbEncMode == wantEncMode &&
			dbAgentHidden == boolToInt(wantAgentHidden) && bodyFmtMatches &&
			dbVis == parsed.EffectiveVisibility && dbRO == wantRO && dbRel == relManifest && dbSHA == mSHA && dbRev == m.Revision.Version &&
			dbType == m.Type && dbDel.String == deref(st.DeletedUTC) && dbDel.Valid == (st.DeletedUTC != nil) && dbOTS == diskOTS && otsExtraMatch {
			var dbEnts, dbLinks, dbMeds, dbRevs int
			_ = sqlDB.QueryRowContext(ctx,
				`SELECT (SELECT COUNT(*) FROM entry_entities WHERE entry_id = ?),
				        (SELECT COUNT(*) FROM record_links WHERE from_entry_id = ?),
				        (SELECT COUNT(*) FROM media_assets WHERE entry_id = ?),
				        (SELECT COUNT(*) FROM entry_revisions WHERE entry_id = ?)`,
				m.ID, m.ID, m.ID, m.ID,
			).Scan(&dbEnts, &dbLinks, &dbMeds, &dbRevs)

			// Count deduplicated valid references so duplicate arrays on disk do not cause restart churn.
			uniqEnts := map[string]bool{}
			for _, eid := range m.EntityIDs {
				var found int
				if sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM entities WHERE id = ? AND archive_id = ?`, eid, archiveID).Scan(&found) == nil && found > 0 {
					uniqEnts[eid] = true
				}
			}
			uniqLinks := map[string]bool{}
			for _, ln := range m.Links {
				if ValidateSuiteRef(ln.Ref) != nil {
					continue
				}
				rel := ln.Relation
				if rel == "" {
					rel = "related"
				}
				uniqLinks[ln.Ref+"\x00"+rel] = true
			}
			uniqMedia := map[string]bool{}
			for _, med := range m.Media {
				if med.ID == "" {
					continue
				}
				if med.OriginalRelpath != nil && strings.TrimSpace(*med.OriginalRelpath) != "" {
					if _, rErr := SafeJoinInside("/__entry__", *med.OriginalRelpath); rErr != nil {
						continue
					}
				}
				uniqMedia[med.ID] = true
			}
			if opts.mediaOwnerInPass != nil {
				for mid := range uniqMedia {
					if opts.mediaOwnerInPass[mid] != m.ID {
						delete(uniqMedia, mid)
					}
				}
			}

			// Compare entry_world_pins exact set so state-only pin/unpin changes converge (R2-B6).
			wantPins := map[string]bool{}
			for _, pin := range st.WorldPins {
				var found int
				if sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM world_items WHERE id = ? AND archive_id = ?`, pin.WorldItemID, archiveID).Scan(&found) == nil && found > 0 {
					wantPins[pin.WorldItemID] = true
				}
			}
			havePins := map[string]bool{}
			pinMatch := true
			if pRows, pErr := sqlDB.QueryContext(ctx, `SELECT world_item_id FROM entry_world_pins WHERE entry_id = ?`, m.ID); pErr == nil {
				for pRows.Next() {
					var wid string
					if pRows.Scan(&wid) == nil {
						havePins[wid] = true
						if !wantPins[wid] {
							pinMatch = false
						}
					}
				}
				_ = pRows.Close()
			}
			if len(havePins) != len(wantPins) {
				pinMatch = false
			}

			mediaStateMatch := dbMeds == len(uniqMedia)
			if mediaStateMatch && len(uniqMedia) > 0 {
				mediaStateMatch = entryMediaStateMatchesDB(ctx, sqlDB, m, st, wantEncMode, uniqMedia)
			}
			if pinMatch && mediaStateMatch && dbEnts == len(uniqEnts) && dbLinks == len(uniqLinks) && dbRevs >= 1 {
				// Always inspect revisions/*.json even when entry.json itself matches the DB so
				// torn/undecodable revision files are quarantined (copy) and warned (R4-S1).
				revDir := filepath.Join(entryDir, "revisions")
				revIssue := false
				uniqRevVers := map[int]bool{m.Revision.Version: true}
				if revFiles, rErr := os.ReadDir(revDir); rErr == nil {
					for _, rf := range revFiles {
						if rf.IsDir() || filepath.Ext(rf.Name()) != ".json" {
							continue
						}
						rPath := filepath.Join(revDir, rf.Name())
						rawR, readErr := os.ReadFile(rPath)
						if readErr != nil {
							rep.Warnings = append(rep.Warnings, fmt.Sprintf("unreadable revision %s: %v", rPath, readErr))
							revIssue = true
							continue
						}
						parsedRev := ParseEntryForIndex(rawR)
						if parsedRev.Case == ParseCaseUnparseable {
							if dataDir != "" {
								_, _ = QuarantineFile(dataDir, rPath)
							}
							rep.Warnings = append(rep.Warnings, fmt.Sprintf("quarantined unparseable revision %s: %s", rPath, parsedRev.warnText()))
							revIssue = true
							continue
						}
						if parsedRev.Case == ParseCaseNoIdentity || parsedRev.Manifest.Revision.Version <= 0 {
							rep.Warnings = append(rep.Warnings, fmt.Sprintf("skipped undecodable revision %s", rPath))
							revIssue = true
							continue
						}
						if parsedRev.ReadOnly {
							rep.Warnings = append(rep.Warnings, fmt.Sprintf("undecodable/read-only revision %s (kept on disk): %s", rPath, parsedRev.warnText()))
						}
						uniqRevVers[parsedRev.Manifest.Revision.Version] = true
					}
				}
				if !revIssue && dbRevs == len(uniqRevVers) {
					return nil
				}
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON;`); err != nil {
		return err
	}

	// Ensure owner username exists (unclaimed placeholder if restoring over older DB).
	var ownerUID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE username = ?`, m.OwnerUsername).Scan(&ownerUID)
	if errors.Is(err, sql.ErrNoRows) {
		u, _ := uuid.NewV7()
		ownerUID = u.String()
		_, err = tx.ExecContext(ctx,
			`INSERT INTO users (id, username, display_name, status, role, created_utc) VALUES (?, ?, ?, 'unclaimed', 'member', ?)`,
			ownerUID, m.OwnerUsername, m.OwnerUsername, time.Now().UTC().Format(time.RFC3339),
		)
	}
	if err != nil {
		return err
	}

	// Ensure archive exists if DB lagged behind disk creation.
	_, _ = tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc)
		 VALUES (?, ?, ?, 'family', ?, 1, ?)`,
		archiveID, filepath.Base(archDir), filepath.Base(archDir), filepath.ToSlash(filepath.Join("archives", filepath.Base(archDir))),
		m.Revision.CreatedUTC,
	)

	// Enforce SCHEMA §6 deterministic duplicate import IDs (manifest_relpath order) and
	// Rule 11 / R5-D3 deterministic media asset ownership (first entry wins).
	m.ExternalID = opts.wantExternalID
	if opts.extCollisionWinner != "" {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("nulled duplicate entry external_id %q on %s (kept on %s)", opts.rawExternalID, m.ID, opts.extCollisionWinner))
	}
	if m.ExternalID != nil && *m.ExternalID != "" && st.DeletedUTC == nil {
		var dupID string
		if qErr := tx.QueryRowContext(ctx,
			`SELECT id FROM entries WHERE archive_id = ? AND owner_user_id = ? AND external_id = ? AND deleted_utc IS NULL AND id != ? LIMIT 1`,
			archiveID, ownerUID, *m.ExternalID, m.ID,
		).Scan(&dupID); qErr == nil && dupID != "" {
			if _, uErr := tx.ExecContext(ctx,
				`UPDATE entries SET external_id = NULL WHERE archive_id = ? AND owner_user_id = ? AND external_id = ? AND deleted_utc IS NULL AND id != ?`,
				archiveID, ownerUID, *m.ExternalID, m.ID,
			); uErr != nil {
				return uErr
			}
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("nulled duplicate entry external_id %q on %s (kept on %s)", *m.ExternalID, dupID, m.ID))
		}
	}

	knownMediaIDs := map[string]bool{}
	for _, med := range m.Media {
		if med.ID == "" {
			continue
		}
		if opts.mediaOwnerInPass != nil {
			ownerID := opts.mediaOwnerInPass[med.ID]
			if ownerID != "" && ownerID != m.ID {
				knownMediaIDs[med.ID] = true
				continue
			}
		}
		// Claim ownership in SQLite if an earlier-displaced entry currently holds med.ID.
		var curMediaEntry string
		if qErr := tx.QueryRowContext(ctx, `SELECT entry_id FROM media_assets WHERE id = ? AND entry_id != ?`, med.ID, m.ID).Scan(&curMediaEntry); qErr == nil && curMediaEntry != "" {
			if _, dErr := tx.ExecContext(ctx, `DELETE FROM media_assets WHERE id = ? AND entry_id != ?`, med.ID, m.ID); dErr != nil {
				return dErr
			}
			if opts.displacedEntries != nil {
				opts.displacedEntries[curMediaEntry] = true
			}
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("reassigned duplicate media ID %s from %s to %s", med.ID, curMediaEntry, m.ID))
		}
	}

	var beforeUnlock, beforeDeleted string
	if exists {
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(unlock_at_utc, ''), COALESCE(deleted_utc, '') FROM entries WHERE id = ?`, m.ID).Scan(&beforeUnlock, &beforeDeleted)
	}
	if err := IndexEntryInTx(ctx, tx, IndexEntryOptions{
		DataDir:             dataDir,
		ArchiveID:           archiveID,
		ArchDir:             archDir,
		EntryDir:            entryDir,
		Manifest:            m,
		State:               st,
		ManifestSHA:         mSHA,
		EffectiveVisibility: parsed.EffectiveVisibility,
		ReadOnly:            parsed.ReadOnly,
		OwnerUserID:         ownerUID,
		ActorUserID:         ownerUID,
		KnownMediaIDs:       knownMediaIDs,
		Warnings:            &rep.Warnings,
	}); err != nil {
		return err
	}

	// Narrowed on disk (SCHEMA §12.2, §12.5): visible to others or agents before and not after.
	if exists {
		nowStr := time.Now().UTC().Format(time.RFC3339)
		var afterVis, afterUnlock, afterDeleted string
		var afterAgentHidden int
		if err := tx.QueryRowContext(ctx, `SELECT visibility, COALESCE(unlock_at_utc, ''), COALESCE(deleted_utc, ''), hidden_from_agents FROM entries WHERE id = ?`, m.ID).Scan(&afterVis, &afterUnlock, &afterDeleted, &afterAgentHidden); err != nil {
			return err
		}
		owner := ownerUID
		narrowed := OthersCouldSee(dbVis, beforeUnlock, beforeDeleted, nowStr) && !OthersCouldSee(afterVis, afterUnlock, afterDeleted, nowStr)
		if narrowed {
			if err := RecordRemovalTx(ctx, tx, m.ID, archiveID, &owner, dbVis, "narrowed", false, dbAgentHidden == 1, nowStr); err != nil {
				return err
			}
			rep.NarrowedRemovalsCreated++
		} else if afterAgentHidden == 1 && dbAgentHidden == 0 && afterDeleted == "" {
			locked := !OthersCouldSee(afterVis, afterUnlock, afterDeleted, nowStr)
			if err := RecordRemovalTx(ctx, tx, m.ID, archiveID, &owner, afterVis, "narrowed", locked, false, nowStr); err != nil {
				return err
			}
			rep.NarrowedRemovalsCreated++
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	rep.EntriesSynced++
	return nil
}

func reconcileFailClosedSafeguard(ctx context.Context, archiveID string, parsed ParsedEntry, isDeleted bool, sqlDB *sql.DB, locker *EntryLocker, rep *ReconcileReport) {
	m := parsed.Manifest
	if locker != nil {
		defer locker.Lock(m.ID)()
	}
	var dbVis string
	var dbRO, dbAgentHidden, dbCleared int
	var dbOwner string
	var dbUnlock, dbDeleted string
	if err := sqlDB.QueryRowContext(ctx, `SELECT visibility, read_only, hidden_from_agents, CASE WHEN title IS NULL AND body IS NULL THEN 1 ELSE 0 END, COALESCE(owner_user_id, ''), COALESCE(unlock_at_utc, ''), COALESCE(deleted_utc, '') FROM entries WHERE id = ?`, m.ID).Scan(&dbVis, &dbRO, &dbAgentHidden, &dbCleared, &dbOwner, &dbUnlock, &dbDeleted); err != nil {
		return
	}
	wantAgentHidden, _ := m.AgentHidden()
	if !parsed.AccessFailClosed && !parsed.ReadOnly && dbVis == parsed.EffectiveVisibility && !(wantAgentHidden && dbAgentHidden == 0) {
		return
	}
	if dbVis == parsed.EffectiveVisibility && dbRO == 1 && (!wantAgentHidden || dbAgentHidden == 1) && (!parsed.AccessFailClosed || dbCleared == 1) {
		return
	}
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	_, _ = tx.ExecContext(ctx, `UPDATE entries SET visibility = ?, read_only = 1, hidden_from_agents = CASE WHEN ? = 1 THEN 1 ELSE hidden_from_agents END WHERE id = ?`, parsed.EffectiveVisibility, boolToInt(wantAgentHidden), m.ID)
	if parsed.AccessFailClosed {
		_, _ = tx.ExecContext(ctx, `UPDATE entries SET title = NULL, body = NULL, caption = NULL, location_label = NULL, location_lat = NULL, location_lon = NULL WHERE id = ?`, m.ID)
		_, _ = tx.ExecContext(ctx, `DELETE FROM entries_fts WHERE entry_id = ?`, m.ID)
	}
	// The owner's copy changes (read-only, maybe fields cleared); others lose it if they could see it (SCHEMA §12.2).
	if err := BumpEntryChangeTx(ctx, tx, m.ID); err != nil {
		return
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	before := dbDeleted == "" && OthersCouldSee(dbVis, dbUnlock, "", nowStr)
	after := !isDeleted && OthersCouldSee(parsed.EffectiveVisibility, dbUnlock, "", nowStr)
	var ownerPtr *string
	if dbOwner != "" {
		ownerPtr = &dbOwner
	}
	if before && !after {
		if err := RecordRemovalTx(ctx, tx, m.ID, archiveID, ownerPtr, dbVis, "narrowed", false, dbAgentHidden == 1, nowStr); err != nil {
			return
		}
	} else if wantAgentHidden && dbAgentHidden == 0 && !isDeleted && dbDeleted == "" {
		locked := !OthersCouldSee(parsed.EffectiveVisibility, dbUnlock, "", nowStr)
		if err := RecordRemovalTx(ctx, tx, m.ID, archiveID, ownerPtr, parsed.EffectiveVisibility, "narrowed", locked, false, nowStr); err != nil {
			return
		}
	}
	if tx.Commit() == nil {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("fail-closed safeguard applied to %s (visibility=%s read_only=1)", m.ID, parsed.EffectiveVisibility))
	}
}

func cleanTempFilesWithDB(ctx context.Context, root string, sqlDB *sql.DB, warnings *[]string) (int, error) {
	count := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".trash-") {
				entryID := strings.TrimPrefix(d.Name(), ".trash-")
				if sqlDB != nil && entryID != "" {
					var dbRel string
					if qErr := sqlDB.QueryRowContext(ctx, `SELECT manifest_relpath FROM entries WHERE id = ?`, entryID).Scan(&dbRel); qErr == nil && dbRel != "" {
						restoreDir := filepath.Join(filepath.Dir(path), filepath.Base(filepath.Dir(filepath.FromSlash(dbRel))))
						if rErr := os.Rename(path, restoreDir); rErr == nil {
							if warnings != nil {
								*warnings = append(*warnings, fmt.Sprintf("restored uncommitted .trash folder for %s -> %s", entryID, restoreDir))
							}
							return filepath.SkipDir
						}
					}
				}
				if rmErr := os.RemoveAll(path); rmErr == nil {
					count++
				}
				return filepath.SkipDir
			}
			return nil
		}
		if isExactTempFile(d.Name()) {
			if rmErr := os.Remove(path); rmErr == nil {
				count++
			}
		}
		return nil
	})
	return count, err
}

func nullStrPtrMatch(ns sql.NullString, ptr *string) bool {
	if ptr == nil {
		return !ns.Valid
	}
	return ns.Valid && ns.String == *ptr
}

func nullIntPtrMatch(ni sql.NullInt64, ptr *int) bool {
	if ptr == nil {
		return !ni.Valid
	}
	return ni.Valid && ni.Int64 == int64(*ptr)
}

func nullInt64PtrMatch(ni sql.NullInt64, ptr *int64) bool {
	if ptr == nil {
		return !ni.Valid
	}
	return ni.Valid && ni.Int64 == *ptr
}

func nullFloatPtrMatch(nf sql.NullFloat64, ptr *float64) bool {
	if ptr == nil {
		return !nf.Valid
	}
	return nf.Valid && nf.Float64 == *ptr
}

type dbMediaStateRow struct {
	proxy, thumb400, thumb1080 sql.NullString
	words, vtt                 sql.NullString
	trStatus                   string
	trModel, trText            sql.NullString
	dur                        sql.NullFloat64
	width, height              sql.NullInt64
}

func entryMediaStateMatchesDB(ctx context.Context, sqlDB *sql.DB, m EntryManifest, st EntryState, encMode string, uniqMedia map[string]bool) bool {
	rows, err := sqlDB.QueryContext(ctx,
		`SELECT id, proxy_relpath, thumb_400_relpath, thumb_1080_relpath, words_relpath, vtt_relpath,
		        transcript_status, transcript_model, transcript_text, duration_sec, width, height
		   FROM media_assets WHERE entry_id = ?`,
		m.ID,
	)
	if err != nil {
		return false
	}
	have := make(map[string]dbMediaStateRow, len(uniqMedia))
	for rows.Next() {
		var id string
		var r dbMediaStateRow
		if err := rows.Scan(&id, &r.proxy, &r.thumb400, &r.thumb1080, &r.words, &r.vtt, &r.trStatus, &r.trModel, &r.trText, &r.dur, &r.width, &r.height); err != nil {
			_ = rows.Close()
			return false
		}
		have[id] = r
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false
	}
	_ = rows.Close()

	if len(have) != len(uniqMedia) {
		return false
	}
	for _, med := range m.Media {
		if !uniqMedia[med.ID] {
			continue
		}
		r, ok := have[med.ID]
		if !ok {
			return false
		}
		mst := st.Media[med.ID]
		trStatus, _ := normalizeTranscriptStatus(mst.Transcript.Status)
		var trText *string
		if corr, okC := m.TranscriptCorrections[med.ID]; okC {
			c := corr
			trText = &c
		} else if mst.Transcript.Text != nil {
			trText = mst.Transcript.Text
		}
		if encMode != "none" {
			trText = nil
		}
		dur, width, height := med.DurationSec, med.Width, med.Height
		if mst.Probe != nil {
			if mst.Probe.DurationSec != nil {
				dur = mst.Probe.DurationSec
			}
			if mst.Probe.Width != nil {
				width = mst.Probe.Width
			}
			if mst.Probe.Height != nil {
				height = mst.Probe.Height
			}
		}
		if !nullStrPtrMatch(r.proxy, mst.ProxyRelpath) ||
			!nullStrPtrMatch(r.thumb400, mst.Thumb400Relpath) ||
			!nullStrPtrMatch(r.thumb1080, mst.Thumb1080Relpath) ||
			!nullStrPtrMatch(r.words, mst.Transcript.WordsRelpath) ||
			!nullStrPtrMatch(r.vtt, mst.Transcript.VTTRelpath) ||
			r.trStatus != trStatus ||
			!nullStrPtrMatch(r.trModel, mst.Transcript.Model) ||
			!nullStrPtrMatch(r.trText, trText) ||
			!nullFloatPtrMatch(r.dur, dur) ||
			!nullIntPtrMatch(r.width, width) ||
			!nullIntPtrMatch(r.height, height) {
			return false
		}
	}
	return true
}
