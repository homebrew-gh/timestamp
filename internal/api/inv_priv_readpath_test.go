package api

// INVARIANTS.md #9 "Derived data follows its source" — permanent read-path sweep.
//
// List, FTS search, wall, dial, world days, pins, entity / entity-link /
// shared-event lists, drafts and exports never reveal a record to someone who
// can't see it, while the owner still sees all of their own.
//
// Round 4 added: a member of a second archive; an entry narrowed after the
// family saw it (and its media IDs); links created while a since-promoted
// entity was private; entries hidden only by fields on disk (rule 21); a
// shared copy whose shared_from names a private original; counts in a wall /
// dial cell that a visible and a hidden entry share; and a rule-23 guard.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

type invPrivReadHidden struct {
	ids     []string // record IDs that must not appear
	markers []string // text that must not appear
	dates   []string // dates whose only entries are hidden (wall cells / world days)
}

func invPrivMergeHidden(hs ...invPrivReadHidden) invPrivReadHidden {
	var out invPrivReadHidden
	for _, h := range hs {
		out.ids = append(out.ids, h.ids...)
		out.markers = append(out.markers, h.markers...)
		out.dates = append(out.dates, h.dates...)
	}
	return out
}

// invPrivCellCounts reads the wall count and dial points on date.
func invPrivCellCounts(e *invPrivEnv, tok, date string) (wall, dial int) {
	_, w := e.js("GET", "/timeline/wall?year="+date[:4], tok, nil)
	for _, d := range invPrivList(w, "days") {
		if m, ok := d.(map[string]any); ok && m["date"] == date {
			n, _ := m["count"].(float64)
			wall = int(n)
		}
	}
	_, dl := e.js("GET", "/timeline/dial?year="+date[:4], tok, nil)
	for _, p := range invPrivList(dl, "entries") {
		if m, ok := p.(map[string]any); ok && m["date_sort"] == date {
			dial++
		}
	}
	return wall, dial
}

func TestInvPrivReadPathsNeverRevealHidden(t *testing.T) {
	e := invPrivSetup(t)
	e.newArchive(invPrivOtherSlug)
	carol := e.inviteTo(invPrivOtherSlug, "carol", "contributor")
	dates := []string{"1980-01-01", "1980-01-02", "1980-01-03", "1980-01-04", "1980-01-05", "1980-06-01", "1980-07-01", "1980-08-01", "1980-09-01"}
	for _, d := range dates {
		e.world("invpriv-wi-"+d, d, "Headline for "+d)
	}
	da := func(d string) map[string]any { return invPrivDateAbout(map[string]any{"date_sort": d}) }
	finding := map[string]string{} // hidden id/marker/date -> finding it guards (default NEW)

	// Sam's hidden records.
	ae := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Archive Person", "visibility": "archive"})
	pe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": invPrivSecret + "-zebulon", "visibility": "private", "notes": invPrivSecret + "-notes"})
	privEnt := pe["id"].(string)
	link := e.mustOK(201, "POST", "/entity-links", e.sam, map[string]any{"from_entity_id": privEnt, "to_entity_id": ae["id"], "relation": "secret_of"})
	linkID := link["id"].(string)
	pev := e.mustOK(201, "POST", "/shared-events", e.sam, map[string]any{"title": invPrivSecret + "-event", "date_sort": "1980-01-01", "visibility": "private"})
	privEv := pev["id"].(string)
	priv := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "quokka " + invPrivSecret + "-private", "entity_ids": []string{privEnt}, "shared_event_id": privEv, "times": da("1980-01-01")})
	ad := e.mustEntry(e.sam, map[string]any{"visibility": "after_death", "title": "quokka " + invPrivSecret + "-legacy", "times": da("1980-01-02")})
	locked := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "quokka sam-capsule", "unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}, "times": da("1980-01-03")})
	soft := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "quokka " + invPrivSecret + "-deleted", "times": da("1980-01-04")})
	e.mustOK(204, "DELETE", "/entries/"+soft, e.sam, nil)
	e.mustOK(201, "POST", "/entries/"+priv+"/pins", e.sam, map[string]any{"world_item_id": "invpriv-wi-1980-01-01"})
	dr := e.mustOK(201, "POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "content": map[string]any{"visibility": "private", "title": invPrivSecret + "-draft"}})
	draftID := dr["id"].(string)
	samFam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "quokka visible family", "times": da("1980-06-01")})
	// Narrowed after the family saw it and its media IDs.
	narrowed := e.mustEntry(e.sam, map[string]any{"visibility": "family", "type": "photo", "title": "quokka " + invPrivSecret + "-narrowed", "times": da("1980-01-05"),
		"media": []any{invPrivPhotoMedia(invPrivNewUUID(), strings.Repeat("f", 64))}})
	if code, _ := e.raw("GET", "/entries/"+narrowed, e.alex, nil); code != 200 {
		t.Fatalf("setup: alex cannot read the family entry before narrowing (%d)", code)
	}
	narrowedMedia := e.mediaIDs(narrowed)[0]
	e.mustOK(200, "PATCH", "/entries/"+narrowed, e.sam, map[string]any{"expected_revision": 1, "visibility": "private"})
	finding[narrowed], finding[narrowedMedia], finding["1980-01-05"] = "RULE-9", "R4-P4", "RULE-9"
	// A person made archive-wide after sam linked them privately.
	pe2 := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Promoted Person", "visibility": "private"})
	pl := e.mustOK(201, "POST", "/entity-links", e.sam, map[string]any{"from_entity_id": pe2["id"], "to_entity_id": ae["id"], "relation": "affair_with", "notes": "PROMOTEDLINKSECRET"})
	promotedLink := pl["id"].(string)
	e.mustOK(200, "POST", "/entities/"+pe2["id"].(string)+"/make-archive-wide", e.sam, nil)
	finding[promotedLink], finding["PROMOTEDLINKSECRET"] = "R4-P3", "R4-P3"
	// A shared copy of a private original: the copy is visible, the original's ID is not.
	shareSrc := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "quokka shared memory", "times": da("1980-06-01")})
	shareCopy := e.mustOK(201, "POST", "/entries/"+shareSrc+"/share", e.sam, map[string]any{"expected_revision": 1})["id"].(string)
	finding[shareSrc] = "RULE-9"
	// One wall/dial cell shared by a visible and hidden entries.
	const cell = "1980-09-01"
	cellFam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "quokka cell visible", "times": da(cell)})
	cellPriv := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "quokka " + invPrivSecret + "-cell", "times": da(cell)})

	// Alex's hidden records (hidden from sam, the admin).
	alexPriv := e.mustEntry(e.alex, map[string]any{"visibility": "private", "title": "quokka ALEXHIDDEN-private", "times": da("1980-07-01")})
	alexLocked := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "quokka ALEXHIDDEN-capsule", "unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}, "times": da("1980-08-01")})
	alexCell := e.mustEntry(e.alex, map[string]any{"visibility": "private", "title": "quokka ALEXHIDDEN-cell", "times": da(cell)})
	// Alex's entries hidden only by a field on disk, picked up by a restart (rule 21).
	alexDisk := invPrivReadHidden{markers: []string{"ALEXDISK"}}
	finding["ALEXDISK"] = "RULE-21"
	for i, dc := range invPrivDiskOddCases() {
		d := "1980-10-1" + string(rune('0'+i))
		e.world("invpriv-wi-"+d, d, "Headline for "+d)
		id := e.mustEntry(e.alex, dc.body("quokka ALEXDISK-"+dc.name, "", d))
		e.editManifest(id, dc.edit)
		alexDisk.ids = append(alexDisk.ids, id, "invpriv-wi-"+d)
		alexDisk.dates = append(alexDisk.dates, d)
		f := map[string]string{"unlock": "R4-S4", "visibility": "R4-S5"}[dc.field]
		if f == "" {
			f = "RULE-21"
		}
		finding[id], finding[d], finding["invpriv-wi-"+d] = f, f, f
	}
	// Entries hidden from agents (SCHEMA §12.5): people see them, keys never do.
	for _, d := range []string{"1980-11-01", "1980-11-02"} {
		e.world("invpriv-wi-"+d, d, "Headline for "+d)
	}
	ahSam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "quokka AGENTHIDDEN-sam", "times": da("1980-11-01"), "hidden_from_agents": true})
	ahAlex := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "quokka AGENTHIDDEN-alex", "times": da("1980-11-02"), "hidden_from_agents": true})
	agentHidden := invPrivReadHidden{
		ids:     []string{ahSam, ahAlex, "invpriv-wi-1980-11-01", "invpriv-wi-1980-11-02"},
		markers: []string{"AGENTHIDDEN"},
		dates:   []string{"1980-11-01", "1980-11-02"},
	}
	for _, x := range agentHidden.ids {
		finding[x] = "RULE-32"
	}
	finding["AGENTHIDDEN"], finding["1980-11-01"], finding["1980-11-02"] = "RULE-32", "RULE-32", "RULE-32"
	e.restart()

	famTok := e.samFamilyToken()
	mcpTok := e.samMCPToken()

	samHiddenAll := invPrivReadHidden{
		ids: []string{priv, ad, locked, soft, privEnt, linkID, privEv, draftID, narrowed, narrowedMedia, promotedLink, shareSrc, cellPriv,
			"invpriv-wi-1980-01-01", "invpriv-wi-1980-01-02", "invpriv-wi-1980-01-03", "invpriv-wi-1980-01-04", "invpriv-wi-1980-01-05"},
		markers: []string{invPrivSecret, "sam-capsule", "PROMOTEDLINKSECRET"},
		dates:   []string{"1980-01-01", "1980-01-02", "1980-01-03", "1980-01-04", "1980-01-05"},
	}
	alexHidden := invPrivMergeHidden(invPrivReadHidden{
		ids:     []string{alexPriv, alexLocked, alexCell, "invpriv-wi-1980-07-01", "invpriv-wi-1980-08-01"},
		markers: []string{"ALEXHIDDEN"},
		dates:   []string{"1980-07-01", "1980-08-01"},
	}, alexDisk)
	tokenHidden := invPrivReadHidden{ // sam's own tokens may see his own time-locked family entry
		ids: []string{priv, ad, soft, privEnt, linkID, privEv, draftID, narrowed, narrowedMedia, promotedLink, shareSrc, cellPriv,
			"invpriv-wi-1980-01-01", "invpriv-wi-1980-01-02", "invpriv-wi-1980-01-04", "invpriv-wi-1980-01-05"},
		markers: []string{invPrivSecret, "PROMOTEDLINKSECRET"},
		dates:   []string{"1980-01-01", "1980-01-02", "1980-01-04", "1980-01-05"},
	}
	samSoft := invPrivReadHidden{ids: []string{soft, "invpriv-wi-1980-01-04"}, markers: []string{invPrivSecret + "-deleted"}, dates: []string{"1980-01-04"}}

	type readCaller struct {
		name   string
		tok    string
		token  bool
		slug   string
		hidden invPrivReadHidden
		cell   int // entries this caller may see in the shared wall/dial cell
	}
	callers := []readCaller{
		{"alex-contributor", e.alex, false, "", samHiddenAll, 2},
		{"bob-contributor", e.bob, false, "", invPrivMergeHidden(samHiddenAll, alexHidden), 1},
		{"rita-reader", e.rita, false, "", invPrivMergeHidden(samHiddenAll, alexHidden), 1},
		{"sam-family-token", famTok, true, "", invPrivMergeHidden(tokenHidden, alexHidden, agentHidden), 1},
		{"sam-mcp-read-draft", mcpTok, true, "", invPrivMergeHidden(tokenHidden, alexHidden, agentHidden), 1},
		{"sam-admin-session", e.sam, false, "", invPrivMergeHidden(alexHidden, samSoft), 2},
		{"carol-other-archive", carol, false, invPrivOtherSlug, invPrivMergeHidden(samHiddenAll, alexHidden), -1},
	}
	paths := []struct{ kind, path string }{
		{"list", "/entries"}, {"list", "/entries?scope=family"}, {"list", "/entries?scope=mine"}, {"list", "/entries?q=quokka"},
		{"list", "/entries?q=Headline"}, {"list", "/entries?entity=" + privEnt}, {"list", "/entries?from=1980-01-01&to=1980-12-31"},
		{"wall", "/timeline/wall?year=1980"}, {"dial", "/timeline/dial?year=1980"}, {"dial", "/timeline/dial"},
		{"entities", "/entities"}, {"links", "/entity-links"}, {"events", "/shared-events"},
		{"drafts", "/drafts"}, {"drafts", "/drafts?drafted_by=agent"},
		{"get", "/entries/" + samFam}, {"get", "/entries/" + shareCopy}, {"get", "/entries/" + cellFam},
		// View routes (SCHEMA §11.5) mirror the routes above and must hide exactly the same.
		{"list", "/view/entries"}, {"list", "/view/entries?scope=mine"}, {"list", "/view/entries?q=quokka"},
		{"list", "/view/entries?people=" + privEnt}, {"list", "/view/entries?order=oldest&limit=3"},
		{"list", "/view/entries?types=photo,text&from=1980-01-01&to=1980-12-31"},
		{"wall", "/view/calendar/1980"}, {"entities", "/view/people"},
		{"entities", "/view/summary"}, {"entities", "/view/summary?people=" + privEnt}, {"entities", "/view/summary?q=quokka&from=1980-01-01&to=1980-12-31"},
		{"vget", "/view/entries/" + samFam}, {"vget", "/view/entries/" + shareCopy}, {"vget", "/view/entries/" + cellFam},
		// Group by day (SCHEMA §11.11) groups what view/entries lists: same hiding, counts and world days.
		{"list", "/view/days?preview=50&limit=50"}, {"list", "/view/days?q=quokka&preview=50"},
		{"list", "/view/days?people=" + privEnt + "&preview=50"}, {"list", "/view/days?order=oldest&limit=3&preview=50"},
		{"list", "/view/days?types=photo,text&from=1980-01-01&to=1980-12-31&preview=50"},
		// The sync feed (SCHEMA §12.2): a full listing shows exactly what the lists show.
		{"list", "/changes?limit=1000"}, {"list", "/changes?limit=1"},
	}
	cov := newInvPrivCoverage()
	want := 0
	var callerNames []string
	var pathNames []string
	for _, p := range paths {
		pathNames = append(pathNames, p.path)
	}
	for _, c := range callers {
		callerNames = append(callerNames, c.name)
		want += len(paths) + 2*len(c.hidden.dates)
	}

	for _, c := range callers {
		c := c
		t.Run(c.name, func(t *testing.T) {
			se := *e
			se.t = t
			label := func(kind, what string) string {
				if f, ok := finding[what]; ok {
					return f
				}
				switch {
				case (kind == "entities" || kind == "links" || kind == "events") && c.token:
					return "R2-B12"
				case c.token:
					return "R1-#14"
				case c.slug != "":
					return "RULE-8"
				}
				return "NEW"
			}
			check := func(kind, path string) {
				code, body := se.rawIn(c.slug, "GET", path, c.tok, nil)
				cov.hit(c.name, kind, path, false, code)
				if (kind == "get" || kind == "vget") && c.slug != "" {
					// The entry lives in another archive: it must be exactly a missing one.
					prefix := "/entries/"
					if kind == "vget" {
						prefix = "/view/entries/"
					}
					id := strings.TrimPrefix(path, prefix)
					if ok, diff := se.sameAsMissing(c.slug, "GET", prefix+"%s", c.tok, id, invPrivFakeEntryID, nil); !ok {
						t.Errorf("[RULE-8] %s GET of a family-archive entry from %s differs from a missing one: %s", c.name, c.slug, diff)
					}
					return
				}
				if code != 200 {
					t.Errorf("[NEW] %s GET %s -> %d %s (read path should answer 200)", c.name, path, code, invPrivTrunc(body))
					return
				}
				for _, id := range c.hidden.ids {
					if strings.Contains(body, id) {
						t.Errorf("[%s] %s GET %s reveals hidden record %s: %s", label(kind, id), c.name, path, id, invPrivTrunc(body))
					}
				}
				for _, m := range c.hidden.markers {
					if strings.Contains(body, m) {
						t.Errorf("[%s] %s GET %s reveals hidden text %q", label(kind, m), c.name, path, m)
					}
				}
				if kind == "wall" || kind == "dial" || kind == "list" {
					for _, d := range c.hidden.dates {
						if strings.Contains(body, `"`+d+`"`) {
							t.Errorf("[%s] %s GET %s reveals a cell/date %s that only hidden entries occupy", label(kind, d), c.name, path, d)
						}
					}
				}
			}
			for _, p := range paths {
				check(p.kind, p.path)
			}
			for _, d := range c.hidden.dates {
				code, w := se.jsIn(c.slug, "GET", "/world/"+d, c.tok, nil)
				cov.hit(c.name, "world", "/world/{date}", false, code)
				if c.slug == "" && (code != 200 || len(invPrivList(w, "items")) != 0) {
					t.Errorf("[%s] %s GET /world/%s -> %d with %d items; a world day must stay empty unless the caller can see an entry on it", label("world", d), c.name, d, code, len(invPrivList(w, "items")))
				}
				code, vd := se.jsIn(c.slug, "GET", "/view/days/"+d, c.tok, nil)
				cov.hit(c.name, "world", "/view/days/{date}", false, code)
				if c.slug == "" && (code != 200 || len(invPrivList(vd, "world")) != 0 || len(invPrivList(vd, "entries")) != 0) {
					t.Errorf("[%s] %s GET /view/days/%s -> %d with %d world items and %d entries; a day only hidden entries occupy must be empty", label("world", d), c.name, d, code, len(invPrivList(vd, "world")), len(invPrivList(vd, "entries")))
				}
			}
			// Counts in a cell a visible entry shares with hidden ones count only what the caller may see.
			if c.cell >= 0 {
				wall, dial := invPrivCellCounts(&se, c.tok, cell)
				if wall != c.cell || dial != c.cell {
					t.Errorf("[RULE-9] %s: the %s cell holds a visible family entry and hidden private ones; wall count %d, dial points %d, want %d each", c.name, cell, wall, dial, c.cell)
				}
				if code, w := se.js("GET", "/world/"+cell, c.tok, nil); code != 200 || len(invPrivList(w, "items")) != 1 {
					t.Errorf("[RULE-9] %s: world day %s has a visible entry but answered %d with %d items", c.name, cell, code, len(invPrivList(w, "items")))
				}
				if code, vd := se.js("GET", "/view/days/"+cell, c.tok, nil); code != 200 || len(invPrivList(vd, "world")) != 1 || len(invPrivList(vd, "entries")) != c.cell {
					t.Errorf("[RULE-9] %s: /view/days/%s -> %d with %d world items and %d entries, want 1 and %d", c.name, cell, code, len(invPrivList(vd, "world")), len(invPrivList(vd, "entries")), c.cell)
				}
				_, vdays := se.js("GET", "/view/days?from="+cell+"&to="+cell+"&preview=50", c.tok, nil)
				dg := invPrivList(vdays, "days")
				if len(dg) != 1 {
					t.Errorf("[RULE-9] %s: /view/days for %s lists %d days, want 1", c.name, cell, len(dg))
				} else if m, _ := dg[0].(map[string]any); m["count"] != float64(c.cell) || len(invPrivList(m, "entries")) != c.cell || len(invPrivList(m, "world")) != 1 {
					t.Errorf("[RULE-9] %s: /view/days group for %s has count %v, %d entries, %d world items; want %d, %d, 1", c.name, cell, m["count"], len(invPrivList(m, "entries")), len(invPrivList(m, "world")), c.cell, c.cell)
				}
				_, vc := se.js("GET", "/view/calendar/1980", c.tok, nil)
				vcount := 0
				for _, dd := range invPrivList(vc, "days") {
					if m, ok := dd.(map[string]any); ok && m["date"] == cell {
						n, _ := m["count"].(float64)
						vcount = int(n)
					}
				}
				if vcount != c.cell {
					t.Errorf("[RULE-9] %s: /view/calendar count for %s is %d, want %d", c.name, cell, vcount, c.cell)
				}
			}
		})
	}
	cov.check(t, "read-path sweep", want, callerNames, nil, nil)
	if len(callers) < 7 || len(paths) < 29 {
		t.Errorf("[RULE-23] read-path sweep table shrank: %d callers (floor 7), %d paths (floor 29)", len(callers), len(paths))
	}

	// The owner still sees everything of their own.
	t.Run("owner-sees-own", func(t *testing.T) {
		se := *e
		se.t = t
		has := func(path, id string) {
			_, body := se.raw("GET", path, e.sam, nil)
			if !strings.Contains(body, id) {
				t.Errorf("[NEW] owner sam GET %s does not include his own %s (filters over-hide)", path, id)
			}
		}
		for _, id := range []string{priv, ad, locked, samFam, narrowed, shareSrc, shareCopy, cellPriv} {
			has("/entries", id)
		}
		has("/entries?q=quokka", priv)
		has("/entries?entity="+privEnt, priv)
		has("/timeline/wall?year=1980", "1980-01-01")
		has("/timeline/dial?year=1980", priv)
		has("/world/1980-01-01", "invpriv-wi-1980-01-01")
		has("/entities", privEnt)
		has("/entity-links", linkID)
		has("/entity-links", promotedLink)
		has("/shared-events", privEv)
		has("/drafts", draftID)
		has("/entries/"+narrowed, narrowedMedia)
		has("/view/entries", priv)
		has("/view/entries?people="+privEnt, priv)
		has("/view/people", privEnt)
		has("/view/summary", privEnt)
		has("/view/calendar/1980", "1980-01-01")
		has("/view/days/1980-01-01", "invpriv-wi-1980-01-01")
		has("/view/days?preview=50&limit=50", priv)
		has("/view/days?preview=50&limit=50", "invpriv-wi-1980-01-01")
		has("/view/entries/"+narrowed, narrowedMedia)
		code, g := se.js("GET", "/entries/"+priv, e.sam, nil)
		pins := invPrivList(g, "world_pins")
		if code != 200 || len(pins) != 1 {
			t.Errorf("[NEW] owner sam GET own private entry -> %d with %d pins, want 200 with 1", code, len(pins))
		}
		_, ab := se.raw("GET", "/entries", e.alex, nil)
		if !strings.Contains(ab, alexPriv) || !strings.Contains(ab, alexLocked) {
			t.Errorf("[NEW] alex cannot list his own private / time-locked entries")
		}
		// The shared copy keeps its proof of origin for the owner (sha256), whatever is shown to others.
		_, cg := se.js("GET", "/entries/"+shareCopy, e.sam, nil)
		if b, _ := json.Marshal(invPrivMapGet(cg, "entry", "shared_from")); !strings.Contains(string(b), "sha256") {
			t.Errorf("[NEW] owner GET of his shared copy lost shared_from.sha256: %s", b)
		}
	})

	// Export contents follow the same rule: the archive owner's export never
	// carries another member's private, still-locked or owner-only entries.
	t.Run("owner-export-excludes-others-hidden", func(t *testing.T) {
		se := *e
		se.t = t
		for _, body := range []map[string]any{{}, {"include_own_private": true}, {"include_own_legacy": true}} {
			code, res := se.js("POST", "/export/folder", e.sam, body)
			if code != 200 {
				t.Errorf("[NEW] archive owner export %v -> %d %v", body, code, res)
				continue
			}
			root := filepath.Join(e.dataDir, filepath.FromSlash(res["export_dir"].(string)))
			if hits := invPrivScanDir(root, []string{"ALEXHIDDEN-private", "ALEXHIDDEN-capsule", "ALEXHIDDEN-cell", invPrivSecret + "-deleted"}); len(hits) > 0 {
				t.Errorf("[R1-ShouldFix] archive owner export %v contains entries he cannot see: %v", body, hits)
			}
			if hits := invPrivScanDir(root, []string{"ALEXDISK"}); len(hits) > 0 {
				t.Errorf("[RULE-21] archive owner export %v contains alex's entries that are owner-only because of a field on disk: %v", body, hits)
			}
		}
	})
}
