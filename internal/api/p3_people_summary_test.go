package api

// SCHEMA §11.6: a person's colour, an entry's owner and author as people, the
// owners filter, and the counts summary (THEME_API_PROPOSALS findings 21, 22, 24).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func p36Send(e *invP3Env, tok, method, path string, body any) (int, map[string]any, []byte) {
	e.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	res := e.send(method, "/api/v1/archives/family"+path, tok, map[string]string{"Content-Type": "application/json"}, b)
	var m map[string]any
	_ = json.Unmarshal(res.body, &m)
	return res.code, m, res.body
}

func p36People(e *invP3Env, tok string) map[string]map[string]any {
	e.t.Helper()
	code, body := viewGet(e, tok, "/view/people")
	if code != 200 {
		e.t.Fatalf("view/people -> %d %s", code, body)
	}
	viewSchema(e.t, "ops/people/result", body)
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	out := map[string]map[string]any{}
	for _, it := range invPrivList(m, "people") {
		p := it.(map[string]any)
		out[p["id"].(string)] = p
	}
	return out
}

// p36DiskEntity returns the raw entity object with id from the given entities.json.
func p36DiskEntity(t *testing.T, path, id string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("%s is not JSON: %v", path, err)
	}
	for _, it := range f["entities"].([]any) {
		if m := it.(map[string]any); m["id"] == id {
			return m
		}
	}
	t.Fatalf("entity %s not in %s", id, path)
	return nil
}

// p36EditDiskEntity rewrites one entity in entities.json with fn, as an import or a hand edit would.
func p36EditDiskEntity(t *testing.T, path, id string, fn func(map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range f["entities"].([]any) {
		if m := it.(map[string]any); m["id"] == id {
			fn(m)
			found = true
		}
	}
	if !found {
		t.Fatalf("entity %s not in %s", id, path)
	}
	out, _ := json.MarshalIndent(f, "", "  ")
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestP36PersonColour(t *testing.T) {
	e := invP3Setup(t, false)
	sam := e.r.tok
	archFile := filepath.Join(e.r.archDir(), "entities.json")

	// Create with a colour: stored lowercase on disk and in the view.
	code, m, body := p36Send(e, sam, "POST", "/entities", map[string]any{"kind": "person", "name": "Coloured", "color": "#0E7490"})
	if code != 201 {
		t.Fatalf("[§11.6] create with color -> %d %s", code, body)
	}
	col := m["id"].(string)
	if got := p36DiskEntity(t, archFile, col)["color"]; got != "#0e7490" {
		t.Errorf("[§11.6] disk color = %v, want #0e7490", got)
	}
	plain := viewEntity(e, sam, "Plain", "archive")
	people := p36People(e, sam)
	if got := people[col]["color"]; got != "#0e7490" {
		t.Errorf("[§11.6] Person.color = %v, want #0e7490", got)
	}
	if v, ok := people[plain]["color"]; !ok || v != nil {
		t.Errorf("[§11.6] Person.color for a person without one = %v (present %v), want null", v, ok)
	}

	// Bad colours are refused before anything is written.
	before, _ := os.ReadFile(archFile)
	for _, bad := range []any{"teal", "#0e749", "#0e74900", "0e7490", "#gg7490", 12, map[string]any{"r": 1}} {
		if code, _, body := p36Send(e, sam, "POST", "/entities", map[string]any{"kind": "person", "name": "Bad", "color": bad}); code != 400 {
			t.Errorf("[§11.6] create with color %v -> %d %s, want 400", bad, code, body)
		}
		if code, _, body := p36Send(e, sam, "PATCH", "/entities/"+plain, map[string]any{"color": bad}); code != 400 {
			t.Errorf("[§11.6] PATCH color %v -> %d %s, want 400", bad, code, body)
		}
	}
	// SCHEMA §12.4 widened PATCH to name, short_name, birth, death and notes;
	// anything else, or nothing, is still refused before disk.
	for _, other := range []map[string]any{{"external_id": "x:1"}, {"color": "#112233", "kind": "place"}, {}} {
		if code, _, body := p36Send(e, sam, "PATCH", "/entities/"+plain, other); code != 400 {
			t.Errorf("[§11.6][§12.4] PATCH %v -> %d %s, want 400", other, code, body)
		}
	}
	if after, _ := os.ReadFile(archFile); !bytes.Equal(before, after) {
		t.Errorf("[§11.6] a refused colour changed entities.json")
	}

	// PATCH sets and clears it; unknown fields on the entity survive.
	p36EditDiskEntity(t, archFile, plain, func(m map[string]any) { m["x_future"] = map[string]any{"keep": []any{1, "two"}} })
	e.r.restart()
	code, m, body = p36Send(e, sam, "PATCH", "/entities/"+plain, map[string]any{"color": "#A1B2C3"})
	if code != 200 || m["color"] != "#a1b2c3" || m["id"] != plain {
		t.Fatalf("[§11.6] PATCH color -> %d %s, want 200 {id, color:#a1b2c3}", code, body)
	}
	disk := p36DiskEntity(t, archFile, plain)
	if disk["color"] != "#a1b2c3" {
		t.Errorf("[§11.6] disk color after PATCH = %v", disk["color"])
	}
	if fut, _ := json.Marshal(disk["x_future"]); string(fut) != `{"keep":[1,"two"]}` {
		t.Errorf("[rule 4] unknown field after PATCH = %s", fut)
	}
	if got := p36People(e, sam)[plain]["color"]; got != "#a1b2c3" {
		t.Errorf("[§11.6] Person.color after PATCH = %v", got)
	}
	if n := e.r.assertLiveEqualsRebuilt("P36-colour-set"); n > 0 {
		t.Errorf("[rule 1] live != rebuilt after PATCH color (%d diffs)", n)
	}
	if code, m, body = p36Send(e, sam, "PATCH", "/entities/"+plain, map[string]any{"color": nil}); code != 200 || m["color"] != nil {
		t.Errorf("[§11.6] PATCH color null -> %d %s", code, body)
	}
	if v := p36People(e, sam)[plain]["color"]; v != nil {
		t.Errorf("[§11.6] Person.color after clearing = %v", v)
	}

	// Who may change it.
	if code, _, body := p36Send(e, e.alex, "PATCH", "/entities/"+plain, map[string]any{"color": "#000000"}); code != 200 {
		t.Errorf("[§11.6] contributor PATCH archive-wide entity -> %d %s, want 200", code, body)
	}
	if code, _, body := p36Send(e, e.rita, "PATCH", "/entities/"+plain, map[string]any{"color": "#111111"}); code != 403 {
		t.Errorf("[§11.6] reader PATCH -> %d %s, want 403", code, body)
	}
	samPrivate := viewEntity(e, sam, "Sam's secret friend", "private")
	if code, _, body := p36Send(e, sam, "PATCH", "/entities/"+samPrivate, map[string]any{"color": "#222222"}); code != 200 {
		t.Errorf("[§11.6] owner PATCH own private entity -> %d %s, want 200", code, body)
	}
	if got := p36DiskEntity(t, filepath.Join(e.r.archDir(), "private", "sam", "entities.json"), samPrivate)["color"]; got != "#222222" {
		t.Errorf("[§11.6] private entity disk color = %v", got)
	}
	code1, _, hidden := p36Send(e, e.alex, "PATCH", "/entities/"+samPrivate, map[string]any{"color": "#333333"})
	code2, _, missing := p36Send(e, e.alex, "PATCH", "/entities/"+invPrivNewUUID(), map[string]any{"color": "#333333"})
	if code1 != 404 || code2 != 404 || !bytes.Equal(hidden, missing) {
		t.Errorf("[rule 8] PATCH someone else's private entity -> %d %s; missing -> %d %s; want identical 404s", code1, hidden, code2, missing)
	}
	if n := e.r.assertLiveEqualsRebuilt("P36-colour-final"); n > 0 {
		t.Errorf("[rule 1] live != rebuilt (%d diffs)", n)
	}
}

func TestP36ReindexKeepsAnOddColourOnDisk(t *testing.T) {
	e := invP3Setup(t, false)
	sam := e.r.tok
	archFile := filepath.Join(e.r.archDir(), "entities.json")
	upper := viewEntity(e, sam, "Upper", "archive")
	odd := viewEntity(e, sam, "Odd", "archive")
	p36EditDiskEntity(t, archFile, upper, func(m map[string]any) { m["color"] = "#ABCDEF" })
	p36EditDiskEntity(t, archFile, odd, func(m map[string]any) { m["color"] = map[string]any{"hue": 200} })
	before, _ := os.ReadFile(archFile)
	e.r.restart()
	people := p36People(e, sam)
	if got := people[upper]["color"]; got != "#abcdef" {
		t.Errorf("[§11.6] an uppercase colour on disk indexes as %v, want #abcdef", got)
	}
	if v, ok := people[odd]["color"]; !ok || v != nil {
		t.Errorf("[§11.6] a non-colour value on disk indexes as %v, want null", v)
	}
	if after, _ := os.ReadFile(archFile); !bytes.Equal(before, after) {
		t.Errorf("[rule 4] reindex rewrote entities.json")
	}
	// A later write to the same file keeps the odd value byte-for-byte.
	if code, _, body := p36Send(e, sam, "PATCH", "/entities/"+upper, map[string]any{"color": "#000001"}); code != 200 {
		t.Fatalf("PATCH -> %d %s", code, body)
	}
	if v, _ := json.Marshal(p36DiskEntity(t, archFile, odd)["color"]); string(v) != `{"hue":200}` {
		t.Errorf("[rule 4] odd colour after another entity's PATCH = %s", v)
	}
	if n := e.r.assertLiveEqualsRebuilt("P36-odd"); n > 0 {
		t.Errorf("[rule 1] live != rebuilt (%d diffs)", n)
	}
}

func TestP36OwnerAndAuthorPeopleAndOwnersFilter(t *testing.T) {
	e := invP3Setup(t, false)
	sam := e.r.tok
	archFile := filepath.Join(e.r.archDir(), "entities.json")
	samPerson := viewEntity(e, sam, "Sam Person", "archive")
	grandpa := viewEntity(e, sam, "Grandpa", "archive")
	samSecret := viewEntity(e, sam, "Secret narrator", "private")
	p36EditDiskEntity(t, archFile, samPerson, func(m map[string]any) { m["linked_username"] = "sam" })
	e.r.restart()

	byGrandpa := viewEntry(e, sam, "1969-07-20", "family", "Grandpa's memory", map[string]any{"author_entity_id": grandpa})
	// A family entry can't point at a private person, so this one is private too.
	bySecret := viewEntry(e, sam, "1970-01-01", "private", "Secret narrator's memory", map[string]any{"author_entity_id": samSecret})
	alexEntry := viewEntry(e, e.alex, "1980-05-05", "family", "Alex's memory", nil)

	find := func(tok, id string) map[string]any {
		t.Helper()
		code, body := viewGet(e, tok, "/view/entries")
		if code != 200 {
			t.Fatalf("view/entries -> %d %s", code, body)
		}
		viewSchema(t, "ops/timeline/result", body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		for _, it := range invPrivList(m, "entries") {
			if x := it.(map[string]any); x["id"] == id {
				return x
			}
		}
		t.Fatalf("entry %s not listed", id)
		return nil
	}
	owner := func(x map[string]any) map[string]any { return x["owner"].(map[string]any) }

	if got := owner(find(sam, byGrandpa))["person_id"]; got != samPerson {
		t.Errorf("[§11.6] owner.person_id = %v, want %s (linked to sam)", got, samPerson)
	}
	if got := owner(find(e.alex, byGrandpa))["person_id"]; got != samPerson {
		t.Errorf("[§11.6] owner.person_id seen by alex = %v, want %s", got, samPerson)
	}
	if v, ok := owner(find(sam, alexEntry))["person_id"]; !ok || v != nil {
		t.Errorf("[§11.6] owner.person_id for an unlinked owner = %v (present %v), want null", v, ok)
	}
	if got := find(sam, byGrandpa)["author"]; got != grandpa {
		t.Errorf("[§11.6] author = %v, want %s", got, grandpa)
	}
	if got := find(sam, bySecret)["author"]; got != samSecret {
		t.Errorf("[§11.6] author for the owner of a private author = %v, want %s", got, samSecret)
	}
	if v, ok := find(sam, alexEntry)["author"]; !ok || v != nil {
		t.Errorf("[§11.6] author when none is set = %v, want null", v)
	}
	// The full Entry carries the same fields.
	code, body := viewGet(e, e.alex, "/view/entries/"+byGrandpa)
	if code != 200 {
		t.Fatalf("view/entries/{id} -> %d %s", code, body)
	}
	viewSchema(t, "Entry", body)
	var ent map[string]any
	_ = json.Unmarshal(body, &ent)
	if ent["author"] != grandpa || owner(ent)["person_id"] != samPerson {
		t.Errorf("[§11.6] Entry author %v owner.person_id %v", ent["author"], owner(ent)["person_id"])
	}

	// A private person linked to sam is seen only by sam, and archive-wide wins for him.
	samPrivMe := viewEntity(e, sam, "Me, privately", "private")
	p36EditDiskEntity(t, filepath.Join(e.r.archDir(), "private", "sam", "entities.json"), samPrivMe, func(m map[string]any) { m["linked_username"] = "sam" })
	e.r.restart()
	if got := owner(find(sam, byGrandpa))["person_id"]; got != samPerson {
		t.Errorf("[§11.6] with archive-wide and private links, owner.person_id = %v, want the archive-wide %s", got, samPerson)
	}

	// owners filter.
	ids := func(q string) []string { return viewIDs(viewMust(e, sam, "/view/entries?"+q)) }
	if got := ids("owners=alex"); strings.Join(got, ",") != alexEntry {
		t.Errorf("[§11.6] owners=alex -> %v, want [%s]", got, alexEntry)
	}
	if got := ids("owners=sam,alex"); len(got) != 3 {
		t.Errorf("[§11.6] owners=sam,alex -> %d entries, want 3 (sam's two and alex's one)", len(got))
	}
	if got := ids("owners=nobody"); len(got) != 0 {
		t.Errorf("[§11.6] owners=nobody -> %v, want none", got)
	}
	many := make([]string, 51)
	for i := range many {
		many[i] = fmt.Sprintf("u%d", i)
	}
	if code, body := viewGet(e, sam, "/view/entries?owners="+strings.Join(many, ",")); code != 400 || !strings.Contains(string(body), "invalid filter") {
		t.Errorf("[§11.6] 51 owners -> %d %s, want 400 invalid filter", code, body)
	}
}

func TestP36Summary(t *testing.T) {
	e := invP3Setup(t, false)
	sam := e.r.tok
	a := viewEntity(e, sam, "A Person", "archive")
	b := viewEntity(e, sam, "B Person", "archive")
	secret := viewEntity(e, sam, "Secret", "private")
	viewEntry(e, sam, "1969-07-20", "family", "one", map[string]any{"entity_ids": []string{a, b}})
	viewEntry(e, sam, "1969-12-01", "family", "two", map[string]any{"entity_ids": []string{a}})
	viewEntry(e, sam, "0950-06-01", "private", "old", map[string]any{"entity_ids": []string{secret}})
	viewEntry(e, sam, "2001-01-01", "family", "a photo", map[string]any{"type": "photo", "media": []any{invPrivPhotoMedia(invPrivNewUUID(), strings.Repeat("b", 64))}})
	viewEntry(e, sam, "2001-02-02", "private", "sam only", map[string]any{"entity_ids": []string{a}})
	viewEntry(e, e.alex, "2010-03-03", "family", "alex's", map[string]any{"entity_ids": []string{b}})

	get := func(tok, q string) map[string]any {
		t.Helper()
		code, body := viewGet(e, tok, "/view/summary"+q)
		if code != 200 {
			t.Fatalf("[§11.6] view/summary%s -> %d %s", q, code, body)
		}
		viewSchema(t, "ops/summary/result", body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		return m
	}
	js := func(v any) string { b, _ := json.Marshal(v); return string(b) }

	all := get(sam, "")
	if all["total"] != float64(6) {
		t.Errorf("[§11.6] total = %v, want 6", all["total"])
	}
	if got := js(all["years"]); got != `[{"count":1,"year":950},{"count":2,"year":1969},{"count":2,"year":2001},{"count":1,"year":2010}]` {
		t.Errorf("[§11.6] years = %s", got)
	}
	if got := js(all["types"]); got != `[{"count":5,"type":"text"},{"count":1,"type":"photo"}]` {
		t.Errorf("[§11.6] types = %s", got)
	}
	wantPeople := fmt.Sprintf(`[{"count":3,"id":"%s"},{"count":2,"id":"%s"},{"count":1,"id":"%s"}]`, a, b, secret)
	if got := js(all["people"]); got != wantPeople {
		t.Errorf("[§11.6] people = %s\nwant %s", got, wantPeople)
	}

	// Alex sees neither sam's private entry nor sam's private person.
	ax := get(e.alex, "")
	if ax["total"] != float64(4) {
		t.Errorf("[§11.6] alex total = %v, want 4", ax["total"])
	}
	if got := js(ax["people"]); strings.Contains(got, secret) || got != fmt.Sprintf(`[{"count":2,"id":"%s"},{"count":2,"id":"%s"}]`, a, b) {
		t.Errorf("[§11.6] alex people = %s", got)
	}

	// Filters match view/entries exactly.
	for _, q := range []string{"?types=photo", "?people=" + b, "?owners=alex", "?from=1969-01-01&to=1999-12-31", "?q=photo", "?scope=mine", "?scope=family&types=text"} {
		listed := len(viewIDs(viewMust(e, sam, "/view/entries"+q)))
		if got := get(sam, q)["total"]; got != float64(listed) {
			t.Errorf("[§11.6] summary%s total = %v, view/entries lists %d", q, got, listed)
		}
	}
	if got := js(get(sam, "?order=oldest&limit=1&cursor=whatever")["total"]); got != "6" {
		t.Errorf("[§11.6] order, limit and cursor should be ignored; total = %s", got)
	}
	none := get(sam, "?owners=nobody")
	if js(none) != `{"people":[],"total":0,"types":[],"years":[]}` {
		t.Errorf("[§11.6] empty summary = %s", js(none))
	}
	for _, q := range []string{"scope=everyone", "types=painting", "from=2001-13-01", "people=" + strings.Repeat("x,", 51)} {
		if code, body := viewGet(e, sam, "/view/summary?"+q); code != 400 {
			t.Errorf("[§11.6] summary?%s -> %d %s, want 400", q, code, body)
		}
	}
	if code, _ := viewGet(e, e.carol, "/view/summary"); code != 404 {
		t.Errorf("[§11.6] summary for a non-member -> %d, want 404", code)
	}
}
