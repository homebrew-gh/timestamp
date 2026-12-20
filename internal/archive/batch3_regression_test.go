package archive

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

func setupBatch3Archive(t *testing.T, slug string) (string, string, string) {
	t.Helper()
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	archID := newUUIDv7(t)
	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID:                  archID,
		Slug:                slug,
		Title:               "Batch3",
		Kind:                "family",
		WorldContextEnabled: true,
		CreatedUTC:          "2026-01-01T00:00:00Z",
		Members:             []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}
	return dataDir, archDir, archID
}

// Step 1: reconcileArchiveCatalog must delete removed record_links for parsed
// entities/shared_events while still preserving links for skipped undecodable catalog files.
func TestBatch3ReconcileDeletesRemovedCatalogRecordLinks(t *testing.T) {
	dataDir, archDir, archID := setupBatch3Archive(t, "family")
	entID := newUUIDv7(t)
	evID := newUUIDv7(t)
	privEntID := newUUIDv7(t)

	archEF := EntitiesFile{
		Entities: []EntityManifest{{
			ID: entID, Kind: "person", Visibility: "archive", Name: "Alice", CreatedUTC: "2026-01-01T00:00:00Z",
			Links: []RecordLink{
				{Ref: "cypherlog:project:keep", Relation: "related"},
				{Ref: "cypherlog:project:drop", Relation: "related"},
			},
		}},
		EntityLinks: []EntityLinkManifest{},
		SameAs:      []EntitySameAsPair{},
		SharedEvents: []SharedEventManifest{{
			ID: evID, Visibility: "archive", Title: "Launch", DateStart: "2026-01-01", DateEnd: "2026-01-01", DateSort: "2026-01-01", DatePrecision: "exact",
			Links: []RecordLink{
				{Ref: "cypherlog:project:evkeep", Relation: "related"},
				{Ref: "cypherlog:project:evdrop", Relation: "related"},
			},
		}},
	}
	if err := writeEntitiesFilePreservingUnknown(entitiesFilePath(archDir, "archive", ""), nil, archEF); err != nil {
		t.Fatal(err)
	}
	privEF := EntitiesFile{
		Entities: []EntityManifest{{
			ID: privEntID, Kind: "person", Visibility: "private", OwnerUsername: strPtr("sam"), Name: "Secret", CreatedUTC: "2026-01-01T00:00:00Z",
			Links: []RecordLink{{Ref: "cypherlog:project:privkeep", Relation: "related"}},
		}},
		EntityLinks:  []EntityLinkManifest{},
		SameAs:       []EntitySameAsPair{},
		SharedEvents: []SharedEventManifest{},
	}
	if err := writeEntitiesFilePreservingUnknown(entitiesFilePath(archDir, "private", "sam"), nil, privEF); err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := Reindex(context.Background(), dataDir, sqlDB); err != nil {
		t.Fatal(err)
	}

	// Remove one link from entity and one from shared event; corrupt private/sam/entities.json (Case 2 undecodable).
	archEF.Entities[0].Links = archEF.Entities[0].Links[:1]
	archEF.SharedEvents[0].Links = archEF.SharedEvents[0].Links[:1]
	if err := writeEntitiesFilePreservingUnknown(entitiesFilePath(archDir, "archive", ""), nil, archEF); err != nil {
		t.Fatal(err)
	}
	privPath := entitiesFilePath(archDir, "private", "sam")
	rawPriv, _ := os.ReadFile(privPath)
	var pm map[string]any
	_ = json.Unmarshal(rawPriv, &pm)
	pm["entities"].([]any)[0].(map[string]any)["birth"] = "invalid-type"
	badPriv, _ := json.Marshal(pm)
	if err := WriteFileAtomic(privPath, badPriv, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := ReconcileStartup(context.Background(), dataDir, sqlDB, NewEntryLocker()); err != nil {
		t.Fatalf("ReconcileStartup: %v", err)
	}

	var dropCnt, keepCnt, privCnt int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM record_links WHERE archive_id = ? AND to_ref IN ('cypherlog:project:drop','cypherlog:project:evdrop')`, archID).Scan(&dropCnt)
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM record_links WHERE archive_id = ? AND to_ref IN ('cypherlog:project:keep','cypherlog:project:evkeep')`, archID).Scan(&keepCnt)
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM record_links WHERE archive_id = ? AND to_ref = 'cypherlog:project:privkeep'`, archID).Scan(&privCnt)
	if dropCnt != 0 {
		t.Errorf("expected removed catalog record_links to be deleted, got %d", dropCnt)
	}
	if keepCnt != 2 {
		t.Errorf("expected kept archive record_links=2, got %d", keepCnt)
	}
	if privCnt != 1 {
		t.Errorf("expected skipped undecodable private catalog record_link to be preserved (1), got %d", privCnt)
	}
}

// Step 1: ReconcileStartup must keep external_id on soft-deleted entries and not churn change_seq.
func TestBatch3ReconcilePreservesSoftDeletedExternalID(t *testing.T) {
	dataDir, archDir, archID := setupBatch3Archive(t, "family")
	ext := "ext-softdel-1"
	eid := newUUIDv7(t)
	delAt := "2026-05-02T00:00:00Z"
	_, _, err := WriteNewEntry(archDir, EntryManifest{
		ID:            eid,
		ArchiveID:     archID,
		ExternalID:    &ext,
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "family",
		Times: TimesInfo{
			RecordedUTC:      "2026-05-01T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        DateAbout{DateSort: "2026-05-01", DateStart: "2026-05-01", DateEnd: "2026-05-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: RevisionInfo{CreatedUTC: "2026-05-01T10:00:00Z", CreatedByUsername: "sam"},
		Title:    strPtr("Deleted with external_id"),
	}, EntryState{DeletedUTC: &delAt})
	if err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := Reindex(context.Background(), dataDir, sqlDB); err != nil {
		t.Fatal(err)
	}
	var seqBefore string
	_ = sqlDB.QueryRow(`SELECT value FROM server_meta WHERE key = 'change_seq'`).Scan(&seqBefore)

	rep, err := ReconcileStartup(context.Background(), dataDir, sqlDB, NewEntryLocker())
	if err != nil {
		t.Fatalf("ReconcileStartup: %v", err)
	}
	var gotExt *string
	if err := sqlDB.QueryRow(`SELECT external_id FROM entries WHERE id = ?`, eid).Scan(&gotExt); err != nil {
		t.Fatal(err)
	}
	if gotExt == nil || *gotExt != ext {
		t.Errorf("soft-deleted entry external_id = %v, want %q", gotExt, ext)
	}
	var seqAfter string
	_ = sqlDB.QueryRow(`SELECT value FROM server_meta WHERE key = 'change_seq'`).Scan(&seqAfter)
	if seqAfter != seqBefore || rep.EntriesSynced != 0 {
		t.Errorf("expected no churn on clean restart: seq %s->%s EntriesSynced=%d", seqBefore, seqAfter, rep.EntriesSynced)
	}
}

// Step 2: Unknown archive.json kind and unknown media transcript_status must not abort Reindex or skip the entry.
func TestBatch3UnknownArchiveKindAndTranscriptStatus(t *testing.T) {
	dataDir, archDir, archID := setupBatch3Archive(t, "family")
	// Overwrite archive.json kind with an unknown future enum.
	archJSONPath := filepath.Join(archDir, "archive.json")
	rawArch, _ := os.ReadFile(archJSONPath)
	var am map[string]any
	_ = json.Unmarshal(rawArch, &am)
	am["kind"] = "community"
	modArch, _ := MarshalCanonical(am)
	if err := WriteFileAtomic(archJSONPath, modArch, 0o644); err != nil {
		t.Fatal(err)
	}

	eid := newUUIDv7(t)
	mid := newUUIDv7(t)
	rel := "media/" + mid + "/note.txt"
	dir, _, err := WriteNewEntry(archDir, EntryManifest{
		ID:            eid,
		ArchiveID:     archID,
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "family",
		Times: TimesInfo{
			RecordedUTC:      "2026-05-01T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        DateAbout{DateSort: "2026-05-01", DateStart: "2026-05-01", DateEnd: "2026-05-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: RevisionInfo{CreatedUTC: "2026-05-01T10:00:00Z", CreatedByUsername: "sam"},
		Title:    strPtr("Future enum entry"),
		Media: []MediaManifest{{
			ID: mid, Role: "primary", Origin: "local", OriginalRelpath: &rel, Mime: "text/plain", Bytes: 2, SHA256: SHA256Bytes([]byte("hi")),
		}},
	}, EntryState{
		Media: map[string]MediaState{
			mid: {Transcript: TranscriptState{Status: "queued_v2"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(filepath.Join(dir, rel), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()

	rep, err := Reindex(context.Background(), dataDir, sqlDB)
	if err != nil {
		t.Fatalf("Reindex aborted on unknown enums: %v", err)
	}
	if rep.Archives != 1 || rep.Entries != 1 || rep.MediaAssets != 1 {
		t.Fatalf("expected 1 archive, 1 entry, 1 media asset, got %+v", rep)
	}
	var gotKind, gotTrStatus string
	_ = sqlDB.QueryRow(`SELECT kind FROM archives WHERE id = ?`, archID).Scan(&gotKind)
	_ = sqlDB.QueryRow(`SELECT transcript_status FROM media_assets WHERE id = ?`, mid).Scan(&gotTrStatus)
	if gotKind != "family" || gotTrStatus != "none" {
		t.Fatalf("got kind=%q transcript_status=%q, want family/none", gotKind, gotTrStatus)
	}
	// Disk files must remain untouched.
	afterArch, _ := os.ReadFile(archJSONPath)
	if !strings.Contains(string(afterArch), `"community"`) {
		t.Errorf("archive.json was rewritten on disk: %s", string(afterArch))
	}
	afterSt, _ := os.ReadFile(filepath.Join(dir, "entry.state.json"))
	if !strings.Contains(string(afterSt), `"queued_v2"`) {
		t.Errorf("entry.state.json was rewritten on disk: %s", string(afterSt))
	}
	// Clean ReconcileStartup should not churn.
	rrep, err := ReconcileStartup(context.Background(), dataDir, sqlDB, NewEntryLocker())
	if err != nil {
		t.Fatalf("ReconcileStartup: %v", err)
	}
	if rrep.EntriesSynced != 0 {
		t.Errorf("expected EntriesSynced=0 on clean restart with unknown transcript_status, got %d", rrep.EntriesSynced)
	}
}

// Step 3: ShareEntryCopy and ReviseSharedCopy copy transcript files under new media ID
// and preserve shared copy transcript when private source is not ready.
func TestBatch3ShareCopiesAndRewritesTranscriptFiles(t *testing.T) {
	_, archDir, archID := setupBatch3Archive(t, "family")
	oldMID := newUUIDv7(t)
	origRel := "media/" + oldMID + "/original.m4a"
	wordsRel := "media/" + oldMID + "/transcript.words.json"
	vttRel := "media/" + oldMID + "/captions.vtt"
	audio := []byte("fake-audio")
	model := "whisper-large"
	trText := "hello shared world"

	privDir, _, err := WriteNewEntry(archDir, EntryManifest{
		ID:            newUUIDv7(t),
		ArchiveID:     archID,
		Type:          "audio",
		Provenance:    "recorded",
		OwnerUsername: "sam",
		Visibility:    "private",
		Times: TimesInfo{
			RecordedUTC:      "2026-05-01T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        DateAbout{DateSort: "2026-05-01", DateStart: "2026-05-01", DateEnd: "2026-05-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: RevisionInfo{CreatedUTC: "2026-05-01T10:00:00Z", CreatedByUsername: "sam"},
		Media: []MediaManifest{{
			ID: oldMID, Role: "primary", Origin: "local", OriginalRelpath: &origRel, Mime: "audio/mp4", Bytes: int64(len(audio)), SHA256: SHA256Bytes(audio),
		}},
	}, EntryState{
		Media: map[string]MediaState{
			oldMID: {Transcript: TranscriptState{Status: "ready", Model: &model, WordsRelpath: &wordsRel, VTTRelpath: &vttRel, Text: &trText}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = WriteFileAtomic(filepath.Join(privDir, origRel), audio, 0o644)
	_ = WriteFileAtomic(filepath.Join(privDir, wordsRel), []byte(`{"words":[]}`), 0o644)
	_ = WriteFileAtomic(filepath.Join(privDir, vttRel), []byte("WEBVTT\n"), 0o644)

	sharedDir, copied, _, err := ShareEntryCopy(archDir, privDir, ShareOptions{TargetVisibility: "family", CreatedByUsername: "sam", CreatedUTC: "2026-05-01T11:00:00Z"})
	if err != nil {
		t.Fatalf("ShareEntryCopy: %v", err)
	}
	newMID := copied.Media[0].ID
	if newMID == oldMID {
		t.Fatalf("expected fresh media ID on share")
	}
	rawSt, _ := os.ReadFile(filepath.Join(sharedDir, "entry.state.json"))
	if strings.Contains(string(rawSt), oldMID) {
		t.Fatalf("shared entry.state.json leaked private media ID %s: %s", oldMID, string(rawSt))
	}
	var shSt EntryState
	_ = json.Unmarshal(rawSt, &shSt)
	ms := shSt.Media[newMID]
	if ms.Transcript.Status != "ready" || ms.Transcript.WordsRelpath == nil || ms.Transcript.VTTRelpath == nil {
		t.Fatalf("expected ready transcript with rewritten paths, got %+v", ms.Transcript)
	}
	if _, err := os.Stat(filepath.Join(sharedDir, filepath.FromSlash(*ms.Transcript.WordsRelpath))); err != nil {
		t.Fatalf("missing copied words file %s: %v", *ms.Transcript.WordsRelpath, err)
	}
	if _, err := os.Stat(filepath.Join(sharedDir, filepath.FromSlash(*ms.Transcript.VTTRelpath))); err != nil {
		t.Fatalf("missing copied vtt file %s: %v", *ms.Transcript.VTTRelpath, err)
	}

	// Re-share when private source transcript is not ready -> shared copy keeps its ready transcript.
	if err := UpdateEntryStateAtomic(nil, privDir, "", func(st *EntryState) error {
		st.Media[oldMID] = MediaState{Transcript: TranscriptState{Status: "pending"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := ReviseSharedCopy(privDir, sharedDir, 1, ShareOptions{TargetVisibility: "family", CreatedByUsername: "sam", CreatedUTC: "2026-05-01T12:00:00Z"}); err != nil {
		t.Fatalf("ReviseSharedCopy: %v", err)
	}
	rawSt2, _ := os.ReadFile(filepath.Join(sharedDir, "entry.state.json"))
	var shSt2 EntryState
	_ = json.Unmarshal(rawSt2, &shSt2)
	if shSt2.Media[newMID].Transcript.Status != "ready" || shSt2.Media[newMID].Transcript.WordsRelpath == nil {
		t.Fatalf("re-share clobbered shared copy ready transcript: %+v", shSt2.Media[newMID].Transcript)
	}
}

// Step 3: Preserve unknown fields in entry.json shared_from, entities[].links[], shared_events[].links[], and promote to missing arch entities.json.
func TestBatch3PreservesNestedUnknownFieldsAndCorruptStateErrors(t *testing.T) {
	dataDir, archDir, archID := setupBatch3Archive(t, "family")

	// InitArchive traversal slug guard.
	if _, err := InitArchive(dataDir, ArchiveManifest{Slug: "../escape"}); err == nil {
		t.Errorf("expected InitArchive to reject traversal slug")
	}
	if _, err := InitArchive(dataDir, ArchiveManifest{Slug: "a/b"}); err == nil {
		t.Errorf("expected InitArchive to reject slash slug")
	}

	// shared_from unknown field preservation.
	eid := newUUIDv7(t)
	srcID := newUUIDv7(t)
	dir, _, err := WriteNewEntry(archDir, EntryManifest{
		ID:            eid,
		ArchiveID:     archID,
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "family",
		SharedFrom:    &SharedFrom{EntryID: srcID, SHA256: "abc"},
		Times: TimesInfo{
			RecordedUTC:      "2026-05-01T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        DateAbout{DateSort: "2026-05-01", DateStart: "2026-05-01", DateEnd: "2026-05-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: RevisionInfo{CreatedUTC: "2026-05-01T10:00:00Z", CreatedByUsername: "sam"},
		Title:    strPtr("v1"),
	}, EntryState{})
	if err != nil {
		t.Fatal(err)
	}
	rawE, _ := os.ReadFile(filepath.Join(dir, "entry.json"))
	var em map[string]any
	_ = json.Unmarshal(rawE, &em)
	em["shared_from"].(map[string]any)["future_sf_field"] = "keep-me"
	modE, _ := MarshalCanonical(em)
	_ = WriteFileAtomic(filepath.Join(dir, "entry.json"), modE, 0o644)

	var next EntryManifest
	_ = DecodeJSONUseNumber(modE, &next)
	next.Title = strPtr("v2")
	if _, err := ReviseEntry(dir, next, 1); err != nil {
		t.Fatalf("ReviseEntry: %v", err)
	}
	rawAfter, _ := os.ReadFile(filepath.Join(dir, "entry.json"))
	if !strings.Contains(string(rawAfter), `"future_sf_field": "keep-me"`) {
		t.Errorf("ReviseEntry dropped unknown field inside shared_from: %s", string(rawAfter))
	}

	// Corrupt entry.state.json must cause UpdateEntryStateAtomic and ReviseEntry to error without overwriting it.
	statePath := filepath.Join(dir, "entry.state.json")
	corrupt := []byte("{broken json")
	_ = os.WriteFile(statePath, corrupt, 0o644)
	if err := UpdateEntryStateAtomic(nil, dir, eid, func(st *EntryState) error { return nil }); err == nil {
		t.Errorf("expected UpdateEntryStateAtomic to fail on corrupt entry.state.json")
	}
	rawAfterSt, _ := os.ReadFile(statePath)
	if string(rawAfterSt) != string(corrupt) {
		t.Errorf("UpdateEntryStateAtomic clobbered corrupt entry.state.json: %q", string(rawAfterSt))
	}
	var next2 EntryManifest
	_ = DecodeJSONUseNumber(rawAfter, &next2)
	next2.Title = strPtr("v3")
	if _, err := ReviseEntry(dir, next2, 2); err == nil {
		t.Errorf("expected ReviseEntry to fail on corrupt entry.state.json")
	}
	rawAfterSt2, _ := os.ReadFile(statePath)
	if string(rawAfterSt2) != string(corrupt) {
		t.Errorf("ReviseEntry clobbered corrupt entry.state.json: %q", string(rawAfterSt2))
	}

	// Nested unknown fields inside entities[].links[] and shared_events[].links[], and promote when arch entities.json missing.
	entID := newUUIDv7(t)
	evID := newUUIDv7(t)
	privPath := entitiesFilePath(archDir, "private", "sam")
	privJSON := map[string]any{
		"entities": []any{
			map[string]any{
				"id": entID, "kind": "person", "visibility": "private", "owner_username": "sam", "name": "Bob", "created_utc": "2026-01-01T00:00:00Z",
				"links":      []any{map[string]any{"ref": "cypherlog:project:1", "relation": "related", "future_link_note": "ent-note"}},
				"extensions": map[string]any{},
			},
		},
		"entity_links":   []any{},
		"entity_same_as": []any{},
		"shared_events": []any{
			map[string]any{
				"id": evID, "visibility": "private", "owner_username": "sam", "title": "Trip", "date_sort": "2026-01-01", "date_start": "2026-01-01", "date_end": "2026-01-01", "date_precision": "exact",
				"links": []any{map[string]any{"ref": "cypherlog:project:2", "relation": "related", "future_ev_link_note": "ev-note"}},
			},
		},
	}
	pb, _ := MarshalCanonical(privJSON)
	_ = WriteFileAtomic(privPath, pb, 0o644)
	// Remove archive entities.json to test promote when archRaw == nil.
	archEntPath := entitiesFilePath(archDir, "archive", "")
	_ = os.Remove(archEntPath)
	if err := PromoteEntityOnDisk(nil, archDir, "sam", entID); err != nil {
		t.Fatalf("PromoteEntityOnDisk: %v", err)
	}
	if err := PromoteSharedEventOnDisk(nil, archDir, "sam", evID); err != nil {
		t.Fatalf("PromoteSharedEventOnDisk: %v", err)
	}
	archRaw, _ := os.ReadFile(archEntPath)
	if !strings.Contains(string(archRaw), `"future_link_note": "ent-note"`) {
		t.Errorf("lost unknown field in promoted entities[].links[]: %s", string(archRaw))
	}
	if !strings.Contains(string(archRaw), `"future_ev_link_note": "ev-note"`) {
		t.Errorf("lost unknown field in promoted shared_events[].links[]: %s", string(archRaw))
	}
	// Now rewrite archive entities.json through writeEntitiesFilePreservingUnknown and verify both nested link unknowns survive.
	archEF, curRaw, err := readEntitiesFileWithRaw(archEntPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeEntitiesFilePreservingUnknown(archEntPath, curRaw, archEF); err != nil {
		t.Fatal(err)
	}
	archRaw2, _ := os.ReadFile(archEntPath)
	if !strings.Contains(string(archRaw2), `"future_link_note": "ent-note"`) {
		t.Errorf("lost unknown field in rewritten entities[].links[]: %s", string(archRaw2))
	}
	if !strings.Contains(string(archRaw2), `"future_ev_link_note": "ev-note"`) {
		t.Errorf("lost unknown field in rewritten shared_events[].links[]: %s", string(archRaw2))
	}
}
