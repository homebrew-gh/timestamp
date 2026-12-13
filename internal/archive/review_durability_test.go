package archive

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

func strPtrDur(s string) *string { return &s }

func mustUUID(t *testing.T) string {
	t.Helper()
	u, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid v7: %v", err)
	}
	return u.String()
}

func TestMustFix09_ReindexPreservesDBTablesAndRestoresContents(t *testing.T) {
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	archID := mustUUID(t)
	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID:                  archID,
		Slug:                "family",
		Title:               "Family Archive",
		Kind:                "family",
		WorldContextEnabled: true,
		CreatedUTC:          "2026-12-13T10:00:00Z",
		Members:             []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}
	entryID := mustUUID(t)
	_, _, err = WriteNewEntry(archDir, EntryManifest{
		ID:            entryID,
		ArchiveID:     archID,
		Revision:      RevisionInfo{CreatedUTC: "2026-12-13T10:00:00Z", CreatedByUsername: "sam"},
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "family",
		Times: TimesInfo{
			RecordedUTC:      "2026-12-13T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout: DateAbout{
				DateSort: "2026-12-13", DateStart: "2026-12-13", DateEnd: "2026-12-13", Precision: "exact", Timezone: "UTC",
			},
		},
		Title: strPtrDur("Exact Check"),
		Body:  strPtrDur("Exact body contents."),
	}, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry: %v", err)
	}

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	// Seed live user + [db] rows referencing archiveID (draft, user_preferences, archive_preferences, invitation).
	samUID := mustUUID(t)
	if _, err := sqlDB.Exec(`INSERT INTO users (id, username, display_name, password_hash, status, role, created_utc) VALUES (?,'sam','Sam','hash','active','admin','2026-12-13T10:00:00Z')`, samUID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := Reindex(context.Background(), dataDir, sqlDB); err != nil {
		t.Fatalf("initial Reindex: %v", err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO drafts (id, user_id, archive_id, record_type, content_json, created_utc, updated_utc) VALUES ('d1', ?, ?, 'entry', '{"title":"wip"}', '2026-12-13T10:00:00Z', '2026-12-13T10:00:00Z')`, samUID, archID); err != nil {
		t.Fatalf("insert draft: %v", err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO user_preferences (user_id, archive_id, prefs_json, updated_utc) VALUES (?, ?, '{"theme":"vault"}', '2026-12-13T10:00:00Z')`, samUID, archID); err != nil {
		t.Fatalf("insert user_prefs: %v", err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO archive_preferences (archive_id, prefs_json, updated_utc) VALUES (?, '{"accent":"#0ff"}', '2026-12-13T10:00:00Z')`, archID); err != nil {
		t.Fatalf("insert archive_prefs: %v", err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO invitations (id, archive_id, role, email, token_hash, expires_utc, created_utc) VALUES ('inv1', ?, 'contributor', 'alex@example.com', 'tokhash', '2026-12-20T00:00:00Z', '2026-12-13T10:00:00Z')`, archID); err != nil {
		t.Fatalf("insert invitation: %v", err)
	}

	// Running Reindex over an existing DB must NOT wipe [db] tables via ON DELETE CASCADE!
	if _, err := Reindex(context.Background(), dataDir, sqlDB); err != nil {
		t.Fatalf("Reindex over live DB: %v", err)
	}
	for _, tc := range []struct {
		tbl string
	}{
		{"drafts"},
		{"user_preferences"},
		{"archive_preferences"},
		{"invitations"},
	} {
		var n int
		if err := sqlDB.QueryRow("SELECT count(*) FROM " + tc.tbl).Scan(&n); err != nil || n != 1 {
			t.Fatalf("expected 1 row preserved in %s after Reindex, got %d (%v)", tc.tbl, n, err)
		}
	}

	var title, body string
	if err := sqlDB.QueryRow(`SELECT title, body FROM entries WHERE id = ?`, entryID).Scan(&title, &body); err != nil {
		t.Fatalf("select restored entry: %v", err)
	}
	if title != "Exact Check" || body != "Exact body contents." {
		t.Fatalf("content mismatch after reindex: title=%q body=%q", title, body)
	}
}

func TestMustFix10_ReindexForgivesCorruptFileAndDanglingRefs(t *testing.T) {
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	archID := mustUUID(t)
	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID:         archID,
		Slug:       "family",
		Title:      "Family",
		Kind:       "family",
		CreatedUTC: "2026-12-13T10:00:00Z",
		Members:    []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}

	// Healthy entry with dangling author_entity_id, entity_ids, and shared_event_id.
	ghostEnt := mustUUID(t)
	ghostEvent := mustUUID(t)
	goodID := mustUUID(t)
	_, _, err = WriteNewEntry(archDir, EntryManifest{
		ID:             goodID,
		ArchiveID:      archID,
		Revision:       RevisionInfo{CreatedUTC: "2026-12-13T10:00:00Z", CreatedByUsername: "sam"},
		Type:           "text",
		Provenance:     "typed",
		OwnerUsername:  "sam",
		AuthorEntityID: &ghostEnt,
		Visibility:     "family",
		EntityIDs:      []string{ghostEnt},
		SharedEventID:  &ghostEvent,
		Times: TimesInfo{
			RecordedUTC:      "2026-12-13T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        DateAbout{DateSort: "2026-12-13", DateStart: "2026-12-13", DateEnd: "2026-12-13", Precision: "exact", Timezone: "UTC"},
		},
		Title: strPtrDur("Healthy With Dangling Refs"),
	}, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry: %v", err)
	}

	// Torn/corrupt entry.json in another entry directory.
	corruptDir := filepath.Join(archDir, "family", "2026", "2026-12-13_"+mustUUID(t))
	if err := os.MkdirAll(corruptDir, 0o755); err != nil {
		t.Fatalf("mkdir corrupt dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "entry.json"), []byte(`{"id":"broken"`), 0o644); err != nil {
		t.Fatalf("write corrupt entry.json: %v", err)
	}

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	rep, err := Reindex(context.Background(), dataDir, sqlDB)
	if err != nil {
		t.Fatalf("expected forgiving Reindex to succeed, got error: %v", err)
	}
	if rep.Entries != 1 || len(rep.Warnings) == 0 {
		t.Fatalf("expected 1 healthy entry indexed and warnings for corrupt/dangling refs, got %+v", rep)
	}
}

func TestMustFix11_RealProcessKillLoopLeaveCleanDisk(t *testing.T) {
	if os.Getenv("TS_CRASH_HELPER") == "1" {
		runCrashHelper()
		return
	}

	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	archID := mustUUID(t)
	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID:         archID,
		Slug:       "crash",
		Title:      "Crash",
		Kind:       "personal",
		CreatedUTC: "2026-12-13T10:00:00Z",
		Members:    []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}
	entryID := mustUUID(t)
	entryDir, _, err := WriteNewEntry(archDir, EntryManifest{
		ID:            entryID,
		ArchiveID:     archID,
		Revision:      RevisionInfo{CreatedUTC: "2026-12-13T10:00:00Z", CreatedByUsername: "sam"},
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "family",
		Times: TimesInfo{
			RecordedUTC:      "2026-12-13T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        DateAbout{DateSort: "2026-12-13", DateStart: "2026-12-13", DateEnd: "2026-12-13", Precision: "exact", Timezone: "UTC"},
		},
		Title: strPtrDur("Initial"),
	}, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry: %v", err)
	}
	_ = entryDir

	// Also simulate a crash that left entry.json visibility="private" in family/ (Rule 4 mismatch).
	for i := 0; i < 8; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMustFix11_RealProcessKillLoopLeaveCleanDisk$")
		cmd.Env = append(os.Environ(),
			"TS_CRASH_HELPER=1",
			"TS_CRASH_DATADIR="+dataDir,
			"TS_CRASH_ARCHDIR="+archDir,
		)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start crash helper: %v", err)
		}
		time.Sleep(12 * time.Millisecond)
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}

	// Verify startup reconcile (or check invoked via Reindex/Reconcile) ensures no misplaced folders.
	// Find entry.json anywhere under archDir and verify its manifest is valid JSON and folder matches visibility.
	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	// Seed an initial entry row or run reindex, then verify ReconcileStartup fixes misplaced folder without full reindex.
	if _, err := Reindex(context.Background(), dataDir, sqlDB); err != nil {
		t.Fatalf("Reindex after kill loop: %v", err)
	}

	var vis, relpath string
	if err := sqlDB.QueryRow(`SELECT visibility, manifest_relpath FROM entries WHERE id = ?`, entryID).Scan(&vis, &relpath); err != nil {
		t.Fatalf("query entry: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(archDir, filepath.FromSlash(relpath)))
	if err != nil {
		t.Fatalf("read final entry.json: %v", err)
	}
	var m EntryManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("corrupt entry.json after SIGKILL loop: %v", err)
	}

	// Explicitly leave an un-reconciled folder mismatch (Rule 4): rewrite manifest visibility to 'private' inside family/
	// without moving the folder, mimicking a SIGKILL right between ReviseEntry rename and MoveEntryForVisibility.
	if m.Visibility == "family" {
		m.Visibility = "private"
		rawM, _ := MarshalCanonical(m)
		_ = WriteFileAtomic(filepath.Join(archDir, filepath.FromSlash(relpath)), rawM, 0o644)
	}
	rep, err := ReconcileStartup(context.Background(), dataDir, sqlDB, NewEntryLocker())
	if err != nil {
		t.Fatalf("ReconcileStartup: %v", err)
	}
	if rep.FoldersMoved != 1 {
		t.Fatalf("expected 1 misplaced folder moved on startup reconcile, got %d (warnings=%v)", rep.FoldersMoved, rep.Warnings)
	}
	var finalVis, finalRel string
	if err := sqlDB.QueryRow(`SELECT visibility, manifest_relpath FROM entries WHERE id = ?`, entryID).Scan(&finalVis, &finalRel); err != nil {
		t.Fatalf("query reconciled entry: %v", err)
	}
	if finalVis != "private" || !strings.HasPrefix(finalRel, "private/") {
		t.Fatalf("expected entry moved to private/ and DB updated, got vis=%s rel=%s", finalVis, finalRel)
	}
}

func runCrashHelper() {
	archDir := os.Getenv("TS_CRASH_ARCHDIR")
	for rev := 1; rev < 500; rev++ {
		var found string
		_ = filepath.WalkDir(archDir, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && d.Name() == "entry.json" {
				found = filepath.Dir(path)
				return filepath.SkipAll
			}
			return nil
		})
		if found == "" {
			return
		}
		raw, err := os.ReadFile(filepath.Join(found, "entry.json"))
		if err != nil {
			return
		}
		var m EntryManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return
		}
		exp := m.Revision.Version
		m.Title = strPtrDur("Crash iter")
		m.Revision.CreatedUTC = time.Now().UTC().Format(time.RFC3339)
		if _, err := ReviseEntry(found, m, exp); err != nil {
			return
		}
	}
}

func TestMustFix12_PreservesUnknownFieldsAndRefusesNewerSchemaVersion(t *testing.T) {
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	archID := mustUUID(t)
	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID:         archID,
		Slug:       "family",
		Title:      "Family",
		Kind:       "family",
		CreatedUTC: "2026-12-13T10:00:00Z",
		Members:    []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}

	entryID := mustUUID(t)
	entryDir := filepath.Join(archDir, "family", "2026", "2026-12-13_"+entryID)
	if err := os.MkdirAll(filepath.Join(entryDir, "revisions"), 0o755); err != nil {
		t.Fatalf("mkdir entryDir: %v", err)
	}
	rawJSON := `{
  "schema_version": 1,
  "id": "` + entryID + `",
  "archive_id": "` + archID + `",
  "revision": {
    "version": 1,
    "prev_sha256": null,
    "created_utc": "2026-12-13T10:00:00Z",
    "created_by_username": "sam",
    "drafted_by": null
  },
  "type": "text",
  "provenance": "typed",
  "owner_username": "sam",
  "author_entity_id": null,
  "visibility": "family",
  "shared_from": null,
  "unlock": { "at_utc": null },
  "encryption": null,
  "times": {
    "recorded_utc": "2026-12-13T10:00:00Z",
    "recorded_timezone": "UTC",
    "date_about": {
      "date_sort": "2026-12-13",
      "date_start": "2026-12-13",
      "date_end": "2026-12-13",
      "precision": "exact",
      "timezone": "UTC",
      "display_label": null
    }
  },
  "title": "Original",
  "body": "Hello",
  "caption": null,
  "location": { "label": "Cabin", "lat": null, "lon": null, "altitude_m": 412 },
  "tags": [],
  "entity_ids": [],
  "shared_event_id": null,
  "links": [],
  "sources": [],
  "media": [],
  "transcript_corrections": null,
  "external_id": null,
  "extensions": { "big_num": 9007199254740993 },
  "certainty": "high"
}
`
	if err := WriteFileAtomic(filepath.Join(entryDir, "entry.json"), []byte(rawJSON), 0o644); err != nil {
		t.Fatalf("write entry.json: %v", err)
	}

	// Revise through Go struct -> unknown top-level "certainty", nested "location.altitude_m",
	// and exact 64-bit integer 9007199254740993 MUST survive!
	var parsed EntryManifest
	_ = json.Unmarshal([]byte(rawJSON), &parsed)
	parsed.Title = strPtrDur("Revised Title")
	if _, err := ReviseEntry(entryDir, parsed, 1); err != nil {
		t.Fatalf("ReviseEntry v2: %v", err)
	}

	afterBytes, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
	if err != nil {
		t.Fatalf("read revised entry.json: %v", err)
	}
	afterStr := string(afterBytes)
	if !strings.Contains(afterStr, `"certainty": "high"`) {
		t.Fatalf("lost unknown top-level field certainty:\n%s", afterStr)
	}
	if !strings.Contains(afterStr, `"altitude_m": 412`) {
		t.Fatalf("lost unknown nested field location.altitude_m:\n%s", afterStr)
	}
	if !strings.Contains(afterStr, `9007199254740993`) {
		t.Fatalf("lost 64-bit integer precision 9007199254740993:\n%s", afterStr)
	}

	// Future schema_version > 1 must be refused on ReviseEntry.
	futureJSON := strings.Replace(afterStr, `"schema_version": 1`, `"schema_version": 2`, 1)
	if err := WriteFileAtomic(filepath.Join(entryDir, "entry.json"), []byte(futureJSON), 0o644); err != nil {
		t.Fatalf("write v2 schema entry.json: %v", err)
	}
	if _, err := ReviseEntry(entryDir, parsed, 2); err == nil {
		t.Fatalf("expected error revising schema_version=2 entry, got nil")
	}
}
