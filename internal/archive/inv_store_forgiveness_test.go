package archive

// Storage invariants at the archive layer (INVARIANTS.md §1.1, §1.4, §1.6):
// nothing parseable ever leaves archives/, only unparseable files are
// quarantined (into a 0700 folder), duplicate folders resolve to the highest
// revision, uncommitted hard-deletes survive reindex/restore, unknown fields
// survive every rewrite.
//
// All top-level identifiers start with invStore / TestInvStore.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/db"
)

const (
	invStoreArchID = "0195a8a0-0000-7000-8000-000000000001"
	invStoreGoodID = "0195a8b2-0000-7000-8000-00000000000a"
	invStoreOddID  = "0195a8b2-0000-7000-8000-00000000000b"
)

// invStoreFixture creates <data>/archives/family with members sam (owner) and
// alex (contributor) and returns (dataDir, archDir).
func invStoreFixture(t *testing.T) (string, string) {
	t.Helper()
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, "archives"), 0o755); err != nil {
		t.Fatal(err)
	}
	archDir, err := InitArchive(data, ArchiveManifest{ID: invStoreArchID, Slug: "family", Title: "Family", Kind: "family", WorldContextEnabled: true,
		CreatedUTC: "2026-01-01T00:00:00Z", Members: []ArchiveMember{{Username: "sam", Role: "owner"}, {Username: "alex", Role: "contributor"}}})
	if err != nil {
		t.Fatal(err)
	}
	return data, archDir
}

// invStoreManifestMap returns a valid v1 entry.json as a generic map.
func invStoreManifestMap(id, vis, owner, title string) map[string]any {
	return map[string]any{
		"schema_version": 1, "id": id, "archive_id": invStoreArchID,
		"revision": map[string]any{"version": 1, "prev_sha256": nil, "created_utc": "2026-01-01T00:00:00Z", "created_by_username": owner, "drafted_by": nil},
		"type":     "text", "provenance": "typed", "owner_username": owner, "author_entity_id": nil, "visibility": vis,
		"shared_from": nil, "unlock": map[string]any{"at_utc": nil}, "encryption": nil,
		"times": map[string]any{"recorded_utc": "2026-01-01T00:00:00Z", "recorded_timezone": "UTC",
			"date_about": map[string]any{"date_sort": "2020-01-01", "date_start": "2020-01-01", "date_end": "2020-01-01", "precision": "exact", "timezone": "UTC", "display_label": nil}},
		"title": title, "body": "b", "caption": nil, "location": map[string]any{"label": nil, "lat": nil, "lon": nil},
		"tags": []any{}, "entity_ids": []any{}, "shared_event_id": nil, "links": []any{}, "sources": []any{}, "media": []any{},
		"transcript_corrections": nil, "external_id": nil, "extensions": map[string]any{},
	}
}

// invStoreWriteManifest writes m as <bucket>/<year>/<date>_<id>/entry.json and returns its path.
func invStoreWriteManifest(t *testing.T, archDir, bucketRel string, m map[string]any) string {
	t.Helper()
	ds := "2020-01-01"
	if times, ok := m["times"].(map[string]any); ok {
		if da, ok := times["date_about"].(map[string]any); ok {
			if s, ok := da["date_sort"].(string); ok && len(s) == 10 {
				ds = s
			}
		}
	}
	id, _ := m["id"].(string)
	dir := filepath.Join(archDir, filepath.FromSlash(bucketRel), ds[:4], ds+"_"+id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	p := filepath.Join(dir, "entry.json")
	if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func invStoreOpenDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func invStoreQuarantined(data string) []string {
	var out []string
	_ = filepath.WalkDir(filepath.Join(data, "quarantine"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, filepath.Base(p))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func invStoreHasEntry(t *testing.T, d *sql.DB, id string) bool {
	t.Helper()
	var n int
	_ = d.QueryRow(`SELECT count(*) FROM entries WHERE id=?`, id).Scan(&n)
	return n == 1
}

// TestInvStoreParseableEntriesNeverLeaveArchives: every parseable entry.json,
// however unusual, stays byte-identical in place through reindex, restore
// (= reindex over an old DB) and reconcile, and is indexed read-only (R3-N1,
// R2-B7, rule 9). Shapes include what commit 1ce2e91 actually wrote.
func TestInvStoreParseableEntriesNeverLeaveArchives(t *testing.T) {
	type tcase struct {
		mutate  func(m map[string]any)
		indexed bool // must also appear in entries (not just stay on disk)
	}
	da := func(m map[string]any) map[string]any {
		return m["times"].(map[string]any)["date_about"].(map[string]any)
	}
	cases := map[string]tcase{
		"future-type-letter":     {func(m map[string]any) { m["type"] = "letter" }, true},
		"precision-circa":        {func(m map[string]any) { da(m)["precision"] = "circa" }, true},
		"provenance-transcribed": {func(m map[string]any) { m["provenance"] = "transcribed" }, true},
		"link-url-ref": {func(m map[string]any) {
			m["links"] = []any{map[string]any{"ref": "https://example.com/x", "relation": "about"}}
		}, true},
		"schema-version-2":    {func(m map[string]any) { m["schema_version"] = 2; m["v2_only_field"] = map[string]any{"keep": true} }, true},
		"null-date-timezone":  {func(m map[string]any) { da(m)["timezone"] = nil }, true},
		"missing-recorded-tz": {func(m map[string]any) { delete(m["times"].(map[string]any), "recorded_timezone") }, true},
		"unknown-fields-everywhere": {func(m map[string]any) {
			m["certainty"] = "high"
			m["location"].(map[string]any)["altitude_m"] = 12
			da(m)["calendar"] = "julian"
		}, true},
		"dangling-refs": {func(m map[string]any) {
			m["entity_ids"] = []any{"0195a8b3-dead-7000-8000-000000000001"}
			m["shared_event_id"] = "0195a8b3-dead-7000-8000-000000000002"
			m["author_entity_id"] = "0195a8b3-dead-7000-8000-000000000003"
		}, true},
		// Written by 1ce2e91 (accepted then, rejected by HEAD's write validator).
		"1ce2e91-immich-media-null-external-ref": {func(m map[string]any) {
			m["type"] = "photo"
			m["media"] = []any{map[string]any{"id": "0195a8b3-1111-7000-8000-0000000000ab", "role": "primary", "origin": "immich", "external_ref": nil, "original_relpath": nil, "mime": "image/jpeg", "bytes": 1, "sha256": strings.Repeat("a", 64)}}
		}, true},
		"1ce2e91-local-media-null-relpath": {func(m map[string]any) {
			m["type"] = "audio"
			m["media"] = []any{map[string]any{"id": "0195a8b3-1111-7000-8000-0000000000ac", "role": "primary", "origin": "local", "external_ref": nil, "original_relpath": nil, "mime": "audio/mp4", "bytes": 1, "sha256": strings.Repeat("a", 64)}}
		}, true},
		"unknown-media-origin-and-role": {func(m map[string]any) {
			m["media"] = []any{map[string]any{"id": "0195a8b3-1111-7000-8000-0000000000ad", "role": "cover", "origin": "s3", "external_ref": "s3://b/k", "original_relpath": nil, "mime": "image/png", "bytes": 1, "sha256": strings.Repeat("a", 64)}}
		}, true},
		// Unknown visibility: SCHEMA §6 case 2 + fail closed: indexed read-only and owner-only, never moved.
		"unknown-visibility": {func(m map[string]any) { m["visibility"] = "household" }, true},
		// R4-S10 shapes: a field of an unexpected type is still "parses but doesn't validate".
		"tags-not-a-list": {func(m map[string]any) { m["tags"] = "letters" }, true},
	}
	names := make([]string, 0, len(cases))
	for k := range cases {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		tc := cases[name]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data, archDir := invStoreFixture(t)
			invStoreWriteManifest(t, archDir, "family", invStoreManifestMap(invStoreGoodID, "family", "sam", "good"))
			odd := invStoreManifestMap(invStoreOddID, "family", "sam", "odd "+name)
			tc.mutate(odd)
			oddPath := invStoreWriteManifest(t, archDir, "family", odd)
			want, _ := os.ReadFile(oddPath)

			check := func(stage string, d *sql.DB) {
				t.Helper()
				got, err := os.ReadFile(oddPath)
				if err != nil {
					t.Errorf("[R3-N1] %s: parseable entry.json (%s) left archives/: %v; quarantine=%v", stage, name, err, invStoreQuarantined(data))
				} else if !bytes.Equal(got, want) {
					t.Errorf("[R3-N1] %s: parseable entry.json (%s) was rewritten in place", stage, name)
				}
				if q := invStoreQuarantined(data); len(q) > 0 {
					t.Errorf("[R3-N1] %s: quarantine must stay empty for parseable input (%s), has %v", stage, name, q)
				}
				if d != nil && tc.indexed && !invStoreHasEntry(t, d, invStoreOddID) {
					t.Errorf("[R3-N1] %s: parseable entry (%s) was not indexed read-only; it vanished from the family timeline", stage, name)
				}
				if d != nil && !invStoreHasEntry(t, d, invStoreGoodID) {
					t.Errorf("[R2-B7] %s: healthy sibling entry was not indexed", stage)
				}
			}

			// 1) timestamp reindex into a fresh DB.
			d1 := invStoreOpenDB(t)
			rep, err := Reindex(context.Background(), data, d1)
			if err != nil {
				t.Fatalf("[R2-B7] reindex aborted on one unusual entry (%s): %v", name, err)
			}
			check("reindex", d1)
			if t.Failed() {
				t.Logf("reindex warnings: %v", rep.Warnings)
			}

			// 2) timestamp restore = restore an older backup, then full reindex.
			d2 := invStoreOpenDB(t)
			if _, err := Reindex(context.Background(), data, d2); err != nil {
				t.Fatalf("[R2-B7] restore-path reindex failed: %v", err)
			}
			check("restore", d2)

			// 3) serve startup reconcile.
			if _, err := ReconcileStartup(context.Background(), data, d1, NewEntryLocker()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			check("reconcile", nil)
		})
	}
}

// TestInvStoreOnlyUnparseableIsQuarantined: torn JSON is COPIED (never
// moved) byte-for-byte into a 0700 data/quarantine with 0600 files and the
// original stays where it was; a manifest without a usable identity is
// skipped with a warning and NOT copied; the rest of the archive is still
// indexed (R4-S1, R2-B7, R1-#10, lower item "quarantine is 0755 and receives
// private manifests"; SCHEMA §6 cases 1 and 2).
func TestInvStoreOnlyUnparseableIsQuarantined(t *testing.T) {
	data, archDir := invStoreFixture(t)
	invStoreWriteManifest(t, archDir, "family", invStoreManifestMap(invStoreGoodID, "family", "sam", "good"))
	torn := invStoreWriteManifest(t, archDir, "private/sam", invStoreManifestMap(invStoreOddID, "private", "sam", "torn private"))
	tornBytes := []byte(`{"schema_version": 1, "id": "` + invStoreOddID + `", "title": "SECRET torn`)
	if err := os.WriteFile(torn, tornBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	noID := invStoreManifestMap("", "family", "sam", "no id")
	noID["id"] = "0195a8b2-0000-7000-8000-00000000000c"
	noIDPath := invStoreWriteManifest(t, archDir, "family", noID)
	invStoreEditJSONFile(t, noIDPath, func(m map[string]any) { delete(m, "id") })
	noIDBytes, _ := os.ReadFile(noIDPath)

	d := invStoreOpenDB(t)
	rep, err := Reindex(context.Background(), data, d)
	if err != nil {
		t.Fatalf("[R1-#10] reindex aborted on unparseable input: %v", err)
	}
	if !invStoreHasEntry(t, d, invStoreGoodID) {
		t.Errorf("[R1-#10] healthy entry not indexed next to unparseable ones; warnings=%v", rep.Warnings)
	}
	if got, err := os.ReadFile(torn); err != nil || !bytes.Equal(got, tornBytes) {
		t.Errorf("[R4-S1] the unparseable entry.json must stay where it was, byte-identical; quarantine copies (err=%v)", err)
	}
	if got, err := os.ReadFile(noIDPath); err != nil || !bytes.Equal(got, noIDBytes) {
		t.Errorf("[R4-S1] a parseable entry.json without an id left its place or was rewritten (err=%v)", err)
	}
	if !invStoreWarned(rep.Warnings, invStoreOddID) {
		t.Errorf("[R4-S1] the unparseable entry was not reported in the reindex warnings: %v", rep.Warnings)
	}
	if !invStoreWarned(rep.Warnings, "0195a8b2-0000-7000-8000-00000000000c") {
		t.Errorf("[R4-S1] the entry without a usable identity was skipped silently; it must be a warning: %v", rep.Warnings)
	}
	q := invStoreQuarantined(data)
	if len(q) == 0 {
		t.Errorf("[R2-B7] unparseable entry.json was not copied to quarantine (bad files must be kept, not ignored); warnings=%v", rep.Warnings)
	}
	found, noIDCopied := false, false
	_ = filepath.WalkDir(filepath.Join(data, "quarantine"), func(p string, de fs.DirEntry, err error) error {
		if err == nil && !de.IsDir() {
			b, _ := os.ReadFile(p)
			if bytes.Equal(b, tornBytes) {
				found = true
			}
			if bytes.Equal(b, noIDBytes) {
				noIDCopied = true
			}
		}
		return nil
	})
	if !found {
		t.Errorf("[R2-B7] quarantine does not hold the torn file byte-for-byte; quarantine=%v", q)
	}
	if noIDCopied {
		t.Errorf("[R4-S1] a parseable entry without a usable identity was copied to quarantine; SCHEMA §6 says nothing is copied")
	}
	if fi, err := os.Stat(filepath.Join(data, "quarantine")); err == nil {
		if perm := fi.Mode().Perm(); perm != 0o700 {
			t.Errorf("[R3-L-quarantine-perms] data/quarantine is %v; it receives private manifests and must be 0700", perm)
		}
	}
	_ = filepath.WalkDir(filepath.Join(data, "quarantine"), func(p string, de fs.DirEntry, err error) error {
		if err == nil && !de.IsDir() {
			if fi, e := de.Info(); e == nil && fi.Mode().Perm() != 0o600 {
				t.Errorf("[R3-L-quarantine-perms] quarantined file %s has mode %v, want 0600", de.Name(), fi.Mode().Perm())
			}
		}
		return nil
	})
}

func invStoreEditJSONFile(t *testing.T, path string, f func(m map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := DecodeJSONUseNumber(raw, &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// invStoreTwoRevisionEntry writes v1 then revises to v2 through the real store
// functions and returns the entry folder.
func invStoreTwoRevisionEntry(t *testing.T, archDir string) string {
	t.Helper()
	title := "v1"
	m := EntryManifest{ID: invStoreGoodID, ArchiveID: invStoreArchID, Type: "text", Provenance: "typed", OwnerUsername: "sam", Visibility: "family",
		Revision: RevisionInfo{CreatedUTC: "2026-01-01T00:00:00Z", CreatedByUsername: "sam"},
		Times:    TimesInfo{RecordedUTC: "2026-01-01T00:00:00Z", RecordedTimezone: "UTC", DateAbout: DateAbout{DateSort: "1990-05-06", DateStart: "1990-05-06", DateEnd: "1990-05-06", Precision: "exact", Timezone: "UTC"}},
		Title:    &title}
	dir, _, err := WriteNewEntry(archDir, m, EntryState{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "entry.json"))
	var cur EntryManifest
	_ = DecodeJSONUseNumber(raw, &cur)
	t2 := "v2 current"
	cur.Title = &t2
	cur.Revision.CreatedUTC = "2026-01-02T00:00:00Z"
	if _, err := ReviseEntry(dir, cur, 1); err != nil {
		t.Fatal(err)
	}
	return dir
}

// invStoreStaleCopy places a copy of v1 in another folder for the same ID.
// sortFirst puts it before the real folder in path order (what tripped R3-N3).
func invStoreStaleCopy(t *testing.T, archDir, entryDir string, sortFirst bool) string {
	t.Helper()
	revs, _ := filepath.Glob(filepath.Join(entryDir, "revisions", "v1_*.json"))
	if len(revs) != 1 {
		t.Fatalf("expected one v1 revision, got %v", revs)
	}
	b, _ := os.ReadFile(revs[0])
	name := "1989/1989-01-01_" + invStoreGoodID
	if !sortFirst {
		name = "2999/2999-01-01_" + invStoreGoodID
	}
	cp := filepath.Join(archDir, "family", filepath.FromSlash(name))
	if err := os.MkdirAll(cp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cp, "entry.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return cp
}

// TestInvStoreDuplicateFoldersHighestRevisionWins: two folders hold one entry
// ID; reindex and reconcile must both keep the highest revision.version,
// whatever the path order and whatever the DB currently points at (R3-N3,
// R2-C10).
func TestInvStoreDuplicateFoldersHighestRevisionWins(t *testing.T) {
	for _, sortFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("stale-sorts-first=%v", sortFirst), func(t *testing.T) {
			data, archDir := invStoreFixture(t)
			dir := invStoreTwoRevisionEntry(t, archDir)
			invStoreStaleCopy(t, archDir, dir, sortFirst)
			wantRel, _ := RelSlash(archDir, filepath.Join(dir, "entry.json"))

			d := invStoreOpenDB(t)
			rep, err := Reindex(context.Background(), data, d)
			if err != nil {
				t.Fatalf("[R3-N3] reindex aborted on duplicate folders: %v", err)
			}
			var rev int
			var rel, title string
			_ = d.QueryRow(`SELECT current_revision, manifest_relpath, title FROM entries WHERE id=?`, invStoreGoodID).Scan(&rev, &rel, &title)
			if rev != 2 || rel != wantRel {
				t.Errorf("[R3-N3] reindex kept the stale copy: rev=%d rel=%s title=%q (want rev 2 at %s)", rev, rel, title, wantRel)
			}
			if !invStoreWarned(rep.Warnings, invStoreGoodID) {
				t.Errorf("[R3-N3] reindex resolved duplicate folders for %s without a warning", invStoreGoodID)
			}
			if _, err := os.Stat(filepath.Join(dir, "entry.json")); err != nil {
				t.Errorf("[R3-N1] current revision left archives/ during duplicate resolution: %v", err)
			}

			// Reconcile from an empty DB and from a DB pointing at the stale copy.
			for _, start := range []string{"empty-db", "db-points-at-stale"} {
				d2 := invStoreOpenDB(t)
				if start == "db-points-at-stale" {
					if _, err := Reindex(context.Background(), data, d2); err != nil {
						t.Fatal(err)
					}
					staleRel := "family/1989/1989-01-01_" + invStoreGoodID + "/entry.json"
					if !sortFirst {
						staleRel = "family/2999/2999-01-01_" + invStoreGoodID + "/entry.json"
					}
					_, _ = d2.Exec(`UPDATE entries SET manifest_relpath=?, current_revision=1 WHERE id=?`, staleRel, invStoreGoodID)
				} else {
					invStoreSeedArchiveRow(t, d2)
				}
				for pass := 1; pass <= 2; pass++ {
					rrep, err := ReconcileStartup(context.Background(), data, d2, NewEntryLocker())
					if err != nil {
						t.Fatal(err)
					}
					_ = d2.QueryRow(`SELECT current_revision, manifest_relpath FROM entries WHERE id=?`, invStoreGoodID).Scan(&rev, &rel)
					if rev != 2 || rel != wantRel {
						t.Errorf("[R3-N3] reconcile (%s, pass %d) kept the stale copy: rev=%d rel=%s (want rev 2 at %s); warnings=%v", start, pass, rev, rel, wantRel, rrep.Warnings)
					}
					if pass == 2 && rrep.EntriesSynced != 0 {
						t.Errorf("[R2-C10] reconcile (%s) rewrote the DB again on the second restart (EntriesSynced=%d)", start, rrep.EntriesSynced)
					}
				}
			}
		})
	}
}

func invStoreSeedArchiveRow(t *testing.T, d *sql.DB) {
	t.Helper()
	if _, err := d.Exec(`INSERT OR IGNORE INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc) VALUES (?, 'family', 'Family', 'family', 'archives/family', 1, '2026-01-01T00:00:00Z')`, invStoreArchID); err != nil {
		t.Fatal(err)
	}
}

func invStoreWarned(ws []string, sub string) bool {
	for _, w := range ws {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

// TestInvStoreUncommittedTrashSurvivesReindexAndRestore: a hard delete that
// crashed after renaming the folder to .trash-<id> but before the DB commit
// must be undone by reindex and by restore (which reindexes), exactly as
// startup reconcile already does (R3-N6, R2-C4).
func TestInvStoreUncommittedTrashSurvivesReindexAndRestore(t *testing.T) {
	for _, mode := range []string{"reindex", "restore"} {
		t.Run(mode, func(t *testing.T) {
			data, archDir := invStoreFixture(t)
			p := invStoreWriteManifest(t, archDir, "family", invStoreManifestMap(invStoreGoodID, "family", "sam", "will be half-deleted"))
			entryDir := filepath.Dir(p)
			dbPath := filepath.Join(data, "timestamp.db")
			d, err := db.Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if _, err := Reindex(context.Background(), data, d); err != nil {
				t.Fatal(err)
			}
			var backup string
			if mode == "restore" {
				backup, err = db.Backup(context.Background(), d, filepath.Join(data, "backups"), time.Now())
				if err != nil {
					t.Fatal(err)
				}
			}
			// Crash point: folder renamed to .trash-<id>, DB row still present.
			trash := filepath.Join(filepath.Dir(entryDir), ".trash-"+invStoreGoodID)
			if err := os.Rename(entryDir, trash); err != nil {
				t.Fatal(err)
			}
			if mode == "restore" {
				d.Close()
				if err := db.Restore(backup, dbPath); err != nil {
					t.Fatal(err)
				}
				if d, err = db.Open(dbPath); err != nil {
					t.Fatal(err)
				}
				defer d.Close()
			}
			rep, err := Reindex(context.Background(), data, d)
			if err != nil {
				t.Fatalf("reindex: %v", err)
			}
			_, e1 := os.Stat(filepath.Join(entryDir, "entry.json"))
			_, e2 := os.Stat(filepath.Join(trash, "entry.json"))
			if e1 != nil && e2 != nil {
				t.Errorf("[R3-N6] %s deleted an uncommitted .trash folder: the entry is gone from disk (warnings=%v)", mode, rep.Warnings)
			}
			if !invStoreHasEntry(t, d, invStoreGoodID) {
				t.Errorf("[R3-N6] %s: entry whose hard delete never committed is no longer indexed", mode)
			}
		})
	}
}

// TestInvStoreEmptyRevisionsLeftoverCleaned: a crash mid-create leaves
// <date>_<id>/revisions/ with no entry.json; startup must clean it rather than
// warn about it forever (round-3 lower item "Crash leftovers").
func TestInvStoreEmptyRevisionsLeftoverCleaned(t *testing.T) {
	data, archDir := invStoreFixture(t)
	left := filepath.Join(archDir, "family", "2020", "2020-01-01_"+invStoreOddID)
	if err := os.MkdirAll(filepath.Join(left, "revisions"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := invStoreOpenDB(t)
	invStoreSeedArchiveRow(t, d)
	for i := 0; i < 2; i++ {
		rep, err := ReconcileStartup(context.Background(), data, d, NewEntryLocker())
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 && invStoreWarned(rep.Warnings, invStoreOddID) {
			t.Errorf("[R3-L-empty-revisions] second restart still warns about the crash leftover: %v", rep.Warnings)
		}
	}
	if _, err := os.Stat(left); err == nil {
		t.Errorf("[R3-L-empty-revisions] empty crash-leftover entry folder %s is never cleaned", left)
	}
}

// TestInvStorePrivateUserNamedExportsIndexed: private/exports/ is a user's
// private bucket, not an export tree; reindex must index it (round-3 lower item
// "Reserved names"). Exports live in <archive>/exports/, never under private/.
func TestInvStorePrivateUserNamedExportsIndexed(t *testing.T) {
	data, archDir := invStoreFixture(t)
	if err := UpdateArchiveMemberOnDisk(nil, archDir, "exports", "contributor"); err != nil {
		t.Fatal(err)
	}
	invStoreWriteManifest(t, archDir, "private/exports", invStoreManifestMap(invStoreOddID, "private", "exports", "private of user exports"))
	d := invStoreOpenDB(t)
	rep, err := Reindex(context.Background(), data, d)
	if err != nil {
		t.Fatal(err)
	}
	if !invStoreHasEntry(t, d, invStoreOddID) {
		t.Errorf("[R3-L-exports-name] private entry of a user named 'exports' is invisible to reindex (warnings=%v)", rep.Warnings)
	}
}

// TestInvStoreUnknownFieldsSurviveRewrites: unknown fields at any depth,
// including inside array items, and exact 64-bit integers survive a revision;
// a newer schema_version is never revised (R1-#12, R2-C6, rule 9).
func TestInvStoreUnknownFieldsSurviveRewrites(t *testing.T) {
	dir := t.TempDir()
	m := invStoreManifestMap(invStoreGoodID, "family", "sam", "t")
	m["revision"].(map[string]any)["signer"] = "npub1x"
	m["times"].(map[string]any)["date_about"].(map[string]any)["calendar"] = "julian"
	m["location"].(map[string]any)["altitude_m"] = 12
	m["links"] = []any{map[string]any{"ref": "a:b:c", "relation": "about", "note": "keep-link-note"}}
	m["media"] = []any{map[string]any{"id": "0195a8b3-1111-7000-8000-000000000001", "role": "primary", "origin": "immich", "external_ref": "immich:1", "original_relpath": nil, "mime": "image/jpeg", "bytes": json.Number("9007199254740993"), "sha256": "aa", "exif_camera": "keep-media-field"}}
	m["sources"] = []any{map[string]any{"citation": "c", "page": "keep-source-field"}}
	m["extensions"] = map[string]any{"org.example": map[string]any{"big_id": json.Number("9007199254740993"), "f": json.Number("1.50")}}
	m["certainty"] = "high"
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "entry.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	var next EntryManifest
	raw, _ := os.ReadFile(filepath.Join(dir, "entry.json"))
	_ = DecodeJSONUseNumber(raw, &next)
	body := "edited"
	next.Body = &body
	if _, err := ReviseEntry(dir, next, 1); err != nil {
		t.Fatalf("revise: %v", err)
	}
	out, _ := os.ReadFile(filepath.Join(dir, "entry.json"))
	for _, k := range []string{"certainty", "altitude_m", "calendar", "signer", "keep-link-note", "keep-media-field", "keep-source-field", "1.50"} {
		if !bytes.Contains(out, []byte(k)) {
			t.Errorf("[R2-C6] unknown field/value %q dropped by a revision", k)
		}
	}
	if n := bytes.Count(out, []byte("9007199254740993")); n != 2 {
		t.Errorf("[R1-#12] exact 64-bit integers not preserved (found %d of 2)", n)
	}

	dir2 := t.TempDir()
	m["schema_version"] = 2
	b2, _ := json.MarshalIndent(m, "", "  ")
	_ = os.WriteFile(filepath.Join(dir2, "entry.json"), b2, 0o644)
	if _, err := ReviseEntry(dir2, next, 1); err == nil {
		t.Errorf("[R1-#12] a schema_version 2 entry was revised by a v1 writer")
	}
	if after, _ := os.ReadFile(filepath.Join(dir2, "entry.json")); !bytes.Equal(after, b2) {
		t.Errorf("[R1-#12] refused revision still changed the schema_version 2 entry.json")
	}
}

// TestInvStoreCatalogRewritesKeepUnknownAndLinks: entities.json and
// archive.json are read-modify-written, never regenerated: unknown fields,
// entity record links and same-as pairs survive later catalog writes and
// promotion (R1-#6, R2-C6).
func TestInvStoreCatalogRewritesKeepUnknownAndLinks(t *testing.T) {
	_, archDir := invStoreFixture(t)
	a := EntityManifest{ID: "0195a8b3-2222-7000-8000-000000000001", Kind: "person", Visibility: "archive", Name: "A", Links: []RecordLink{{Ref: "cypherlog:person:1", Relation: "about"}}}
	bEnt := EntityManifest{ID: "0195a8b3-2222-7000-8000-000000000002", Kind: "person", Visibility: "archive", Name: "B"}
	for _, e := range []EntityManifest{a, bEnt} {
		if err := AddEntityOnDisk(nil, archDir, e); err != nil {
			t.Fatal(err)
		}
	}
	entPath := filepath.Join(archDir, "entities.json")
	invStoreEditJSONFile(t, entPath, func(m map[string]any) {
		m["entity_same_as"] = []any{map[string]any{"entity_id": a.ID, "same_as_entity_id": bEnt.ID, "source": "keep-sameas-field"}}
		m["future_top"] = "keep-top"
		ents := m["entities"].([]any)
		ents[0].(map[string]any)["gedcom_xref"] = "@I12@"
	})
	sam := "sam"
	priv := EntityManifest{ID: "0195a8b3-2222-7000-8000-000000000003", Kind: "person", Visibility: "private", OwnerUsername: &sam, Name: "P"}
	if err := AddEntityOnDisk(nil, archDir, priv); err != nil {
		t.Fatal(err)
	}
	invStoreEditJSONFile(t, filepath.Join(archDir, "private", "sam", "entities.json"), func(m map[string]any) {
		m["entities"].([]any)[0].(map[string]any)["private_note_field"] = "keep-private-field"
	})
	if err := AddEntityOnDisk(nil, archDir, EntityManifest{ID: "0195a8b3-2222-7000-8000-000000000004", Kind: "place", Visibility: "archive", Name: "C"}); err != nil {
		t.Fatal(err)
	}
	if err := PromoteEntityOnDisk(nil, archDir, "sam", priv.ID); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(entPath)
	for _, k := range []string{"keep-sameas-field", "same_as_entity_id", "keep-top", "@I12@", "cypherlog:person:1", "keep-private-field"} {
		if !bytes.Contains(raw, []byte(k)) {
			t.Errorf("[R2-C6] entities.json lost %q after later catalog writes / promotion", k)
		}
	}
	ap := filepath.Join(archDir, "archive.json")
	invStoreEditJSONFile(t, ap, func(m map[string]any) {
		m["future_field"] = 7
		m["members"].([]any)[0].(map[string]any)["since"] = "keep-member-field"
	})
	if err := UpdateArchiveMemberOnDisk(nil, archDir, "bob", "reader"); err != nil {
		t.Fatal(err)
	}
	araw, _ := os.ReadFile(ap)
	for _, k := range []string{"future_field", "keep-member-field", `"bob"`} {
		if !bytes.Contains(araw, []byte(k)) {
			t.Errorf("[R2-C6] archive.json lost %q after a member update", k)
		}
	}
}
