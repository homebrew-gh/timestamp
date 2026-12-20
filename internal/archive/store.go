package archive

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	ErrConflict           = errors.New("revision conflict")
	ErrNotFound           = errors.New("not found")
	ErrInvalid            = errors.New("invalid manifest")
	ErrUnsupportedVersion = errors.New("unsupported schema version")
	ErrReadOnlyEntry      = errors.New("read-only: written by a newer or unknown format")
	ErrReadOnlyCatalog    = errors.New("read-only catalog")
)

const archiveReadmeText = `# TimeStamp Archive (Plain-Folder Format v0.1)

This folder is a self-describing TimeStamp archive designed to be readable
without TimeStamp software decades from now.

- archive.json        Archive metadata, members, and enabled world adapters
- entities.json       Archive-wide people, organizations, places, projects, and shared events
- legacy.json         Legacy steward rules and release requests
- family/<year>/      Entries shared with the family (or public)
- private/<user>/     Private entries and private entities belonging to one person
- legacy/<user>/      After-death entries awaiting steward release
- world/<year>/       Saved "The World That Day" snapshots (only on days with entries)
- exports/            Self-contained archive and GEDCOM exports

Inside each entry folder:
- entry.json          Canonical, OpenTimestamps-stamped record (never rewritten once sealed)
- entry.json.ots      Detached OpenTimestamps proof (verify with standard 'ots verify')
- entry.state.json    Derived transcripts, proxies, proof status, and headline pins
- revisions/          Previous entry.json versions and their .ots proofs
- media/<id>/         Original recordings/photos (hashed into entry.json) and captions
`

// InitArchive creates a new archive directory tree on disk and writes
// archive.json, empty entities.json and legacy.json, and README.md.
func InitArchive(dataDir string, m ArchiveManifest) (string, error) {
	if strings.TrimSpace(m.Slug) == "" {
		return "", fmt.Errorf("%w: archive slug is required", ErrInvalid)
	}
	if strings.ContainsAny(m.Slug, `/\`) || m.Slug == "." || m.Slug == ".." || strings.Contains(m.Slug, "..") {
		return "", fmt.Errorf("%w: unsafe archive slug %q", ErrInvalid, m.Slug)
	}
	if m.ID == "" {
		u, err := uuid.NewV7()
		if err != nil {
			return "", err
		}
		m.ID = u.String()
	}
	if m.Kind == "" {
		m.Kind = "family"
	}
	if m.CreatedUTC == "" {
		m.CreatedUTC = time.Now().UTC().Format(time.RFC3339)
	}
	if m.Members == nil {
		m.Members = []ArchiveMember{}
	}
	if m.WorldAdapters == nil {
		m.WorldAdapters = []WorldAdapterManifest{}
	}

	absDataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	archiveDir, err := SafeJoinInside(filepath.Join(absDataDir, "archives"), m.Slug)
	if err != nil {
		return "", fmt.Errorf("%w: unsafe archive slug %q", ErrInvalid, m.Slug)
	}
	for _, sub := range []string{"family", "private", "legacy", "world", "exports"} {
		if err := os.MkdirAll(filepath.Join(archiveDir, sub), 0o755); err != nil {
			return "", fmt.Errorf("create archive subdir %s: %w", sub, err)
		}
	}

	rawArchive, err := MarshalCanonical(m)
	if err != nil {
		return "", err
	}
	if err := WriteFileAtomic(filepath.Join(archiveDir, "archive.json"), rawArchive, 0o644); err != nil {
		return "", err
	}

	emptyEntities := EntitiesFile{
		Entities:     []EntityManifest{},
		EntityLinks:  []EntityLinkManifest{},
		SameAs:       []EntitySameAsPair{},
		SharedEvents: []SharedEventManifest{},
	}
	rawEntities, err := MarshalCanonical(emptyEntities)
	if err != nil {
		return "", err
	}
	if err := WriteFileAtomic(filepath.Join(archiveDir, "entities.json"), rawEntities, 0o644); err != nil {
		return "", err
	}

	emptyLegacy := LegacyFile{
		Configs:  []LegacyConfigManifest{},
		Requests: []LegacyRequestManifest{},
	}
	rawLegacy, err := MarshalCanonical(emptyLegacy)
	if err != nil {
		return "", err
	}
	if err := WriteFileAtomic(filepath.Join(archiveDir, "legacy.json"), rawLegacy, 0o644); err != nil {
		return "", err
	}

	if err := WriteFileAtomic(filepath.Join(archiveDir, "README.md"), []byte(archiveReadmeText), 0o644); err != nil {
		return "", err
	}
	return archiveDir, nil
}

// WriteNewEntry writes version 1 of a new entry atomically into its visibility
// bucket under archiveDir and creates matching entry.state.json.
func WriteNewEntry(archiveDir string, m EntryManifest, st EntryState) (string, string, error) {
	normalizeEntryManifest(&m)
	if err := validateEntryBasics(&m); err != nil {
		return "", "", err
	}
	if err := ValidateEntryManifest(&m); err != nil {
		return "", "", err
	}
	if m.ID == "" {
		u, err := uuid.NewV7()
		if err != nil {
			return "", "", err
		}
		m.ID = u.String()
	}
	m.SchemaVersion = 1
	m.Revision.Version = 1
	m.Revision.PrevSHA256 = nil
	if m.Revision.CreatedUTC == "" {
		m.Revision.CreatedUTC = time.Now().UTC().Format(time.RFC3339)
	}
	if m.Times.RecordedUTC == "" {
		m.Times.RecordedUTC = m.Revision.CreatedUTC
	}

	absArchiveDir, err := filepath.Abs(archiveDir)
	if err != nil {
		return "", "", err
	}
	bucket, err := VisibilityBucketDir(absArchiveDir, m.Visibility, m.OwnerUsername)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	year := entryYear(m.Times.DateAbout.DateSort)
	entryDir, err := SafeJoinInside(bucket, filepath.Join(year, EntryFolderName(m.Times.DateAbout.DateSort, m.ID)))
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Join(entryDir, "revisions"), 0o755); err != nil {
		return "", "", fmt.Errorf("create entry dir: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = RemoveEntryDirAndEmptyYear(entryDir)
		}
	}()

	rawManifest, err := MarshalCanonical(m)
	if err != nil {
		return "", "", err
	}
	manifestSHA := SHA256Bytes(rawManifest)
	if err := WriteFileAtomic(filepath.Join(entryDir, "entry.json"), rawManifest, 0o644); err != nil {
		return "", "", err
	}

	normalizeEntryState(&st, m.ID, 1, manifestSHA)
	rawState, err := MarshalCanonical(st)
	if err != nil {
		return "", "", err
	}
	if err := WriteFileAtomic(filepath.Join(entryDir, "entry.state.json"), rawState, 0o644); err != nil {
		return "", "", err
	}

	committed = true
	return entryDir, manifestSHA, nil
}

// ReviseEntry performs a crash-safe revision of an existing entry following
// SCHEMA.md §2:
//  1. Write entry.json.tmp-<rand> with version+1 & prev_sha256, fsync.
//  2. Archive current entry.json (and .ots if present) into revisions/, fsync.
//  3. Atomically rename entry.json.tmp-<rand> over entry.json, sync dir.
//  4. Update entry.state.json for the new revision.
func ReviseEntry(entryDir string, next EntryManifest, expectedRevision int) (string, error) {
	return reviseEntryWithBaseRaw(entryDir, nil, next, expectedRevision)
}

func reviseEntryWithBaseRaw(entryDir string, baseRawOverride map[string]any, next EntryManifest, expectedRevision int) (string, error) {
	curPath := filepath.Join(entryDir, "entry.json")
	curBytes, err := os.ReadFile(curPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", ErrNotFound, curPath)
		}
		return "", fmt.Errorf("read current entry.json: %w", err)
	}

	var curRaw map[string]any
	if err := DecodeJSONUseNumber(curBytes, &curRaw); err != nil {
		return "", fmt.Errorf("parse current raw entry.json: %w", err)
	}
	parsedCur := ParseEntryForIndex(curBytes)
	if parsedCur.Case == ParseCaseUnparseable || parsedCur.Case == ParseCaseNoIdentity {
		return "", fmt.Errorf("%w: unreadable entry.json", ErrInvalid)
	}
	if parsedCur.ReadOnly {
		return "", ErrReadOnlyEntry
	}
	var cur EntryManifest
	if err := DecodeJSONUseNumber(curBytes, &cur); err != nil {
		return "", ErrReadOnlyEntry
	}
	if cur.SchemaVersion > MaxSupportedSchemaVersion || cur.SchemaVersion < 1 {
		return "", ErrReadOnlyEntry
	}
	if cur.Revision.Version != expectedRevision {
		return "", fmt.Errorf("%w: expected revision %d, current is %d", ErrConflict, expectedRevision, cur.Revision.Version)
	}

	curSHA := SHA256Bytes(curBytes)
	normalizeEntryManifest(&next)
	next.SchemaVersion = cur.SchemaVersion
	next.ID = cur.ID
	next.ArchiveID = cur.ArchiveID
	next.OwnerUsername = cur.OwnerUsername
	next.Revision.Version = cur.Revision.Version + 1
	next.Revision.PrevSHA256 = &curSHA
	if next.Revision.CreatedUTC == "" {
		next.Revision.CreatedUTC = time.Now().UTC().Format(time.RFC3339)
	}
	if err := validateEntryBasics(&next); err != nil {
		return "", err
	}
	if err := ValidateEntryManifestForRevise(&next, cur.Media); err != nil {
		return "", err
	}

	// Rule 9: merge next over baseRaw using UseNumber so unknown top-level/nested
	// fields and exact 64-bit integer precision in extensions are preserved.
	statePath := filepath.Join(entryDir, "entry.state.json")
	st, curStateRaw, err := readEntryStateForMutation(statePath)
	if err != nil {
		return "", err
	}
	mergeBase := curRaw
	if baseRawOverride != nil {
		mergeBase = baseRawOverride
	}
	nextBytes, err := mergeEntryManifestPreservingUnknown(mergeBase, next)
	if err != nil {
		return "", err
	}
	nextSHA := SHA256Bytes(nextBytes)

	// Step 1: Write new manifest to temp file and flush.
	tmpPath, tmpFile, err := createTempInDir(entryDir, "entry.json", 0o644)
	if err != nil {
		return "", err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.Write(nextBytes); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("write %s: %w", tmpPath, err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("fsync %s: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("close %s: %w", tmpPath, err)
	}

	// Step 2: Copy current entry.json (and .ots) into revisions/ and flush.
	revDir := filepath.Join(entryDir, "revisions")
	if err := os.MkdirAll(revDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir revisions: %w", err)
	}
	revStamp := formatRevisionTimestamp(cur.Revision.CreatedUTC)
	revBase := fmt.Sprintf("v%d_%s.json", cur.Revision.Version, revStamp)
	if err := WriteFileAtomic(filepath.Join(revDir, revBase), curBytes, 0o644); err != nil {
		return "", fmt.Errorf("archive revision %s: %w", revBase, err)
	}
	otsPath := filepath.Join(entryDir, "entry.json.ots")
	if _, err := os.Stat(otsPath); err == nil {
		revOTS := filepath.Join(revDir, revBase+".ots")
		if err := CopyFileAtomic(otsPath, revOTS, 0o644); err != nil {
			return "", fmt.Errorf("archive revision ots: %w", err)
		}
	}

	// Step 3: Rename temporary file over entry.json, then drop superseded root proof.
	if err := os.Rename(tmpPath, curPath); err != nil {
		return "", fmt.Errorf("rename new entry.json: %w", err)
	}
	cleanupTmp = false
	if err := os.Remove(otsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("remove superseded entry.json.ots: %w", err)
	}
	syncDir(entryDir)

	// Step 4: Update derived entry.state.json.
	normalizeEntryState(&st, next.ID, next.Revision.Version, nextSHA)
	st.OTS.Status = "none"
	st.OTS.ProofRelpath = nil
	st.OTS.BTCBlock = nil
	st.OTS.VerifiedUTC = nil
	rawState, err := mergeEntryStatePreservingUnknown(curStateRaw, st)
	if err != nil {
		return "", err
	}
	if err := WriteFileAtomic(statePath, rawState, 0o644); err != nil {
		return "", fmt.Errorf("update entry.state.json: %w", err)
	}

	return nextSHA, nil
}

// MoveEntryForVisibility moves an entry folder on the same filesystem to match
// its manifest visibility bucket.
func MoveEntryForVisibility(archiveDir, entryDir, newVisibility, ownerUsername string) (string, error) {
	absArchiveDir, err := filepath.Abs(archiveDir)
	if err != nil {
		return "", err
	}
	bucket, err := VisibilityBucketDir(absArchiveDir, newVisibility, ownerUsername)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	raw, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
	if err != nil {
		return "", err
	}
	var m EntryManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", err
	}
	if err := ValidateDateYYYYMMDD(m.Times.DateAbout.DateSort); err != nil {
		return "", err
	}
	if err := ValidateUUID(m.ID); err != nil {
		return "", err
	}
	year := entryYear(m.Times.DateAbout.DateSort)
	destDir, err := SafeJoinInside(bucket, filepath.Join(year, EntryFolderName(m.Times.DateAbout.DateSort, m.ID)))
	if err != nil {
		return "", err
	}
	destParent := filepath.Dir(destDir)
	if err := os.MkdirAll(destParent, 0o755); err != nil {
		return "", fmt.Errorf("mkdir destination bucket %s: %w", destParent, err)
	}
	if filepath.Clean(entryDir) == filepath.Clean(destDir) {
		return destDir, nil
	}
	if err := os.Rename(entryDir, destDir); err != nil {
		_ = os.Remove(destParent)
		return "", fmt.Errorf("move entry folder %s -> %s: %w", entryDir, destDir, err)
	}
	syncDir(destParent)
	return destDir, nil
}

// ShareOptions controls what metadata is preserved when widening visibility
// via a sealed copy (SCHEMA.md §2, Sharing).
type ShareOptions struct {
	TargetVisibility     string
	AllowedEntityIDs     map[string]bool
	KeepSharedEvent      bool
	AllowedTimeStampRefs map[string]bool
	AllowedExternalRefs  map[string]bool
	CreatedByUsername    string
	CreatedUTC           string
}

func filterSharedMetadata(src EntryManifest, opts ShareOptions) (*string, []string, *string, []RecordLink) {
	authorEnt := src.AuthorEntityID
	if authorEnt != nil && !opts.AllowedEntityIDs[*authorEnt] {
		authorEnt = nil
	}
	filteredEntities := make([]string, 0, len(src.EntityIDs))
	for _, eid := range src.EntityIDs {
		if opts.AllowedEntityIDs[eid] {
			filteredEntities = append(filteredEntities, eid)
		}
	}
	var sharedEv *string
	if opts.KeepSharedEvent {
		sharedEv = src.SharedEventID
	}
	filteredLinks := make([]RecordLink, 0, len(src.Links))
	for _, ln := range src.Links {
		if strings.HasPrefix(ln.Ref, "timestamp:") {
			if opts.AllowedTimeStampRefs[ln.Ref] {
				filteredLinks = append(filteredLinks, ln)
			}
			continue
		}
		if opts.AllowedExternalRefs[ln.Ref] {
			filteredLinks = append(filteredLinks, ln)
		}
	}
	return authorEnt, filteredEntities, sharedEv, filteredLinks
}

// ShareEntryCopy creates a sealed copy of srcDir inside the wider visibility
// bucket, hard-linking media files, stripping private entities/events/links,
// and leaving srcDir and its draft/revision history untouched.
func ShareEntryCopy(archiveDir, srcDir string, opts ShareOptions) (string, EntryManifest, string, error) {
	if opts.TargetVisibility != "family" && opts.TargetVisibility != "public" {
		return "", EntryManifest{}, "", fmt.Errorf("%w: share target visibility must be family or public, got %q", ErrInvalid, opts.TargetVisibility)
	}
	srcBytes, err := os.ReadFile(filepath.Join(srcDir, "entry.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", EntryManifest{}, "", fmt.Errorf("%w: %s", ErrNotFound, srcDir)
		}
		return "", EntryManifest{}, "", err
	}
	parsedSrc := ParseEntryForIndex(srcBytes)
	if parsedSrc.Case == ParseCaseUnparseable || parsedSrc.Case == ParseCaseNoIdentity {
		return "", EntryManifest{}, "", fmt.Errorf("%w: unreadable source entry.json", ErrInvalid)
	}
	if parsedSrc.ReadOnly {
		return "", EntryManifest{}, "", ErrReadOnlyEntry
	}
	var srcRaw map[string]any
	if err := DecodeJSONUseNumber(srcBytes, &srcRaw); err != nil {
		return "", EntryManifest{}, "", ErrReadOnlyEntry
	}
	var src EntryManifest
	if err := DecodeJSONUseNumber(srcBytes, &src); err != nil {
		return "", EntryManifest{}, "", ErrReadOnlyEntry
	}
	if src.Encryption != nil && src.Encryption.Mode != "none" {
		return "", EntryManifest{}, "", fmt.Errorf("%w: encrypted entries cannot be shared in Phase 1", ErrInvalid)
	}
	srcSHA := SHA256Bytes(srcBytes)

	newID, err := uuid.NewV7()
	if err != nil {
		return "", EntryManifest{}, "", err
	}
	createdUTC := opts.CreatedUTC
	if createdUTC == "" {
		createdUTC = time.Now().UTC().Format(time.RFC3339)
	}
	createdBy := opts.CreatedByUsername
	if createdBy == "" {
		createdBy = src.OwnerUsername
	}

	copied := src
	copied.ID = newID.String()
	copied.Revision = RevisionInfo{
		Version:           1,
		PrevSHA256:        nil,
		CreatedUTC:        createdUTC,
		CreatedByUsername: createdBy,
		DraftedBy:         nil,
	}
	copied.Visibility = opts.TargetVisibility
	copied.ExternalID = nil
	copied.SharedFrom = &SharedFrom{
		EntryID: src.ID,
		SHA256:  srcSHA,
	}
	copied.AuthorEntityID, copied.EntityIDs, copied.SharedEventID, copied.Links = filterSharedMetadata(src, opts)

	srcState, _, err := readEntryStateForMutation(filepath.Join(srcDir, "entry.state.json"))
	if err != nil {
		return "", EntryManifest{}, "", err
	}
	destState := EntryState{
		EntryID:     copied.ID,
		ForRevision: 1,
		Media:       map[string]MediaState{},
		WorldPins:   []WorldPin{},
	}

	// Build copied media metadata and validate local source paths BEFORE touching destDir (R4-S3).
	var plans []mediaCopyPlan
	var inheritedLegacy []MediaManifest
	newMedia := make([]MediaManifest, 0, len(src.Media))
	mediaNewIDs := make([]string, len(src.Media))
	mediaIDMap := make(map[string]string, len(src.Media))
	newCorrections := map[string]string{}

	bucket, err := VisibilityBucketDir(archiveDir, copied.Visibility, copied.OwnerUsername)
	if err != nil {
		return "", EntryManifest{}, "", err
	}
	if err := ValidateDateYYYYMMDD(copied.Times.DateAbout.DateSort); err != nil {
		return "", EntryManifest{}, "", err
	}
	year := entryYear(copied.Times.DateAbout.DateSort)
	destDir, err := SafeJoinInside(bucket, filepath.Join(year, EntryFolderName(copied.Times.DateAbout.DateSort, copied.ID)))
	if err != nil {
		return "", EntryManifest{}, "", err
	}

	for idx, m := range src.Media {
		mUUID, err := uuid.NewV7()
		if err != nil {
			return "", EntryManifest{}, "", err
		}
		newMID := mUUID.String()
		mediaNewIDs[idx] = newMID
		if m.ID != "" {
			mediaIDMap[m.ID] = newMID
		}
		if corr, ok := src.TranscriptCorrections[m.ID]; ok {
			newCorrections[newMID] = corr
		}

		nm := m
		nm.ID = newMID
		if m.Origin == "local" && m.OriginalRelpath != nil && strings.TrimSpace(*m.OriginalRelpath) != "" {
			srcOrig, err := SafeJoinInside(srcDir, *m.OriginalRelpath)
			if err != nil {
				return "", EntryManifest{}, "", err
			}
			if _, statErr := os.Stat(srcOrig); statErr != nil {
				return "", EntryManifest{}, "", fmt.Errorf("%w: missing local media %s", ErrInvalid, *m.OriginalRelpath)
			}
			baseName := filepath.Base(srcOrig)
			rel := filepath.ToSlash(filepath.Join("media", newMID, baseName))
			destOrig, err := SafeJoinInside(destDir, rel)
			if err != nil {
				return "", EntryManifest{}, "", err
			}
			plans = append(plans, mediaCopyPlan{srcOrig: srcOrig, destRel: rel, destOrig: destOrig})
			nm.OriginalRelpath = &rel
		}
		if (m.Origin == "immich" && (m.ExternalRef == nil || strings.TrimSpace(*m.ExternalRef) == "")) ||
			(m.Origin == "local" && (m.OriginalRelpath == nil || strings.TrimSpace(*m.OriginalRelpath) == "")) {
			inheritedLegacy = append(inheritedLegacy, nm)
		}
		newMedia = append(newMedia, nm)

		if oldSt, ok := srcState.Media[m.ID]; ok {
			tr, trPlans, trErr := prepareSharedMediaTranscript(srcDir, destDir, newMID, oldSt.Transcript, false, TranscriptState{})
			if trErr != nil {
				return "", EntryManifest{}, "", trErr
			}
			plans = append(plans, trPlans...)
			destState.Media[newMID] = MediaState{
				Transcript: tr,
			}
		}
	}
	copied.Media = newMedia
	if len(newCorrections) > 0 {
		copied.TranscriptCorrections = newCorrections
	} else {
		copied.TranscriptCorrections = nil
	}

	normalizeEntryManifest(&copied)
	if err := validateEntryBasics(&copied); err != nil {
		return "", EntryManifest{}, "", err
	}
	if err := ValidateEntryManifestForRevise(&copied, inheritedLegacy); err != nil {
		return "", EntryManifest{}, "", err
	}
	shareBaseRaw := buildShareBaseRaw(srcRaw, nil, mediaNewIDs, mediaIDMap)
	rawCopied, err := mergeEntryManifestPreservingUnknown(shareBaseRaw, copied)
	if err != nil {
		return "", EntryManifest{}, "", err
	}
	copiedSHA := SHA256Bytes(rawCopied)
	normalizeEntryState(&destState, copied.ID, 1, copiedSHA)
	rawState, err := MarshalCanonical(destState)
	if err != nil {
		return "", EntryManifest{}, "", err
	}

	// Only now create destDir; clean it up completely on ANY later failure.
	if err := os.MkdirAll(filepath.Join(destDir, "revisions"), 0o755); err != nil {
		return "", EntryManifest{}, "", err
	}
	committed := false
	defer func() {
		if !committed {
			_ = RemoveEntryDirAndEmptyYear(destDir)
		}
	}()

	for _, pl := range plans {
		if err := LinkOrCopy(pl.srcOrig, pl.destOrig); err != nil {
			return "", EntryManifest{}, "", fmt.Errorf("copy/link media %s: %w", pl.destRel, err)
		}
	}
	if err := WriteFileAtomic(filepath.Join(destDir, "entry.json"), rawCopied, 0o644); err != nil {
		return "", EntryManifest{}, "", err
	}
	if err := WriteFileAtomic(filepath.Join(destDir, "entry.state.json"), rawState, 0o644); err != nil {
		return "", EntryManifest{}, "", err
	}
	committed = true
	return destDir, copied, copiedSHA, nil
}

// ReviseSharedCopy updates an existing shared entry directory on disk with the latest
// sanitized snapshot from srcDir via ReviseEntry, returning an EntryDirSnapshot for DB rollback (R4-S12).
func ReviseSharedCopy(srcDir, sharedDir string, expectedSharedRev int, opts ShareOptions) (EntryManifest, string, *EntryDirSnapshot, error) {
	srcBytes, err := os.ReadFile(filepath.Join(srcDir, "entry.json"))
	if err != nil {
		return EntryManifest{}, "", nil, err
	}
	parsedSrc := ParseEntryForIndex(srcBytes)
	if parsedSrc.Case == ParseCaseUnparseable || parsedSrc.Case == ParseCaseNoIdentity {
		return EntryManifest{}, "", nil, fmt.Errorf("%w: unreadable source entry.json", ErrInvalid)
	}
	if parsedSrc.ReadOnly {
		return EntryManifest{}, "", nil, ErrReadOnlyEntry
	}
	var srcRaw map[string]any
	if err := DecodeJSONUseNumber(srcBytes, &srcRaw); err != nil {
		return EntryManifest{}, "", nil, ErrReadOnlyEntry
	}
	var src EntryManifest
	if err := DecodeJSONUseNumber(srcBytes, &src); err != nil {
		return EntryManifest{}, "", nil, ErrReadOnlyEntry
	}
	if src.Encryption != nil && src.Encryption.Mode != "none" {
		return EntryManifest{}, "", nil, fmt.Errorf("%w: encrypted entries cannot be shared in Phase 1", ErrInvalid)
	}
	srcSHA := SHA256Bytes(srcBytes)

	dstBytes, err := os.ReadFile(filepath.Join(sharedDir, "entry.json"))
	if err != nil {
		return EntryManifest{}, "", nil, err
	}
	parsedDst := ParseEntryForIndex(dstBytes)
	if parsedDst.Case == ParseCaseUnparseable || parsedDst.Case == ParseCaseNoIdentity {
		return EntryManifest{}, "", nil, fmt.Errorf("%w: unreadable shared entry.json", ErrInvalid)
	}
	if parsedDst.ReadOnly {
		return EntryManifest{}, "", nil, ErrReadOnlyEntry
	}
	var dstRaw map[string]any
	if err := DecodeJSONUseNumber(dstBytes, &dstRaw); err != nil {
		return EntryManifest{}, "", nil, ErrReadOnlyEntry
	}
	var next EntryManifest
	if err := DecodeJSONUseNumber(dstBytes, &next); err != nil {
		return EntryManifest{}, "", nil, ErrReadOnlyEntry
	}
	if next.Encryption != nil && next.Encryption.Mode != "none" {
		return EntryManifest{}, "", nil, fmt.Errorf("%w: cannot overwrite an encrypted shared copy", ErrInvalid)
	}
	if next.Revision.Version != expectedSharedRev {
		return EntryManifest{}, "", nil, fmt.Errorf("%w: expected revision %d, current is %d", ErrConflict, expectedSharedRev, next.Revision.Version)
	}

	createdUTC := opts.CreatedUTC
	if createdUTC == "" {
		createdUTC = time.Now().UTC().Format(time.RFC3339)
	}
	createdBy := opts.CreatedByUsername
	if createdBy == "" {
		createdBy = src.OwnerUsername
	}

	srcState, _, err := readEntryStateForMutation(filepath.Join(srcDir, "entry.state.json"))
	if err != nil {
		return EntryManifest{}, "", nil, err
	}
	dstState, dstStateRaw, err := readEntryStateForMutation(filepath.Join(sharedDir, "entry.state.json"))
	if err != nil {
		return EntryManifest{}, "", nil, err
	}
	if dstState.Media == nil {
		dstState.Media = map[string]MediaState{}
	}

	reuseByKey := map[string]MediaManifest{}
	for _, oldM := range next.Media {
		key := oldM.Origin + "|" + oldM.Role + "|" + oldM.SHA256
		if _, exists := reuseByKey[key]; !exists {
			reuseByKey[key] = oldM
		}
	}

	var linkPlans []mediaCopyPlan
	newMedia := make([]MediaManifest, 0, len(src.Media))
	mediaNewIDs := make([]string, len(src.Media))
	mediaIDMap := make(map[string]string, len(src.Media))
	newCorrections := map[string]string{}
	existingCorrections := next.TranscriptCorrections
	newDestMediaState := map[string]MediaState{}
	for idx, m := range src.Media {
		key := m.Origin + "|" + m.Role + "|" + m.SHA256
		newMID := ""
		if prev, ok := reuseByKey[key]; ok {
			newMID = prev.ID
			delete(reuseByKey, key)
		} else {
			mUUID, err := uuid.NewV7()
			if err != nil {
				return EntryManifest{}, "", nil, err
			}
			newMID = mUUID.String()
		}
		mediaNewIDs[idx] = newMID
		if m.ID != "" {
			mediaIDMap[m.ID] = newMID
		}
		// R4-P7: preserve member corrections already made on the family copy even when
		// the private source also has a correction for the same media item.
		if existingCorr, ok := existingCorrections[newMID]; ok {
			newCorrections[newMID] = existingCorr
		} else if corr, ok := src.TranscriptCorrections[m.ID]; ok {
			newCorrections[newMID] = corr
		}

		nm := m
		nm.ID = newMID
		if m.Origin == "local" && m.OriginalRelpath != nil && strings.TrimSpace(*m.OriginalRelpath) != "" {
			srcOrig, err := SafeJoinInside(srcDir, *m.OriginalRelpath)
			if err != nil {
				return EntryManifest{}, "", nil, err
			}
			baseName := filepath.Base(srcOrig)
			rel := filepath.ToSlash(filepath.Join("media", newMID, baseName))
			destOrig, err := SafeJoinInside(sharedDir, rel)
			if err != nil {
				return EntryManifest{}, "", nil, err
			}
			if _, stErr := os.Stat(destOrig); errors.Is(stErr, os.ErrNotExist) {
				linkPlans = append(linkPlans, mediaCopyPlan{srcOrig: srcOrig, destOrig: destOrig, destRel: rel})
			}
			nm.OriginalRelpath = &rel
		}
		newMedia = append(newMedia, nm)

		ms, hasExisting := dstState.Media[newMID]
		if oldSt, ok := srcState.Media[m.ID]; ok {
			tr, trPlans, trErr := prepareSharedMediaTranscript(srcDir, sharedDir, newMID, oldSt.Transcript, hasExisting, ms.Transcript)
			if trErr != nil {
				return EntryManifest{}, "", nil, trErr
			}
			linkPlans = append(linkPlans, trPlans...)
			ms.Transcript = tr
		}
		newDestMediaState[newMID] = ms
	}

	next.Media = newMedia
	if len(newCorrections) > 0 {
		next.TranscriptCorrections = newCorrections
	} else {
		next.TranscriptCorrections = nil
	}
	next.Type = src.Type
	next.Provenance = src.Provenance
	next.Times = src.Times
	next.Unlock = src.Unlock
	next.Title = src.Title
	next.Body = src.Body
	next.BodyFormat = src.BodyFormat
	next.HiddenFromAgents = src.HiddenFromAgents
	next.Caption = src.Caption
	next.Location = src.Location
	next.Tags = src.Tags
	next.Sources = src.Sources
	next.Extensions = src.Extensions
	next.SharedFrom = &SharedFrom{EntryID: src.ID, SHA256: srcSHA}
	next.AuthorEntityID, next.EntityIDs, next.SharedEventID, next.Links = filterSharedMetadata(src, opts)
	next.Revision.CreatedUTC = createdUTC
	next.Revision.CreatedByUsername = createdBy
	next.Revision.DraftedBy = nil

	snap, err := CaptureEntryDirSnapshot(sharedDir)
	if err != nil {
		return EntryManifest{}, "", nil, err
	}
	ok := false
	defer func() {
		if !ok {
			snap.Rollback(sharedDir, sharedDir)
		}
	}()

	for _, pl := range linkPlans {
		if err := LinkOrCopy(pl.srcOrig, pl.destOrig); err != nil {
			return EntryManifest{}, "", nil, fmt.Errorf("copy/link media %s: %w", pl.destRel, err)
		}
	}

	shareBaseRaw := buildShareBaseRaw(srcRaw, dstRaw, mediaNewIDs, mediaIDMap)
	newSHA, err := reviseEntryWithBaseRaw(sharedDir, shareBaseRaw, next, expectedSharedRev)
	if err != nil {
		return EntryManifest{}, "", nil, err
	}
	dstState.Media = newDestMediaState
	normalizeEntryState(&dstState, next.ID, expectedSharedRev+1, newSHA)
	dstState.OTS.Status = "none"
	dstState.OTS.ProofRelpath = nil
	dstState.OTS.BTCBlock = nil
	dstState.OTS.VerifiedUTC = nil
	stateBytes, mErr := mergeEntryStatePreservingUnknown(dstStateRaw, dstState)
	if mErr != nil {
		return EntryManifest{}, "", nil, mErr
	}
	if err := WriteFileAtomic(filepath.Join(sharedDir, "entry.state.json"), stateBytes, 0o644); err != nil {
		return EntryManifest{}, "", nil, err
	}
	rawOut, err := os.ReadFile(filepath.Join(sharedDir, "entry.json"))
	if err != nil {
		return EntryManifest{}, "", nil, err
	}
	_ = DecodeJSONUseNumber(rawOut, &next)
	ok = true
	return next, newSHA, snap, nil
}

func normalizeEntryManifest(m *EntryManifest) {
	if m.Tags == nil {
		m.Tags = []string{}
	}
	if m.EntityIDs == nil {
		m.EntityIDs = []string{}
	}
	if m.Links == nil {
		m.Links = []RecordLink{}
	}
	if m.Sources == nil {
		m.Sources = []SourceRef{}
	}
	if m.Media == nil {
		m.Media = []MediaManifest{}
	}
	if m.Extensions == nil {
		m.Extensions = map[string]any{}
	}
	if m.Provenance == "" {
		m.Provenance = "typed"
	}
	if m.Times.DateAbout.Precision == "" {
		m.Times.DateAbout.Precision = "exact"
	}
}

func normalizeEntryState(st *EntryState, entryID string, rev int, manifestSHA string) {
	st.EntryID = entryID
	st.ForRevision = rev
	if st.Media == nil {
		st.Media = map[string]MediaState{}
	}
	if st.WorldPins == nil {
		st.WorldPins = []WorldPin{}
	}
	if st.OTS.Status == "" {
		st.OTS.Status = "none"
	}
	st.OTS.StampedSHA256 = manifestSHA
}

func validateEntryBasics(m *EntryManifest) error {
	if m.ArchiveID == "" {
		return fmt.Errorf("%w: archive_id is required", ErrInvalid)
	}
	if strings.TrimSpace(m.OwnerUsername) == "" {
		return fmt.Errorf("%w: owner_username is required", ErrInvalid)
	}
	if m.Times.DateAbout.DateSort == "" || m.Times.DateAbout.DateStart == "" || m.Times.DateAbout.DateEnd == "" {
		return fmt.Errorf("%w: times.date_about dates are required", ErrInvalid)
	}
	return nil
}

func entryYear(dateSort string) string {
	if len(dateSort) >= 4 {
		return dateSort[:4]
	}
	return "0000"
}

func formatRevisionTimestamp(rfc3339 string) string {
	if t, err := time.Parse(time.RFC3339, rfc3339); err == nil {
		return t.UTC().Format("2006-01-02T150405Z")
	}
	return time.Now().UTC().Format("2006-01-02T150405Z")
}

// mergeEntryManifestPreservingUnknown encodes next on top of curRaw while
// retaining unknown top-level fields, unknown nested map keys (location, unlock,
// revision, times), unknown array-item fields (media, links, sources), and exact json.Number integers.
func mergeEntryManifestPreservingUnknown(curRaw map[string]any, next EntryManifest) ([]byte, error) {
	// body_format is a known field written only when set (SCHEMA §11.8): when
	// next has none, an old value in curRaw must not be carried over as if it
	// were unknown.
	// hidden_from_agents likewise (SCHEMA §12.5): written only as true.
	for key, unset := range map[string]bool{"body_format": next.BodyFormat == nil, "hidden_from_agents": len(next.HiddenFromAgents) == 0} {
		if !unset || curRaw == nil {
			continue
		}
		if _, has := curRaw[key]; has {
			trimmed := make(map[string]any, len(curRaw))
			for k, v := range curRaw {
				if k != key {
					trimmed[k] = v
				}
			}
			curRaw = trimmed
		}
	}
	return mergeStructOverRaw(
		curRaw,
		next,
		map[string]bool{"location": true, "unlock": true, "times": true, "revision": true, "shared_from": true, "encryption": true},
		map[string]bool{"extensions": true},
		map[string][]string{
			"media":   {"id"},
			"links":   {"ref+relation", "ref"},
			"sources": {"url", "citation"},
		},
	)
}

func cloneJSONValue(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			out[k] = cloneJSONValue(val)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, val := range tv {
			out[i] = cloneJSONValue(val)
		}
		return out
	default:
		return v
	}
}

func cloneJSONMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	cloned, _ := cloneJSONValue(m).(map[string]any)
	return cloned
}

// buildShareBaseRaw constructs the merge base map for ShareEntryCopy (dstRaw == nil)
// and ReviseSharedCopy (dstRaw != nil), carrying unknown fields and exact json.Number
// formatting across shares while remapping media IDs and keeping shared-only fields isolated.
func buildShareBaseRaw(srcRaw, dstRaw map[string]any, mediaNewIDs []string, mediaIDMap map[string]string) map[string]any {
	remappedMedia := remapMediaSliceRaw(srcRaw["media"], mediaNewIDs, mediaIDMap)
	if dstRaw == nil {
		base := cloneJSONMap(srcRaw)
		if base == nil {
			return nil
		}
		delete(base, "revision")
		delete(base, "external_id")
		delete(base, "encryption")
		if remappedMedia != nil {
			base["media"] = remappedMedia
		}
		return base
	}

	base := cloneJSONMap(dstRaw)
	if base == nil {
		base = map[string]any{}
	}
	skipCopy := map[string]bool{
		"id": true, "archive_id": true, "visibility": true, "owner_username": true,
		"revision": true, "external_id": true, "shared_from": true,
		"author_entity_id": true, "shared_event_id": true,
		"encryption": true, "transcript_corrections": true,
	}
	for k, v := range srcRaw {
		if skipCopy[k] {
			continue
		}
		switch k {
		case "times", "location", "unlock":
			oldSub, _ := base[k].(map[string]any)
			srcSub, okSrc := v.(map[string]any)
			if okSrc && oldSub != nil {
				base[k] = mergeMapPreservingUnknown(oldSub, cloneJSONMap(srcSub))
			} else {
				base[k] = cloneJSONValue(v)
			}
		case "extensions":
			base[k] = cloneJSONValue(v)
		case "media":
			dstMedia, _ := base["media"].([]any)
			if len(dstMedia) > 0 && len(remappedMedia) > 0 {
				base["media"] = mergeArrayByKeyPreservingUnknown(dstMedia, remappedMedia, []string{"id"})
			} else if remappedMedia != nil {
				base["media"] = remappedMedia
			}
		case "links":
			dstArr, _ := base[k].([]any)
			srcArr, _ := cloneJSONValue(v).([]any)
			if len(dstArr) > 0 && len(srcArr) > 0 {
				base[k] = mergeArrayByKeyPreservingUnknown(dstArr, srcArr, []string{"ref+relation", "ref"})
			} else {
				base[k] = srcArr
			}
		case "sources":
			dstArr, _ := base[k].([]any)
			srcArr, _ := cloneJSONValue(v).([]any)
			if len(dstArr) > 0 && len(srcArr) > 0 {
				base[k] = mergeArrayByKeyPreservingUnknown(dstArr, srcArr, []string{"url", "citation"})
			} else {
				base[k] = srcArr
			}
		default:
			base[k] = cloneJSONValue(v)
		}
	}
	return base
}

func remapMediaSliceRaw(rawMedia any, mediaNewIDs []string, mediaIDMap map[string]string) []any {
	items, ok := rawMedia.([]any)
	if !ok {
		return nil
	}
	out := make([]any, len(items))
	for i, item := range items {
		m, okM := item.(map[string]any)
		if !okM {
			out[i] = cloneJSONValue(item)
			continue
		}
		cloned := cloneJSONMap(m)
		newID := ""
		if oldID, okID := cloned["id"].(string); okID {
			newID = mediaIDMap[oldID]
		}
		if newID == "" && i < len(mediaNewIDs) {
			newID = mediaNewIDs[i]
		}
		if newID != "" {
			cloned["id"] = newID
		}
		out[i] = cloned
	}
	return out
}

type nestedArrayMergeSpec struct {
	exactNumKeys  map[string]bool
	arrayItemKeys map[string][]string
}

func mergeStructOverRaw(
	curRaw map[string]any,
	nextStruct any,
	nestedMergeKeys map[string]bool,
	exactNumKeys map[string]bool,
	arrayItemKeys map[string][]string,
) ([]byte, error) {
	return mergeStructOverRawWithNested(curRaw, nextStruct, nestedMergeKeys, exactNumKeys, arrayItemKeys, nil)
}

func mergeStructOverRawWithNested(
	curRaw map[string]any,
	nextStruct any,
	nestedMergeKeys map[string]bool,
	exactNumKeys map[string]bool,
	arrayItemKeys map[string][]string,
	nestedArraySpecs map[string]nestedArrayMergeSpec,
) ([]byte, error) {
	nextRawBytes, err := MarshalCanonical(nextStruct)
	if err != nil {
		return nil, err
	}
	var nextMap map[string]any
	if err := DecodeJSONUseNumber(nextRawBytes, &nextMap); err != nil {
		return nil, err
	}
	if curRaw == nil {
		return nextRawBytes, nil
	}

	merged := make(map[string]any, len(curRaw)+len(nextMap))
	for k, v := range curRaw {
		merged[k] = v
	}
	for k, newVal := range nextMap {
		if nestedMergeKeys[k] {
			oldSub, okOld := curRaw[k].(map[string]any)
			newSub, okNew := newVal.(map[string]any)
			if okOld && okNew {
				merged[k] = mergeMapPreservingUnknown(oldSub, newSub)
				continue
			}
		}
		if exactNumKeys[k] {
			oldExt, okOld := curRaw[k].(map[string]any)
			newExt, okNew := newVal.(map[string]any)
			if okOld && okNew {
				merged[k] = preserveExactNumbers(oldExt, newExt)
				continue
			}
		}
		if keys, isArr := arrayItemKeys[k]; isArr {
			oldArr, okOld := curRaw[k].([]any)
			newArr, okNew := newVal.([]any)
			if okOld && okNew {
				var nested *nestedArrayMergeSpec
				if spec, ok := nestedArraySpecs[k]; ok {
					nested = &spec
				}
				merged[k] = mergeArrayByKeyPreservingUnknownWithNested(oldArr, newArr, keys, nested)
				continue
			}
		}
		merged[k] = newVal
	}
	return MarshalCanonical(merged)
}

func compositeArrayKey(m map[string]any, keySpec string) (string, bool) {
	if !strings.Contains(keySpec, "+") {
		val, exists := m[keySpec]
		if !exists || val == nil {
			return "", false
		}
		return fmt.Sprintf("%s=%v", keySpec, val), true
	}
	parts := strings.Split(keySpec, "+")
	vals := make([]string, len(parts))
	for i, p := range parts {
		v, exists := m[p]
		if !exists || v == nil {
			return "", false
		}
		vals[i] = fmt.Sprint(v)
	}
	return keySpec + "=" + strings.Join(vals, "|"), true
}

func mergeArrayByKeyPreservingUnknown(oldArr, newArr []any, idKeys []string) []any {
	return mergeArrayByKeyPreservingUnknownWithNested(oldArr, newArr, idKeys, nil)
}

func mergeArrayByKeyPreservingUnknownWithNested(oldArr, newArr []any, idKeys []string, nested *nestedArrayMergeSpec) []any {
	byKey := map[string]map[string]any{}
	for _, item := range oldArr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		for _, k := range idKeys {
			if ck, ok := compositeArrayKey(m, k); ok {
				byKey[ck] = m
				break
			}
		}
	}
	out := make([]any, len(newArr))
	for i, item := range newArr {
		newItem, ok := item.(map[string]any)
		if !ok {
			out[i] = item
			continue
		}
		var matched map[string]any
		for _, k := range idKeys {
			if ck, ok := compositeArrayKey(newItem, k); ok {
				if m, found := byKey[ck]; found {
					matched = m
					break
				}
			}
		}
		if matched == nil && len(oldArr) == len(newArr) {
			if m, okOld := oldArr[i].(map[string]any); okOld && len(idKeys) == 0 {
				matched = m
			}
		}
		if matched != nil {
			mergedItem := mergeMapPreservingUnknown(matched, newItem)
			if nested != nil {
				for nk := range nested.exactNumKeys {
					oldExt, okOld := matched[nk].(map[string]any)
					newExt, okNew := newItem[nk].(map[string]any)
					if okOld && okNew {
						mergedItem[nk] = preserveExactNumbers(oldExt, newExt)
					}
				}
				for ak, keys := range nested.arrayItemKeys {
					oldSub, okOld := matched[ak].([]any)
					newSub, okNew := newItem[ak].([]any)
					if okOld && okNew {
						mergedItem[ak] = mergeArrayByKeyPreservingUnknown(oldSub, newSub, keys)
					}
				}
			}
			out[i] = mergedItem
		} else {
			out[i] = newItem
		}
	}
	return out
}

func mergeMapPreservingUnknown(oldM, newM map[string]any) map[string]any {
	out := make(map[string]any, len(oldM)+len(newM))
	for k, v := range oldM {
		out[k] = v
	}
	for k, newV := range newM {
		oldSub, okOld := oldM[k].(map[string]any)
		newSub, okNew := newV.(map[string]any)
		if okOld && okNew {
			out[k] = mergeMapPreservingUnknown(oldSub, newSub)
		} else {
			out[k] = newV
		}
	}
	return out
}

func preserveExactNumbers(oldM, newM map[string]any) map[string]any {
	out := make(map[string]any, len(newM))
	for k, newV := range newM {
		oldNum, okOld := oldM[k].(json.Number)
		newNum, okNew := newV.(json.Number)
		if okOld && okNew {
			if fOld, err1 := oldNum.Float64(); err1 == nil {
				if fNew, err2 := newNum.Float64(); err2 == nil && fOld == fNew {
					out[k] = oldNum
					continue
				}
			}
		}
		oldSub, okOS := oldM[k].(map[string]any)
		newSub, okNS := newV.(map[string]any)
		if okOS && okNS {
			out[k] = preserveExactNumbers(oldSub, newSub)
		} else {
			out[k] = newV
		}
	}
	return out
}

// mergeEntryStatePreservingUnknown writes next entry.state.json over curRaw while
// retaining unknown fields at top-level and nested media/ots/world_pins maps.
func mergeEntryStatePreservingUnknown(curRaw map[string]any, next EntryState) ([]byte, error) {
	nextRawBytes, err := MarshalCanonical(next)
	if err != nil {
		return nil, err
	}
	if len(curRaw) == 0 {
		return nextRawBytes, nil
	}
	var nextMap map[string]any
	if err := DecodeJSONUseNumber(nextRawBytes, &nextMap); err != nil {
		return nil, err
	}
	merged := make(map[string]any, len(curRaw)+len(nextMap))
	for k, v := range curRaw {
		merged[k] = v
	}
	for k, newVal := range nextMap {
		switch k {
		case "ots":
			if oldSub, okOld := curRaw[k].(map[string]any); okOld {
				if newSub, okNew := newVal.(map[string]any); okNew {
					merged[k] = mergeMapPreservingUnknown(oldSub, newSub)
					continue
				}
			}
		case "world_pins":
			if oldArr, okOld := curRaw[k].([]any); okOld {
				if newArr, okNew := newVal.([]any); okNew {
					merged[k] = mergeArrayByKeyPreservingUnknown(oldArr, newArr, []string{"world_item_id"})
					continue
				}
			}
		case "media":
			if oldMedia, okOld := curRaw[k].(map[string]any); okOld {
				if newMedia, okNew := newVal.(map[string]any); okNew {
					mergedMedia := make(map[string]any, len(newMedia))
					for mid, nmVal := range newMedia {
						oldM, okOM := oldMedia[mid].(map[string]any)
						newM, okNM := nmVal.(map[string]any)
						if okOM && okNM {
							mm := mergeMapPreservingUnknown(oldM, newM)
							if stItem, exists := next.Media[mid]; exists {
								if stItem.Probe == nil {
									delete(mm, "probe")
								}
								if trMap, okTr := mm["transcript"].(map[string]any); okTr {
									if stItem.Transcript.Text == nil {
										delete(trMap, "text")
									}
									if stItem.Transcript.Language == nil {
										delete(trMap, "language")
									}
									if stItem.Transcript.SuppliedByUsername == nil {
										delete(trMap, "supplied_by_username")
									}
									if stItem.Transcript.SuppliedUTC == nil {
										delete(trMap, "supplied_utc")
									}
								}
							}
							mergedMedia[mid] = mm
						} else {
							mergedMedia[mid] = nmVal
						}
					}
					merged[k] = mergedMedia
					continue
				}
			}
		}
		merged[k] = newVal
	}
	if next.DeletedUTC == nil {
		delete(merged, "deleted_utc")
	}
	if next.AllowRemoteTranscription == nil {
		delete(merged, "allow_remote_transcription")
	}
	return MarshalCanonical(merged)
}

type mediaCopyPlan struct {
	srcOrig  string
	destRel  string
	destOrig string
}

func readEntryStateForMutation(statePath string) (EntryState, map[string]any, error) {
	raw, err := os.ReadFile(statePath)
	if errors.Is(err, os.ErrNotExist) {
		return EntryState{}, nil, nil
	}
	if err != nil {
		return EntryState{}, nil, fmt.Errorf("read entry.state.json: %w", err)
	}
	var curRaw map[string]any
	if err := DecodeJSONUseNumber(raw, &curRaw); err != nil {
		return EntryState{}, nil, fmt.Errorf("decode entry.state.json: %w", err)
	}
	var st EntryState
	if err := DecodeJSONUseNumber(raw, &st); err != nil {
		return EntryState{}, nil, fmt.Errorf("decode entry.state.json: %w", err)
	}
	return st, curRaw, nil
}

func prepareSharedMediaTranscript(
	srcDir, destDir, newMID string,
	srcTr TranscriptState,
	hasExisting bool,
	existingTr TranscriptState,
) (TranscriptState, []mediaCopyPlan, error) {
	if srcTr.Status != "ready" {
		if hasExisting && existingTr.Status == "ready" {
			return existingTr, nil, nil
		}
		return TranscriptState{Status: "none"}, nil, nil
	}
	out := TranscriptState{
		Status:      "ready",
		Model:       srcTr.Model,
		Text:        srcTr.Text,
		SuppliedUTC: srcTr.SuppliedUTC,
	}
	var plans []mediaCopyPlan
	copyRel := func(srcRelPtr *string) (*string, error) {
		if srcRelPtr == nil || strings.TrimSpace(*srcRelPtr) == "" {
			return nil, nil
		}
		srcAbs, err := SafeJoinInside(srcDir, *srcRelPtr)
		if err != nil {
			return nil, nil
		}
		if _, err := os.Stat(srcAbs); err != nil {
			return nil, nil
		}
		rel := filepath.ToSlash(filepath.Join("media", newMID, filepath.Base(srcAbs)))
		destAbs, err := SafeJoinInside(destDir, rel)
		if err != nil {
			return nil, err
		}
		plans = append(plans, mediaCopyPlan{srcOrig: srcAbs, destRel: rel, destOrig: destAbs})
		return &rel, nil
	}
	var err error
	if out.WordsRelpath, err = copyRel(srcTr.WordsRelpath); err != nil {
		return TranscriptState{}, nil, err
	}
	if out.VTTRelpath, err = copyRel(srcTr.VTTRelpath); err != nil {
		return TranscriptState{}, nil, err
	}
	return out, plans, nil
}

// UpdateEntryStateAtomic serializes read-modify-write updates on entry.state.json
// using locker so concurrent pin or soft-delete writes cannot clobber each other.
func UpdateEntryStateAtomic(locker *EntryLocker, entryDir, entryID string, mutate func(*EntryState) error) error {
	if locker != nil {
		defer locker.Lock(entryID)()
	}
	statePath := filepath.Join(entryDir, "entry.state.json")
	st, curRaw, err := readEntryStateForMutation(statePath)
	if err != nil {
		return err
	}
	if err := mutate(&st); err != nil {
		return err
	}
	normalizeEntryState(&st, entryID, st.ForRevision, st.OTS.StampedSHA256)
	rawOut, err := mergeEntryStatePreservingUnknown(curRaw, st)
	if err != nil {
		return err
	}
	return WriteFileAtomic(statePath, rawOut, 0o644)
}

// Unused import guard for crypto/sha256 in case future helpers move here.
var _ = sha256.Size
