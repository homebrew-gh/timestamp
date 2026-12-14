package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInvStoreImportIDsOneArchiveWideEntity: two members importing the same
// archive-wide person (same external_id) get one entity: the second create
// answers 200 with the existing entity. Promoting a private entity whose
// external_id matches an archive-wide one answers 409 with existing_id and
// changes nothing on disk (R4-S6b, SCHEMA "Import IDs").
func TestInvStoreImportIDsOneArchiveWideEntity(t *testing.T) {
	r := invStoreNewRig(t)
	code, alexTok := r.inviteMember("alex")
	r.mustOK("invite alex", code, nil, 201)

	code, res := r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "Grandpa", "external_id": "gedcom:@I1@"})
	r.mustOK("sam creates archive-wide gedcom:@I1@", code, res, 201)
	first := invStoreR4ID(res)
	code, res = r.doAs(alexTok, "POST", "/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "Grandpa (alex's import)", "external_id": "gedcom:@I1@"})
	if code != 200 || invStoreR4ID(res) != first {
		t.Errorf("[R4-S6b] second archive-wide create with the same external_id -> %d id=%v, want 200 with the existing entity %s", code, res["id"], first)
	}
	if n := r.count(`SELECT count(*) FROM entities WHERE visibility='archive' AND external_id='gedcom:@I1@'`); n != 1 {
		t.Errorf("[R4-S6b] %d archive-wide entities share external_id gedcom:@I1@, want 1", n)
	}

	// Private import IDs are per owner: alex and sam may each have one.
	code, res = r.doAs(alexTok, "POST", "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "G2", "external_id": "gedcom:@I2@"})
	r.mustOK("alex private gedcom:@I2@", code, res, 201)
	alexPriv := invStoreR4ID(res)
	code, res = r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "G2 (sam)", "external_id": "gedcom:@I2@"})
	if code != 201 {
		t.Errorf("[R4-S6b] sam's private entity with an external_id alex also uses privately -> %d %v, want 201 (private import IDs are per owner)", code, res)
	}
	code, res = r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "G2", "external_id": "gedcom:@I2@"})
	r.mustOK("sam archive-wide gedcom:@I2@", code, res, 201)
	archWide := invStoreR4ID(res)

	arch := filepath.Join(r.absData, "archives")
	before := invStoreR4TreeSig(t, arch)
	code, res = r.doAs(alexTok, "POST", "/entities/"+alexPriv+"/make-archive-wide", nil)
	if code != 409 || res["existing_id"] != archWide {
		t.Errorf("[R4-S6b] promoting a private entity whose external_id matches archive-wide %s -> %d %v, want 409 with existing_id", archWide, code, res)
	}
	if code == 409 {
		if d := invStoreR4TreeDiff(before, invStoreR4TreeSig(t, arch)); len(d) > 0 {
			t.Errorf("[RULE-3] refused promotion changed archives/: %v", d)
		}
	}
	if n := r.count(`SELECT count(*) FROM entities WHERE visibility='archive' AND external_id='gedcom:@I2@'`); n != 1 {
		t.Errorf("[R4-S6b] %d archive-wide entities share external_id gedcom:@I2@ after promotion, want 1", n)
	}
	r.restart()
	r.assertLiveEqualsRebuilt("R4-S6b")
}

// TestInvStoreSameEntryIDInTwoArchives: the same entry ID in two archives
// (a hand copy) must not flip between them across restarts; the live DB
// snapshot is identical after each of three restarts, and the original
// archive keeps the entry (R4-S9, rule 8 tie rules). The second archive is
// named both after ("smith") and before ("aaa") the original in sort order.
func TestInvStoreSameEntryIDInTwoArchives(t *testing.T) {
	for _, slug := range []string{"smith", "aaa"} {
		slug := slug
		t.Run(slug, func(t *testing.T) {
			t.Parallel()
			r := invStoreNewRig(t)
			code, res := invStoreHTTP(t, r.ts.Client(), "POST", r.ts.URL+"/api/v1/archives", r.tok, map[string]any{"slug": slug, "title": slug})
			r.mustOK("create archive "+slug, code, res, 201)
			id := r.mustCreate(map[string]any{"visibility": "family", "title": "original"})
			src := r.entryDir(id)
			rel, _ := filepath.Rel(r.archDir(), src)
			dst := filepath.Join(r.absData, "archives", slug, rel)
			invStoreCopyTree(t, src, dst)
			invStoreEditJSON(t, filepath.Join(dst, "entry.json"), func(m map[string]any) { m["title"] = "copy in " + slug })
			origBytes, _ := os.ReadFile(filepath.Join(src, "entry.json"))
			copyBytes, _ := os.ReadFile(filepath.Join(dst, "entry.json"))

			var first map[string][]string
			for i := 0; i < 3; i++ {
				r.restart()
				var title, archID string
				_ = r.db.QueryRow(`SELECT title, archive_id FROM entries WHERE id=?`, id).Scan(&title, &archID)
				if archID != r.archID || title != "original" {
					t.Errorf("[R4-S9] restart %d: entry %s points at archive %s (title %q); it must stay in the archive that had it first", i+1, id, archID, title)
				}
				snap := invStoreSnapshot(t, r.db, false)
				if first == nil {
					first = snap
				} else if n := invStoreDiff(t, "R4-S9", "restart 1", "restart "+string(rune('1'+i)), first, snap); n > 0 {
					t.Errorf("[R4-S9] live DB changed between restarts with nothing written (%d rows): the entry flips between archives", n)
				}
			}
			if got, _ := os.ReadFile(filepath.Join(src, "entry.json")); string(got) != string(origBytes) {
				t.Errorf("[RULE-1] restarts rewrote the original entry")
			}
			if got, err := os.ReadFile(filepath.Join(dst, "entry.json")); err != nil || string(got) != string(copyBytes) {
				t.Errorf("[RULE-1] restarts moved or rewrote the copy in %s (%v)", slug, err)
			}
			if code, res := r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 1, "title": "edited"}); code != 200 {
				t.Errorf("[R4-S9] editing the entry after restarts -> %d %v", code, res)
			} else if got, _ := os.ReadFile(filepath.Join(dst, "entry.json")); string(got) != string(copyBytes) {
				t.Errorf("[R4-S9] editing the entry in its archive rewrote the copy in %s", slug)
			}
		})
	}
}

// TestInvStoreFailedShareLeavesFamilyTreeUnchanged: sharing an entry that
// can't be shared leaves no trace in family/ (no orphan folder, no media
// links, no state file), and sharing an entry with older own-format media
// either succeeds completely or leaves family/ byte-identical (R4-S3,
// rule 3).
func TestInvStoreFailedShareLeavesFamilyTreeUnchanged(t *testing.T) {
	r := invStoreNewRig(t)
	ro := r.mustCreate(map[string]any{"visibility": "private", "title": "read-only source"})
	invStoreEditJSON(t, filepath.Join(r.entryDir(ro), "entry.json"), func(m map[string]any) { m["type"] = "letter" })
	leg := r.mustCreate(map[string]any{"visibility": "private", "title": "older media shape"})
	invStoreEditJSON(t, filepath.Join(r.entryDir(leg), "entry.json"), func(m map[string]any) {
		m["media"] = []any{map[string]any{"id": "legacy-1", "role": "primary", "origin": "immich", "mime": "image/jpeg", "bytes": 13, "sha256": strings.Repeat("b", 64)}}
	})
	r.restart()
	fam := filepath.Join(r.archDir(), "family")
	for _, c := range []struct{ name, id string }{{"read-only source", ro}, {"older media shape", leg}} {
		before := invStoreR4TreeSig(t, fam)
		code, res := r.do("POST", "/entries/"+c.id+"/share", map[string]any{"expected_revision": 1})
		after := invStoreR4TreeSig(t, fam)
		if code >= 200 && code < 300 {
			if c.id == ro {
				t.Errorf("[R4-S3] sharing a read-only entry -> %d, want 409 read-only", code)
			}
			continue
		}
		if c.id == ro && !invStoreR4IsReadOnly(code, res) {
			t.Errorf("[R4-S3] sharing a read-only entry -> %d %v, want 409 {\"error\":\"read-only: ...\"}", code, res)
		}
		if d := invStoreR4TreeDiff(before, after); len(d) > 0 {
			t.Errorf("[R4-S3] failed share of the %s (%d %v) left a trace in family/: %s", c.name, code, res["error"], strings.Join(d, ", "))
		}
	}
	r.restart()
	r.assertLiveEqualsRebuilt("R4-S3")
}
