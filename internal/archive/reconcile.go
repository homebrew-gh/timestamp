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
	"github.com/homebrew-gh/timestamp/internal/db"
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
		archManifest, err := ReadArchiveManifest(archDir)
		if err != nil {
			var dbID string
			if qErr := sqlDB.QueryRowContext(ctx, `SELECT id FROM archives WHERE slug = ?`, de.Name()).Scan(&dbID); qErr == nil && dbID != "" {
				archManifest = ArchiveManifest{ID: dbID, Slug: de.Name()}
			} else {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", de.Name(), err))
				continue
			}
		}

		// R3-N8: reconcile archive & private catalog files BEFORE reconciling entries
		// so entries referencing newly reconciled entities/events resolve cleanly.
		if cErr := reconcileArchiveCatalog(ctx, absDataDir, archDir, archManifest.ID, sqlDB, rep); cErr != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile catalog %s: %v", de.Name(), cErr))
		}

		// Discover all entry directories and clean empty crash leftovers.
		exportsRoot := filepath.Join(archDir, "exports")
		var entryDirs []string
		for _, top := range []string{"family", "private", "legacy"} {
			topPath := filepath.Join(archDir, top)
			_ = filepath.WalkDir(topPath, func(path string, d fs.DirEntry, wErr error) error {
				if wErr != nil || !d.IsDir() {
					return nil
				}
				if filepath.Clean(path) == filepath.Clean(exportsRoot) {
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(path, "entry.json")); err == nil {
					entryDirs = append(entryDirs, path)
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(path, "revisions")); err == nil {
					if cleanIfEmptyRevisionsLeftover(path) {
						rep.TempFilesCleaned++
						return filepath.SkipDir
					}
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("entry folder missing entry.json: %s", path))
					return filepath.SkipDir
				}
				return nil
			})
		}
		sort.Strings(entryDirs)

		// Group duplicate folders claiming the same entry ID and keep highest revision.version (R3-N3).
		byID := map[string][]entryCandidate{}
		var orderedIDs []string
		for _, ed := range entryDirs {
			rawM, rErr := os.ReadFile(filepath.Join(ed, "entry.json"))
			if rErr != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", ed, rErr))
				continue
			}
			var m EntryManifest
			if jErr := DecodeJSONUseNumber(rawM, &m); jErr != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", ed, jErr))
				continue
			}
			normalizeEntryManifest(&m)
			if vErr := ValidateEntryManifestForIndex(&m); vErr != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", ed, vErr))
				continue
			}
			if _, seen := byID[m.ID]; !seen {
				orderedIDs = append(orderedIDs, m.ID)
			}
			byID[m.ID] = append(byID[m.ID], entryCandidate{dir: ed, manifest: m, raw: rawM})
		}

		for _, eid := range orderedIDs {
			cands := byID[eid]
			var dbRel string
			if len(cands) > 1 {
				_ = sqlDB.QueryRowContext(ctx, `SELECT manifest_relpath FROM entries WHERE id = ?`, eid).Scan(&dbRel)
			}
			chosen := chooseWinningEntryCandidate(cands, archDir, dbRel, &rep.Warnings)
			if err := reconcileOneEntry(ctx, absDataDir, archDir, archManifest.ID, chosen.dir, chosen.manifest, chosen.raw, sqlDB, locker, rep); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", chosen.dir, err))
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

	archPath := filepath.Join(archDir, "entities.json")
	if rawArch, err := os.ReadFile(archPath); err == nil {
		var ef EntitiesFile
		if jErr := DecodeJSONUseNumber(rawArch, &ef); jErr != nil {
			_, _ = QuarantineFile(dataDir, archPath)
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("quarantined corrupt %s: %v", archPath, jErr))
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
			if !pu.IsDir() {
				continue
			}
			pPath := filepath.Join(privRoot, pu.Name(), "entities.json")
			rawP, rErr := os.ReadFile(pPath)
			if rErr != nil {
				continue
			}
			var ef EntitiesFile
			if jErr := DecodeJSONUseNumber(rawP, &ef); jErr != nil {
				_, _ = QuarantineFile(dataDir, pPath)
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("quarantined corrupt %s: %v", pPath, jErr))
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
	if sqlDB.QueryRowContext(ctx, `SELECT value FROM server_meta WHERE key = ?`, metaKey).Scan(&prevDigest) == nil && prevDigest == digest && digest != "" {
		// Verify table counts roughly match in case DB was restored from backup over newer disk files.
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

	validEntIDs := map[string]bool{}
	neededUsers := map[string]bool{}
	addUser := func(u *string) {
		if u != nil && strings.TrimSpace(*u) != "" {
			neededUsers[*u] = true
		}
	}
	for _, src := range sources {
		if src.forcePrivate && src.ownerOverride != "" {
			neededUsers[src.ownerOverride] = true
		}
		for _, ent := range src.file.Entities {
			if ValidateUUID(ent.ID) == nil {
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

	// Ensure archive row exists.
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

	// Upsert entities and shared_events without deleting existing IDs (so entry_entities FKs survive).
	seenEnts := map[string]bool{}
	seenExtEnts := map[string]bool{}
	seenEvents := map[string]bool{}
	seenLinks := map[string]bool{}
	desiredEntIDs := map[string]bool{}
	desiredEvIDs := map[string]bool{}

	for _, src := range sources {
		for _, ent := range src.file.Entities {
			if seenEnts[ent.ID] {
				continue
			}
			seenEnts[ent.ID] = true
			desiredEntIDs[ent.ID] = true
			vis := ent.Visibility
			if vis == "" {
				vis = "archive"
			}
			ownerName := ent.OwnerUsername
			if src.forcePrivate {
				vis = "private"
				ownerName = &src.ownerOverride
			}
			if ent.ExternalID != nil && *ent.ExternalID != "" {
				ownerOrCreator := deref(ownerName)
				if ownerOrCreator == "" {
					ownerOrCreator = deref(ent.CreatedByUsername)
				}
				extKey := vis + ":" + ownerOrCreator + ":" + *ent.ExternalID
				if seenExtEnts[extKey] {
					ent.ExternalID = nil
				} else {
					seenExtEnts[extKey] = true
				}
			}
			if ent.CreatedUTC == "" {
				ent.CreatedUTC = nowStr
			}
			if ent.Kind == "" {
				ent.Kind = "person"
			}
			if err := insertEntityRow(ctx, tx, archiveID, ent, vis, ownerName, userIDs); err != nil {
				return err
			}
		}
		for _, ev := range src.file.SharedEvents {
			if seenEvents[ev.ID] {
				continue
			}
			seenEvents[ev.ID] = true
			desiredEvIDs[ev.ID] = true
			vis := ev.Visibility
			if vis == "" {
				vis = "archive"
			}
			ownerName := ev.OwnerUsername
			if src.forcePrivate {
				vis = "private"
				ownerName = &src.ownerOverride
			}
			if err := insertSharedEventRow(ctx, tx, archiveID, ev, vis, ownerName, userIDs); err != nil {
				return err
			}
		}
	}

	// Sync record_links owned by entities/shared_events cleanly WITHOUT replacing existing
	// matching rows so record_links.id never churns across restarts (R3-L-churn).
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
			if _, err := tx.ExecContext(ctx, `DELETE FROM record_links WHERE id = ?`, rid); err != nil {
				return err
			}
		}
	}
	for k, d := range desiredRecLinks {
		if _, ok := existingRecLinks[k]; !ok {
			if err := insertRecordLink(ctx, tx, archiveID, nil, d.entityID, d.eventID, d.ln, d.createdBy, d.createdUTC, userIDs); err != nil {
				return err
			}
		}
	}

	// Sync entity_links cleanly.
	if _, err := tx.ExecContext(ctx, `DELETE FROM entity_links WHERE archive_id = ?`, archiveID); err != nil {
		return err
	}
	for _, src := range sources {
		for _, el := range src.file.EntityLinks {
			if seenLinks[el.ID] || !validEntIDs[el.FromEntityID] || !validEntIDs[el.ToEntityID] {
				continue
			}
			seenLinks[el.ID] = true
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO entity_links (id, archive_id, from_entity_id, to_entity_id, relation, start_date, end_date, notes)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				el.ID, archiveID, el.FromEntityID, el.ToEntityID, el.Relation, el.StartDate, el.EndDate, el.Notes,
			); err != nil {
				return err
			}
		}
	}

	// Sync entity_same_as cleanly.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM entity_same_as WHERE entity_id IN (SELECT id FROM entities WHERE archive_id = ?) OR same_as_entity_id IN (SELECT id FROM entities WHERE archive_id = ?)`,
		archiveID, archiveID,
	); err != nil {
		return err
	}
	for _, src := range sources {
		for _, sa := range src.file.SameAs {
			if !validEntIDs[sa.EntityID] || !validEntIDs[sa.SameAsEntityID] {
				continue
			}
			e1, e2 := sa.EntityID, sa.SameAsEntityID
			if e1 > e2 {
				e1, e2 = e2, e1
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO entity_same_as (entity_id, same_as_entity_id) VALUES (?, ?)`, e1, e2); err != nil {
				return err
			}
		}
	}

	// Remove DB-only entities/events that no longer exist on disk.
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

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO server_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaKey, digest,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func reconcileOneEntry(ctx context.Context, dataDir, archDir, archiveID, entryDir string, m EntryManifest, rawM []byte, sqlDB *sql.DB, locker *EntryLocker, rep *ReconcileReport) error {
	if locker != nil {
		defer locker.Lock(m.ID)()
	}

	mSHA := SHA256Bytes(rawM)
	expectedBucket, err := VisibilityBucketDir(archDir, m.Visibility, m.OwnerUsername)
	if err != nil {
		return err
	}
	relBucket, relErr := RelSlash(expectedBucket, entryDir)
	if relErr != nil || relBucket == ".." || strings.HasPrefix(relBucket, "../") {
		moved, mvErr := MoveEntryForVisibility(archDir, entryDir, m.Visibility, m.OwnerUsername)
		if mvErr != nil {
			return mvErr
		}
		entryDir = moved
		rep.FoldersMoved++
	}

	relManifest, err := RelSlash(archDir, filepath.Join(entryDir, "entry.json"))
	if err != nil {
		return err
	}

	var st EntryState
	if rawSt, err := os.ReadFile(filepath.Join(entryDir, "entry.state.json")); err == nil {
		_ = DecodeJSONUseNumber(rawSt, &st)
	}
	normalizeEntryState(&st, m.ID, m.Revision.Version, mSHA)

	var dbVis, dbRel, dbSHA, dbType, dbOTS string
	var dbDel sql.NullString
	var dbRev int
	var exists bool
	err = sqlDB.QueryRowContext(ctx,
		`SELECT visibility, manifest_relpath, manifest_sha256, current_revision, deleted_utc, entry_type, ots_status
		   FROM entries WHERE id = ?`,
		m.ID,
	).Scan(&dbVis, &dbRel, &dbSHA, &dbRev, &dbDel, &dbType, &dbOTS)
	if err == nil {
		exists = true
		diskOTS := st.OTS.Status
		if diskOTS == "" {
			diskOTS = "none"
		}
		if dbVis == m.Visibility && dbRel == relManifest && dbSHA == mSHA && dbRev == m.Revision.Version &&
			dbType == m.Type && dbDel.String == deref(st.DeletedUTC) && dbDel.Valid == (st.DeletedUTC != nil) && dbOTS == diskOTS {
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

			if pinMatch && dbEnts == len(uniqEnts) && dbLinks == len(uniqLinks) && dbMeds == len(uniqMedia) && dbRevs >= 1 {
				return nil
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

	if err := IndexEntryInTx(ctx, tx, IndexEntryOptions{
		DataDir:     dataDir,
		ArchiveID:   archiveID,
		ArchDir:     archDir,
		EntryDir:    entryDir,
		Manifest:    m,
		State:       st,
		ManifestSHA: mSHA,
		OwnerUserID: ownerUID,
		ActorUserID: ownerUID,
		Warnings:    &rep.Warnings,
	}); err != nil {
		return err
	}

	if exists && (dbVis == "family" || dbVis == "public") && (m.Visibility == "private" || m.Visibility == "after_death") {
		remSeq, err := db.NextChangeSeq(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO entry_removals (change_seq, entry_id, archive_id, owner_user_id, was_visibility, reason, removed_utc)
			 VALUES (?, ?, ?, ?, ?, 'narrowed', ?)`,
			remSeq, m.ID, archiveID, ownerUID, dbVis, time.Now().UTC().Format(time.RFC3339),
		); err != nil {
			return err
		}
		rep.NarrowedRemovalsCreated++
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	rep.EntriesSynced++
	return nil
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
