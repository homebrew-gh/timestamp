package api

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

// TestInvStoreRelativeAndAbsoluteDataDir: a relative --data (the default
// ./data) must behave exactly like an absolute one for every path-moving
// operation, restart, reindex and export (R2-A1, INVARIANTS.md §1.7).
func TestInvStoreRelativeAndAbsoluteDataDir(t *testing.T) {
	for _, mode := range []string{"relative-dot", "relative-bare", "absolute"} {
		t.Run(mode, func(t *testing.T) {
			work := t.TempDir()
			dataDir := filepath.Join(work, "data")
			switch mode {
			case "relative-dot":
				t.Chdir(work)
				dataDir = "./data"
			case "relative-bare":
				t.Chdir(work)
				dataDir = "data"
			}
			r := invStoreNewRigAt(t, dataDir)
			ok := func(what string, code int, res map[string]any, want ...int) {
				t.Helper()
				for _, w := range want {
					if code == w {
						return
					}
				}
				t.Errorf("[R2-A1] %s data dir: %s -> %d %v", mode, what, code, res)
			}
			code, res := r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "a"}))
			ok("create family", code, res, 201)
			fam, _ := res["id"].(string)
			code, res = r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "private", "title": "b"}))
			ok("create private", code, res, 201)
			priv, _ := res["id"].(string)
			code, res = r.do("PATCH", "/entries/"+fam, map[string]any{"expected_revision": 1, "visibility": "private"})
			ok("narrow (folder move)", code, res, 200)
			code, res = r.do("POST", "/entries/"+priv+"/share", map[string]any{"expected_revision": 1})
			ok("share", code, res, 201)
			code, res = r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "P"})
			ok("private entity", code, res, 201)
			if id, _ := res["id"].(string); id != "" {
				code, res = r.do("POST", "/entities/"+id+"/make-archive-wide", nil)
				ok("promote", code, res, 200)
			}
			code, res = r.do("DELETE", "/entries/"+fam+"?hard=true", nil)
			ok("hard delete", code, res, 204)
			code, res = r.do("POST", "/export/folder", map[string]any{})
			ok("family export", code, res, 200)
			code, res = r.do("POST", "/export/folder", map[string]any{"scope": "private"})
			ok("private export", code, res, 200)
			if w := r.restart(); len(w) > 0 {
				t.Errorf("[R2-A1] %s data dir: restart produced warnings %v", mode, w)
			}
			if _, err := archive.Reindex(context.Background(), dataDir, r.db); err != nil {
				t.Errorf("[R2-A1] %s data dir: reindex failed: %v", mode, err)
			}
			rows, _ := r.db.Query(`SELECT manifest_relpath FROM entries UNION ALL SELECT manifest_relpath FROM entry_revisions`)
			for rows.Next() {
				var rel string
				_ = rows.Scan(&rel)
				if filepath.IsAbs(rel) || strings.Contains(rel, "..") || !filepath.IsLocal(filepath.FromSlash(rel)) {
					t.Errorf("[R2-A1] %s data dir: stored relpath %q is not archive-relative", mode, rel)
				}
			}
			rows.Close()
			if _, err := os.Stat(filepath.Join(r.absData, "data")); err == nil {
				t.Errorf("[R2-A1] %s data dir: a nested data/data folder was created", mode)
			}
			r.assertLiveEqualsRebuilt("R2-A1")
		})
	}
}

// invStoreOutsideFiles lists files that appeared outside dataDir (in its parent).
func invStoreOutside(t *testing.T, dataDir string) []string {
	t.Helper()
	var out []string
	for _, f := range invStoreListFiles(filepath.Dir(dataDir)) {
		if !strings.HasPrefix(f, filepath.Base(dataDir)+"/") {
			out = append(out, f)
		}
	}
	return out
}

// TestInvStorePathTraversalRefused: no path built from input or from disk
// (date_sort, owner_username, media relpaths, slugs) can resolve outside its
// bucket (R1-#3).
func TestInvStorePathTraversalRefused(t *testing.T) {
	parent := t.TempDir()
	r := invStoreNewRigAt(t, filepath.Join(parent, "data"))
	id := r.mustCreate(map[string]any{"visibility": "family", "title": "victim", "type": "photo", "media": []any{invStoreMedia("0195a8b3-1111-7000-8000-0000000000c1", "immich:asset:c1")}})
	countEntries := func() int { return r.count(`SELECT count(*) FROM entries`) }
	before := countEntries()
	bad := []string{"../../../escaped", "x/../../../other/family/2001/2001-01-01", "2001-01-01/../../x", "2001-01-01/x", "..", "2001/01/01", "/etc/passwd"}
	for _, ds := range bad {
		code, res := r.do("POST", "/entries", map[string]any{"type": "text", "visibility": "family", "title": "x", "times": map[string]any{"date_about": map[string]any{"date_sort": ds}}})
		if code != 400 {
			t.Errorf("[R1-#3] POST date_sort %q -> %d %v, want 400", ds, code, res["error"])
		}
		code, res = r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 1, "times": map[string]any{"date_about": map[string]any{"date_sort": ds, "date_start": ds, "date_end": ds, "precision": "exact", "timezone": "UTC"}}})
		if code != 400 {
			t.Errorf("[R1-#3] PATCH date_sort %q -> %d %v, want 400", ds, code, res["error"])
		}
		code, dr := r.do("POST", "/drafts", map[string]any{"record_type": "entry", "content": map[string]any{"type": "text", "visibility": "family", "times": map[string]any{"date_about": map[string]any{"date_sort": ds}}}})
		if code == 201 {
			if code, res := r.do("POST", "/drafts/"+dr["id"].(string)+"/done", nil); code != 400 {
				t.Errorf("[R1-#3] draft Done with date_sort %q -> %d %v, want 400", ds, code, res["error"])
			}
		}
	}
	for _, slug := range []string{"../escaped-archive", "a/b", "..", "family/../x"} {
		if code, res := r.doRoot(r.tok, "POST", "/api/v1/archives", map[string]any{"slug": slug}); code != 400 {
			t.Errorf("[R1-#3] POST /archives slug %q -> %d %v, want 400", slug, code, res["error"])
		}
	}
	if n := countEntries(); n != before {
		t.Errorf("[R1-#3] traversal attempts changed the entry count %d -> %d", before, n)
	}
	if out := invStoreOutside(t, r.absData); len(out) > 0 {
		t.Errorf("[R1-#3] files written outside the data dir: %v", out)
	}

	// Disk-read traversal: a hand-edited entry.json pointing media at server.key
	// and an owner_username escaping private/.
	p := filepath.Join(r.archDir(), filepath.FromSlash(r.relOf(id)))
	secret := filepath.Join(r.absData, "secrets", "server.key")
	relSecret, _ := filepath.Rel(filepath.Dir(p), secret)
	invStoreEditJSON(t, p, func(m map[string]any) {
		m["media"] = []any{map[string]any{"id": "0195a8b3-1111-7000-8000-0000000000c2", "role": "primary", "origin": "local", "external_ref": nil, "original_relpath": relSecret, "mime": "x", "bytes": 32, "sha256": "aa"}}
	})
	code, ex := r.do("POST", "/export/folder", map[string]any{})
	key, _ := os.ReadFile(secret)
	for _, f := range invStoreListFiles(filepath.Join(r.archDir(), "exports")) {
		if b, _ := os.ReadFile(filepath.Join(r.archDir(), "exports", f)); len(key) > 0 && bytes.Equal(b, key) {
			t.Errorf("[R1-#3] export (status %d) copied server.key through a media relpath: %s", code, f)
		}
	}
	_ = ex

	id2 := r.mustCreate(map[string]any{"visibility": "private", "title": "owner traversal"})
	p2 := filepath.Join(r.archDir(), filepath.FromSlash(r.relOf(id2)))
	invStoreEditJSON(t, p2, func(m map[string]any) { m["owner_username"] = "../../../../evil" })
	if _, err := archive.Reindex(context.Background(), r.dataDir, r.db); err != nil {
		t.Logf("reindex with owner traversal: %v", err)
	}
	r.reconcile()
	if out := invStoreOutside(t, r.absData); len(out) > 0 {
		t.Errorf("[R1-#3] reindex/reconcile of an owner_username traversal wrote outside the data dir: %v", out)
	}
	if ents, _ := os.ReadDir(parent); len(ents) != 1 {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Errorf("[R1-#3] reindex/reconcile created entries next to the data dir: %v", names)
	}
}

// TestInvStoreUsernameExports: a user named "exports" must either be refused
// at sign-up or be a first-class user whose private entries are indexed,
// reconciled and exported (round-3 lower item "Reserved names").
func TestInvStoreUsernameExports(t *testing.T) {
	r := invStoreNewRig(t)
	code, tok := r.inviteMember("exports")
	if code != 201 {
		t.Logf("username 'exports' refused at sign-up (%d): reserved, fine", code)
		return
	}
	code, res := r.doAs(tok, "POST", "/entries", invStoreEntry(map[string]any{"visibility": "private", "title": "private of user exports"}))
	r.mustOK("create as 'exports'", code, res, 201)
	id := res["id"].(string)
	fresh, _ := invStoreFreshReindex(t, r.absData)
	var n int
	_ = fresh.QueryRow(`SELECT count(*) FROM entries WHERE id=?`, id).Scan(&n)
	if n != 1 {
		t.Errorf("[R3-L-exports-name] private entry of user 'exports' is invisible to reindex: lost on any DB rebuild")
	}
	code, ex := r.doAs(tok, "POST", "/export/folder", map[string]any{"include_own_private": true})
	if code != 200 {
		t.Errorf("[R3-L-exports-name] private export for user 'exports' -> %d %v", code, ex)
	} else if c, _ := ex["entry_count"].(float64); c != 1 {
		t.Errorf("[R3-L-exports-name] private export for user 'exports' contains %v entries, want 1", ex["entry_count"])
	}
	r.assertLiveEqualsRebuilt("R3-L-exports-name")
}

// TestInvStoreExportsNeverIndexed: export bundles are copies; reindex and
// reconcile must never index them or re-point a live entry at them (R2-A5).
func TestInvStoreExportsNeverIndexed(t *testing.T) {
	r := invStoreNewRig(t)
	fam := r.mustCreate(map[string]any{"visibility": "family", "title": "f"})
	priv := r.mustCreate(map[string]any{"visibility": "private", "title": "p"})
	code, res := r.do("POST", "/export/folder", map[string]any{"include_own_private": true})
	r.mustOK("full export", code, res, 200)
	code, res = r.do("POST", "/export/folder", map[string]any{"scope": "private"})
	r.mustOK("private export", code, res, 200)
	for _, top := range []string{"family", "private", "legacy"} {
		for _, f := range invStoreListFiles(filepath.Join(r.archDir(), top)) {
			if strings.Contains(f, "export") {
				t.Errorf("[R2-A5] export material inside the indexed %s/ tree: %s", top, f)
			}
		}
	}
	rels := map[string]string{fam: r.relOf(fam), priv: r.relOf(priv)}
	r.restart()
	fresh, rep := invStoreFreshReindex(t, r.absData)
	var n int
	_ = fresh.QueryRow(`SELECT count(*) FROM entries`).Scan(&n)
	if n != 2 {
		t.Errorf("[R2-A5] rebuild after exports indexed %d entries, want 2 (warnings=%v)", n, rep.Warnings)
	}
	for id, rel := range rels {
		if now := r.relOf(id); now != rel || strings.Contains(now, "export") {
			t.Errorf("[R2-A5] restart re-pointed %s from %s to %s", id, rel, now)
		}
		if code, res := r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 1, "title": "after export"}); code != 200 {
			t.Errorf("[R2-A5] PATCH after export+restart -> %d %v", code, res)
		}
	}
	r.assertLiveEqualsRebuilt("R2-A5")
}

func invStoreFreePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// TestInvStoreOneServeProcessPerDataDir: a second serve (or a reindex,
// restore or reclaim) on a data dir that a server is using must refuse to run
// (R2-B3).
func TestInvStoreOneServeProcessPerDataDir(t *testing.T) {
	bin := invStoreBinary(t)
	work := t.TempDir()
	run := func(timeout time.Duration, args ...string) (int, string) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = work
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return -1, string(out) + " (still running after timeout)"
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		return 0, string(out)
	}
	if code, out := run(30*time.Second, "bootstrap", "--username", "sam", "--password", invStoreSamPassword); code != 0 {
		t.Fatalf("bootstrap: %d %s", code, out)
	}
	addr := invStoreFreePort(t)
	first := exec.Command(bin, "serve", "--listen", addr)
	first.Dir = work
	var firstOut bytes.Buffer
	first.Stdout, first.Stderr = &firstOut, &firstOut
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Process.Kill(); _, _ = first.Process.Wait() }()
	up := false
	for i := 0; i < 200 && !up; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			up = true
		} else {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if !up {
		t.Fatalf("first serve never listened: %s", firstOut.String())
	}
	if code, out := run(5*time.Second, "serve", "--listen", invStoreFreePort(t)); code == 0 || code == -1 {
		t.Errorf("[R2-B3] a second serve on the same data dir was allowed to run (exit %d): %s", code, out)
	}
	if code, out := run(10*time.Second, "reindex"); code == 0 {
		t.Errorf("[R2-B3] reindex ran while serve holds the data dir: %s", out)
	}
	if code, out := run(10*time.Second, "reclaim", "sam", "--password", "another-pass-123"); code == 0 {
		t.Errorf("[R2-B3] reclaim ran while serve holds the data dir: %s", out)
	}
}

// TestInvStoreCLIRefusesMissingDataDir: a mistyped --data must fail without
// creating a stray folder or empty DB (R2-B8, round-3 lower item "CLI").
func TestInvStoreCLIRefusesMissingDataDir(t *testing.T) {
	bin := invStoreBinary(t)
	work := t.TempDir()
	backup := filepath.Join(work, "some.db")
	_ = os.WriteFile(backup, []byte("not a db"), 0o600)
	for _, args := range [][]string{
		{"reindex"}, {"check"}, {"backup"}, {"restore", backup}, {"reclaim", "sam", "--password", "x-pass-123456"}, {"serve", "--listen", "127.0.0.1:0"},
	} {
		typo := filepath.Join(work, "typo-"+args[0], "data")
		full := append(append([]string{}, args...), "--data", typo)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		cmd := exec.CommandContext(ctx, bin, full...)
		cmd.Dir = work
		out, err := cmd.CombinedOutput()
		cancel()
		if err == nil {
			t.Errorf("[R2-B8] `timestamp %s` with a nonexistent --data succeeded: %s", strings.Join(full, " "), out)
		}
		if _, statErr := os.Stat(filepath.Dir(typo)); statErr == nil {
			t.Errorf("[R2-B8] `timestamp %s` created a stray folder %s", args[0], filepath.Dir(typo))
		}
	}
}
