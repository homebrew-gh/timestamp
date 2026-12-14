package archive

import (
	"context"
	"database/sql"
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
// it removes stale exact temp files and .trash-* folders, reconciles misplaced
// visibility folders to match entry.json, and re-syncs SQLite rows whose
// manifest_sha256, current_revision, visibility, or manifest_relpath lag disk.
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

	cleaned, err := cleanTempFilesWithDB(ctx, archivesRoot, sqlDB, rep)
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

		// Discover all entry directories and reconcile folder placement first.
		var entryDirs []string
		for _, top := range []string{"family", "private", "legacy"} {
			topPath := filepath.Join(archDir, top)
			_ = filepath.WalkDir(topPath, func(path string, d fs.DirEntry, wErr error) error {
				if wErr != nil || !d.IsDir() {
					return nil
				}
				if d.Name() == "exports" {
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(path, "entry.json")); err == nil {
					entryDirs = append(entryDirs, path)
					return filepath.SkipDir
				}
				return nil
			})
		}
		sort.Strings(entryDirs)

		// Deduplicate multiple folders claiming the same entry ID so startup reconcile
		// stays idempotent across restarts (C10).
		type candEntry struct {
			dir      string
			manifest EntryManifest
			raw      []byte
		}
		byID := map[string][]candEntry{}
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
			byID[m.ID] = append(byID[m.ID], candEntry{dir: ed, manifest: m, raw: rawM})
		}

		for _, eid := range orderedIDs {
			cands := byID[eid]
			chosen := cands[0]
			if len(cands) > 1 {
				var dbRel string
				if sqlDB.QueryRowContext(ctx, `SELECT manifest_relpath FROM entries WHERE id = ?`, eid).Scan(&dbRel) == nil && dbRel != "" {
					for _, c := range cands {
						rel, _ := RelSlash(archDir, filepath.Join(c.dir, "entry.json"))
						if rel == dbRel {
							chosen = c
							break
						}
					}
				}
				for _, c := range cands {
					if c.dir != chosen.dir {
						rep.Warnings = append(rep.Warnings, fmt.Sprintf("duplicate folder for entry %s skipped during reconcile: %s (keeping %s)", eid, c.dir, chosen.dir))
					}
				}
			}
			if err := reconcileOneEntry(ctx, absDataDir, archDir, archManifest.ID, chosen.dir, chosen.manifest, chosen.raw, sqlDB, locker, rep); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", chosen.dir, err))
			}
		}
	}
	return rep, nil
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

	var dbVis, dbRel, dbSHA, dbType string
	var dbDel sql.NullString
	var dbRev int
	var exists bool
	err = sqlDB.QueryRowContext(ctx,
		`SELECT visibility, manifest_relpath, manifest_sha256, current_revision, deleted_utc, entry_type
		   FROM entries WHERE id = ?`,
		m.ID,
	).Scan(&dbVis, &dbRel, &dbSHA, &dbRev, &dbDel, &dbType)
	if err == nil {
		exists = true
		if dbVis == m.Visibility && dbRel == relManifest && dbSHA == mSHA && dbRev == m.Revision.Version &&
			dbType == m.Type && dbDel.String == deref(st.DeletedUTC) && dbDel.Valid == (st.DeletedUTC != nil) {
			var dbEnts, dbLinks, dbMeds, dbRevs int
			_ = sqlDB.QueryRowContext(ctx,
				`SELECT (SELECT COUNT(*) FROM entry_entities WHERE entry_id = ?),
				        (SELECT COUNT(*) FROM record_links WHERE from_entry_id = ?),
				        (SELECT COUNT(*) FROM media_assets WHERE entry_id = ?),
				        (SELECT COUNT(*) FROM entry_revisions WHERE entry_id = ?)`,
				m.ID, m.ID, m.ID, m.ID,
			).Scan(&dbEnts, &dbLinks, &dbMeds, &dbRevs)
			if dbEnts == len(m.EntityIDs) && dbLinks == len(m.Links) && dbMeds == len(m.Media) && dbRevs >= 1 {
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

func cleanTempFilesWithDB(ctx context.Context, root string, sqlDB *sql.DB, rep *ReconcileReport) (int, error) {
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
							rep.Warnings = append(rep.Warnings, fmt.Sprintf("restored uncommitted .trash folder for %s -> %s", entryID, restoreDir))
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
