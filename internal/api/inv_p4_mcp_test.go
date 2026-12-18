package api

// SCHEMA §12.3: MCP tools for looking things up. Each is the route named,
// with the agent's own key: its scopes, archives and visibilities apply, a
// hidden record answers exactly like a missing one, and results are marked
// as data.

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// p4RouteData is what the route itself answers for key, decoded.
func (e *invP2UpEnv) p4RouteData(key, path string) (int, any) {
	e.t.Helper()
	code, res := invStoreHTTP(e.t, e.r.ts.Client(), "GET", e.r.ts.URL+path, key, nil)
	var v any
	b, _ := json.Marshal(res)
	_ = json.Unmarshal(b, &v)
	return code, v
}

func TestInvP4MCPLookupToolsFollowTheKey(t *testing.T) {
	e := invP2UpSetup(t)
	r := e.r
	pub := r.mustCreate(map[string]any{"visibility": "family", "title": "Harvest festival at the farm"})
	r.mustCreate(map[string]any{"visibility": "family", "title": "Barn dance"})
	priv := r.mustCreate(map[string]any{"visibility": "private", "title": "Private farm worries SECRETP4"})
	code, ent := r.do("POST", "/entities", map[string]any{"name": "Aunt Rose", "visibility": "archive"})
	r.mustOK("entity", code, ent, 201)
	code, pent := r.do("POST", "/entities", map[string]any{"name": "SECRETP4 person", "visibility": "private"})
	r.mustOK("private entity", code, pent, 201)
	code, ev := r.do("POST", "/shared-events", map[string]any{"title": "Harvest 1990", "date_sort": "1990-05-06"})
	r.mustOK("event", code, ev, 201)
	code, lk := r.do("POST", "/entity-links", map[string]any{"from_entity_id": pent["id"], "to_entity_id": ent["id"], "relation": "secret_of"})
	r.mustOK("private link", code, lk, 201)

	famKey := e.mintMCP(r.tok, "family reader", map[string]any{"scopes": []string{"read", "draft"}, "allowed_visibilities": []string{"family"}})
	allKey := e.mintMCP(r.tok, "all reader", map[string]any{"scopes": []string{"read"}, "allowed_visibilities": []string{"family", "private"}})
	draftKey := e.mintMCP(r.tok, "draft only", map[string]any{"scopes": []string{"draft"}})
	const base = "/api/v1/archives/family"

	// Each tool answers exactly the route's JSON for the same key.
	cases := []struct {
		tool string
		args map[string]any
		path string
	}{
		{"search", map[string]any{"archive": "family", "q": "farm"}, base + "/entries?q=farm"},
		{"search", map[string]any{"archive": "family", "q": "farm", "match": "words", "sort": "date", "scope": "family", "limit": 5}, base + "/entries?" + url.Values{"q": {"farm"}, "match": {"words"}, "sort": {"date"}, "scope": {"family"}, "limit": {"5"}}.Encode()},
		{"search", map[string]any{"archive": "family", "q": "farm", "from": "1990-01-01", "to": "1990-12-31", "type": "text", "entity": ent["id"]}, base + "/entries?" + url.Values{"q": {"farm"}, "from": {"1990-01-01"}, "to": {"1990-12-31"}, "type": {"text"}, "entity": {ent["id"].(string)}}.Encode()},
		{"get_related", map[string]any{"archive": "family", "id": pub, "limit": 3}, base + "/entries/" + pub + "/related?limit=3"},
		{"list_entities", map[string]any{"archive": "family"}, base + "/entities"},
		{"list_entity_links", map[string]any{"archive": "family"}, base + "/entity-links"},
		{"list_shared_events", map[string]any{"archive": "family"}, base + "/shared-events"},
	}
	for _, key := range []struct{ name, tok string }{{"family key", famKey}, {"all key", allKey}} {
		s := e.mcpConnect(key.tok)
		for _, c := range cases {
			isErr, text := invP3Call(t, s, c.tool, c.args)
			if isErr {
				t.Errorf("[§12.3] %s %s %v -> tool error %s", key.name, c.tool, c.args, text)
				continue
			}
			got := invP3Data(t, c.tool, text)
			code, want := e.p4RouteData(key.tok, c.path)
			if code != 200 || !reflect.DeepEqual(got, want) {
				t.Errorf("[§12.3] %s %s %v answered %v; the route %s answers %d %v", key.name, c.tool, c.args, got, c.path, code, want)
			}
			if key.tok == famKey && (strings.Contains(text, "SECRETP4") || strings.Contains(text, priv)) {
				t.Errorf("[§12.3][§9-1] a family-only key's %s reveals a private record: %s", c.tool, text)
			}
		}
		// Hidden equals missing.
		hidErr, hidText := invP3Call(t, s, "get_related", map[string]any{"archive": "family", "id": priv})
		misErr, misText := invP3Call(t, s, "get_related", map[string]any{"archive": "family", "id": "01a00000-0000-7000-8000-000000000000"})
		if key.tok == famKey && (!hidErr || hidErr != misErr || hidText != misText) {
			t.Errorf("[§12.3][rule 8] get_related on a hidden entry %v %s; on a missing one %v %s", hidErr, hidText, misErr, misText)
		}
		// search needs a query and calls nothing without one.
		isErr, text := invP3Call(t, s, "search", map[string]any{"archive": "family"})
		if !isErr || text != `{"error":"q is required","status":400}` {
			t.Errorf("[§12.3] search without q -> %v %s", isErr, text)
		}
	}

	// recent_changes pages the feed with the key's own cursor.
	s := e.mcpConnect(famKey)
	isErr, text := invP3Call(t, s, "recent_changes", map[string]any{"archive": "family", "limit": 1})
	if isErr {
		t.Fatalf("[§12.3] recent_changes -> %s", text)
	}
	page, _ := invP3Data(t, "recent_changes", text).(map[string]any)
	cur, _ := page["next_cursor"].(string)
	if cur == "" || page["more"] != true {
		t.Fatalf("[§12.3] recent_changes first page %v: want a cursor and more", page)
	}
	seen := map[string]bool{}
	for i := 0; i < 10 && cur != ""; i++ {
		for _, it := range page["changed"].([]any) {
			seen[it.(map[string]any)["id"].(string)] = true
		}
		if page["more"] != true {
			break
		}
		_, text = invP3Call(t, s, "recent_changes", map[string]any{"archive": "family", "cursor": cur, "limit": 1})
		page, _ = invP3Data(t, "recent_changes", text).(map[string]any)
		cur, _ = page["next_cursor"].(string)
	}
	if !seen[pub] || seen[priv] {
		t.Errorf("[§12.3] recent_changes for a family-only key saw %v; want the family entry and never the private one", seen)
	}
	r.mustCreate(map[string]any{"visibility": "family", "title": "Later"})
	_, text = invP3Call(t, s, "recent_changes", map[string]any{"archive": "family", "cursor": cur})
	page, _ = invP3Data(t, "recent_changes", text).(map[string]any)
	if ch, _ := page["changed"].([]any); len(ch) != 1 {
		t.Errorf("[§12.3] recent_changes from the last cursor after one new entry -> %v", page)
	}
	isErr, text = invP3Call(t, s, "recent_changes", map[string]any{"archive": "family", "cursor": "abc"})
	if !isErr || text != `{"error":"invalid cursor","status":400}` {
		t.Errorf("[§12.3] recent_changes with a bad cursor -> %v %s", isErr, text)
	}

	// A key without read gets each route's refusal, never data.
	ds := e.mcpConnect(draftKey)
	for _, c := range cases {
		isErr, text := invP3Call(t, ds, c.tool, c.args)
		if !isErr || !strings.Contains(text, `"status":403`) {
			t.Errorf("[§12.3] a draft-only key's %s -> %v %s, want the route's 403", c.tool, isErr, text)
		}
	}
	if isErr, text := invP3Call(t, ds, "recent_changes", map[string]any{"archive": "family"}); !isErr || !strings.Contains(text, `"status":403`) {
		t.Errorf("[§12.3] a draft-only key's recent_changes -> %v %s", isErr, text)
	}
}
