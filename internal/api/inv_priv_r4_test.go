package api

// Round-4 privacy findings (PHASE1_ROUND4_REVIEW.md P1-P8, S4, S5, S6a, S6b)
// encoded against the written specification: INVARIANTS.md rules 8-11, 21 and
// 22, SCHEMA §2 "Who can edit", §6 "Reading files the server doesn't fully
// understand" and §8 "Security mechanisms", 4.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// sameAsMissing compares a request on id with the same request on a
// never-created ID (pathFmt holds one %s for the ID).
func (e *invPrivEnv) sameAsMissing(slug, method, pathFmt, tok, id, fake string, body any) (bool, string) {
	e.t.Helper()
	c1, b1 := e.rawIn(slug, method, strings.Replace(pathFmt, "%s", id, 1), tok, body)
	c2, b2 := e.rawIn(slug, method, strings.Replace(pathFmt, "%s", fake, 1), tok, body)
	n1, n2 := invPrivNormalize(b1, id), invPrivNormalize(b2, fake)
	if c1 == c2 && n1 == n2 {
		return true, ""
	}
	return false, invPrivTrunc(n1) + " (" + invPrivItoa(c1) + ") vs missing " + invPrivTrunc(n2) + " (" + invPrivItoa(c2) + ")"
}

func invPrivItoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (e *invPrivEnv) liveExtCount(owner, ext string) int {
	var n int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM entries e JOIN users u ON u.id = e.owner_user_id WHERE u.username = ? AND e.external_id = ? AND e.deleted_utc IS NULL`, owner, ext).Scan(&n)
	return n
}

func (e *invPrivEnv) doneDraft(tok string, draft map[string]any) (int, string) {
	e.t.Helper()
	code, body := e.raw("POST", "/drafts", tok, draft)
	if code != 201 {
		return code, body
	}
	var d map[string]any
	_ = json.Unmarshal([]byte(body), &d)
	return e.raw("POST", "/drafts/"+d["id"].(string)+"/done", tok, nil)
}

// [R4-P1] Narrowing (PATCH, draft Done, after_death -> private) never collides
// on import IDs: the key is (archive, owner, external_id) whatever the
// visibility, so a second import of the same ID returns the existing entry and
// the narrowing completes, hides the entry, and survives a restart.
func TestInvPrivR4NarrowingNeverCollidesOnImportIDs(t *testing.T) {
	e := invPrivSetup(t)
	for _, c := range []struct{ name, from, to, via, ext string }{
		{"PATCH family->private", "family", "private", "PATCH", "imp:p1-patch"},
		{"PATCH family->after_death", "family", "after_death", "PATCH", "imp:p1-legacy"},
		{"PATCH after_death->private", "after_death", "private", "PATCH", "imp:p1-ad"},
		{"Done family->private", "family", "private", "Done", "imp:p1-done"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			se := *e
			se.t = t
			marker := "R4P1SECRET-" + c.ext
			first := se.mustEntry(e.sam, map[string]any{"visibility": c.from, "title": marker, "external_id": c.ext})
			// A second import of the same ID at the narrower visibility never makes a twin.
			code, b := se.raw("POST", "/entries", e.sam, map[string]any{"visibility": c.to, "title": "twin", "external_id": c.ext, "times": invPrivTimes()})
			var res map[string]any
			_ = json.Unmarshal([]byte(b), &res)
			if code != 200 || res["id"] != first {
				t.Errorf("[R4-P1] importing %s again as %s -> %d id=%v ; want 200 with the existing entry %s (import IDs are unique per owner whatever the visibility)", c.ext, c.to, code, res["id"], first)
			}
			// Narrow.
			if c.via == "PATCH" {
				code, b = se.raw("PATCH", "/entries/"+first, e.sam, map[string]any{"expected_revision": se.currentRev(first), "visibility": c.to})
			} else {
				code, b = se.doneDraft(e.sam, map[string]any{"record_type": "entry", "target_id": first, "content": map[string]any{"visibility": c.to}})
			}
			if code != 200 {
				t.Errorf("[R4-P1] %s of an entry whose import ID the owner reused -> %d %s, want 200", c.name, code, invPrivTrunc(b))
			}
			check := func(when string) {
				var vis string
				_ = e.db.QueryRow(`SELECT visibility FROM entries WHERE id = ?`, first).Scan(&vis)
				if vis != c.to {
					t.Errorf("[R4-P1] %s: database visibility %q, want %q", when, vis, c.to)
				}
				bucket := map[string]string{"private": "/private/sam/", "after_death": "/legacy/sam/"}[c.to]
				if dir := filepath.ToSlash(se.entryDir(first)); !strings.Contains(dir, bucket) {
					t.Errorf("[R4-P1] %s: entry folder %s is not under %s", when, dir, bucket)
				}
				if code, b := se.raw("GET", "/entries/"+first, e.sam, nil); code != 200 {
					t.Errorf("[R4-P1] %s: the owner GET -> %d %s, want 200", when, code, invPrivTrunc(b))
				}
				if ok, diff := se.sameAsMissing("", "GET", "/entries/%s", e.alex, first, invPrivFakeEntryID, nil); !ok {
					t.Errorf("[R4-P1] %s: alex GET of the narrowed entry differs from a missing one: %s", when, diff)
				}
				for _, p := range []string{"/entries", "/entries?q=" + strings.ReplaceAll(marker, ":", " "), "/timeline/dial?year=2001"} {
					if _, body := se.raw("GET", p, e.alex, nil); strings.Contains(body, marker) || strings.Contains(body, first) {
						t.Errorf("[R4-P1] %s: alex GET %s still shows the narrowed entry", when, p)
					}
				}
				if n := se.liveExtCount("sam", c.ext); n != 1 {
					t.Errorf("[R4-P1] %s: sam has %d live entries with import ID %s, want 1", when, n, c.ext)
				}
			}
			check("after narrowing")
			if w := se.restart(); len(w) > 0 {
				for _, s := range w {
					if strings.Contains(s, first) {
						t.Errorf("[R4-P1] restart after narrowing warns about the entry: %s", s)
					}
				}
			}
			check("after restart")
		})
	}
}

// [R4-S6a] An importer retrying after the owner narrowed an entry never
// republishes it: the owner's session gets the existing entry back, the
// owner's family-only importer token a content-free 409, and no second entry
// ever appears.
func TestInvPrivR4ImporterRetryAfterNarrowing(t *testing.T) {
	e := invPrivSetup(t)
	famTok := e.samFamilyToken()
	const ext = "dayone:42"
	id := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "R4S6ASECRET diary", "external_id": ext})
	if code, _ := e.raw("GET", "/entries/"+id, e.alex, nil); code != 200 {
		t.Fatalf("setup: alex cannot read the family entry before narrowing (%d)", code)
	}
	e.mustOK(200, "PATCH", "/entries/"+id, e.sam, map[string]any{"expected_revision": 1, "visibility": "private"})

	retry := map[string]any{"visibility": "family", "title": "R4S6ASECRET diary", "external_id": ext, "times": invPrivTimes()}
	code, b := e.raw("POST", "/entries", e.sam, retry)
	var res map[string]any
	_ = json.Unmarshal([]byte(b), &res)
	if code != 200 || res["id"] != id || res["visibility"] != "private" {
		t.Errorf("[R4-S6a] owner session retrying the import after narrowing -> %d id=%v visibility=%v ; want 200 with the existing private entry %s", code, res["id"], res["visibility"], id)
	}
	for _, via := range []string{"POST", "Done"} {
		if via == "POST" {
			code, b = e.raw("POST", "/entries", famTok, retry)
		} else {
			code, b = e.doneDraft(famTok, map[string]any{"record_type": "entry", "content": retry})
		}
		if code != 409 || !invPrivExactError(b, invPrivConflictError) {
			t.Errorf("[R4-S6a] family-only importer token retrying via %s after narrowing -> %d %s ; want exactly 409 {\"error\":\"conflict\"}", via, code, invPrivTrunc(b))
		}
	}
	if n := e.liveExtCount("sam", ext); n != 1 {
		t.Errorf("[R4-S6a] after importer retries sam has %d live entries with import ID %s, want 1", n, ext)
	}
	for _, p := range []string{"/entries", "/entries?q=R4S6ASECRET", "/timeline/dial?year=2001", "/timeline/wall?year=2001"} {
		if _, body := e.raw("GET", p, e.alex, nil); strings.Contains(body, "R4S6ASECRET") || strings.Contains(body, id) {
			t.Errorf("[R4-S6a] after importer retries alex GET %s shows the narrowed diary entry", p)
		}
	}
	var fam int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM entries WHERE external_id = ? AND visibility IN ('family','public') AND deleted_utc IS NULL`, ext).Scan(&fam)
	if fam != 0 {
		t.Errorf("[R4-S6a] importer retries re-published the narrowed entry: %d family entries carry %s", fam, ext)
	}
}

func invPrivSetDate(m map[string]any, date string) {
	times, _ := m["times"].(map[string]any)
	if times == nil {
		times = map[string]any{}
		m["times"] = times
	}
	da, _ := times["date_about"].(map[string]any)
	if da == nil {
		da = map[string]any{}
		times["date_about"] = da
	}
	da["date_sort"], da["date_start"], da["date_end"] = date, date, date
}

// [R4-S4] [R4-S5] [RULE-21] Fail closed on access: an entry whose unlock,
// visibility, encryption or schema_version the server can't understand is
// owner-only in GET, lists, search, wall, dial, world days and exports, both
// when the file was already indexed with a wider row and when it first
// appears on disk; after a restart and after a full reindex.
func TestInvPrivR4FailClosedOnDiskFields(t *testing.T) {
	e := invPrivSetup(t)
	e.newArchive(invPrivOtherSlug)
	carol := e.inviteTo(invPrivOtherSlug, "carol", "contributor")
	type odd struct {
		name, id, date, marker, finding string
		known                           bool // visibility still understood (owner can be shown it)
	}
	var odds []odd
	visibleBefore := map[string]bool{}
	for i, dc := range invPrivDiskOddCases() {
		f := map[string]string{"unlock": "R4-S4", "visibility": "R4-S5"}[dc.field]
		if f == "" {
			f = "RULE-21"
		}
		dE := "1990-01-1" + string(rune('0'+i))
		dF := "1990-02-1" + string(rune('0'+i))
		e.world("invpriv-wi-"+dE, dE, "Headline "+dE)
		e.world("invpriv-wi-"+dF, dF, "Headline "+dF)
		mE := "R4FC-edited-" + dc.name
		id := e.mustEntry(e.alex, dc.body(mE+" wombat", "", dE))
		if !dc.keepsUnlock {
			_, body := e.raw("GET", "/entries", e.bob, nil)
			visibleBefore[id] = strings.Contains(body, id)
		}
		e.editManifest(id, dc.edit)
		mF := "R4FC-fresh-" + dc.name
		fresh := e.cloneOnDisk(id, func(m map[string]any) {
			m["title"] = mF + " wombat"
			invPrivSetDate(m, dF)
			dc.edit(m)
		})
		odds = append(odds,
			odd{name: "edited/" + dc.name, id: id, date: dE, marker: mE, finding: f, known: dc.field != "visibility"},
			odd{name: "fresh/" + dc.name, id: fresh, date: dF, marker: mF, finding: f, known: dc.field != "visibility"})
	}
	var s5 string
	for _, o := range odds {
		if o.name == "edited/visibility_unknown" {
			s5 = o.id
		}
	}
	if !visibleBefore[s5] {
		t.Fatalf("setup: the visibility_unknown entry was not visible to the family before its disk edit; the S5 case needs an already-indexed wider row")
	}
	famTok := e.samFamilyToken()
	callers := []struct{ name, slug, tok string }{
		{"bob-contributor", "", e.bob}, {"rita-reader", "", e.rita}, {"sam-admin-session", "", e.sam},
		{"sam-family-token", "", famTok}, {"carol-other-archive", invPrivOtherSlug, carol},
	}
	check := func(t *testing.T, phase string) {
		se := *e
		se.t = t
		cells := 0
		for _, c := range callers {
			for _, o := range odds {
				if ok, diff := se.sameAsMissing(c.slug, "GET", "/entries/%s", c.tok, o.id, invPrivFakeEntryID, nil); !ok {
					t.Errorf("[%s] %s: %s GET of %s differs from a missing entry: %s", o.finding, phase, c.name, o.name, diff)
				}
				cells++
			}
			for _, p := range []string{"/entries", "/entries?scope=family", "/entries?q=wombat", "/entries?from=1990-01-01&to=1990-12-31", "/timeline/wall?year=1990", "/timeline/dial?year=1990", "/timeline/dial"} {
				code, body := se.rawIn(c.slug, "GET", p, c.tok, nil)
				if code != 200 && c.slug == "" {
					t.Errorf("[RULE-21] %s: %s GET %s -> %d", phase, c.name, p, code)
				}
				for _, o := range odds {
					if strings.Contains(body, o.id) || strings.Contains(body, o.marker) {
						t.Errorf("[%s] %s: %s GET %s shows %s", o.finding, phase, c.name, p, o.name)
					}
					if strings.Contains(p, "timeline") && strings.Contains(body, `"`+o.date+`"`) {
						t.Errorf("[%s] %s: %s GET %s has a cell on %s, which only %s occupies", o.finding, phase, c.name, p, o.date, o.name)
					}
				}
				cells++
			}
			for _, o := range odds {
				code, w := se.jsIn(c.slug, "GET", "/world/"+o.date, c.tok, nil)
				if c.slug == "" && (code != 200 || len(invPrivList(w, "items")) != 0) {
					t.Errorf("[%s] %s: %s GET /world/%s -> %d with %d items; only %s is on that day", o.finding, phase, c.name, o.date, code, len(invPrivList(w, "items")), o.name)
				}
				cells++
			}
		}
		// The archive owner's family export never carries another member's owner-only entries.
		for _, body := range []map[string]any{{}, {"include_own_private": true}} {
			code, res := se.js("POST", "/export/folder", e.sam, body)
			if code != 200 {
				t.Errorf("[RULE-21] %s: archive owner export %v -> %d %v", phase, body, code, res)
				continue
			}
			root := filepath.Join(e.dataDir, filepath.FromSlash(res["export_dir"].(string)))
			for _, o := range odds {
				if hits := invPrivScanDir(root, []string{o.marker}); len(hits) > 0 {
					t.Errorf("[%s] %s: archive owner export %v contains alex's owner-only %s: %v", o.finding, phase, body, o.name, hits)
				}
			}
			cells++
		}
		// Owner-only still means the owner: alex is shown his own entries whose visibility is understood.
		for _, o := range odds {
			if !o.known {
				continue
			}
			if code, b := se.raw("GET", "/entries/"+o.id, e.alex, nil); code != 200 {
				t.Errorf("[RULE-21] %s: owner alex GET of his own %s -> %d %s, want 200 (owner-only, not gone)", phase, o.name, code, invPrivTrunc(b))
			}
		}
		if want := len(callers)*(len(odds)*2+7) + 2; cells < want && !invPrivSubtestFiltered() {
			t.Errorf("[RULE-23] fail-closed sweep ran %d cells, its tables list %d", cells, want)
		}
	}
	e.restart()
	t.Run("after-restart", func(t *testing.T) { check(t, "after restart") })
	e.reindex()
	t.Run("after-reindex", func(t *testing.T) { check(t, "after reindex") })
}

// [R4-P3] Promotion moves only the record promoted: links created while an
// entity was private stay owner-only (on disk too) until the owner promotes
// each one, across restarts and reindex.
func TestInvPrivR4PromotionKeepsPrivateLinksPrivate(t *testing.T) {
	e := invPrivSetup(t)
	joe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Uncle Joe", "visibility": "archive"})
	jane := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Jane", "visibility": "private"})
	other := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Secret Friend", "visibility": "private"})
	l1 := e.mustOK(201, "POST", "/entity-links", e.sam, map[string]any{"from_entity_id": jane["id"], "to_entity_id": joe["id"], "relation": "R4P3SECRET-affair_with", "notes": "R4P3NOTE-1"})
	l2 := e.mustOK(201, "POST", "/entity-links", e.sam, map[string]any{"from_entity_id": jane["id"], "to_entity_id": other["id"], "relation": "R4P3SECRET-confides_in", "notes": "R4P3NOTE-2"})
	link1, link2 := l1["id"].(string), l2["id"].(string)
	e.mustOK(200, "POST", "/entities/"+jane["id"].(string)+"/make-archive-wide", e.sam, nil)
	famTok := e.samFamilyToken()
	archFile := filepath.Join(e.dataDir, "archives", "family", "entities.json")
	privFile := filepath.Join(e.dataDir, "archives", "family", "private", "sam", "entities.json")

	check := func(when string) {
		if _, b := e.raw("GET", "/entities", e.alex, nil); !strings.Contains(b, jane["id"].(string)) {
			t.Errorf("[R4-P3] %s: the promoted entity itself is not archive-wide for alex", when)
		}
		for _, c := range []struct{ name, tok string }{{"alex", e.alex}, {"bob", e.bob}, {"rita", e.rita}, {"sam-family-token", famTok}} {
			_, b := e.raw("GET", "/entity-links", c.tok, nil)
			for _, s := range []string{link1, link2, "R4P3SECRET", "R4P3NOTE"} {
				if strings.Contains(b, s) {
					t.Errorf("[R4-P3] %s: %s GET /entity-links shows %q from a link created while Jane was private", when, c.name, s)
				}
			}
		}
		if _, b := e.raw("GET", "/entity-links", e.sam, nil); !strings.Contains(b, link1) || !strings.Contains(b, link2) {
			t.Errorf("[R4-P3] %s: owner sam no longer sees his private links", when)
		}
		if s := e.readFile(archFile); strings.Contains(s, "R4P3SECRET") || strings.Contains(s, "R4P3NOTE") {
			t.Errorf("[R4-P3] %s: archive-wide entities.json carries the private links", when)
		}
		if s := e.readFile(privFile); !strings.Contains(s, link1) {
			t.Errorf("[R4-P3] %s: sam's private entities.json lost the link created while Jane was private", when)
		}
	}
	check("after promotion")
	e.restart()
	check("after restart")
	e.reindex()
	check("after reindex")

	// The owner opts one link in explicitly.
	code, b := e.raw("POST", "/entity-links/"+link1+"/make-archive-wide", e.sam, nil)
	if code != 200 {
		t.Errorf("[R4-P3] owner promoting his link (POST entity-links/{id}/make-archive-wide) -> %d %s, want 200", code, invPrivTrunc(b))
	}
	_, ab := e.raw("GET", "/entity-links", e.alex, nil)
	if code == 200 && !strings.Contains(ab, link1) {
		t.Errorf("[R4-P3] after the owner promoted it, alex cannot see the link")
	}
	if strings.Contains(ab, link2) || strings.Contains(ab, "R4P3NOTE-2") {
		t.Errorf("[R4-P3] promoting one link published another (to a still-private entity)")
	}
	// Only the owner promotes a link.
	if ok, diff := e.sameAsMissing("", "POST", "/entity-links/%s/make-archive-wide", e.alex, link2, invPrivFakeLinkID, nil); !ok {
		t.Errorf("[R4-P3] alex promoting sam's private link differs from a missing link: %s", diff)
	}
}

// [R4-P4] Media IDs are assigned by the server: a client-sent media id is
// ignored, so reusing one is never a 409 and no answer tells a hidden media ID
// from a deleted or never-used one, in this archive or another.
func TestInvPrivR4MediaIDsServerAssigned(t *testing.T) {
	e := invPrivSetup(t)
	e.newArchive(invPrivOtherSlug)
	carol := e.inviteTo(invPrivOtherSlug, "carol", "contributor")
	sha := strings.Repeat("e", 64)
	client := invPrivNewUUID()
	a := e.mustEntry(e.sam, map[string]any{"visibility": "family", "type": "photo", "title": "photo A", "media": []any{invPrivPhotoMedia(client, sha)}})
	got := e.mediaIDs(a)
	if len(got) != 1 || got[0] == client || invPrivUUIDRe.FindString(got[0]) != got[0] {
		t.Errorf("[R4-P4] media IDs on disk %v ; want one server-assigned UUID, not the client's %s", got, client)
	}
	// The same client value again is just another suggestion, never a conflict.
	code, b := e.raw("POST", "/entries", e.alex, map[string]any{"visibility": "family", "type": "photo", "title": "photo A2", "times": invPrivTimes(), "media": []any{invPrivPhotoMedia(client, sha)}})
	if code != 201 {
		t.Errorf("[R4-P4] a second entry sending the same client media id -> %d %s, want 201", code, invPrivTrunc(b))
	}

	// Oracle: alex saw the media IDs of two family entries; sam narrows one and hard-deletes the other.
	mA := e.mustEntry(e.sam, map[string]any{"visibility": "family", "type": "photo", "title": "R4P4 narrowed", "media": []any{invPrivPhotoMedia(invPrivNewUUID(), sha)}})
	mB := e.mustEntry(e.sam, map[string]any{"visibility": "family", "type": "photo", "title": "R4P4 deleted", "media": []any{invPrivPhotoMedia(invPrivNewUUID(), sha)}})
	seen := map[string]string{}
	for name, id := range map[string]string{"narrowed": mA, "hard_deleted": mB} {
		_, g := e.js("GET", "/entries/"+id, e.alex, nil)
		media := invPrivList(g["entry"].(map[string]any), "media")
		if len(media) != 1 {
			t.Fatalf("setup: alex sees %d media on %s", len(media), name)
		}
		seen[name] = media[0].(map[string]any)["id"].(string)
	}
	e.mustOK(200, "PATCH", "/entries/"+mA, e.sam, map[string]any{"expected_revision": 1, "visibility": "private"})
	e.mustOK(204, "DELETE", "/entries/"+mB+"?hard=true", e.sam, nil)
	probe := func(slug, tok, mid string) (int, string) {
		code, b := e.rawIn(slug, "POST", "/entries", tok, map[string]any{"visibility": "private", "type": "photo", "title": "probe", "times": invPrivTimes(), "media": []any{invPrivPhotoMedia(mid, sha)}})
		return code, invPrivNormalize(b, mid)
	}
	for _, c := range []struct{ name, slug, tok string }{{"alex", "", e.alex}, {"bob", "", e.bob}, {"carol-other-archive", invPrivOtherSlug, carol}} {
		cN, bN := probe(c.slug, c.tok, seen["narrowed"])
		cD, bD := probe(c.slug, c.tok, seen["hard_deleted"])
		cF, bF := probe(c.slug, c.tok, invPrivNewUUID())
		if cN != cF || bN != bF || cD != cF || bD != bF {
			t.Errorf("[R4-P4] %s reusing media IDs: narrowed (hidden) -> %d %s ; hard-deleted -> %d %s ; never used -> %d %s ; all three must be identical",
				c.name, cN, invPrivTrunc(bN), cD, invPrivTrunc(bD), cF, invPrivTrunc(bF))
		}
	}
	if got := e.mediaIDs(mA); len(got) != 1 || got[0] != seen["narrowed"] {
		t.Errorf("[R4-P4] the narrowed entry's media changed: %v", got)
	}
}

// [R4-P5] A hard delete of someone else's soft-deleted family entry answers
// exactly like a missing ID, and deletes nothing.
func TestInvPrivR4HardDeleteOfOthersSoftDeletedIsMissing(t *testing.T) {
	e := invPrivSetup(t)
	e.newArchive(invPrivOtherSlug)
	carol := e.inviteTo(invPrivOtherSlug, "carol", "contributor")
	samFam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "R4P5 sam regret"})
	e.mustOK(204, "DELETE", "/entries/"+samFam, e.sam, nil)
	alexFam := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "R4P5 alex regret"})
	e.mustOK(204, "DELETE", "/entries/"+alexFam, e.alex, nil)
	for _, c := range []struct{ name, slug, tok, target string }{
		{"alex on sam's", "", e.alex, samFam}, {"bob on sam's", "", e.bob, samFam}, {"rita on sam's", "", e.rita, samFam},
		{"carol (other archive) on sam's", invPrivOtherSlug, carol, samFam}, {"sam (admin) on alex's", "", e.sam, alexFam},
	} {
		for _, q := range []string{"?hard=true", ""} {
			if ok, diff := e.sameAsMissing(c.slug, "DELETE", "/entries/%s"+q, c.tok, c.target, invPrivFakeEntryID, nil); !ok {
				t.Errorf("[R4-P5] %s: DELETE%s of someone else's soft-deleted family entry differs from a missing one: %s", c.name, q, diff)
			}
		}
	}
	for _, id := range []string{samFam, alexFam} {
		var del *string
		if err := e.db.QueryRow(`SELECT deleted_utc FROM entries WHERE id = ?`, id).Scan(&del); err != nil || del == nil {
			t.Errorf("[R4-P5] entry %s was hard-deleted or restored by a non-owner (err=%v)", id, err)
		}
	}
	// The owner still may.
	if code, b := e.raw("DELETE", "/entries/"+alexFam+"?hard=true", e.alex, nil); code != 204 {
		t.Errorf("[R4-P5] owner hard delete of his own soft-deleted family entry -> %d %s, want 204", code, invPrivTrunc(b))
	}
}

// [R4-P6] Admin restore is limited to family and public entries; anything
// narrower (private, after_death, time-locked) is hidden from the admin like a
// missing ID; a conflict is content-free and never echoes the import ID.
func TestInvPrivR4AdminRestoreFamilyPublicOnly(t *testing.T) {
	e := invPrivSetup(t)
	softDel := func(body map[string]any) string {
		id := e.mustEntry(e.alex, body)
		e.mustOK(204, "DELETE", "/entries/"+id, e.alex, nil)
		return id
	}
	priv := softDel(map[string]any{"visibility": "private", "title": "alex diary", "external_id": "alex:therapy-notes-2024"})
	e.mustEntry(e.alex, map[string]any{"visibility": "private", "title": "alex diary v2", "external_id": "alex:therapy-notes-2024"})
	ad := softDel(map[string]any{"visibility": "after_death", "title": "alex legacy"})
	capsule := softDel(map[string]any{"visibility": "family", "title": "alex capsule", "unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}})
	for name, id := range map[string]string{"private (import ID now taken)": priv, "after_death": ad, "time-locked family": capsule} {
		c1, b1 := e.raw("POST", "/entries/"+id+"/restore", e.sam, nil)
		c2, b2 := e.raw("POST", "/entries/"+invPrivFakeEntryID+"/restore", e.sam, nil)
		if c1 != c2 || invPrivNormalize(b1, id) != invPrivNormalize(b2, invPrivFakeEntryID) {
			t.Errorf("[R4-P6] admin restore of alex's soft-deleted %s entry answered %d %s ; a missing ID %d %s", name, c1, invPrivTrunc(b1), c2, invPrivTrunc(b2))
		}
		if strings.Contains(b1, "alex:") {
			t.Errorf("[R4-P6] admin restore error echoes alex's import ID: %s", invPrivTrunc(b1))
		}
		var del *string
		_ = e.db.QueryRow(`SELECT deleted_utc FROM entries WHERE id = ?`, id).Scan(&del)
		if del == nil {
			t.Errorf("[R4-P6] the admin un-deleted alex's %s entry", name)
		}
	}
	// Family and public: allowed, status only.
	for _, vis := range []string{"family", "public"} {
		id := softDel(map[string]any{"visibility": vis, "title": "alex " + vis + " SECRETTITLE"})
		code, b := e.raw("POST", "/entries/"+id+"/restore", e.sam, nil)
		if code != 200 || strings.Contains(b, "SECRETTITLE") {
			t.Errorf("[R4-P6] admin restore of alex's soft-deleted %s entry -> %d %s, want 200 with a status only", vis, code, invPrivTrunc(b))
		}
	}
	// A family entry whose import ID is now taken: a content-free conflict, disk untouched.
	fam := softDel(map[string]any{"visibility": "family", "title": "alex family import", "external_id": "alex:fam-import-7"})
	e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "replacement", "external_id": "alex:fam-import-7"})
	stateBefore := e.readFile(filepath.Join(e.entryDir(fam), "entry.state.json"))
	code, b := e.raw("POST", "/entries/"+fam+"/restore", e.sam, nil)
	if code != 409 || !invPrivExactError(b, invPrivConflictError) {
		t.Errorf("[R4-P6] admin restore colliding on alex's import ID -> %d %s ; want exactly 409 {\"error\":\"conflict\"}", code, invPrivTrunc(b))
	}
	if got := e.readFile(filepath.Join(e.entryDir(fam), "entry.state.json")); got != stateBefore {
		t.Errorf("[R4-P6] a refused restore changed entry.state.json")
	}
}

// [R4-P7] Re-sharing never erases what another member added to the copy, even
// when the owner's source has its own correction for the same media.
func TestInvPrivR4ReshareKeepsMemberCorrectionOverSourceCorrection(t *testing.T) {
	e := invPrivSetup(t)
	src := e.mustEntry(e.sam, map[string]any{"visibility": "private", "type": "audio", "title": "voice memo",
		"media": []any{invPrivAudioMedia(invPrivNewUUID(), strings.Repeat("a", 64))}})
	sm := e.mediaIDs(src)[0]
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{sm: "sam text v1"}})
	sh := e.mustOK(201, "POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 2})
	cp := sh["id"].(string)
	cm := e.mediaIDs(cp)[0]
	e.mustOK(200, "PATCH", "/entries/"+cp, e.alex, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{cm: "ALEX FIXED TEXT"}})
	corr := func() string {
		_, g := e.js("GET", "/entries/"+cp, e.bob, nil)
		v, _ := invPrivMapGet(g, "entry", "transcript_corrections", cm).(string)
		return v
	}
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 2, "body": "added a line"})
	if code, res := e.js("POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 3}); code != 200 {
		t.Errorf("[R4-P7] re-share -> %d %v", code, res["error"])
	}
	if got := corr(); got != "ALEX FIXED TEXT" {
		t.Errorf("[R4-P7] re-share replaced alex's correction on the family copy with %q (the source has its own correction for that media)", got)
	}
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 3, "transcript_corrections": map[string]any{sm: "sam text v2"}})
	if code, res := e.js("POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 4}); code != 200 {
		t.Errorf("[R4-P7] second re-share -> %d %v", code, res["error"])
	}
	if got := corr(); got != "ALEX FIXED TEXT" {
		t.Errorf("[R4-P7] re-share after the owner changed his own correction replaced alex's with %q", got)
	}
}

// [R4-P8] [RULE-22] A non-owner may remove only the pins they added; the
// entry's owner may remove any. Being admin changes nothing.
func TestInvPrivR4PinsRemovedOnlyByAdderOrOwner(t *testing.T) {
	e := invPrivSetup(t)
	for _, w := range []string{"w1", "w2", "w3", "w4"} {
		e.world("invpriv-pin-"+w, "2001-02-03", "Headline "+w)
	}
	samFam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "sam fam"})
	alexFam := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "alex fam"})
	pin := func(entry, tok, w string) {
		e.mustOK(201, "POST", "/entries/"+entry+"/pins", tok, map[string]any{"world_item_id": "invpriv-pin-" + w})
	}
	pinned := func(entry, w string) bool {
		var n int
		_ = e.db.QueryRow(`SELECT COUNT(*) FROM entry_world_pins WHERE entry_id = ? AND world_item_id = ?`, entry, "invpriv-pin-"+w).Scan(&n)
		onDisk := strings.Contains(e.readFile(filepath.Join(e.entryDir(entry), "entry.state.json")), "invpriv-pin-"+w)
		if (n == 1) != onDisk {
			e.t.Errorf("[R4-P8] pin %s on %s: database says %v, entry.state.json says %v", w, entry, n == 1, onDisk)
		}
		return n == 1
	}
	pin(samFam, e.sam, "w1")
	pin(samFam, e.alex, "w2")
	pin(samFam, e.bob, "w3")
	pin(alexFam, e.bob, "w4")
	for _, c := range []struct {
		who, tok, entry, w, owner string
	}{
		{"alex (contributor)", e.alex, samFam, "w1", "sam (the entry's owner)"},
		{"bob (contributor)", e.bob, samFam, "w2", "alex"},
		{"sam (admin, not the entry's owner)", e.sam, alexFam, "w4", "bob"},
	} {
		code, b := e.raw("DELETE", "/entries/"+c.entry+"/pins/invpriv-pin-"+c.w, c.tok, nil)
		if code < 400 || code >= 500 {
			t.Errorf("[R4-P8] %s removing a pin %s added -> %d %s ; want a 4xx refusal (403)", c.who, c.owner, code, invPrivTrunc(b))
		}
		if !pinned(c.entry, c.w) {
			t.Errorf("[R4-P8] %s removed a pin %s added", c.who, c.owner)
		}
	}
	if code, b := e.raw("DELETE", "/entries/"+samFam+"/pins/invpriv-pin-w2", e.alex, nil); code != 204 || pinned(samFam, "w2") {
		t.Errorf("[RULE-22] alex removing his own pin on sam's family entry -> %d %s, want 204 and gone", code, invPrivTrunc(b))
	}
	if code, b := e.raw("DELETE", "/entries/"+samFam+"/pins/invpriv-pin-w3", e.sam, nil); code != 204 || pinned(samFam, "w3") {
		t.Errorf("[RULE-22] sam (entry owner) removing bob's pin -> %d %s, want 204 and gone", code, invPrivTrunc(b))
	}
	if code, b := e.raw("DELETE", "/entries/"+alexFam+"/pins/invpriv-pin-w4", e.alex, nil); code != 204 || pinned(alexFam, "w4") {
		t.Errorf("[RULE-22] alex (entry owner) removing bob's pin -> %d %s, want 204 and gone", code, invPrivTrunc(b))
	}
	if !pinned(samFam, "w1") {
		t.Errorf("[R4-P8] sam's own pin disappeared")
	}
}

// [RULE-21] Read-only entries (parse, but don't fully validate) refuse every
// API write with 409 read-only and leave disk untouched; only the owner's
// soft and hard delete work.
func TestInvPrivR4ReadOnlyEntriesRefuseWrites(t *testing.T) {
	e := invPrivSetup(t)
	e.world("invpriv-ro-w1", "2001-02-03", "RO one")
	e.world("invpriv-ro-w2", "2001-02-03", "RO two")
	fam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "type": "audio", "title": "ro family", "media": []any{invPrivAudioMedia(invPrivNewUUID(), strings.Repeat("a", 64))}})
	mid := e.mediaIDs(fam)[0]
	e.mustOK(201, "POST", "/entries/"+fam+"/pins", e.alex, map[string]any{"world_item_id": "invpriv-ro-w1"})
	roSrc := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "ro private source"})
	src := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "source of a read-only copy"})
	cp := e.mustOK(201, "POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 1})["id"].(string)
	softRO := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "ro to delete"})
	draft := e.mustOK(201, "POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "target_id": fam, "content": map[string]any{"title": "from draft"}})
	hologram := func(m map[string]any) { m["type"] = "hologram" } // an entry type from a newer writer
	for _, id := range []string{fam, roSrc, cp, softRO} {
		e.editManifest(id, hologram)
	}
	e.restart()
	if code, _ := e.raw("GET", "/entries/"+fam, e.bob, nil); code != 200 {
		t.Fatalf("[RULE-21] a read-only family entry (unknown type, visibility understood) is not readable by the family: %d", code)
	}
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 1, "title": "source v2"})
	before := e.treeHash()
	rev := func(id string) int { return e.currentRev(id) }
	cases := []struct {
		name, method, path, tok string
		body                    any
	}{
		{"owner PATCH content", "PATCH", "/entries/" + fam, e.sam, map[string]any{"expected_revision": rev(fam), "title": "x"}},
		{"owner PATCH narrowing", "PATCH", "/entries/" + fam, e.sam, map[string]any{"expected_revision": rev(fam), "visibility": "private"}},
		{"owner transcript correction", "PATCH", "/entries/" + fam, e.sam, map[string]any{"expected_revision": rev(fam), "transcript_corrections": map[string]any{mid: "x"}}},
		{"contributor transcript correction", "PATCH", "/entries/" + fam, e.alex, map[string]any{"expected_revision": rev(fam), "transcript_corrections": map[string]any{mid: "y"}}},
		{"owner pin", "POST", "/entries/" + fam + "/pins", e.sam, map[string]any{"world_item_id": "invpriv-ro-w2"}},
		{"contributor pin", "POST", "/entries/" + fam + "/pins", e.alex, map[string]any{"world_item_id": "invpriv-ro-w2"}},
		{"contributor unpin own pin", "DELETE", "/entries/" + fam + "/pins/invpriv-ro-w1", e.alex, nil},
		{"owner unpin", "DELETE", "/entries/" + fam + "/pins/invpriv-ro-w1", e.sam, nil},
		{"owner draft Done", "POST", "/drafts/" + draft["id"].(string) + "/done", e.sam, nil},
		{"owner share", "POST", "/entries/" + roSrc + "/share", e.sam, map[string]any{"expected_revision": rev(roSrc)}},
		{"owner re-share into a read-only copy", "POST", "/entries/" + src + "/share", e.sam, map[string]any{"expected_revision": rev(src)}},
	}
	for _, c := range cases {
		code, b := e.raw(c.method, c.path, c.tok, c.body)
		if code != 409 || !invPrivExactError(b, invPrivReadOnlyError) {
			t.Errorf("[RULE-21] %s on a read-only entry -> %d %s ; want exactly 409 {\"error\":%q}", c.name, code, invPrivTrunc(b), invPrivReadOnlyError)
		}
	}
	if d := invPrivTreeDiff(before, e.treeHash()); len(d) > 0 {
		t.Errorf("[RULE-21] refused writes to read-only entries changed files: %v", d)
	}
	// The owner may still delete; restore is a write and is refused.
	if code, b := e.raw("DELETE", "/entries/"+softRO, e.sam, nil); code != 204 {
		t.Errorf("[RULE-21] owner soft delete of a read-only entry -> %d %s, want 204", code, invPrivTrunc(b))
	} else {
		code, b := e.raw("POST", "/entries/"+softRO+"/restore", e.sam, nil)
		if code != 409 || !invPrivExactError(b, invPrivReadOnlyError) {
			t.Errorf("[RULE-21] restore of a read-only entry -> %d %s ; want exactly 409 {\"error\":%q}", code, invPrivTrunc(b), invPrivReadOnlyError)
		}
		var del *string
		_ = e.db.QueryRow(`SELECT deleted_utc FROM entries WHERE id = ?`, softRO).Scan(&del)
		if del == nil {
			t.Errorf("[RULE-21] a refused restore un-deleted the read-only entry")
		}
	}
	if code, b := e.raw("DELETE", "/entries/"+fam+"?hard=true", e.sam, nil); code != 204 {
		t.Errorf("[RULE-21] owner hard delete of a read-only entry -> %d %s, want 204", code, invPrivTrunc(b))
	}
}

// [RULE-9] A family entry's links never stamp a hidden record's ID where the
// family can read it: a direct write either refuses the link or drops it, as
// sharing does (SCHEMA §2, Sharing).
func TestInvPrivR4FamilyEntryLinksNeverExposeHiddenRecords(t *testing.T) {
	e := invPrivSetup(t)
	priv := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "hidden target"})
	pe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Secret", "visibility": "private"})
	refs := []string{"timestamp:entry:" + priv, "timestamp:entity:" + pe["id"].(string)}
	for _, ref := range refs {
		code, res := e.js("POST", "/entries", e.sam, map[string]any{"visibility": "family", "title": "links out", "times": invPrivTimes(),
			"links": []any{map[string]any{"ref": ref, "relation": "about"}}})
		if code >= 400 && code < 500 {
			continue // refused: fine
		}
		if code != 201 {
			t.Errorf("[RULE-9] family entry linking to a hidden %s -> %d %v", ref, code, res)
			continue
		}
		id := res["id"].(string)
		if _, b := e.raw("GET", "/entries/"+id, e.alex, nil); strings.Contains(b, ref) {
			t.Errorf("[RULE-9] alex reads a family entry whose links name sam's hidden %s", ref)
		}
		if strings.Contains(e.readFile(filepath.Join(e.entryDir(id), "entry.json")), ref) {
			t.Errorf("[RULE-9] the family entry's entry.json in family/ stamps the hidden ref %s for good", ref)
		}
	}
}
