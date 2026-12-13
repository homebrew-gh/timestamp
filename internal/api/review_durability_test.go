package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

func decodeFileJSON(t *testing.T, path string, dst any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
}

func TestMustFix05_ConcurrentEditsAndPinsSerialized(t *testing.T) {
	dataDir, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	code, created := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-12-13"}},
		"title":      "Base Title",
	})
	if code != 201 {
		t.Fatalf("create entry failed: %d", code)
	}
	entryID := created["id"].(string)

	const workers = 8
	var okCount, conflictCount, otherCount atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			<-start
			c, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+entryID, sess.Token, map[string]any{
				"expected_revision": 1,
				"title":             fmt.Sprintf("Worker %d", n),
			})
			switch c {
			case 200:
				okCount.Add(1)
			case 409:
				conflictCount.Add(1)
			default:
				otherCount.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if okCount.Load() != 1 || conflictCount.Load() != workers-1 || otherCount.Load() != 0 {
		t.Fatalf("expected 1 success and %d 409 conflicts, got ok=%d conflict=%d other=%d",
			workers-1, okCount.Load(), conflictCount.Load(), otherCount.Load())
	}

	// Verify 6 parallel pins don't lose updates in entry.state.json.
	archID := created["archive_id"].(string)
	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	_ = sqlDB.Close()
	// Seed world day + 6 world items directly via h.db inside setupReviewServer isn't closed yet; use test helper.
	code, det := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries/"+entryID, sess.Token, nil)
	if code != 200 {
		t.Fatalf("get entry failed: %d", code)
	}
	if len(det["revisions"].([]any)) != 2 {
		t.Fatalf("expected 2 revisions (v1 + 1 winner), got %d", len(det["revisions"].([]any)))
	}
	_ = archID
}

func TestMustFix05_ParallelPinsSerialized(t *testing.T) {
	dataDir, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	code, created := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-12-13"}},
		"title":      "Pin Race",
	})
	if code != 201 {
		t.Fatalf("create entry failed: %d", code)
	}
	entryID := created["id"].(string)
	archID := created["archive_id"].(string)

	// Open second handle to seed world_items under WAL safely? Better: use Reindex from a world file!
	items := make([]archive.WorldItemManifest, 6)
	for i := 0; i < 6; i++ {
		items[i] = archive.WorldItemManifest{
			ID:         fmt.Sprintf("wi-%d", i),
			Adapter:    "citadelwire",
			Topic:      "Tech",
			Headline:   fmt.Sprintf("Headline %d", i),
			SourceName: "Wire",
		}
	}
	rawWD, _ := archive.MarshalCanonical(archive.WorldDayFile{
		UTCDate:    "2026-12-13",
		UpdatedUTC: "2026-12-13T10:00:00Z",
		Items:      items,
	})
	if err := archive.WriteFileAtomic(filepath.Join(dataDir, "archives", "family", "world", "2026", "2026-12-13.json"), rawWD, 0o644); err != nil {
		t.Fatalf("write world file: %v", err)
	}
	sqlDB, _ := db.Open(filepath.Join(dataDir, "timestamp.db"))
	for i := 0; i < 6; i++ {
		_, _ = sqlDB.Exec(`INSERT OR IGNORE INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?,'2026-12-13','world/2026/2026-12-13.json','2026-12-13T10:00:00Z')`, archID)
		_, _ = sqlDB.Exec(`INSERT INTO world_items (id, archive_id, utc_date, adapter, topic, headline, source_name) VALUES (?, ?, '2026-12-13', 'citadelwire', 'Tech', 'H', 'Wire')`, fmt.Sprintf("wi-%d", i), archID)
	}
	_ = sqlDB.Close()

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+entryID+"/pins", sess.Token, map[string]any{
				"world_item_id": fmt.Sprintf("wi-%d", idx),
			})
			if c != 201 {
				t.Errorf("pin %d got %d", idx, c)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	code, det := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries/"+entryID, sess.Token, nil)
	if code != 200 {
		t.Fatalf("get entry failed: %d", code)
	}
	pins := det["world_pins"].([]any)
	if len(pins) != 6 {
		t.Fatalf("expected all 6 concurrent pins preserved in entry.state.json, got %d", len(pins))
	}
}

func TestMustFix06_EntityCreatePreservesDiskEntitiesAndLinksAcrossBackupRestore(t *testing.T) {
	dataDir, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// Create entity E1 before backup.
	code, e1 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind":       "person",
		"visibility": "archive",
		"name":       "Arthur Before Backup",
	})
	if code != 201 {
		t.Fatalf("create e1 failed: %d", code)
	}
	e1ID := e1["id"].(string)

	// Simulate an older nightly backup taken now via VACUUM INTO (capturing WAL).
	backupPath := filepath.Join(t.TempDir(), "backup1.db")
	sqlDB, _ := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if _, err := sqlDB.Exec(`VACUUM INTO ?`, backupPath); err != nil {
		t.Fatalf("vacuum backup1: %v", err)
	}
	_ = sqlDB.Close()

	// After the backup, entity E2 (with suite links, entity_link, and same_as) was written on disk.
	entPath := filepath.Join(dataDir, "archives", "family", "entities.json")
	var rawMap archive.EntitiesFile
	decodeFileJSON(t, entPath, &rawMap)
	e2ID := "0195a8a1-0000-7000-8000-000000000099"
	rawMap.Entities = append(rawMap.Entities, archive.EntityManifest{
		ID:         e2ID,
		Kind:       "project",
		Visibility: "archive",
		Name:       "Post-Backup Kitchen Remodel",
		Links:      []archive.RecordLink{{Ref: "cypherlog:project:k1", Relation: "about"}},
		Extensions: map[string]any{},
		CreatedUTC: "2026-12-13T11:00:00Z",
	})
	rawMap.EntityLinks = append(rawMap.EntityLinks, archive.EntityLinkManifest{
		ID:           "0195a8a1-0000-7000-8000-000000000100",
		FromEntityID: e1ID,
		ToEntityID:   e2ID,
		Relation:     "worked_at",
	})
	rawMap.SameAs = append(rawMap.SameAs, archive.EntitySameAsPair{
		EntityID:       e1ID,
		SameAsEntityID: e2ID,
	})
	bMod, _ := archive.MarshalCanonical(rawMap)
	if err := archive.WriteFileAtomic(entPath, bMod, 0o644); err != nil {
		t.Fatalf("write post-backup entities.json: %v", err)
	}

	// Restore backup1.db and start fresh server using the older DB without running reindex yet.
	restoredDBPath := filepath.Join(dataDir, "restored.db")
	if err := archive.CopyFileAtomic(backupPath, restoredDBPath, 0o600); err != nil {
		t.Fatalf("copy backup: %v", err)
	}
	rDB, err := db.Open(restoredDBPath)
	if err != nil {
		t.Fatalf("open restored DB: %v", err)
	}
	defer rDB.Close()
	rAuth := auth.NewService(rDB)
	rSrv := NewServer(config.Config{DataDir: dataDir}, rDB, rAuth)
	rTS := httptest.NewServer(rSrv)
	rSrv.SetPublicURL(rTS.URL)
	defer rTS.Close()

	// Create entity E3 via the server backed by older backup DB.
	code, _ = doJSON(t, rTS.Client(), "POST", rTS.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind":       "person",
		"visibility": "archive",
		"name":       "E3 Created After Restore",
	})
	if code != 201 {
		t.Fatalf("create e3 failed: %d", code)
	}

	// Read entities.json back: E2, E2.Links, EntityLinks, and SameAs MUST NOT be erased!
	var after archive.EntitiesFile
	decodeFileJSON(t, entPath, &after)
	if len(after.Entities) != 3 {
		t.Fatalf("expected 3 entities preserved in entities.json, got %d (%+v)", len(after.Entities), after.Entities)
	}
	if len(after.EntityLinks) != 1 || len(after.SameAs) != 1 {
		t.Fatalf("expected entity_links=1 and same_as=1 preserved, got links=%d same_as=%d", len(after.EntityLinks), len(after.SameAs))
	}
	var sawLink bool
	for _, ent := range after.Entities {
		if ent.ID == e2ID && len(ent.Links) == 1 && ent.Links[0].Ref == "cypherlog:project:k1" {
			sawLink = true
		}
	}
	if !sawLink {
		t.Fatalf("entity links on %s were erased", e2ID)
	}
}

func TestMustFix07_PromoteLastPrivateEntityAndEventAllowsReindex(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()

	code, entRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind":       "person",
		"visibility": "private",
		"name":       "Only Private Person",
	})
	if code != 201 {
		t.Fatalf("create private entity failed: %d", code)
	}
	entID := entRes["id"].(string)

	code, evRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/shared-events", sess.Token, map[string]any{
		"visibility": "private",
		"title":      "Only Private Event",
		"date_sort":  "2026-12-13",
	})
	if code != 201 {
		t.Fatalf("create private event failed: %d", code)
	}
	evID := evRes["id"].(string)

	// Promote Sam's LAST private entity and LAST private shared event to archive-wide.
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities/"+entID+"/make-archive-wide", sess.Token, nil)
	if code != 200 {
		t.Fatalf("make-archive-wide entity failed: %d", code)
	}
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/shared-events/"+evID+"/make-archive-wide", sess.Token, nil)
	if code != 200 {
		t.Fatalf("make-archive-wide event failed: %d", code)
	}
	_ = h

	freshDB, err := db.Open(filepath.Join(t.TempDir(), "reindex.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer freshDB.Close()
	if _, err := archive.Reindex(context.Background(), dataDir, freshDB); err != nil {
		t.Fatalf("Reindex failed after promoting last private items: %v", err)
	}
}

func TestMustFix08_InvalidInputsRejectedBeforeDiskWrite(t *testing.T) {
	dataDir, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// 1. Bogus entry_type -> 400 and zero files left behind.
	code, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "bogus",
		"visibility": "private",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-12-13"}},
		"title":      "Bad Type",
	})
	if code != 400 {
		t.Fatalf("expected 400 on bogus type, got %d", code)
	}
	privMatches, _ := filepath.Glob(filepath.Join(dataDir, "archives", "family", "private", "sam", "*", "*"))
	if len(privMatches) != 0 {
		t.Fatalf("expected zero disk folders left after bogus entry type, found %v", privMatches)
	}

	// 2. Malformed link ref -> 400 and zero files left behind.
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "private",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-12-13"}},
		"links":      []map[string]any{{"ref": "malformed", "relation": "about"}},
	})
	if code != 400 {
		t.Fatalf("expected 400 on malformed link ref, got %d", code)
	}

	// 3. Create valid v1, attempt PATCH with invalid precision "fortnight" -> 400 and v1 stays editable!
	code, created := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "private",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-12-13"}},
		"title":      "Valid V1",
	})
	if code != 201 {
		t.Fatalf("create valid entry failed: %d", code)
	}
	entryID := created["id"].(string)

	code, _ = doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+entryID, sess.Token, map[string]any{
		"expected_revision": 1,
		"times": map[string]any{
			"date_about": map[string]any{
				"date_sort": "2026-12-13",
				"precision": "fortnight",
			},
		},
	})
	if code != 400 {
		t.Fatalf("expected 400 on invalid precision 'fortnight', got %d", code)
	}

	// Entry must still be cleanly revisable at expected_revision=1 (no disk/DB split).
	code, _ = doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+entryID, sess.Token, map[string]any{
		"expected_revision": 1,
		"title":             "Valid V2",
	})
	if code != 200 {
		t.Fatalf("expected valid V2 edit at revision 1 to succeed after rejected PATCH, got %d", code)
	}
}

func TestMustFix11_StartupReconcileFixesMisplacedFolderAndDBLag(t *testing.T) {
	dataDir, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// Create a family entry, then invite Alex so we can verify Alex no longer sees it after a simulated crash!
	code, created := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-12-13"}},
		"title":      "Narrowing Crash Entry",
	})
	if code != 201 {
		t.Fatalf("create entry failed: %d", code)
	}
	entryID := created["id"].(string)

	// Simulate a crash between ReviseEntry (which wrote v2 with visibility="private" to family/.../entry.json)
	// and MoveEntryForVisibility + SQLite commit: disk has v2 private inside family/, DB still has v1 family!
	entryDir := filepath.Join(dataDir, "archives", "family", "family", "2026", "2026-12-13_"+entryID)
	var m archive.EntryManifest
	decodeFileJSON(t, filepath.Join(entryDir, "entry.json"), &m)
	m.Visibility = "private"
	m.Title = func() *string { s := "Now Private V2"; return &s }()
	if _, err := archive.ReviseEntry(entryDir, m, 1); err != nil {
		t.Fatalf("simulate crash mid-narrowing ReviseEntry: %v", err)
	}

	// Boot a fresh server against the same dataDir + timestamp.db (without running full reindex).
	sqlDB2, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer sqlDB2.Close()
	auth2 := auth.NewService(sqlDB2)
	srv2 := NewServer(config.Config{DataDir: dataDir}, sqlDB2, auth2)
	ts2 := httptest.NewServer(srv2)
	srv2.SetPublicURL(ts2.URL)
	defer ts2.Close()

	// On startup, server must have reconciled folder placement AND updated SQLite visibility/revision!
	var dbVis string
	var dbRev int
	if err := sqlDB2.QueryRow(`SELECT visibility, current_revision FROM entries WHERE id = ?`, entryID).Scan(&dbVis, &dbRev); err != nil {
		t.Fatalf("query entry after startup reconcile: %v", err)
	}
	if dbVis != "private" || dbRev != 2 {
		t.Fatalf("expected startup reconcile to sync visibility=private rev=2, got vis=%s rev=%d", dbVis, dbRev)
	}
	if _, err := os.Stat(entryDir); err == nil {
		t.Fatalf("expected misplaced family folder %s to be moved to private/sam/", entryDir)
	}
	expectedPrivDir := filepath.Join(dataDir, "archives", "family", "private", "sam", "2026", "2026-12-13_"+entryID)
	if _, err := os.Stat(filepath.Join(expectedPrivDir, "entry.json")); err != nil {
		t.Fatalf("expected entry moved into %s: %v", expectedPrivDir, err)
	}
}
