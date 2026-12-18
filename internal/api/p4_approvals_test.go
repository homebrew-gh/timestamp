package api

// SCHEMA §12.1, PHASE4_PROPOSALS.md P4-3 (Sam chose option a, 18 Dec 2026):
// agents and importers propose, the person approves. A token sees only its
// own proposals; Approve writes new entities and shared events as well as
// entries; drafts Approve could never write are refused when made.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func p4AgentToken(t *testing.T, r *invStoreRig, label string) string {
	t.Helper()
	code, res := r.doRoot(r.tok, "POST", "/api/v1/auth/tokens", map[string]any{
		"kind": "mcp", "label": label, "archive_ids": []string{"*"},
		"allowed_visibilities": []string{"private", "family"}, "scopes": []string{"read", "draft"},
	})
	if code != 201 {
		t.Fatalf("mint mcp token: %d %v", code, res)
	}
	return res["token"].(string)
}

func p4DraftIDs(t *testing.T, r *invStoreRig, tok, query string) map[string]bool {
	t.Helper()
	code, res := r.doAs(tok, "GET", "/drafts"+query, nil)
	if code != 200 {
		t.Fatalf("GET /drafts%s -> %d %v", query, code, res)
	}
	out := map[string]bool{}
	list, _ := res["drafts"].([]any)
	for _, d := range list {
		out[d.(map[string]any)["id"].(string)] = true
	}
	return out
}

func p4EntryDraft(title string) map[string]any {
	return map[string]any{"type": "text", "visibility": "family", "title": title,
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-11-01"}}}
}

// A person's drafts are theirs: an agent's key lists, edits and discards only
// the proposals it made itself; anything else looks missing.
func TestP4TokenSeesOnlyItsOwnProposals(t *testing.T) {
	r := invStoreNewRig(t)
	hermes := p4AgentToken(t, r, "Hermes")
	other := p4AgentToken(t, r, "Scribe")

	code, mine := r.do("POST", "/drafts", map[string]any{"record_type": "entry", "content": p4EntryDraft("My unfinished diary")})
	r.mustOK("person's own draft", code, mine, 201)
	code, h := r.doAs(hermes, "POST", "/drafts", map[string]any{"record_type": "entry", "content": p4EntryDraft("From a letter"), "note": "Found in the scanned letter"})
	r.mustOK("Hermes proposal", code, h, 201)
	code, o := r.doAs(other, "POST", "/drafts", map[string]any{"record_type": "entry", "content": p4EntryDraft("From an email"), "note": "Email from Aunt Rose"})
	r.mustOK("Scribe proposal", code, o, 201)
	mineID, hID, oID := mine["id"].(string), h["id"].(string), o["id"].(string)

	if got := p4DraftIDs(t, r, hermes, ""); !reflect.DeepEqual(got, map[string]bool{hID: true}) {
		t.Errorf("[§12.1] Hermes lists %v, want only its own proposal %s", got, hID)
	}
	if got := p4DraftIDs(t, r, hermes, "?drafted_by=agent"); !reflect.DeepEqual(got, map[string]bool{hID: true}) {
		t.Errorf("[§12.1] Hermes lists %v with drafted_by=agent, want only %s", got, hID)
	}
	if got := p4DraftIDs(t, r, r.tok, ""); len(got) != 3 {
		t.Errorf("[§12.1] the person lists %d drafts, want all 3", len(got))
	}
	if got := p4DraftIDs(t, r, r.tok, "?drafted_by=agent"); !reflect.DeepEqual(got, map[string]bool{hID: true, oID: true}) {
		t.Errorf("[§12.1] the approval list holds %v, want both agents' proposals and not the person's own draft", got)
	}
	if got := p4DraftIDs(t, r, r.tok, "?drafted_by=any"); !reflect.DeepEqual(got, map[string]bool{hID: true, oID: true}) {
		t.Errorf("[§12.1] drafted_by=any holds %v, want every proposal and no own draft", got)
	}

	// Editing or discarding someone else's draft answers exactly as a missing one.
	const missing = "01a00000-0000-7000-8000-000000000000"
	for _, c := range []struct{ method, target, label string }{
		{"PUT", mineID, "the person's draft"}, {"DELETE", mineID, "the person's draft"},
		{"PUT", oID, "another agent's proposal"}, {"DELETE", oID, "another agent's proposal"},
	} {
		var body any
		if c.method == "PUT" {
			body = map[string]any{"content": p4EntryDraft("hijacked")}
		}
		gotCode, gotRes := r.doAs(hermes, c.method, "/drafts/"+c.target, body)
		wantCode, wantRes := r.doAs(hermes, c.method, "/drafts/"+missing, body)
		if gotCode != 404 || gotCode != wantCode || !reflect.DeepEqual(gotRes, wantRes) {
			t.Errorf("[§12.1] Hermes %s on %s -> %d %v; a missing draft -> %d %v; want the same 404", c.method, c.label, gotCode, gotRes, wantCode, wantRes)
		}
	}
	if got := p4DraftIDs(t, r, r.tok, ""); len(got) != 3 {
		t.Fatalf("[§12.1] after refused edits the person has %d drafts, want 3 untouched", len(got))
	}
	var title string
	_ = r.db.QueryRow(`SELECT json_extract(content_json, '$.title') FROM drafts WHERE id = ?`, mineID).Scan(&title)
	if title != "My unfinished diary" {
		t.Errorf("[§12.1] the person's draft now says %q", title)
	}

	// Its own proposal it may still revise and withdraw.
	if code, res := r.doAs(hermes, "PUT", "/drafts/"+hID, map[string]any{"content": p4EntryDraft("From a letter, fixed")}); code != 200 {
		t.Errorf("Hermes revising its own proposal -> %d %v", code, res)
	}
	if code, res := r.doAs(hermes, "DELETE", "/drafts/"+hID, nil); code != 204 {
		t.Errorf("Hermes withdrawing its own proposal -> %d %v", code, res)
	}
	// The person's session still handles every draft.
	if code, res := r.do("DELETE", "/drafts/"+oID, nil); code != 204 {
		t.Errorf("the person discarding a proposal -> %d %v", code, res)
	}
}

// Approve writes a proposed person or shared event, recording the proposer.
func TestP4ApproveWritesProposedPeopleAndEvents(t *testing.T) {
	r := invStoreNewRig(t)
	hermes := p4AgentToken(t, r, "Hermes")

	propose := func(recordType string, content map[string]any) string {
		t.Helper()
		code, res := r.doAs(hermes, "POST", "/drafts", map[string]any{"record_type": recordType, "content": content, "note": "Named in the letter"})
		r.mustOK("propose "+recordType, code, res, 201)
		return res["id"].(string)
	}
	entDraft := propose("entity", map[string]any{"kind": "person", "name": "Aunt Rose", "birth": map[string]any{"date_sort": "1931-07-01", "date_start": "1931-01-01", "date_end": "1931-12-31", "precision": "year"}})
	evDraft := propose("shared_event", map[string]any{"title": "Rose's wedding", "date_sort": "1955-06-18"})
	badDraft := propose("entity", map[string]any{"kind": "person", "name": "  "})

	// Agents can't approve their own proposals.
	if code, _ := r.doAs(hermes, "POST", "/drafts/"+entDraft+"/done", nil); code != 403 {
		t.Errorf("[§12.1] an agent approving its own proposal -> %d, want 403", code)
	}

	code, ent := r.do("POST", "/drafts/"+entDraft+"/done", nil)
	r.mustOK("approve entity", code, ent, 200)
	code, ev := r.do("POST", "/drafts/"+evDraft+"/done", nil)
	r.mustOK("approve shared event", code, ev, 200)
	entID, _ := ent["id"].(string)
	evID, _ := ev["id"].(string)
	if ent["name"] != "Aunt Rose" || entID == "" || ev["title"] != "Rose's wedding" || evID == "" {
		t.Fatalf("[§12.1] approve answered %v and %v; want the created person and event", ent, ev)
	}

	for _, c := range []struct{ table, id string }{{"entities", entID}, {"shared_events", evID}} {
		var by string
		if err := r.db.QueryRow(`SELECT COALESCE(drafted_by, '') FROM `+c.table+` WHERE id = ?`, c.id).Scan(&by); err != nil || by != "agent:Hermes" {
			t.Errorf("[§12.1] %s %s drafted_by %q (%v), want agent:Hermes", c.table, c.id, by, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(r.archDir(), "entities.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Entities     []map[string]any `json:"entities"`
		SharedEvents []map[string]any `json:"shared_events"`
	}
	_ = json.Unmarshal(raw, &file)
	found := 0
	for _, list := range [][]map[string]any{file.Entities, file.SharedEvents} {
		for _, rec := range list {
			if rec["id"] == entID || rec["id"] == evID {
				found++
				if rec["drafted_by"] != "agent:Hermes" || rec["created_by_username"] != "sam" {
					t.Errorf("[§12.1] entities.json record %v: drafted_by %v, created_by_username %v; want agent:Hermes and sam", rec["id"], rec["drafted_by"], rec["created_by_username"])
				}
			}
		}
	}
	if found != 2 {
		t.Errorf("[§12.1] %d of the 2 approved records are in entities.json", found)
	}
	if n := r.count(`SELECT COUNT(*) FROM drafts WHERE id IN (?, ?)`, entDraft, evDraft); n != 0 {
		t.Errorf("[§12.1] %d approved drafts still waiting", n)
	}

	// A proposal that fails the route's checks stays, and nothing is written.
	before := r.count(`SELECT COUNT(*) FROM entities`)
	if code, res := r.do("POST", "/drafts/"+badDraft+"/done", nil); code != 400 {
		t.Errorf("[§12.1] approving a nameless person -> %d %v, want 400", code, res)
	}
	if r.count(`SELECT COUNT(*) FROM entities`) != before || r.count(`SELECT COUNT(*) FROM drafts WHERE id = ?`, badDraft) != 1 {
		t.Errorf("[§12.1] a refused approve changed entities or dropped the draft")
	}
	if diff := r.assertLiveEqualsRebuilt("P4-3 approve"); diff != 0 {
		t.Errorf("live != rebuilt after approving people and events (%d rows)", diff)
	}
}

// Drafts Approve can't write yet are refused when made, so nothing waits in
// the list that could never be approved.
func TestP4UnapprovableDraftsAreRefused(t *testing.T) {
	r := invStoreNewRig(t)
	hermes := p4AgentToken(t, r, "Hermes")
	code, ent := r.do("POST", "/entities", map[string]any{"kind": "person", "name": "Grandpa Arthur"})
	r.mustOK("entity", code, ent, 201)
	code, ev := r.do("POST", "/shared-events", map[string]any{"title": "Landing night", "date_sort": "1969-07-20"})
	r.mustOK("event", code, ev, 201)

	cases := []struct {
		name string
		body map[string]any
	}{
		{"edit an entity", map[string]any{"record_type": "entity", "target_id": ent["id"], "content": map[string]any{"name": "Arthur"}}},
		{"edit a shared event", map[string]any{"record_type": "shared_event", "target_id": ev["id"], "content": map[string]any{"title": "x"}}},
		{"a link", map[string]any{"record_type": "link", "content": map[string]any{"from_ref": "timestamp:entity:" + ent["id"].(string), "to_ref": "cypherlog:project:1", "relation": "about"}}},
		{"an unknown kind", map[string]any{"record_type": "invoice", "content": map[string]any{}}},
	}
	for _, c := range cases {
		for _, who := range []struct{ name, tok string }{{"agent", hermes}, {"person", r.tok}} {
			body := map[string]any{"note": "because"}
			for k, v := range c.body {
				body[k] = v
			}
			if code, res := r.doAs(who.tok, "POST", "/drafts", body); code != 400 {
				t.Errorf("[§12.1] %s proposing %s -> %d %v, want 400", who.name, c.name, code, res)
			}
		}
	}
	if n := r.count(`SELECT COUNT(*) FROM drafts`); n != 0 {
		t.Errorf("[§12.1] %d refused drafts were stored", n)
	}
}
