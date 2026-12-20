package api

// Phase 4 target tests: hiding an entry from agents (SCHEMA §12.5,
// INVARIANTS rule 32; Sam, 19 Dec 2026). A hidden entry is missing to every
// key, the owner's own included, while the people who can see it still do.
// Only the owner, signed in, sets it; keys that had the entry get a removal
// in the feed; server-side embedding and transcription still run so people
// find it by meaning, while keys never do. The by-ID routes are swept by
// TestInvPrivHiddenEqualsMissingSweep and the lists by
// TestInvPrivReadPathsNeverRevealHidden, whose tables include hidden entries.

import (
	"fmt"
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

// TestInvP4AgentHiddenRemovalsNoLeak verifies SCHEMA §12.2 & §12.5 (rule 32):
// - hard-deleting or narrowing an already agent-hidden entry sends NO removal to keys
// - re-sharing a private entry whose hidden_from_agents turned on removes it from keys
// - startup reconcile flipping hidden_from_agents on disk emits a removal to keys
func TestInvP4AgentHiddenRemovalsNoLeak(t *testing.T) {
	e := invPrivSetup(t)
	samKey := e.mint(map[string]any{"kind": "mcp", "label": "sam all", "allowed_visibilities": []string{"family", "public", "private"}, "scopes": []string{"read"}})
	alexKey := doJSONToken(t, e, e.alex, map[string]any{"kind": "mcp", "label": "alex", "scopes": []string{"read"}})

	// Entries created already hidden from agents.
	hidFamHard := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "hid-fam-hard", "hidden_from_agents": true})
	hidFamNar := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "hid-fam-nar", "hidden_from_agents": true})
	hidPrivHard := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "hid-priv-hard", "hidden_from_agents": true})
	// Private entry shared to family, then hidden and re-shared.
	src := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "shared-src"})
	shared := e.mustOK(201, "POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 1})["id"].(string)
	// Disk-flipped entries (valid true and unreadable fail-closed "yes"), plus one always-visible entry.
	e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "always-visible"})
	diskTrue := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "disk-true"})
	diskOdd := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "disk-odd"})

	clients := []*p4Sync{e.p4Client("sam", e.sam), e.p4Client("alex", e.alex), e.p4Client("sam key", samKey), e.p4Client("alex key", alexKey)}
	for _, c := range clients {
		c.run(t, 500)
		c.mustMatchListing(t, "baseline")
	}

	// 1. Hard-delete and narrow already agent-hidden entries.
	e.mustOK(204, "DELETE", "/entries/"+hidFamHard+"?hard=true", e.sam, nil)
	e.mustOK(204, "DELETE", "/entries/"+hidPrivHard+"?hard=true", e.sam, nil)
	e.mustOK(200, "PATCH", "/entries/"+hidFamNar, e.sam, map[string]any{"expected_revision": 1, "visibility": "private"})

	for _, c := range clients {
		items := c.run(t, 500)
		c.mustMatchListing(t, "after deleting/narrowing already hidden")
		isKey := strings.HasSuffix(c.name, "key")
		removed := map[string]bool{}
		for _, it := range items {
			if it.kind == "removed" {
				removed[it.id] = true
			}
		}
		if isKey {
			for _, id := range []string{hidFamHard, hidFamNar, hidPrivHard} {
				if removed[id] {
					t.Errorf("[§12.5][rule 32] %s got a removal for already-hidden entry %s", c.name, id)
				}
			}
		} else {
			if !removed[hidFamHard] {
				t.Errorf("[§12.2] %s (person) missed hard-delete removal for %s", c.name, hidFamHard)
			}
			if c.name == "alex" && !removed[hidFamNar] {
				t.Errorf("[§12.2] alex missed narrowing removal for %s", hidFamNar)
			}
			if c.name == "sam" && !removed[hidPrivHard] {
				t.Errorf("[§12.2] sam missed hard-delete removal for %s", hidPrivHard)
			}
		}
	}

	// 2. Turn on hidden_from_agents on src and re-share to existing family copy.
	e.mustOK(200, "PATCH", "/entries/"+src, e.sam, map[string]any{"expected_revision": 1, "hidden_from_agents": true})
	e.mustOK(200, "POST", "/entries/"+src+"/share", e.sam, map[string]any{"expected_revision": 2})
	for _, c := range clients {
		items := c.run(t, 500)
		c.mustMatchListing(t, "after re-share hidden_from_agents")
		isKey := strings.HasSuffix(c.name, "key")
		removed := map[string]bool{}
		for _, it := range items {
			if it.kind == "removed" {
				removed[it.id] = true
			}
		}
		if isKey && !removed[shared] {
			t.Errorf("[§12.5][rule 32] %s got no removal for re-shared copy %s", c.name, shared)
		}
		if !isKey && removed[shared] {
			t.Errorf("[§12.5] person %s got unexpected removal for re-shared copy %s", c.name, shared)
		}
	}

	// 3. Flip hidden_from_agents on disk and restart (reconcile).
	e.editManifest(diskTrue, func(m map[string]any) { m["hidden_from_agents"] = true })
	e.editManifest(diskOdd, func(m map[string]any) { m["hidden_from_agents"] = "yes" })
	e.restart()
	for _, c := range clients {
		items := c.run(t, 500)
		c.mustMatchListing(t, "after disk reconcile hidden_from_agents")
		isKey := strings.HasSuffix(c.name, "key")
		removed := map[string]bool{}
		for _, it := range items {
			if it.kind == "removed" {
				removed[it.id] = true
			}
		}
		if isKey {
			if !removed[diskTrue] || !removed[diskOdd] {
				t.Errorf("[§12.5][rule 32] %s missed reconcile removal for diskTrue=%v diskOdd=%v", c.name, removed[diskTrue], removed[diskOdd])
			}
		} else {
			if removed[diskTrue] || removed[diskOdd] {
				t.Errorf("[§12.5] person %s got unexpected reconcile removal for disk-hidden entries", c.name)
			}
		}
	}
}

// TestInvP4AgentHiddenDraftsRestoreAndMetadata verifies SCHEMA §12.2, §12.4, §12.5:
// - PUT /drafts/{id} from a key refuses hidden_from_agents
// - drafts targeting an entry later hidden disappear from GET/PUT/DELETE/Done for keys
// - POST /entries/{id}/restore by an api write key returns missing 404 on hidden entries
// - GET /entries omits shared_from_entry_id when the private source is hidden from agents
// - GET /entries/{id} filters links targeting hidden entries (agent-hidden or private)
// - /changes rejects a person cursor used by a key (and vice versa) with 410 resync
func TestInvP4AgentHiddenDraftsRestoreAndMetadata(t *testing.T) {
	e := invPrivSetup(t)
	mcpKey := e.mint(map[string]any{"kind": "mcp", "label": "mcp-draft", "allowed_visibilities": []string{"family", "public", "private"}, "scopes": []string{"read", "draft"}})
	apiWriteKey := e.mint(map[string]any{"kind": "api", "label": "api-rw", "allowed_visibilities": []string{"family", "public", "private"}, "scopes": []string{"read", "write", "draft"}})

	plain := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "plain"})
	dr := e.mustOK(201, "POST", "/drafts", mcpKey, map[string]any{
		"record_type": "entry",
		"content":     map[string]any{"visibility": "family", "title": "benign"},
	})
	draftID := dr["id"].(string)

	// 1. PUT /drafts/{id} from keys refuses hidden_from_agents.
	for name, tok := range map[string]string{"mcp": mcpKey, "api": apiWriteKey} {
		if name == "api" {
			adr := e.mustOK(201, "POST", "/drafts", apiWriteKey, map[string]any{
				"record_type": "entry",
				"content":     map[string]any{"visibility": "family", "title": "api-benign"},
			})
			code, body := e.raw("PUT", "/drafts/"+adr["id"].(string), tok, map[string]any{
				"content": map[string]any{"visibility": "family", "title": "api-benign", "hidden_from_agents": true},
			})
			if code != 400 || !invPrivExactError(body, invAHErr) {
				t.Errorf("[§12.5][rule 32] %s PUT /drafts with hidden_from_agents -> %d %s, want 400 %q", name, code, invPrivTrunc(body), invAHErr)
			}
			continue
		}
		code, body := e.raw("PUT", "/drafts/"+draftID, tok, map[string]any{
			"content": map[string]any{"visibility": "family", "title": "benign", "hidden_from_agents": false},
		})
		if code != 400 || !invPrivExactError(body, invAHErr) {
			t.Errorf("[§12.5][rule 32] %s PUT /drafts with hidden_from_agents -> %d %s, want 400 %q", name, code, invPrivTrunc(body), invAHErr)
		}
	}

	// 2. Draft targeting an entry later hidden from agents disappears for keys (incl. Done on read_only).
	target := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "later-hidden"})
	tdr := e.mustOK(201, "POST", "/drafts", apiWriteKey, map[string]any{
		"record_type":   "entry",
		"target_id":     target,
		"base_revision": 1,
		"content":       map[string]any{"title": "edit"},
	})
	tdrID := tdr["id"].(string)
	e.mustOK(200, "PATCH", "/entries/"+target, e.sam, map[string]any{"expected_revision": 1, "hidden_from_agents": true})
	_, dlist := e.js("GET", "/drafts", apiWriteKey, nil)
	for _, x := range invPrivList(dlist, "drafts") {
		if m, _ := x.(map[string]any); m["id"] == tdrID {
			t.Errorf("[§12.5][rule 32] GET /drafts still listed draft targeting agent-hidden entry %s", target)
		}
	}
	mc, mb := e.raw("DELETE", "/drafts/"+invPrivFakeEntryID, apiWriteKey, nil)
	if c, b := e.raw("PUT", "/drafts/"+tdrID, apiWriteKey, map[string]any{"content": map[string]any{"title": "x"}}); c != mc || b != mb {
		t.Errorf("[§12.5][rule 8] PUT draft on hidden entry -> %d %s; missing -> %d %s", c, invPrivTrunc(b), mc, invPrivTrunc(mb))
	}
	if c, b := e.raw("DELETE", "/drafts/"+tdrID, apiWriteKey, nil); c != mc || b != mb {
		t.Errorf("[§12.5][rule 8] DELETE draft on hidden entry -> %d %s; missing -> %d %s", c, invPrivTrunc(b), mc, invPrivTrunc(mb))
	}
	if _, err := e.db.Exec(`UPDATE entries SET read_only = 1 WHERE id = ?`, target); err != nil {
		t.Fatal(err)
	}
	dmc, dmb := e.raw("POST", "/drafts/"+invPrivFakeEntryID+"/done", apiWriteKey, nil)
	if c, b := e.raw("POST", "/drafts/"+tdrID+"/done", apiWriteKey, nil); c != dmc || b != dmb {
		t.Errorf("[§12.5][rule 8] POST draft done on read-only hidden entry -> %d %s; missing -> %d %s", c, invPrivTrunc(b), dmc, invPrivTrunc(dmb))
	}

	// 3. POST /entries/{id}/restore by api write key returns missing 404 on hidden entry.
	softHid := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "soft-hid", "hidden_from_agents": true})
	e.mustOK(204, "DELETE", "/entries/"+softHid, e.sam, nil)
	rmc, rmb := e.raw("POST", "/entries/"+invPrivFakeEntryID+"/restore", apiWriteKey, nil)
	if c, b := e.raw("POST", "/entries/"+softHid+"/restore", apiWriteKey, nil); c != rmc || b != rmb {
		t.Errorf("[§12.5][rule 8] api key restore hidden entry -> %d %s; missing -> %d %s", c, invPrivTrunc(b), rmc, invPrivTrunc(rmb))
	}
	e.mustOK(200, "POST", "/entries/"+softHid+"/restore", e.sam, nil)

	// 4. GET /entries omits shared_from_entry_id when the private source is hidden from agents.
	privSrc := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "priv-src-hid"})
	pubCopy := e.mustOK(201, "POST", "/entries/"+privSrc+"/share", e.sam, map[string]any{"expected_revision": 1})["id"].(string)
	e.mustOK(200, "PATCH", "/entries/"+privSrc, e.sam, map[string]any{"expected_revision": 1, "hidden_from_agents": true})
	_, listRes := e.js("GET", "/entries", apiWriteKey, nil)
	for _, x := range invPrivList(listRes, "entries") {
		if m, _ := x.(map[string]any); m["id"] == pubCopy {
			if sf, exists := m["shared_from_entry_id"]; exists && sf != nil {
				t.Errorf("[§12.5][rule 32] GET /entries leaked hidden source shared_from_entry_id=%v on %s", sf, pubCopy)
			}
		}
	}

	// 5. GET /entries/{id} filters links targeting hidden entries (agent-hidden for keys, narrowed for others).
	hidTarget := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "hid-link-target", "hidden_from_agents": true})
	narTarget := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "nar-link-target"})
	linker := e.mustEntry(e.sam, map[string]any{
		"visibility": "family",
		"title":      "linker",
		"links": []any{
			map[string]any{"ref": "timestamp:entry:" + hidTarget, "relation": "related"},
			map[string]any{"ref": "timestamp:entry:" + narTarget, "relation": "related"},
			map[string]any{"ref": "cypherlog:item:1", "relation": "related"},
		},
	})
	e.mustOK(200, "PATCH", "/entries/"+narTarget, e.sam, map[string]any{"expected_revision": 1, "visibility": "private"})
	// Owner session sees all three links.
	_, samDet := e.js("GET", "/entries/"+linker, e.sam, nil)
	if !strings.Contains(fmt.Sprint(samDet), hidTarget) || !strings.Contains(fmt.Sprint(samDet), narTarget) {
		t.Fatalf("setup: owner GET /entries/{id} should see own links")
	}
	// Owner's agent key must NOT see hidTarget link, still sees narTarget and external.
	_, keyDet := e.js("GET", "/entries/"+linker, apiWriteKey, nil)
	if strings.Contains(fmt.Sprint(keyDet), hidTarget) {
		t.Errorf("[§12.5][rule 32] key GET /entries/{id} leaked link to hidden_from_agents entry %s", hidTarget)
	}
	if !strings.Contains(fmt.Sprint(keyDet), "cypherlog:item:1") {
		t.Errorf("key GET /entries/{id} dropped external link")
	}
	// Another member must NOT see narTarget link.
	_, alexDet := e.js("GET", "/entries/"+linker, e.alex, nil)
	if strings.Contains(fmt.Sprint(alexDet), narTarget) {
		t.Errorf("[§12.4][rule 9] alex GET /entries/{id} leaked link to narrowed private entry %s", narTarget)
	}
	if !strings.Contains(fmt.Sprint(alexDet), hidTarget) {
		t.Errorf("alex (person) should still see link to %s", hidTarget)
	}

	// 6. Person cursor reused by key (and vice versa) -> 410 resync.
	_, _ = plain, draftID
	_, personNow := e.js("GET", "/changes?start=now", e.sam, nil)
	_, keyNow := e.js("GET", "/changes?start=now", apiWriteKey, nil)
	pCur := personNow["next_cursor"].(string)
	kCur := keyNow["next_cursor"].(string)
	if c, b := e.raw("GET", "/changes?cursor="+pCur, apiWriteKey, nil); c != 410 || !invPrivExactError(b, "resync") {
		t.Errorf("[§12.2][§12.5] key reusing person cursor -> %d %s, want 410 resync", c, invPrivTrunc(b))
	}
	if c, b := e.raw("GET", "/changes?cursor="+kCur, e.sam, nil); c != 410 || !invPrivExactError(b, "resync") {
		t.Errorf("[§12.2][§12.5] person reusing key cursor -> %d %s, want 410 resync", c, invPrivTrunc(b))
	}
}
