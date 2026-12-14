package api

// INVARIANTS.md #11 "Widening copies, narrowing moves, and only the owner does
// either", plus the edit rule from SCHEMA §2 (rule 22): only the owner changes
// content, visibility or existence; contributors may only correct transcripts
// (valid media keys) and pin (matching date); readers are read-only; restore is
// the owner's, or an admin's for family and public entries only, and answers
// with a status alone. Media IDs are assigned by the server (SCHEMA §8,
// Security mechanisms, 4), so every test reads them back from disk.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// invPrivAudioMedia is a remote (Immich) audio file. id is only the client's
// suggestion, which the server ignores; client_ref is the client's own
// correlation value.
func invPrivAudioMedia(id, sha string) map[string]any {
	return map[string]any{"id": id, "client_ref": "cref-" + id, "role": "primary", "origin": "immich", "external_ref": "immich:asset:" + id[:8], "mime": "audio/ogg", "sha256": sha}
}

func TestInvPrivEditRuleOwnerContributorReader(t *testing.T) {
	e := invPrivSetup(t)
	e.world("invpriv-wi-same", "2001-02-03", "Same day")
	e.world("invpriv-wi-other", "1969-07-20", "Other day")
	ae := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Archive Person", "visibility": "archive"})
	fam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "type": "audio", "title": "sam's memo", "media": []any{invPrivAudioMedia(invPrivNewUUID(), strings.Repeat("a", 64))}})
	mid := e.mediaIDs(fam)[0]
	famDir := e.entryDir(fam)
	manifestBefore := e.readFile(filepath.Join(famDir, "entry.json"))

	// Contributor: everything but transcript corrections and pins is refused.
	for _, c := range []struct {
		name, m, p string
		body       any
	}{
		{"PATCH title", "PATCH", "/entries/" + fam, map[string]any{"expected_revision": 1, "title": "hijack"}},
		{"PATCH body", "PATCH", "/entries/" + fam, map[string]any{"expected_revision": 1, "body": "hijack"}},
		{"PATCH visibility narrow", "PATCH", "/entries/" + fam, map[string]any{"expected_revision": 1, "visibility": "private"}},
		{"PATCH visibility widen", "PATCH", "/entries/" + fam, map[string]any{"expected_revision": 1, "visibility": "public"}},
		{"PATCH entity_ids", "PATCH", "/entries/" + fam, map[string]any{"expected_revision": 1, "entity_ids": []string{ae["id"].(string)}}},
		{"PATCH transcript+title", "PATCH", "/entries/" + fam, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{mid: "x"}, "title": "hijack"}},
		{"DELETE soft", "DELETE", "/entries/" + fam, nil},
		{"DELETE hard", "DELETE", "/entries/" + fam + "?hard=true", nil},
		{"share public", "POST", "/entries/" + fam + "/share", map[string]any{"expected_revision": 1, "visibility": "public"}},
		{"edit draft on others' entry", "POST", "/drafts", map[string]any{"record_type": "entry", "target_id": fam, "content": map[string]any{"title": "hijack"}}},
	} {
		if code, body := e.raw(c.m, c.p, e.alex, c.body); code != 403 {
			t.Errorf("[NEW] contributor %s on sam's family entry -> %d %s, want 403 (only the owner changes content, visibility or existence)", c.name, code, invPrivTrunc(body))
		}
	}
	if code, body := e.raw("PATCH", "/entries/"+fam, e.alex, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{"not-a-media-id": "x"}}); code != 400 {
		t.Errorf("[R1-ShouldFix] contributor transcript correction with a key that is not a media ID -> %d %s, want 400", code, invPrivTrunc(body))
	}
	if code, body := e.raw("POST", "/entries/"+fam+"/pins", e.alex, map[string]any{"world_item_id": "invpriv-wi-other"}); code != 400 {
		t.Errorf("[R2-C9] contributor pin of a world item from another date -> %d %s, want 400", code, invPrivTrunc(body))
	}
	if got := e.readFile(filepath.Join(e.entryDir(fam), "entry.json")); got != manifestBefore {
		t.Errorf("[NEW] refused contributor requests still changed sam's entry.json")
	}
	code, res := e.js("PATCH", "/entries/"+fam, e.alex, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{mid: "Alex fixed this"}})
	if code != 200 || invPrivMapGet(res, "transcript_corrections", mid) != "Alex fixed this" {
		t.Errorf("[NEW] contributor transcript correction with a valid media key -> %d %v, want 200 and stored", code, res["error"])
	}
	if code, body := e.raw("POST", "/entries/"+fam+"/pins", e.alex, map[string]any{"world_item_id": "invpriv-wi-same"}); code != 201 {
		t.Errorf("[NEW] contributor pin of a same-date world item -> %d %s, want 201", code, invPrivTrunc(body))
	}
	var title, vis string
	var del *string
	_ = e.db.QueryRow(`SELECT COALESCE(title,''), visibility, deleted_utc FROM entries WHERE id = ?`, fam).Scan(&title, &vis, &del)
	if title != "sam's memo" || vis != "family" || del != nil {
		t.Errorf("[NEW] after contributor attempts sam's entry is title=%q visibility=%q deleted=%v", title, vis, del != nil)
	}

	// Reader: read-only, and refused writes leave the archive untouched.
	before := e.treeHash()
	rev := e.currentRev(fam)
	for _, c := range []struct {
		name, m, p string
		body       any
	}{
		{"transcript correction", "PATCH", "/entries/" + fam, map[string]any{"expected_revision": rev, "transcript_corrections": map[string]any{mid: "rita"}}},
		{"pin", "POST", "/entries/" + fam + "/pins", map[string]any{"world_item_id": "invpriv-wi-same"}},
		{"unpin", "DELETE", "/entries/" + fam + "/pins/invpriv-wi-same", nil},
		{"create entry", "POST", "/entries", map[string]any{"visibility": "private", "times": invPrivTimes()}},
		{"create draft", "POST", "/drafts", map[string]any{"record_type": "entry", "content": map[string]any{}}},
		{"create entity", "POST", "/entities", map[string]any{"name": "x", "visibility": "private"}},
		{"create event", "POST", "/shared-events", map[string]any{"title": "x", "date_sort": "2001-01-01", "visibility": "private"}},
		{"create link", "POST", "/entity-links", map[string]any{"from_entity_id": ae["id"], "to_entity_id": ae["id"], "relation": "x"}},
		{"make-archive-wide", "POST", "/entities/" + ae["id"].(string) + "/make-archive-wide", nil},
		{"delete", "DELETE", "/entries/" + fam, nil},
		{"share", "POST", "/entries/" + fam + "/share", map[string]any{"expected_revision": rev, "visibility": "public"}},
	} {
		if code, body := e.raw(c.m, c.p, e.rita, c.body); code != 403 {
			t.Errorf("[NEW] reader %s -> %d %s, want 403", c.name, code, invPrivTrunc(body))
		}
	}
	if d := invPrivTreeDiff(before, e.treeHash()); len(d) > 0 {
		t.Errorf("[NEW] refused reader writes changed files: %v", d)
	}
	if code, _ := e.raw("GET", "/entries/"+fam, e.rita, nil); code != 200 {
		t.Errorf("[NEW] reader cannot read a family entry: %d", code)
	}

	// Existence: only the owner (or an admin) may bring a deleted entry back.
	e.mustOK(204, "DELETE", "/entries/"+fam, e.sam, nil)
	c1, b1 := e.raw("POST", "/entries/"+fam+"/restore", e.alex, nil)
	c2, b2 := e.raw("POST", "/entries/"+invPrivFakeEntryID+"/restore", e.alex, nil)
	if c1 != c2 || invPrivNormalize(b1, fam) != invPrivNormalize(b2, invPrivFakeEntryID) {
		t.Errorf("[R2-B13] contributor restoring sam's deleted family entry answered %d %s, a missing ID %d %s", c1, invPrivTrunc(b1), c2, invPrivTrunc(b2))
	}
	var stillDel *string
	_ = e.db.QueryRow(`SELECT deleted_utc FROM entries WHERE id = ?`, fam).Scan(&stillDel)
	if stillDel == nil {
		t.Errorf("[R2-B13] a contributor restored sam's deleted entry")
	}
}

// Done goes through exactly the PATCH path: no widening, ref checks, folder
// move and removal row on narrowing.
func TestInvPrivDoneSameChecksAsPatch(t *testing.T) {
	e := invPrivSetup(t)
	done := func(target string, content map[string]any) (int, map[string]any) {
		d := e.mustOK(201, "POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "target_id": target, "content": content})
		code, res := e.js("POST", "/drafts/"+d["id"].(string)+"/done", e.sam, nil)
		if code != 200 {
			e.raw("DELETE", "/drafts/"+d["id"].(string), e.sam, nil) // refused Done leaves the draft open
		}
		return code, res
	}
	for _, via := range []string{"Done", "PATCH"} {
		apply := func(target string, content map[string]any) (int, map[string]any) {
			if via == "Done" {
				return done(target, content)
			}
			content["expected_revision"] = e.currentRev(target)
			return e.js("PATCH", "/entries/"+target, e.sam, content)
		}
		// Narrowing moves the folder and records a removal; the family can no longer see it.
		fam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "to narrow " + via})
		if code, res := apply(fam, map[string]any{"visibility": "private"}); code != 200 {
			t.Errorf("[R1-#13] %s family->private -> %d %v, want 200", via, code, res["error"])
		} else {
			if !strings.Contains(filepath.ToSlash(e.entryDir(fam)), "/private/sam/") {
				t.Errorf("[R1-#13] %s family->private left the folder at %s", via, e.entryDir(fam))
			}
			var n int
			_ = e.db.QueryRow(`SELECT COUNT(*) FROM entry_removals WHERE entry_id = ? AND reason = 'narrowed'`, fam).Scan(&n)
			if n != 1 {
				t.Errorf("[R1-#13] %s family->private wrote %d 'narrowed' removal rows, want 1", via, n)
			}
			c1, b1 := e.raw("GET", "/entries/"+fam, e.alex, nil)
			c2, b2 := e.raw("GET", "/entries/"+invPrivFakeEntryID, e.alex, nil)
			if c1 != c2 || invPrivNormalize(b1, fam) != invPrivNormalize(b2, invPrivFakeEntryID) {
				t.Errorf("[R1-#13] after %s narrowing alex GET -> %d, missing -> %d", via, c1, c2)
			}
		}
		// public -> family is a legitimate narrowing.
		pub := e.mustEntry(e.sam, map[string]any{"visibility": "public", "title": "pub " + via})
		if code, res := apply(pub, map[string]any{"visibility": "family"}); code != 200 || res["visibility"] != "family" {
			t.Errorf("[R2-C9] %s public->family -> %d %v, want 200", via, code, res["error"])
		}
		// No widening, from private or after_death.
		for _, from := range []string{"private", "after_death"} {
			id := e.mustEntry(e.sam, map[string]any{"visibility": from, "title": "secret " + via})
			if code, res := apply(id, map[string]any{"visibility": "family"}); code != 400 {
				t.Errorf("[R1-#13] %s %s->family -> %d %v, want 400 (widening only via share)", via, from, code, res["visibility"])
			}
			var v string
			_ = e.db.QueryRow(`SELECT visibility FROM entries WHERE id = ?`, id).Scan(&v)
			if v != from {
				t.Errorf("[R1-#13] %s %s->family changed visibility to %q", via, from, v)
			}
			if code, _ := e.raw("GET", "/entries/"+id, e.alex, nil); code != 404 {
				t.Errorf("[R1-#13] after %s widening attempt alex GET %s entry -> %d", via, from, code)
			}
		}
		// Ref checks: a family entry can't take a private entity or event.
		pe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Secret " + via, "visibility": "private"})
		pev := e.mustOK(201, "POST", "/shared-events", e.sam, map[string]any{"title": "Secret " + via, "date_sort": "2001-01-01", "visibility": "private"})
		fam2 := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "fam2 " + via})
		if code, res := apply(fam2, map[string]any{"entity_ids": []string{pe["id"].(string)}}); code != 400 {
			t.Errorf("[R1-#13] %s adding a private entity to a family entry -> %d %v, want 400", via, code, res["entity_ids"])
		}
		if code, res := apply(fam2, map[string]any{"shared_event_id": pev["id"]}); code != 400 {
			t.Errorf("[R1-#13] %s adding a private shared event to a family entry -> %d %v, want 400", via, code, res["shared_event_id"])
		}
	}
	// Stale base revision on Done is a conflict, not a silent overwrite.
	fam3 := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "fam3"})
	d := e.mustOK(201, "POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "target_id": fam3, "content": map[string]any{"title": "from draft"}})
	e.mustOK(200, "PATCH", "/entries/"+fam3, e.sam, map[string]any{"expected_revision": 1, "title": "concurrent"})
	if code, res := e.js("POST", "/drafts/"+d["id"].(string)+"/done", e.sam, nil); code != 409 {
		t.Errorf("[R1-#13] Done on a stale base_revision -> %d %v, want 409", code, res["title"])
	}
}

func TestInvPrivShareStripsPrivateMetadata(t *testing.T) {
	e := invPrivSetup(t)
	ae := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Archive Person", "visibility": "archive"})
	archEnt := ae["id"].(string)
	pe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Secret Uncle", "visibility": "private"})
	privEnt := pe["id"].(string)
	pev := e.mustOK(201, "POST", "/shared-events", e.sam, map[string]any{"title": "Secret Party", "date_sort": "2001-02-03", "visibility": "private"})
	privEv := pev["id"].(string)
	otherPriv := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "other private"})
	famEntry := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "visible"})
	src := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "v1", "body": "first draft " + invPrivSecret + "-v1"})
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 1, "body": "second " + invPrivSecret + "-v2"})
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 2, "body": "final shared body",
		"entity_ids": []string{archEnt, privEnt}, "author_entity_id": privEnt, "shared_event_id": privEv,
		"links": []any{
			map[string]any{"ref": "timestamp:entry:" + otherPriv, "relation": "about"},
			map[string]any{"ref": "timestamp:entry:" + famEntry, "relation": "about"},
			map[string]any{"ref": "cypherlog:project:unapproved", "relation": "about"},
			map[string]any{"ref": "nomoxcel:sheet:approved", "relation": "about"},
		}})
	if code, body := e.raw("POST", "/entries/"+src+"/share", e.alex, map[string]any{"expected_revision": 3}); code == 201 || code == 200 {
		t.Errorf("[R1-#14] a contributor shared sam's entry: %d %s", code, invPrivTrunc(body))
	}
	code, sh := e.js("POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 3, "allowed_external_refs": []string{"nomoxcel:sheet:approved"}})
	if code != 201 {
		t.Fatalf("[NEW] owner share -> %d %v", code, sh)
	}
	cp := sh["id"].(string)
	_, g := e.js("GET", "/entries/"+cp, e.alex, nil)
	raw, _ := json.Marshal(g)
	got := string(raw)
	for _, leak := range []struct{ what, s string }{
		{"private entity", privEnt}, {"private shared event", privEv}, {"link to a private entry", otherPriv},
		{"unapproved external link", "cypherlog:project:unapproved"}, {"earlier private revision text", invPrivSecret},
	} {
		if strings.Contains(got, leak.s) {
			t.Errorf("[NEW] shared copy as seen by alex carries the %s", leak.what)
		}
	}
	for _, keep := range []struct{ what, s string }{{"archive-wide entity", archEnt}, {"link to a family entry", famEntry}, {"approved external link", "nomoxcel:sheet:approved"}, {"current body", "final shared body"}} {
		if !strings.Contains(got, keep.s) {
			t.Errorf("[NEW] shared copy dropped the %s", keep.what)
		}
	}
	if n := len(invPrivList(g, "revisions")); n != 1 {
		t.Errorf("[R1-#13] shared copy exposes %d revisions to the family, want 1 (no private history)", n)
	}
	if hits := invPrivScanDir(e.entryDir(cp), []string{invPrivSecret, privEnt, privEv, otherPriv}); len(hits) > 0 {
		t.Errorf("[NEW] shared copy folder on disk carries private data: %v", hits)
	}
	// Sharing an entry that is already family is refused and never duplicates.
	if code, _ := e.raw("POST", "/entries/"+famEntry+"/share", e.sam, map[string]any{"expected_revision": 1}); code != 400 {
		t.Errorf("[R2-C2] sharing an already-family entry -> %d, want 400", code)
	}
	var n int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM entries WHERE shared_from_entry_id = ?`, famEntry).Scan(&n)
	if n != 0 {
		t.Errorf("[R2-C2] sharing an already-family entry created %d copies", n)
	}
}

func TestInvPrivReshareRevisesSameCopyAndKeepsCorrections(t *testing.T) {
	e := invPrivSetup(t)
	src := e.mustEntry(e.sam, map[string]any{"visibility": "private", "type": "audio", "title": "memo v1",
		"media": []any{invPrivAudioMedia(invPrivNewUUID(), strings.Repeat("a", 64)), invPrivAudioMedia(invPrivNewUUID(), strings.Repeat("b", 64))}})
	m2 := e.mediaBySHA(src)[strings.Repeat("b", 64)]
	sh := e.mustOK(201, "POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 1})
	cp := sh["id"].(string)
	var cm1 string
	for _, m := range invPrivList(sh, "media") {
		mm := m.(map[string]any)
		if mm["sha256"] == strings.Repeat("a", 64) {
			cm1 = mm["id"].(string)
		}
	}
	if code, res := e.js("PATCH", "/entries/"+cp, e.alex, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{cm1: "ALEX CORRECTION"}}); code != 200 {
		t.Fatalf("[NEW] alex corrects family copy -> %d %v", code, res["error"])
	}
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 1, "title": "memo v2", "transcript_corrections": map[string]any{m2: "SAM CORRECTION"}})
	pe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Secret", "visibility": "private"})
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 2, "entity_ids": []string{pe["id"].(string)}})

	code, res := e.js("POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 3})
	if code != 200 || res["id"] != cp {
		t.Errorf("[R2-C2] re-share -> %d id=%v, want 200 revising the existing copy %s", code, res["id"], cp)
	}
	var n int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM entries WHERE shared_from_entry_id = ? AND deleted_utc IS NULL`, src).Scan(&n)
	if n != 1 {
		t.Errorf("[R2-C2] re-share left %d family copies, want 1", n)
	}
	_, g := e.js("GET", "/entries/"+cp, e.alex, nil)
	entry, _ := g["entry"].(map[string]any)
	if invPrivMapGet(entry, "title") != "memo v2" {
		t.Errorf("[R2-C2] re-share did not refresh the copy's title: %v", invPrivMapGet(entry, "title"))
	}
	corr, _ := entry["transcript_corrections"].(map[string]any)
	if corr[cm1] != "ALEX CORRECTION" {
		t.Errorf("[R3-N11] re-share erased alex's transcript correction on the family copy: corrections now %v", corr)
	}
	foundSam := false
	for _, v := range corr {
		if v == "SAM CORRECTION" {
			foundSam = true
		}
	}
	if !foundSam {
		t.Errorf("[R2-C2] re-share did not carry the owner's new transcript correction: %v", corr)
	}
	b, _ := json.Marshal(g)
	if strings.Contains(string(b), pe["id"].(string)) {
		t.Errorf("[NEW] re-share carried a private entity into the family copy")
	}
}

func TestInvPrivEncryptedEntriesNeverRewrittenAsPlaintext(t *testing.T) {
	e := invPrivSetup(t)
	enc := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "will be encrypted"})
	e.setEncrypted(enc)
	encManifest := filepath.Join(e.entryDir(enc), "entry.json")
	checkStillEncrypted := func(what, p, plaintext string) {
		s := e.readFile(p)
		if !strings.Contains(s, "age-scrypt-v1") || (plaintext != "" && strings.Contains(s, plaintext)) {
			t.Errorf("[R2-B11] %s rewrote an encrypted manifest as plaintext", what)
		}
	}
	if code, res := e.js("POST", "/entries/"+enc+"/share", e.sam, map[string]any{"expected_revision": 1}); code != 400 {
		t.Errorf("[R2-B11] share of an encrypted entry -> %d %v, want 400", code, res["error"])
	}
	if code, res := e.js("PATCH", "/entries/"+enc, e.sam, map[string]any{"expected_revision": 1, "title": "PLAINTEXT-PATCH"}); code != 400 {
		t.Errorf("[R2-B11] PATCH of an encrypted entry -> %d %v, want 400", code, res["error"])
	}
	checkStillEncrypted("PATCH", encManifest, "PLAINTEXT-PATCH")
	if code, d := e.js("POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "target_id": enc, "content": map[string]any{"title": "PLAINTEXT-DONE"}}); code == 201 {
		if code, res := e.js("POST", "/drafts/"+d["id"].(string)+"/done", e.sam, nil); code != 400 {
			t.Errorf("[R2-B11] Done of a plaintext draft onto an encrypted entry -> %d %v, want 400", code, res["error"])
		}
	}
	checkStillEncrypted("Done", encManifest, "PLAINTEXT-DONE")

	// A contributor's transcript correction can't rewrite an encrypted family entry either.
	encFam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "type": "audio", "media": []any{invPrivAudioMedia(invPrivNewUUID(), strings.Repeat("c", 64))}})
	mid := e.mediaIDs(encFam)[0]
	e.setEncrypted(encFam)
	if code, _ := e.js("PATCH", "/entries/"+encFam, e.alex, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{mid: "PLAINTEXT-CORR"}}); code != 400 {
		t.Errorf("[R2-B11] transcript correction on an encrypted entry -> %d, want 400", code)
	}
	checkStillEncrypted("transcript correction", filepath.Join(e.entryDir(encFam), "entry.json"), "PLAINTEXT-CORR")

	// Re-share must refuse to write into a family copy that is already encrypted.
	src := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "plain source"})
	sh := e.mustOK(201, "POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 1})
	cp := sh["id"].(string)
	e.setEncrypted(cp)
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 1, "title": "PLAINTEXT-RESHARE"})
	if code, res := e.js("POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 2}); code < 400 || code >= 500 {
		t.Errorf("[R3-Lower] re-share into an already-encrypted family copy -> %d (encryption=%v title=%v), want a 4xx refusal", code, res["encryption"], res["title"])
	}
	s := e.readFile(filepath.Join(e.entryDir(cp), "entry.json"))
	if !strings.Contains(s, "age-scrypt-v1") || strings.Contains(s, "PLAINTEXT-RESHARE") {
		t.Errorf("[R3-Lower] re-share wrote plaintext into an encrypted family copy")
	}
}

func TestInvPrivRestoreOwnerOrAdminStatusOnly(t *testing.T) {
	e := invPrivSetup(t)
	ap := e.mustEntry(e.alex, map[string]any{"visibility": "private", "title": "ALEX PRIVATE TITLE", "body": "alex body"})
	e.mustOK(204, "DELETE", "/entries/"+ap, e.alex, nil)
	famTok := e.samFamilyToken()
	for _, c := range []struct{ name, tok string }{{"bob-contributor", e.bob}, {"rita-reader", e.rita}, {"sam-family-token", famTok}} {
		c1, b1 := e.raw("POST", "/entries/"+ap+"/restore", c.tok, nil)
		c2, b2 := e.raw("POST", "/entries/"+invPrivFakeEntryID+"/restore", c.tok, nil)
		if c1 != c2 || invPrivNormalize(b1, ap) != invPrivNormalize(b2, invPrivFakeEntryID) {
			t.Errorf("[R2-B13] %s restoring alex's deleted private entry answered %d %s ; a missing ID %d %s", c.name, c1, invPrivTrunc(b1), c2, invPrivTrunc(b2))
		}
	}
	statusOnly := func(who, body string) {
		var m map[string]any
		_ = json.Unmarshal([]byte(body), &m)
		for k := range m {
			if k != "status" && k != "id" {
				t.Errorf("[R2-B13] %s restore response carries %q; it must answer with a status only: %s", who, k, invPrivTrunc(body))
			}
		}
		if strings.Contains(body, "ALEX") || strings.Contains(body, "alex body") {
			t.Errorf("[R2-B13] %s restore response leaks entry content: %s", who, invPrivTrunc(body))
		}
	}
	// Rule 22: an admin may restore soft-deleted family and public entries only.
	// Someone else's private one is hidden from the admin like from anyone else.
	c1, b1 := e.raw("POST", "/entries/"+ap+"/restore", e.sam, nil)
	c2, b2 := e.raw("POST", "/entries/"+invPrivFakeEntryID+"/restore", e.sam, nil)
	if c1 != c2 || invPrivNormalize(b1, ap) != invPrivNormalize(b2, invPrivFakeEntryID) {
		t.Errorf("[R4-P6] admin restoring alex's deleted private entry answered %d %s ; a missing ID %d %s", c1, invPrivTrunc(b1), c2, invPrivTrunc(b2))
	}
	var apDel *string
	_ = e.db.QueryRow(`SELECT deleted_utc FROM entries WHERE id = ?`, ap).Scan(&apDel)
	if apDel == nil {
		t.Errorf("[R4-P6] the admin un-deleted alex's private entry")
	}
	// A family entry the admin may restore, learning nothing beyond the status.
	af := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "ALEX FAMILY TITLE", "body": "alex body"})
	e.mustOK(204, "DELETE", "/entries/"+af, e.alex, nil)
	code, body := e.raw("POST", "/entries/"+af+"/restore", e.sam, nil)
	if code != 200 {
		t.Errorf("[R2-B13] admin restore of alex's deleted family entry -> %d %s, want 200", code, invPrivTrunc(body))
	}
	statusOnly("admin", body)
	if code, _ := e.raw("GET", "/entries/"+af, e.bob, nil); code != 200 {
		t.Errorf("[R2-B13] after the admin restored it, the family cannot read alex's family entry (%d)", code)
	}
	// alex restores his own private entry.
	// (Skipped when the admin's refused restore above already un-deleted it: that is [R4-P6].)
	if apDel != nil {
		if code, body := e.raw("POST", "/entries/"+ap+"/restore", e.alex, nil); code != 200 {
			t.Errorf("[R2-B13] owner restore of own deleted private entry -> %d %s, want 200", code, invPrivTrunc(body))
		}
	}
	if code, _ := e.raw("GET", "/entries/"+ap, e.sam, nil); code != 404 {
		t.Errorf("[R2-B13] after alex restored it, the admin can read alex's private entry (%d)", code)
	}
	// Non-admin owner restores his own.
	ap2 := e.mustEntry(e.alex, map[string]any{"visibility": "after_death", "title": "ALEX LEGACY"})
	e.mustOK(204, "DELETE", "/entries/"+ap2, e.alex, nil)
	code, body = e.raw("POST", "/entries/"+ap2+"/restore", e.alex, nil)
	if code != 200 {
		t.Errorf("[R2-B13] owner restore of own deleted entry -> %d %s, want 200", code, invPrivTrunc(body))
	}
	statusOnly("owner", body)
	// Owner may hard-delete their own soft-deleted entry.
	ap3 := e.mustEntry(e.alex, map[string]any{"visibility": "private", "title": "x"})
	e.mustOK(204, "DELETE", "/entries/"+ap3, e.alex, nil)
	if code, body := e.raw("DELETE", "/entries/"+ap3+"?hard=true", e.alex, nil); code != 204 {
		t.Errorf("[R3-Lower] owner hard-delete of own soft-deleted entry -> %d %s, want 204", code, invPrivTrunc(body))
	}

	// R3-N9: a restore that fails (409) must leave the entry deleted on disk too.
	a1 := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "REGRETTED", "external_id": "imp:9"})
	e.mustOK(204, "DELETE", "/entries/"+a1, e.alex, nil)
	e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "replacement", "external_id": "imp:9"})
	code, body = e.raw("POST", "/entries/"+a1+"/restore", e.alex, nil)
	if code != 409 || !invPrivExactError(body, invPrivConflictError) {
		t.Errorf("[R3-N9] restore that collides on external_id -> %d %s, want exactly 409 {\"error\":\"conflict\"} (SCHEMA §8, Security mechanisms, 4)", code, invPrivTrunc(body))
	}
	var del *string
	_ = e.db.QueryRow(`SELECT deleted_utc FROM entries WHERE id = ?`, a1).Scan(&del)
	if del == nil {
		t.Errorf("[R3-N9] failed restore cleared deleted_utc in the database")
	}
	var st map[string]any
	_ = json.Unmarshal([]byte(e.readFile(filepath.Join(e.entryDir(a1), "entry.state.json"))), &st)
	if v, _ := st["deleted_utc"].(string); v == "" {
		t.Errorf("[R3-N9] failed restore (409) left entry.state.json un-deleted; the next reindex brings the regretted entry back to the family")
	}
}
