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
	ErrConflict = errors.New("revision conflict")
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid manifest")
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

	archiveDir := filepath.Join(dataDir, "archives", m.Slug)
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

	bucket, err := VisibilityBucketDir(archiveDir, m.Visibility, m.OwnerUsername)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	year := entryYear(m.Times.DateAbout.DateSort)
	entryDir := filepath.Join(bucket, year, EntryFolderName(m.Times.DateAbout.DateSort, m.ID))
	if err := os.MkdirAll(filepath.Join(entryDir, "revisions"), 0o755); err != nil {
		return "", "", fmt.Errorf("create entry dir: %w", err)
	}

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

	return entryDir, manifestSHA, nil
}

// ReviseEntry performs a crash-safe revision of an existing entry following
// SCHEMA.md §2:
//  1. Write entry.json.tmp-<rand> with version+1 & prev_sha256, fsync.
//  2. Archive current entry.json (and .ots if present) into revisions/, fsync.
//  3. Atomically rename entry.json.tmp-<rand> over entry.json, sync dir.
//  4. Update entry.state.json for the new revision.
func ReviseEntry(entryDir string, next EntryManifest, expectedRevision int) (string, error) {
	curPath := filepath.Join(entryDir, "entry.json")
	curBytes, err := os.ReadFile(curPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", ErrNotFound, curPath)
		}
		return "", fmt.Errorf("read current entry.json: %w", err)
	}
	var cur EntryManifest
	if err := json.Unmarshal(curBytes, &cur); err != nil {
		return "", fmt.Errorf("parse current entry.json: %w", err)
	}
	if cur.Revision.Version != expectedRevision {
		return "", fmt.Errorf("%w: expected revision %d, current is %d", ErrConflict, expectedRevision, cur.Revision.Version)
	}

	curSHA := SHA256Bytes(curBytes)
	normalizeEntryManifest(&next)
	next.SchemaVersion = cur.SchemaVersion
	if next.SchemaVersion == 0 {
		next.SchemaVersion = 1
	}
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

	nextBytes, err := MarshalCanonical(next)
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

	// Step 3: Rename temporary file over entry.json.
	if err := os.Rename(tmpPath, curPath); err != nil {
		return "", fmt.Errorf("rename new entry.json: %w", err)
	}
	cleanupTmp = false
	syncDir(entryDir)

	// Step 4: Update derived entry.state.json.
	statePath := filepath.Join(entryDir, "entry.state.json")
	var st EntryState
	if rawSt, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(rawSt, &st)
	}
	normalizeEntryState(&st, next.ID, next.Revision.Version, nextSHA)
	st.OTS.Status = "pending"
	st.OTS.ProofRelpath = nil
	st.OTS.BTCBlock = nil
	st.OTS.VerifiedUTC = nil
	rawState, err := MarshalCanonical(st)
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
	bucket, err := VisibilityBucketDir(archiveDir, newVisibility, ownerUsername)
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
	year := entryYear(m.Times.DateAbout.DateSort)
	destParent := filepath.Join(bucket, year)
	if err := os.MkdirAll(destParent, 0o755); err != nil {
		return "", fmt.Errorf("mkdir destination bucket %s: %w", destParent, err)
	}
	destDir := filepath.Join(destParent, filepath.Base(entryDir))
	if filepath.Clean(entryDir) == filepath.Clean(destDir) {
		return destDir, nil
	}
	if err := os.Rename(entryDir, destDir); err != nil {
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
	var src EntryManifest
	if err := json.Unmarshal(srcBytes, &src); err != nil {
		return "", EntryManifest{}, "", fmt.Errorf("parse source entry.json: %w", err)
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

	if copied.AuthorEntityID != nil && !opts.AllowedEntityIDs[*copied.AuthorEntityID] {
		copied.AuthorEntityID = nil
	}
	filteredEntities := make([]string, 0, len(src.EntityIDs))
	for _, eid := range src.EntityIDs {
		if opts.AllowedEntityIDs[eid] {
			filteredEntities = append(filteredEntities, eid)
		}
	}
	copied.EntityIDs = filteredEntities

	if !opts.KeepSharedEvent {
		copied.SharedEventID = nil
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
	copied.Links = filteredLinks

	// Assign fresh media IDs so SQLite media_assets.id primary keys never collide.
	bucket, err := VisibilityBucketDir(archiveDir, copied.Visibility, copied.OwnerUsername)
	if err != nil {
		return "", EntryManifest{}, "", err
	}
	year := entryYear(copied.Times.DateAbout.DateSort)
	destDir := filepath.Join(bucket, year, EntryFolderName(copied.Times.DateAbout.DateSort, copied.ID))
	if err := os.MkdirAll(filepath.Join(destDir, "revisions"), 0o755); err != nil {
		return "", EntryManifest{}, "", err
	}

	var srcState EntryState
	if rawSt, err := os.ReadFile(filepath.Join(srcDir, "entry.state.json")); err == nil {
		_ = json.Unmarshal(rawSt, &srcState)
	}
	destState := EntryState{
		EntryID:     copied.ID,
		ForRevision: 1,
		Media:       map[string]MediaState{},
		WorldPins:   []WorldPin{},
	}

	newMedia := make([]MediaManifest, 0, len(src.Media))
	newCorrections := map[string]string{}
	for _, m := range src.Media {
		mUUID, err := uuid.NewV7()
		if err != nil {
			return "", EntryManifest{}, "", err
		}
		newMID := mUUID.String()
		if corr, ok := src.TranscriptCorrections[m.ID]; ok {
			newCorrections[newMID] = corr
		}

		nm := m
		nm.ID = newMID
		if m.Origin == "local" && m.OriginalRelpath != nil {
			srcOrig := filepath.Join(srcDir, filepath.FromSlash(*m.OriginalRelpath))
			baseName := filepath.Base(srcOrig)
			rel := filepath.ToSlash(filepath.Join("media", newMID, baseName))
			destOrig := filepath.Join(destDir, filepath.FromSlash(rel))
			if err := LinkOrCopy(srcOrig, destOrig); err != nil {
				return "", EntryManifest{}, "", fmt.Errorf("copy/link media %s: %w", m.ID, err)
			}
			nm.OriginalRelpath = &rel
		}
		newMedia = append(newMedia, nm)

		if oldSt, ok := srcState.Media[m.ID]; ok {
			destState.Media[newMID] = MediaState{
				Transcript: oldSt.Transcript,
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
	rawCopied, err := MarshalCanonical(copied)
	if err != nil {
		return "", EntryManifest{}, "", err
	}
	copiedSHA := SHA256Bytes(rawCopied)
	if err := WriteFileAtomic(filepath.Join(destDir, "entry.json"), rawCopied, 0o644); err != nil {
		return "", EntryManifest{}, "", err
	}

	normalizeEntryState(&destState, copied.ID, 1, copiedSHA)
	rawState, err := MarshalCanonical(destState)
	if err != nil {
		return "", EntryManifest{}, "", err
	}
	if err := WriteFileAtomic(filepath.Join(destDir, "entry.state.json"), rawState, 0o644); err != nil {
		return "", EntryManifest{}, "", err
	}

	return destDir, copied, copiedSHA, nil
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

// Unused import guard for crypto/sha256 in case future helpers move here.
var _ = sha256.Size
