package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/db"
)

func TestDiskSync_ResolveEntryExternalID(t *testing.T) {
	seen := map[string]string{}
	ext := "ext-1"

	// Soft-deleted entry preserves its external_id and does not block a live entry.
	gotDel, winDel := resolveEntryExternalID(seen, "u1", "e-del", &ext, true)
	if gotDel == nil || *gotDel != ext || winDel != "" {
		t.Fatalf("deleted entry: got (%v, %q), want (%q, \"\")", gotDel, winDel, ext)
	}

	// First live entry wins.
	got1, win1 := resolveEntryExternalID(seen, "u1", "e-1", &ext, false)
	if got1 == nil || *got1 != ext || win1 != "" {
		t.Fatalf("first live entry: got (%v, %q), want (%q, \"\")", got1, win1, ext)
	}

	// Second live entry with same owner/external_id collides and yields nil + winner ID.
	got2, win2 := resolveEntryExternalID(seen, "u1", "e-2", &ext, false)
	if got2 != nil || win2 != "e-1" {
		t.Fatalf("colliding live entry: got (%v, %q), want (nil, \"e-1\")", got2, win2)
	}

	// Different owner scope is independent.
	got3, win3 := resolveEntryExternalID(seen, "u2", "e-3", &ext, false)
	if got3 == nil || *got3 != ext || win3 != "" {
		t.Fatalf("other owner entry: got (%v, %q), want (%q, \"\")", got3, win3, ext)
	}

	// Empty or nil external_id returns nil, "".
	empty := ""
	if g, w := resolveEntryExternalID(seen, "u1", "e-4", nil, false); g != nil || w != "" {
		t.Fatalf("nil ext: got (%v, %q)", g, w)
	}
	if g, w := resolveEntryExternalID(seen, "u1", "e-5", &empty, false); g != nil || w != "" {
		t.Fatalf("empty ext: got (%v, %q)", g, w)
	}
}

func TestDiskSync_ReconcileMatchesReindex(t *testing.T) {
	dataDir, archDir, archID := setupBatch3Archive(t, "family")

	// 1. Rewrite archive.json with an unknown kind (both paths must normalize to "family" + warn).
	archJSONPath := filepath.Join(archDir, "archive.json")
	rawArch, err := os.ReadFile(archJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	var am map[string]any
	if err := json.Unmarshal(rawArch, &am); err != nil {
		t.Fatal(err)
	}
	am["kind"] = "time_capsule"
	if err := WriteFileAtomic(archJSONPath, mustJSONBytes(t, am), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Write archive-wide and private entities.json with empty kind, duplicate entity external_ids,
	//    valid + dangling entity_links, reversed same_as pair, and shared_event with links.
	entLow := "0195a8b3-5555-7000-8000-000000000001"
	entHigh := "0195a8b3-5555-7000-8000-000000000002"
	entEmptyKind := "0195a8b3-5555-7000-8000-000000000003"
	entPriv := "0195a8b3-5555-7000-8000-000000000004"
	evID := "0195a8b3-5555-7000-8000-000000000010"
	linkValid := "0195a8b3-5555-7000-8000-000000000020"
	linkDangling := "0195a8b3-5555-7000-8000-000000000021"
	dupExt := "dup-ent-ext"
	privExt := "dup-ent-ext" // same text in private scope must NOT collide with archive scope
	sam := "sam"

	archEF := EntitiesFile{
		Entities: []EntityManifest{
			{ID: entHigh, Kind: "person", Visibility: "archive", Name: "High", ExternalID: &dupExt, CreatedUTC: "2026-01-01T00:00:00Z"},
			{ID: entLow, Kind: "person", Visibility: "archive", Name: "Low", ExternalID: &dupExt, CreatedUTC: "2026-01-01T00:00:00Z",
				Links: []RecordLink{{Ref: "cypherlog:project:alpha", Relation: "related"}}},
			{ID: entEmptyKind, Kind: "", Visibility: "archive", Name: "EmptyKind", CreatedUTC: "2026-01-01T00:00:00Z"},
		},
		EntityLinks: []EntityLinkManifest{
			{ID: linkValid, FromEntityID: entLow, ToEntityID: entHigh, Relation: "knows"},
			{ID: linkDangling, FromEntityID: entLow, ToEntityID: "0195a8b3-5555-7000-8000-ffffffffffff", Relation: "knows"},
		},
		SameAs: []EntitySameAsPair{
			{EntityID: entHigh, SameAsEntityID: entLow}, // reversed: must canonicalize to (entLow, entHigh)
		},
		SharedEvents: []SharedEventManifest{
			{
				ID: evID, Visibility: "archive", Title: "Reunion",
				DateStart: "2026-02-01", DateEnd: "2026-02-01", DateSort: "2026-02-01", DatePrecision: "exact",
				Links: []RecordLink{{Ref: "cypherlog:event:reunion", Relation: "about"}},
			},
		},
	}
	if err := writeEntitiesFilePreservingUnknown(entitiesFilePath(archDir, "archive", ""), nil, archEF); err != nil {
		t.Fatal(err)
	}
	privEF := EntitiesFile{
		Entities: []EntityManifest{
			{ID: entPriv, Kind: "person", Visibility: "private", OwnerUsername: &sam, Name: "Priv", ExternalID: &privExt, CreatedUTC: "2026-01-01T00:00:00Z"},
		},
		EntityLinks:  []EntityLinkManifest{},
		SameAs:       []EntitySameAsPair{},
		SharedEvents: []SharedEventManifest{},
	}
	if err := writeEntitiesFilePreservingUnknown(entitiesFilePath(archDir, "private", "sam"), nil, privEF); err != nil {
		t.Fatal(err)
	}

	// 3. Entries: soft-deleted with ext ID, plus two live entries colliding on the same ext ID.
	eDel := "0195a8b2-5555-7000-8000-000000000001"
	eLive1 := "0195a8b2-5555-7000-8000-000000000002"
	eLive2 := "0195a8b2-5555-7000-8000-000000000003"
	for _, spec := range []struct {
		id, date, body string
		deleted        bool
		badState       bool
	}{
		{id: eDel, date: "2026-01-01", body: "deleted", deleted: true},
		{id: eLive1, date: "2026-01-02", body: "live1", badState: true},
		{id: eLive2, date: "2026-01-03", body: "live2"},
	} {
		dir := filepath.Join(archDir, "family", "2026", spec.date+"_"+spec.id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		m := map[string]any{
			"id": spec.id, "archive_id": archID, "visibility": "family", "owner_username": "sam",
			"kind": "note", "body": spec.body, "external_id": "shared-entry-ext",
			"times": map[string]any{
				"date_about":   map[string]any{"date_sort": spec.date, "date_start": spec.date, "date_end": spec.date, "date_precision": "exact"},
				"recorded_utc": spec.date + "T12:00:00Z",
			},
			"revision": map[string]any{"version": 1, "created_utc": spec.date + "T12:00:00Z", "created_by_username": "sam"},
		}
		if err := WriteFileAtomic(filepath.Join(dir, "entry.json"), mustJSONBytes(t, m), 0o644); err != nil {
			t.Fatal(err)
		}
		if spec.deleted {
			st := map[string]any{"entry_id": spec.id, "deleted_utc": "2026-01-05T00:00:00Z"}
			if err := WriteFileAtomic(filepath.Join(dir, "entry.state.json"), mustJSONBytes(t, st), 0o644); err != nil {
				t.Fatal(err)
			}
		} else if spec.badState {
			if err := os.WriteFile(filepath.Join(dir, "entry.state.json"), []byte("{not-json"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	// 4. Case 2 undecodable legacy.json (kept on disk, warning emitted).
	legPath := filepath.Join(archDir, "legacy.json")
	if err := os.WriteFile(legPath, []byte(`{"configs":"not-an-array"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Run ReconcileStartup on DB A (seeded with archive + user).
	dbA, err := db.Open(filepath.Join(dataDir, "reconcile.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbA.Close()
	samUID := newUUIDv7(t)
	if _, err := dbA.Exec(`INSERT INTO users (id, username, display_name, status, role, created_utc) VALUES (?, 'sam', 'Sam', 'active', 'admin', '2026-01-01T00:00:00Z')`, samUID); err != nil {
		t.Fatal(err)
	}
	if _, err := dbA.Exec(`INSERT INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc) VALUES (?, 'family', 'Batch3', 'family', 'archives/family', 1, '2026-01-01T00:00:00Z')`, archID); err != nil {
		t.Fatal(err)
	}
	if _, err := dbA.Exec(`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, 'owner')`, archID, samUID); err != nil {
		t.Fatal(err)
	}
	recRep, err := ReconcileStartup(context.Background(), dataDir, dbA, NewEntryLocker())
	if err != nil {
		t.Fatalf("ReconcileStartup: %v", err)
	}

	// Run fresh Reindex on DB B over the exact same disk tree.
	dbB, err := db.Open(filepath.Join(dataDir, "reindex.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbB.Close()
	idxRep, err := Reindex(context.Background(), dataDir, dbB)
	if err != nil {
		t.Fatalf("Reindex: %v", err)
	}

	// Compare snapshots across all synced tables.
	snapA := dumpSyncParity(t, dbA, archID)
	snapB := dumpSyncParity(t, dbB, archID)
	if !reflect.DeepEqual(snapA, snapB) {
		t.Fatalf("ReconcileStartup vs Reindex mismatch:\nreconcile: %+v\nreindex:   %+v", snapA, snapB)
	}

	// Verify specific expected outcomes (prevent vacuous parity).
	if snapA.archKind != "family" {
		t.Errorf("archive kind=%q, want family", snapA.archKind)
	}
	if len(snapA.entities) != 4 {
		t.Fatalf("entities count=%d, want 4", len(snapA.entities))
	}
	if snapA.entities[entLow] != "person|dup-ent-ext" || snapA.entities[entHigh] != "person|" ||
		snapA.entities[entEmptyKind] != "person|" || snapA.entities[entPriv] != "person|dup-ent-ext" {
		t.Errorf("unexpected entities state: %+v", snapA.entities)
	}
	if len(snapA.entityLinks) != 1 || snapA.entityLinks[0] != linkValid {
		t.Errorf("unexpected entity_links: %+v", snapA.entityLinks)
	}
	if len(snapA.sameAs) != 1 || snapA.sameAs[0] != entLow+":"+entHigh {
		t.Errorf("unexpected entity_same_as: %+v", snapA.sameAs)
	}
	if len(snapA.sharedEvents) != 1 || snapA.sharedEvents[0] != evID {
		t.Errorf("unexpected shared_events: %+v", snapA.sharedEvents)
	}
	if len(snapA.recordLinks) != 2 {
		t.Errorf("unexpected record_links: %+v", snapA.recordLinks)
	}
	if snapA.entries[eDel] != "shared-entry-ext" || snapA.entries[eLive1] != "shared-entry-ext" || snapA.entries[eLive2] != "" {
		t.Errorf("unexpected entries external_id state: %+v", snapA.entries)
	}

	// Verify key warning cues exist in both reports.
	for name, warns := range map[string][]string{"reconcile": recRep.Warnings, "reindex": idxRep.Warnings} {
		joined := strings.Join(warns, "\n")
		for _, want := range []string{"archive.json", "legacy.json", "entry.state.json", "dup-ent-ext"} {
			if !strings.Contains(joined, want) {
				t.Errorf("%s warnings missing %q:\n%s", name, want, joined)
			}
		}
	}
	// Undecodable legacy.json must still remain on disk.
	if _, err := os.Stat(legPath); err != nil {
		t.Errorf("expected undecodable legacy.json to stay on disk: %v", err)
	}
}

type syncParitySnapshot struct {
	archKind     string
	entities     map[string]string // id -> kind|external_id
	entityLinks  []string
	sameAs       []string
	sharedEvents []string
	recordLinks  []string
	entries      map[string]string // id -> external_id
}

func dumpSyncParity(t *testing.T, sqlDB *sql.DB, archID string) syncParitySnapshot {
	t.Helper()
	snap := syncParitySnapshot{
		entities: map[string]string{},
		entries:  map[string]string{},
	}
	if err := sqlDB.QueryRow(`SELECT kind FROM archives WHERE id = ?`, archID).Scan(&snap.archKind); err != nil {
		t.Fatalf("query archive kind: %v", err)
	}
	rows, err := sqlDB.Query(`SELECT id, kind, COALESCE(external_id, '') FROM entities WHERE archive_id = ?`, archID)
	if err != nil {
		t.Fatalf("query entities: %v", err)
	}
	for rows.Next() {
		var id, kind, ext string
		if err := rows.Scan(&id, &kind, &ext); err != nil {
			t.Fatal(err)
		}
		snap.entities[id] = kind + "|" + ext
	}
	_ = rows.Close()

	rows, err = sqlDB.Query(`SELECT id FROM entity_links WHERE archive_id = ? ORDER BY id ASC`, archID)
	if err != nil {
		t.Fatalf("query entity_links: %v", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		snap.entityLinks = append(snap.entityLinks, id)
	}
	_ = rows.Close()

	rows, err = sqlDB.Query(`SELECT entity_id, same_as_entity_id FROM entity_same_as ORDER BY entity_id, same_as_entity_id`)
	if err != nil {
		t.Fatalf("query entity_same_as: %v", err)
	}
	for rows.Next() {
		var e1, e2 string
		if err := rows.Scan(&e1, &e2); err != nil {
			t.Fatal(err)
		}
		snap.sameAs = append(snap.sameAs, e1+":"+e2)
	}
	_ = rows.Close()

	rows, err = sqlDB.Query(`SELECT id FROM shared_events WHERE archive_id = ? ORDER BY id ASC`, archID)
	if err != nil {
		t.Fatalf("query shared_events: %v", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		snap.sharedEvents = append(snap.sharedEvents, id)
	}
	_ = rows.Close()

	rows, err = sqlDB.Query(`SELECT COALESCE(from_entity_id, ''), COALESCE(from_event_id, ''), to_ref, relation FROM record_links WHERE archive_id = ?`, archID)
	if err != nil {
		t.Fatalf("query record_links: %v", err)
	}
	for rows.Next() {
		var ef, evf, ref, rel string
		if err := rows.Scan(&ef, &evf, &ref, &rel); err != nil {
			t.Fatal(err)
		}
		snap.recordLinks = append(snap.recordLinks, ef+"|"+evf+"|"+ref+"|"+rel)
	}
	_ = rows.Close()
	sort.Strings(snap.recordLinks)

	rows, err = sqlDB.Query(`SELECT id, COALESCE(external_id, '') FROM entries WHERE archive_id = ?`, archID)
	if err != nil {
		t.Fatalf("query entries: %v", err)
	}
	for rows.Next() {
		var id, ext string
		if err := rows.Scan(&id, &ext); err != nil {
			t.Fatal(err)
		}
		snap.entries[id] = ext
	}
	_ = rows.Close()
	return snap
}

func mustJSONBytes(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}
