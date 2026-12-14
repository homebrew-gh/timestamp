package archive

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

func TestRereviewC4_TrashFolderRecoveryOnReconcileWhenRowExists(t *testing.T) {
	dataDir := t.TempDir()
	_ = config.EnsureLayout(dataDir)
	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	archID := uuid.Must(uuid.NewV7()).String()
	archDir, _ := InitArchive(dataDir, ArchiveManifest{
		ID: archID, Slug: "family", Title: "Family", Kind: "family", CreatedUTC: "2026-01-01T00:00:00Z",
		Members: []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	entryID := uuid.Must(uuid.NewV7()).String()
	entryDir, _, err := WriteNewEntry(archDir, EntryManifest{
		ID: entryID, ArchiveID: archID, Type: "text", Provenance: "typed", OwnerUsername: "sam", Visibility: "family",
		Times: TimesInfo{
			RecordedUTC: "2026-02-01T10:00:00Z", RecordedTimezone: "UTC",
			DateAbout: DateAbout{DateSort: "2026-02-01", DateStart: "2026-02-01", DateEnd: "2026-02-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: RevisionInfo{CreatedUTC: "2026-02-01T10:00:00Z", CreatedByUsername: "sam"},
		Title:    strPtrDur("Saved before crash"),
	}, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry: %v", err)
	}
	_, _ = Reindex(context.Background(), dataDir, sqlDB)

	// Simulate crash right after os.Rename(entryDir, .trash-<id>) and BEFORE DB tx.Commit()!
	trashDir := filepath.Join(filepath.Dir(entryDir), ".trash-"+entryID)
	if err := os.Rename(entryDir, trashDir); err != nil {
		t.Fatalf("rename to trash: %v", err)
	}

	if _, err := ReconcileStartup(context.Background(), dataDir, sqlDB, NewEntryLocker()); err != nil {
		t.Fatalf("ReconcileStartup: %v", err)
	}

	// Folder MUST be renamed back (not deleted while DB row still exists!).
	if _, err := os.Stat(filepath.Join(entryDir, "entry.json")); err != nil {
		t.Fatalf("expected uncommitted .trash folder restored back to %s: %v", entryDir, err)
	}
}

func TestRereviewC6_UnknownFieldsPreservedInArrayItemsEntitiesAndArchive(t *testing.T) {
	dataDir := t.TempDir()
	_ = config.EnsureLayout(dataDir)
	archID := uuid.Must(uuid.NewV7()).String()
	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID: archID, Slug: "family", Title: "Family", Kind: "family", CreatedUTC: "2026-01-01T00:00:00Z",
		Members: []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}

	// 1. Add unknown fields to archive.json (top-level and member item) -> UpdateArchiveMemberOnDisk must keep them!
	archPath := filepath.Join(archDir, "archive.json")
	archRaw, _ := os.ReadFile(archPath)
	var archObj map[string]any
	_ = DecodeJSONUseNumber(archRaw, &archObj)
	archObj["future_archive_flag"] = "keep-me"
	mems := archObj["members"].([]any)
	mems[0].(map[string]any)["future_member_note"] = "original-owner"
	bArch, _ := MarshalCanonical(archObj)
	_ = WriteFileAtomic(archPath, bArch, 0o644)

	if err := UpdateArchiveMemberOnDisk(NewEntryLocker(), archDir, "alex", "contributor"); err != nil {
		t.Fatalf("UpdateArchiveMemberOnDisk: %v", err)
	}
	archRaw2, _ := os.ReadFile(archPath)
	var archObj2 map[string]any
	_ = DecodeJSONUseNumber(archRaw2, &archObj2)
	if archObj2["future_archive_flag"] != "keep-me" {
		t.Fatalf("archive.json dropped unknown top-level field: %+v", archObj2)
	}
	if archObj2["members"].([]any)[0].(map[string]any)["future_member_note"] != "original-owner" {
		t.Fatalf("archive.json dropped unknown member array-item field: %+v", archObj2["members"])
	}

	// 2. Add unknown fields to entities.json (top-level and entity item) -> AddEntityOnDisk must keep them!
	ent1ID := uuid.Must(uuid.NewV7()).String()
	entPath := filepath.Join(archDir, "entities.json")
	entSeed, _ := MarshalCanonical(map[string]any{
		"future_catalog_meta": "v2",
		"entities": []any{map[string]any{
			"id": ent1ID, "kind": "person", "visibility": "archive", "name": "Sam",
			"created_utc": "2026-01-01T00:00:00Z", "future_entity_ext": "keep-entity-key",
		}},
		"entity_links":   []any{},
		"entity_same_as": []any{},
		"shared_events":  []any{},
	})
	_ = WriteFileAtomic(entPath, entSeed, 0o644)

	ent2ID := uuid.Must(uuid.NewV7()).String()
	if err := AddEntityOnDisk(NewEntryLocker(), archDir, EntityManifest{
		ID: ent2ID, Kind: "person", Visibility: "archive", Name: "Grace", CreatedUTC: "2026-01-02T00:00:00Z",
	}); err != nil {
		t.Fatalf("AddEntityOnDisk: %v", err)
	}
	entRaw2, _ := os.ReadFile(entPath)
	var entObj2 map[string]any
	_ = DecodeJSONUseNumber(entRaw2, &entObj2)
	if entObj2["future_catalog_meta"] != "v2" {
		t.Fatalf("entities.json dropped top-level unknown field: %+v", entObj2)
	}
	if entObj2["entities"].([]any)[0].(map[string]any)["future_entity_ext"] != "keep-entity-key" {
		t.Fatalf("entities.json dropped unknown entity item field: %+v", entObj2["entities"])
	}

	// 3. Unknown fields inside entry.json array items (media, links, sources) survive ReviseEntry!
	entryID := uuid.Must(uuid.NewV7()).String()
	medID := uuid.Must(uuid.NewV7()).String()
	entryDir, _, err := WriteNewEntry(archDir, EntryManifest{
		ID: entryID, ArchiveID: archID, Type: "photo", Provenance: "typed", OwnerUsername: "sam", Visibility: "family",
		Times: TimesInfo{
			RecordedUTC: "2026-02-01T10:00:00Z", RecordedTimezone: "UTC",
			DateAbout: DateAbout{DateSort: "2026-02-01", DateStart: "2026-02-01", DateEnd: "2026-02-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: RevisionInfo{CreatedUTC: "2026-02-01T10:00:00Z", CreatedByUsername: "sam"},
		Links:    []RecordLink{{Ref: "timestamp:entry:" + entryID, Relation: "related"}},
		Sources:  []SourceRef{{Citation: "Book"}},
		Media:    []MediaManifest{{ID: medID, Role: "primary", Origin: "immich", ExternalRef: strPtrDur("immich:1"), Mime: "image/jpeg", Bytes: 10, SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
	}, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry: %v", err)
	}
	ePath := filepath.Join(entryDir, "entry.json")
	eRaw, _ := os.ReadFile(ePath)
	var eMap map[string]any
	_ = DecodeJSONUseNumber(eRaw, &eMap)
	eMap["media"].([]any)[0].(map[string]any)["future_exif_tag"] = "f2.8"
	eMap["links"].([]any)[0].(map[string]any)["future_weight"] = json.Number("9")
	eMap["sources"].([]any)[0].(map[string]any)["future_page"] = json.Number("42")
	eb, _ := MarshalCanonical(eMap)
	_ = WriteFileAtomic(ePath, eb, 0o644)

	var next EntryManifest
	_ = DecodeJSONUseNumber(eb, &next)
	next.Title = strPtrDur("Revised")
	if _, err := ReviseEntry(entryDir, next, 1); err != nil {
		t.Fatalf("ReviseEntry: %v", err)
	}
	eRaw2, _ := os.ReadFile(ePath)
	var eMap2 map[string]any
	_ = DecodeJSONUseNumber(eRaw2, &eMap2)
	if eMap2["media"].([]any)[0].(map[string]any)["future_exif_tag"] != "f2.8" {
		t.Fatalf("media array item dropped unknown field: %+v", eMap2["media"])
	}
	if eMap2["links"].([]any)[0].(map[string]any)["future_weight"] != json.Number("9") {
		t.Fatalf("links array item dropped unknown field: %+v", eMap2["links"])
	}
	if eMap2["sources"].([]any)[0].(map[string]any)["future_page"] != json.Number("42") {
		t.Fatalf("sources array item dropped unknown field: %+v", eMap2["sources"])
	}
}

func TestRereviewC8AndC10_MidPromoteDuplicateCatalogAndIdempotentDuplicateFolders(t *testing.T) {
	dataDir := t.TempDir()
	_ = config.EnsureLayout(dataDir)
	sqlDB, _ := db.Open(filepath.Join(dataDir, "timestamp.db"))
	defer sqlDB.Close()

	archID := uuid.Must(uuid.NewV7()).String()
	archDir, _ := InitArchive(dataDir, ArchiveManifest{
		ID: archID, Slug: "family", Title: "Family", Kind: "family", CreatedUTC: "2026-01-01T00:00:00Z",
		Members: []ArchiveMember{{Username: "sam", Role: "owner"}},
	})

	// C8: Simulate mid-promote crash leaving entity + shared_event in BOTH archive and private entities.json!
	entID := uuid.Must(uuid.NewV7()).String()
	evID := uuid.Must(uuid.NewV7()).String()
	samName := "sam"
	_ = AddEntityOnDisk(NewEntryLocker(), archDir, EntityManifest{
		ID: entID, Kind: "person", Visibility: "archive", Name: "Promoted Person", CreatedUTC: "2026-01-01T00:00:00Z",
	})
	_ = AddEntityOnDisk(NewEntryLocker(), archDir, EntityManifest{
		ID: entID, Kind: "person", Visibility: "private", OwnerUsername: &samName, Name: "Stale Private Person", CreatedUTC: "2026-01-01T00:00:00Z",
	})
	_ = AddSharedEventOnDisk(NewEntryLocker(), archDir, SharedEventManifest{
		ID: evID, Visibility: "archive", Title: "Promoted Event", DateSort: "2026-01-05", DateStart: "2026-01-05", DateEnd: "2026-01-05", DatePrecision: "exact",
	})
	_ = AddSharedEventOnDisk(NewEntryLocker(), archDir, SharedEventManifest{
		ID: evID, Visibility: "private", OwnerUsername: &samName, Title: "Stale Private Event", DateSort: "2026-01-05", DateStart: "2026-01-05", DateEnd: "2026-01-05", DatePrecision: "exact",
	})

	// C10: Duplicate folders holding the same entry ID on disk.
	entryID := uuid.Must(uuid.NewV7()).String()
	dir1, _, _ := WriteNewEntry(archDir, EntryManifest{
		ID: entryID, ArchiveID: archID, Type: "text", Provenance: "typed", OwnerUsername: "sam", Visibility: "family",
		Times: TimesInfo{
			RecordedUTC: "2026-02-01T10:00:00Z", RecordedTimezone: "UTC",
			DateAbout: DateAbout{DateSort: "2026-02-01", DateStart: "2026-02-01", DateEnd: "2026-02-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: RevisionInfo{CreatedUTC: "2026-02-01T10:00:00Z", CreatedByUsername: "sam"},
		Title:    strPtrDur("Original Folder"),
	}, EntryState{})
	dir2 := filepath.Join(archDir, "family", "2026", "2026-02-99_"+entryID)
	_ = os.MkdirAll(dir2, 0o755)
	_ = CopyFileAtomic(filepath.Join(dir1, "entry.json"), filepath.Join(dir2, "entry.json"), 0o644)

	if _, err := Reindex(context.Background(), dataDir, sqlDB); err != nil {
		t.Fatalf("Reindex mid-promote: %v", err)
	}
	var visEnt, nameEnt, visEv string
	_ = sqlDB.QueryRow(`SELECT visibility, name FROM entities WHERE id = ?`, entID).Scan(&visEnt, &nameEnt)
	_ = sqlDB.QueryRow(`SELECT visibility FROM shared_events WHERE id = ?`, evID).Scan(&visEv)
	if visEnt != "archive" || nameEnt != "Promoted Person" || visEv != "archive" {
		t.Fatalf("C8 did not prefer archive-wide promoted record: visEnt=%s name=%s visEv=%s", visEnt, nameEnt, visEv)
	}

	// ReconcileStartup MUST ALSO remove the stale private duplicate on disk!
	_ = AddEntityOnDisk(NewEntryLocker(), archDir, EntityManifest{
		ID: entID, Kind: "person", Visibility: "private", OwnerUsername: &samName, Name: "Stale Private Person", CreatedUTC: "2026-01-01T00:00:00Z",
	})
	rep1, err := ReconcileStartup(context.Background(), dataDir, sqlDB, NewEntryLocker())
	if err != nil {
		t.Fatalf("ReconcileStartup 1: %v", err)
	}
	privEF, _ := readEntitiesFile(filepath.Join(archDir, "private", "sam", "entities.json"))
	for _, pe := range privEF.Entities {
		if pe.ID == entID {
			t.Fatalf("C8 stale private duplicate entity was not pruned from private/sam/entities.json!")
		}
	}

	// Second ReconcileStartup MUST NOT churn DB (EntriesSynced == 0) despite duplicate entry folders!
	rep2, err := ReconcileStartup(context.Background(), dataDir, sqlDB, NewEntryLocker())
	if err != nil {
		t.Fatalf("ReconcileStartup 2: %v", err)
	}
	if rep2.EntriesSynced != 0 {
		t.Fatalf("C10 duplicate entry folders caused DB churn on restart (rep1=%d rep2=%d)", rep1.EntriesSynced, rep2.EntriesSynced)
	}
}
