package api

// Entry list paging (SCHEMA §8, "Entries, Timelines & Search"): the list
// returns at most `limit` entries (1–200, default 200) plus `next_cursor`,
// and following the cursors walks every visible entry exactly once, in
// order. Before this, the route stopped at 200 with no way to see the rest
// (THEME_API.md §10), and the shell's cursor and the MCP list_entries
// limit/cursor were silently ignored.

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// pagingWalk follows next_cursor from the first page and returns the IDs in
// order. It fails on a repeated ID or a page larger than limit.
func pagingWalk(t *testing.T, e *invPrivEnv, tok, query string, limit int) []string {
	t.Helper()
	var ids []string
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 1000; page++ {
		q, _ := url.ParseQuery(query)
		if limit > 0 {
			q.Set("limit", fmt.Sprint(limit))
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		code, res := e.js("GET", "/entries?"+q.Encode(), tok, nil)
		if code != 200 {
			t.Fatalf("list %q page %d -> %d %v", query, page, code, res)
		}
		nc, present := res["next_cursor"]
		if !present {
			t.Fatalf("list %q page %d: no next_cursor field (want a string or null)", query, page)
		}
		entries, _ := res["entries"].([]any)
		max := limit
		if max <= 0 {
			max = 200
		}
		if len(entries) > max {
			t.Fatalf("list %q page %d: %d entries, limit %d", query, page, len(entries), max)
		}
		for _, it := range entries {
			id := it.(map[string]any)["id"].(string)
			if seen[id] {
				t.Fatalf("list %q: entry %s returned twice", query, id)
			}
			seen[id] = true
			ids = append(ids, id)
		}
		if nc == nil {
			return ids
		}
		s, ok := nc.(string)
		if !ok || s == "" {
			t.Fatalf("list %q page %d: next_cursor %v, want a non-empty string or null", query, page, nc)
		}
		if len(entries) == 0 {
			t.Fatalf("list %q page %d: empty page with a next_cursor", query, page)
		}
		cursor = s
	}
	t.Fatalf("list %q: cursor never ended", query)
	return nil
}

func pagingIDs(t *testing.T, res map[string]any) []string {
	t.Helper()
	var ids []string
	for _, it := range res["entries"].([]any) {
		ids = append(ids, it.(map[string]any)["id"].(string))
	}
	return ids
}

func TestEntriesListPagesPastTwoHundred(t *testing.T) {
	e := invPrivSetup(t)
	const n = 205
	want := map[string]bool{}
	for i := 0; i < n; i++ {
		// Ten entries per day, so many pages end in the middle of a day.
		d := fmt.Sprintf("1990-01-%02d", 1+i/10)
		want[e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": fmt.Sprintf("bulk %d", i), "times": invPrivDateAbout(map[string]any{"date_sort": d})})] = true
	}

	// Default page: 200 entries and a cursor for the rest.
	code, first := e.js("GET", "/entries", e.sam, nil)
	if code != 200 {
		t.Fatalf("list -> %d", code)
	}
	if got := len(pagingIDs(t, first)); got != 200 {
		t.Errorf("first page has %d entries, want the default limit 200", got)
	}
	if s, _ := first["next_cursor"].(string); s == "" {
		t.Fatalf("first page of %d entries has no next_cursor: %v", n, first["next_cursor"])
	}

	all := pagingWalk(t, e, e.sam, "", 0)
	if len(all) != n {
		t.Fatalf("walking the cursors found %d entries, want %d", len(all), n)
	}
	for _, id := range all {
		if !want[id] {
			t.Errorf("walk returned an entry that was not created: %s", id)
		}
	}
}

func TestEntriesListCursorMatchesUnpagedOrderForEveryFilter(t *testing.T) {
	e := invPrivSetup(t)
	pe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Paging Person", "visibility": "archive"})
	person := pe["id"].(string)
	var private []string
	for i := 0; i < 24; i++ {
		vis := "family"
		if i%3 == 0 {
			vis = "private"
		}
		typ := "text"
		if i%2 == 0 {
			typ = "photo"
		}
		body := map[string]any{
			"visibility": vis,
			"title":      fmt.Sprintf("pangolin %d", i),
			// Four days, six entries each: ties on date_sort are the hard case.
			"times": invPrivDateAbout(map[string]any{"date_sort": fmt.Sprintf("1991-03-0%d", 1+i%4)}),
		}
		if typ == "photo" {
			body["type"] = "photo"
			body["media"] = []any{invPrivPhotoMedia(invPrivNewUUID(), strings.Repeat(fmt.Sprintf("%x", i%16), 64))}
		}
		if i%4 == 1 {
			body["entity_ids"] = []string{person}
		}
		owner := e.sam
		if i%5 == 4 {
			owner = e.alex
		}
		id := e.mustEntry(owner, body)
		if vis == "private" {
			private = append(private, id)
		}
	}

	queries := []string{"", "scope=mine", "scope=family", "q=pangolin", "type=photo", "entity=" + person, "from=1991-03-02&to=1991-03-03"}
	callers := map[string]string{"sam": e.sam, "alex": e.alex}
	nonEmpty := 0
	for name, tok := range callers {
		for _, query := range queries {
			code, full := e.js("GET", "/entries?"+query, tok, nil)
			if code != 200 {
				t.Fatalf("%s unpaged %q -> %d", name, query, code)
			}
			want := pagingIDs(t, full)
			if full["next_cursor"] != nil {
				t.Errorf("%s unpaged %q: next_cursor %v on a list shorter than the limit, want null", name, query, full["next_cursor"])
			}
			for _, limit := range []int{1, 4, 7} {
				got := pagingWalk(t, e, tok, query, limit)
				if strings.Join(got, ",") != strings.Join(want, ",") {
					t.Errorf("%s %q limit %d: paged order\n %v\nwant unpaged order\n %v", name, query, limit, got, want)
				}
			}
			if len(want) > 7 {
				nonEmpty++
			}
		}
	}
	if nonEmpty < 8 {
		t.Fatalf("coverage guard: only %d caller/filter lists had more than one page", nonEmpty)
	}

	// Paging never reveals another person's private entries.
	alexAll := strings.Join(pagingWalk(t, e, e.alex, "", 3), ",")
	for _, id := range private {
		owner := e.manifestOnDisk(id)["owner_username"]
		if owner == "sam" && strings.Contains(alexAll, id) {
			t.Errorf("[RULE-8] alex's paged list shows sam's private entry %s", id)
		}
	}
}

func TestEntriesListRejectsBadLimitAndCursor(t *testing.T) {
	e := invPrivSetup(t)
	e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "only"})
	for _, q := range []string{"limit=0", "limit=-1", "limit=201", "limit=abc", "limit=1.5"} {
		code, body := e.raw("GET", "/entries?"+q, e.sam, nil)
		if code != 400 || !invPrivExactError(body, "invalid limit") {
			t.Errorf("%s -> %d %s, want 400 {\"error\":\"invalid limit\"}", q, code, body)
		}
	}
	for _, c := range []string{"garbage!", "Zm9v", "MTk5MC0wMS0wMQ", "MTk5MC0wMS0wMXw", "bm90LWEtZGF0ZXxpZA"} {
		code, body := e.raw("GET", "/entries?cursor="+url.QueryEscape(c), e.sam, nil)
		if code != 400 || !invPrivExactError(body, "invalid cursor") {
			t.Errorf("cursor %q -> %d %s, want 400 {\"error\":\"invalid cursor\"}", c, code, body)
		}
	}
	for _, q := range []string{"limit=1", "limit=200"} {
		if code, _ := e.raw("GET", "/entries?"+q, e.sam, nil); code != 200 {
			t.Errorf("%s -> %d, want 200", q, code)
		}
	}
}

func TestMCPListEntriesPages(t *testing.T) {
	e := invP2UpSetup(t)
	for i := 0; i < 5; i++ {
		e.r.mustCreate(map[string]any{"visibility": "family", "title": fmt.Sprintf("MCP-PAGE-%d", i), "times": map[string]any{"date_about": map[string]any{"date_sort": fmt.Sprintf("2001-02-0%d", 1+i)}}})
	}
	key := e.mintMCP(e.r.tok, "Pager", map[string]any{"scopes": []string{"read"}, "allowed_visibilities": []string{"family"}})
	s := e.mcpConnect(key)

	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 10; page++ {
		args := map[string]any{"archive": "family", "limit": 2}
		if cursor != "" {
			args["cursor"] = cursor
		}
		isErr, text := invP3Call(t, s, "list_entries", args)
		if isErr {
			t.Fatalf("list_entries page %d -> %s", page, text)
		}
		data, _ := invP3Data(t, "list_entries", text).(map[string]any)
		entries, _ := data["entries"].([]any)
		if len(entries) > 2 {
			t.Fatalf("list_entries limit 2 returned %d entries", len(entries))
		}
		for _, it := range entries {
			seen[it.(map[string]any)["id"].(string)] = true
		}
		nc, _ := data["next_cursor"].(string)
		if nc == "" {
			break
		}
		cursor = nc
	}
	if len(seen) != 5 {
		b, _ := json.Marshal(seen)
		t.Fatalf("paging list_entries with limit 2 found %d of 5 entries: %s", len(seen), b)
	}
}
