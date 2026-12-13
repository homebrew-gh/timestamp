package archive

import (
	"context"
	"database/sql"
	"encoding/json"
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
	archivesRoot := filepath.Join(dataDir, "archives")
	if _, err := os.Stat(archivesRoot); errors.Is(err, os.ErrNotExist) {
		return rep, nil
	} else if err != nil {
		return nil, err
	}

	cleaned, err := cleanTempFiles(archivesRoot)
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
		archManifest, err := ReadArchiveManifest(archDir)
		if err != nil {
			continue
		}

		// Discover all entry directories and reconcile folder placement first.
		var entryDirs []string
		for _, top := range []string{"family", "private", "legacy"} {
			topPath := filepath.Join(archDir, top)
			_ = filepath.WalkDir(topPath, func(path string, d fs.DirEntry, wErr error) error {
				if wErr != nil || !d.IsDir() {
					return nil
				}
				if _, err := os.Stat(filepath.Join(path, "entry.json")); err == nil {
					entryDirs = append(entryDirs, path)
					return filepath.SkipDir
				}
				return nil
			})
		}
		sort.Strings(entryDirs)

		for _, ed := range entryDirs {
			if err := reconcileOneEntry(ctx, archDir, archManifest.ID, ed, sqlDB, locker, rep); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("reconcile %s: %v", ed, err))
			}
		}
	}
	return rep, nil
}

func reconcileOneEntry(ctx context.Context, archDir, archiveID, entryDir string, sqlDB *sql.DB, locker *EntryLocker, rep *ReconcileReport) error {
	rawM, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
	if err != nil {
		return err
	}
	var m EntryManifest
	if err := DecodeJSONUseNumber(rawM, &m); err != nil {
		return err
	}
	normalizeEntryManifest(&m)
	if err := ValidateEntryManifest(&m); err != nil {
		return err
	}
	if locker != nil {
		defer locker.Lock(m.ID)()
	}

	mSHA := SHA256Bytes(rawM)
	expectedBucket, err := VisibilityBucketDir(archDir, m.Visibility, m.OwnerUsername)
	if err != nil {
		return err
	}
	relBucket, relErr := filepath.Rel(expectedBucket, entryDir)
	if relErr != nil || strings.HasPrefix(relBucket, "..") {
		moved, mvErr := MoveEntryForVisibility(archDir, entryDir, m.Visibility, m.OwnerUsername)
		if mvErr != nil {
			return mvErr
		}
		entryDir = moved
		rep.FoldersMoved++
	}

	relManifest, err := filepath.Rel(archDir, filepath.Join(entryDir, "entry.json"))
	if err != nil {
		return err
	}
	relManifest = filepath.ToSlash(relManifest)

	var dbVis, dbRel, dbSHA string
	var dbRev int
	var exists bool
	err = sqlDB.QueryRowContext(ctx,
		`SELECT visibility, manifest_relpath, manifest_sha256, current_revision FROM entries WHERE id = ?`,
		m.ID,
	).Scan(&dbVis, &dbRel, &dbSHA, &dbRev)
	if err == nil {
		exists = true
		if dbVis == m.Visibility && dbRel == relManifest && dbSHA == mSHA && dbRev == m.Revision.Version {
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	var st EntryState
	if rawSt, err := os.ReadFile(filepath.Join(entryDir, "entry.state.json")); err == nil {
		_ = DecodeJSONUseNumber(rawSt, &st)
	}
	normalizeEntryState(&st, m.ID, m.Revision.Version, mSHA)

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

	seq, err := db.NextChangeSeq(ctx, tx)
	if err != nil {
		return err
	}
	encMode := "none"
	var encPayload *string
	if m.Encryption != nil {
		encMode = m.Encryption.Mode
		p := m.Encryption.PayloadRelpath
		encPayload = &p
	}
	extB, _ := json.Marshal(nonNilMap(m.Extensions))
	var tagsJ, sourcesJ *string
	if len(m.Tags) > 0 {
		b, _ := json.Marshal(m.Tags)
		s := string(b)
		tagsJ = &s
	}
	if len(m.Sources) > 0 {
		b, _ := json.Marshal(m.Sources)
		s := string(b)
		sourcesJ = &s
	}
	var titleV, bodyV, captionV, locLabel *string
	var locLat, locLon *float64
	if encMode == "none" {
		titleV, bodyV, captionV = m.Title, m.Body, m.Caption
		locLabel, locLat, locLon = m.Location.Label, m.Location.Lat, m.Location.Lon
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entries (
			id, archive_id, owner_user_id, entry_type, provenance, visibility,
			unlock_at_utc, encryption_mode, encrypted_payload_relpath,
			recorded_utc, recorded_timezone, date_sort, date_start, date_end,
			date_precision, date_timezone, date_display_label,
			title, body, caption, location_label, location_lat, location_lon,
			tags_json, sources_json, ots_status, ots_btc_block, ots_verified_utc,
			external_id, extensions_json, manifest_relpath, manifest_sha256,
			current_revision, deleted_utc, change_seq
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			visibility = excluded.visibility,
			unlock_at_utc = excluded.unlock_at_utc,
			date_sort = excluded.date_sort,
			date_start = excluded.date_start,
			date_end = excluded.date_end,
			date_precision = excluded.date_precision,
			title = excluded.title,
			body = excluded.body,
			caption = excluded.caption,
			location_label = excluded.location_label,
			tags_json = excluded.tags_json,
			sources_json = excluded.sources_json,
			extensions_json = excluded.extensions_json,
			manifest_relpath = excluded.manifest_relpath,
			manifest_sha256 = excluded.manifest_sha256,
			current_revision = excluded.current_revision,
			deleted_utc = excluded.deleted_utc,
			change_seq = excluded.change_seq`,
		m.ID, archiveID, ownerUID, m.Type, m.Provenance, m.Visibility,
		m.Unlock.AtUTC, encMode, encPayload,
		m.Times.RecordedUTC, m.Times.RecordedTimezone,
		m.Times.DateAbout.DateSort, m.Times.DateAbout.DateStart, m.Times.DateAbout.DateEnd,
		m.Times.DateAbout.Precision, m.Times.DateAbout.Timezone, m.Times.DateAbout.DisplayLabel,
		titleV, bodyV, captionV, locLabel, locLat, locLon,
		tagsJ, sourcesJ, st.OTS.Status, st.OTS.BTCBlock, st.OTS.VerifiedUTC,
		m.ExternalID, string(extB), relManifest, mSHA,
		m.Revision.Version, st.DeletedUTC, seq,
	); err != nil {
		return err
	}

	revID, _ := uuid.NewV7()
	_, _ = tx.ExecContext(ctx,
		`INSERT INTO entry_revisions (id, entry_id, version, manifest_relpath, manifest_sha256, ots_proof_relpath, created_utc, created_by_user_id, drafted_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(entry_id, version) DO UPDATE SET manifest_relpath = excluded.manifest_relpath, manifest_sha256 = excluded.manifest_sha256`,
		revID.String(), m.ID, m.Revision.Version, relManifest, mSHA, st.OTS.ProofRelpath, m.Revision.CreatedUTC, ownerUID, m.Revision.DraftedBy,
	)

	_, _ = tx.ExecContext(ctx, `DELETE FROM entries_fts WHERE entry_id = ?`, m.ID)
	if encMode == "none" && st.DeletedUTC == nil {
		_, _ = tx.ExecContext(ctx,
			`INSERT INTO entries_fts (entry_id, archive_id, title, body, caption, transcript_text, location_label, tags_text, world_text)
			 VALUES (?, ?, ?, ?, ?, '', ?, ?, '')`,
			m.ID, archiveID, deref(m.Title), deref(m.Body), deref(m.Caption),
			deref(m.Location.Label), strings.Join(m.Tags, " "),
		)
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
