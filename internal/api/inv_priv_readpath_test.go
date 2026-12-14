package api

// INVARIANTS.md #9 "Derived data follows its source" — permanent read-path sweep.
//
// List, FTS search, wall, dial, world days, pins, entity / entity-link /
// shared-event lists, drafts and exports never reveal a record to someone who
// can't see it, while the owner still sees all of their own.

import (
	"path/filepath"
	"strings"
	"testing"
)

type invPrivReadHidden struct {
	ids     []string // record IDs that must not appear
	markers []string // text that must not appear
	dates   []string // dates whose only entries are hidden (wall cells / world days)
}

func TestInvPrivReadPathsNeverRevealHidden(t *testing.T) {
	e := invPrivSetup(t)
	dates := []string{"1980-01-01", "1980-01-02", "1980-01-03", "1980-01-04", "1980-06-01", "1980-07-01", "1980-08-01"}
	for _, d := range dates {
		e.world("invpriv-wi-"+d, d, "Headline for "+d)
	}
	da := func(d string) map[string]any { return invPrivDateAbout(map[string]any{"date_sort": d}) }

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

	// Alex's hidden records (hidden from sam, the admin).
	alexPriv := e.mustEntry(e.alex, map[string]any{"visibility": "private", "title": "quokka ALEXHIDDEN-private", "times": da("1980-07-01")})
	alexLocked := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "quokka ALEXHIDDEN-capsule", "unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}, "times": da("1980-08-01")})

	famTok := e.samFamilyToken()
	mcpTok := e.samMCPToken()

	samHiddenAll := invPrivReadHidden{
		ids:     []string{priv, ad, locked, soft, privEnt, linkID, privEv, draftID, "invpriv-wi-1980-01-01", "invpriv-wi-1980-01-02", "invpriv-wi-1980-01-03", "invpriv-wi-1980-01-04"},
		markers: []string{invPrivSecret, "sam-capsule"},
		dates:   []string{"1980-01-01", "1980-01-02", "1980-01-03", "1980-01-04"},
	}
	alexHidden := invPrivReadHidden{
		ids:     []string{alexPriv, alexLocked, "invpriv-wi-1980-07-01", "invpriv-wi-1980-08-01"},
		markers: []string{"ALEXHIDDEN"},
		dates:   []string{"1980-07-01", "1980-08-01"},
	}
	tokenHidden := invPrivReadHidden{ // sam's own tokens may see his own time-locked family entry
		ids:     []string{priv, ad, soft, privEnt, linkID, privEv, draftID, "invpriv-wi-1980-01-01", "invpriv-wi-1980-01-02", "invpriv-wi-1980-01-04"},
		markers: []string{invPrivSecret},
		dates:   []string{"1980-01-01", "1980-01-02", "1980-01-04"},
	}
	merge := func(a, b invPrivReadHidden) invPrivReadHidden {
		return invPrivReadHidden{ids: append(append([]string{}, a.ids...), b.ids...), markers: append(append([]string{}, a.markers...), b.markers...), dates: append(append([]string{}, a.dates...), b.dates...)}
	}
	samSoft := invPrivReadHidden{ids: []string{soft, "invpriv-wi-1980-01-04"}, markers: []string{invPrivSecret + "-deleted"}, dates: []string{"1980-01-04"}}

	type readCaller struct {
		name   string
		tok    string
		token  bool
		hidden invPrivReadHidden
	}
	callers := []readCaller{
		{"alex-contributor", e.alex, false, samHiddenAll},
		{"bob-contributor", e.bob, false, merge(samHiddenAll, alexHidden)},
		{"rita-reader", e.rita, false, merge(samHiddenAll, alexHidden)},
		{"sam-family-token", famTok, true, merge(tokenHidden, alexHidden)},
		{"sam-mcp-read-draft", mcpTok, true, merge(tokenHidden, alexHidden)},
		{"sam-admin-session", e.sam, false, merge(alexHidden, samSoft)},
	}

	for _, c := range callers {
		c := c
		t.Run(c.name, func(t *testing.T) {
			se := *e
			se.t = t
			label := func(kind string) string {
				switch {
				case kind == "drafts" && c.token:
					return "R1-#14"
				case (kind == "entities" || kind == "links" || kind == "events") && c.token:
					return "R2-B12"
				case c.token:
					return "R1-#14"
				}
				return "NEW"
			}
			check := func(kind, path string) {
				code, body := se.raw("GET", path, c.tok, nil)
				if code != 200 {
					t.Errorf("[NEW] %s GET %s -> %d %s (read path should answer 200)", c.name, path, code, invPrivTrunc(body))
					return
				}
				for _, id := range c.hidden.ids {
					if strings.Contains(body, id) {
						t.Errorf("[%s] %s GET %s reveals hidden record %s: %s", label(kind), c.name, path, id, invPrivTrunc(body))
					}
				}
				for _, m := range c.hidden.markers {
					if strings.Contains(body, m) {
						t.Errorf("[%s] %s GET %s reveals hidden text %q", label(kind), c.name, path, m)
					}
				}
				if kind == "wall" || kind == "dial" || kind == "list" {
					for _, d := range c.hidden.dates {
						if strings.Contains(body, `"`+d+`"`) {
							t.Errorf("[%s] %s GET %s reveals a cell/date %s that only hidden entries occupy", label(kind), c.name, path, d)
						}
					}
				}
			}
			check("list", "/entries")
			check("list", "/entries?scope=family")
			check("list", "/entries?scope=mine")
			check("list", "/entries?q=quokka")
			check("list", "/entries?q=Headline")
			check("list", "/entries?entity="+privEnt)
			check("list", "/entries?from=1980-01-01&to=1980-12-31")
			check("wall", "/timeline/wall?year=1980")
			check("dial", "/timeline/dial?year=1980")
			check("dial", "/timeline/dial")
			check("entities", "/entities")
			check("links", "/entity-links")
			check("events", "/shared-events")
			check("drafts", "/drafts")
			check("drafts", "/drafts?drafted_by=agent")
			check("get", "/entries/"+samFam)
			for _, d := range c.hidden.dates {
				code, w := se.js("GET", "/world/"+d, c.tok, nil)
				if code != 200 || len(invPrivList(w, "items")) != 0 {
					t.Errorf("[%s] %s GET /world/%s -> %d with %d items; a world day must stay empty unless the caller can see an entry on it", label("world"), c.name, d, code, len(invPrivList(w, "items")))
				}
			}
		})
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
		for _, id := range []string{priv, ad, locked, samFam} {
			has("/entries", id)
		}
		has("/entries?q=quokka", priv)
		has("/entries?entity="+privEnt, priv)
		has("/timeline/wall?year=1980", "1980-01-01")
		has("/timeline/dial?year=1980", priv)
		has("/world/1980-01-01", "invpriv-wi-1980-01-01")
		has("/entities", privEnt)
		has("/entity-links", linkID)
		has("/shared-events", privEv)
		has("/drafts", draftID)
		code, g := se.js("GET", "/entries/"+priv, e.sam, nil)
		pins := invPrivList(g, "world_pins")
		if code != 200 || len(pins) != 1 {
			t.Errorf("[NEW] owner sam GET own private entry -> %d with %d pins, want 200 with 1", code, len(pins))
		}
		_, ab := se.raw("GET", "/entries", e.alex, nil)
		if !strings.Contains(ab, alexPriv) || !strings.Contains(ab, alexLocked) {
			t.Errorf("[NEW] alex cannot list his own private / time-locked entries")
		}
	})

	// Export contents follow the same rule: the archive owner's export never
	// carries another member's private or still-locked entries.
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
			if hits := invPrivScanDir(root, []string{"ALEXHIDDEN", invPrivSecret + "-deleted"}); len(hits) > 0 {
				t.Errorf("[R1-ShouldFix] archive owner export %v contains entries he cannot see: %v", body, hits)
			}
		}
	})
}
