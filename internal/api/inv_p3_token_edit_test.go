package api

// Phase 3 target tests: editing an agent key's access (SCHEMA §11.9). A
// person changes what one of their own keys may do without re-issuing it:
// the change applies on the key's next request, an edit can never give a key
// more than minting could, a refused edit changes nothing, and someone else's
// key answers exactly like a missing one.

import (
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
)

const invP3EditTag = "[P3-9][§11.9]"

// patchToken sends PATCH /api/v1/auth/tokens/{id} as caller with a raw JSON body.
func (e *invP2UpEnv) patchToken(caller, id, rawBody string) invP2UpResp {
	e.t.Helper()
	return e.send("PATCH", "/api/v1/auth/tokens/"+id, caller, map[string]string{"Content-Type": "application/json"}, []byte(rawBody))
}

// mintKey mints a key as caller and returns (id, secret).
func (e *invP2UpEnv) mintKey(caller string, body map[string]any) (string, string) {
	e.t.Helper()
	code, res := invStoreHTTP(e.t, e.r.ts.Client(), "POST", e.r.ts.URL+"/api/v1/auth/tokens", caller, body)
	id, _ := res["id"].(string)
	tok, _ := res["token"].(string)
	if code != 201 || id == "" || tok == "" {
		e.t.Fatalf("%s setup: mint %v -> %d %v", invP3EditTag, body, code, res)
	}
	return id, tok
}

// tokenRow is the stored access of one key, exactly as the database holds it.
func (e *invP2UpEnv) tokenRow(id string) string {
	e.t.Helper()
	var kind, label, arch, vis, sc, hash string
	var exp, pk *string
	err := e.r.db.QueryRow(`SELECT kind, label, archive_ids_json, allowed_visibilities_json, scopes_json, token_hash, expires_utc, signed_in_with_pubkey FROM auth_tokens WHERE id = ?`, id).
		Scan(&kind, &label, &arch, &vis, &sc, &hash, &exp, &pk)
	if err != nil {
		return "missing: " + err.Error()
	}
	d := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	return strings.Join([]string{kind, label, arch, vis, sc, hash, d(exp), d(pk)}, "|")
}

// archiveSlugsFor lists the archive slugs key sees through GET /api/v1/archives.
func (e *invP2UpEnv) archiveSlugsFor(key string) []string {
	e.t.Helper()
	res := e.get(key, "/api/v1/archives")
	if res.code != 200 {
		return nil
	}
	var body struct {
		Archives []struct {
			Slug string `json:"slug"`
		} `json:"archives"`
	}
	_ = json.Unmarshal(res.body, &body)
	var out []string
	for _, a := range body.Archives {
		out = append(out, a.Slug)
	}
	sort.Strings(out)
	return out
}

func (e *invP2UpEnv) archiveID(slug string) string {
	e.t.Helper()
	var id string
	if err := e.r.db.QueryRow(`SELECT id FROM archives WHERE slug = ?`, slug).Scan(&id); err != nil {
		e.t.Fatalf("setup: archive %s: %v", slug, err)
	}
	return id
}

func invP3EditJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestInvP3TokenEditAppliesOnNextRequest: archives, visibilities, scopes and
// the label all change in place. The same secret keeps working, and every
// change, widening or narrowing, is in force on the key's very next request,
// over HTTP and over an open MCP session alike.
func TestInvP3TokenEditAppliesOnNextRequest(t *testing.T) {
	e := invP2UpSetup(t)
	fam, other := e.r.archID, e.archiveID(invP2UpOtherSlug)
	id, key := e.mintKey(e.r.tok, map[string]any{"kind": "mcp", "label": "Hermes", "scopes": []string{"read"},
		"archive_ids": []string{fam}, "allowed_visibilities": []string{"family"}})
	hashBefore := e.tokenRow(id)

	if got := e.archiveSlugsFor(key); !slices.Equal(got, []string{"family"}) {
		t.Fatalf("%s setup: the key sees %v, want [family]", invP3EditTag, got)
	}
	s := e.mcpConnect(key)
	countArchives := func() int {
		isErr, text := invP3Call(t, s, "list_archives", map[string]any{})
		if isErr {
			t.Fatalf("%s list_archives failed: %s", invP3EditTag, text)
		}
		data, _ := invP3Data(t, "list_archives", text).(map[string]any)
		arr, _ := data["archives"].([]any)
		return len(arr)
	}
	if n := countArchives(); n != 1 {
		t.Fatalf("%s setup: MCP list_archives shows %d archives, want 1", invP3EditTag, n)
	}

	// Widen archives: the response is the key's view, never its secret.
	res := e.patchToken(e.r.tok, id, invP3EditJSON(map[string]any{"archive_ids": []string{fam, other}}))
	if res.code != 200 {
		t.Fatalf("%s add an archive -> %s, want 200", invP3EditTag, res)
	}
	var view map[string]any
	_ = json.Unmarshal(res.body, &view)
	if _, has := view["token"]; has {
		t.Errorf("%s the edit response carries a token field; a key's secret is shown only at minting", invP3EditTag)
	}
	if view["id"] != id || view["kind"] != "mcp" || view["label"] != "Hermes" {
		t.Errorf("%s the edit response is not the key's view: %v", invP3EditTag, view)
	}
	if got := e.archiveSlugsFor(key); !slices.Equal(got, []string{"family", invP2UpOtherSlug}) {
		t.Errorf("%s after adding %s the key sees %v on its next request", invP3EditTag, invP2UpOtherSlug, got)
	}
	if n := countArchives(); n != 2 {
		t.Errorf("%s after adding an archive, the open MCP session's next list_archives shows %d, want 2", invP3EditTag, n)
	}

	// Visibilities: a private entry appears only once private is granted.
	priv := e.postEntry(e.r.tok, map[string]any{"visibility": "private", "title": "edit-priv"})
	if priv.code != 201 {
		t.Fatalf("%s setup: private entry -> %s", invP3EditTag, priv)
	}
	if r := e.get(key, "/api/v1/archives/family/entries"); r.code != 200 || strings.Contains(string(r.body), "edit-priv") {
		t.Fatalf("%s setup: a family-only key listed the private entry: %s", invP3EditTag, r)
	}
	if r := e.patchToken(e.r.tok, id, `{"allowed_visibilities":["family","private"]}`); r.code != 200 {
		t.Fatalf("%s add private -> %s", invP3EditTag, r)
	}
	if r := e.get(key, "/api/v1/archives/family/entries"); r.code != 200 || !strings.Contains(string(r.body), "edit-priv") {
		t.Errorf("%s after adding private, the key's next list does not show the private entry: %s", invP3EditTag, r)
	}

	// Scopes and label: add capture, file an entry tagged with the new label.
	if r := e.postEntry(key, map[string]any{"visibility": "family", "title": "too early"}); r.code != 403 {
		t.Errorf("%s a read-only key filed an entry: %s", invP3EditTag, r)
	}
	r := e.patchToken(e.r.tok, id, invP3EditJSON(map[string]any{"label": "Hermes 2", "scopes": []string{"read", "capture"},
		"archive_ids": []string{fam}, "allowed_visibilities": []string{"family"}}))
	if r.code != 200 {
		t.Fatalf("%s add capture with explicit archives and visibilities -> %s, want 200", invP3EditTag, r)
	}
	filed := e.postEntry(key, map[string]any{"visibility": "family", "title": "filed after edit"})
	if filed.code != 201 {
		t.Fatalf("%s after adding capture the key could not file: %s", invP3EditTag, filed)
	}
	var fe struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(filed.body, &fe)
	if got := e.r.count(`SELECT COUNT(*) FROM entry_revisions WHERE entry_id = ? AND drafted_by = 'agent:Hermes 2'`, fe.ID); got != 1 {
		t.Errorf("%s the entry filed after renaming is not tagged agent:Hermes 2", invP3EditTag)
	}
	// Narrowing: the other archive and private are gone on the next request.
	if got := e.archiveSlugsFor(key); !slices.Equal(got, []string{"family"}) {
		t.Errorf("%s after narrowing to family the key still sees %v", invP3EditTag, got)
	}
	if r := e.get(key, "/api/v1/archives/family/entries"); strings.Contains(string(r.body), "edit-priv") {
		t.Errorf("%s after removing private the key still lists the private entry", invP3EditTag)
	}
	if n := countArchives(); n != 1 {
		t.Errorf("%s after narrowing, the open MCP session's next list_archives shows %d, want 1", invP3EditTag, n)
	}
	// Remove capture again: filing stops at once.
	if r := e.patchToken(e.r.tok, id, `{"scopes":["read"]}`); r.code != 200 {
		t.Fatalf("%s remove capture -> %s", invP3EditTag, r)
	}
	if r := e.postEntry(key, map[string]any{"visibility": "family", "title": "after removal"}); r.code != 403 {
		t.Errorf("%s after removing capture the key still files: %s", invP3EditTag, r)
	}

	// The secret, kind, expiry and sign-in binding never change.
	after := strings.Split(e.tokenRow(id), "|")
	before := strings.Split(hashBefore, "|")
	if after[0] != before[0] || after[5] != before[5] || after[6] != before[6] || after[7] != before[7] {
		t.Errorf("%s an edit changed the key's kind, secret, expiry or sign-in binding: %v -> %v", invP3EditTag, before, after)
	}
	// The list shows the edited access.
	code, list := invStoreHTTP(t, e.r.ts.Client(), "GET", e.r.ts.URL+"/api/v1/auth/tokens", e.r.tok, nil)
	if code != 200 || !strings.Contains(invP3EditJSON(list), `"label":"Hermes 2"`) {
		t.Errorf("%s GET /api/v1/auth/tokens does not show the edited key: %d %v", invP3EditTag, code, list)
	}
}

// TestInvP3TokenEditRefusesWhatMintingRefuses: every edit that would leave the
// key in a state minting refuses is refused, and the stored key is unchanged
// byte for byte, so a refused edit never half-applies.
func TestInvP3TokenEditRefusesWhatMintingRefuses(t *testing.T) {
	e := invP2UpSetup(t)
	fam, other := e.r.archID, e.archiveID(invP2UpOtherSlug)
	type keyKind int
	const (
		plainMCP keyKind = iota
		captureAPI
		peerApp
		alexCapture
	)
	mint := func(k keyKind) (caller, id string) {
		switch k {
		case plainMCP:
			id, _ = e.mintKey(e.r.tok, map[string]any{"kind": "mcp", "label": "m", "scopes": []string{"read"}})
			return e.r.tok, id
		case captureAPI:
			id, _ = e.mintKey(e.r.tok, map[string]any{"kind": "api", "label": "c", "scopes": []string{"capture"},
				"archive_ids": []string{fam}, "allowed_visibilities": []string{"family"}})
			return e.r.tok, id
		case peerApp:
			id, _ = e.mintKey(e.r.tok, map[string]any{"kind": "peer_app", "label": "p", "scopes": []string{"read"}})
			return e.r.tok, id
		default:
			id, _ = e.mintKey(e.alex, map[string]any{"kind": "mcp", "label": "a", "scopes": []string{"capture"},
				"archive_ids": []string{fam}, "allowed_visibilities": []string{"family"}})
			return e.alex, id
		}
	}
	cases := []struct {
		name string
		key  keyKind
		body string
		want int
	}{
		{"empty body", plainMCP, `{}`, 400},
		{"not JSON", plainMCP, `{"label":`, 400},
		{"kind is not editable", plainMCP, `{"kind":"api"}`, 400},
		{"expiry is not editable", plainMCP, `{"ttl_seconds":60}`, 400},
		{"the secret is not editable", plainMCP, `{"token":"x"}`, 400},
		{"unknown field", plainMCP, `{"label":"x","admin":true}`, 400},
		{"blank label", plainMCP, `{"label":"  "}`, 400},
		{"empty scopes", plainMCP, `{"scopes":[]}`, 400},
		{"empty archives (never means all)", plainMCP, `{"archive_ids":[]}`, 400},
		{"empty visibilities", plainMCP, `{"allowed_visibilities":[]}`, 400},
		{"unknown scope", plainMCP, `{"scopes":["read","root"]}`, 400},
		{"unknown visibility", plainMCP, `{"allowed_visibilities":["secret"]}`, 400},
		{"write on an mcp key", plainMCP, `{"scopes":["read","write"]}`, 400},
		{"write on a peer_app key", peerApp, `{"scopes":["write"]}`, 400},
		{"capture on a peer_app key", peerApp, `{"scopes":["capture"],"archive_ids":["` + fam + `"],"allowed_visibilities":["family"]}`, 400},
		{"capture added without archives or visibilities", plainMCP, `{"scopes":["read","capture"]}`, 400},
		{"capture added without visibilities", plainMCP, `{"scopes":["capture"],"archive_ids":["` + fam + `"]}`, 400},
		{"capture added with a wildcard archive", plainMCP, `{"scopes":["capture"],"archive_ids":["*"],"allowed_visibilities":["family"]}`, 400},
		{"capture key widened to all archives", captureAPI, `{"archive_ids":["*"]}`, 400},
		{"capture key given after_death", captureAPI, `{"allowed_visibilities":["family","after_death"]}`, 400},
		{"capture added with after_death", plainMCP, `{"scopes":["capture"],"archive_ids":["` + fam + `"],"allowed_visibilities":["after_death"]}`, 400},
		{"capture into an archive the person is not in", alexCapture, `{"archive_ids":["` + fam + `","` + other + `"]}`, 403},
	}
	if len(cases) < 20 {
		t.Fatalf("%s coverage guard: only %d refusal cases", invP3EditTag, len(cases))
	}
	ran := 0
	for _, c := range cases {
		caller, id := mint(c.key)
		before := e.tokenRow(id)
		if strings.HasPrefix(before, "missing") {
			t.Fatalf("%s setup: %s: minted key not stored", invP3EditTag, c.name)
		}
		res := e.patchToken(caller, id, c.body)
		if res.code != c.want {
			t.Errorf("%s %s: PATCH %s -> %s, want %d", invP3EditTag, c.name, c.body, res, c.want)
		}
		if after := e.tokenRow(id); after != before {
			t.Errorf("%s %s: a refused edit changed the stored key:\n before %s\n after  %s", invP3EditTag, c.name, before, after)
		}
		ran++
	}
	if ran != len(cases) {
		t.Fatalf("%s coverage guard: ran %d of %d cases", invP3EditTag, ran, len(cases))
	}
	// Positive control: the same key kinds accept a valid edit, so the
	// refusals above are about the bodies, not the keys.
	for _, k := range []keyKind{plainMCP, captureAPI, peerApp, alexCapture} {
		caller, id := mint(k)
		if r := e.patchToken(caller, id, `{"label":"renamed"}`); r.code != 200 {
			t.Errorf("%s positive control: renaming key kind %d -> %s, want 200", invP3EditTag, k, r)
		}
	}
}

// TestInvP3TokenEditOnlyOwnKeys: only the person's own api, mcp and peer_app
// keys can be edited, only from a human session. Someone else's key, a
// session, a revoked key and a missing id answer byte-identically, and no
// key can edit itself or another key.
func TestInvP3TokenEditOnlyOwnKeys(t *testing.T) {
	e := invP2UpSetup(t)
	samID, samKey := e.mintKey(e.r.tok, map[string]any{"kind": "api", "label": "sam", "scopes": []string{"read", "write"}})
	alexID, _ := e.mintKey(e.alex, map[string]any{"kind": "mcp", "label": "alex", "scopes": []string{"read"}})
	revID, _ := e.mintKey(e.r.tok, map[string]any{"kind": "mcp", "label": "gone", "scopes": []string{"read"}})
	if c, _ := invStoreHTTP(t, e.r.ts.Client(), "DELETE", e.r.ts.URL+"/api/v1/auth/tokens/"+revID, e.r.tok, nil); c != 204 {
		t.Fatalf("%s setup: revoke -> %d", invP3EditTag, c)
	}
	var sessID string
	if err := e.r.db.QueryRow(`SELECT id FROM auth_tokens WHERE user_id = ? AND kind = 'session' LIMIT 1`, e.r.samID).Scan(&sessID); err != nil {
		t.Fatalf("%s setup: no session row for sam: %v", invP3EditTag, err)
	}
	alexBefore, sessBefore := e.tokenRow(alexID), e.tokenRow(sessID)

	body := `{"label":"taken over"}`
	missing := e.patchToken(e.r.tok, "01900000-0000-7000-8000-000000000000", body)
	if missing.code != 404 || !invPrivExactError(string(missing.body), "not found") {
		t.Fatalf("%s a missing key id -> %s, want 404 {\"error\":\"not found\"}", invP3EditTag, missing)
	}
	for what, tid := range map[string]string{"someone else's key": alexID, "a session": sessID, "a revoked key": revID} {
		r := e.patchToken(e.r.tok, tid, body)
		if r.code != missing.code || string(r.body) != string(missing.body) || r.hdr.Get("Content-Type") != missing.hdr.Get("Content-Type") {
			t.Errorf("%s editing %s -> %s, want byte-identical to a missing id (%s)", invP3EditTag, what, r, missing)
		}
	}
	if e.tokenRow(alexID) != alexBefore || e.tokenRow(sessID) != sessBefore {
		t.Errorf("%s a refused edit of another key or a session changed it", invP3EditTag)
	}
	// A key, even one with write, can't edit keys (itself included).
	for what, tid := range map[string]string{"itself": samID, "another key": alexID} {
		if r := e.patchToken(samKey, tid, body); r.code != http.StatusForbidden {
			t.Errorf("%s an api key editing %s -> %s, want 403", invP3EditTag, what, r)
		}
	}
	if !strings.Contains(e.tokenRow(samID), "|sam|") {
		t.Errorf("%s a key renamed itself", invP3EditTag)
	}
}
