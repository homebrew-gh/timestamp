package export

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/config"
)

func strPtrExp(s string) *string { return &s }

func setupExportArchive(t *testing.T) (string, string, string) {
	t.Helper()
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	archID := uuid.Must(uuid.NewV7()).String()
	archDir, err := archive.InitArchive(dataDir, archive.ArchiveManifest{
		ID:                  archID,
		Slug:                "family",
		Title:               "Family Archive",
		Kind:                "family",
		WorldContextEnabled: true,
		CreatedUTC:          "2026-01-01T00:00:00Z",
		Members: []archive.ArchiveMember{
			{Username: "sam", Role: "owner"},
			{Username: "alex", Role: "contributor"},
		},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}
	return dataDir, archDir, archID
}

func TestExportFolder_ManifestHashesEncryptedPrivateAndFutureLocked(t *testing.T) {
	dataDir, archDir, archID := setupExportArchive(t)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	// Add archive-wide entities.json and private/alex/entities.json.
	archEnts := archive.EntitiesFile{
		Entities: []archive.EntityManifest{{
			ID: uuid.Must(uuid.NewV7()).String(), Kind: "person", Visibility: "archive",
			Name: "Grandma", CreatedUTC: "2026-01-01T00:00:00Z",
		}},
		EntityLinks:  []archive.EntityLinkManifest{},
		SameAs:       []archive.EntitySameAsPair{},
		SharedEvents: []archive.SharedEventManifest{},
	}
	rawAE, _ := archive.MarshalCanonical(archEnts)
	_ = archive.WriteFileAtomic(filepath.Join(archDir, "entities.json"), rawAE, 0o644)

	alexPrivEnts := archive.EntitiesFile{
		Entities: []archive.EntityManifest{{
			ID: uuid.Must(uuid.NewV7()).String(), Kind: "person", Visibility: "private",
			OwnerUsername: strPtrExp("alex"), Name: "Alex Buddy", CreatedUTC: "2026-01-01T00:00:00Z",
		}},
		EntityLinks:  []archive.EntityLinkManifest{},
		SameAs:       []archive.EntitySameAsPair{},
		SharedEvents: []archive.SharedEventManifest{},
	}
	rawAPE, _ := archive.MarshalCanonical(alexPrivEnts)
	_ = archive.WriteFileAtomic(filepath.Join(archDir, "private", "alex", "entities.json"), rawAPE, 0o644)

	// 1. Unlocked family entry by Sam + world snapshot for that date.
	_, _, err := archive.WriteNewEntry(archDir, archive.EntryManifest{
		ID:            uuid.Must(uuid.NewV7()).String(),
		ArchiveID:     archID,
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "family",
		Times: archive.TimesInfo{
			RecordedUTC:      "2026-05-01T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        archive.DateAbout{DateSort: "2026-05-01", DateStart: "2026-05-01", DateEnd: "2026-05-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: archive.RevisionInfo{CreatedUTC: "2026-05-01T10:00:00Z", CreatedByUsername: "sam"},
		Title:    strPtrExp("Unlocked Family"),
	}, archive.EntryState{})
	if err != nil {
		t.Fatalf("write unlocked family: %v", err)
	}
	_ = archive.WriteFileAtomic(filepath.Join(archDir, "world", "2026", "2026-05-01.json"), []byte(`{"date":"2026-05-01"}`), 0o644)

	// 2. Alex's future-locked entry inside family/ (MUST be skipped by Sam's owner export).
	_, _, err = archive.WriteNewEntry(archDir, archive.EntryManifest{
		ID:            uuid.Must(uuid.NewV7()).String(),
		ArchiveID:     archID,
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "alex",
		Visibility:    "family",
		Unlock:        archive.UnlockInfo{AtUTC: strPtrExp("2099-01-01T00:00:00Z")},
		Times: archive.TimesInfo{
			RecordedUTC:      "2026-05-02T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        archive.DateAbout{DateSort: "2026-05-02", DateStart: "2026-05-02", DateEnd: "2026-05-02", Precision: "exact", Timezone: "UTC"},
		},
		Revision: archive.RevisionInfo{CreatedUTC: "2026-05-02T10:00:00Z", CreatedByUsername: "alex"},
		Title:    strPtrExp("Alex Future Letter"),
	}, archive.EntryState{})
	if err != nil {
		t.Fatalf("write alex future-locked: %v", err)
	}

	// 3. Sam's encrypted private entry with payload.json.age + attachment.age.
	encDir, _, err := archive.WriteNewEntry(archDir, archive.EntryManifest{
		ID:            uuid.Must(uuid.NewV7()).String(),
		ArchiveID:     archID,
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "private",
		Encryption:    &archive.EncryptionInfo{Mode: "age-scrypt-v1", PayloadRelpath: "payload.json.age"},
		Times: archive.TimesInfo{
			RecordedUTC:      "2026-05-03T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        archive.DateAbout{DateSort: "2026-05-03", DateStart: "2026-05-03", DateEnd: "2026-05-03", Precision: "exact", Timezone: "UTC"},
		},
		Revision: archive.RevisionInfo{CreatedUTC: "2026-05-03T10:00:00Z", CreatedByUsername: "sam"},
	}, archive.EntryState{})
	if err != nil {
		t.Fatalf("write sam encrypted: %v", err)
	}
	_ = os.WriteFile(filepath.Join(encDir, "payload.json.age"), []byte("age-encrypted-payload"), 0o644)
	_ = os.WriteFile(filepath.Join(encDir, "photo.age"), []byte("age-encrypted-photo"), 0o644)

	// 4. Alex's private entry.
	_, _, err = archive.WriteNewEntry(archDir, archive.EntryManifest{
		ID:            uuid.Must(uuid.NewV7()).String(),
		ArchiveID:     archID,
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "alex",
		Visibility:    "private",
		Times: archive.TimesInfo{
			RecordedUTC:      "2026-05-04T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        archive.DateAbout{DateSort: "2026-05-04", DateStart: "2026-05-04", DateEnd: "2026-05-04", Precision: "exact", Timezone: "UTC"},
		},
		Revision: archive.RevisionInfo{CreatedUTC: "2026-05-04T10:00:00Z", CreatedByUsername: "alex"},
		Title:    strPtrExp("Alex Private"),
	}, archive.EntryState{})
	if err != nil {
		t.Fatalf("write alex private: %v", err)
	}

	// Owner Sam exports with IncludeOwnPrivate=true:
	// - Relative ExportDir under archives/family/exports/...
	// - EntryCount == 2 (Sam's unlocked family + Sam's encrypted private; skipped Alex's future-locked AND Alex's private)
	// - payload.json.age and photo.age copied
	// - export.manifest.json exists with valid SHA-256 hashes for all files
	resSam, err := ExportFolder(context.Background(), dataDir, nil, "family", "sam", true, Options{
		IncludeOwnPrivate: true,
		Now:               now,
	})
	if err != nil {
		t.Fatalf("ExportFolder(sam): %v", err)
	}
	if filepath.IsAbs(resSam.ExportDir) || !strings.HasPrefix(resSam.ExportDir, "archives/family/exports/") {
		t.Fatalf("unexpected sam ExportDir: %q", resSam.ExportDir)
	}
	if resSam.EntryCount != 2 || resSam.WorldDayCount != 1 {
		t.Fatalf("expected 2 entries and 1 world day for sam export, got %+v", resSam)
	}
	absSamExp := filepath.Join(dataDir, filepath.FromSlash(resSam.ExportDir))

	rawMan, err := os.ReadFile(filepath.Join(absSamExp, "export.manifest.json"))
	if err != nil {
		t.Fatalf("missing export.manifest.json: %v", err)
	}
	var man ExportManifest
	if err := json.Unmarshal(rawMan, &man); err != nil {
		t.Fatalf("parse export.manifest.json: %v", err)
	}
	if len(man.Files) == 0 {
		t.Fatalf("expected non-empty file hash list in export.manifest.json")
	}
	var sawPayloadAge, sawPhotoAge bool
	for _, f := range man.Files {
		fp := filepath.Join(absSamExp, filepath.FromSlash(f.Path))
		gotSHA, err := archive.SHA256File(fp)
		if err != nil {
			t.Fatalf("missing file listed in manifest %s: %v", f.Path, err)
		}
		if gotSHA != f.SHA256 {
			t.Fatalf("hash mismatch on %s: got %s want %s", f.Path, gotSHA, f.SHA256)
		}
		if strings.HasSuffix(f.Path, "/payload.json.age") {
			sawPayloadAge = true
		}
		if strings.HasSuffix(f.Path, "/photo.age") {
			sawPhotoAge = true
		}
	}
	if !sawPayloadAge || !sawPhotoAge {
		t.Fatalf("expected payload.json.age (%v) and photo.age (%v) in export", sawPayloadAge, sawPhotoAge)
	}

	// Non-owner Alex private export:
	// - Lands under archives/family/private/alex/exports/... (NOT shared exports/)
	// - Includes archive-wide entities.json AND private/alex/entities.json
	// - Contains only Alex's private entry (1)
	resAlex, err := ExportFolder(context.Background(), dataDir, nil, "family", "alex", false, Options{
		IncludeOwnPrivate: true,
		Now:               now,
	})
	if err != nil {
		t.Fatalf("ExportFolder(alex): %v", err)
	}
	if !strings.HasPrefix(resAlex.ExportDir, "archives/family/exports/private/alex/") {
		t.Fatalf("expected private export under exports/private/alex/, got %q", resAlex.ExportDir)
	}
	if resAlex.EntryCount != 1 {
		t.Fatalf("expected 1 entry in alex private export, got %+v", resAlex)
	}
	absAlexExp := filepath.Join(dataDir, filepath.FromSlash(resAlex.ExportDir))
	if _, err := os.Stat(filepath.Join(absAlexExp, "entities.json")); err != nil {
		t.Fatalf("private export missing archive-wide entities.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(absAlexExp, "private", "alex", "entities.json")); err != nil {
		t.Fatalf("private export missing private/alex/entities.json: %v", err)
	}
}

func TestExportFolder_FailureLeavesNoPartialDir(t *testing.T) {
	dataDir, archDir, archID := setupExportArchive(t)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	// Entry referencing a missing local media file is skipped and recorded in
	// export.manifest.json without aborting the archive export (R3-N14), leaving
	// zero temporary staging directories behind.
	medID := uuid.Must(uuid.NewV7()).String()
	rel := "media/" + medID + "/missing.jpg"
	brokenDir, _, err := archive.WriteNewEntry(archDir, archive.EntryManifest{
		ID:            uuid.Must(uuid.NewV7()).String(),
		ArchiveID:     archID,
		Type:          "photo",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "family",
		Times: archive.TimesInfo{
			RecordedUTC:      "2026-06-01T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        archive.DateAbout{DateSort: "2026-06-01", DateStart: "2026-06-01", DateEnd: "2026-06-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: archive.RevisionInfo{CreatedUTC: "2026-06-01T10:00:00Z", CreatedByUsername: "sam"},
		Media: []archive.MediaManifest{{
			ID:              medID,
			Role:            "primary",
			Origin:          "local",
			Mime:            "image/jpeg",
			SHA256:          strings.Repeat("a", 64),
			OriginalRelpath: &rel,
		}},
	}, archive.EntryState{})
	if err != nil {
		t.Fatalf("write broken media entry: %v", err)
	}

	res, err := ExportFolder(context.Background(), dataDir, nil, "family", "sam", true, Options{Now: now})
	if err != nil {
		t.Fatalf("expected export to skip missing local media cleanly (R3-N14), got error: %v", err)
	}
	if res.EntryCount != 0 {
		t.Fatalf("expected 0 exported entries when only broken entry existed, got %d", res.EntryCount)
	}
	manRaw, err := os.ReadFile(filepath.Join(dataDir, filepath.FromSlash(res.ExportDir), "export.manifest.json"))
	if err != nil {
		t.Fatalf("read export.manifest.json: %v", err)
	}
	var man ExportManifest
	if err := json.Unmarshal(manRaw, &man); err != nil {
		t.Fatalf("unmarshal export.manifest.json: %v", err)
	}
	if len(man.Skipped) != 1 || !strings.Contains(man.Skipped[0].Reason, "missing local media") {
		t.Fatalf("expected 1 skipped missing-media entry in manifest, got %+v", man.Skipped)
	}
	_ = brokenDir
	entries, _ := os.ReadDir(filepath.Join(archDir, "exports"))
	for _, de := range entries {
		if strings.HasPrefix(de.Name(), ".export-") {
			t.Fatalf("staging folder left behind: %s", de.Name())
		}
	}

	// Verify an archive-level fatal failure (e.g. non-regular directory replacing entities.json) leaves no new staging dir.
	_ = os.RemoveAll(filepath.Join(archDir, "entities.json"))
	if err := os.MkdirAll(filepath.Join(archDir, "entities.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportFolder(context.Background(), dataDir, nil, "family", "sam", true, Options{Now: now}); err == nil {
		t.Fatalf("expected fatal copy error on directory entities.json")
	}
	entriesAfter, _ := os.ReadDir(filepath.Join(archDir, "exports"))
	for _, de := range entriesAfter {
		if strings.HasPrefix(de.Name(), ".export-") {
			t.Fatalf("failed export left staging folder behind: %s", de.Name())
		}
	}
}
