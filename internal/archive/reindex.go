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
	Archives               int
	Entries                int
	Revisions              int
	Entities               int
	SharedEvents           int
	MediaAssets            int
	WorldDays              int
	WorldItems             int
	WorldPins              int
	UnclaimedUsersCreated  int
	TempFilesCleaned       int
	OrphanSharedFromNulled int
	ReconciledMoves        int
	Warnings               []string
}

type loadedArchive struct {
	dir                    string
	manifest               ArchiveManifest
	preserveArchiveMeta    bool
	archiveEnts            EntitiesFile
	preserveArchiveCatalog bool
	privateEnts            map[string]EntitiesFile // username -> EntitiesFile
	preservePrivateCatalog map[string]bool         // username -> skip delete & skip insert on parse/decode err
	legacy                 LegacyFile
	preserveLegacy         bool
	worldDays              []loadedWorldDay
	entries                []loadedEntry
}

type loadedWorldDay struct {
	relpath string
	file    WorldDayFile
}

type loadedEntry struct {
	dir                 string
	relManifestPath     string
	manifest            EntryManifest
	manifestSHA         string
	effectiveVisibility string
	readOnly            bool
	state               EntryState
	revisions           []loadedRevision
	worldText           string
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
	absDataDir, err := filepath.Abs(filepath.Clean(dataDir))
	if err != nil {
		return nil, err
	}
	archivesRoot := filepath.Join(absDataDir, "archives")
	if _, err := os.Stat(archivesRoot); errors.Is(err, os.ErrNotExist) {
		return report, nil
	} else if err != nil {
		return nil, fmt.Errorf("stat archives root: %w", err)
	}

	cleaned, err := cleanTempFilesWithDB(ctx, archivesRoot, sqlDB, &report.Warnings)
	if err != nil {
		return nil, fmt.Errorf("clean temp files: %w", err)
	}
	report.TempFilesCleaned = cleaned

	dirEntries, err := os.ReadDir(archivesRoot)
	if err != nil {
		return nil, fmt.Errorf("read archives root: %w", err)
	}
	sort.Slice(dirEntries, func(i, j int) bool { return dirEntries[i].Name() < dirEntries[j].Name() })

	existingArchBySlug := map[string]ArchiveManifest{}
	if rows, qErr := sqlDB.QueryContext(ctx, `SELECT id, slug, title, kind, world_context_enabled, created_utc FROM archives`); qErr == nil {
		for rows.Next() {
			var am ArchiveManifest
			var wInt int
			if rows.Scan(&am.ID, &am.Slug, &am.Title, &am.Kind, &wInt, &am.CreatedUTC) == nil {
				am.WorldContextEnabled = wInt == 1
				existingArchBySlug[am.Slug] = am
			}
		}
		_ = rows.Close()
	}
	for slug, am := range existingArchBySlug {
		if mRows, mErr := sqlDB.QueryContext(ctx,
			`SELECT u.username, m.role
			   FROM archive_members m
			   JOIN users u ON u.id = m.user_id
			  WHERE m.archive_id = ?
			  ORDER BY u.username ASC`,
			am.ID,
		); mErr == nil {
			for mRows.Next() {
				var mem ArchiveMember
				if mRows.Scan(&mem.Username, &mem.Role) == nil {
					am.Members = append(am.Members, mem)
				}
			}
			_ = mRows.Close()
			existingArchBySlug[slug] = am
		}
	}

	// Capture existing entry -> archive ownership so cross-archive duplicate IDs stay
	// pinned to their existing archive across restarts and reindex (R4-S9, SCHEMA.md §6).
	existingEntryArch := map[string]string{}
	if rRows, rErr := sqlDB.QueryContext(ctx, `SELECT id, archive_id FROM entries`); rErr == nil {
		for rRows.Next() {
			var id, aid string
			if rRows.Scan(&id, &aid) == nil {
				existingEntryArch[id] = aid
			}
		}
		_ = rRows.Close()
	}

	var archives []loadedArchive
	for _, de := range dirEntries {
		if !de.IsDir() {
			continue
		}
		archDir := filepath.Join(archivesRoot, de.Name())
		if catWarns, cErr := DeduplicatePromotedCatalogOnDisk(NewEntryLocker(), archDir); cErr != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("dedup catalog %s: %v", de.Name(), cErr))
		} else {
			report.Warnings = append(report.Warnings, catWarns...)
		}
		existingArch, hasExisting := existingArchBySlug[de.Name()]
		loaded, err := loadArchiveFromDisk(absDataDir, archDir, de.Name(), existingArch, hasExisting, report)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped archive %s: %v", de.Name(), err))
			continue
		}
		archives = append(archives, loaded)
	}

	if err := applyReindexTransaction(ctx, sqlDB, archives, existingEntryArch, report); err != nil {
		return nil, err
	}
	if err := RequeueMissingJobs(ctx, sqlDB, true, false); err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("requeue missing jobs after reindex: %v", err))
	}
	return report, nil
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

func cleanIfEmptyRevisionsLeftover(dir string) bool {
	hasFiles := false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			hasFiles = true
			return filepath.SkipAll
		}
		if !d.IsDir() {
			hasFiles = true
			return filepath.SkipAll
		}
		return nil
	})
	if hasFiles {
		return false
	}
	return os.RemoveAll(dir) == nil
}

type entryCandidate struct {
	dir    string
	parsed ParsedEntry
	raw    []byte
}

func visibilityRankForDedup(c entryCandidate) int {
	if c.parsed.AccessFailClosed {
		return 0
	}
	switch c.parsed.EffectiveVisibility {
	case "private":
		return 1
	case "after_death":
		return 2
	case "family":
		return 3
	case "public":
		return 4
	default:
		return 0
	}
}

func candidateLaterCreated(a, b string) bool {
	ta, erra := time.Parse(time.RFC3339, a)
	tb, errb := time.Parse(time.RFC3339, b)
	if erra == nil && errb == nil {
		if !ta.Equal(tb) {
			return ta.After(tb)
		}
		return false
	}
	return a > b
}

// EntryCandidate describes a parsed on-disk entry folder for duplicate resolution.
type EntryCandidate struct {
	Dir    string
	Parsed ParsedEntry
	Raw    []byte
}

// ChooseWinningEntryCandidate picks highest revision.version, then narrowest visibility
// (fail-closed < private < after_death < family < public), then latest revision.created_utc.
func ChooseWinningEntryCandidate(cands []EntryCandidate, warnings *[]string) EntryCandidate {
	internal := make([]entryCandidate, len(cands))
	for i, c := range cands {
		internal[i] = entryCandidate{dir: c.Dir, parsed: c.Parsed, raw: c.Raw}
	}
	best := chooseWinningEntryCandidate(internal, warnings)
	return EntryCandidate{Dir: best.dir, Parsed: best.parsed, Raw: best.raw}
}

// chooseWinningEntryCandidate picks highest revision.version, then narrowest visibility
// (fail-closed < private < after_death < family < public), then latest revision.created_utc (R4-S8).
func chooseWinningEntryCandidate(cands []entryCandidate, warnings *[]string) entryCandidate {
	if len(cands) == 1 {
		return cands[0]
	}
	best := cands[0]
	for _, c := range cands[1:] {
		cv, bv := c.parsed.Manifest.Revision.Version, best.parsed.Manifest.Revision.Version
		if cv > bv {
			best = c
			continue
		}
		if cv < bv {
			continue
		}
		cr, br := visibilityRankForDedup(c), visibilityRankForDedup(best)
		if cr < br {
			best = c
			continue
		}
		if cr > br {
			continue
		}
		if candidateLaterCreated(c.parsed.Manifest.Revision.CreatedUTC, best.parsed.Manifest.Revision.CreatedUTC) {
			best = c
		}
	}
	if warnings != nil {
		for _, c := range cands {
			if c.dir != best.dir {
				*warnings = append(*warnings, fmt.Sprintf("duplicate folder for entry %s skipped: %s (keeping v%d vis=%s at %s)", best.parsed.Manifest.ID, c.dir, best.parsed.Manifest.Revision.Version, best.parsed.EffectiveVisibility, best.dir))
			}
		}
	}
	return best
}

func loadArchiveFromDisk(dataDir, archDir, slug string, existingDB ArchiveManifest, hasExisting bool, report *ReindexReport) (loadedArchive, error) {
	archJSONPath := filepath.Join(archDir, "archive.json")
	var archManifest ArchiveManifest
	rawArch, err := os.ReadFile(archJSONPath)
	preserveArchMeta := false
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return loadedArchive{}, fmt.Errorf("read archive.json: %w", err)
		}
		// SCHEMA.md §6: only when archive.json is completely missing, keep DB members and write a fresh archive.json.
		report.Warnings = append(report.Warnings, fmt.Sprintf("missing archive.json in %s; using fallback metadata", slug))
		if hasExisting {
			archManifest = existingDB
		} else {
			u, uErr := uuid.NewV7()
			if uErr != nil {
				return loadedArchive{}, uErr
			}
			archManifest = ArchiveManifest{
				ID:                  u.String(),
				Slug:                slug,
				Title:               slug,
				Kind:                "family",
				WorldContextEnabled: true,
				CreatedUTC:          time.Now().UTC().Format(time.RFC3339),
			}
		}
		if archManifest.Members == nil {
			archManifest.Members = []ArchiveMember{}
		}
		if archManifest.WorldAdapters == nil {
			archManifest.WorldAdapters = []WorldAdapterManifest{}
		}
		if rawRecovered, mErr := MarshalCanonical(archManifest); mErr == nil {
			_ = WriteFileAtomic(archJSONPath, rawRecovered, 0o644)
		}
	} else {
		pc, pcErr := ParseCatalogJSON(rawArch, &archManifest)
		if pc == ParseCaseUnparseable {
			_, _ = QuarantineFile(dataDir, archJSONPath)
			report.Warnings = append(report.Warnings, fmt.Sprintf("quarantined unparseable archive.json in %s: %v", slug, pcErr))
			if !hasExisting {
				return loadedArchive{}, fmt.Errorf("unparseable archive.json in %s", slug)
			}
			archManifest = existingDB
			preserveArchMeta = true
		} else if pc != ParseCaseValid || ValidateUUID(archManifest.ID) != nil || strings.TrimSpace(archManifest.Slug) == "" {
			report.Warnings = append(report.Warnings, fmt.Sprintf("undecodable archive.json in %s (kept on disk)", slug))
			if !hasExisting {
				return loadedArchive{}, fmt.Errorf("undecodable archive.json in %s", slug)
			}
			archManifest = existingDB
			preserveArchMeta = true
		} else if normKind, okKind := normalizeArchiveKind(archManifest.Kind); !okKind {
			report.Warnings = append(report.Warnings, fmt.Sprintf("unknown archive.json kind %q in %s; indexing as %s", archManifest.Kind, slug, normKind))
			archManifest.Kind = normKind
		} else {
			archManifest.Kind = normKind
		}
	}

	loaded := loadedArchive{
		dir:                    archDir,
		manifest:               archManifest,
		preserveArchiveMeta:    preserveArchMeta,
		privateEnts:            map[string]EntitiesFile{},
		preservePrivateCatalog: map[string]bool{},
	}

	entArchPath := filepath.Join(archDir, "entities.json")
	if rawEnts, err := os.ReadFile(entArchPath); err == nil {
		var archEnts EntitiesFile
		pc, pcErr := ParseCatalogJSON(rawEnts, &archEnts)
		if pc == ParseCaseUnparseable {
			_, _ = QuarantineFile(dataDir, entArchPath)
			report.Warnings = append(report.Warnings, fmt.Sprintf("quarantined unparseable entities.json in %s: %v", archDir, pcErr))
			loaded.preserveArchiveCatalog = true
		} else if pc != ParseCaseValid {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped undecodable entities.json in %s (kept on disk): %v", archDir, pcErr))
			loaded.preserveArchiveCatalog = true
		} else {
			loaded.archiveEnts = archEnts
		}
	}

	privRoot := filepath.Join(archDir, "private")
	if privUsers, err := os.ReadDir(privRoot); err == nil {
		for _, pu := range privUsers {
			if !pu.IsDir() || strings.HasPrefix(pu.Name(), ".") {
				continue
			}
			entPath := filepath.Join(privRoot, pu.Name(), "entities.json")
			if rawPriv, err := os.ReadFile(entPath); err == nil {
				var ef EntitiesFile
				pc, pcErr := ParseCatalogJSON(rawPriv, &ef)
				if pc == ParseCaseUnparseable {
					_, _ = QuarantineFile(dataDir, entPath)
					report.Warnings = append(report.Warnings, fmt.Sprintf("quarantined unparseable %s: %v", entPath, pcErr))
					loaded.preservePrivateCatalog[pu.Name()] = true
					continue
				}
				if pc != ParseCaseValid {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped undecodable %s (kept on disk): %v", entPath, pcErr))
					loaded.preservePrivateCatalog[pu.Name()] = true
					continue
				}
				loaded.privateEnts[pu.Name()] = ef
			}
		}
	}

	legPath := filepath.Join(archDir, "legacy.json")
	if rawLeg, err := os.ReadFile(legPath); err == nil {
		var leg LegacyFile
		pc, pcErr := ParseCatalogJSON(rawLeg, &leg)
		if pc == ParseCaseUnparseable {
			_, _ = QuarantineFile(dataDir, legPath)
			report.Warnings = append(report.Warnings, fmt.Sprintf("quarantined unparseable legacy.json in %s: %v", archDir, pcErr))
			loaded.preserveLegacy = true
		} else if pc != ParseCaseValid {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped undecodable legacy.json in %s (kept on disk): %v", archDir, pcErr))
			loaded.preserveLegacy = true
		} else {
			loaded.legacy = leg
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
		rel, _ := RelSlash(archDir, path)
		loaded.worldDays = append(loaded.worldDays, loadedWorldDay{
			relpath: rel,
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

	// Discover entry directories ONLY at exact bucket/<YYYY>/<date>_<id>/ depths (SCHEMA.md §6, R4-S7).
	candidateDirs := DiscoverEntryDirs(archDir, &report.Warnings, &report.TempFilesCleaned)

	// Parse all candidates using unified Case 1/2/3 parser and resolve duplicates (R4-S8).
	byID := map[string][]entryCandidate{}
	var orderedIDs []string
	for _, entryDir := range candidateDirs {
		manifestPath := filepath.Join(entryDir, "entry.json")
		rawM, err := os.ReadFile(manifestPath)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped unreadable entry %s: %v", entryDir, err))
			continue
		}
		parsed := ParseEntryForIndex(rawM)
		if parsed.Case == ParseCaseUnparseable {
			_, _ = QuarantineFile(dataDir, manifestPath)
			report.Warnings = append(report.Warnings, fmt.Sprintf("quarantined unparseable entry %s: %s", manifestPath, parsed.warnText()))
			continue
		}
		if parsed.Case == ParseCaseNoIdentity {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped entry lacking usable identity %s: %s", manifestPath, parsed.warnText()))
			continue
		}
		if len(parsed.Warnings) > 0 {
			report.Warnings = append(report.Warnings, fmt.Sprintf("indexed read-only entry %s: %s", manifestPath, parsed.warnText()))
		}
		if _, seen := byID[parsed.Manifest.ID]; !seen {
			orderedIDs = append(orderedIDs, parsed.Manifest.ID)
		}
		byID[parsed.Manifest.ID] = append(byID[parsed.Manifest.ID], entryCandidate{dir: entryDir, parsed: parsed, raw: rawM})
	}

	for _, eid := range orderedIDs {
		winner := chooseWinningEntryCandidate(byID[eid], &report.Warnings)
		le, reconciled, err := loadSingleEntry(dataDir, archDir, winner.dir, winner.parsed, winner.raw, worldTextByDate, report)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("skipped entry %s: %v", winner.dir, err))
			continue
		}
		if reconciled {
			report.ReconciledMoves++
			report.Warnings = append(report.Warnings, fmt.Sprintf("reconciled entry visibility folder for %s", le.manifest.ID))
		}
		loaded.entries = append(loaded.entries, le)
	}

	sort.Slice(loaded.entries, func(i, j int) bool {
		if loaded.entries[i].relManifestPath != loaded.entries[j].relManifestPath {
			return loaded.entries[i].relManifestPath < loaded.entries[j].relManifestPath
		}
		return loaded.entries[i].manifest.ID < loaded.entries[j].manifest.ID
	})

	return loaded, nil
}

func loadSingleEntry(dataDir, archDir, entryDir string, parsed ParsedEntry, rawM []byte, worldTextByDate map[string]string, report *ReindexReport) (loadedEntry, bool, error) {
	m := parsed.Manifest
	manifestPath := filepath.Join(entryDir, "entry.json")
	mSHA := SHA256Bytes(rawM)

	// Rule 4 & SCHEMA.md §6: read-only or fail-closed entries are NEVER moved or rewritten on disk.
	reconciled := false
	if !parsed.ReadOnly {
		expectedBucket, err := VisibilityBucketDir(archDir, m.Visibility, m.OwnerUsername)
		if err != nil {
			return loadedEntry{}, false, err
		}
		relToBucket, err := RelSlash(expectedBucket, entryDir)
		if err != nil || relToBucket == ".." || strings.HasPrefix(relToBucket, "../") {
			movedDir, mvErr := MoveEntryForVisibility(archDir, entryDir, m.Visibility, m.OwnerUsername)
			if mvErr != nil {
				return loadedEntry{}, false, mvErr
			}
			entryDir = movedDir
			manifestPath = filepath.Join(entryDir, "entry.json")
			reconciled = true
		}
	}

	var st EntryState
	statePath := filepath.Join(entryDir, "entry.state.json")
	if rawSt, err := os.ReadFile(statePath); err == nil {
		parsedSt, stCase, stErr := ParseEntryStateForIndex(rawSt)
		if stCase == ParseCaseUnparseable {
			_, _ = QuarantineFile(dataDir, statePath)
			if report != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("quarantined unparseable entry.state.json %s: %v", statePath, stErr))
			}
		} else if stCase != ParseCaseValid {
			if report != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("undecodable entry.state.json %s (kept on disk): %v", statePath, stErr))
			}
			st = parsedSt
		} else {
			st = parsedSt
		}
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
				if report != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped unreadable revision %s: %v", rPath, err))
				}
				continue
			}
			parsedRev := ParseEntryForIndex(rawR)
			if parsedRev.Case == ParseCaseUnparseable {
				_, _ = QuarantineFile(dataDir, rPath)
				if report != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("quarantined unparseable revision %s: %s", rPath, parsedRev.warnText()))
				}
				continue
			}
			rm := parsedRev.Manifest
			if parsedRev.Case == ParseCaseNoIdentity || rm.Revision.Version <= 0 {
				if report != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped undecodable revision %s", rPath))
				}
				continue
			}
			relR, _ := RelSlash(archDir, rPath)
			var otsRel *string
			if _, err := os.Stat(rPath + ".ots"); err == nil {
				s, _ := RelSlash(archDir, rPath+".ots")
				otsRel = &s
			}
			revs = append(revs, loadedRevision{
				relpath:    relR,
				otsRelpath: otsRel,
				manifest:   rm,
				sha256Hex:  SHA256Bytes(rawR),
			})
		}
	}
	sort.Slice(revs, func(i, j int) bool { return revs[i].manifest.Revision.Version < revs[j].manifest.Revision.Version })

	// Current manifest is also recorded as the latest entry_revisions row.
	relCur, _ := RelSlash(archDir, manifestPath)
	var curOtsRel *string
	if _, err := os.Stat(manifestPath + ".ots"); err == nil {
		s, _ := RelSlash(archDir, manifestPath+".ots")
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
		dir:                 entryDir,
		relManifestPath:     filepath.ToSlash(relCur),
		manifest:            m,
		manifestSHA:         mSHA,
		effectiveVisibility: parsed.EffectiveVisibility,
		readOnly:            parsed.ReadOnly,
		state:               st,
		revisions:           revs,
		worldText:           worldTextByDate[m.Times.DateAbout.DateSort],
	}, reconciled, nil
}

func applyReindexTransaction(ctx context.Context, sqlDB *sql.DB, archives []loadedArchive, existingEntryArch map[string]string, report *ReindexReport) error {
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

	userIDs, createdCount, err := ensureUsersForReindex(ctx, tx, archives)
	if err != nil {
		return err
	}
	report.UnclaimedUsersCreated = createdCount

	presentArchives := map[string]bool{}
	preserveArchMeta := map[string]bool{}
	preserveArchCat := map[string]bool{}
	preservePrivOwners := map[string]map[string]bool{} // archiveID -> ownerUserID -> true
	preserveLeg := map[string]bool{}
	candidateArchives := map[string][]string{}
	allEntryIDs := map[string]bool{}
	validEntityIDs := map[string]bool{}
	validEventIDs := map[string]bool{}

	for _, a := range archives {
		aid := a.manifest.ID
		presentArchives[aid] = true
		if a.preserveArchiveMeta {
			preserveArchMeta[aid] = true
		}
		if a.preserveArchiveCatalog {
			preserveArchCat[aid] = true
		}
		if len(a.preservePrivateCatalog) > 0 {
			preservePrivOwners[aid] = map[string]bool{}
			for uname := range a.preservePrivateCatalog {
				if uid := userIDs[uname]; uid != "" {
					preservePrivOwners[aid][uid] = true
				}
			}
		}
		if a.preserveLegacy {
			preserveLeg[aid] = true
		}
		for _, e := range a.entries {
			allEntryIDs[e.manifest.ID] = true
			candidateArchives[e.manifest.ID] = append(candidateArchives[e.manifest.ID], aid)
		}
		var activeEntFiles []EntitiesFile
		if !a.preserveArchiveCatalog {
			activeEntFiles = append(activeEntFiles, a.archiveEnts)
		}
		for u, ef := range a.privateEnts {
			if !a.preservePrivateCatalog[u] {
				activeEntFiles = append(activeEntFiles, ef)
			}
		}
		for _, ef := range activeEntFiles {
			for _, ent := range ef.Entities {
				if ent.ID != "" {
					validEntityIDs[ent.ID] = true
				}
			}
			for _, ev := range ef.SharedEvents {
				if ev.ID != "" {
					validEventIDs[ev.ID] = true
				}
			}
		}
	}

	// Preserve DB entity/shared_event IDs for scopes whose disk file was unreadable/undecodable (R4-S1).
	if len(preserveArchCat) > 0 || len(preservePrivOwners) > 0 {
		if er, qErr := tx.QueryContext(ctx, `SELECT id, archive_id, visibility, COALESCE(owner_user_id, '') FROM entities`); qErr == nil {
			for er.Next() {
				var id, aid, vis, oid string
				if er.Scan(&id, &aid, &vis, &oid) == nil {
					if (vis == "archive" && preserveArchCat[aid]) || (vis == "private" && preservePrivOwners[aid][oid]) {
						validEntityIDs[id] = true
					}
				}
			}
			_ = er.Close()
		}
		if sr, qErr := tx.QueryContext(ctx, `SELECT id, archive_id, visibility, COALESCE(owner_user_id, '') FROM shared_events`); qErr == nil {
			for sr.Next() {
				var id, aid, vis, oid string
				if sr.Scan(&id, &aid, &vis, &oid) == nil {
					if (vis == "archive" && preserveArchCat[aid]) || (vis == "private" && preservePrivOwners[aid][oid]) {
						validEventIDs[id] = true
					}
				}
			}
			_ = sr.Close()
		}
	}

	// Clear derived entry tables unconditionally; selectively preserve catalog/member/legacy
	// scopes whose canonical files could not be read or decoded so DB rows survive (R4-S1).
	for _, tbl := range []string{
		"entries_fts", "entry_removals", "entry_world_pins",
		"world_items", "world_days",
		"media_assets", "entry_entities", "entry_revisions", "entries",
	} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+tbl); err != nil {
			return fmt.Errorf("clear table %s: %w", tbl, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM record_links WHERE from_entry_id IS NOT NULL`); err != nil {
		return fmt.Errorf("clear entry record_links: %w", err)
	}

	// Clear archive-scoped catalog/member/legacy rows ONLY where disk file was readable.
	for _, a := range archives {
		aid := a.manifest.ID
		if !preserveArchMeta[aid] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM archive_members WHERE archive_id = ?`, aid); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM world_adapters WHERE archive_id = ?`, aid); err != nil {
				return err
			}
		}
		if !preserveLeg[aid] {
			for _, tbl := range []string{"legacy_release_approvals", "legacy_release_requests", "legacy_stewards", "legacy_config"} {
				q := fmt.Sprintf("DELETE FROM %s WHERE archive_id = ?", tbl)
				if tbl == "legacy_release_approvals" {
					q = `DELETE FROM legacy_release_approvals WHERE request_id IN (SELECT id FROM legacy_release_requests WHERE archive_id = ?)`
				}
				if _, err := tx.ExecContext(ctx, q, aid); err != nil {
					return err
				}
			}
		}
		if !preserveArchCat[aid] && len(preservePrivOwners[aid]) == 0 {
			for _, q := range []string{
				`DELETE FROM record_links WHERE archive_id = ? AND (from_entity_id IS NOT NULL OR from_event_id IS NOT NULL)`,
				`DELETE FROM entity_same_as WHERE entity_id IN (SELECT id FROM entities WHERE archive_id = ?) OR same_as_entity_id IN (SELECT id FROM entities WHERE archive_id = ?)`,
				`DELETE FROM entity_links WHERE archive_id = ?`,
				`DELETE FROM shared_events WHERE archive_id = ?`,
				`DELETE FROM entities WHERE archive_id = ?`,
			} {
				var qErr error
				if strings.Count(q, "?") == 2 {
					_, qErr = tx.ExecContext(ctx, q, aid, aid)
				} else {
					_, qErr = tx.ExecContext(ctx, q, aid)
				}
				if qErr != nil {
					return qErr
				}
			}
		} else {
			if !preserveArchCat[aid] {
				for _, q := range []string{
					`DELETE FROM record_links WHERE archive_id = ? AND from_entity_id IN (SELECT id FROM entities WHERE archive_id = ? AND visibility = 'archive')`,
					`DELETE FROM record_links WHERE archive_id = ? AND from_event_id IN (SELECT id FROM shared_events WHERE archive_id = ? AND visibility = 'archive')`,
					`DELETE FROM entity_links WHERE archive_id = ? AND visibility = 'archive'`,
					`DELETE FROM entity_same_as WHERE entity_id IN (SELECT id FROM entities WHERE archive_id = ? AND visibility = 'archive') OR same_as_entity_id IN (SELECT id FROM entities WHERE archive_id = ? AND visibility = 'archive')`,
					`DELETE FROM shared_events WHERE archive_id = ? AND visibility = 'archive'`,
					`DELETE FROM entities WHERE archive_id = ? AND visibility = 'archive'`,
				} {
					if _, err := tx.ExecContext(ctx, q, aid, aid); err != nil {
						if strings.Count(q, "?") == 1 {
							if _, e2 := tx.ExecContext(ctx, q, aid); e2 != nil {
								return e2
							}
						} else {
							return err
						}
					}
				}
			}
			// Clear private catalog rows except preserved private owners.
			privRows, _ := tx.QueryContext(ctx, `SELECT id, COALESCE(owner_user_id, '') FROM entities WHERE archive_id = ? AND visibility = 'private'`, aid)
			var delPrivEnts []string
			for privRows != nil && privRows.Next() {
				var eid, oid string
				if privRows.Scan(&eid, &oid) == nil && !preservePrivOwners[aid][oid] {
					delPrivEnts = append(delPrivEnts, eid)
				}
			}
			if privRows != nil {
				_ = privRows.Close()
			}
			for _, eid := range delPrivEnts {
				_, _ = tx.ExecContext(ctx, `DELETE FROM record_links WHERE from_entity_id = ?`, eid)
				_, _ = tx.ExecContext(ctx, `DELETE FROM entities WHERE id = ?`, eid)
			}
			evPrivRows, _ := tx.QueryContext(ctx, `SELECT id, COALESCE(owner_user_id, '') FROM shared_events WHERE archive_id = ? AND visibility = 'private'`, aid)
			var delPrivEvs []string
			for evPrivRows != nil && evPrivRows.Next() {
				var evid, oid string
				if evPrivRows.Scan(&evid, &oid) == nil && !preservePrivOwners[aid][oid] {
					delPrivEvs = append(delPrivEvs, evid)
				}
			}
			if evPrivRows != nil {
				_ = evPrivRows.Close()
			}
			for _, evid := range delPrivEvs {
				_, _ = tx.ExecContext(ctx, `DELETE FROM record_links WHERE from_event_id = ?`, evid)
				_, _ = tx.ExecContext(ctx, `DELETE FROM shared_events WHERE id = ?`, evid)
			}
			elPrivRows, _ := tx.QueryContext(ctx, `SELECT id, COALESCE(owner_user_id, '') FROM entity_links WHERE archive_id = ? AND visibility = 'private'`, aid)
			var delPrivLinks []string
			for elPrivRows != nil && elPrivRows.Next() {
				var lid, oid string
				if elPrivRows.Scan(&lid, &oid) == nil && !preservePrivOwners[aid][oid] {
					delPrivLinks = append(delPrivLinks, lid)
				}
			}
			if elPrivRows != nil {
				_ = elPrivRows.Close()
			}
			for _, lid := range delPrivLinks {
				_, _ = tx.ExecContext(ctx, `DELETE FROM entity_links WHERE id = ?`, lid)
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

	// Resolve cross-archive duplicate entry IDs deterministically (R4-S9, SCHEMA.md §6):
	// existing DB owner archive wins if present, else first archive in path order.
	winningEntryArch := map[string]string{}
	for eid, archList := range candidateArchives {
		win := archList[0]
		if existingAID := existingEntryArch[eid]; existingAID != "" {
			for _, candAID := range archList {
				if candAID == existingAID {
					win = existingAID
					break
				}
			}
		}
		winningEntryArch[eid] = win
	}

	var changeSeq int64
	seenMediaIDs := map[string]bool{}
	for _, a := range archives {
		report.Archives++
		if !a.preserveArchiveMeta {
			if spErr := withSavepoint(ctx, tx, "sp_archive", func() error {
				_, e := tx.ExecContext(ctx,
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
				)
				return e
			}); spErr != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("skipped archive %s: %v", a.manifest.Slug, spErr))
				continue
			}

			seenMembers := map[string]bool{}
			for _, mem := range a.manifest.Members {
				uid := userIDs[mem.Username]
				if uid == "" || seenMembers[uid] {
					continue
				}
				seenMembers[uid] = true
				if spErr := withSavepoint(ctx, tx, "sp_member", func() error {
					_, e := tx.ExecContext(ctx,
						`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, ?)`,
						a.manifest.ID, uid, mem.Role,
					)
					return e
				}); spErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped archive member %s/%s (role %q): %v", a.manifest.Slug, mem.Username, mem.Role, spErr))
				}
			}

			for _, wa := range a.manifest.WorldAdapters {
				cfgBytes, err := json.Marshal(nonNilMap(wa.ConfigJSON))
				if err != nil {
					continue
				}
				if spErr := withSavepoint(ctx, tx, "sp_adapter", func() error {
					_, e := tx.ExecContext(ctx,
						`INSERT INTO world_adapters (archive_id, adapter, enabled, config_json) VALUES (?, ?, ?, ?)
						 ON CONFLICT(archive_id, adapter) DO UPDATE SET enabled = excluded.enabled, config_json = excluded.config_json`,
						a.manifest.ID, wa.Adapter, boolToInt(wa.Enabled), string(cfgBytes),
					)
					return e
				}); spErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped world_adapter %s: %v", wa.Adapter, spErr))
				}
			}
		}

		// Collect readable archive-wide and private entity/event files.
		type entFileSpec struct {
			file          EntitiesFile
			forcePrivate  bool
			ownerOverride string
		}
		var entFiles []entFileSpec
		if !a.preserveArchiveCatalog {
			entFiles = append(entFiles, entFileSpec{file: a.archiveEnts})
		}
		privNames := make([]string, 0, len(a.privateEnts))
		for u := range a.privateEnts {
			privNames = append(privNames, u)
		}
		sort.Strings(privNames)
		for _, u := range privNames {
			if a.preservePrivateCatalog[u] {
				continue
			}
			entFiles = append(entFiles, entFileSpec{file: a.privateEnts[u], forcePrivate: true, ownerOverride: u})
		}

		type collectedEntity struct {
			ent       EntityManifest
			vis       string
			ownerName *string
		}
		var collectedEnts []collectedEntity
		seenEntityIDs := map[string]bool{}
		seenExternalEntIDs := map[string]string{}
		seenEventIDs := map[string]bool{}
		seenEntityLinkIDs := map[string]bool{}
		for _, ef := range entFiles {
			for _, ent := range ef.file.Entities {
				if seenEntityIDs[ent.ID] || ent.ID == "" {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped duplicate entity %s in %s", ent.ID, a.manifest.Slug))
					continue
				}
				vis := ent.Visibility
				if vis == "" {
					vis = "archive"
				}
				ownerName := ent.OwnerUsername
				if ef.forcePrivate {
					vis = "private"
					ownerName = &ef.ownerOverride
				}
				seenEntityIDs[ent.ID] = true
				collectedEnts = append(collectedEnts, collectedEntity{ent: ent, vis: vis, ownerName: ownerName})
			}
		}
		sort.Slice(collectedEnts, func(i, j int) bool {
			return collectedEnts[i].ent.ID < collectedEnts[j].ent.ID
		})
		for _, item := range collectedEnts {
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
				if winnerID, dup := seenExternalEntIDs[extKey]; dup {
					report.Warnings = append(report.Warnings, fmt.Sprintf("nulled duplicate entity external_id %q on %s (kept on %s)", *ent.ExternalID, ent.ID, winnerID))
					ent.ExternalID = nil
				} else {
					seenExternalEntIDs[extKey] = ent.ID
				}
			}
			if ent.CreatedUTC == "" {
				ent.CreatedUTC = time.Now().UTC().Format(time.RFC3339)
			}
			warnUnknownEntityValues(ent, vis, &report.Warnings)
			if spErr := withSavepoint(ctx, tx, "sp_entity", func() error {
				return insertEntityRow(ctx, tx, a.manifest.ID, ent, vis, ownerName, userIDs)
			}); spErr != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("skipped entity %s: %v", ent.ID, spErr))
				continue
			}
			report.Entities++
			for _, ln := range ent.Links {
				if ValidateSuiteRef(ln.Ref) != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped invalid entity link ref %q on %s", ln.Ref, ent.ID))
					continue
				}
				_ = withSavepoint(ctx, tx, "sp_ent_rlink", func() error {
					return insertRecordLink(ctx, tx, a.manifest.ID, nil, &ent.ID, nil, ln, ent.CreatedByUsername, ent.CreatedUTC, userIDs)
				})
			}
		}
		for _, ef := range entFiles {
			for _, el := range ef.file.EntityLinks {
				if seenEntityLinkIDs[el.ID] || el.ID == "" {
					continue
				}
				seenEntityLinkIDs[el.ID] = true
				if !validEntityIDs[el.FromEntityID] || !validEntityIDs[el.ToEntityID] {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped dangling entity_link %s", el.ID))
					continue
				}
				linkVis := "archive"
				var linkOwnerUID *string
				if ef.forcePrivate {
					linkVis = "private"
					if uid := userIDs[ef.ownerOverride]; uid != "" {
						linkOwnerUID = &uid
					}
				}
				if spErr := withSavepoint(ctx, tx, "sp_entity_link", func() error {
					_, e := tx.ExecContext(ctx,
						`INSERT INTO entity_links (id, archive_id, from_entity_id, to_entity_id, relation, start_date, end_date, notes, visibility, owner_user_id)
						 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
						el.ID, a.manifest.ID, el.FromEntityID, el.ToEntityID, el.Relation, el.StartDate, el.EndDate, el.Notes, linkVis, linkOwnerUID,
					)
					return e
				}); spErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped entity_link %s: %v", el.ID, spErr))
				}
			}
			for _, sa := range ef.file.SameAs {
				if !validEntityIDs[sa.EntityID] || !validEntityIDs[sa.SameAsEntityID] || sa.EntityID == sa.SameAsEntityID {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped dangling entity_same_as (%s, %s)", sa.EntityID, sa.SameAsEntityID))
					continue
				}
				e1, e2 := sa.EntityID, sa.SameAsEntityID
				if e1 > e2 {
					e1, e2 = e2, e1
				}
				if spErr := withSavepoint(ctx, tx, "sp_same_as", func() error {
					_, e := tx.ExecContext(ctx,
						`INSERT OR IGNORE INTO entity_same_as (entity_id, same_as_entity_id) VALUES (?, ?)`,
						e1, e2,
					)
					return e
				}); spErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped entity_same_as (%s, %s): %v", e1, e2, spErr))
				}
			}
			for _, ev := range ef.file.SharedEvents {
				if seenEventIDs[ev.ID] || ev.ID == "" {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped duplicate shared_event %s in %s", ev.ID, a.manifest.Slug))
					continue
				}
				seenEventIDs[ev.ID] = true
				vis := ev.Visibility
				if vis == "" {
					vis = "archive"
				}
				ownerName := ev.OwnerUsername
				if ef.forcePrivate {
					vis = "private"
					ownerName = &ef.ownerOverride
				}
				warnUnknownSharedEventValues(ev, vis, &report.Warnings)
				if spErr := withSavepoint(ctx, tx, "sp_event", func() error {
					return insertSharedEventRow(ctx, tx, a.manifest.ID, ev, vis, ownerName, userIDs)
				}); spErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped shared_event %s: %v", ev.ID, spErr))
					continue
				}
				report.SharedEvents++
				for _, ln := range ev.Links {
					if ValidateSuiteRef(ln.Ref) != nil {
						report.Warnings = append(report.Warnings, fmt.Sprintf("skipped invalid shared event link ref %q on %s", ln.Ref, ev.ID))
						continue
					}
					_ = withSavepoint(ctx, tx, "sp_ev_rlink", func() error {
						return insertRecordLink(ctx, tx, a.manifest.ID, nil, nil, &ev.ID, ln, ev.CreatedByUsername, a.manifest.CreatedUTC, userIDs)
					})
				}
			}
		}

		// World days & items.
		worldItemIDs := map[string]bool{}
		for _, wd := range a.worldDays {
			if spErr := withSavepoint(ctx, tx, "sp_wday", func() error {
				_, e := tx.ExecContext(ctx,
					`INSERT INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?, ?, ?, ?)`,
					a.manifest.ID, wd.file.UTCDate, wd.relpath, wd.file.UpdatedUTC,
				)
				return e
			}); spErr != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("skipped world_day %s: %v", wd.file.UTCDate, spErr))
				continue
			}
			report.WorldDays++
			for _, item := range wd.file.Items {
				var provJSON *string
				if item.Provenance != nil {
					if b, mErr := json.Marshal(item.Provenance); mErr == nil {
						s := string(b)
						provJSON = &s
					}
				}
				if spErr := withSavepoint(ctx, tx, "sp_witem", func() error {
					_, e := tx.ExecContext(ctx,
						`INSERT INTO world_items (id, archive_id, utc_date, item_time, adapter, edition, topic, headline, summary, ai_generated, source_name, source_url, archive_url, provenance_json)
						 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
						item.ID, a.manifest.ID, wd.file.UTCDate, item.ItemTime, item.Adapter, item.Edition,
						item.Topic, item.Headline, item.Summary, boolToInt(item.AIGenerated),
						item.SourceName, item.SourceURL, item.ArchiveURL, provJSON,
					)
					return e
				}); spErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped world_item %s: %v", item.ID, spErr))
					continue
				}
				worldItemIDs[item.ID] = true
				report.WorldItems++
			}
		}

		// Legacy settings & requests.
		if !a.preserveLegacy {
			for _, lc := range a.legacy.Configs {
				uid := userIDs[lc.Username]
				if spErr := withSavepoint(ctx, tx, "sp_leg_cfg", func() error {
					_, e := tx.ExecContext(ctx,
						`INSERT INTO legacy_config (archive_id, user_id, veto_window_days, required_approvals, release_to_visibility, updated_utc)
						 VALUES (?, ?, ?, ?, ?, ?)`,
						a.manifest.ID, uid, lc.VetoWindowDays, lc.RequiredApprovals, lc.ReleaseToVisibility, lc.UpdatedUTC,
					)
					return e
				}); spErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped legacy_config for %s: %v", lc.Username, spErr))
					continue
				}
				for _, stew := range lc.StewardUsernames {
					_ = withSavepoint(ctx, tx, "sp_leg_stew", func() error {
						_, e := tx.ExecContext(ctx,
							`INSERT INTO legacy_stewards (archive_id, user_id, steward_user_id) VALUES (?, ?, ?)`,
							a.manifest.ID, uid, userIDs[stew],
						)
						return e
					})
				}
			}
			for _, lr := range a.legacy.Requests {
				if spErr := withSavepoint(ctx, tx, "sp_leg_req", func() error {
					_, e := tx.ExecContext(ctx,
						`INSERT INTO legacy_release_requests (id, archive_id, target_user_id, requested_by_user_id, status, round, veto_window_ends_utc, paused_utc, pause_reason, remaining_veto_sec, vetoed_utc, released_utc, created_utc)
						 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
						lr.ID, a.manifest.ID, userIDs[lr.TargetUsername], userIDs[lr.RequestedByUsername],
						lr.Status, lr.Round, lr.VetoWindowEndsUTC, lr.PausedUTC, lr.PauseReason,
						lr.RemainingVetoSec, lr.VetoedUTC, lr.ReleasedUTC, lr.CreatedUTC,
					)
					return e
				}); spErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("skipped legacy_release_request %s: %v", lr.ID, spErr))
					continue
				}
				for _, app := range lr.Approvals {
					_ = withSavepoint(ctx, tx, "sp_leg_app", func() error {
						_, e := tx.ExecContext(ctx,
							`INSERT INTO legacy_release_approvals (request_id, round, steward_user_id, approved_utc) VALUES (?, ?, ?, ?)`,
							lr.ID, app.Round, userIDs[app.StewardUsername], app.ApprovedUTC,
						)
						return e
					})
				}
			}
		}

		// Entries, revisions, media, entity mentions, links, pins, FTS5 via shared IndexEntryInTx.
		seenExternalEntryIDs := map[string]string{}
		for _, le := range a.entries {
			if winningEntryArch[le.manifest.ID] != a.manifest.ID {
				report.Warnings = append(report.Warnings, fmt.Sprintf("skipped duplicate entry %s across archives (kept in %s)", le.manifest.ID, winningEntryArch[le.manifest.ID]))
				continue
			}
			m := le.manifest
			ownerUID := userIDs[m.OwnerUsername]
			if m.ExternalID != nil && *m.ExternalID != "" && le.state.DeletedUTC == nil {
				extKey := ownerUID + ":" + *m.ExternalID
				if winnerID, dup := seenExternalEntryIDs[extKey]; dup {
					report.Warnings = append(report.Warnings, fmt.Sprintf("nulled duplicate entry external_id %q on %s (kept on %s)", *m.ExternalID, m.ID, winnerID))
					m.ExternalID = nil
				} else {
					seenExternalEntryIDs[extKey] = m.ID
				}
			}
			actorUID := userIDs[m.Revision.CreatedByUsername]
			if actorUID == "" {
				actorUID = ownerUID
			}
			changeSeq++
			wt := le.worldText
			if spErr := withSavepoint(ctx, tx, "sp_entry", func() error {
				return IndexEntryInTx(ctx, tx, IndexEntryOptions{
					ArchiveID:              a.manifest.ID,
					ArchDir:                a.dir,
					EntryDir:               le.dir,
					Manifest:               m,
					State:                  le.state,
					ManifestSHA:            le.manifestSHA,
					EffectiveVisibility:    le.effectiveVisibility,
					ReadOnly:               le.readOnly,
					OwnerUserID:            ownerUID,
					ActorUserID:            actorUID,
					UserIDsByUsername:      userIDs,
					KnownEntryIDs:          allEntryIDs,
					KnownEntityIDs:         validEntityIDs,
					KnownEventIDs:          validEventIDs,
					KnownWorldItemIDs:      worldItemIDs,
					KnownMediaIDs:          seenMediaIDs,
					ChangeSeqOverride:      changeSeq,
					FTSWorldText:           &wt,
					Warnings:               &report.Warnings,
					OrphanSharedFromNulled: &report.OrphanSharedFromNulled,
					RevisionsIndexed:       &report.Revisions,
					MediaAssetsIndexed:     &report.MediaAssets,
					WorldPinsIndexed:       &report.WorldPins,
				})
			}); spErr != nil {
				changeSeq--
				report.Warnings = append(report.Warnings, fmt.Sprintf("skipped entry %s: %v", m.ID, spErr))
				continue
			}
			report.Entries++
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
			created_by_user_id, drafted_by, created_utc, color
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			kind = excluded.kind,
			visibility = excluded.visibility,
			owner_user_id = excluded.owner_user_id,
			name = excluded.name,
			short_name = excluded.short_name,
			birth_date_sort = excluded.birth_date_sort,
			birth_date_start = excluded.birth_date_start,
			birth_date_end = excluded.birth_date_end,
			birth_date_precision = excluded.birth_date_precision,
			birth_date_label = excluded.birth_date_label,
			death_date_sort = excluded.death_date_sort,
			death_date_start = excluded.death_date_start,
			death_date_end = excluded.death_date_end,
			death_date_precision = excluded.death_date_precision,
			death_date_label = excluded.death_date_label,
			linked_user_id = excluded.linked_user_id,
			nostr_pubkey = excluded.nostr_pubkey,
			notes = excluded.notes,
			external_id = excluded.external_id,
			extensions_json = excluded.extensions_json,
			created_by_user_id = excluded.created_by_user_id,
			drafted_by = excluded.drafted_by,
			color = excluded.color`,
		ent.ID, archiveID, ent.Kind, vis, ownerUID, ent.Name, ent.ShortName,
		bSort, bStart, bEnd, bPrec, bLabel,
		dSort, dStart, dEnd, dPrec, dLabel,
		linkedUID, ent.NostrPubkey, ent.Notes, ent.ExternalID, string(extBytes),
		createdByUID, ent.DraftedBy, ent.CreatedUTC, ent.Color.Hex(),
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
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
			visibility = excluded.visibility,
			owner_user_id = excluded.owner_user_id,
			title = excluded.title,
			date_sort = excluded.date_sort,
			date_start = excluded.date_start,
			date_end = excluded.date_end,
			date_precision = excluded.date_precision,
			summary = excluded.summary,
			created_by_user_id = excluded.created_by_user_id,
			drafted_by = excluded.drafted_by`,
		ev.ID, archiveID, vis, ownerUID, ev.Title, ev.DateSort, ev.DateStart, ev.DateEnd, prec, ev.Summary, createdByUID, ev.DraftedBy,
	); err != nil {
		return fmt.Errorf("insert shared_event %s: %w", ev.ID, err)
	}
	return nil
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func warnUnknownEntityValues(ent EntityManifest, vis string, warnings *[]string) {
	if warnings == nil {
		return
	}
	if ent.Kind != "" && !validEntityKind[ent.Kind] {
		*warnings = append(*warnings, fmt.Sprintf("unknown entity kind %q on %s", ent.Kind, ent.ID))
	}
	if vis != "" && !validEntityVis[vis] {
		*warnings = append(*warnings, fmt.Sprintf("unknown entity visibility %q on %s", vis, ent.ID))
	}
	if ent.Birth != nil && ent.Birth.Precision != nil && *ent.Birth.Precision != "" && !validBirthPrec[*ent.Birth.Precision] {
		*warnings = append(*warnings, fmt.Sprintf("unknown entity birth precision %q on %s", *ent.Birth.Precision, ent.ID))
	}
	if ent.Death != nil && ent.Death.Precision != nil && *ent.Death.Precision != "" && !validBirthPrec[*ent.Death.Precision] {
		*warnings = append(*warnings, fmt.Sprintf("unknown entity death precision %q on %s", *ent.Death.Precision, ent.ID))
	}
	if ent.NostrPubkey != nil && *ent.NostrPubkey != "" && !isLowerHex64(*ent.NostrPubkey) {
		*warnings = append(*warnings, fmt.Sprintf("invalid entity nostr_pubkey %q on %s", *ent.NostrPubkey, ent.ID))
	}
	if ent.Color != nil && string(ent.Color.raw) != "null" && ent.Color.Hex() == nil {
		*warnings = append(*warnings, fmt.Sprintf("invalid entity color %s on %s (indexed as null)", ent.Color.raw, ent.ID))
	}
}

func warnUnknownSharedEventValues(ev SharedEventManifest, vis string, warnings *[]string) {
	if warnings == nil {
		return
	}
	if ev.DatePrecision != "" && !validPrecisions[ev.DatePrecision] {
		*warnings = append(*warnings, fmt.Sprintf("unknown shared_event date_precision %q on %s", ev.DatePrecision, ev.ID))
	}
	if vis != "" && !validEntityVis[vis] {
		*warnings = append(*warnings, fmt.Sprintf("unknown shared_event visibility %q on %s", vis, ev.ID))
	}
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
