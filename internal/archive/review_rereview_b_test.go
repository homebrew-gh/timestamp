package archive

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

func TestRereviewB6_ReconcileRepairsAllColumnsAndMediaAndLinks(t *testing.T) {
	dataDir := t.TempDir()
	_ = config.EnsureLayout(dataDir)
	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	archID := uuid.Must(uuid.NewV7()).String()
	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID: archID, Slug: "family", Title: "Family", Kind: "family", CreatedUTC: "2026-01-01T00:00:00Z",
		Members: []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}
	entID := uuid.Must(uuid.NewV7()).String()
	if err := AddEntityOnDisk(NewEntryLocker(), archDir, EntityManifest{
		ID: entID, Kind: "person", Visibility: "archive", Name: "Grace", CreatedUTC: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("AddEntityOnDisk: %v", err)
	}

	entryID := uuid.Must(uuid.NewV7()).String()
	medID := uuid.Must(uuid.NewV7()).String()
	entryDir, _, err := WriteNewEntry(archDir, EntryManifest{
		ID: entryID, ArchiveID: archID, Type: "text", Provenance: "typed", OwnerUsername: "sam", Visibility: "family",
		Times: TimesInfo{
			RecordedUTC: "2026-02-01T10:00:00Z", RecordedTimezone: "UTC",
			DateAbout: DateAbout{DateSort: "2026-02-01", DateStart: "2026-02-01", DateEnd: "2026-02-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: RevisionInfo{CreatedUTC: "2026-02-01T10:00:00Z", CreatedByUsername: "sam"},
		Title:    strPtrDur("v1"),
	}, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry: %v", err)
	}
	if _, err := Reindex(context.Background(), dataDir, sqlDB); err != nil {
		t.Fatalf("initial Reindex: %v", err)
	}

	// Revise on disk WITHOUT updating SQLite (simulates crash right after disk write).
	// Also change mentions, type, location, links, media, and soft-delete state!
	next := EntryManifest{
		SchemaVersion: 1, ID: entryID, ArchiveID: archID, Type: "photo", Provenance: "imported", OwnerUsername: "sam", Visibility: "family",
		Times: TimesInfo{
			RecordedUTC: "2026-02-01T10:00:00Z", RecordedTimezone: "UTC",
			DateAbout: DateAbout{DateSort: "2026-02-01", DateStart: "2026-02-01", DateEnd: "2026-02-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision:  RevisionInfo{CreatedUTC: "2026-02-01T11:00:00Z", CreatedByUsername: "sam"},
		Title:     strPtrDur("v2"),
		Location:  LocationInfo{Label: strPtrDur("Home Porch")},
		EntityIDs: []string{entID},
		Links:     []RecordLink{{Ref: "timestamp:entry:" + entryID, Relation: "related"}},
		Media:     []MediaManifest{{ID: medID, Role: "primary", Origin: "immich", ExternalRef: strPtrDur("immich:asset-1"), Mime: "image/jpeg", Bytes: 123, SHA256: strings.Repeat("a", 64)}},
	}
	if _, err := ReviseEntry(entryDir, next, 1); err != nil {
		t.Fatalf("ReviseEntry v2: %v", err)
	}

	if _, err := ReconcileStartup(context.Background(), dataDir, sqlDB, NewEntryLocker()); err != nil {
		t.Fatalf("ReconcileStartup: %v", err)
	}

	var typ string
	var entCnt, linkCnt, medCnt int
	_ = sqlDB.QueryRow(`SELECT entry_type FROM entries WHERE id = ?`, entryID).Scan(&typ)
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM entry_entities WHERE entry_id = ?`, entryID).Scan(&entCnt)
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM record_links WHERE from_entry_id = ?`, entryID).Scan(&linkCnt)
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM media_assets WHERE id = ?`, medID).Scan(&medCnt)
	if typ != "photo" || entCnt != 1 || linkCnt != 1 || medCnt != 1 {
		t.Fatalf("reconcile lagged columns/tables: typ=%s ent=%d link=%d med=%d", typ, entCnt, linkCnt, medCnt)
	}
}

func TestRereviewB7_ForgivingReindexKeepsCurrentOnBadRevisionV2NullTZMissingArchiveJSON(t *testing.T) {
	dataDir := t.TempDir()
	_ = config.EnsureLayout(dataDir)
	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	archID := uuid.Must(uuid.NewV7()).String()
	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID: archID, Slug: "family", Title: "Family", Kind: "family", CreatedUTC: "2026-01-01T00:00:00Z",
		Members: []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}

	// Seed a DB-only user + draft so we verify missing archive.json doesn't cascade-delete DB-only tables!
	_, _ = sqlDB.Exec(`INSERT INTO users (id, username, display_name, status, role, created_utc) VALUES ('u-1', 'sam', 'Sam', 'active', 'admin', '2026-01-01T00:00:00Z')`)
	_, _ = sqlDB.Exec(`INSERT INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc) VALUES (?, 'family', 'Family', 'family', 'archives/family', 1, '2026-01-01T00:00:00Z')`, archID)
	_, _ = sqlDB.Exec(`INSERT INTO drafts (id, user_id, archive_id, record_type, content_json, created_utc, updated_utc) VALUES ('d-1', 'u-1', ?, 'entry', '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, archID)

	// 1. Healthy entry at rev 2 whose v1 revision file is corrupted! Current entry MUST still be indexed and bad rev quarantined!
	e1ID := uuid.Must(uuid.NewV7()).String()
	e1Dir, _, err := WriteNewEntry(archDir, EntryManifest{
		ID: e1ID, ArchiveID: archID, Type: "text", Provenance: "typed", OwnerUsername: "sam", Visibility: "family",
		Times: TimesInfo{
			RecordedUTC: "2026-03-01T10:00:00Z", RecordedTimezone: "UTC",
			DateAbout: DateAbout{DateSort: "2026-03-01", DateStart: "2026-03-01", DateEnd: "2026-03-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: RevisionInfo{CreatedUTC: "2026-03-01T10:00:00Z", CreatedByUsername: "sam"},
		Title:    strPtrDur("Healthy Entry"),
	}, EntryState{})
	if err != nil {
		t.Fatalf("write e1: %v", err)
	}
	badRevPath := filepath.Join(e1Dir, "revisions", "v1_corrupt.json")
	_ = os.WriteFile(badRevPath, []byte("{corrupt rev"), 0o644)

	// 2. Entry with schema_version: 2 and null date timezone (Rule 9 forward compat) — MUST be indexed read-only, not dropped!
	e2ID := uuid.Must(uuid.NewV7()).String()
	e2Dir := filepath.Join(archDir, "family", "2026", "2026-03-02_"+e2ID)
	_ = os.MkdirAll(filepath.Join(e2Dir, "revisions"), 0o755)
	v2Raw, _ := json.Marshal(map[string]any{
		"schema_version": 2, "id": e2ID, "archive_id": archID, "type": "text", "provenance": "typed",
		"owner_username": "sam", "visibility": "family",
		"times": map[string]any{
			"recorded_utc": "2026-03-02T10:00:00Z",
			"date_about":   map[string]any{"date_sort": "2026-03-02", "precision": "exact"},
		},
		"revision": map[string]any{"version": 1, "created_utc": "2026-03-02T10:00:00Z", "created_by_username": "sam"},
		"title":    "Future v2 Entry",
	})
	_ = os.WriteFile(filepath.Join(e2Dir, "entry.json"), v2Raw, 0o644)

	// 3. Add duplicate entry folder holding e1ID on disk — Reindex MUST warn & forgive instead of aborting!
	dupDir := filepath.Join(archDir, "family", "2026", "2026-03-99_"+e1ID)
	_ = os.MkdirAll(dupDir, 0o755)
	_ = CopyFileAtomic(filepath.Join(e1Dir, "entry.json"), filepath.Join(dupDir, "entry.json"), 0o644)

	// 4. Remove archive.json to verify missing archive.json preserves DB-only drafts & archive row!
	_ = os.Remove(filepath.Join(archDir, "archive.json"))

	rep, err := Reindex(context.Background(), dataDir, sqlDB)
	if err != nil {
		t.Fatalf("Reindex forgiving failed: %v", err)
	}
	if rep.Entries != 2 {
		t.Fatalf("expected BOTH e1 (bad rev) and e2 (schema_version=2, null tz) indexed (2), got %d (warnings=%v)", rep.Entries, rep.Warnings)
	}
	var draftCnt int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM drafts WHERE id = 'd-1'`).Scan(&draftCnt)
	if draftCnt != 1 {
		t.Fatalf("missing archive.json wiped draft d-1! count=%d", draftCnt)
	}
	if _, err := os.Stat(badRevPath); err != nil {
		t.Fatalf("expected corrupt revision left in place on disk at %s: %v", badRevPath, err)
	}
	qMatches, _ := filepath.Glob(filepath.Join(dataDir, "quarantine", "*"))
	if len(qMatches) == 0 {
		t.Fatalf("expected quarantine copy in %s/quarantine", dataDir)
	}
}
