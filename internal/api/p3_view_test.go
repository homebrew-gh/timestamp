package api

// View routes (SCHEMA §11.5): every answer matches docs/theme-api-v1.schema.json,
// the filters behave as specified, and `can` / `filed_by_agent` / transcript
// origin follow §2 and §11.1. Privacy is covered by the read-path and
// hidden-equals-missing sweeps (inv_priv_*), which drive these routes too.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// viewSchema validates instance against a subschema of the theme API schema
// (a $defs name like "Entry", or a pointer like "ops/timeline/result").
func viewSchema(t *testing.T, where string, instance []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "theme-api-v1.schema.json"))
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("schema is not JSON: %v", err)
	}
	var sub any
	if strings.Contains(where, "/") {
		cur := any(root)
		for _, k := range strings.Split(where, "/") {
			cur = cur.(map[string]any)[k]
		}
		sub = cur
	} else {
		sub = map[string]any{"$ref": "#/$defs/" + where}
	}
	wrapper := map[string]any{"$schema": root["$schema"], "$defs": root["$defs"], "allOf": []any{sub}}
	wb, _ := json.Marshal(wrapper)
	var s jsonschema.Schema
	if err := json.Unmarshal(wb, &s); err != nil {
		t.Fatalf("schema %s: %v", where, err)
	}
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("resolve schema %s: %v", where, err)
	}
	var inst any
	if err := json.Unmarshal(instance, &inst); err != nil {
		t.Fatalf("%s: answer is not JSON: %s", where, instance)
	}
	if err := rs.Validate(inst); err != nil {
		t.Errorf("[§11.5] answer does not match %s: %v\n%s", where, err, invPrivTrunc(string(instance)))
	}
}

func viewGet(e *invP3Env, tok, path string) (int, []byte) {
	e.t.Helper()
	res := e.send("GET", "/api/v1/archives/family"+path, tok, nil, nil)
	return res.code, res.body
}

func viewMust(e *invP3Env, tok, path string) map[string]any {
	e.t.Helper()
	code, body := viewGet(e, tok, path)
	if code != 200 {
		e.t.Fatalf("GET %s -> %d %s", path, code, body)
	}
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	return m
}

func viewIDs(m map[string]any) []string {
	var ids []string
	for _, it := range invPrivList(m, "entries") {
		ids = append(ids, it.(map[string]any)["id"].(string))
	}
	return ids
}

func viewEntry(e *invP3Env, tok, date, vis, title string, extra map[string]any) string {
	e.t.Helper()
	body := map[string]any{"type": "text", "visibility": vis, "title": title, "times": map[string]any{"date_about": map[string]any{"date_sort": date}}}
	for k, v := range extra {
		body[k] = v
	}
	b, _ := json.Marshal(invStoreEntry(body))
	res := e.send("POST", "/api/v1/archives/family/entries", tok, map[string]string{"Content-Type": "application/json"}, b)
	if res.code != 201 {
		e.t.Fatalf("create %q -> %s", title, res)
	}
	var m map[string]any
	_ = json.Unmarshal(res.body, &m)
	return m["id"].(string)
}

func viewEntity(e *invP3Env, tok, name, vis string) string {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"kind": "person", "name": name, "visibility": vis, "birth": map[string]any{"date_sort": "1931-01-01", "date_start": "1931-01-01", "date_end": "1931-12-31", "precision": "year"}})
	res := e.send("POST", "/api/v1/archives/family/entities", tok, map[string]string{"Content-Type": "application/json"}, b)
	if res.code != 201 && res.code != 200 {
		e.t.Fatalf("create entity %q -> %s", name, res)
	}
	var m map[string]any
	_ = json.Unmarshal(res.body, &m)
	return m["id"].(string)
}

func TestViewRoutesMatchTheThemeSchema(t *testing.T) {
	e := invP3Setup(t, false)
	sam := e.r.tok
	arthur := viewEntity(e, sam, "Arthur", "archive")
	viewEntry(e, sam, "1969-07-20", "family", "Landing", map[string]any{"entity_ids": []string{arthur}, "caption": "Watching at the neighbors'", "tags": []string{"apollo"}})
	viewEntry(e, sam, "1969-07-20", "private", "Private note", nil)
	audioID, _ := e.audioEntry("[view]", sam, "family", "VIEWAUDIO", map[string]any{"transcript": map[string]any{"text": "hello there", "source": "test/agent"}})
	_ = audioID

	_, body := viewGet(e, sam, "/view/entries")
	viewSchema(t, "ops/timeline/result", body)
	_, body = viewGet(e, sam, "/view/entries/"+audioID)
	viewSchema(t, "Entry", body)
	_, body = viewGet(e, sam, "/view/days/1969-07-20")
	viewSchema(t, "ops/day/result", body)
	_, body = viewGet(e, sam, "/view/calendar/1969")
	viewSchema(t, "ops/calendar/result", body)
	_, body = viewGet(e, sam, "/view/people")
	viewSchema(t, "ops/people/result", body)

	// capabilities: the shell adds ops and events.
	var caps map[string]any
	_, body = viewGet(e, sam, "/view/capabilities")
	_ = json.Unmarshal(body, &caps)
	caps["ops"], caps["events"] = []string{}, []string{}
	cb, _ := json.Marshal(caps)
	viewSchema(t, "ops/capabilities/result", cb)

	// Every entry in a list and every entry detail validates too.
	for _, id := range viewIDs(viewMust(e, sam, "/view/entries")) {
		_, b := viewGet(e, sam, "/view/entries/"+id)
		viewSchema(t, "Entry", b)
	}
	// Coverage guard: the fixtures exercise media, people and tags.
	day := viewMust(e, sam, "/view/days/1969-07-20")
	if len(invPrivList(day, "entries")) != 2 {
		t.Fatalf("day has %d entries, want 2", len(invPrivList(day, "entries")))
	}
	found := false
	for _, it := range invPrivList(day, "entries") {
		m := it.(map[string]any)
		if m["title"] == "Landing" {
			found = true
			if p := m["people"].([]any); len(p) != 1 || p[0] != arthur {
				t.Errorf("summary people = %v, want [%s]", p, arthur)
			}
			if m["excerpt"] != "Watching at the neighbors'" {
				t.Errorf("excerpt = %v, want the caption", m["excerpt"])
			}
		}
	}
	if !found {
		t.Fatalf("coverage guard: Landing not on its day")
	}
}

func TestViewEntriesFilters(t *testing.T) {
	e := invP3Setup(t, false)
	sam := e.r.tok
	a := viewEntity(e, sam, "A Person", "archive")
	b := viewEntity(e, sam, "B Person", "archive")
	c := viewEntity(e, sam, "C Person", "archive")
	withA := viewEntry(e, sam, "2001-01-01", "family", "with a", map[string]any{"entity_ids": []string{a}})
	withB := viewEntry(e, sam, "2001-01-02", "family", "with b", map[string]any{"entity_ids": []string{b}})
	withAB := viewEntry(e, sam, "2001-01-03", "family", "with a and b", map[string]any{"entity_ids": []string{a, b}})
	viewEntry(e, sam, "2001-01-04", "family", "with c", map[string]any{"entity_ids": []string{c}})
	photo := viewEntry(e, sam, "2001-01-05", "family", "a photo", map[string]any{"type": "photo", "media": []any{invPrivPhotoMedia(invPrivNewUUID(), strings.Repeat("a", 64))}})
	for i := 0; i < 6; i++ {
		viewEntry(e, sam, "2001-02-01", "family", fmt.Sprintf("tie %d", i), nil)
	}

	sorted := func(ids []string) string {
		s := append([]string{}, ids...)
		sort.Strings(s)
		return strings.Join(s, ",")
	}
	got := viewIDs(viewMust(e, sam, "/view/entries?people="+a+","+b))
	if sorted(got) != sorted([]string{withA, withB, withAB}) {
		t.Errorf("people=a,b -> %v, want any-of [%s %s %s] once each", got, withA, withB, withAB)
	}
	got = viewIDs(viewMust(e, sam, "/view/entries?types=photo"))
	if strings.Join(got, ",") != photo {
		t.Errorf("types=photo -> %v, want [%s]", got, photo)
	}
	if n := len(viewIDs(viewMust(e, sam, "/view/entries?types=photo,text"))); n != 11 {
		t.Errorf("types=photo,text -> %d entries, want 11", n)
	}
	if n := len(viewIDs(viewMust(e, sam, "/view/entries?q=photo"))); n != 1 {
		t.Errorf("q=photo -> %d entries, want 1", n)
	}

	// order=oldest pages to exactly the reverse of newest.
	newest := viewIDs(viewMust(e, sam, "/view/entries"))
	var oldest []string
	cursor := ""
	for i := 0; i < 20; i++ {
		path := "/view/entries?order=oldest&limit=3"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		m := viewMust(e, sam, path)
		oldest = append(oldest, viewIDs(m)...)
		nc, _ := m["next_cursor"].(string)
		if nc == "" {
			break
		}
		cursor = nc
	}
	for i, j := 0, len(oldest)-1; i < j; i, j = i+1, j-1 {
		oldest[i], oldest[j] = oldest[j], oldest[i]
	}
	if len(newest) != 11 || strings.Join(oldest, ",") != strings.Join(newest, ",") {
		t.Errorf("order=oldest paged (reversed) %v\nwant newest %v", oldest, newest)
	}

	for _, q := range []string{"scope=everyone", "order=random", "types=painting", "from=2001-13-01", "limit=0", "cursor=bad!"} {
		code, body := viewGet(e, sam, "/view/entries?"+q)
		if code != 400 {
			t.Errorf("%s -> %d %s, want 400", q, code, body)
		}
	}
	if code, _ := viewGet(e, sam, "/view/days/not-a-date"); code != 400 {
		t.Errorf("view/days/not-a-date -> %d, want 400", code)
	}
}

func TestViewEntryCanFiledByAgentAndTranscriptOrigin(t *testing.T) {
	e := invP3Setup(t, false)
	sam := e.r.tok
	fam := viewEntry(e, sam, "2002-02-02", "family", "family text", nil)
	priv := viewEntry(e, sam, "2002-02-03", "private", "private text", nil)
	audio, media := e.audioEntry("[view]", sam, "family", "VIEWCAN", map[string]any{"transcript": map[string]any{"text": "agent words here", "source": "hermes/whisper"}})

	can := func(tok, id string) map[string]any {
		return viewMust(e, tok, "/view/entries/"+id)["can"].(map[string]any)
	}
	want := func(who, id string, got map[string]any, edit, share, del, corr bool) {
		t.Helper()
		w := map[string]any{"edit": edit, "share": share, "delete": del, "correct_transcript": corr}
		for k, v := range w {
			if got[k] != v {
				t.Errorf("%s %s can.%s = %v, want %v", who, id, k, got[k], v)
			}
		}
	}
	want("sam", "family text", can(sam, fam), true, false, true, false)
	want("sam", "private text", can(sam, priv), true, true, true, false)
	want("sam", "audio", can(sam, audio), true, false, true, true)
	want("alex (contributor)", "audio", can(e.alex, audio), false, false, false, true)
	want("rita (reader)", "audio", can(e.rita, audio), false, false, false, false)
	readKey := e.mintMCP(sam, "ViewReader", map[string]any{"scopes": []string{"read"}, "allowed_visibilities": []string{"family"}})
	want("a read-only key", "audio", can(readKey, audio), false, false, false, false)

	capsCan := func(tok string) map[string]any { return viewMust(e, tok, "/view/capabilities")["can"].(map[string]any) }
	if c := capsCan(e.alex); c["record"] != true || c["new"] != true {
		t.Errorf("contributor capabilities.can = %v, want record and new", c)
	}
	if c := capsCan(e.rita); c["record"] != false || c["new"] != false || c["correct_transcript"] != false {
		t.Errorf("reader capabilities.can = %v, want nothing", c)
	}

	// Transcript origin: supplied, then corrected by a person.
	origin := func() any {
		ms := viewMust(e, sam, "/view/entries/"+audio)["media"].([]any)
		return ms[0].(map[string]any)["transcript"].(map[string]any)["origin"]
	}
	if o := origin(); o != "supplied" {
		t.Errorf("supplied transcript origin = %v, want supplied", o)
	}
	b, _ := json.Marshal(map[string]any{"expected_revision": 1, "transcript_corrections": map[string]string{media: "corrected words here"}})
	if res := e.send("PATCH", "/api/v1/archives/family/entries/"+audio, sam, map[string]string{"Content-Type": "application/json"}, b); res.code != 200 {
		t.Fatalf("correct transcript -> %s", res)
	}
	if o := origin(); o != "corrected" {
		t.Errorf("corrected transcript origin = %v, want corrected", o)
	}

	// An entry filed by sam's capture key is filed_by_agent for sam only.
	capKey := e.mustCapture(sam, "Hermes", []string{"family"})
	filed := e.postEntry(capKey, invStoreEntry(map[string]any{"type": "text", "visibility": "family", "title": "AGENTFILED"}))
	if filed.code != 201 {
		t.Fatalf("capture filing -> %s", filed)
	}
	var fm map[string]any
	_ = json.Unmarshal(filed.body, &fm)
	fid := fm["id"].(string)
	if v := viewMust(e, sam, "/view/entries/"+fid)["filed_by_agent"]; v != true {
		t.Errorf("owner sees filed_by_agent = %v, want true", v)
	}
	if v := viewMust(e, e.alex, "/view/entries/"+fid)["filed_by_agent"]; v != false {
		t.Errorf("alex sees filed_by_agent = %v, want false (§2: only the owner sees drafted_by)", v)
	}
	if v := viewMust(e, sam, "/view/entries/"+fam)["filed_by_agent"]; v != false {
		t.Errorf("a typed entry has filed_by_agent = %v", v)
	}
}
