//go:build drills

package drills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestDrillRestore is the restore drill from PHASE1_REREVIEW.md B5, run
// against the real binary and CLI with the default relative ./data: back up,
// keep working, then restore the stale backup. Everything written to disk
// after the backup must come back (entities, mentions, edits), hard and soft
// deletes made after the backup must stay deleted, sync_epoch must rotate,
// and the restored DB must equal a rebuild from disk (R2-B5, R3-N6, R3-N1).
func TestDrillRestore(t *testing.T) {
	started := time.Now()
	bin := buildBinary(t, repoRoot(t), t.TempDir())
	work := t.TempDir()
	dataDir := filepath.Join(work, "data")
	archDir := filepath.Join(dataDir, "archives", "family")
	if code, out := runCLI(t, bin, work, "bootstrap", "--username", "sam", "--password", samPassword); code != 0 {
		t.Fatalf("bootstrap: %d %s", code, out)
	}
	srv := newServer(t, bin, work)
	srv.start()
	defer srv.kill()
	base := srv.base()
	tok := login(t, base, "sam", samPassword)
	A := "/api/v1/archives/family"
	create := func(title string, extra map[string]any) string {
		t.Helper()
		code, res := call(base, tok, "POST", A+"/entries", entryBody("family", title, "1990-05-06", extra))
		mustCode(t, "create "+title, code, res, 201)
		return res["id"].(string)
	}
	hardLater := create("hard-deleted after backup", nil)
	softLater := create("soft-deleted after backup", nil)
	editLater := create("edited after backup", nil)
	trashLater := create("uncommitted trash after backup", nil)
	oddLater := create("hand-edited after backup", nil)

	code, out := runCLI(t, bin, work, "backup")
	if code != 0 {
		t.Fatalf("[R2-B5] `timestamp backup` while serving failed: %d %s", code, out)
	}
	m := regexp.MustCompile(`backup written: (\S+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("backup output has no path: %s", out)
	}
	backup := m[1]

	code, res := call(base, tok, "POST", A+"/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "Born After Backup"})
	mustCode(t, "entity after backup", code, res, 201)
	entX := res["id"].(string)
	code, res = call(base, tok, "POST", A+"/shared-events", map[string]any{"visibility": "archive", "title": "Event After Backup", "date_sort": "1990-05-06"})
	mustCode(t, "event after backup", code, res, 201)
	evX := res["id"].(string)
	mention := create("mentions X", map[string]any{"entity_ids": []string{entX}, "shared_event_id": evX})
	code, res = call(base, tok, "PATCH", A+"/entries/"+editLater, map[string]any{"expected_revision": 1, "title": "edited v2"})
	mustCode(t, "patch after backup", code, res, 200)
	code, res = call(base, tok, "DELETE", A+"/entries/"+hardLater+"?hard=true", nil)
	mustCode(t, "hard delete", code, res, 204)
	code, res = call(base, tok, "DELETE", A+"/entries/"+softLater, nil)
	mustCode(t, "soft delete", code, res, 204)
	srv.stop()

	// Crash leftovers on disk: an uncommitted hard delete (folder renamed to
	// .trash-<id>, the DB still has the entry) and an entry a newer version
	// or a hand edit gave an unknown type.
	live := openRO(t, filepath.Join(dataDir, "timestamp.db"))
	rel := func(id string) string {
		var r string
		if err := live.QueryRow(`SELECT manifest_relpath FROM entries WHERE id=?`, id).Scan(&r); err != nil {
			t.Fatalf("relpath %s: %v", id, err)
		}
		return filepath.Join(archDir, filepath.FromSlash(r))
	}
	trashEntry, oddEntry := rel(trashLater), rel(oddLater)
	live.Close()
	trashDir := filepath.Join(filepath.Dir(filepath.Dir(trashEntry)), ".trash-"+trashLater)
	if err := os.Rename(filepath.Dir(trashEntry), trashDir); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(oddEntry)
	var man map[string]any
	_ = json.Unmarshal(raw, &man)
	man["type"] = "letter"
	raw, _ = json.MarshalIndent(man, "", "  ")
	_ = os.WriteFile(oddEntry, raw, 0o644)

	epochBefore := metaValue(t, filepath.Join(dataDir, "timestamp.db"), "sync_epoch")
	if code, out := runCLI(t, bin, work, "restore", backup); code != 0 {
		t.Fatalf("[R2-B5] `timestamp restore` failed: %d %s", code, out)
	}
	if epochAfter := metaValue(t, filepath.Join(dataDir, "timestamp.db"), "sync_epoch"); epochAfter == "" || epochAfter == epochBefore {
		t.Errorf("[R2-B5] sync_epoch did not rotate on restore (%q -> %q)", epochBefore, epochAfter)
	}
	srv.start()
	tok = login(t, base, "sam", samPassword)

	listHas := func(path, id string) bool {
		code, res := call(base, tok, "GET", A+path, nil)
		b, _ := json.Marshal(res)
		return code == 200 && strings.Contains(string(b), id)
	}
	if !listHas("/entities", entX) {
		t.Errorf("[R2-B5] entity created after the backup is missing after restore")
	}
	if !listHas("/shared-events", evX) {
		t.Errorf("[R2-B5] shared event created after the backup is missing after restore")
	}
	if code, res := call(base, tok, "GET", A+"/entries/"+mention, nil); code != 200 {
		t.Errorf("[R2-B5] entry created after the backup is missing after restore: %d %v", code, res)
	} else if b, _ := json.Marshal(res); !strings.Contains(string(b), entX) {
		t.Errorf("[R2-B5] restored entry lost its mention of the post-backup entity")
	}
	if code, res := call(base, tok, "GET", A+"/entries/"+editLater, nil); code != 200 {
		t.Errorf("[R2-B5] edited entry unreadable after restore: %d %v", code, res)
	} else if e, _ := res["entry"].(map[string]any); e["title"] != "edited v2" {
		t.Errorf("[R2-B5] edit made after the backup was lost: title=%v", e["title"])
	}
	if code, _ := call(base, tok, "GET", A+"/entries/"+hardLater, nil); code != 404 {
		t.Errorf("[R2-B5] entry hard-deleted after the backup came back as a ghost: GET -> %d", code)
	}
	if code, _ := call(base, tok, "GET", A+"/entries/"+softLater, nil); code != 404 {
		t.Errorf("[R2-B5] entry soft-deleted after the backup reappeared: GET -> %d", code)
	}
	code, list := call(base, tok, "GET", A+"/entries?limit=500", nil)
	lb, _ := json.Marshal(list)
	if code != 200 || strings.Contains(string(lb), hardLater) || strings.Contains(string(lb), softLater) {
		t.Errorf("[R2-B5] list after restore (%d) still contains deleted entries", code)
	}
	_, e1 := os.Stat(trashEntry)
	_, e2 := os.Stat(filepath.Join(trashDir, "entry.json"))
	if e1 != nil && e2 != nil {
		t.Errorf("[R3-N6] restore deleted the uncommitted .trash folder of %s: the entry is gone from disk", trashLater)
	}
	if code, _ := call(base, tok, "GET", A+"/entries/"+trashLater, nil); code != 200 {
		t.Errorf("[R3-N6] entry whose hard delete never committed is unreadable after restore: GET -> %d", code)
	}
	if q := quarantined(dataDir); len(q) > 0 {
		t.Errorf("[R3-N1] restore quarantined parseable files: %v", q)
	}
	if code, _ := call(base, tok, "GET", A+"/entries/"+oddLater, nil); code != 200 {
		t.Errorf("[R3-N1] hand-edited (type=letter) entry unreadable after restore: GET -> %d", code)
	}
	srv.stop()
	diffs, _ := liveVsRebuilt(t, dataDir)
	for _, d := range diffs {
		side := "LIVE-only"
		if d.side == "B" {
			side = "REBUILT-only"
		}
		t.Errorf("[R2-B5] restored DB != rebuild from disk: %s row in %s: %s", side, d.table, d.row)
	}
	t.Logf("restore drill finished in %s", time.Since(started).Round(time.Millisecond))
}
