package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

func TestR5D5_ShareAndResharePreserveUnknownFields(t *testing.T) {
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

	extRef1 := "immich:asset:share-unk-1"
	srcM := EntryManifest{
		SchemaVersion: 1,
		ID:            mustUUID(t),
		ArchiveID:     archID,
		Type:          "photo",
		Provenance:    "imported",
		OwnerUsername: "sam",
		Visibility:    "private",
		Revision: RevisionInfo{
			Version:           1,
			CreatedUTC:        "2026-12-13T10:05:00Z",
			CreatedByUsername: "sam",
		},
		Times: TimesInfo{
			RecordedUTC:      "2026-12-13T10:05:00Z",
			RecordedTimezone: "UTC",
			DateAbout: DateAbout{
				DateSort:  "2026-12-13",
				DateStart: "2026-12-13",
				DateEnd:   "2026-12-13",
				Precision: "exact",
				Timezone:  "UTC",
			},
		},
		Title:    strPtrDur("Private Original"),
		Location: LocationInfo{Label: strPtrDur("Home")},
		Sources:  []SourceRef{{Citation: "Diary p.42"}},
		Links: []RecordLink{
			{Ref: "timestamp:entry:kept", Relation: "related"},
			{Ref: "timestamp:entry:priv-only", Relation: "supports"},
		},
		Media: []MediaManifest{{
			ID:          mustUUID(t),
			Role:        "primary",
			Origin:      "immich",
			ExternalRef: &extRef1,
			Mime:        "image/jpeg",
			Bytes:       123,
			SHA256:      strings.Repeat("a", 64),
		}},
		ExternalID: strPtrDur("src-ext-id"),
		Extensions: map[string]any{
			"org.example": map[string]any{
				"big_id": json.Number("9007199254740993"),
				"f":      json.Number("1.50"),
				"note":   "keep-ext",
			},
		},
	}
	srcDir, _, err := WriteNewEntry(archDir, srcM, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry: %v", err)
	}

	// Inject unknown top-level, nested (times.date_about, location, unlock, revision),
	// media item, source item, and link item fields into source entry.json on disk.
	rawSrc, err := os.ReadFile(filepath.Join(srcDir, "entry.json"))
	if err != nil {
		t.Fatalf("read src entry.json: %v", err)
	}
	var srcMap map[string]any
	if err := DecodeJSONUseNumber(rawSrc, &srcMap); err != nil {
		t.Fatalf("decode src: %v", err)
	}
	srcMap["certainty"] = "keep-top"
	srcMap["times"].(map[string]any)["captured_source"] = "keep-times-top"
	srcMap["times"].(map[string]any)["date_about"].(map[string]any)["calendar"] = "keep-cal"
	srcMap["location"].(map[string]any)["altitude_m"] = json.Number("412")
	srcMap["revision"].(map[string]any)["signer"] = "do-not-leak-signer"
	srcMap["media"].([]any)[0].(map[string]any)["exif_camera"] = "keep-cam-1"
	srcMap["sources"].([]any)[0].(map[string]any)["page"] = "keep-page"
	srcMap["links"].([]any)[0].(map[string]any)["link_note"] = "keep-kept-link"
	srcMap["links"].([]any)[1].(map[string]any)["link_note"] = "drop-priv-link"
	patBytes, err := MarshalCanonical(srcMap)
	if err != nil {
		t.Fatalf("marshal patched src: %v", err)
	}
	if err := WriteFileAtomic(filepath.Join(srcDir, "entry.json"), patBytes, 0o644); err != nil {
		t.Fatalf("write patched src: %v", err)
	}

	shareOpts := ShareOptions{
		TargetVisibility:     "family",
		AllowedTimeStampRefs: map[string]bool{"timestamp:entry:kept": true},
		CreatedByUsername:    "sam",
		CreatedUTC:           "2026-12-13T10:10:00Z",
	}
	sharedDir, _, _, err := ShareEntryCopy(archDir, srcDir, shareOpts)
	if err != nil {
		t.Fatalf("ShareEntryCopy: %v", err)
	}

	checkShared := func(stage string, wantExtraMed bool) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(sharedDir, "entry.json"))
		if err != nil {
			t.Fatalf("%s: read shared entry.json: %v", stage, err)
		}
		s := string(b)
		for _, want := range []string{"keep-top", "keep-times-top", "keep-cal", "412", "keep-cam-1", "keep-page", "keep-kept-link", "9007199254740993", "1.50", "keep-ext"} {
			if !strings.Contains(s, want) {
				t.Errorf("[R5-D5] %s: shared copy lost %q\ngot:\n%s", stage, want, s)
			}
		}
		if wantExtraMed && !strings.Contains(s, "keep-cam-2") {
			t.Errorf("[R5-D5] %s: shared copy lost newly added media unknown field keep-cam-2", stage)
		}
		for _, forbidden := range []string{"do-not-leak-signer", "drop-priv-link", "src-ext-id"} {
			if strings.Contains(s, forbidden) {
				t.Errorf("[R5-D5] %s: shared copy leaked %q", stage, forbidden)
			}
		}
		var out map[string]any
		if err := DecodeJSONUseNumber(b, &out); err != nil {
			t.Fatalf("%s: decode shared: %v", stage, err)
		}
		meds, _ := out["media"].([]any)
		if len(meds) == 0 {
			t.Fatalf("%s: expected media on shared copy", stage)
		}
		if meds[0].(map[string]any)["id"] == srcM.Media[0].ID {
			t.Errorf("%s: shared copy reused source media ID", stage)
		}
		if meds[0].(map[string]any)["exif_camera"] != "keep-cam-1" {
			t.Errorf("%s: remapped media item lost exif_camera", stage)
		}
	}

	checkShared("initial-share", false)

	// Revise source (updating title and adding a new media item + new top-level unknown field) then re-share.
	rawSrc2, _ := os.ReadFile(filepath.Join(srcDir, "entry.json"))
	var src2Map map[string]any
	_ = DecodeJSONUseNumber(rawSrc2, &src2Map)
	var src2 EntryManifest
	_ = DecodeJSONUseNumber(rawSrc2, &src2)
	src2.Body = strPtrDur("Updated body")
	extRef2 := "immich:asset:share-unk-2"
	src2.Media = append(src2.Media, MediaManifest{
		ID:          mustUUID(t),
		Role:        "attachment",
		Origin:      "immich",
		ExternalRef: &extRef2,
		Mime:        "image/png",
		Bytes:       456,
		SHA256:      strings.Repeat("b", 64),
	})
	src2.Revision.CreatedUTC = "2026-12-13T10:15:00Z"
	if _, err := ReviseEntry(srcDir, src2, 1); err != nil {
		t.Fatalf("ReviseEntry src: %v", err)
	}
	// Hand-add an unknown field on the second media item & top-level on source before re-share.
	rawSrc3, _ := os.ReadFile(filepath.Join(srcDir, "entry.json"))
	var src3Map map[string]any
	_ = DecodeJSONUseNumber(rawSrc3, &src3Map)
	src3Map["later_unknown"] = "added-before-reshare"
	src3Map["media"].([]any)[1].(map[string]any)["exif_camera"] = "keep-cam-2"
	b3, _ := MarshalCanonical(src3Map)
	if err := WriteFileAtomic(filepath.Join(srcDir, "entry.json"), b3, 0o644); err != nil {
		t.Fatalf("write src3: %v", err)
	}

	shareOpts.CreatedUTC = "2026-12-13T10:20:00Z"
	if _, _, _, err := ReviseSharedCopy(srcDir, sharedDir, 1, shareOpts); err != nil {
		t.Fatalf("ReviseSharedCopy: %v", err)
	}
	checkShared("re-share", true)
	afterReshare, _ := os.ReadFile(filepath.Join(sharedDir, "entry.json"))
	if !strings.Contains(string(afterReshare), "added-before-reshare") {
		t.Errorf("[R5-D5] re-share lost source unknown field added before re-share")
	}
}

func TestStep4_DuplicateImportIDsEntitiesAndEntriesDeterministic(t *testing.T) {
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

	// Phase A: seed DB with ent-b and pent-b holding external_ids first.
	entB := EntityManifest{
		ID:         "0195a8b3-bbbb-7000-8000-000000000002",
		Kind:       "person",
		Visibility: "archive",
		Name:       "Bob Later",
		ExternalID: strPtrDur("gedcom:I99"),
		CreatedUTC: "2026-12-13T10:00:00Z",
	}
	entA := EntityManifest{
		ID:         "0195a8b3-aaaa-7000-8000-000000000001",
		Kind:       "person",
		Visibility: "archive",
		Name:       "Alice Earlier",
		ExternalID: strPtrDur("gedcom:I99"),
		CreatedUTC: "2026-12-13T10:00:00Z",
	}
	pentB := EntityManifest{
		ID:            "0195a8b3-dddd-7000-8000-000000000002",
		Kind:          "person",
		Visibility:    "private",
		OwnerUsername: strPtrDur("sam"),
		Name:          "Priv Later",
		ExternalID:    strPtrDur("gedcom:P88"),
		CreatedUTC:    "2026-12-13T10:00:00Z",
	}
	pentA := EntityManifest{
		ID:            "0195a8b3-cccc-7000-8000-000000000001",
		Kind:          "person",
		Visibility:    "private",
		OwnerUsername: strPtrDur("sam"),
		Name:          "Priv Earlier",
		ExternalID:    strPtrDur("gedcom:P88"),
		CreatedUTC:    "2026-12-13T10:00:00Z",
	}

	writeCats := func(ents, priv []EntityManifest) {
		b1, _ := MarshalCanonical(EntitiesFile{Entities: ents, SharedEvents: []SharedEventManifest{}})
		if err := WriteFileAtomic(filepath.Join(archDir, "entities.json"), b1, 0o644); err != nil {
			t.Fatalf("write entities.json: %v", err)
		}
		b2, _ := MarshalCanonical(EntitiesFile{Entities: priv, SharedEvents: []SharedEventManifest{}})
		if err := WriteFileAtomic(filepath.Join(archDir, "private", "sam", "entities.json"), b2, 0o644); err != nil {
			t.Fatalf("write private entities.json: %v", err)
		}
	}
	writeCats([]EntityManifest{entB}, []EntityManifest{pentB})

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()
	locker := NewEntryLocker()
	if _, err := ReconcileStartup(context.Background(), dataDir, sqlDB, locker); err != nil {
		t.Fatalf("initial reconcile: %v", err)
	}

	// Put ent-b FIRST in JSON array and ent-a SECOND so array order != ID order.
	writeCats([]EntityManifest{entB, entA}, []EntityManifest{pentB, pentA})
	rep, err := ReconcileStartup(context.Background(), dataDir, sqlDB, locker)
	if err != nil {
		t.Fatalf("reconcile after dup entities: %v", err)
	}

	checkEnts := func(stage string, qDB *sql.DB, warns []string) {
		t.Helper()
		var aExt, bExt, paExt, pbExt sql.NullString
		if err := qDB.QueryRow(`SELECT external_id FROM entities WHERE id = ?`, entA.ID).Scan(&aExt); err != nil {
			t.Fatalf("%s: query entA: %v", stage, err)
		}
		if err := qDB.QueryRow(`SELECT external_id FROM entities WHERE id = ?`, entB.ID).Scan(&bExt); err != nil {
			t.Fatalf("%s: query entB: %v", stage, err)
		}
		if err := qDB.QueryRow(`SELECT external_id FROM entities WHERE id = ?`, pentA.ID).Scan(&paExt); err != nil {
			t.Fatalf("%s: query pentA: %v", stage, err)
		}
		if err := qDB.QueryRow(`SELECT external_id FROM entities WHERE id = ?`, pentB.ID).Scan(&pbExt); err != nil {
			t.Fatalf("%s: query pentB: %v", stage, err)
		}
		if !aExt.Valid || aExt.String != "gedcom:I99" || bExt.Valid {
			t.Errorf("%s: archive entity external_id mismatch: A=%v B=%v", stage, aExt, bExt)
		}
		if !paExt.Valid || paExt.String != "gedcom:P88" || pbExt.Valid {
			t.Errorf("%s: private entity external_id mismatch: pA=%v pB=%v", stage, paExt, pbExt)
		}
		foundArchWarn, foundPrivWarn := false, false
		for _, w := range warns {
			if strings.Contains(w, entA.ID) && strings.Contains(w, entB.ID) {
				foundArchWarn = true
			}
			if strings.Contains(w, pentA.ID) && strings.Contains(w, pentB.ID) {
				foundPrivWarn = true
			}
		}
		if !foundArchWarn || !foundPrivWarn {
			t.Errorf("%s: warnings missing both colliding entity IDs (arch=%v priv=%v warns=%v)", stage, foundArchWarn, foundPrivWarn, warns)
		}
	}
	checkEnts("startup reconcile", sqlDB, rep.Warnings)

	rebuiltPath := filepath.Join(t.TempDir(), "rebuilt.db")
	rebuiltDB, err := db.Open(rebuiltPath)
	if err != nil {
		t.Fatalf("open rebuilt: %v", err)
	}
	defer rebuiltDB.Close()
	rRep, err := Reindex(context.Background(), dataDir, rebuiltDB)
	if err != nil {
		t.Fatalf("Reindex: %v", err)
	}
	checkEnts("fresh rebuild", rebuiltDB, rRep.Warnings)
}

func TestStep4_R5D3_DuplicateMediaIDsOnReconcileMatchReindex(t *testing.T) {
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

	makeEntry := func(id, date string, meds []MediaManifest) (string, EntryManifest) {
		m := EntryManifest{
			SchemaVersion: 1,
			ID:            id,
			ArchiveID:     archID,
			Type:          "photo",
			Provenance:    "typed",
			OwnerUsername: "sam",
			Visibility:    "family",
			Revision: RevisionInfo{
				Version:           1,
				CreatedUTC:        "2026-12-13T10:00:00Z",
				CreatedByUsername: "sam",
			},
			Times: TimesInfo{
				RecordedUTC:      "2026-12-13T10:00:00Z",
				RecordedTimezone: "UTC",
				DateAbout: DateAbout{
					DateSort:  date,
					DateStart: date,
					DateEnd:   date,
					Precision: "exact",
					Timezone:  "UTC",
				},
			},
			Title: strPtrDur(id),
			Media: meds,
		}
		dir, _, wErr := WriteNewEntry(archDir, m, EntryState{})
		if wErr != nil {
			t.Fatalf("WriteNewEntry(%s): %v", id, wErr)
		}
		return dir, m
	}

	dupMediaID := "0195a8b3-1234-7000-8000-000000000999"
	intraID := "0195a8b3-5678-7000-8000-000000000777"
	extRef := "immich:asset:shared-med"

	earlyID := "0195a8b3-1111-7000-8000-000000000001"
	lateID := "0195a8b3-2222-7000-8000-000000000002"
	intraEntryID := "0195a8b3-3333-7000-8000-000000000003"

	earlyDir, earlyM := makeEntry(earlyID, "2026-01-01", nil)
	_, _ = makeEntry(lateID, "2026-01-02", []MediaManifest{{
		ID: dupMediaID, Role: "primary", Origin: "immich", ExternalRef: &extRef, Mime: "image/jpeg", Bytes: 10, SHA256: strings.Repeat("a", 64),
	}})
	_, _ = makeEntry(intraEntryID, "2026-01-03", []MediaManifest{
		{ID: intraID, Role: "primary", Origin: "immich", ExternalRef: &extRef, Mime: "image/jpeg", Bytes: 10, SHA256: strings.Repeat("b", 64)},
		{ID: intraID, Role: "attachment", Origin: "immich", ExternalRef: &extRef, Mime: "image/jpeg", Bytes: 10, SHA256: strings.Repeat("c", 64)},
	})

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()
	locker := NewEntryLocker()
	if _, err := ReconcileStartup(context.Background(), dataDir, sqlDB, locker); err != nil {
		t.Fatalf("initial reconcile: %v", err)
	}

	// Now hand-edit "early" (sorts earlier) to also claim dupMediaID!
	earlyM.Media = []MediaManifest{{
		ID: dupMediaID, Role: "primary", Origin: "immich", ExternalRef: &extRef, Mime: "image/jpeg", Bytes: 10, SHA256: strings.Repeat("a", 64),
	}}
	b, _ := MarshalCanonical(earlyM)
	if err := WriteFileAtomic(filepath.Join(earlyDir, "entry.json"), b, 0o644); err != nil {
		t.Fatalf("overwrite early entry.json: %v", err)
	}

	rep, err := ReconcileStartup(context.Background(), dataDir, sqlDB, locker)
	if err != nil {
		t.Fatalf("reconcile with dup media: %v", err)
	}
	for _, w := range rep.Warnings {
		if strings.Contains(w, "UNIQUE constraint failed") {
			t.Errorf("[R5-D3] reconcile hit UNIQUE constraint failure instead of deterministic media dedup: %s", w)
		}
	}

	var ownerEntry string
	if err := sqlDB.QueryRow(`SELECT entry_id FROM media_assets WHERE id = ?`, dupMediaID).Scan(&ownerEntry); err != nil {
		t.Fatalf("query dupMediaID owner: %v", err)
	}
	if ownerEntry != earlyID {
		t.Errorf("[R5-D3] expected earlier path entry %s to own dupMediaID, got %s", earlyID, ownerEntry)
	}

	// Verify fresh Reindex agrees completely.
	rebuiltDB, err := db.Open(filepath.Join(t.TempDir(), "rebuilt.db"))
	if err != nil {
		t.Fatalf("open rebuilt: %v", err)
	}
	defer rebuiltDB.Close()
	if _, err := Reindex(context.Background(), dataDir, rebuiltDB); err != nil {
		t.Fatalf("Reindex: %v", err)
	}
	var rebuiltOwner string
	if err := rebuiltDB.QueryRow(`SELECT entry_id FROM media_assets WHERE id = ?`, dupMediaID).Scan(&rebuiltOwner); err != nil {
		t.Fatalf("query rebuilt dupMediaID owner: %v", err)
	}
	if rebuiltOwner != ownerEntry {
		t.Errorf("[R5-D3] live (%s) != rebuilt (%s) for media_assets ownership", ownerEntry, rebuiltOwner)
	}
}

func TestStep5_R5D2_MalformedEncryptionFailsClosed(t *testing.T) {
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

	cases := []struct {
		name string
		enc  any
	}{
		{"empty_object", map[string]any{}},
		{"empty_mode", map[string]any{"mode": ""}},
		{"numeric_mode", map[string]any{"mode": 123}},
		{"payload_without_mode", map[string]any{"payload_relpath": "payload.json.age"}},
		{"none_mode_with_payload", map[string]any{"mode": "none", "payload_relpath": "payload.json.age"}},
		{"age_without_payload", map[string]any{"mode": "age-scrypt-v1"}},
		{"age_bad_sha_type", map[string]any{"mode": "age-scrypt-v1", "payload_relpath": "payload.json.age", "payload_sha256": 42}},
		{"non_object", "encrypted"},
	}

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()
	locker := NewEntryLocker()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eid := mustUUID(t)
			m := EntryManifest{
				SchemaVersion: 1,
				ID:            eid,
				ArchiveID:     archID,
				Type:          "text",
				Provenance:    "typed",
				OwnerUsername: "sam",
				Visibility:    "family",
				Revision:      RevisionInfo{Version: 1, CreatedUTC: "2026-12-13T10:00:00Z", CreatedByUsername: "sam"},
				Times: TimesInfo{
					RecordedUTC:      "2026-12-13T10:00:00Z",
					RecordedTimezone: "UTC",
					DateAbout: DateAbout{
						DateSort: "2026-12-14", DateStart: "2026-12-14", DateEnd: "2026-12-14", Precision: "exact", Timezone: "UTC",
					},
				},
				Title: strPtrDur("Secret Before Edit"),
				Body:  strPtrDur("Sensitive body text"),
			}
			eDir, _, wErr := WriteNewEntry(archDir, m, EntryState{})
			if wErr != nil {
				t.Fatalf("WriteNewEntry: %v", wErr)
			}
			// Index initially as family plaintext.
			if _, err := ReconcileStartup(context.Background(), dataDir, sqlDB, locker); err != nil {
				t.Fatalf("initial reconcile: %v", err)
			}

			// Hand-edit entry.json on disk to inject malformed encryption block.
			raw, _ := os.ReadFile(filepath.Join(eDir, "entry.json"))
			var obj map[string]any
			_ = DecodeJSONUseNumber(raw, &obj)
			obj["encryption"] = tc.enc
			patched, _ := MarshalCanonical(obj)
			if err := WriteFileAtomic(filepath.Join(eDir, "entry.json"), patched, 0o644); err != nil {
				t.Fatalf("overwrite entry.json: %v", err)
			}

			parsed := ParseEntryForIndex(patched)
			if !parsed.AccessFailClosed || !parsed.ReadOnly || parsed.EffectiveVisibility != "private" {
				t.Errorf("[R5-D2] %s: ParseEntryForIndex failed open: AccessFailClosed=%v ReadOnly=%v EffectiveVis=%q",
					tc.name, parsed.AccessFailClosed, parsed.ReadOnly, parsed.EffectiveVisibility)
			}
			if parsed.Manifest.Encryption == nil || parsed.Manifest.Encryption.Mode == "" || parsed.Manifest.Encryption.Mode == "none" {
				t.Errorf("[R5-D2] %s: parsed Encryption dropped/none: %+v", tc.name, parsed.Manifest.Encryption)
			}

			if _, err := ReconcileStartup(context.Background(), dataDir, sqlDB, locker); err != nil {
				t.Fatalf("reconcile after malformed encryption: %v", err)
			}
			var vis, encMode string
			var ro int
			var title, body sql.NullString
			if err := sqlDB.QueryRow(`SELECT visibility, encryption_mode, read_only, title, body FROM entries WHERE id = ?`, eid).
				Scan(&vis, &encMode, &ro, &title, &body); err != nil {
				t.Fatalf("query entry: %v", err)
			}
			if vis != "private" || ro != 1 || encMode == "none" || title.Valid || body.Valid {
				t.Errorf("[R5-D2] %s: SQLite stayed open: vis=%q ro=%d encMode=%q title=%v body=%v",
					tc.name, vis, ro, encMode, title, body)
			}
		})
	}
}

func TestStep6_R5D6_CatalogUnknownWarningsAndEmptyYearCleanup(t *testing.T) {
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

	// (a) Unknown catalog values emit warnings in BOTH ReconcileStartup and Reindex,
	// while still indexing the records without failing or marking read-only.
	badPrec := "decade"
	badPub := "not-valid-hex"
	entID := mustUUID(t)
	evID := mustUUID(t)
	cat := EntitiesFile{
		Entities: []EntityManifest{{
			ID:          entID,
			Kind:        "spaceship",
			Visibility:  "archive",
			Name:        "Enterprise",
			Birth:       &FuzzyDate{Precision: &badPrec},
			NostrPubkey: &badPub,
			CreatedUTC:  "2026-12-13T10:00:00Z",
		}},
		SharedEvents: []SharedEventManifest{{
			ID:            evID,
			Visibility:    "archive",
			Title:         "Century Event",
			DateSort:      "2000-01-01",
			DateStart:     "2000-01-01",
			DateEnd:       "2000-01-01",
			DatePrecision: "century",
		}},
	}
	b, _ := MarshalCanonical(cat)
	if err := WriteFileAtomic(filepath.Join(archDir, "entities.json"), b, 0o644); err != nil {
		t.Fatalf("write entities.json: %v", err)
	}

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	checkCatWarnings := func(stage string, qDB *sql.DB, warns []string) {
		t.Helper()
		var cntEnt, cntEv int
		_ = qDB.QueryRow(`SELECT COUNT(*) FROM entities WHERE id = ?`, entID).Scan(&cntEnt)
		_ = qDB.QueryRow(`SELECT COUNT(*) FROM shared_events WHERE id = ?`, evID).Scan(&cntEv)
		if cntEnt != 1 || cntEv != 1 {
			t.Errorf("[R5-D6a] %s: expected unknown catalog records to be indexed cleanly, got ent=%d ev=%d", stage, cntEnt, cntEv)
		}
		joined := strings.Join(warns, "\n")
		for _, want := range []string{entID, "spaceship", "decade", "not-valid-hex", evID, "century"} {
			if !strings.Contains(joined, want) {
				t.Errorf("[R5-D6a] %s: expected warning mentioning %q; got warnings:\n%s", stage, want, joined)
			}
		}
	}

	recRep, err := ReconcileStartup(context.Background(), dataDir, sqlDB, NewEntryLocker())
	if err != nil {
		t.Fatalf("ReconcileStartup: %v", err)
	}
	checkCatWarnings("reconcile", sqlDB, recRep.Warnings)

	rebuiltDB, err := db.Open(filepath.Join(t.TempDir(), "rebuilt.db"))
	if err != nil {
		t.Fatalf("open rebuilt: %v", err)
	}
	defer rebuiltDB.Close()
	rRep, err := Reindex(context.Background(), dataDir, rebuiltDB)
	if err != nil {
		t.Fatalf("Reindex: %v", err)
	}
	checkCatWarnings("reindex", rebuiltDB, rRep.Warnings)

	// (b) RemoveEntryDirAndEmptyYear & EntryDirSnapshot.Rollback clean empty <YYYY>
	// directories while keeping non-empty <YYYY> directories intact.
	if err := RemoveEntryDirAndEmptyYear(filepath.Join(archDir, "family", "1988", "1988-01-01_fake")); err != nil {
		t.Fatalf("RemoveEntryDirAndEmptyYear missing: %v", err)
	}
	emptyEntryDir := filepath.Join(archDir, "family", "1989", "1989-02-02_"+mustUUID(t))
	if err := os.MkdirAll(filepath.Join(emptyEntryDir, "revisions"), 0o755); err != nil {
		t.Fatalf("mkdir emptyEntryDir: %v", err)
	}
	if err := RemoveEntryDirAndEmptyYear(emptyEntryDir); err != nil {
		t.Fatalf("RemoveEntryDirAndEmptyYear: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archDir, "family", "1989")); !os.IsNotExist(err) {
		t.Errorf("[R5-D6b] empty <YYYY> directory 1989 was not cleaned up (stat err=%v)", err)
	}

	// Verify MoveEntryForVisibility + EntryDirSnapshot.Rollback cleans up brand-new target <YYYY>.
	privM := EntryManifest{
		SchemaVersion: 1,
		ID:            mustUUID(t),
		ArchiveID:     archID,
		Type:          "text",
		Provenance:    "typed",
		OwnerUsername: "sam",
		Visibility:    "family",
		Revision:      RevisionInfo{Version: 1, CreatedUTC: "2026-12-13T10:00:00Z", CreatedByUsername: "sam"},
		Times: TimesInfo{
			RecordedUTC:      "2026-12-13T10:00:00Z",
			RecordedTimezone: "UTC",
			DateAbout:        DateAbout{DateSort: "1991-05-05", DateStart: "1991-05-05", DateEnd: "1991-05-05", Precision: "exact", Timezone: "UTC"},
		},
	}
	origDir, _, err := WriteNewEntry(archDir, privM, EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry 1991: %v", err)
	}
	snap, err := CaptureEntryDirSnapshot(origDir)
	if err != nil {
		t.Fatalf("CaptureEntryDirSnapshot: %v", err)
	}
	movedDir, err := MoveEntryForVisibility(archDir, origDir, "private", "sam")
	if err != nil {
		t.Fatalf("MoveEntryForVisibility: %v", err)
	}
	snap.Rollback(movedDir, origDir)
	if _, err := os.Stat(filepath.Join(archDir, "private", "sam", "1991")); !os.IsNotExist(err) {
		t.Errorf("[R5-D6b] rollback after move left empty private/sam/1991 dir behind (err=%v)", err)
	}

	// Non-empty <YYYY> dir must remain intact when removing one of two entries.
	otherM := privM
	otherM.ID = mustUUID(t)
	if _, _, err := WriteNewEntry(archDir, otherM, EntryState{}); err != nil {
		t.Fatalf("WriteNewEntry sibling: %v", err)
	}
	if err := RemoveEntryDirAndEmptyYear(origDir); err != nil {
		t.Fatalf("RemoveEntryDirAndEmptyYear sibling: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archDir, "family", "1991")); err != nil {
		t.Errorf("[R5-D6b] non-empty 1991 directory disappeared unexpectedly: %v", err)
	}

	// Failed ShareEntryCopy after destDir creation (e.g. missing local media? validate before;
	// force failure during LinkOrCopy/write by making destDir unwritable? Wait: test write failure via invalid target or hook).
	// Direct helper RemoveEntryDirAndEmptyYear is wired in ShareEntryCopy & WriteNewEntry defer.
}
