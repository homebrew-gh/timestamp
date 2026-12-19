package api

// SCHEMA §12.4, INVARIANTS rule 31: links and cards between entries, people
// and shared events. A card or link answer for a hidden record is exactly a
// missing record's; link lists never name what the caller can't see; a link
// never points narrower than its record's audience; and agents only propose
// links and edits, which change nothing until the person approves.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const p4lMissingID = "01a00000-0000-7000-8000-00000000dead"

// p4lRaw calls an absolute path and returns the status and the exact body.
func p4lRaw(t *testing.T, r *invStoreRig, tok, method, path string, body any) (int, string) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, r.ts.URL+path, rdr)
	if err != nil {
		t.Fatalf("NewRequest %s: %v", path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := r.ts.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func p4lCardPath(ref string) string { return "/api/v1/cards/" + url.PathEscape(ref) }
func p4lLinksPath(ref string) string {
	return "/api/v1/links?" + url.Values{"ref": {ref}}.Encode()
}

// p4lFix is a small archive seen from sam (owner), alex (contributor) and
// carol (a member of another archive only).
type p4lFix struct {
	e                                     *invP2UpEnv
	r                                     *invStoreRig
	famE, privE, lockedE, delE, untitledE string // sam's entries
	alexPriv                              string // alex's private entry
	photoE, photoMedia, privPhotoMedia    string
	otherE                                string // an entry in the other archive
	archEnt, privEnt, alexPrivEnt         string // entities
	archEv, privEv                        string // shared events
}

func p4lSetup(t *testing.T) *p4lFix {
	t.Helper()
	e := invP2UpSetup(t)
	r := e.r
	f := &p4lFix{e: e, r: r}
	mk := func(tok, path string, body map[string]any) string {
		t.Helper()
		code, res := r.doAs(tok, "POST", path, body)
		r.mustOK("POST "+path, code, res, 201)
		return res["id"].(string)
	}
	f.archEnt = mk(r.tok, "/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "Grandpa Arthur",
		"birth": map[string]any{"date_sort": "1931-07-01", "date_start": "1931-01-01", "date_end": "1931-12-31", "precision": "year", "display_label": "1931"},
		"death": map[string]any{"date_sort": "2004-07-01", "date_start": "2004-01-01", "date_end": "2004-12-31", "precision": "year", "display_label": "2004"}})
	f.privEnt = mk(r.tok, "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "SECRETP4L person"})
	f.alexPrivEnt = mk(e.alex, "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "SECRETP4L alex person"})
	f.archEv = mk(r.tok, "/shared-events", map[string]any{"title": "Landing night", "date_sort": "1969-07-20"})
	f.privEv = mk(r.tok, "/shared-events", map[string]any{"title": "SECRETP4L event", "date_sort": "1970-01-01", "visibility": "private"})

	day := map[string]any{"date_about": map[string]any{"date_sort": "1969-07-20"}}
	f.famE = r.mustCreate(map[string]any{"visibility": "family", "title": "Watching the landing", "times": day,
		"caption": strings.Repeat("We all crowded round the set. ", 10), "entity_ids": []string{f.archEnt}, "shared_event_id": f.archEv})
	f.privE = r.mustCreate(map[string]any{"visibility": "private", "title": "SECRETP4L diary", "times": day,
		"entity_ids": []string{f.archEnt}, "shared_event_id": f.archEv})
	f.lockedE = r.mustCreate(map[string]any{"visibility": "family", "title": "SECRETP4L capsule", "entity_ids": []string{f.archEnt},
		"unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}})
	f.delE = r.mustCreate(map[string]any{"visibility": "family", "title": "SECRETP4L deleted"})
	if code, res := r.do("DELETE", "/entries/"+f.delE, nil); code != 204 {
		t.Fatalf("setup: soft delete -> %d %v", code, res)
	}
	f.untitledE = r.mustCreate(map[string]any{"visibility": "family", "body": "Just a line.",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "1987-07-15", "date_start": "1987-07-01", "date_end": "1987-07-31", "precision": "month", "display_label": "July 1987"}}})
	code, res := r.doAs(e.alex, "POST", "/entries", invStoreEntry(map[string]any{"visibility": "private", "title": "SECRETP4L alex diary", "entity_ids": []string{f.archEnt}}))
	r.mustOK("alex private entry", code, res, 201)
	f.alexPriv = res["id"].(string)

	f.photoE = r.mustCreate(map[string]any{"visibility": "family", "type": "photo", "title": "Kitchen photo", "media": []any{invStoreMedia("x", "immich:p4l-1")}})
	privPhoto := r.mustCreate(map[string]any{"visibility": "private", "type": "photo", "title": "SECRETP4L photo", "media": []any{invStoreMedia("x", "immich:p4l-2")}})
	_ = r.db.QueryRow(`SELECT id FROM media_assets WHERE entry_id = ?`, f.photoE).Scan(&f.photoMedia)
	_ = r.db.QueryRow(`SELECT id FROM media_assets WHERE entry_id = ?`, privPhoto).Scan(&f.privPhotoMedia)
	if f.photoMedia == "" || f.privPhotoMedia == "" {
		t.Fatalf("setup: media ids %q %q", f.photoMedia, f.privPhotoMedia)
	}

	code, res = r.doRoot(r.tok, "POST", "/api/v1/archives/"+invP2UpOtherSlug+"/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "SECRETP4L elsewhere"}))
	r.mustOK("other archive entry", code, res, 201)
	f.otherE = res["id"].(string)
	return f
}

func p4lRef(typ, id string) string { return "timestamp:" + typ + ":" + id }

// TestInvP4CardsHiddenEqualsMissing: rule 31, first point.
func TestInvP4CardsHiddenEqualsMissing(t *testing.T) {
	f := p4lSetup(t)
	r, e := f.r, f.e
	famKey := e.mintMCP(r.tok, "family key", map[string]any{"scopes": []string{"read"}, "allowed_visibilities": []string{"family"}})

	type hid struct{ what, ref, missing string }
	forAlex := []hid{
		{"sam's private entry", p4lRef("entry", f.privE), p4lRef("entry", p4lMissingID)},
		{"sam's time-locked entry", p4lRef("entry", f.lockedE), p4lRef("entry", p4lMissingID)},
		{"a soft-deleted entry", p4lRef("entry", f.delE), p4lRef("entry", p4lMissingID)},
		{"an entry in another archive", p4lRef("entry", f.otherE), p4lRef("entry", p4lMissingID)},
		{"sam's private person", p4lRef("entity", f.privEnt), p4lRef("entity", p4lMissingID)},
		{"sam's private event", p4lRef("event", f.privEv), p4lRef("event", p4lMissingID)},
		{"media of a private entry", p4lRef("media", f.privPhotoMedia), p4lRef("media", p4lMissingID)},
		{"another app's record", "cypherlog:project:7", p4lRef("entry", p4lMissingID)},
	}
	forFamKey := []hid{
		{"sam's own private entry", p4lRef("entry", f.privE), p4lRef("entry", p4lMissingID)},
		{"sam's own private person", p4lRef("entity", f.privEnt), p4lRef("entity", p4lMissingID)},
		{"sam's own private event", p4lRef("event", f.privEv), p4lRef("event", p4lMissingID)},
		{"media of sam's private entry", p4lRef("media", f.privPhotoMedia), p4lRef("media", p4lMissingID)},
	}
	for _, who := range []struct {
		name, tok string
		cases     []hid
	}{{"alex", e.alex, forAlex}, {"carol", e.carol, append([]hid{{"a family entry of an archive carol isn't in", p4lRef("entry", f.famE), p4lRef("entry", p4lMissingID)}}, forAlex[:1]...)}, {"a family-only key", famKey, forFamKey}} {
		for _, c := range who.cases {
			for _, route := range []func(string) string{p4lCardPath, p4lLinksPath} {
				hc, hb := p4lRaw(t, r, who.tok, "GET", route(c.ref), nil)
				mc, mb := p4lRaw(t, r, who.tok, "GET", route(c.missing), nil)
				if hc != 404 || hc != mc || hb != mb || !invPrivExactError(hb, "not found") {
					t.Errorf("[§12.4][rule 31] %s GET %s for %s -> %d %s; for a missing record -> %d %s; want the same 404", who.name, route(c.ref), c.what, hc, hb, mc, mb)
				}
				if strings.Contains(hb, "SECRETP4L") {
					t.Errorf("[rule 31] %s: %s leaked: %s", who.name, c.what, hb)
				}
			}
		}
	}
	// The owner with a session sees them all.
	for _, ref := range []string{p4lRef("entry", f.privE), p4lRef("entry", f.lockedE), p4lRef("entity", f.privEnt), p4lRef("event", f.privEv), p4lRef("media", f.privPhotoMedia)} {
		if code, body := p4lRaw(t, r, r.tok, "GET", p4lCardPath(ref), nil); code != 200 {
			t.Errorf("[§12.4] sam's own card %s -> %d %s", ref, code, body)
		}
	}
	// Malformed refs are 400.
	for _, bad := range []string{"timestamp:entry", "timestamp::x", "nocolons", "timestamp:entry:a b", "timestamp:entry:" + strings.Repeat("a", 300)} {
		if code, body := p4lRaw(t, r, e.alex, "GET", p4lCardPath(bad), nil); code != 400 || !invPrivExactError(body, "invalid ref") {
			t.Errorf("[§12.4] GET card %q -> %d %s, want 400 invalid ref", bad, code, body)
		}
		if code, body := p4lRaw(t, r, e.alex, "GET", p4lLinksPath(bad), nil); code != 400 || !invPrivExactError(body, "invalid ref") {
			t.Errorf("[§12.4] GET links %q -> %d %s, want 400 invalid ref", bad, code, body)
		}
	}

	// A batch leaves hidden and missing refs out alike, in order, each once.
	batch := func(refs []string) (int, string) {
		return p4lRaw(t, r, e.alex, "POST", "/api/v1/cards", map[string]any{"refs": refs})
	}
	withHidden := []string{p4lRef("entry", f.famE), p4lRef("entry", f.privE), "bad ref", p4lRef("entity", f.archEnt), p4lRef("entry", f.famE), p4lRef("event", f.privEv)}
	withMissing := []string{p4lRef("entry", f.famE), p4lRef("entry", p4lMissingID), "bad ref", p4lRef("entity", f.archEnt), p4lRef("entry", f.famE), p4lRef("event", p4lMissingID)}
	hc, hb := batch(withHidden)
	mc, mb := batch(withMissing)
	if hc != 200 || hb != mb || mc != 200 {
		t.Errorf("[§12.4][rule 31] batch with hidden refs -> %d %s; with missing refs -> %d %s; want identical 200s", hc, hb, mc, mb)
	}
	var got struct {
		Cards []map[string]any `json:"cards"`
	}
	_ = json.Unmarshal([]byte(hb), &got)
	var refs []string
	for _, c := range got.Cards {
		refs = append(refs, c["ref"].(string))
	}
	if want := []string{p4lRef("entry", f.famE), p4lRef("entity", f.archEnt)}; !reflect.DeepEqual(refs, want) {
		t.Errorf("[§12.4] batch cards %v, want %v", refs, want)
	}
	for _, n := range []int{0, 101} {
		refs := make([]string, n)
		for i := range refs {
			refs[i] = p4lRef("entry", f.famE)
		}
		if code, body := batch(refs); code != 400 || !invPrivExactError(body, "invalid refs") {
			t.Errorf("[§12.4] batch of %d refs -> %d %s, want 400 invalid refs", n, code, body)
		}
	}
	// Cards need read.
	draftKey := e.mintMCP(r.tok, "draft only", map[string]any{"scopes": []string{"draft"}})
	if code, _ := p4lRaw(t, r, draftKey, "GET", p4lCardPath(p4lRef("entry", f.famE)), nil); code != 403 {
		t.Errorf("[§12.4] a draft-only key reading a card -> %d, want 403", code)
	}
}

// TestInvP4CardContents: the card shape and counts (rule 31, second point).
func TestInvP4CardContents(t *testing.T) {
	f := p4lSetup(t)
	r, e := f.r, f.e
	card := func(tok, ref string) map[string]any {
		t.Helper()
		code, body := p4lRaw(t, r, tok, "GET", p4lCardPath(ref), nil)
		if code != 200 {
			t.Fatalf("[§12.4] card %s -> %d %s", ref, code, body)
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(body), &m)
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if want := "archive,date,figures,icon,ref,summary,title,type,updated_utc,url"; strings.Join(keys, ",") != want {
			t.Errorf("[§12.4] card %s has fields %v, want exactly %s", ref, keys, want)
		}
		return m
	}
	readerURL := func(id string) string { return r.srv.cfg.PublicURL + "/read/family/" + id }

	c := card(e.alex, p4lRef("entry", f.famE))
	sum, _ := c["summary"].(string)
	if c["type"] != "entry" || c["archive"] != "family" || c["title"] != "Watching the landing" || c["icon"] != "text" ||
		c["date"] != "1969-07-20" || c["url"] != readerURL(f.famE) || c["updated_utc"] == nil ||
		len([]rune(sum)) != 140 || !strings.HasPrefix(sum, "We all crowded round the set.") || len(c["figures"].([]any)) != 0 {
		t.Errorf("[§12.4] family entry card %v", c)
	}
	if c := card(e.alex, p4lRef("entry", f.untitledE)); c["title"] != "July 1987" || c["summary"] != "Just a line." {
		t.Errorf("[§12.4] an untitled entry's card %v, want the date label as title and the body as summary", c)
	}

	entries := func(c map[string]any) any {
		figs, _ := c["figures"].([]any)
		if len(figs) != 1 {
			return nil
		}
		fg := figs[0].(map[string]any)
		if fg["label"] != "Entries" {
			return nil
		}
		return fg["value"]
	}
	// Alex sees the family entry and their own private one; sam sees the family
	// entry, the private one and the time capsule. Never anyone else's.
	for _, w := range []struct {
		who, tok string
		n        string
	}{{"alex", e.alex, "2"}, {"sam", r.tok, "3"}} {
		c := card(w.tok, p4lRef("entity", f.archEnt))
		if c["title"] != "Grandpa Arthur" || c["summary"] != "person · 1931 – 2004" || c["icon"] != "person" || c["date"] != "1931-07-01" || c["url"] != nil || c["updated_utc"] != nil || entries(c) != w.n {
			t.Errorf("[§12.4][rule 31] %s's person card %v, want %s entries", w.who, c, w.n)
		}
	}
	for _, w := range []struct {
		who, tok, n, summary string
	}{{"alex", e.alex, "1", "1969-07-20 · 1 entry"}, {"sam", r.tok, "2", "1969-07-20 · 2 entries"}} {
		c := card(w.tok, p4lRef("event", f.archEv))
		if c["title"] != "Landing night" || c["summary"] != w.summary || c["icon"] != "event" || c["date"] != "1969-07-20" || entries(c) != w.n {
			t.Errorf("[§12.4][rule 31] %s's event card %v", w.who, c)
		}
	}
	if c := card(e.alex, p4lRef("media", f.photoMedia)); c["title"] != "Kitchen photo" || c["icon"] != "photo" || c["summary"] != "photo" || c["url"] != readerURL(f.photoE) {
		t.Errorf("[§12.4] media card %v", c)
	}
}

func p4lLinks(t *testing.T, r *invStoreRig, tok, ref string) (links, from []string) {
	t.Helper()
	code, body := p4lRaw(t, r, tok, "GET", p4lLinksPath(ref), nil)
	if code != 200 {
		t.Fatalf("[§12.4] links %s -> %d %s", ref, code, body)
	}
	var m struct {
		Ref        string              `json:"ref"`
		Links      []map[string]string `json:"links"`
		LinkedFrom []map[string]string `json:"linked_from"`
	}
	_ = json.Unmarshal([]byte(body), &m)
	if m.Ref != ref || m.Links == nil || m.LinkedFrom == nil {
		t.Errorf("[§12.4] links answer %s", body)
	}
	for _, l := range m.Links {
		links = append(links, l["ref"]+" "+l["relation"])
	}
	for _, l := range m.LinkedFrom {
		from = append(from, l["ref"]+" "+l["relation"])
	}
	return links, from
}

// TestInvP4LinksNeverNameHidden: rule 31, second point, in both directions.
func TestInvP4LinksNeverNameHidden(t *testing.T) {
	f := p4lSetup(t)
	r, e := f.r, f.e
	later := r.mustCreate(map[string]any{"visibility": "family", "title": "Soon private"})
	for _, ln := range []map[string]any{
		{"ref": p4lRef("entry", f.famE), "relation": "about"},
		{"ref": p4lRef("entry", later)},
		{"ref": "cypherlog:project:7", "relation": "about"},
	} {
		code, res := r.do("POST", "/entities/"+f.archEnt+"/links", ln)
		r.mustOK("link archEnt", code, res, 201)
	}
	code, res := r.do("PATCH", "/entries/"+f.famE, map[string]any{"expected_revision": 1, "links": []any{
		map[string]any{"ref": p4lRef("entity", f.archEnt), "relation": "about"}, map[string]any{"ref": p4lRef("event", f.archEv), "relation": "related"}}})
	r.mustOK("link famE", code, res, 200)
	code, res = r.do("PATCH", "/entries/"+f.privE, map[string]any{"expected_revision": 1, "links": []any{
		map[string]any{"ref": p4lRef("entity", f.archEnt), "relation": "about"}, map[string]any{"ref": p4lRef("entity", f.privEnt), "relation": "about"}}})
	r.mustOK("link privE", code, res, 200)
	// The target narrows after the link was made.
	code, res = r.do("PATCH", "/entries/"+later, map[string]any{"expected_revision": 1, "visibility": "private"})
	r.mustOK("narrow later", code, res, 200)

	ent := p4lRef("entity", f.archEnt)
	links, from := p4lLinks(t, r, e.alex, ent)
	if want := []string{"cypherlog:project:7 about", p4lRef("entry", f.famE) + " about"}; !reflect.DeepEqual(links, want) {
		t.Errorf("[§12.4][rule 31] alex's links of the person %v, want %v (never the narrowed entry)", links, want)
	}
	if want := []string{p4lRef("entry", f.famE) + " about"}; !reflect.DeepEqual(from, want) {
		t.Errorf("[§12.4][rule 31] alex's linked_from of the person %v, want %v (never sam's private entry)", from, want)
	}
	links, from = p4lLinks(t, r, r.tok, ent)
	if want := []string{"cypherlog:project:7 about", p4lRef("entry", f.famE) + " about", p4lRef("entry", later) + " related"}; !reflect.DeepEqual(links, want) {
		t.Errorf("[§12.4] sam's links of the person %v, want %v", links, want)
	}
	wantFrom := []string{p4lRef("entry", f.famE) + " about", p4lRef("entry", f.privE) + " about"}
	sort.Strings(wantFrom)
	if !reflect.DeepEqual(from, wantFrom) {
		t.Errorf("[§12.4] sam's linked_from of the person %v, want %v", from, wantFrom)
	}
	if links, from := p4lLinks(t, r, e.alex, p4lRef("entry", f.famE)); !reflect.DeepEqual(links, []string{ent + " about", p4lRef("event", f.archEv) + " related"}) || !reflect.DeepEqual(from, []string{ent + " about"}) {
		t.Errorf("[§12.4] alex's links of the family entry %v from %v", links, from)
	}
	// A family-only key of sam's sees what the family sees.
	famKey := e.mintMCP(r.tok, "family key", map[string]any{"scopes": []string{"read"}, "allowed_visibilities": []string{"family"}})
	if _, from := p4lLinks(t, r, famKey, ent); !reflect.DeepEqual(from, []string{p4lRef("entry", f.famE) + " about"}) {
		t.Errorf("[§12.4][rule 31] a family-only key's linked_from %v", from)
	}
	if links, _ := p4lLinks(t, r, e.alex, p4lRef("media", f.photoMedia)); len(links) != 0 {
		t.Errorf("[§12.4] media links %v, want none", links)
	}
	if diff := r.assertLiveEqualsRebuilt("P4 links"); diff != 0 {
		t.Errorf("live != rebuilt after links (%d rows)", diff)
	}
}

// TestInvP4LinkAudienceRule: rule 31, third point, on every path a link takes.
func TestInvP4LinkAudienceRule(t *testing.T) {
	f := p4lSetup(t)
	r, e := f.r, f.e

	// Plant an unknown field on the person: every rewrite keeps it (rule 4).
	invStoreEditJSON(t, filepath.Join(r.archDir(), "entities.json"), func(m map[string]any) {
		for _, x := range m["entities"].([]any) {
			if rec := x.(map[string]any); rec["id"] == f.archEnt {
				rec["x_future"] = map[string]any{"keep": []any{"me"}}
			}
		}
	})
	r.reconcile()

	refused := func(what string, code int, body string, mcode int, mbody string) {
		t.Helper()
		if code != 400 || code != mcode || body != mbody || !invPrivExactError(body, "validation error: unknown record reference") {
			t.Errorf("[§12.4][rule 31] %s -> %d %s; to a missing record -> %d %s; want the same 400", what, code, body, mcode, mbody)
		}
	}
	entLinks := "/api/v1/archives/family/entities/" + f.archEnt + "/links"
	evLinks := "/api/v1/archives/family/shared-events/" + f.archEv + "/links"
	narrower := []struct{ what, ref, missing string }{
		{"a private entry", p4lRef("entry", f.privE), p4lRef("entry", p4lMissingID)},
		{"a time-locked entry", p4lRef("entry", f.lockedE), p4lRef("entry", p4lMissingID)},
		{"a soft-deleted entry", p4lRef("entry", f.delE), p4lRef("entry", p4lMissingID)},
		{"a private person", p4lRef("entity", f.privEnt), p4lRef("entity", p4lMissingID)},
		{"a private event", p4lRef("event", f.privEv), p4lRef("event", p4lMissingID)},
		{"another archive's entry", p4lRef("entry", f.otherE), p4lRef("entry", p4lMissingID)},
		{"media", p4lRef("media", f.photoMedia), p4lRef("media", p4lMissingID)},
	}
	for _, path := range []string{entLinks, evLinks} {
		for _, n := range narrower {
			code, body := p4lRaw(t, r, r.tok, "POST", path, map[string]any{"ref": n.ref, "relation": "about"})
			mcode, mbody := p4lRaw(t, r, r.tok, "POST", path, map[string]any{"ref": n.missing, "relation": "about"})
			refused("archive-wide record linking to "+n.what+" via "+path, code, body, mcode, mbody)
		}
	}
	self, _ := p4lRaw(t, r, r.tok, "POST", entLinks, map[string]any{"ref": p4lRef("entity", f.archEnt)})
	if self != 400 {
		t.Errorf("[§12.4] a person linking to itself -> %d, want 400", self)
	}
	// A family entry's revision follows the same rule (sibling path).
	for _, n := range narrower[:5] {
		code, body := p4lRaw(t, r, r.tok, "PATCH", "/api/v1/archives/family/entries/"+f.famE, map[string]any{"expected_revision": 1, "links": []any{map[string]any{"ref": n.ref}}})
		mcode, mbody := p4lRaw(t, r, r.tok, "PATCH", "/api/v1/archives/family/entries/"+f.famE, map[string]any{"expected_revision": 1, "links": []any{map[string]any{"ref": n.missing}}})
		refused("family entry revision linking to "+n.what, code, body, mcode, mbody)
	}
	// A private person may point at what its owner sees.
	if code, res := r.do("POST", "/entities/"+f.privEnt+"/links", map[string]any{"ref": p4lRef("entry", f.privE)}); code != 201 {
		t.Errorf("[§12.4] sam's private person linking to sam's private entry -> %d %v", code, res)
	}
	// Someone else's private person answers as missing.
	hc, hb := p4lRaw(t, r, e.alex, "POST", "/api/v1/archives/family/entities/"+f.privEnt+"/links", map[string]any{"ref": "cypherlog:project:1"})
	mc, mb := p4lRaw(t, r, e.alex, "POST", "/api/v1/archives/family/entities/"+p4lMissingID+"/links", map[string]any{"ref": "cypherlog:project:1"})
	if hc != 404 || hc != mc || hb != mb {
		t.Errorf("[§12.4][rule 31] alex linking on sam's private person -> %d %s; on a missing one -> %d %s", hc, hb, mc, mb)
	}
	// A reader can't link.
	if code, _ := p4lRaw(t, r, e.rita, "POST", entLinks, map[string]any{"ref": "cypherlog:project:1"}); code != 403 {
		t.Errorf("[§12.4] a reader adding a link -> %d, want 403", code)
	}

	// Adding is idempotent, relations are checked, removing works once.
	if code, res := r.do("POST", "/entities/"+f.archEnt+"/links", map[string]any{"ref": p4lRef("entry", f.famE), "relation": " about "}); code != 201 || res["relation"] != "about" {
		t.Errorf("[§12.4] add link -> %d %v", code, res)
	}
	if code, res := r.do("POST", "/entities/"+f.archEnt+"/links", map[string]any{"ref": p4lRef("entry", f.famE), "relation": "about"}); code != 200 {
		t.Errorf("[§12.4] adding the same link again -> %d %v, want 200", code, res)
	}
	if code, _ := r.do("POST", "/entities/"+f.archEnt+"/links", map[string]any{"ref": "cypherlog:project:1", "relation": strings.Repeat("x", 65)}); code != 400 {
		t.Errorf("[§12.4] a 65-character relation -> %d, want 400", code)
	}
	if code, _ := r.do("POST", "/entities/"+f.archEnt+"/links", map[string]any{"ref": "cypherlog:project:1", "relation": "a\nb"}); code != 400 {
		t.Errorf("[§12.4] a relation with a control character -> %d, want 400", code)
	}
	code, res := r.do("POST", "/entities/"+f.archEnt+"/links", map[string]any{"ref": "fiatlife:budget:9"})
	r.mustOK("add other-app link", code, res, 201)
	del := "/entities/" + f.archEnt + "/links?" + url.Values{"ref": {"fiatlife:budget:9"}}.Encode()
	if code, res := r.do("DELETE", del, nil); code != 204 {
		t.Errorf("[§12.4] remove link -> %d %v", code, res)
	}
	if code, _ := r.do("DELETE", del, nil); code != 404 {
		t.Errorf("[§12.4] removing it again -> %d, want 404", code)
	}
	if n := r.count(`SELECT COUNT(*) FROM record_links WHERE from_entity_id = ? AND to_ref = 'fiatlife:budget:9'`, f.archEnt); n != 0 {
		t.Errorf("[§12.4] removed link still indexed (%d)", n)
	}
	// Events take links too.
	if code, res := r.do("POST", "/shared-events/"+f.archEv+"/links", map[string]any{"ref": p4lRef("entity", f.archEnt), "relation": "about"}); code != 201 {
		t.Errorf("[§12.4] event link -> %d %v", code, res)
	}
	// Edits to the person keep the unknown field too.
	if code, res := r.do("PATCH", "/entities/"+f.archEnt, map[string]any{"notes": "Worked at the mill"}); code != 200 || res["notes"] != "Worked at the mill" {
		t.Errorf("[§12.4] edit person notes -> %d %v", code, res)
	}
	raw, _ := os.ReadFile(filepath.Join(r.archDir(), "entities.json"))
	var file struct {
		Entities []map[string]any `json:"entities"`
	}
	_ = json.Unmarshal(raw, &file)
	for _, rec := range file.Entities {
		if rec["id"] != f.archEnt {
			continue
		}
		if !reflect.DeepEqual(rec["x_future"], map[string]any{"keep": []any{"me"}}) {
			t.Errorf("[§12.4][rule 4] an unknown field on the person was lost: %v", rec)
		}
		links, _ := rec["links"].([]any)
		if len(links) != 1 || links[0].(map[string]any)["ref"] != p4lRef("entry", f.famE) {
			t.Errorf("[§12.4] the person's links on disk %v", links)
		}
	}
	if diff := r.assertLiveEqualsRebuilt("P4 link audience"); diff != 0 {
		t.Errorf("live != rebuilt after link routes (%d rows)", diff)
	}
}

// TestInvP4ProposalsChangeNothingUntilApproved: rule 31, last point.
func TestInvP4ProposalsChangeNothingUntilApproved(t *testing.T) {
	f := p4lSetup(t)
	r, e := f.r, f.e
	hermes := p4AgentToken(t, r, "Hermes")
	famKey := e.mintMCP(r.tok, "Family agent", map[string]any{"scopes": []string{"read", "draft"}, "allowed_visibilities": []string{"family"}})

	snapshot := func() string {
		raw, _ := os.ReadFile(filepath.Join(r.archDir(), "entities.json"))
		var rev int
		_ = r.db.QueryRow(`SELECT current_revision FROM entries WHERE id = ?`, f.famE).Scan(&rev)
		return fmt.Sprintf("%s|%d|%d", raw, rev, r.count(`SELECT COUNT(*) FROM record_links`))
	}
	before := snapshot()

	// Direct writes are refused to an agent's key.
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/entities/" + f.archEnt + "/links", map[string]any{"ref": "cypherlog:project:1"}},
		{"DELETE", "/entities/" + f.archEnt + "/links?ref=cypherlog%3Aproject%3A1", nil},
		{"POST", "/shared-events/" + f.archEv + "/links", map[string]any{"ref": "cypherlog:project:1"}},
		{"PATCH", "/entities/" + f.archEnt, map[string]any{"name": "Hijacked"}},
		{"PATCH", "/shared-events/" + f.archEv, map[string]any{"title": "Hijacked"}},
	} {
		if code, res := r.doAs(hermes, c.method, c.path, c.body); code != 403 {
			t.Errorf("[rule 31] a draft key %s %s -> %d %v, want 403", c.method, c.path, code, res)
		}
	}

	propose := func(tok string, body map[string]any) (int, map[string]any) {
		t.Helper()
		body["note"] = "From the letter"
		return r.doAs(tok, "POST", "/drafts", body)
	}
	ids := map[string]string{}
	for name, body := range map[string]map[string]any{
		"edit person":   {"record_type": "entity", "target_id": f.archEnt, "content": map[string]any{"name": "Arthur Doyle", "notes": "Mill worker"}},
		"edit event":    {"record_type": "shared_event", "target_id": f.archEv, "content": map[string]any{"title": "Moon landing night"}},
		"bad event":     {"record_type": "shared_event", "target_id": f.archEv, "content": map[string]any{"date_sort": "2030-01-01"}},
		"link person":   {"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entity", f.archEnt), "to_ref": p4lRef("entry", f.famE), "relation": "about"}},
		"link entry":    {"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entry", f.famE), "to_ref": p4lRef("event", f.archEv)}},
		"unlink absent": {"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entity", f.archEnt), "to_ref": "cypherlog:project:404", "remove": true}},
		"late narrow":   {"record_type": "link", "content": map[string]any{"from_ref": p4lRef("event", f.archEv), "to_ref": p4lRef("entry", f.untitledE)}},
	} {
		code, res := propose(hermes, body)
		if code != 201 {
			t.Fatalf("[§12.4] Hermes proposing %s -> %d %v", name, code, res)
		}
		ids[name] = res["id"].(string)
	}
	if after := snapshot(); after != before {
		t.Errorf("[rule 31] proposals changed the archive before approval")
	}

	// Proposals about hidden records answer as missing ones.
	for _, c := range []struct {
		what         string
		hidden, miss map[string]any
		want         int
	}{
		{"edit alex's private person",
			map[string]any{"record_type": "entity", "target_id": f.alexPrivEnt, "content": map[string]any{"name": "x"}},
			map[string]any{"record_type": "entity", "target_id": p4lMissingID, "content": map[string]any{"name": "x"}}, 404},
		{"link from alex's private entry",
			map[string]any{"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entry", f.alexPriv), "to_ref": "cypherlog:project:1"}},
			map[string]any{"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entry", p4lMissingID), "to_ref": "cypherlog:project:1"}}, 400},
		{"link from the person to sam's private entry",
			map[string]any{"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entity", f.archEnt), "to_ref": p4lRef("entry", f.privE)}},
			map[string]any{"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entity", f.archEnt), "to_ref": p4lRef("entry", p4lMissingID)}}, 400},
	} {
		hc, hb := p4lRaw(t, r, hermes, "POST", "/api/v1/archives/family/drafts", c.hidden)
		mc, mb := p4lRaw(t, r, hermes, "POST", "/api/v1/archives/family/drafts", c.miss)
		if hc != c.want || hc != mc || hb != mb {
			t.Errorf("[§12.4][rule 31] proposing to %s -> %d %s; for a missing record -> %d %s; want the same %d", c.what, hc, hb, mc, mb, c.want)
		}
	}
	// A family-only key can't propose from a private record, but can from an archive-wide one.
	hc, hb := p4lRaw(t, r, famKey, "POST", "/api/v1/archives/family/drafts", map[string]any{"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entry", f.privE), "to_ref": "cypherlog:project:1"}})
	mc, mb := p4lRaw(t, r, famKey, "POST", "/api/v1/archives/family/drafts", map[string]any{"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entry", p4lMissingID), "to_ref": "cypherlog:project:1"}})
	if hc != 400 || hb != mb || mc != 400 {
		t.Errorf("[§12.4] a family-only key proposing from a private entry -> %d %s; from a missing one -> %d %s", hc, hb, mc, mb)
	}
	if code, res := propose(famKey, map[string]any{"record_type": "link", "content": map[string]any{"from_ref": p4lRef("entity", f.archEnt), "to_ref": "cypherlog:project:2"}}); code != 201 {
		t.Errorf("[§12.4] a family-only key proposing from an archive-wide person -> %d %v", code, res)
	}
	// Fields PATCH doesn't accept are refused when proposed.
	if code, _ := propose(hermes, map[string]any{"record_type": "entity", "target_id": f.archEnt, "content": map[string]any{"external_id": "gedcom:I1"}}); code != 400 {
		t.Errorf("[§12.4] proposing an external_id change -> %d, want 400", code)
	}
	if code, _ := propose(hermes, map[string]any{"record_type": "invoice", "content": map[string]any{}}); code != 400 {
		t.Errorf("[§12.1] an unknown record_type -> %d, want 400", code)
	}

	// The target narrows between proposal and approval: Approve refuses and keeps the draft.
	code, res := r.do("PATCH", "/entries/"+f.untitledE, map[string]any{"expected_revision": 1, "visibility": "private"})
	r.mustOK("narrow untitledE", code, res, 200)
	if code, _ := r.do("POST", "/drafts/"+ids["late narrow"]+"/done", nil); code != 400 {
		t.Errorf("[§12.4][rule 31] approving a link to an entry that became private -> %d, want 400", code)
	}
	if code, _ := r.do("POST", "/drafts/"+ids["bad event"]+"/done", nil); code != 400 {
		t.Errorf("[§12.4] approving an event date outside its range -> %d, want 400", code)
	}
	if r.count(`SELECT COUNT(*) FROM drafts WHERE id IN (?, ?)`, ids["late narrow"], ids["bad event"]) != 2 {
		t.Errorf("[§12.4] a refused approve dropped its draft")
	}

	// Approving each one writes exactly what was proposed.
	for _, name := range []string{"edit person", "edit event", "link person", "link entry", "unlink absent"} {
		if code, res := r.do("POST", "/drafts/"+ids[name]+"/done", nil); code != 200 {
			t.Errorf("[§12.4] approve %s -> %d %v", name, code, res)
		}
		if r.count(`SELECT COUNT(*) FROM drafts WHERE id = ?`, ids[name]) != 0 {
			t.Errorf("[§12.4] approved %s still waiting", name)
		}
	}
	var name, notes, title string
	_ = r.db.QueryRow(`SELECT name, COALESCE(notes, '') FROM entities WHERE id = ?`, f.archEnt).Scan(&name, &notes)
	_ = r.db.QueryRow(`SELECT title FROM shared_events WHERE id = ?`, f.archEv).Scan(&title)
	if name != "Arthur Doyle" || notes != "Mill worker" || title != "Moon landing night" {
		t.Errorf("[§12.4] after approval: person %q %q, event %q", name, notes, title)
	}
	links, _ := p4lLinks(t, r, r.tok, p4lRef("entity", f.archEnt))
	if !reflect.DeepEqual(links, []string{p4lRef("entry", f.famE) + " about"}) {
		t.Errorf("[§12.4] the person's links after approval %v", links)
	}
	var rev int
	var by string
	_ = r.db.QueryRow(`SELECT e.current_revision, COALESCE(rv.drafted_by, '') FROM entries e JOIN entry_revisions rv ON rv.entry_id = e.id AND rv.version = e.current_revision WHERE e.id = ?`, f.famE).Scan(&rev, &by)
	if rev != 2 || by != "agent:Hermes" {
		t.Errorf("[§12.4] the entry link approved as revision %d drafted by %q, want 2 by agent:Hermes", rev, by)
	}
	if links, _ := p4lLinks(t, r, r.tok, p4lRef("entry", f.famE)); !reflect.DeepEqual(links, []string{p4lRef("event", f.archEv) + " related"}) {
		t.Errorf("[§12.4] the entry's links after approval %v", links)
	}
	if diff := r.assertLiveEqualsRebuilt("P4 proposals"); diff != 0 {
		t.Errorf("live != rebuilt after approving proposals (%d rows)", diff)
	}
}

// TestInvP4MCPCardAndLinkTools: get_card and list_links are their routes.
func TestInvP4MCPCardAndLinkTools(t *testing.T) {
	f := p4lSetup(t)
	r, e := f.r, f.e
	code, res := r.do("POST", "/entities/"+f.archEnt+"/links", map[string]any{"ref": p4lRef("entry", f.famE), "relation": "about"})
	r.mustOK("link", code, res, 201)
	famKey := e.mintMCP(r.tok, "family reader", map[string]any{"scopes": []string{"read", "draft"}, "allowed_visibilities": []string{"family"}})
	s := e.mcpConnect(famKey)

	refs := []any{p4lRef("entry", f.famE), p4lRef("entry", f.privE), p4lRef("entity", f.archEnt)}
	isErr, text := invP3Call(t, s, "get_card", map[string]any{"refs": refs})
	if isErr {
		t.Fatalf("[§12.4] get_card -> %s", text)
	}
	got := invP3Data(t, "get_card", text)
	_, body := p4lRaw(t, r, famKey, "POST", "/api/v1/cards", map[string]any{"refs": refs})
	var want any
	_ = json.Unmarshal([]byte(body), &want)
	if !reflect.DeepEqual(got, want) || strings.Contains(text, "SECRETP4L") {
		t.Errorf("[§12.4] get_card %v; the route answers %v", got, want)
	}

	isErr, text = invP3Call(t, s, "list_links", map[string]any{"ref": p4lRef("entity", f.archEnt)})
	if isErr {
		t.Fatalf("[§12.4] list_links -> %s", text)
	}
	got = invP3Data(t, "list_links", text)
	_, body = p4lRaw(t, r, famKey, "GET", p4lLinksPath(p4lRef("entity", f.archEnt)), nil)
	_ = json.Unmarshal([]byte(body), &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("[§12.4] list_links %v; the route answers %v", got, want)
	}
	hidErr, hidText := invP3Call(t, s, "list_links", map[string]any{"ref": p4lRef("entry", f.privE)})
	misErr, misText := invP3Call(t, s, "list_links", map[string]any{"ref": p4lRef("entry", p4lMissingID)})
	if !hidErr || hidErr != misErr || hidText != misText {
		t.Errorf("[§12.4][rule 31] list_links on a hidden entry %v %s; on a missing one %v %s", hidErr, hidText, misErr, misText)
	}

	// create_draft takes a target, so an agent can propose an edit.
	isErr, text = invP3Call(t, s, "create_draft", map[string]any{"archive": "family", "record_type": "entity", "target_id": f.archEnt, "content": map[string]any{"notes": "From the census"}, "note": "Census 1940"})
	if isErr || r.count(`SELECT COUNT(*) FROM drafts WHERE record_type = 'entity' AND target_id = ?`, f.archEnt) != 1 {
		t.Errorf("[§12.4] create_draft of an edit -> %v %s", isErr, text)
	}
}
