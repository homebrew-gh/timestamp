package api

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

// invStoreR4ReadOnlyShapes are entry.json edits that parse but don't fully
// validate (SCHEMA §6 case 2). accessRelevant ones are also owner-only.
var invStoreR4ReadOnlyShapes = []struct {
	name           string
	accessRelevant bool
	edit           func(m map[string]any)
}{
	{"type-letter", false, func(m map[string]any) { m["type"] = "letter" }},
	{"schema-version-2", true, func(m map[string]any) { m["schema_version"] = 2; m["v2_only"] = map[string]any{"keep": true} }},
	{"precision-circa", false, func(m map[string]any) {
		m["times"].(map[string]any)["date_about"].(map[string]any)["precision"] = "circa"
	}},
	{"link-url-ref", false, func(m map[string]any) {
		m["links"] = []any{map[string]any{"ref": "https://example.com/letter", "relation": "about"}}
	}},
	{"tags-not-a-list", false, func(m map[string]any) { m["tags"] = "letters" }},
}

// TestInvStoreReadOnlyEntriesRefuseWritesExceptOwnerDelete: an entry that
// parses but doesn't fully validate is indexed read-only: the owner can read
// it, it is exported byte-for-byte, and every API write except the owner's
// soft or hard delete answers 409 "read-only: ..." without touching disk:
// PATCH, narrowing, draft Done, share, re-share, pins (add and remove),
// transcript corrections (owner and contributor) and restore (SCHEMA §6
// case 2, rules 1 and 21, R4-S3, R4-S11, R4-S12).
func TestInvStoreReadOnlyEntriesRefuseWritesExceptOwnerDelete(t *testing.T) {
	for _, shape := range invStoreR4ReadOnlyShapes {
		shape := shape
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			r := invStoreNewRig(t)
			w1, w2 := "0195a8b3-3333-7000-8000-0000000005f1", "0195a8b3-3333-7000-8000-0000000005f2"
			invStoreR4WriteWorldDay(t, r, w1, w2)
			code, alexTok := r.inviteMember("alex")
			r.mustOK("invite alex", code, nil, 201)

			code, res := r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "A", "type": "audio",
				"media": []any{invStoreMedia("0195a8b3-1111-7000-8000-0000000005a1", "immich:asset:5a1")}}))
			r.mustOK("create A", code, res, 201)
			a, aMedia := invStoreR4ID(res), invStoreR4MediaID(res)
			code, res = r.do("POST", "/entries/"+a+"/pins", map[string]any{"world_item_id": w1})
			r.mustOK("pin A", code, res, 201)
			code, res = r.do("POST", "/drafts", map[string]any{"record_type": "entry", "target_id": a, "base_revision": 1, "content": map[string]any{"title": "A via draft"}})
			r.mustOK("draft on A", code, res, 201)
			draft := invStoreR4ID(res)
			b := r.mustCreate(map[string]any{"visibility": "private", "title": "B to share"})
			c := r.mustCreate(map[string]any{"visibility": "private", "title": "C shared"})
			code, res = r.do("POST", "/entries/"+c+"/share", map[string]any{"expected_revision": 1})
			r.mustOK("share C", code, res, 201)
			cCopy := invStoreR4ID(res)
			d := r.mustCreate(map[string]any{"visibility": "family", "title": "D deleted"})
			code, res = r.do("DELETE", "/entries/"+d, nil)
			r.mustOK("soft delete D", code, res, 204)
			e := r.mustCreate(map[string]any{"visibility": "family", "title": "E soft"})
			f := r.mustCreate(map[string]any{"visibility": "private", "title": "F hard"})

			ids := map[string]string{"A": a, "B": b, "C": c, "D": d, "E": e, "F": f}
			disk := map[string][]byte{}
			for name, id := range ids {
				p := filepath.Join(r.archDir(), filepath.FromSlash(r.relOf(id)))
				invStoreEditJSON(t, p, shape.edit)
				disk[name], _ = os.ReadFile(p)
			}
			r.restart()

			// Readable by the owner, and every one of them still indexed.
			for name, id := range ids {
				if name == "D" {
					continue
				}
				if code, res := r.do("GET", "/entries/"+id, nil); code != 200 {
					t.Errorf("[R4-S1] read-only entry %s (%s) is not readable by its owner: GET -> %d %v", name, shape.name, code, res["error"])
				}
			}
			if n := r.count(`SELECT count(*) FROM entries WHERE id IN (?,?,?,?,?,?)`, a, b, c, d, e, f); n != 6 {
				t.Errorf("[R4-S1] only %d of 6 read-only entries (%s) are indexed", n, shape.name)
			}

			// Exported verbatim.
			code, ex := r.do("POST", "/export/folder", map[string]any{"include_own_private": true})
			if code != 200 {
				t.Errorf("[R3-N14] export with read-only entries (%s) -> %d %v", shape.name, code, ex)
			} else {
				dir := r.exportDir(ex)
				for _, name := range []string{"A", "B", "C", "E", "F"} {
					rel := filepath.Dir(filepath.FromSlash(r.relOf(ids[name])))
					got, err := os.ReadFile(filepath.Join(dir, rel, "entry.json"))
					if err != nil {
						t.Errorf("[R4-S1] read-only entry %s (%s) is missing from the owner's export: %v", name, shape.name, err)
					} else if !bytes.Equal(got, disk[name]) {
						t.Errorf("[R4-S1] read-only entry %s (%s) was not exported verbatim", name, shape.name)
					}
				}
			}

			// Every write except the owner's delete is refused, and disk is untouched.
			arch := filepath.Join(r.absData, "archives")
			before := invStoreR4TreeSig(t, arch)
			type write struct {
				what string
				tok  string
				do   func(tok string) (int, map[string]any)
			}
			writes := []write{
				{"PATCH content", r.tok, func(tok string) (int, map[string]any) {
					return r.doAs(tok, "PATCH", "/entries/"+a, map[string]any{"expected_revision": 1, "title": "edited"})
				}},
				{"PATCH narrowing", r.tok, func(tok string) (int, map[string]any) {
					return r.doAs(tok, "PATCH", "/entries/"+a, map[string]any{"expected_revision": 1, "visibility": "private"})
				}},
				{"owner transcript correction", r.tok, func(tok string) (int, map[string]any) {
					return r.doAs(tok, "PATCH", "/entries/"+a, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{aMedia: "fixed"}})
				}},
				{"draft Done (revise)", r.tok, func(tok string) (int, map[string]any) { return r.doAs(tok, "POST", "/drafts/"+draft+"/done", nil) }},
				{"share", r.tok, func(tok string) (int, map[string]any) {
					return r.doAs(tok, "POST", "/entries/"+b+"/share", map[string]any{"expected_revision": 1})
				}},
				{"re-share", r.tok, func(tok string) (int, map[string]any) {
					return r.doAs(tok, "POST", "/entries/"+c+"/share", map[string]any{"expected_revision": 1})
				}},
				{"pin add", r.tok, func(tok string) (int, map[string]any) {
					return r.doAs(tok, "POST", "/entries/"+a+"/pins", map[string]any{"world_item_id": w2})
				}},
				{"pin remove", r.tok, func(tok string) (int, map[string]any) {
					return r.doAs(tok, "DELETE", "/entries/"+a+"/pins/"+w1, nil)
				}},
				{"restore", r.tok, func(tok string) (int, map[string]any) { return r.doAs(tok, "POST", "/entries/"+d+"/restore", nil) }},
				{"contributor transcript correction", alexTok, func(tok string) (int, map[string]any) {
					return r.doAs(tok, "PATCH", "/entries/"+a, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{aMedia: "fixed by alex"}})
				}},
				{"contributor pin add", alexTok, func(tok string) (int, map[string]any) {
					return r.doAs(tok, "POST", "/entries/"+a+"/pins", map[string]any{"world_item_id": w2})
				}},
			}
			for _, w := range writes {
				code, res := w.do(w.tok)
				if w.tok == alexTok && shape.accessRelevant {
					// Owner-only (fail closed): hidden from the contributor, so 404 is right too.
					if code != 404 && !invStoreR4IsReadOnly(code, res) {
						t.Errorf("[RULE-21] %s on an owner-only read-only entry (%s) -> %d %v, want 404 or 409 read-only", w.what, shape.name, code, res)
					}
					continue
				}
				if !invStoreR4IsReadOnly(code, res) {
					t.Errorf("[R4-S1] %s on a read-only entry (%s) -> %d %v, want 409 {\"error\":\"read-only: ...\"}", w.what, shape.name, code, res)
				}
			}
			if diff := invStoreR4TreeDiff(before, invStoreR4TreeSig(t, arch)); len(diff) > 0 {
				t.Errorf("[R4-S3] refused writes on read-only entries (%s) changed archives/: %s", shape.name, strings.Join(diff, ", "))
			}
			for name, id := range ids {
				if name == "D" {
					continue
				}
				if got, _ := os.ReadFile(filepath.Join(r.archDir(), filepath.FromSlash(r.relOf(id)))); !bytes.Equal(got, disk[name]) {
					t.Errorf("[R4-S1] read-only entry %s (%s) was rewritten", name, shape.name)
				}
			}
			if n := r.count(`SELECT count(*) FROM entries WHERE shared_from_entry_id=? AND deleted_utc IS NULL`, b); n != 0 {
				t.Errorf("[R4-S3] sharing a read-only entry (%s) created a shared copy", shape.name)
			}
			_ = cCopy

			// The owner may still delete it.
			if code, res := r.do("DELETE", "/entries/"+e, nil); code != 204 {
				t.Errorf("[RULE-21] owner soft delete of a read-only entry (%s) -> %d %v, want 204", shape.name, code, res)
			}
			if code, res := r.do("DELETE", "/entries/"+f+"?hard=true", nil); code != 204 {
				t.Errorf("[RULE-21] owner hard delete of a read-only entry (%s) -> %d %v, want 204", shape.name, code, res)
			}
			if code, _ := r.doAs(alexTok, "DELETE", "/entries/"+a, nil); code == 204 {
				t.Errorf("[RULE-22] a contributor deleted the owner's read-only entry (%s)", shape.name)
			}
			r.restart()
			r.assertLiveEqualsRebuilt("R4-S1")
		})
	}
}

// invStoreR4CatalogCase is one catalog file made parseable-but-undecodable.
type invStoreR4CatalogCase struct {
	name   string
	file   func(r *invStoreRig) string
	break_ func(t *testing.T, p string)
	// writes that would rewrite the file: each must answer 409 while it is broken.
	writes func(r *invStoreRig, b invStoreR4Base, alexTok string) map[string]func() (int, map[string]any)
	// after the file is fixed, this write must succeed.
	afterFix func(r *invStoreRig, b invStoreR4Base) (int, map[string]any)
	kept     []string // row counts that must survive restart and reindex
}

func invStoreR4CatalogCases() []invStoreR4CatalogCase {
	ents := func(r *invStoreRig) string { return filepath.Join(r.archDir(), "entities.json") }
	priv := func(r *invStoreRig) string { return filepath.Join(r.archDir(), "private", "sam", "entities.json") }
	birthC1900 := func(t *testing.T, p string) {
		invStoreEditJSON(t, p, func(m map[string]any) {
			m["entities"].([]any)[0].(map[string]any)["birth"] = "c. 1900"
		})
	}
	return []invStoreR4CatalogCase{
		{name: "entities.json-archive", file: ents, break_: birthC1900,
			kept: []string{`SELECT count(*) FROM entities WHERE visibility='archive'`, `SELECT count(*) FROM shared_events WHERE visibility='archive'`, `SELECT count(*) FROM entry_entities`},
			writes: func(r *invStoreRig, b invStoreR4Base, alexTok string) map[string]func() (int, map[string]any) {
				return map[string]func() (int, map[string]any){
					"create archive-wide entity": func() (int, map[string]any) {
						return r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "New"})
					},
					"create archive-wide shared event": func() (int, map[string]any) {
						return r.do("POST", "/shared-events", map[string]any{"visibility": "archive", "title": "New ev", "date_sort": "1990-05-06"})
					},
					"create entity link": func() (int, map[string]any) {
						return r.do("POST", "/entity-links", map[string]any{"from_entity_id": b.grandpa, "to_entity_id": b.grandma, "relation": "spouse_of"})
					},
					"promote private entity": func() (int, map[string]any) {
						return r.do("POST", "/entities/"+b.secret+"/make-archive-wide", nil)
					},
					"promote private shared event": func() (int, map[string]any) {
						return r.do("POST", "/shared-events/"+b.evPriv+"/make-archive-wide", nil)
					},
				}
			},
			afterFix: func(r *invStoreRig, b invStoreR4Base) (int, map[string]any) {
				return r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "After fix"})
			}},
		{name: "entities.json-private", file: priv, break_: birthC1900,
			kept: []string{`SELECT count(*) FROM entities WHERE visibility='private'`, `SELECT count(*) FROM shared_events WHERE visibility='private'`},
			writes: func(r *invStoreRig, b invStoreR4Base, alexTok string) map[string]func() (int, map[string]any) {
				return map[string]func() (int, map[string]any){
					"create private entity": func() (int, map[string]any) {
						return r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "New secret"})
					},
					"create private shared event": func() (int, map[string]any) {
						return r.do("POST", "/shared-events", map[string]any{"visibility": "private", "title": "New priv ev", "date_sort": "1990-05-06"})
					},
					"promote private entity": func() (int, map[string]any) {
						return r.do("POST", "/entities/"+b.secret+"/make-archive-wide", nil)
					},
				}
			},
			afterFix: func(r *invStoreRig, b invStoreR4Base) (int, map[string]any) {
				return r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "After fix"})
			}},
		{name: "archive.json", file: func(r *invStoreRig) string { return filepath.Join(r.archDir(), "archive.json") },
			break_: func(t *testing.T, p string) {
				invStoreEditJSON(t, p, func(m map[string]any) {
					m["members"] = map[string]any{"sam": "owner", "alex": "contributor"}
				})
			},
			kept: []string{`SELECT count(*) FROM archive_members`},
			writes: func(r *invStoreRig, b invStoreR4Base, alexTok string) map[string]func() (int, map[string]any) {
				return map[string]func() (int, map[string]any){
					"invitation acceptance (adds a member)": func() (int, map[string]any) {
						code, _ := r.inviteMember("carol")
						return code, map[string]any{}
					},
				}
			},
			afterFix: func(r *invStoreRig, b invStoreR4Base) (int, map[string]any) {
				code, _ := r.inviteMember("dave")
				return code, map[string]any{}
			}},
		{name: "legacy.json", file: func(r *invStoreRig) string { return filepath.Join(r.archDir(), "legacy.json") },
			break_: func(t *testing.T, p string) {
				invStoreEditJSON(t, p, func(m map[string]any) {
					m["configs"] = map[string]any{"sam": map[string]any{"veto_window_days": "thirty"}}
				})
			}},
	}
}

// TestInvStoreUndecodableCatalogFilesKeptAndWritesRefused: a catalog file
// (entities.json archive-wide or private, archive.json, legacy.json) that is
// valid JSON but doesn't decode (birth:"c. 1900", members as an object) is
// left byte-identical in place through restart, reindex and export; its DB
// rows are kept (members keep access); every write that would rewrite it
// answers 409 and leaves it untouched; once the file is fixed, writes work
// and live == rebuilt (R4-S1, SCHEMA §6 case 2, rule 3).
func TestInvStoreUndecodableCatalogFilesKeptAndWritesRefused(t *testing.T) {
	for _, c := range invStoreR4CatalogCases() {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := invStoreNewRig(t)
			b, alexTok := invStoreR4SetupBase(t, r)
			p := c.file(r)
			orig, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("setup: %s missing: %v", p, err)
			}
			before := map[string]int{}
			for _, q := range c.kept {
				before[q] = r.count(q)
			}
			c.break_(t, p)
			broken, _ := os.ReadFile(p)
			still := func(stage string) {
				t.Helper()
				if got, err := os.ReadFile(p); err != nil {
					t.Errorf("[R4-S1] %s: parseable %s left archives/ (%v); quarantine=%v", stage, c.name, err, invStoreListFiles(filepath.Join(r.absData, "quarantine")))
				} else if !bytes.Equal(got, broken) {
					t.Errorf("[R4-S1] %s: parseable %s was rewritten in place", stage, c.name)
				}
				for _, q := range c.kept {
					if n := r.count(q); n != before[q] {
						t.Errorf("[R4-S1] %s: undecodable %s changed DB rows (%s: %d -> %d); rows must be kept", stage, c.name, q, before[q], n)
					}
				}
				for who, tok := range map[string]string{"sam": r.tok, "alex": alexTok} {
					if code, _ := r.doAs(tok, "GET", "/entries/"+b.fam, nil); code != 200 {
						t.Errorf("[R4-S1] %s: %s lost access to the archive while %s is undecodable (GET -> %d)", stage, who, c.name, code)
					}
				}
			}
			w := r.restart()
			still("restart")
			if !invStoreR4Warned(w, filepath.Base(p)) {
				t.Errorf("[R4-S1] restart did not report the undecodable %s as a warning: %v", c.name, w)
			}
			r.restart()
			still("second restart")
			if _, err := archive.Reindex(context.Background(), r.dataDir, r.db); err != nil {
				t.Errorf("[R4-S2] reindex aborted on an undecodable %s: %v", c.name, err)
			}
			still("reindex")
			code, ex := r.do("POST", "/export/folder", map[string]any{"include_own_private": true})
			if code != 200 {
				t.Errorf("[R3-N14] export with an undecodable %s -> %d %v", c.name, code, ex)
			} else {
				rel, _ := filepath.Rel(r.archDir(), p)
				if got, err := os.ReadFile(filepath.Join(r.exportDir(ex), rel)); err == nil && !bytes.Equal(got, broken) {
					t.Errorf("[R4-S1] export rewrote %s instead of copying it verbatim", c.name)
				}
			}
			still("export")
			if c.writes != nil {
				for what, do := range c.writes(r, b, alexTok) {
					code, res := do()
					if code != 409 {
						t.Errorf("[R4-S1] %s while %s is undecodable -> %d %v, want 409 (it would rewrite the file)", what, c.name, code, res)
					}
					if got, _ := os.ReadFile(p); !bytes.Equal(got, broken) {
						t.Errorf("[R4-S1] %s rewrote the undecodable %s", what, c.name)
						_ = os.WriteFile(p, broken, 0o644)
					}
				}
			}
			still("refused writes")

			// Fix the file: everything works again and the DB converges.
			if err := os.WriteFile(p, orig, 0o644); err != nil {
				t.Fatal(err)
			}
			r.restart()
			if c.afterFix != nil {
				if code, res := c.afterFix(r, b); code < 200 || code >= 300 {
					t.Errorf("[R4-S1] after fixing %s, the write is still refused: %d %v", c.name, code, res)
				}
			}
			r.restart()
			r.assertLiveEqualsRebuilt("R4-S1")
		})
	}
}
