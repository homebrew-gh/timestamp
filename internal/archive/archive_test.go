package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

func strPtr(s string) *string { return &s }

func newUUIDv7(t *testing.T) string {
	t.Helper()
	u, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid v7: %v", err)
	}
	return u.String()
}

// TestReindexEndToEnd covers Exit Drill #1 (delete timestamp.db, run reindex,
// restore all entries, revisions, entities, shared events, pins, links, legacy
// settings, orphan shared_from handling, unclaimed users, visibility folder
// reconciliation, and FTS5 search).
func TestReindexEndToEnd(t *testing.T) {
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}

	archiveID := newUUIDv7(t)
	samEntID := newUUIDv7(t)
	privEntID := newUUIDv7(t)
	archEventID := newUUIDv7(t)
	privEventID := newUUIDv7(t)
	deletedOrigID := newUUIDv7(t)

	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID:                  archiveID,
		Slug:                "family",
		Title:               "Cornwell Family",
		Kind:                "family",
		WorldContextEnabled: true,
		CreatedUTC:          "2026-12-13T10:00:00Z",
		Members: []ArchiveMember{
			{Username: "sam", Role: "owner"},
			{Username: "alex", Role: "contributor"},
		},
		WorldAdapters: []WorldAdapterManifest{
			{Adapter: "citadelwire", Enabled: true, ConfigJSON: map[string]any{"tier": "daily"}},
		},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}

	// Write archive-wide and private entities/shared_events.
	bPrec := "approx"
	bSort := "1942-07-01"
	bStart := "1940-01-01"
	bEnd := "1944-12-31"
	bLabel := "Around 1942"
	archEntities := EntitiesFile{
		Entities: []EntityManifest{
			{
				ID:         samEntID,
				Kind:       "person",
				Visibility: "archive",
				Name:       "Arthur",
				Birth: &FuzzyDate{
					Sort: &bSort, Start: &bStart, End: &bEnd, Precision: &bPrec, Label: &bLabel,
				},
				LinkedUsername: strPtr("sam"),
				Extensions:     map[string]any{},
				Links:          []RecordLink{},
				CreatedUTC:     "2026-12-13T10:00:00Z",
			},
		},
		EntityLinks: []EntityLinkManifest{},
		SameAs:      []EntitySameAsPair{},
		SharedEvents: []SharedEventManifest{
			{
				ID:            archEventID,
				Visibility:    "archive",
				Title:         "Apollo 11 Landing",
				DateSort:      "1969-07-20",
				DateStart:     "1969-07-20",
				DateEnd:       "1969-07-20",
				DatePrecision: "exact",
				Links:         []RecordLink{},
			},
		},
	}
	rawArchEnts, _ := MarshalCanonical(archEntities)
	if err := WriteFileAtomic(filepath.Join(archDir, "entities.json"), rawArchEnts, 0o644); err != nil {
		t.Fatalf("write entities.json: %v", err)
	}

	privEntities := EntitiesFile{
		Entities: []EntityManifest{
			{
				ID:            privEntID,
				Kind:          "person",
				Visibility:    "private",
				OwnerUsername: strPtr("sam"),
				Name:          "Private Friend",
				Extensions:    map[string]any{},
				Links:         []RecordLink{},
				CreatedUTC:    "2026-12-13T10:00:00Z",
			},
		},
		EntityLinks: []EntityLinkManifest{},
		SameAs:      []EntitySameAsPair{},
		SharedEvents: []SharedEventManifest{
			{
				ID:            privEventID,
				Visibility:    "private",
				OwnerUsername: strPtr("sam"),
				Title:         "Private Surprise Party Planning",
				DateSort:      "1969-07-20",
				DateStart:     "1969-07-20",
				DateEnd:       "1969-07-20",
				DatePrecision: "exact",
				Links:         []RecordLink{},
			},
		},
	}
	rawPrivEnts, _ := MarshalCanonical(privEntities)
	if err := WriteFileAtomic(filepath.Join(archDir, "private", "sam", "entities.json"), rawPrivEnts, 0o644); err != nil {
		t.Fatalf("write private entities.json: %v", err)
	}

	// Write a world day snapshot + pin item.
	worldItemID := newUUIDv7(t)
	wd := WorldDayFile{
		UTCDate:    "1969-07-20",
		UpdatedUTC: "2026-12-13T10:00:00Z",
		Items: []WorldItemManifest{
			{
				ID:         worldItemID,
				Adapter:    "chroniclingamerica",
				Topic:      "Tech",
				Headline:   "Eagle Has Landed On Tranquility Base",
				Summary:    strPtr("Apollo 11 touches down on the Moon."),
				SourceName: "Library of Congress",
			},
		},
	}
	rawWD, _ := MarshalCanonical(wd)
	if err := WriteFileAtomic(filepath.Join(archDir, "world", "1969", "1969-07-20.json"), rawWD, 0o644); err != nil {
		t.Fatalf("write world snapshot: %v", err)
	}

	// Write legacy.json.
	leg := LegacyFile{
		Configs: []LegacyConfigManifest{
			{
				Username:            "sam",
				VetoWindowDays:      21,
				RequiredApprovals:   1,
				ReleaseToVisibility: "family",
				StewardUsernames:    []string{"alex"},
				UpdatedUTC:          "2026-12-13T10:00:00Z",
			},
		},
		Requests: []LegacyRequestManifest{
			{
				ID:                  newUUIDv7(t),
				TargetUsername:      "sam",
				RequestedByUsername: "alex",
				Status:              "paused",
				Round:               1,
				PausedUTC:           strPtr("2026-12-13T11:00:00Z"),
				PauseReason:         strPtr("all channels unreachable"),
				CreatedUTC:          "2026-12-13T10:30:00Z",
			},
		},
	}
	rawLeg, _ := MarshalCanonical(leg)
	if err := WriteFileAtomic(filepath.Join(archDir, "legacy.json"), rawLeg, 0o644); err != nil {
		t.Fatalf("write legacy.json: %v", err)
	}

	// Private entry with local audio media + private entity + private event + external link, then revised once.
	mediaID := newUUIDv7(t)
	privEntry := EntryManifest{
		ID:             newUUIDv7(t),
		ArchiveID:      archiveID,
		Revision:       RevisionInfo{CreatedUTC: "2026-12-13T10:00:00Z", CreatedByUsername: "sam"},
		Type:           "audio",
		Provenance:     "dictated",
		OwnerUsername:  "sam",
		AuthorEntityID: &samEntID,
		Visibility:     "private",
		Times: TimesInfo{
			RecordedUTC:      "2026-12-13T10:00:00Z",
			RecordedTimezone: "America/New_York",
			DateAbout: DateAbout{
				DateSort:  "1969-07-20",
				DateStart: "1969-07-20",
				DateEnd:   "1969-07-20",
				Precision: "exact",
				Timezone:  "America/New_York",
			},
		},
		Title:         strPtr("Apollo Night Draft One"),
		Body:          strPtr("Draft memory in private notebook."),
		EntityIDs:     []string{samEntID, privEntID},
		SharedEventID: &privEventID,
		Links: []RecordLink{
			{Ref: "fiatlife:budget:kitchen", Relation: "budget"},
			{Ref: fmt.Sprintf("timestamp:event:%s", archEventID), Relation: "about"},
		},
		Media: []MediaManifest{
			{
				ID:              mediaID,
				Role:            "primary",
				Origin:          "local",
				OriginalRelpath: strPtr(fmt.Sprintf("media/%s/original.flac", mediaID)),
				Mime:            "audio/flac",
				Bytes:           11,
				SHA256:          SHA256Bytes([]byte("hello audio")),
			},
		},
		ExternalID: strPtr("tailwatcher:trip-1"),
		Extensions: map[string]any{"org.tailwatcher.trip": map[string]any{"miles": 42}},
	}
	privDir, _, err := WriteNewEntry(archDir, privEntry, EntryState{
		Media: map[string]MediaState{
			mediaID: {
				Transcript: TranscriptState{
					Status: "ready",
					Text:   strPtr("we watched armstrong step onto the ladder"),
				},
			},
		},
		WorldPins: []WorldPin{
			{
				WorldItemID:      worldItemID,
				UTCDate:          "1969-07-20",
				PinnedByUsername: "sam",
				PinnedUTC:        "2026-12-13T10:05:00Z",
			},
		},
	})
	if err != nil {
		t.Fatalf("WriteNewEntry (private): %v", err)
	}
	if err := WriteFileAtomic(filepath.Join(privDir, "media", mediaID, "original.flac"), []byte("hello audio"), 0o644); err != nil {
		t.Fatalf("write original.flac: %v", err)
	}

	// Verify optimistic locking rejects stale expectedRevision=0.
	revised := privEntry
	revised.Title = strPtr("Apollo Night Final Private")
	revised.Revision.CreatedUTC = "2026-12-13T10:10:00Z"
	if _, err := ReviseEntry(privDir, revised, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stale expectedRevision, got %v", err)
	}
	if _, err := ReviseEntry(privDir, revised, 1); err != nil {
		t.Fatalf("ReviseEntry v2: %v", err)
	}

	// Share private entry into family/ (stripping private entity/event/external link).
	sharedDir, sharedManifest, _, err := ShareEntryCopy(archDir, privDir, ShareOptions{
		TargetVisibility:     "family",
		AllowedEntityIDs:     map[string]bool{samEntID: true},
		KeepSharedEvent:      false,
		AllowedTimeStampRefs: map[string]bool{fmt.Sprintf("timestamp:event:%s", archEventID): true},
		AllowedExternalRefs:  map[string]bool{}, // unticked by default
		CreatedByUsername:    "sam",
		CreatedUTC:           "2026-12-13T10:15:00Z",
	})
	if err != nil {
		t.Fatalf("ShareEntryCopy: %v", err)
	}
	if len(sharedManifest.EntityIDs) != 1 || sharedManifest.EntityIDs[0] != samEntID {
		t.Fatalf("expected private entity stripped from shared copy, got %v", sharedManifest.EntityIDs)
	}
	if sharedManifest.SharedEventID != nil {
		t.Fatalf("expected private shared_event_id stripped, got %v", *sharedManifest.SharedEventID)
	}
	if len(sharedManifest.Links) != 1 || sharedManifest.Links[0].Ref != fmt.Sprintf("timestamp:event:%s", archEventID) {
		t.Fatalf("expected only allowed timestamp link preserved, got %+v", sharedManifest.Links)
	}
	// Verify media file was hard-linked/copied cleanly.
	if _, err := os.Stat(filepath.Join(sharedDir, filepath.FromSlash(*sharedManifest.Media[0].OriginalRelpath))); err != nil {
		t.Fatalf("shared media missing: %v", err)
	}

	// Also write a shared entry whose original was hard-deleted (orphan shared_from)
	// AND place it in the wrong folder (private/sam instead of family/) to verify Rule 4 reconciliation.
	orphanEntry := EntryManifest{
		ID:            newUUIDv7(t),
		ArchiveID:     archiveID,
		Revision:      RevisionInfo{CreatedUTC: "2026-12-13T10:20:00Z", CreatedByUsername: "sam"},
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "private", // written into private/sam first, then flipped on disk to simulate mismatch
		SharedFrom:    &SharedFrom{EntryID: deletedOrigID, SHA256: "deadbeef"},
		Times: TimesInfo{
			RecordedUTC:      "2026-12-13T10:20:00Z",
			RecordedTimezone: "UTC",
			DateAbout: DateAbout{
				DateSort: "1969-07-21", DateStart: "1969-07-21", DateEnd: "1969-07-21", Precision: "exact", Timezone: "UTC",
			},
		},
		Title: strPtr("Orphan Shared Copy"),
		Body:  strPtr("Original was hard-deleted."),
	}
	orphanDir, _, err := WriteNewEntry(archDir, orphanEntry, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry (orphan): %v", err)
	}
	// Flip manifest visibility to 'family' inside entry.json without moving folder.
	orphanEntry.SchemaVersion = 1
	orphanEntry.Revision.Version = 1
	orphanEntry.Visibility = "family"
	normalizeEntryManifest(&orphanEntry)
	rawOrphan, _ := MarshalCanonical(orphanEntry)
	if err := WriteFileAtomic(filepath.Join(orphanDir, "entry.json"), rawOrphan, 0o644); err != nil {
		t.Fatalf("rewrite orphan manifest: %v", err)
	}

	// Drop a stray exact atomic temp file to verify cleanup during Reindex.
	if err := os.WriteFile(filepath.Join(privDir, "entry.json.tmp-000000000001"), []byte("partial"), 0o644); err != nil {
		t.Fatalf("write stale tmp file: %v", err)
	}

	// Now run Reindex on a brand-new database (Exit Drill #1: total DB loss).
	cfg := config.Config{DataDir: dataDir}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("db.Open #1: %v", err)
	}
	rep1, err := Reindex(context.Background(), dataDir, sqlDB)
	if err != nil {
		t.Fatalf("Reindex #1: %v", err)
	}
	if rep1.Archives != 1 || rep1.Entries != 3 || rep1.Revisions != 4 || rep1.Entities != 2 || rep1.SharedEvents != 2 {
		t.Fatalf("unexpected report #1: %+v", rep1)
	}
	if rep1.UnclaimedUsersCreated != 2 || rep1.TempFilesCleaned != 1 || rep1.OrphanSharedFromNulled != 1 || rep1.ReconciledMoves != 1 {
		t.Fatalf("expected unclaimed=2, tmpCleaned=1, orphanNulled=1, reconciled=1; got %+v", rep1)
	}
	_ = sqlDB.Close()

	// Delete timestamp.db (and WAL/SHM) completely and rebuild from scratch!
	for _, suf := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(cfg.DBPath() + suf)
	}
	sqlDB2, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("db.Open #2: %v", err)
	}
	defer sqlDB2.Close()

	rep2, err := Reindex(context.Background(), dataDir, sqlDB2)
	if err != nil {
		t.Fatalf("Reindex #2: %v", err)
	}
	if rep2.Entries != 3 || rep2.ReconciledMoves != 0 || rep2.TempFilesCleaned != 0 {
		t.Fatalf("unexpected report #2: %+v", rep2)
	}

	// Verify FTS5 finds both the transcript word "armstrong" and world context word "tranquility".
	var ftsHits int
	if err := sqlDB2.QueryRow(`SELECT count(*) FROM entries_fts WHERE entries_fts MATCH 'armstrong'`).Scan(&ftsHits); err != nil || ftsHits != 2 {
		t.Fatalf("expected 2 FTS5 hits for transcript word 'armstrong' (private + shared), got %d (%v)", ftsHits, err)
	}
	var worldHits int
	if err := sqlDB2.QueryRow(`SELECT count(*) FROM entries_fts WHERE entries_fts MATCH 'tranquility'`).Scan(&worldHits); err != nil || worldHits != 2 {
		t.Fatalf("expected 2 FTS5 hits for world_text 'tranquility', got %d (%v)", worldHits, err)
	}

	// Verify orphan entry moved into family/ and kept shared_from_entry_id=NULL with hash preserved.
	var gotVis string
	var gotSharedFromID, gotSharedFromSHA *string
	if err := sqlDB2.QueryRow(`SELECT visibility, shared_from_entry_id, shared_from_sha256 FROM entries WHERE id = ?`, orphanEntry.ID).
		Scan(&gotVis, &gotSharedFromID, &gotSharedFromSHA); err != nil {
		t.Fatalf("query orphan entry: %v", err)
	}
	if gotVis != "family" || gotSharedFromID != nil || gotSharedFromSHA == nil || *gotSharedFromSHA != "deadbeef" {
		t.Fatalf("unexpected orphan row: vis=%s fromID=%v fromSHA=%v", gotVis, gotSharedFromID, gotSharedFromSHA)
	}
}

// TestCrashDrill25Revisions implements Exit Drill #5: 25 revisions plus simulated
// crashed temp files always leave readable canonical manifests and an unbroken
// prev_sha256 revision chain.
func TestCrashDrill25Revisions(t *testing.T) {
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	archiveID := newUUIDv7(t)
	archDir, err := InitArchive(dataDir, ArchiveManifest{
		ID:         archiveID,
		Slug:       "crash",
		Title:      "Crash Drill",
		Kind:       "personal",
		CreatedUTC: "2026-12-13T12:00:00Z",
		Members:    []ArchiveMember{{Username: "sam", Role: "owner"}},
	})
	if err != nil {
		t.Fatalf("InitArchive: %v", err)
	}

	base := EntryManifest{
		ID:            newUUIDv7(t),
		ArchiveID:     archiveID,
		Revision:      RevisionInfo{CreatedUTC: "2026-12-13T12:00:00Z", CreatedByUsername: "sam"},
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "private",
		Times: TimesInfo{
			RecordedUTC:      "2026-12-13T12:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        DateAbout{DateSort: "2026-12-13", DateStart: "2026-12-13", DateEnd: "2026-12-13", Precision: "exact", Timezone: "UTC"},
		},
		Title: strPtr("Rev 1"),
		Body:  strPtr("Iteration 1"),
	}
	entryDir, _, err := WriteNewEntry(archDir, base, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry: %v", err)
	}

	for rev := 1; rev < 25; rev++ {
		// Simulate an interrupted write leaving behind partial entry.json.tmp-<12hex> garbage.
		if err := os.WriteFile(filepath.Join(entryDir, fmt.Sprintf("entry.json.tmp-%012x", rev)), []byte("{truncated"), 0o644); err != nil {
			t.Fatalf("write simulated crash tmp: %v", err)
		}
		next := base
		next.Title = strPtr(fmt.Sprintf("Rev %d", rev+1))
		next.Body = strPtr(fmt.Sprintf("Iteration %d", rev+1))
		next.Revision.CreatedUTC = fmt.Sprintf("2026-12-13T12:%02d:00Z", rev)
		if _, err := ReviseEntry(entryDir, next, rev); err != nil {
			t.Fatalf("ReviseEntry v%d->v%d: %v", rev, rev+1, err)
		}
	}

	// Verify entry.json is readable, revision == 25, prev_sha256 matches v24 archive file.
	rawCur, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
	if err != nil {
		t.Fatalf("read final entry.json: %v", err)
	}
	var cur EntryManifest
	if err := json.Unmarshal(rawCur, &cur); err != nil {
		t.Fatalf("unmarshal final entry.json: %v", err)
	}
	if cur.Revision.Version != 25 || cur.Revision.PrevSHA256 == nil {
		t.Fatalf("expected revision 25 with prev_sha256, got %+v", cur.Revision)
	}
	rawV24, err := os.ReadFile(filepath.Join(entryDir, "revisions", "v24_2026-12-13T122300Z.json"))
	if err != nil {
		t.Fatalf("read archived v24: %v", err)
	}
	if SHA256Bytes(rawV24) != *cur.Revision.PrevSHA256 {
		t.Fatalf("prev_sha256 mismatch between v25 and v24")
	}

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	rep, err := Reindex(context.Background(), dataDir, sqlDB)
	if err != nil {
		t.Fatalf("Reindex after crash drill: %v", err)
	}
	if rep.Revisions != 25 || rep.TempFilesCleaned != 24 {
		t.Fatalf("expected 25 revisions and 24 cleaned temp files, got %+v", rep)
	}
}
