package archive

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

type diskArchiveManifest struct {
	Manifest     ArchiveManifest
	PreserveMeta bool
	OK           bool
}

// readArchiveManifestFromDisk loads and validates <archDir>/archive.json.
// When missing, it regenerates from loadExisting if present, or creates a new
// fallback manifest when createFallback is true. Case 1 unparseable files are
// copied to quarantine; Case 2 undecodable files stay on disk and preserve DB state.
func readArchiveManifestFromDisk(
	dataDir, archDir, slug string,
	loadExisting func() (ArchiveManifest, bool),
	createFallback bool,
	warnings *[]string,
) (diskArchiveManifest, error) {
	appendWarn := func(format string, args ...any) {
		if warnings != nil {
			*warnings = append(*warnings, fmt.Sprintf(format, args...))
		}
	}

	archJSONPath := filepath.Join(archDir, "archive.json")
	rawArch, err := os.ReadFile(archJSONPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return diskArchiveManifest{}, fmt.Errorf("read archive.json: %w", err)
		}
		var archManifest ArchiveManifest
		if loadExisting != nil {
			if existing, ok := loadExisting(); ok {
				archManifest = existing
				appendWarn("missing archive.json in %s; regenerated from database metadata", slug)
			}
		}
		if archManifest.ID == "" {
			if !createFallback {
				appendWarn("reconcile %s: missing archive.json: %v", slug, err)
				return diskArchiveManifest{}, nil
			}
			u, uErr := uuid.NewV7()
			if uErr != nil {
				return diskArchiveManifest{}, uErr
			}
			archManifest = ArchiveManifest{
				ID:                  u.String(),
				Slug:                slug,
				Title:               slug,
				Kind:                "family",
				WorldContextEnabled: true,
				CreatedUTC:          time.Now().UTC().Format(time.RFC3339),
			}
			appendWarn("missing archive.json in %s; using fallback metadata", slug)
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
		return diskArchiveManifest{Manifest: archManifest, OK: true}, nil
	}

	var archManifest ArchiveManifest
	pc, pcErr := ParseCatalogJSON(rawArch, &archManifest)
	if pc == ParseCaseUnparseable {
		_, _ = QuarantineFile(dataDir, archJSONPath)
		appendWarn("quarantined unparseable archive.json in %s: %v", slug, pcErr)
		if loadExisting != nil {
			if existing, ok := loadExisting(); ok {
				return diskArchiveManifest{Manifest: existing, PreserveMeta: true, OK: true}, nil
			}
		}
		return diskArchiveManifest{}, fmt.Errorf("unparseable archive.json in %s", slug)
	}
	if pc != ParseCaseValid || ValidateUUID(archManifest.ID) != nil || strings.TrimSpace(archManifest.Slug) == "" {
		appendWarn("undecodable archive.json in %s (kept on disk)", slug)
		if loadExisting != nil {
			if existing, ok := loadExisting(); ok {
				return diskArchiveManifest{Manifest: existing, PreserveMeta: true, OK: true}, nil
			}
		}
		return diskArchiveManifest{}, fmt.Errorf("undecodable archive.json in %s", slug)
	}
	if normKind, okKind := normalizeArchiveKind(archManifest.Kind); !okKind {
		appendWarn("unknown archive.json kind %q in %s; indexing as %s", archManifest.Kind, slug, normKind)
		archManifest.Kind = normKind
	} else {
		archManifest.Kind = normKind
	}
	return diskArchiveManifest{Manifest: archManifest, OK: true}, nil
}

type catalogFileSource struct {
	File          EntitiesFile
	ForcePrivate  bool
	OwnerOverride string
}

type diskCatalogBundle struct {
	Sources     []catalogFileSource
	Digest      string
	SkipArchive bool
	SkipPrivate map[string]bool
}

// readArchiveCatalogFromDisk reads <archDir>/entities.json and sorted
// <archDir>/private/*/entities.json, quarantining Case 1 unparseable files and
// marking Case 1/2 scopes skipped so existing DB rows are preserved.
func readArchiveCatalogFromDisk(dataDir, archDir string, warnings *[]string) (diskCatalogBundle, error) {
	appendWarn := func(format string, args ...any) {
		if warnings != nil {
			*warnings = append(*warnings, fmt.Sprintf(format, args...))
		}
	}
	bundle := diskCatalogBundle{
		SkipPrivate: map[string]bool{},
	}
	var digestParts []string

	archPath := filepath.Join(archDir, "entities.json")
	if rawArch, err := os.ReadFile(archPath); err == nil {
		var ef EntitiesFile
		pc, pcErr := ParseCatalogJSON(rawArch, &ef)
		if pc == ParseCaseUnparseable {
			_, _ = QuarantineFile(dataDir, archPath)
			appendWarn("quarantined unparseable %s: %v", archPath, pcErr)
			bundle.SkipArchive = true
		} else if pc != ParseCaseValid {
			appendWarn("skipped undecodable %s (kept on disk, keeping DB rows): %v", archPath, pcErr)
			bundle.SkipArchive = true
		} else {
			sum := sha256.Sum256(rawArch)
			digestParts = append(digestParts, "arch:"+hex.EncodeToString(sum[:]))
			bundle.Sources = append(bundle.Sources, catalogFileSource{File: ef})
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return bundle, err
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
				appendWarn("quarantined unparseable %s: %v", pPath, pcErr)
				bundle.SkipPrivate[pu.Name()] = true
				continue
			}
			if pc != ParseCaseValid {
				appendWarn("skipped undecodable %s (kept on disk, keeping DB rows): %v", pPath, pcErr)
				bundle.SkipPrivate[pu.Name()] = true
				continue
			}
			sum := sha256.Sum256(rawP)
			digestParts = append(digestParts, "priv:"+pu.Name()+":"+hex.EncodeToString(sum[:]))
			bundle.Sources = append(bundle.Sources, catalogFileSource{
				File:          ef,
				ForcePrivate:  true,
				OwnerOverride: pu.Name(),
			})
		}
	}

	bundle.Digest = strings.Join(digestParts, ";")
	return bundle, nil
}

// readLegacyFileFromDisk loads <archDir>/legacy.json, quarantining Case 1
// unparseable files and returning preserve=true on Case 1 or Case 2 failures.
func readLegacyFileFromDisk(dataDir, archDir string, warnings *[]string) (LegacyFile, bool) {
	legPath := filepath.Join(archDir, "legacy.json")
	rawLeg, err := os.ReadFile(legPath)
	if err != nil {
		return LegacyFile{}, false
	}
	var leg LegacyFile
	pc, pcErr := ParseCatalogJSON(rawLeg, &leg)
	if pc == ParseCaseUnparseable {
		_, _ = QuarantineFile(dataDir, legPath)
		if warnings != nil {
			*warnings = append(*warnings, fmt.Sprintf("quarantined unparseable legacy.json in %s: %v", archDir, pcErr))
		}
		return LegacyFile{}, true
	}
	if pc != ParseCaseValid {
		if warnings != nil {
			*warnings = append(*warnings, fmt.Sprintf("skipped undecodable legacy.json in %s (kept on disk): %v", archDir, pcErr))
		}
		return LegacyFile{}, true
	}
	return leg, false
}

// discoverAndParseEntryCandidates scans exact bucket/<YYYY>/<date>_<id>/ depths,
// parses each entry.json using ParseEntryForIndex, quarantines Case 1 unparseable
// files, skips Case 2 entries lacking identity, and groups candidates by entry ID.
func discoverAndParseEntryCandidates(
	dataDir, archDir string,
	warnReadOnly bool,
	warnings *[]string,
	tempCleaned *int,
) (map[string][]entryCandidate, []string) {
	candidateDirs := DiscoverEntryDirs(archDir, warnings, tempCleaned)
	byID := map[string][]entryCandidate{}
	var orderedIDs []string
	for _, entryDir := range candidateDirs {
		manifestPath := filepath.Join(entryDir, "entry.json")
		rawM, err := os.ReadFile(manifestPath)
		if err != nil {
			if warnings != nil {
				*warnings = append(*warnings, fmt.Sprintf("skipped unreadable entry %s: %v", entryDir, err))
			}
			continue
		}
		parsed := ParseEntryForIndex(rawM)
		if parsed.Case == ParseCaseUnparseable {
			_, _ = QuarantineFile(dataDir, manifestPath)
			if warnings != nil {
				*warnings = append(*warnings, fmt.Sprintf("quarantined unparseable entry %s: %s", manifestPath, parsed.warnText()))
			}
			continue
		}
		if parsed.Case == ParseCaseNoIdentity {
			if warnings != nil {
				*warnings = append(*warnings, fmt.Sprintf("skipped entry lacking usable identity %s: %s", manifestPath, parsed.warnText()))
			}
			continue
		}
		if warnReadOnly && len(parsed.Warnings) > 0 && warnings != nil {
			*warnings = append(*warnings, fmt.Sprintf("indexed read-only entry %s: %s", manifestPath, parsed.warnText()))
		}
		if _, seen := byID[parsed.Manifest.ID]; !seen {
			orderedIDs = append(orderedIDs, parsed.Manifest.ID)
		}
		byID[parsed.Manifest.ID] = append(byID[parsed.Manifest.ID], entryCandidate{
			dir:    entryDir,
			parsed: parsed,
			raw:    rawM,
		})
	}
	return byID, orderedIDs
}

// readEntryStateForIndex loads <entryDir>/entry.state.json, quarantining Case 1
// unparseable files and warning while keeping Case 2 undecodable files on disk.
func readEntryStateForIndex(dataDir, entryDir string, warnings *[]string) EntryState {
	var st EntryState
	statePath := filepath.Join(entryDir, "entry.state.json")
	rawSt, err := os.ReadFile(statePath)
	if err != nil {
		return st
	}
	parsedSt, stCase, stErr := ParseEntryStateForIndex(rawSt)
	if stCase == ParseCaseUnparseable {
		_, _ = QuarantineFile(dataDir, statePath)
		if warnings != nil {
			*warnings = append(*warnings, fmt.Sprintf("quarantined unparseable entry.state.json %s: %v", statePath, stErr))
		}
		return EntryState{}
	}
	if stCase != ParseCaseValid {
		if warnings != nil {
			*warnings = append(*warnings, fmt.Sprintf("undecodable entry.state.json %s (kept on disk): %v", statePath, stErr))
		}
		return parsedSt
	}
	return parsedSt
}

type normalizedCatalogEntity struct {
	Entity     EntityManifest
	Visibility string
	OwnerName  *string
}

// collectNormalizedCatalogEntities deduplicates entities by ID, applies private
// scope overrides, sorts deterministically by entity ID, resolves duplicate
// external_ids within each visibility/owner scope, and fills default Kind/CreatedUTC.
func collectNormalizedCatalogEntities(
	sources []catalogFileSource,
	archiveSlug string,
	warnDuplicate bool,
	nowStr string,
	warnings *[]string,
) []normalizedCatalogEntity {
	var out []normalizedCatalogEntity
	seenIDs := map[string]bool{}
	for _, src := range sources {
		for _, ent := range src.File.Entities {
			if seenIDs[ent.ID] || ent.ID == "" {
				if warnDuplicate && warnings != nil {
					*warnings = append(*warnings, fmt.Sprintf("skipped duplicate entity %s in %s", ent.ID, archiveSlug))
				}
				continue
			}
			vis := ent.Visibility
			if vis == "" {
				vis = "archive"
			}
			ownerName := ent.OwnerUsername
			if src.ForcePrivate {
				vis = "private"
				owner := src.OwnerOverride
				ownerName = &owner
			}
			seenIDs[ent.ID] = true
			out = append(out, normalizedCatalogEntity{
				Entity:     ent,
				Visibility: vis,
				OwnerName:  ownerName,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Entity.ID < out[j].Entity.ID
	})

	seenExternalIDs := map[string]string{}
	for i := range out {
		ent := &out[i].Entity
		if ent.ExternalID != nil && *ent.ExternalID != "" {
			var extKey string
			if out[i].Visibility == "archive" {
				extKey = "archive:" + *ent.ExternalID
			} else {
				extKey = "private:" + deref(out[i].OwnerName) + ":" + *ent.ExternalID
			}
			if winnerID, dup := seenExternalIDs[extKey]; dup {
				if warnings != nil {
					*warnings = append(*warnings, fmt.Sprintf("nulled duplicate entity external_id %q on %s (kept on %s)", *ent.ExternalID, ent.ID, winnerID))
				}
				ent.ExternalID = nil
			} else {
				seenExternalIDs[extKey] = ent.ID
			}
		}
		if ent.CreatedUTC == "" {
			ent.CreatedUTC = nowStr
		}
		if ent.Kind == "" {
			ent.Kind = "person"
		}
	}
	return out
}

type normalizedCatalogEvent struct {
	Event      SharedEventManifest
	Visibility string
	OwnerName  *string
}

func collectNormalizedCatalogEvents(
	sources []catalogFileSource,
	archiveSlug string,
	warnDuplicate bool,
	warnings *[]string,
) []normalizedCatalogEvent {
	var out []normalizedCatalogEvent
	seenIDs := map[string]bool{}
	for _, src := range sources {
		for _, ev := range src.File.SharedEvents {
			if seenIDs[ev.ID] || ev.ID == "" {
				if warnDuplicate && warnings != nil {
					*warnings = append(*warnings, fmt.Sprintf("skipped duplicate shared_event %s in %s", ev.ID, archiveSlug))
				}
				continue
			}
			seenIDs[ev.ID] = true
			vis := ev.Visibility
			if vis == "" {
				vis = "archive"
			}
			ownerName := ev.OwnerUsername
			if src.ForcePrivate {
				vis = "private"
				owner := src.OwnerOverride
				ownerName = &owner
			}
			out = append(out, normalizedCatalogEvent{
				Event:      ev,
				Visibility: vis,
				OwnerName:  ownerName,
			})
		}
	}
	return out
}

func insertCatalogEntityLinksTx(
	ctx context.Context,
	tx *sql.Tx,
	archiveID string,
	sources []catalogFileSource,
	validEntityIDs map[string]bool,
	userIDs map[string]string,
	warnDangling bool,
	warnings *[]string,
) {
	seenLinkIDs := map[string]bool{}
	for _, src := range sources {
		for _, el := range src.File.EntityLinks {
			if seenLinkIDs[el.ID] || el.ID == "" {
				continue
			}
			seenLinkIDs[el.ID] = true
			if !validEntityIDs[el.FromEntityID] || !validEntityIDs[el.ToEntityID] {
				if warnDangling && warnings != nil {
					*warnings = append(*warnings, fmt.Sprintf("skipped dangling entity_link %s", el.ID))
				}
				continue
			}
			linkVis := "archive"
			var linkOwnerUID *string
			if src.ForcePrivate {
				linkVis = "private"
				if uid := userIDs[src.OwnerOverride]; uid != "" {
					linkOwnerUID = &uid
				}
			}
			if spErr := withSavepoint(ctx, tx, "sp_entity_link", func() error {
				_, e := tx.ExecContext(ctx,
					`INSERT INTO entity_links (id, archive_id, from_entity_id, to_entity_id, relation, start_date, end_date, notes, visibility, owner_user_id)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					el.ID, archiveID, el.FromEntityID, el.ToEntityID, el.Relation, el.StartDate, el.EndDate, el.Notes, linkVis, linkOwnerUID,
				)
				return e
			}); spErr != nil && warnings != nil {
				*warnings = append(*warnings, fmt.Sprintf("skipped entity_link %s: %v", el.ID, spErr))
			}
		}
	}
}

func insertCatalogSameAsTx(
	ctx context.Context,
	tx *sql.Tx,
	sources []catalogFileSource,
	validEntityIDs map[string]bool,
	warnDangling bool,
	warnings *[]string,
) {
	for _, src := range sources {
		for _, sa := range src.File.SameAs {
			if !validEntityIDs[sa.EntityID] || !validEntityIDs[sa.SameAsEntityID] || sa.EntityID == sa.SameAsEntityID {
				if warnDangling && warnings != nil {
					*warnings = append(*warnings, fmt.Sprintf("skipped dangling entity_same_as (%s, %s)", sa.EntityID, sa.SameAsEntityID))
				}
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
			}); spErr != nil && warnings != nil {
				*warnings = append(*warnings, fmt.Sprintf("skipped entity_same_as (%s, %s): %v", e1, e2, spErr))
			}
		}
	}
}

// resolveEntryExternalID enforces per-owner uniqueness across live entries while
// preserving external_id on soft-deleted entries.
func resolveEntryExternalID(
	seen map[string]string,
	ownerKey, entryID string,
	externalID *string,
	isDeleted bool,
) (*string, string) {
	if externalID == nil || *externalID == "" {
		return nil, ""
	}
	extVal := *externalID
	if isDeleted {
		return &extVal, ""
	}
	extKey := ownerKey + "\x00" + extVal
	if winnerID, dup := seen[extKey]; dup {
		return nil, winnerID
	}
	seen[extKey] = entryID
	return &extVal, ""
}
