package api

// Phase 4 target tests: hiding an entry from agents (SCHEMA §12.5,
// INVARIANTS rule 32; Sam, 19 Dec 2026). A hidden entry is missing to every
// key, the owner's own included, while the people who can see it still do.
// Only the owner, signed in, sets it; keys that had the entry get a removal
// in the feed; its text never reaches the embedding service and its audio
// never reaches a remote transcription endpoint. The by-ID routes are swept
// by TestInvPrivHiddenEqualsMissingSweep and the lists by
// TestInvPrivReadPathsNeverRevealHidden, whose tables include hidden entries.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const invAHErr = "validation error: only a person can hide an entry from agents"

func (e *invPrivEnv) agentHiddenOnDisk(id string) any {
	e.t.Helper()
	v, ok := e.manifestOnDisk(id)["hidden_from_agents"]
	if !ok {
		return "absent"
	}
	return v
}

func (e *invPrivEnv) listIDs(tok, path string) map[string]bool {
	e.t.Helper()
	code, res := e.js("GET", path, tok, nil)
	if code != 200 {
		e.t.Fatalf("GET %s -> %d %v", path, code, res)
	}
	out := map[string]bool{}
	for _, x := range invPrivList(res, "entries") {
		if m, ok := x.(map[string]any); ok {
			id, _ := m["id"].(string)
			out[id] = true
		}
	}
	return out
}

func TestInvP4AgentHiddenOnlyOwnerSets(t *testing.T) {
	e := invPrivSetup(t)
	hid := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "AGENTHIDDEN diary", "hidden_from_agents": true})
	plain := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "plain"})
	if v := e.agentHiddenOnDisk(hid); v != true {
		t.Errorf("[§12.5] created with hidden_from_agents true: entry.json has %v", v)
	}
	if v := e.agentHiddenOnDisk(plain); v != "absent" {
		t.Errorf("[§12.5] an ordinary entry's entry.json has hidden_from_agents %v; it is written only when true", v)
	}
	for _, tok := range []string{e.sam, e.alex} {
		if _, v := e.js("GET", "/view/entries/"+hid, tok, nil); invPrivMapGet(v, "hidden_from_agents") != true {
			t.Errorf("[§12.5] view Entry for a person lacks hidden_from_agents: true: %v", v)
		}
		if _, v := e.js("GET", "/view/entries/"+plain, tok, nil); invPrivMapGet(v, "hidden_from_agents") != false {
			t.Errorf("[§12.5] view Entry of an ordinary entry has hidden_from_agents %v, want false", invPrivMapGet(v, "hidden_from_agents"))
		}
	}

	// People who can see it still do; every key, the owner's own included, doesn't.
	allKey := e.mint(map[string]any{"kind": "mcp", "label": "all", "allowed_visibilities": []string{"family", "public", "private"}, "scopes": []string{"read", "draft"}})
	apiKey := e.mint(map[string]any{"kind": "api", "label": "api", "allowed_visibilities": []string{"family", "public", "private"}, "scopes": []string{"read", "write", "draft"}})
	for name, tok := range map[string]string{"sam": e.sam, "alex": e.alex, "rita": e.rita} {
		if ids := e.listIDs(tok, "/view/entries"); !ids[hid] || !ids[plain] {
			t.Errorf("[§12.5] %s's list lacks the hidden entry or the plain one: %v", name, ids)
		}
	}
	for name, tok := range map[string]string{"sam's mcp key": allKey, "sam's api key": apiKey} {
		ids := e.listIDs(tok, "/view/entries")
		if !ids[plain] {
			t.Fatalf("[RULE-23] %s can't list the plain entry; the check would pass vacuously", name)
		}
		if ids[hid] {
			t.Errorf("[§12.5][rule 32] %s lists an entry hidden from agents", name)
		}
	}

	// A key can't set or clear it, on any write.
	before := e.treeHash()
	capKey := e.mint(map[string]any{"kind": "api", "label": "cap", "scopes": []string{"capture"}, "archive_ids": []string{e.archID}, "allowed_visibilities": []string{"family"}})
	refusals := []struct {
		name, method, path, tok string
		body                    map[string]any
	}{
		{"api key create true", "POST", "/entries", apiKey, map[string]any{"type": "text", "visibility": "family", "title": "k1", "times": invPrivTimes(), "hidden_from_agents": true}},
		{"api key create false", "POST", "/entries", apiKey, map[string]any{"type": "text", "visibility": "family", "title": "k2", "times": invPrivTimes(), "hidden_from_agents": false}},
		{"api key revise", "PATCH", "/entries/" + plain, apiKey, map[string]any{"expected_revision": 1, "hidden_from_agents": true}},
		{"capture filing", "POST", "/entries", capKey, map[string]any{"type": "text", "visibility": "family", "title": "k3", "times": invPrivTimes(), "hidden_from_agents": true}},
		{"mcp key draft", "POST", "/drafts", allKey, map[string]any{"record_type": "entry", "content": map[string]any{"visibility": "family", "title": "k4", "hidden_from_agents": true}}},
		{"mcp key revision draft", "POST", "/drafts", allKey, map[string]any{"record_type": "entry", "target_id": plain, "base_revision": 1, "content": map[string]any{"hidden_from_agents": true}}},
	}
	for _, rf := range refusals {
		code, body := e.raw(rf.method, rf.path, rf.tok, rf.body)
		if code != 400 || !invPrivExactError(body, invAHErr) {
			t.Errorf("[§12.5][rule 32] %s -> %d %s, want 400 %q", rf.name, code, invPrivTrunc(body), invAHErr)
		}
	}
	if d := invPrivTreeDiff(before, e.treeHash()); len(d) > 0 {
		t.Errorf("[§12.5] refused key writes changed the archive: %v", d)
	}
	var drafts int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM drafts`).Scan(&drafts)
	if drafts != 0 {
		t.Errorf("[§12.5] refused drafts left %d rows", drafts)
	}

	// Another member can't change it.
	if code, _ := e.raw("PATCH", "/entries/"+hid, e.alex, map[string]any{"expected_revision": 1, "hidden_from_agents": false}); code < 400 {
		t.Errorf("[§12.5] alex cleared sam's hidden_from_agents (%d)", code)
	}
	if e.currentRev(hid) != 1 || e.agentHiddenOnDisk(hid) != true {
		t.Errorf("[§12.5] a refused PATCH by another member changed the entry")
	}

	// The owner sets and clears it with revisions; a PATCH without it keeps it.
	e.mustOK(200, "PATCH", "/entries/"+plain, e.sam, map[string]any{"expected_revision": 1, "hidden_from_agents": true})
	if e.currentRev(plain) != 2 || e.agentHiddenOnDisk(plain) != true {
		t.Errorf("[§12.5] setting it: revision %d, entry.json %v; want 2 and true", e.currentRev(plain), e.agentHiddenOnDisk(plain))
	}
	e.mustOK(200, "PATCH", "/entries/"+plain, e.sam, map[string]any{"expected_revision": 2, "title": "plain, retitled"})
	if e.agentHiddenOnDisk(plain) != true {
		t.Errorf("[§12.5] a PATCH without hidden_from_agents dropped it")
	}
	if e.listIDs(allKey, "/view/entries")[plain] {
		t.Errorf("[§12.5] the key still lists the entry after the owner hid it")
	}
	e.mustOK(200, "PATCH", "/entries/"+plain, e.sam, map[string]any{"expected_revision": 3, "hidden_from_agents": false})
	if v := e.agentHiddenOnDisk(plain); v != "absent" {
		t.Errorf("[§12.5] clearing it left hidden_from_agents %v in entry.json; want the key removed", v)
	}
	if !e.listIDs(allKey, "/view/entries")[plain] {
		t.Errorf("[§12.5] the key can't list the entry after the owner cleared the flag")
	}
	if _, err := os.Stat(filepath.Join(e.entryDir(plain), "revisions")); err != nil {
		t.Errorf("[§12.5] no revisions/ kept for the flag changes: %v", err)
	}

	// Sharing copies it.
	priv := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "to share", "hidden_from_agents": true})
	cp := e.mustOK(201, "POST", "/entries/"+priv+"/share", e.sam, map[string]any{"expected_revision": 1})["id"].(string)
	if v := e.agentHiddenOnDisk(cp); v != true {
		t.Errorf("[§12.5] the shared copy has hidden_from_agents %v, want true", v)
	}

	// A person's own draft may carry it.
	dr := e.mustOK(201, "POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "content": map[string]any{"visibility": "family", "title": "drafted", "times": invPrivTimes(), "hidden_from_agents": true}})
	done := e.mustOK(200, "POST", "/drafts/"+dr["id"].(string)+"/done", e.sam, nil)
	if id, _ := done["id"].(string); id == "" || e.agentHiddenOnDisk(id) != true {
		t.Errorf("[§12.5] Done on a person's draft with hidden_from_agents: %v", done)
	}
}

// TestInvP4AgentHiddenFeed: hiding is a narrowing for keys only.
func TestInvP4AgentHiddenFeed(t *testing.T) {
	e := invPrivSetup(t)
	fam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "family diary"})
	e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "another"})
	priv := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "private diary"})
	samKey := e.mint(map[string]any{"kind": "mcp", "label": "sam all", "allowed_visibilities": []string{"family", "public", "private"}, "scopes": []string{"read"}})
	alexKey := doJSONToken(t, e, e.alex, map[string]any{"kind": "mcp", "label": "alex", "scopes": []string{"read"}})

	clients := []*p4Sync{e.p4Client("sam", e.sam), e.p4Client("alex", e.alex), e.p4Client("sam key", samKey), e.p4Client("alex key", alexKey)}
	for _, c := range clients {
		c.run(t, 500)
		c.mustMatchListing(t, "at start")
	}
	e.mustOK(200, "PATCH", "/entries/"+fam, e.sam, map[string]any{"expected_revision": 1, "hidden_from_agents": true})
	e.mustOK(200, "PATCH", "/entries/"+priv, e.sam, map[string]any{"expected_revision": 1, "hidden_from_agents": true})
	for _, c := range clients {
		items := c.run(t, 500)
		c.mustMatchListing(t, "after hiding")
		key := strings.HasSuffix(c.name, "key")
		for _, it := range items {
			if it.kind == "removed" && !key {
				t.Errorf("[§12.5] %s (a person) got a removal for %s; people who still see it get none", c.name, it.id)
			}
		}
		removed := map[string]bool{}
		for _, it := range items {
			if it.kind == "removed" {
				removed[it.id] = true
			}
		}
		if key && !removed[fam] {
			t.Errorf("[§12.5][rule 32] %s got no removal when the family entry was hidden from agents: %v", c.name, items)
		}
		if c.name == "sam key" && !removed[priv] {
			t.Errorf("[§12.5] sam's own key got no removal for his private entry")
		}
		if c.name == "alex key" && removed[priv] {
			t.Errorf("[§12.5][rule 10] alex's key got a removal for sam's private entry it never saw")
		}
	}
	e.mustOK(200, "PATCH", "/entries/"+fam, e.sam, map[string]any{"expected_revision": 2, "hidden_from_agents": false})
	for _, c := range clients {
		c.run(t, 500)
		c.mustMatchListing(t, "after showing it again")
	}
	if _, ok := clients[2].copy[fam]; !ok {
		t.Errorf("[§12.5] sam's key didn't get the entry back")
	}
	// Soft-deleted while hidden: keys get no deleted marker.
	e.mustOK(204, "DELETE", "/entries/"+priv, e.sam, nil)
	for _, it := range clients[2].run(t, 500) {
		if it.id == priv {
			t.Errorf("[§12.5] sam's key got %s for a hidden entry deleted later", it.kind)
		}
	}
}

func doJSONToken(t *testing.T, e *invPrivEnv, session string, body map[string]any) string {
	t.Helper()
	code, res := doJSON(t, e.c, "POST", e.url+"/api/v1/auth/tokens", session, body)
	if code != 201 {
		t.Fatalf("mint: %d %v", code, res)
	}
	return res["token"].(string)
}

// TestInvP4AgentHiddenFailsClosedOnDisk: an unreadable value hides it from
// agents only; live == rebuilt.
func TestInvP4AgentHiddenFailsClosedOnDisk(t *testing.T) {
	e := invPrivSetup(t)
	key := e.samMCPToken()
	odd := map[string]any{"string": "yes", "number": 1, "object": map[string]any{"x": true}, "list": []any{}}
	ids := map[string]string{}
	for name, v := range odd {
		id := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "odd " + name})
		v := v
		e.editManifest(id, func(m map[string]any) { m["hidden_from_agents"] = v })
		ids[name] = id
	}
	plainNull := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "null"})
	e.editManifest(plainNull, func(m map[string]any) { m["hidden_from_agents"] = nil })
	plainFalse := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "false"})
	e.editManifest(plainFalse, func(m map[string]any) { m["hidden_from_agents"] = false })
	e.restart()

	keyIDs := e.listIDs(key, "/view/entries")
	alexIDs := e.listIDs(e.alex, "/view/entries")
	for name, id := range ids {
		if keyIDs[id] {
			t.Errorf("[§12.5][rule 32] hidden_from_agents %s on disk: a key lists the entry; unknown values fail closed", name)
		}
		if !alexIDs[id] {
			t.Errorf("[§12.5] hidden_from_agents %s on disk hid the entry from its owner too", name)
		}
		if v := e.manifestOnDisk(id)["hidden_from_agents"]; v == nil {
			t.Errorf("[RULE-4] the odd value %s was dropped from entry.json", name)
		}
	}
	if !keyIDs[plainNull] || !keyIDs[plainFalse] {
		t.Errorf("[§12.5] null or false on disk hid the entry from agents")
	}
	snap := func() string {
		rows, err := e.db.Query(`SELECT id, hidden_from_agents FROM entries ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var b strings.Builder
		for rows.Next() {
			var id string
			var h int
			_ = rows.Scan(&id, &h)
			b.WriteString(id + "=" + string(rune('0'+h)) + " ")
		}
		return b.String()
	}
	live := snap()
	e.reindex()
	if rebuilt := snap(); rebuilt != live {
		t.Errorf("[§12.5][rule 2] live != rebuilt for hidden_from_agents:\n live    %s\n rebuilt %s", live, rebuilt)
	}
}

// TestInvP4AgentHiddenSearchableByMeaning: a hidden entry goes through the
// embedding model like any other (Sam, 19 Dec 2026), so people find it by
// meaning, while keys never do and related entries treat it as missing.
func TestInvP4AgentHiddenSearchableByMeaning(t *testing.T) {
	e := invSemSetup(t, true)
	code, res := e.r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "Hidden", "body": "Thinking about selling the farm and the barn", "hidden_from_agents": true}))
	if code != 201 {
		t.Fatalf("setup: create hidden -> %d %v", code, res)
	}
	hid := res["id"].(string)
	vis := e.create(e.alex, "family", "Hay day", "We stacked hay in the barn")
	e.sync()
	if !strings.Contains(strings.Join(e.fake.sent(), "\n"), "selling the farm") {
		t.Errorf("[§12.5] an entry hidden from agents was not embedded; people should find it by meaning")
	}
	for name, tok := range map[string]string{"sam": e.r.tok, "rita": e.rita} {
		if r := e.search(tok, invSemQ("q", "farm", "match", "meaning")); !slices.Contains(r.ids, hid) {
			t.Errorf("[§12.5] %s can't find the hidden entry by meaning: %v", name, r.ids)
		}
	}
	_, key := e.mintKey(e.r.tok, map[string]any{"kind": "mcp", "label": "agent", "scopes": []string{"read"},
		"archive_ids": []string{e.r.archID}, "allowed_visibilities": []string{"family", "private"}})
	for _, q := range []string{invSemQ("q", "farm", "match", "meaning"), invSemQ("q", "selling the farm", "match", "both")} {
		r := e.search(key, q)
		if r.code != 200 || !slices.Contains(r.ids, vis) {
			t.Fatalf("[RULE-23] the key can't find the visible barn entry with %s: %d %v", q, r.code, r.ids)
		}
		if slices.Contains(r.ids, hid) {
			t.Errorf("[§12.5][rule 32] a key found the hidden entry by meaning with %s", q)
		}
	}
	code, rel := e.r.doAs(key, "GET", "/entries/"+vis+"/related", nil)
	if ids := invSemIDs(rel); code != 200 || slices.Contains(ids, hid) {
		t.Errorf("[§12.5][rule 32] a key's related entries -> %d %v; never the hidden entry", code, ids)
	}
	hc, hb := invSemRaw(t, e, key, "/entries/"+hid+"/related")
	mc, mb := invSemRaw(t, e, key, "/entries/01900000-0000-7000-8000-000000000000/related")
	if hc != 404 || hc != mc || hb != mb {
		t.Errorf("[§12.5][rule 8] a key's related on the hidden entry -> %d %q; on a missing one %d %q", hc, hb, mc, mb)
	}
}

// TestInvP4AgentHiddenTranscribedLikeAnyOther: hiding from agents doesn't
// change transcription; the remote opt-ins decide, as for any entry.
func TestInvP4AgentHiddenTranscribedLikeAnyOther(t *testing.T) {
	hide := func(dir string, m map[string]any) { m["hidden_from_agents"] = true }
	r := invStoreNewRig(t)
	srv := invP2TxNewServer(t)
	a := invP2TxPlant(t, r, "private", "AHA", 0x40, true, hide)  // opted in, hidden
	b := invP2TxPlant(t, r, "private", "AHB", 0x41, false, hide) // not opted in, hidden
	r.restart()
	s := invP2TxSeamsOf(t, "§12.5", r.srv)
	s.configure(srv.remoteURL(), false, true)
	s.runIdle(t, "§12.5")
	sent := srv.sentMarkers([]invP2TxEntry{a, b})
	if sent[a.Label] != 1 || sent[b.Label] != 0 {
		t.Errorf("[§12.5] remote transcription of hidden entries: sent %v; want the opted-in one only, as for any entry", sent)
	}
}

// TestInvP4AgentHiddenMCP: over MCP, a hidden entry is a missing one.
func TestInvP4AgentHiddenMCP(t *testing.T) {
	e := invP2UpSetup(t)
	r := e.r
	vis := r.mustCreate(map[string]any{"visibility": "family", "title": "Harvest at the farm"})
	code, res := r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "Farm worries AGENTHIDDENMCP", "hidden_from_agents": true}))
	if code != 201 {
		t.Fatalf("setup: %d %v", code, res)
	}
	hid := res["id"].(string)
	key := e.mintMCP(r.tok, "all", map[string]any{"scopes": []string{"read"}, "allowed_visibilities": []string{"family", "private"}})
	s := e.mcpConnect(key)
	var seenVisible bool
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"search", map[string]any{"archive": "family", "q": "farm"}},
		{"list_entries", map[string]any{"archive": "family"}},
		{"recent_changes", map[string]any{"archive": "family"}},
		{"get_card", map[string]any{"refs": []string{"timestamp:entry:" + vis, "timestamp:entry:" + hid}}},
	} {
		isErr, text := invP3Call(t, s, c.tool, c.args)
		if isErr {
			t.Errorf("%s -> tool error %s", c.tool, text)
			continue
		}
		if strings.Contains(text, vis) {
			seenVisible = true
		}
		if strings.Contains(text, hid) || strings.Contains(text, "AGENTHIDDENMCP") {
			t.Errorf("[§12.5][rule 32] MCP %s reveals the hidden entry: %s", c.tool, text)
		}
	}
	if !seenVisible {
		t.Fatalf("[RULE-23] no tool showed the visible entry; the check would pass vacuously")
	}
	hErr, hText := invP3Call(t, s, "get", map[string]any{"archive": "family", "id": hid})
	mErr, mText := invP3Call(t, s, "get", map[string]any{"archive": "family", "id": "01a00000-0000-7000-8000-000000000000"})
	if !hErr || hErr != mErr || hText != mText {
		t.Errorf("[§12.5][rule 8] get on a hidden entry %v %s; on a missing one %v %s", hErr, hText, mErr, mText)
	}
}
