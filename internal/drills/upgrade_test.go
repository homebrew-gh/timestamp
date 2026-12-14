//go:build drills

package drills

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDrillUpgrade builds the binary from an older commit
// (TIMESTAMP_UPGRADE_FROM, default 1ce2e91) via `git archive`, writes a real
// archive with it, then runs the HEAD binary's reindex, export and PATCH over
// that data. Nothing the old version wrote may be quarantined, dropped from
// the index, left out of an export, or become uneditable (INVARIANTS.md
// §1.3/§4.20; R3-N1, R3-N14).
func TestDrillUpgrade(t *testing.T) {
	started := time.Now()
	from := os.Getenv("TIMESTAMP_UPGRADE_FROM")
	if from == "" {
		from = "1ce2e91"
	}
	root := repoRoot(t)
	src := t.TempDir()
	sh := exec.Command("sh", "-c", `git -C "$1" archive "$2" | tar -x -C "$3"`, "sh", root, from, src)
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatalf("git archive %s: %v\n%s", from, err, out)
	}
	oldBin := buildBinary(t, src, t.TempDir())
	newBin := buildBinary(t, root, t.TempDir())
	t.Logf("built %s and HEAD binaries in %s", from, time.Since(started).Round(time.Millisecond))

	work := t.TempDir()
	// Absolute --data: 1ce2e91's default ./data broke entry creation (R2-A1).
	dataDir := filepath.Join(work, "data")
	if code, out := runCLI(t, oldBin, work, "bootstrap", "--data", dataDir, "--username", "sam", "--password", samPassword); code != 0 {
		t.Fatalf("old bootstrap: %d %s", code, out)
	}
	old := newServer(t, oldBin, work, "--data", dataDir)
	old.start()
	defer old.kill()
	base := old.base()
	tok := login(t, base, "sam", samPassword)
	A := "/api/v1/archives/family"

	code, res := call(base, tok, "POST", A+"/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "Grandpa", "birth_date": "1920-01-02"})
	mustCode(t, "old: archive entity", code, res, 201)
	grandpa := res["id"].(string)
	code, res = call(base, tok, "POST", A+"/entities", map[string]any{"kind": "place", "visibility": "private", "name": "Secret Spot"})
	mustCode(t, "old: private entity", code, res, 201)
	spot := res["id"].(string)
	code, res = call(base, tok, "POST", A+"/shared-events", map[string]any{"visibility": "archive", "title": "Reunion", "date_sort": "1990-05-06"})
	mustCode(t, "old: shared event", code, res, 201)
	ev := res["id"].(string)

	type made struct {
		id, label string
		live      bool
	}
	var entries []made
	create := func(label string, body map[string]any, required bool) string {
		t.Helper()
		code, res := call(base, tok, "POST", A+"/entries", body)
		if code != 201 {
			if required {
				t.Fatalf("old: create %s -> %d %v", label, code, res)
			}
			t.Logf("old version refused %s (%d %v): not part of this drill", label, code, res["error"])
			return ""
		}
		id := res["id"].(string)
		entries = append(entries, made{id, label, true})
		return id
	}
	mid := func(n int) string { return fmt.Sprintf("0195a8b3-2222-7000-8000-%012d", n) }
	create("family text", entryBody("family", "family text", "1990-05-06", map[string]any{"entity_ids": []string{grandpa}, "shared_event_id": ev}), true)
	create("private text", entryBody("private", "private text", "1991-02-03", map[string]any{"entity_ids": []string{spot}}), true)
	create("photo immich", entryBody("family", "photo", "1992-07-08", map[string]any{"type": "photo", "media": []any{media(mid(1), "immich:asset:1")}}), true)
	create("immich media with null external_ref", entryBody("family", "null ref", "1993-01-01", map[string]any{"type": "photo",
		"media": []any{map[string]any{"id": mid(2), "role": "primary", "origin": "immich", "mime": "image/jpeg", "bytes": 10, "sha256": strings.Repeat("b", 64)}}}), false)
	create("local media without original_relpath", entryBody("family", "local no relpath", "1994-01-01", map[string]any{"type": "audio",
		"media": []any{map[string]any{"id": mid(3), "role": "primary", "origin": "local", "mime": "audio/ogg", "bytes": 10, "sha256": strings.Repeat("c", 64)}}}), false)
	create("month precision", entryBody("family", "month", "1995-06-01", map[string]any{"times": map[string]any{"date_about": map[string]any{"date_sort": "1995-06-01", "precision": "month"}}}), false)
	create("location and links", entryBody("family", "links", "1996-01-01", map[string]any{"location": map[string]any{"label": "Home", "lat": 40.1, "lon": -75.2},
		"links": []any{map[string]any{"ref": "cypherlog:project:1", "relation": "about"}}}), false)
	edited := create("edited twice", entryBody("family", "edit me", "1997-01-01", nil), true)
	for v := 1; v <= 2; v++ {
		code, res = call(base, tok, "PATCH", A+"/entries/"+edited, map[string]any{"expected_revision": v, "title": fmt.Sprintf("edit v%d", v+1)})
		mustCode(t, "old: patch", code, res, 200)
	}
	shareSrc := create("private shared to family", entryBody("private", "share me", "1998-01-01", nil), true)
	code, res = call(base, tok, "POST", A+"/entries/"+shareSrc+"/share", map[string]any{"expected_revision": 1})
	mustCode(t, "old: share", code, res, 201)
	if id, _ := res["id"].(string); id != "" {
		entries = append(entries, made{id, "shared copy", true})
	}
	soft := create("soft deleted", entryBody("family", "soft", "1999-01-01", nil), true)
	code, res = call(base, tok, "DELETE", A+"/entries/"+soft, nil)
	mustCode(t, "old: soft delete", code, res, 204)
	hard := create("hard deleted", entryBody("family", "hard", "2000-01-01", nil), true)
	code, res = call(base, tok, "DELETE", A+"/entries/"+hard+"?hard=true", nil)
	mustCode(t, "old: hard delete", code, res, 204)
	for i := range entries {
		if entries[i].id == soft || entries[i].id == hard {
			entries[i].live = false
		}
	}
	old.stop()

	// HEAD: reindex the old data.
	if code, out := runCLI(t, newBin, work, "reindex", "--data", dataDir); code != 0 {
		t.Errorf("[R3-N1] HEAD reindex of %s data failed: %d %s", from, code, out)
	}
	if q := quarantined(dataDir); len(q) > 0 {
		t.Errorf("[R3-N1] HEAD reindex quarantined %d file(s) written by %s: %v", len(q), from, q)
	}
	d := openRO(t, filepath.Join(dataDir, "timestamp.db"))
	for _, e := range entries {
		if e.id == hard {
			continue
		}
		var n int
		_ = d.QueryRow(`SELECT count(*) FROM entries WHERE id=?`, e.id).Scan(&n)
		if n != 1 {
			t.Errorf("[R3-N1] %s entry %q (%s) is not indexed after HEAD reindex", from, e.label, e.id)
		}
	}
	for _, id := range []string{grandpa, spot} {
		var n int
		_ = d.QueryRow(`SELECT count(*) FROM entities WHERE id=?`, id).Scan(&n)
		if n != 1 {
			t.Errorf("[R3-N1] %s entity %s is not indexed after HEAD reindex", from, id)
		}
	}
	d.Close()

	// HEAD: serve, export, PATCH everything.
	srv := newServer(t, newBin, work, "--data", dataDir)
	srv.start()
	defer srv.kill()
	base = srv.base()
	tok = login(t, base, "sam", samPassword)
	code, res = call(base, tok, "POST", A+"/export/folder", map[string]any{"include_own_private": true})
	if code != 200 {
		t.Errorf("[R3-N14] HEAD export over %s data -> %d %v", from, code, res)
	} else {
		rel, _ := res["export_dir"].(string)
		manRaw, _ := os.ReadFile(filepath.Join(dataDir, filepath.FromSlash(rel), "export.manifest.json"))
		for _, e := range entries {
			if e.live && !strings.Contains(string(manRaw), e.id) {
				t.Errorf("[R3-N14] HEAD export left out %s entry %q (%s)", from, e.label, e.id)
			}
		}
	}
	for _, e := range entries {
		if !e.live {
			continue
		}
		code, res := call(base, tok, "GET", A+"/entries/"+e.id, nil)
		if code != 200 {
			t.Errorf("[R3-N1] HEAD GET of %s entry %q -> %d %v", from, e.label, code, res["error"])
			continue
		}
		ent, _ := res["entry"].(map[string]any)
		revm, _ := ent["revision"].(map[string]any)
		code, res = call(base, tok, "PATCH", A+"/entries/"+e.id, map[string]any{"expected_revision": revm["version"], "title": "edited by HEAD"})
		if code != 200 {
			t.Errorf("[R3-N1] HEAD PATCH of %s entry %q -> %d %v", from, e.label, code, res["error"])
		}
	}
	if code, res := call(base, tok, "POST", A+"/entries/"+soft+"/restore", nil); code != 200 {
		t.Errorf("[R3-N1] HEAD restore of %s soft-deleted entry -> %d %v", from, code, res["error"])
	}
	if code, _ := call(base, tok, "GET", A+"/entries/"+hard, nil); code != 404 {
		t.Errorf("[R3-N1] %s hard-deleted entry readable after upgrade: %d", from, code)
	}
	if q := quarantined(dataDir); len(q) > 0 {
		t.Errorf("[R3-N1] files quarantined after HEAD serve/PATCH: %v", q)
	}
	srv.stop()
	drillMinRows(t, filepath.Join(dataDir, "timestamp.db"), "upgrade drill "+from, map[string]int{
		"entries": len(entries) - 1, "entry_revisions": len(entries), "entities": 2, "shared_events": 1, "archive_members": 1,
	})
	diffs, _ := liveVsRebuilt(t, dataDir)
	for _, d := range diffs {
		side := "LIVE-only"
		if d.side == "B" {
			side = "REBUILT-only"
		}
		t.Errorf("[R3-N1] upgraded DB != rebuild from disk: %s row in %s: %s", side, d.table, d.row)
	}
	t.Logf("upgrade drill %s -> HEAD finished in %s (%d entries)", from, time.Since(started).Round(time.Millisecond), len(entries))
}
