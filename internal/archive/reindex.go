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

// ReindexReport summarizes everything restored or reconciled during a full disk reindex.
type ReindexReport struct {
	Archives              int
	Entries               int
	Revisions             int
	Entities              int
	SharedEvents          int
	MediaAssets           int
	WorldDays             int
	WorldItems            int
	WorldPins             int
	UnclaimedUsersCreated int
	TempFilesCleaned      int
	OrphanSharedFromNulled int
	ReconciledMoves       int
	Warnings              []string
}

type loadedArchive struct {
	dir           string
	manifest      ArchiveManifest
	archiveEnts   EntitiesFile
	privateEnts   map[string]EntitiesFile // username -> EntitiesFile
	legacy        LegacyFile
	worldDays     []loadedWorldDay
	entries       []loadedEntry
}

type loadedWorldDay struct {
	relpath string
	file    WorldDayFile
}

type loadedEntry struct {
	relManifestPath string
	manifest        EntryManifest
	manifestSHA     string
	state           EntryState
	revisions       []loadedRevision
	worldText       string
}

type loadedRevision struct {
	relpath    string
	otsRelpath *string
	manifest   EntryManifest
	sha256Hex  string
}

// Reindex rebuilds all [disk] tables and derived FTS5/change_seq index state
// inside sqlDB from plain archive folders on disk under dataDir/archives.
func Reindex(ctx context.Context, dataDir string, sqlDB *sql.DB) (*ReindexReport, error) {
	report := &ReindexReport{}
	archivesRoot := filepath.Join(dataDir, "archives")
	if _, err := os.Stat(archivesRoot); errors.Is(err, os.ErrNotExist) {
		return report, nil
	} else if err != nil {
		return nil, fmt.Errorf("stat archives root: %w", err)
	}

	cleaned, err := cleanTempFiles(archivesRoot)
	if err != nil {
		return nil, fmt.Errorf("clean temp files: %w", err)
	}
	report.TempFilesCleaned = cleaned

	dirEntries, err := os.ReadDir(archivesRoot)
	if err != nil {
		return nil, fmt.Errorf("read archives root: %w", err)
	}
	sort.Slice(dirEntries, func(i, j int) bool { return dirEntries[i].Name() < dirEntries[j].Name() })

	var archives []loadedArchive
	for _, de := range dirEntries {
		if !de.IsDir() {
			continue
		}
		archDir := filepath.Join(archivesRoot, de.Name())
		if _, err := os.Stat(filepath.Join(archDir, "archive.json")); errors.Is(err, os.ErrNotExist) {
			continue
		}
		loaded, err := loadArchiveFromDisk(archDir, report)
		if err != nil {
			return nil, fmt.Errorf("load archive %s: %w", de.Name(), err)
		}
		archives = append(archives, loaded)
	}

	if err := applyReindexTransaction(ctx, sqlDB, archives, report); err != nil {
		return nil, err
	}
	return report, nil
}

func cleanTempFiles(root string) (int, error) {
	count := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".trash-") {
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

func isExactTempFile(name string) bool {
	idx := strings.LastIndex(name, ".tmp-")
	if idx < 0 {
		return false
	}
	suffix := name[idx+5:]
	if len(suffix) != 12 {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func loadArchiveFromDisk(archDir string, report *ReindexReport) (loadedArchive, error) {
	rawArch, err := os.ReadFile(filepath.Join(archDir, "archive.json"))
	if err != nil {
		return loadedArchive{}, fmt.Errorf("read archive.json: %w", err)
	}
	var archManifest ArchiveManifest
	if err := json.Unmarshal(rawArch, &archManifest); err != nil {
		return loadedArchive{}, fmt.Errorf("parse archive.json: %w", err)
	}

	loaded := loadedArchive{
		dir:         archDir,
		manifest:    archManifest,
		privateEnts: map[string]EntitiesFile{},
	}

	if rawEnts, err := os.ReadFile(filepath.Join(archDir, "entities.json")); err == nil {
		if err := DecodeJSONUseNumber(rawEnts, &loaded.archiveEnts); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped corrupt entities.json in %s: %v", archDir, err))
		}
	}

	privRoot := filepath.Join(archDir, "private")
	if privUsers, err := os.ReadDir(privRoot); err == nil {
		for _, pu := range privUsers {
			if !pu.IsDir() {
				continue
			}
			entPath := filepath.Join(privRoot, pu.Name(), "entities.json")
			if rawPriv, err := os.ReadFile(entPath); err == nil {
				var ef EntitiesFile
				if err := DecodeJSONUseNumber(rawPriv, &ef); err != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped corrupt %s: %v", entPath, err))
					continue
				}
				loaded.privateEnts[pu.Name()] = ef
			}
		}
	}

	if rawLeg, err := os.ReadFile(filepath.Join(archDir, "legacy.json")); err == nil {
		if err := DecodeJSONUseNumber(rawLeg, &loaded.legacy); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped corrupt legacy.json in %s: %v", archDir, err))
		}
	}

	worldRoot := filepath.Join(archDir, "world")
	worldTextByDate := map[string]string{}
	_ = filepath.WalkDir(worldRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(d.Name()) != ".json" {
			return nil
		}
		rawW, err := os.ReadFile(path)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("unreadable world snapshot %s: %v", path, err))
			return nil
		}
		var wd WorldDayFile
		if err := DecodeJSONUseNumber(rawW, &wd); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped corrupt world snapshot %s: %v", path, err))
			return nil
		}
		rel, _ := filepath.Rel(archDir, path)
		loaded.worldDays = append(loaded.worldDays, loadedWorldDay{
			relpath: filepath.ToSlash(rel),
			file:    wd,
		})
		var sb strings.Builder
		for _, item := range wd.Items {
			sb.WriteString(item.Headline)
			sb.WriteByte(' ')
			if item.Summary != nil {
				sb.WriteString(*item.Summary)
				sb.WriteByte(' ')
			}
		}
		worldTextByDate[wd.UTCDate] = strings.TrimSpace(sb.String())
		return nil
	})

	// Discover entry directories across family/, private/*/, and legacy/*/.
	var candidateDirs []string
	for _, top := range []string{"family", "private", "legacy"} {
		topPath := filepath.Join(archDir, top)
		_ = filepath.WalkDir(topPath, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			// An entry folder has entry.json, revisions/, or media/.
			if _, e1 := os.Stat(filepath.Join(path, "entry.json")); e1 == nil {
				candidateDirs = append(candidateDirs, path)
				return filepath.SkipDir
			}
			if _, e2 := os.Stat(filepath.Join(path, "revisions")); e2 == nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("entry folder missing entry.json: %s", path))
				return filepath.SkipDir
			}
			return nil
		})
	}
	sort.Strings(candidateDirs)

	for _, entryDir := range candidateDirs {
		le, reconciled, err := loadSingleEntry(archDir, entryDir, worldTextByDate)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped corrupt/invalid entry %s: %v", entryDir, err))
			continue
		}
		if reconciled {
			report.ReconciledMoves++
			report.Warnings = append(report.Warnings, fmt.Sprintf("reconciled entry visibility folder for %s", le.manifest.ID))
		}
		loaded.entries = append(loaded.entries, le)
	}

	return loaded, nil
}

func loadSingleEntry(archDir, entryDir string, worldTextByDate map[string]string) (loadedEntry, bool, error) {
	manifestPath := filepath.Join(entryDir, "entry.json")
	rawM, err := os.ReadFile(manifestPath)
	if err != nil {
		return loadedEntry{}, false, err
	}
	var m EntryManifest
	if err := json.Unmarshal(rawM, &m); err != nil {
		return loadedEntry{}, false, err
	}
	normalizeEntryManifest(&m)
	if err := ValidateEntryManifest(&m); err != nil {
		return loadedEntry{}, false, err
	}
	mSHA := SHA256Bytes(rawM)

	// Rule 4: manifest visibility wins over folder path.
	expectedBucket, err := VisibilityBucketDir(archDir, m.Visibility, m.OwnerUsername)
	if err != nil {
		return loadedEntry{}, false, err
	}
	reconciled := false
	relToBucket, err := filepath.Rel(expectedBucket, entryDir)
	if err != nil || strings.HasPrefix(relToBucket, "..") {
		movedDir, mvErr := MoveEntryForVisibility(archDir, entryDir, m.Visibility, m.OwnerUsername)
		if mvErr != nil {
			return loadedEntry{}, false, mvErr
		}
		entryDir = movedDir
		manifestPath = filepath.Join(entryDir, "entry.json")
		reconciled = true
	}

	var st EntryState
	if rawSt, err := os.ReadFile(filepath.Join(entryDir, "entry.state.json")); err == nil {
		_ = json.Unmarshal(rawSt, &st)
	}
	normalizeEntryState(&st, m.ID, m.Revision.Version, mSHA)

	revs := []loadedRevision{}
	revDir := filepath.Join(entryDir, "revisions")
	if revFiles, err := os.ReadDir(revDir); err == nil {
		for _, rf := range revFiles {
			if rf.IsDir() || filepath.Ext(rf.Name()) != ".json" {
				continue
			}
			rPath := filepath.Join(revDir, rf.Name())
			rawR, err := os.ReadFile(rPath)
			if err != nil {
				return loadedEntry{}, reconciled, err
			}
			var rm EntryManifest
			if err := json.Unmarshal(rawR, &rm); err != nil {
				return loadedEntry{}, reconciled, fmt.Errorf("parse revision %s: %w", rPath, err)
			}
			relR, _ := filepath.Rel(archDir, rPath)
			var otsRel *string
			if _, err := os.Stat(rPath + ".ots"); err == nil {
				relO, _ := filepath.Rel(archDir, rPath+".ots")
				s := filepath.ToSlash(relO)
				otsRel = &s
			}
			revs = append(revs, loadedRevision{
				relpath:    filepath.ToSlash(relR),
				otsRelpath: otsRel,
				manifest:   rm,
				sha256Hex:  SHA256Bytes(rawR),
			})
		}
	}
	sort.Slice(revs, func(i, j int) bool { return revs[i].manifest.Revision.Version < revs[j].manifest.Revision.Version })

	// Current manifest is also recorded as the latest entry_revisions row.
	relCur, _ := filepath.Rel(archDir, manifestPath)
	var curOtsRel *string
	if _, err := os.Stat(manifestPath + ".ots"); err == nil {
		relO, _ := filepath.Rel(archDir, manifestPath+".ots")
		s := filepath.ToSlash(relO)
		curOtsRel = &s
	}
	hasCur := false
	for _, r := range revs {
		if r.manifest.Revision.Version == m.Revision.Version {
			hasCur = true
			break
		}
	}
	if !hasCur {
		revs = append(revs, loadedRevision{
			relpath:    filepath.ToSlash(relCur),
			otsRelpath: curOtsRel,
			manifest:   m,
			sha256Hex:  mSHA,
		})
	}

	return loadedEntry{
		relManifestPath: filepath.ToSlash(relCur),
		manifest:        m,
		manifestSHA:     mSHA,
		state:           st,
		revisions:       revs,
		worldText:       worldTextByDate[m.Times.DateAbout.DateSort],
	}, reconciled, nil
}

func applyReindexTransaction(ctx context.Context, sqlDB *sql.DB, archives []loadedArchive, report *ReindexReport) error {
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reindex tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON;`); err != nil {
		return fmt.Errorf("defer foreign keys: %w", err)
	}

	// Clear only [disk] child tables and derived search/sync index; NEVER delete
	// archives rows that still exist on disk so [db] tables (drafts, preferences,
	// invitations, credentials) survive intact (Must-Fix #9).
	clearTables := []string{
		"entries_fts",
		"entry_removals",
		"entry_world_pins",
		"world_items",
		"world_days",
		"world_adapters",
		"media_assets",
		"record_links",
		"entry_entities",
		"entry_revisions",
		"entries",
		"shared_events",
		"entity_same_as",
		"entity_links",
		"entities",
		"legacy_release_approvals",
		"legacy_release_requests",
		"legacy_stewards",
		"legacy_config",
		"archive_members",
	}
	for _, tbl := range clearTables {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+tbl); err != nil {
			return fmt.Errorf("clear table %s: %w", tbl, err)
		}
	}

	userIDs, createdCount, err := ensureUsersForReindex(ctx, tx, archives)
	if err != nil {
		return err
	}
	report.UnclaimedUsersCreated = createdCount

	allEntryIDs := map[string]bool{}
	validEntityIDs := map[string]bool{}
	validEventIDs := map[string]bool{}
	presentArchives := map[string]bool{}
	for _, a := range archives {
		presentArchives[a.manifest.ID] = true
		for _, e := range a.entries {
			allEntryIDs[e.manifest.ID] = true
		}
		for _, ef := range append([]EntitiesFile{a.archiveEnts}, mapValues(a.privateEnts)...) {
			for _, ent := range ef.Entities {
				if ValidateUUID(ent.ID) == nil {
					validEntityIDs[ent.ID] = true
				}
			}
			for _, ev := range ef.SharedEvents {
				if ValidateUUID(ev.ID) == nil {
					validEventIDs[ev.ID] = true
				}
			}
		}
	}

	// Remove only archives whose folders no longer exist on disk.
	archRows, err := tx.QueryContext(ctx, `SELECT id FROM archives`)
	if err != nil {
		return err
	}
	var staleArchIDs []string
	for archRows.Next() {
		var id string
		if archRows.Scan(&id) == nil && !presentArchives[id] {
			staleArchIDs = append(staleArchIDs, id)
		}
	}
	_ = archRows.Close()
	for _, staleID := range staleArchIDs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM archives WHERE id = ?`, staleID); err != nil {
			return err
		}
	}

	var changeSeq int64
	for _, a := range archives {
		report.Archives++
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
				slug = excluded.slug,
				title = excluded.title,
				kind = excluded.kind,
				disk_dir = excluded.disk_dir,
				world_context_enabled = excluded.world_context_enabled`,
			a.manifest.ID, a.manifest.Slug, a.manifest.Title, a.manifest.Kind,
			filepath.ToSlash(filepath.Join("archives", a.manifest.Slug)),
			boolToInt(a.manifest.WorldContextEnabled), a.manifest.CreatedUTC,
		); err != nil {
			return fmt.Errorf("upsert archive %s: %w", a.manifest.Slug, err)
		}

		for _, mem := range a.manifest.Members {
			uid := userIDs[mem.Username]
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, ?)`,
				a.manifest.ID, uid, mem.Role,
			); err != nil {
				return fmt.Errorf("insert archive member %s/%s: %w", a.manifest.Slug, mem.Username, err)
			}
		}

		for _, wa := range a.manifest.WorldAdapters {
			cfgBytes, err := json.Marshal(nonNilMap(wa.ConfigJSON))
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO world_adapters (archive_id, adapter, enabled, config_json) VALUES (?, ?, ?, ?)`,
				a.manifest.ID, wa.Adapter, boolToInt(wa.Enabled), string(cfgBytes),
			); err != nil {
				return fmt.Errorf("insert world_adapter %s: %w", wa.Adapter, err)
			}
		}

		// Collect archive-wide and private entities/shared_events.
		entFiles := []struct {
			file          EntitiesFile
			forcePrivate  bool
			ownerOverride string
		}{{file: a.archiveEnts}}
		privNames := make([]string, 0, len(a.privateEnts))
		for u := range a.privateEnts {
			privNames = append(privNames, u)
		}
		sort.Strings(privNames)
		for _, u := range privNames {
			entFiles = append(entFiles, struct {
				file          EntitiesFile
				forcePrivate  bool
				ownerOverride string
			}{file: a.privateEnts[u], forcePrivate: true, ownerOverride: u})
		}

		for _, ef := range entFiles {
			for _, ent := range ef.file.Entities {
				report.Entities++
				vis := ent.Visibility
				if vis == "" {
					vis = "archive"
				}
				ownerName := ent.OwnerUsername
				if ef.forcePrivate {
					vis = "private"
					ownerName = &ef.ownerOverride
				}
				if err := insertEntityRow(ctx, tx, a.manifest.ID, ent, vis, ownerName, userIDs); err != nil {
					return err
				}
				for _, ln := range ent.Links {
					if ValidateSuiteRef(ln.Ref) != nil {
						report.Warnings = append(report.Warnings, fmt.Sprintf("skipped invalid entity link ref %q on %s", ln.Ref, ent.ID))
						continue
					}
					if err := insertRecordLink(ctx, tx, a.manifest.ID, nil, &ent.ID, nil, ln, ent.CreatedByUsername, ent.CreatedUTC, userIDs); err != nil {
						return err
					}
				}
			}
			for _, el := range ef.file.EntityLinks {
				if !validEntityIDs[el.FromEntityID] || !validEntityIDs[el.ToEntityID] {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped dangling entity_link %s", el.ID))
					continue
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO entity_links (id, archive_id, from_entity_id, to_entity_id, relation, start_date, end_date, notes)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
					el.ID, a.manifest.ID, el.FromEntityID, el.ToEntityID, el.Relation, el.StartDate, el.EndDate, el.Notes,
				); err != nil {
					return fmt.Errorf("insert entity_link %s: %w", el.ID, err)
				}
			}
			for _, sa := range ef.file.SameAs {
				if !validEntityIDs[sa.EntityID] || !validEntityIDs[sa.SameAsEntityID] {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped dangling entity_same_as (%s, %s)", sa.EntityID, sa.SameAsEntityID))
					continue
				}
				e1, e2 := sa.EntityID, sa.SameAsEntityID
				if e1 > e2 {
					e1, e2 = e2, e1
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT OR IGNORE INTO entity_same_as (entity_id, same_as_entity_id) VALUES (?, ?)`,
					e1, e2,
				); err != nil {
					return fmt.Errorf("insert entity_same_as: %w", err)
				}
			}
			for _, ev := range ef.file.SharedEvents {
				report.SharedEvents++
				vis := ev.Visibility
				if vis == "" {
					vis = "archive"
				}
				ownerName := ev.OwnerUsername
				if ef.forcePrivate {
					vis = "private"
					ownerName = &ef.ownerOverride
				}
				if err := insertSharedEventRow(ctx, tx, a.manifest.ID, ev, vis, ownerName, userIDs); err != nil {
					return err
				}
				for _, ln := range ev.Links {
					if err := insertRecordLink(ctx, tx, a.manifest.ID, nil, nil, &ev.ID, ln, ev.CreatedByUsername, a.manifest.CreatedUTC, userIDs); err != nil {
						return err
					}
				}
			}
		}

		// World days & items.
		worldItemIDs := map[string]bool{}
		for _, wd := range a.worldDays {
			report.WorldDays++
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?, ?, ?, ?)`,
				a.manifest.ID, wd.file.UTCDate, wd.relpath, wd.file.UpdatedUTC,
			); err != nil {
				return fmt.Errorf("insert world_day %s: %w", wd.file.UTCDate, err)
			}
			for _, item := range wd.file.Items {
				worldItemIDs[item.ID] = true
				report.WorldItems++
				var provJSON *string
				if item.Provenance != nil {
					b, err := json.Marshal(item.Provenance)
					if err != nil {
						return err
					}
					s := string(b)
					provJSON = &s
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO world_items (id, archive_id, utc_date, item_time, adapter, edition, topic, headline, summary, ai_generated, source_name, source_url, archive_url, provenance_json)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					item.ID, a.manifest.ID, wd.file.UTCDate, item.ItemTime, item.Adapter, item.Edition,
					item.Topic, item.Headline, item.Summary, boolToInt(item.AIGenerated),
					item.SourceName, item.SourceURL, item.ArchiveURL, provJSON,
				); err != nil {
					return fmt.Errorf("insert world_item %s: %w", item.ID, err)
				}
			}
		}

		// Legacy settings & requests.
		for _, lc := range a.legacy.Configs {
			uid := userIDs[lc.Username]
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO legacy_config (archive_id, user_id, veto_window_days, required_approvals, release_to_visibility, updated_utc)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				a.manifest.ID, uid, lc.VetoWindowDays, lc.RequiredApprovals, lc.ReleaseToVisibility, lc.UpdatedUTC,
			); err != nil {
				return fmt.Errorf("insert legacy_config for %s: %w", lc.Username, err)
			}
			for _, stew := range lc.StewardUsernames {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO legacy_stewards (archive_id, user_id, steward_user_id) VALUES (?, ?, ?)`,
					a.manifest.ID, uid, userIDs[stew],
				); err != nil {
					return fmt.Errorf("insert legacy_steward %s: %w", stew, err)
				}
			}
		}
		for _, lr := range a.legacy.Requests {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO legacy_release_requests (id, archive_id, target_user_id, requested_by_user_id, status, round, veto_window_ends_utc, paused_utc, pause_reason, remaining_veto_sec, vetoed_utc, released_utc, created_utc)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				lr.ID, a.manifest.ID, userIDs[lr.TargetUsername], userIDs[lr.RequestedByUsername],
				lr.Status, lr.Round, lr.VetoWindowEndsUTC, lr.PausedUTC, lr.PauseReason,
				lr.RemainingVetoSec, lr.VetoedUTC, lr.ReleasedUTC, lr.CreatedUTC,
			); err != nil {
				return fmt.Errorf("insert legacy_release_request %s: %w", lr.ID, err)
			}
			for _, app := range lr.Approvals {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO legacy_release_approvals (request_id, round, steward_user_id, approved_utc) VALUES (?, ?, ?, ?)`,
					lr.ID, app.Round, userIDs[app.StewardUsername], app.ApprovedUTC,
				); err != nil {
					return fmt.Errorf("insert legacy_release_approval %s: %w", lr.ID, err)
				}
			}
		}

		// Entries, revisions, media, entity mentions, links, pins, FTS5.
		for _, le := range a.entries {
			report.Entries++
			changeSeq++
			m := le.manifest

			var sharedFromID, sharedFromSHA *string
			if m.SharedFrom != nil {
				if allEntryIDs[m.SharedFrom.EntryID] {
					s := m.SharedFrom.EntryID
					sharedFromID = &s
				} else {
					report.OrphanSharedFromNulled++
					report.Warnings = append(report.Warnings, fmt.Sprintf("nulled orphan shared_from_entry_id %s on %s", m.SharedFrom.EntryID, m.ID))
				}
				sh := m.SharedFrom.SHA256
				sharedFromSHA = &sh
			}

			encMode := "none"
			var encPayload *string
			if m.Encryption != nil {
				encMode = m.Encryption.Mode
				p := m.Encryption.PayloadRelpath
				encPayload = &p
			}

			var tagsJSON, sourcesJSON *string
			if len(m.Tags) > 0 {
				b, err := json.Marshal(m.Tags)
				if err != nil {
					return err
				}
				s := string(b)
				tagsJSON = &s
			}
			if len(m.Sources) > 0 {
				b, err := json.Marshal(m.Sources)
				if err != nil {
					return err
				}
				s := string(b)
				sourcesJSON = &s
			}
			extBytes, err := json.Marshal(nonNilMap(m.Extensions))
			if err != nil {
				return err
			}

			var titleVal, bodyVal, captionVal, locLabel *string
			var locLat, locLon *float64
			if encMode == "none" {
				titleVal = m.Title
				bodyVal = m.Body
				captionVal = m.Caption
				locLabel = m.Location.Label
				locLat = m.Location.Lat
				locLon = m.Location.Lon
			}

			authorEntID := m.AuthorEntityID
			if authorEntID != nil && !validEntityIDs[*authorEntID] {
				report.Warnings = append(report.Warnings, fmt.Sprintf("nulled dangling author_entity_id %s on %s", *authorEntID, m.ID))
				authorEntID = nil
			}
			sharedEvID := m.SharedEventID
			if sharedEvID != nil && !validEventIDs[*sharedEvID] {
				report.Warnings = append(report.Warnings, fmt.Sprintf("nulled dangling shared_event_id %s on %s", *sharedEvID, m.ID))
				sharedEvID = nil
			}

			ownerUID := userIDs[m.OwnerUsername]
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO entries (
					id, archive_id, owner_user_id, author_entity_id, shared_event_id,
					entry_type, provenance, visibility, shared_from_entry_id, shared_from_sha256,
					unlock_at_utc, encryption_mode, encrypted_payload_relpath,
					recorded_utc, recorded_timezone, date_sort, date_start, date_end,
					date_precision, date_timezone, date_display_label,
					title, body, caption, location_label, location_lat, location_lon,
					tags_json, sources_json, ots_status, ots_btc_block, ots_verified_utc,
					external_id, extensions_json, manifest_relpath, manifest_sha256,
					current_revision, deleted_utc, change_seq
				) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				m.ID, a.manifest.ID, ownerUID, authorEntID, sharedEvID,
				m.Type, m.Provenance, m.Visibility, sharedFromID, sharedFromSHA,
				m.Unlock.AtUTC, encMode, encPayload,
				m.Times.RecordedUTC, m.Times.RecordedTimezone,
				m.Times.DateAbout.DateSort, m.Times.DateAbout.DateStart, m.Times.DateAbout.DateEnd,
				m.Times.DateAbout.Precision, m.Times.DateAbout.Timezone, m.Times.DateAbout.DisplayLabel,
				titleVal, bodyVal, captionVal, locLabel, locLat, locLon,
				tagsJSON, sourcesJSON, le.state.OTS.Status, le.state.OTS.BTCBlock, le.state.OTS.VerifiedUTC,
				m.ExternalID, string(extBytes), le.relManifestPath, le.manifestSHA,
				m.Revision.Version, le.state.DeletedUTC, changeSeq,
			); err != nil {
				return fmt.Errorf("insert entry %s: %w", m.ID, err)
			}

			for _, rev := range le.revisions {
				report.Revisions++
				revUUID, err := uuid.NewV7()
				if err != nil {
					return err
				}
				var revBy *string
				if id, ok := userIDs[rev.manifest.Revision.CreatedByUsername]; ok {
					revBy = &id
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO entry_revisions (id, entry_id, version, manifest_relpath, manifest_sha256, ots_proof_relpath, created_utc, created_by_user_id, drafted_by)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					revUUID.String(), m.ID, rev.manifest.Revision.Version, rev.relpath, rev.sha256Hex,
					rev.otsRelpath, rev.manifest.Revision.CreatedUTC, revBy, rev.manifest.Revision.DraftedBy,
				); err != nil {
					return fmt.Errorf("insert entry_revision %s v%d: %w", m.ID, rev.manifest.Revision.Version, err)
				}
			}

			for _, eid := range m.EntityIDs {
				if !validEntityIDs[eid] {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped dangling entry_entity %s on %s", eid, m.ID))
					continue
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT OR IGNORE INTO entry_entities (entry_id, entity_id, role) VALUES (?, ?, 'mentioned')`,
					m.ID, eid,
				); err != nil {
					return fmt.Errorf("insert entry_entity %s -> %s: %w", m.ID, eid, err)
				}
			}

			for _, ln := range m.Links {
				if ValidateSuiteRef(ln.Ref) != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped invalid link ref %q on %s", ln.Ref, m.ID))
					continue
				}
				createdBy := m.Revision.CreatedByUsername
				if err := insertRecordLink(ctx, tx, a.manifest.ID, &m.ID, nil, nil, ln, &createdBy, m.Revision.CreatedUTC, userIDs); err != nil {
					return err
				}
			}

			var transcriptsSB strings.Builder
			for _, med := range m.Media {
				report.MediaAssets++
				mst := le.state.Media[med.ID]
				trStatus := mst.Transcript.Status
				if trStatus == "" {
					trStatus = "none"
				}
				var trText *string
				if corr, ok := m.TranscriptCorrections[med.ID]; ok {
					trText = &corr
				} else if mst.Transcript.Text != nil {
					trText = mst.Transcript.Text
				}
				if encMode == "none" && trText != nil {
					transcriptsSB.WriteString(*trText)
					transcriptsSB.WriteByte(' ')
				} else if encMode != "none" {
					trText = nil
				}

				if _, err := tx.ExecContext(ctx,
					`INSERT INTO media_assets (
						id, entry_id, role, origin, external_ref, original_relpath,
						proxy_relpath, thumb_400_relpath, thumb_1080_relpath, words_relpath, vtt_relpath,
						transcript_status, transcript_model, transcript_text, mime, bytes, sha256,
						duration_sec, width, height, capture_note
					) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
					med.ID, m.ID, med.Role, med.Origin, med.ExternalRef, med.OriginalRelpath,
					mst.ProxyRelpath, mst.Thumb400Relpath, mst.Thumb1080Relpath, mst.Transcript.WordsRelpath, mst.Transcript.VTTRelpath,
					trStatus, mst.Transcript.Model, trText, med.Mime, med.Bytes, med.SHA256,
					med.DurationSec, med.Width, med.Height, med.CaptureNote,
				); err != nil {
					return fmt.Errorf("insert media_asset %s: %w", med.ID, err)
				}
			}

			for _, pin := range le.state.WorldPins {
				if !worldItemIDs[pin.WorldItemID] {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped orphan world pin %s on %s", pin.WorldItemID, m.ID))
					continue
				}
				report.WorldPins++
				var pinBy *string
				if id, ok := userIDs[pin.PinnedByUsername]; ok {
					pinBy = &id
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT OR IGNORE INTO entry_world_pins (entry_id, world_item_id, pinned_by_user_id, created_utc)
					 VALUES (?, ?, ?, ?)`,
					m.ID, pin.WorldItemID, pinBy, pin.PinnedUTC,
				); err != nil {
					return fmt.Errorf("insert entry_world_pin %s: %w", pin.WorldItemID, err)
				}
			}

			if encMode == "none" && le.state.DeletedUTC == nil {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO entries_fts (entry_id, archive_id, title, body, caption, transcript_text, location_label, tags_text, world_text)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					m.ID, a.manifest.ID, deref(m.Title), deref(m.Body), deref(m.Caption),
					strings.TrimSpace(transcriptsSB.String()), deref(m.Location.Label),
					strings.Join(m.Tags, " "), le.worldText,
				); err != nil {
					return fmt.Errorf("insert entries_fts %s: %w", m.ID, err)
				}
			}
		}
	}

	newEpoch, err := db.RandomEpochHex()
	if err != nil {
		return err
	}
	for _, kv := range []struct{ k, v string }{
		{"change_seq", fmt.Sprintf("%d", changeSeq)},
		{"sync_epoch", newEpoch},
		{"removals_pruned_seq", "0"},
	} {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO server_meta (key, value) VALUES (?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			kv.k, kv.v,
		); err != nil {
			return fmt.Errorf("update server_meta %s: %w", kv.k, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reindex transaction: %w", err)
	}
	return nil
}

func ensureUsersForReindex(ctx context.Context, tx *sql.Tx, archives []loadedArchive) (map[string]string, int, error) {
	needed := map[string]bool{}
	add := func(u string) {
		if strings.TrimSpace(u) != "" {
			needed[u] = true
		}
	}
	addPtr := func(p *string) {
		if p != nil {
			add(*p)
		}
	}

	for _, a := range archives {
		for _, m := range a.manifest.Members {
			add(m.Username)
		}
		for _, ef := range append([]EntitiesFile{a.archiveEnts}, mapValues(a.privateEnts)...) {
			for _, ent := range ef.Entities {
				addPtr(ent.OwnerUsername)
				addPtr(ent.LinkedUsername)
				addPtr(ent.CreatedByUsername)
			}
			for _, ev := range ef.SharedEvents {
				addPtr(ev.OwnerUsername)
				addPtr(ev.CreatedByUsername)
			}
		}
		for u := range a.privateEnts {
			add(u)
		}
		for _, lc := range a.legacy.Configs {
			add(lc.Username)
			for _, st := range lc.StewardUsernames {
				add(st)
			}
		}
		for _, lr := range a.legacy.Requests {
			add(lr.TargetUsername)
			add(lr.RequestedByUsername)
			for _, app := range lr.Approvals {
				add(app.StewardUsername)
			}
		}
		for _, le := range a.entries {
			add(le.manifest.OwnerUsername)
			add(le.manifest.Revision.CreatedByUsername)
			for _, r := range le.revisions {
				add(r.manifest.Revision.CreatedByUsername)
			}
			for _, p := range le.state.WorldPins {
				add(p.PinnedByUsername)
			}
		}
	}

	userIDs := map[string]string{}
	rows, err := tx.QueryContext(ctx, `SELECT id, username FROM users`)
	if err != nil {
		return nil, 0, fmt.Errorf("load existing users: %w", err)
	}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		userIDs[name] = id
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	usernames := make([]string, 0, len(needed))
	for u := range needed {
		if _, exists := userIDs[u]; !exists {
			usernames = append(usernames, u)
		}
	}
	sort.Strings(usernames)

	now := time.Now().UTC().Format(time.RFC3339)
	created := 0
	for _, uname := range usernames {
		uid, err := uuid.NewV7()
		if err != nil {
			return nil, created, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO users (id, username, display_name, status, role, created_utc)
			 VALUES (?, ?, ?, 'unclaimed', 'member', ?)`,
			uid.String(), uname, uname, now,
		); err != nil {
			return nil, created, fmt.Errorf("insert unclaimed user %s: %w", uname, err)
		}
		userIDs[uname] = uid.String()
		created++
	}
	return userIDs, created, nil
}

func insertEntityRow(ctx context.Context, tx *sql.Tx, archiveID string, ent EntityManifest, vis string, ownerName *string, userIDs map[string]string) error {
	var ownerUID, linkedUID, createdByUID *string
	if ownerName != nil {
		if id, ok := userIDs[*ownerName]; ok {
			ownerUID = &id
		}
	}
	if ent.LinkedUsername != nil {
		if id, ok := userIDs[*ent.LinkedUsername]; ok {
			linkedUID = &id
		}
	}
	if ent.CreatedByUsername != nil {
		if id, ok := userIDs[*ent.CreatedByUsername]; ok {
			createdByUID = &id
		}
	}
	extBytes, err := json.Marshal(nonNilMap(ent.Extensions))
	if err != nil {
		return err
	}
	var bSort, bStart, bEnd, bPrec, bLabel *string
	if ent.Birth != nil {
		bSort, bStart, bEnd, bPrec, bLabel = ent.Birth.Sort, ent.Birth.Start, ent.Birth.End, ent.Birth.Precision, ent.Birth.Label
	}
	var dSort, dStart, dEnd, dPrec, dLabel *string
	if ent.Death != nil {
		dSort, dStart, dEnd, dPrec, dLabel = ent.Death.Sort, ent.Death.Start, ent.Death.End, ent.Death.Precision, ent.Death.Label
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entities (
			id, archive_id, kind, visibility, owner_user_id, name, short_name,
			birth_date_sort, birth_date_start, birth_date_end, birth_date_precision, birth_date_label,
			death_date_sort, death_date_start, death_date_end, death_date_precision, death_date_label,
			linked_user_id, nostr_pubkey, notes, external_id, extensions_json,
			created_by_user_id, drafted_by, created_utc
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		ent.ID, archiveID, ent.Kind, vis, ownerUID, ent.Name, ent.ShortName,
		bSort, bStart, bEnd, bPrec, bLabel,
		dSort, dStart, dEnd, dPrec, dLabel,
		linkedUID, ent.NostrPubkey, ent.Notes, ent.ExternalID, string(extBytes),
		createdByUID, ent.DraftedBy, ent.CreatedUTC,
	); err != nil {
		return fmt.Errorf("insert entity %s: %w", ent.ID, err)
	}
	return nil
}

func insertSharedEventRow(ctx context.Context, tx *sql.Tx, archiveID string, ev SharedEventManifest, vis string, ownerName *string, userIDs map[string]string) error {
	var ownerUID, createdByUID *string
	if ownerName != nil {
		if id, ok := userIDs[*ownerName]; ok {
			ownerUID = &id
		}
	}
	if ev.CreatedByUsername != nil {
		if id, ok := userIDs[*ev.CreatedByUsername]; ok {
			createdByUID = &id
		}
	}
	prec := ev.DatePrecision
	if prec == "" {
		prec = "exact"
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO shared_events (id, archive_id, visibility, owner_user_id, title, date_sort, date_start, date_end, date_precision, summary, created_by_user_id, drafted_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, archiveID, vis, ownerUID, ev.Title, ev.DateSort, ev.DateStart, ev.DateEnd, prec, ev.Summary, createdByUID, ev.DraftedBy,
	); err != nil {
		return fmt.Errorf("insert shared_event %s: %w", ev.ID, err)
	}
	return nil
}

func insertRecordLink(ctx context.Context, tx *sql.Tx, archiveID string, entryID, entityID, eventID *string, ln RecordLink, createdBy *string, createdUTC string, userIDs map[string]string) error {
	linkUUID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	rel := ln.Relation
	if rel == "" {
		rel = "related"
	}
	var uid *string
	if createdBy != nil {
		if id, ok := userIDs[*createdBy]; ok {
			uid = &id
		}
	}
	if createdUTC == "" {
		createdUTC = time.Now().UTC().Format(time.RFC3339)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO record_links (id, archive_id, from_entry_id, from_entity_id, from_event_id, to_ref, relation, created_by_user_id, created_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		linkUUID.String(), archiveID, entryID, entityID, eventID, ln.Ref, rel, uid, createdUTC,
	); err != nil {
		return fmt.Errorf("insert record_link %s: %w", ln.Ref, err)
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func mapValues[K comparable, V any](m map[K]V) []V {
	out := make([]V, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
