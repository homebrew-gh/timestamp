package api

// Shared helpers for the round-4 storage suites (inv_store_r4_*_test.go):
// archive-tree signatures, a cloneable template rig, SQLite failure
// injection and the read-only answer from SCHEMA §6.
//
// Every top-level identifier starts with invStore / TestInvStore.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/db"
)

// invStoreR4EntryDirRE matches a path component that is an entry folder
// (<date>_<uuid-ish id>) or an uncommitted hard delete (.trash-<id>).
var invStoreR4EntryDirRE = regexp.MustCompile(`^(\.trash-.+|.+_[0-9A-Za-z]{8}-?[0-9A-Za-z-]{4,}.*)$`)

// invStoreR4TreeSig returns a signature of everything under root: every
// regular file with its SHA-256, plus every directory that is (or lies
// inside) an entry folder, so an empty half-built entry folder counts as a
// change while bare year/bucket folders do not.
func invStoreR4TreeSig(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			for _, c := range strings.Split(rel, "/") {
				if invStoreR4EntryDirRE.MatchString(c) {
					out[rel+"/"] = "dir"
					break
				}
			}
			return nil
		}
		if !d.Type().IsRegular() {
			out[rel] = "non-regular"
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			out[rel] = "unreadable"
			return nil
		}
		s := sha256.Sum256(b)
		out[rel] = hex.EncodeToString(s[:])
		return nil
	})
	return out
}

// invStoreR4TreeDiff lists paths added (+), removed (-) or changed (~).
func invStoreR4TreeDiff(before, after map[string]string) []string {
	var out []string
	for k, v := range before {
		if w, ok := after[k]; !ok {
			out = append(out, "-"+k)
		} else if w != v {
			out = append(out, "~"+k)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			out = append(out, "+"+k)
		}
	}
	sort.Strings(out)
	return out
}

// invStoreR4IsReadOnly reports whether a response is SCHEMA §6's
// `409 {"error":"read-only: written by a newer or unknown format"}`.
func invStoreR4IsReadOnly(code int, res map[string]any) bool {
	e, _ := res["error"].(string)
	return code == 409 && strings.HasPrefix(e, "read-only")
}

func invStoreR4ID(res map[string]any) string {
	id, _ := res["id"].(string)
	return id
}

// invStoreR4MediaID returns the server-assigned ID of the first media item in
// an entry manifest response (media IDs are assigned by the server, SCHEMA §8
// Security mechanisms 4).
func invStoreR4MediaID(res map[string]any) string {
	if e, ok := res["entry"].(map[string]any); ok {
		res = e
	}
	ms, _ := res["media"].([]any)
	if len(ms) == 0 {
		return ""
	}
	m, _ := ms[0].(map[string]any)
	id, _ := m["id"].(string)
	return id
}

// invStoreR4Rev returns revision.version from an entry manifest response.
func invStoreR4Rev(res map[string]any) int {
	if e, ok := res["entry"].(map[string]any); ok {
		res = e
	}
	rv, _ := res["revision"].(map[string]any)
	v, _ := rv["version"].(float64)
	return int(v)
}

// invStoreR4Inject installs triggers that make every INSERT, UPDATE and
// DELETE on table fail inside SQLite, i.e. "the database step fails after the
// disk write" (INVARIANTS.md §1.3, §4.23). It returns the function that
// removes them again.
func invStoreR4Inject(t *testing.T, r *invStoreRig, table string) func() {
	t.Helper()
	var names []string
	for _, ev := range []string{"INSERT", "UPDATE", "DELETE"} {
		name := fmt.Sprintf("invstore_inject_%s_%s", table, strings.ToLower(ev))
		q := fmt.Sprintf(`CREATE TRIGGER %s BEFORE %s ON %s BEGIN SELECT RAISE(ABORT, 'invstore injected failure on %s'); END`, name, ev, table, table)
		if _, err := r.db.Exec(q); err != nil {
			t.Fatalf("install failure-injection trigger on %s: %v", table, err)
		}
		names = append(names, name)
	}
	return func() {
		for _, n := range names {
			if _, err := r.db.Exec(`DROP TRIGGER IF EXISTS ` + n); err != nil {
				t.Fatalf("drop failure-injection trigger %s: %v", n, err)
			}
		}
	}
}

// invStoreR4Template is a data folder + DB captured once, cloned per case so
// every case starts from identical disk and DB state without re-running
// account setup.
type invStoreR4Template struct {
	dir     string // holds archives/, secrets/, ... and timestamp.db
	tok     string
	alexTok string
	samID   string
	archID  string
}

// invStoreR4Capture snapshots a rig (archives and every other folder under
// the data dir, plus a consistent VACUUM INTO copy of the DB).
func invStoreR4Capture(t *testing.T, r *invStoreRig, alexTok string) *invStoreR4Template {
	t.Helper()
	dir := t.TempDir()
	invStoreR4CopyDir(t, r.absData, dir, func(rel string) bool {
		return strings.HasPrefix(rel, "timestamp.db") || rel == "quarantine" || strings.HasPrefix(rel, "quarantine/")
	})
	dbPath := filepath.Join(dir, "timestamp.db")
	if _, err := r.db.Exec(fmt.Sprintf(`VACUUM INTO '%s'`, strings.ReplaceAll(dbPath, "'", "''"))); err != nil {
		t.Fatalf("snapshot DB: %v", err)
	}
	return &invStoreR4Template{dir: dir, tok: r.tok, alexTok: alexTok, samID: r.samID, archID: r.archID}
}

// clone builds a fresh rig (new data dir, new DB, new Server, so startup
// reconcile runs) from the template.
func (tm *invStoreR4Template) clone(t *testing.T) *invStoreRig {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	invStoreR4CopyDir(t, tm.dir, dataDir, nil)
	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("open cloned DB: %v", err)
	}
	r := &invStoreRig{t: t, dataDir: dataDir, absData: dataDir, db: sqlDB, tok: tm.tok, samID: tm.samID, archID: tm.archID}
	t.Cleanup(func() {
		if r.ts != nil {
			r.ts.Close()
		}
		_ = r.db.Close()
	})
	r.startServer()
	return r
}

// invStoreR4CopyDir copies src to dst keeping file modes; skip(rel) excludes.
func invStoreR4CopyDir(t *testing.T, src, dst string, skip func(rel string) bool) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		rel = filepath.ToSlash(rel)
		if rel != "." && skip != nil && skip(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
}

// invStoreR4Base holds the IDs of the template archive used by the
// failure-injection and read-only suites.
type invStoreR4Base struct {
	grandpa, grandma, secret string // entities (secret is sam's private one)
	evPub, evPriv            string // shared events
	fam, priv, src, srcCopy  string // entries; src is private and already shared as srcCopy, then revised
	del, pinned, local, leg  string // soft-deleted family; family with a pin; family with local media; after_death
	localMedia               string
	draftCreate, draftRevise string
	worldItem1, worldItem2   string
	privLink                 string // sam's private link whose ends are both archive-wide (R4-P3)
}

// invStoreR4WriteWorldDay writes the 1990-05-06 world snapshot so pins work,
// and reindexes the live DB so it knows the items.
func invStoreR4WriteWorldDay(t *testing.T, r *invStoreRig, item1, item2 string) {
	t.Helper()
	arch := r.archDir()
	if err := os.MkdirAll(filepath.Join(arch, "world", "1990"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"utc_date":"1990-05-06","updated_utc":"2026-01-01T00:00:00Z","items":[`+
		`{"id":%q,"item_time":null,"adapter":"wikipedia_otd","edition":null,"topic":"world","headline":"H1","summary":null,"ai_generated":false,"source_name":"W","source_url":null,"archive_url":null,"provenance":null},`+
		`{"id":%q,"item_time":null,"adapter":"wikipedia_otd","edition":null,"topic":"world","headline":"H2","summary":null,"ai_generated":false,"source_name":"W","source_url":null,"archive_url":null,"provenance":null}]}`, item1, item2)
	if err := os.WriteFile(filepath.Join(arch, "world", "1990", "1990-05-06.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Reindex(context.Background(), r.dataDir, r.db); err != nil {
		t.Fatalf("setup: reindex after world day: %v", err)
	}
}

// invStoreR4SetupBase builds the template archive through the API.
func invStoreR4SetupBase(t *testing.T, r *invStoreRig) (invStoreR4Base, string) {
	t.Helper()
	var b invStoreR4Base
	b.worldItem1, b.worldItem2 = "0195a8b3-3333-7000-8000-0000000004f1", "0195a8b3-3333-7000-8000-0000000004f2"
	invStoreR4WriteWorldDay(t, r, b.worldItem1, b.worldItem2)
	code, alexTok := r.inviteMember("alex")
	if code != 201 {
		t.Fatalf("setup: invite alex -> %d", code)
	}
	ent := func(name, vis string) string {
		code, res := r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": vis, "name": name})
		r.mustOK("entity "+name, code, res, 201)
		return invStoreR4ID(res)
	}
	b.grandpa, b.grandma, b.secret = ent("Grandpa", "archive"), ent("Grandma", "archive"), ent("Secret", "private")
	ev := func(title, vis string) string {
		code, res := r.do("POST", "/shared-events", map[string]any{"visibility": vis, "title": title, "date_sort": "1990-05-06"})
		r.mustOK("event "+title, code, res, 201)
		return invStoreR4ID(res)
	}
	b.evPub, b.evPriv = ev("Pub", "archive"), ev("Priv", "private")
	linkEnd := ent("LinkEnd", "private")
	code, res := r.do("POST", "/entity-links", map[string]any{"from_entity_id": linkEnd, "to_entity_id": b.grandma, "relation": "knows"})
	r.mustOK("private link", code, res, 201)
	b.privLink = invStoreR4ID(res)
	code, res = r.do("POST", "/entities/"+linkEnd+"/make-archive-wide", nil)
	r.mustOK("promote link end", code, res, 200)
	b.fam = r.mustCreate(map[string]any{"visibility": "family", "title": "fam", "entity_ids": []string{b.grandpa}, "shared_event_id": b.evPub,
		"media": []any{invStoreMedia("0195a8b3-1111-7000-8000-0000000004a1", "immich:asset:4a1")}})
	b.priv = r.mustCreate(map[string]any{"visibility": "private", "title": "priv", "entity_ids": []string{b.secret}, "shared_event_id": b.evPriv})
	b.src = r.mustCreate(map[string]any{"visibility": "private", "title": "src v1", "entity_ids": []string{b.grandpa},
		"media": []any{invStoreMedia("0195a8b3-1111-7000-8000-0000000004a2", "immich:asset:4a2")}})
	code, res = r.do("POST", "/entries/"+b.src+"/share", map[string]any{"expected_revision": 1})
	r.mustOK("share src", code, res, 201)
	b.srcCopy = invStoreR4ID(res)
	code, res = r.do("PATCH", "/entries/"+b.src, map[string]any{"expected_revision": 1, "title": "src v2", "body": "changed after sharing"})
	r.mustOK("revise src", code, res, 200)
	b.del = r.mustCreate(map[string]any{"visibility": "family", "title": "deleted"})
	code, res = r.do("DELETE", "/entries/"+b.del, nil)
	r.mustOK("soft delete", code, res, 204)
	b.pinned = r.mustCreate(map[string]any{"visibility": "family", "title": "pinned"})
	code, res = r.do("POST", "/entries/"+b.pinned+"/pins", map[string]any{"world_item_id": b.worldItem1})
	r.mustOK("pin", code, res, 201)
	code, res = r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "local media", "type": "audio",
		"media": []any{map[string]any{"id": "0195a8b3-1111-7000-8000-0000000004a3", "role": "primary", "origin": "local",
			"original_relpath": "media/0195a8b3-1111-7000-8000-0000000004a3/original.m4a", "mime": "audio/mp4", "bytes": 1234,
			"sha256": strings.Repeat("b", 64), "duration_sec": 12.5}}}))
	r.mustOK("create local media", code, res, 201)
	b.local, b.localMedia = invStoreR4ID(res), invStoreR4MediaID(res)
	b.leg = r.mustCreate(map[string]any{"visibility": "after_death", "title": "for later"})
	code, res = r.do("POST", "/drafts", map[string]any{"record_type": "entry", "content": invStoreEntry(map[string]any{"visibility": "family", "title": "from draft", "entity_ids": []string{b.grandpa}})})
	r.mustOK("draft (create)", code, res, 201)
	b.draftCreate = invStoreR4ID(res)
	code, res = r.do("POST", "/drafts", map[string]any{"record_type": "entry", "target_id": b.fam, "base_revision": 1, "content": map[string]any{"title": "fam via draft"}})
	r.mustOK("draft (revise)", code, res, 201)
	b.draftRevise = invStoreR4ID(res)
	return b, alexTok
}

// invStoreR4MinRows fails with [RULE-23] unless every table has at least the
// given number of rows: proof that a scenario exercised what it claims to.
func invStoreR4MinRows(t *testing.T, r *invStoreRig, what string, min map[string]int) {
	t.Helper()
	names := make([]string, 0, len(min))
	for k := range min {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, tbl := range names {
		if n := r.count("SELECT count(*) FROM " + tbl); n < min[tbl] {
			t.Errorf("[RULE-23] %s exercised too little: %s has %d rows, want at least %d", what, tbl, n, min[tbl])
		}
	}
}

// invStoreR4Warned reports whether any warning mentions sub.
func invStoreR4Warned(ws []string, sub string) bool {
	for _, w := range ws {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}
