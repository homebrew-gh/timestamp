package api

// Phase 3 target tests: the capture scope (SCHEMA §11.3). A person's own
// agent may file new entries, tagged as agent-filed, only into the archives
// and visibilities it was explicitly given, never beyond the person's own
// rights, and may do nothing else.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// mintToken mints a token as caller and returns (status, token).
func (e *invP2UpEnv) mintToken(caller string, body map[string]any) (int, string) {
	e.t.Helper()
	code, res := invStoreHTTP(e.t, e.r.ts.Client(), "POST", e.r.ts.URL+"/api/v1/auth/tokens", caller, body)
	tok, _ := res["token"].(string)
	return code, tok
}

func (e *invP2UpEnv) mustCapture(caller, label string, vis []string) string {
	e.t.Helper()
	code, tok := e.mintToken(caller, map[string]any{
		"kind": "api", "label": label, "scopes": []string{"capture"},
		"archive_ids": []string{e.r.archID}, "allowed_visibilities": vis,
	})
	if code != 201 || tok == "" {
		e.t.Fatalf("[P3-3][§11.3] mint capture token %q (archive family, %v) -> %d, want 201", label, vis, code)
	}
	return tok
}

func (e *invP2UpEnv) postEntry(tok string, body map[string]any) invP2UpResp {
	e.t.Helper()
	b, _ := json.Marshal(invStoreEntry(body))
	return e.send("POST", "/api/v1/archives/family/entries", tok, map[string]string{"Content-Type": "application/json"}, b)
}

// TestInvP3CaptureTokenMinting: capture needs explicit archives and
// visibilities and never covers after_death.
func TestInvP3CaptureTokenMinting(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P3-3][§11.3]"
	before := e.r.count(`SELECT COUNT(*) FROM auth_tokens WHERE kind IN ('api','mcp')`)
	bad := map[string]map[string]any{
		"archives omitted":     {"kind": "api", "label": "a", "scopes": []string{"capture"}, "allowed_visibilities": []string{"private"}},
		"archives wildcard":    {"kind": "api", "label": "a", "scopes": []string{"capture"}, "archive_ids": []string{"*"}, "allowed_visibilities": []string{"private"}},
		"visibility omitted":   {"kind": "api", "label": "a", "scopes": []string{"capture"}, "archive_ids": []string{e.r.archID}},
		"after_death":          {"kind": "api", "label": "a", "scopes": []string{"capture"}, "archive_ids": []string{e.r.archID}, "allowed_visibilities": []string{"private", "after_death"}},
		"mcp with write still": {"kind": "mcp", "label": "a", "scopes": []string{"capture", "write"}, "archive_ids": []string{e.r.archID}, "allowed_visibilities": []string{"private"}},
	}
	for name, b := range bad {
		if code, tok := e.mintToken(e.r.tok, b); code == 201 || tok != "" {
			t.Errorf("%s mint capture with %s -> %d, want 400 and no token", tag, name, code)
		}
	}
	if after := e.r.count(`SELECT COUNT(*) FROM auth_tokens WHERE kind IN ('api','mcp')`); after != before {
		t.Errorf("%s refused mints still created %d tokens", tag, after-before)
	}
	for _, kind := range []string{"api", "mcp"} {
		code, tok := e.mintToken(e.r.tok, map[string]any{"kind": kind, "label": "Hermes", "scopes": []string{"capture"}, "archive_ids": []string{e.r.archID}, "allowed_visibilities": []string{"private", "family"}})
		if code != 201 || tok == "" {
			t.Errorf("%s mint %s capture token with explicit archive and visibilities -> %d, want 201", tag, kind, code)
		}
	}
	// A capture token cannot mint tokens.
	capTok := e.mustCapture(e.r.tok, "Hermes", []string{"private"})
	if code, _ := e.mintToken(capTok, map[string]any{"kind": "api", "label": "x", "scopes": []string{"capture"}, "archive_ids": []string{e.r.archID}, "allowed_visibilities": []string{"private"}}); code == 201 {
		t.Errorf("%s a capture token minted another token", tag)
	}
}

// TestInvP3CaptureFilesTaggedEntries: a capture token files new entries
// (with uploaded audio and its own transcript), tagged agent:<label>, and
// only where it was allowed.
func TestInvP3CaptureFilesTaggedEntries(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P3-3][§11.3]"
	capTok := e.mustCapture(e.r.tok, "Hermes", []string{"private"})

	up := e.mustUpload(tag, "family", capTok, "memo.wav", invP2TxWAV("P3-CAPTURE-AUDIO"))
	res := e.postEntry(capTok, map[string]any{
		"type": "audio", "visibility": "private", "title": "CAPTURED-BY-AGENT",
		"media": []any{map[string]any{"upload_id": up, "role": "primary", "transcript": map[string]any{"text": "remember the lake", "source": "hermes"}}},
	})
	if res.code != 201 {
		t.Fatalf("%s capture token files a private audio entry -> %s, want 201", tag, res)
	}
	var created map[string]any
	_ = json.Unmarshal(res.body, &created)
	id, _ := created["id"].(string)
	var man map[string]any
	_ = json.Unmarshal(invP2UpRead(t, filepath.Join(e.r.entryDir(id), "entry.json")), &man)
	rev, _ := man["revision"].(map[string]any)
	if rev["drafted_by"] != "agent:Hermes" || rev["created_by_username"] != "sam" {
		t.Errorf("%s entry.json revision drafted_by %v created_by_username %v, want agent:Hermes and sam (the tag)", tag, rev["drafted_by"], rev["created_by_username"])
	}
	var dby string
	_ = e.r.db.QueryRow(`SELECT COALESCE(drafted_by,'') FROM entry_revisions WHERE entry_id = ? AND version = 1`, id).Scan(&dby)
	if dby != "agent:Hermes" {
		t.Errorf("%s entry_revisions.drafted_by = %q, want agent:Hermes", tag, dby)
	}
	if n := e.r.count(`SELECT COUNT(*) FROM drafts`); n != 0 {
		t.Errorf("%s capture made %d drafts; it files directly", tag, n)
	}
	if n := e.r.count(`SELECT COUNT(*) FROM media_assets WHERE entry_id = ? AND transcript_status = 'ready' AND transcript_model = 'client:hermes'`, id); n != 1 {
		t.Errorf("%s the agent's transcript did not land with the filed entry", tag)
	}

	// Not granted: family visibility, after_death, encryption, unlock, another archive.
	before := e.r.count(`SELECT COUNT(*) FROM entries`)
	for name, body := range map[string]map[string]any{
		"family (not granted)": {"visibility": "family", "title": "NOPE-1"},
		"after_death":          {"visibility": "after_death", "title": "NOPE-2"},
		"unlock":               {"visibility": "private", "title": "NOPE-3", "unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}},
		"encrypted":            {"visibility": "private", "title": "NOPE-4", "encryption_mode": "age"},
	} {
		if r := e.postEntry(capTok, body); r.code == 201 {
			t.Errorf("%s capture token filed an entry with %s -> %s, want refusal", tag, name, r)
		}
	}
	b, _ := json.Marshal(invStoreEntry(map[string]any{"visibility": "private", "title": "NOPE-5"}))
	if r := e.send("POST", "/api/v1/archives/"+invP2UpOtherSlug+"/entries", capTok, map[string]string{"Content-Type": "application/json"}, b); r.code == 201 {
		t.Errorf("%s capture token filed into an archive it was not given -> %s", tag, r)
	}
	if after := e.r.count(`SELECT COUNT(*) FROM entries`); after != before {
		t.Errorf("%s refused filings still created %d entries", tag, after-before)
	}
	if n := e.r.assertLiveEqualsRebuilt(id); n != 0 {
		t.Errorf("%s[RULE-2] live != rebuilt after a capture (%d diffs)", tag, n)
	}
}

// TestInvP3CaptureCannotDoAnythingElse: no reads, edits, deletes, shares,
// corrections or drafts; never beyond the person's own rights; and a
// runaway guard.
func TestInvP3CaptureCannotDoAnythingElse(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P3-3][§11.3]"
	capTok := e.mustCapture(e.r.tok, "Hermes", []string{"private", "family"})
	r := e.postEntry(capTok, map[string]any{"visibility": "family", "title": "FILED-FAMILY"})
	if r.code != 201 {
		t.Fatalf("%s setup: capture files a family entry -> %s, want 201", tag, r)
	}
	var created map[string]any
	_ = json.Unmarshal(r.body, &created)
	id, _ := created["id"].(string)
	samEntry := e.r.mustCreate(map[string]any{"visibility": "family", "title": "SAM-OWN"})
	dir := e.r.entryDir(id)
	manBefore := invP2UpRead(t, filepath.Join(dir, "entry.json"))

	checks := []struct {
		what, method, path string
		body               any
	}{
		{"list entries", "GET", "/api/v1/archives/family/entries", nil},
		{"read its own filing", "GET", "/api/v1/archives/family/entries/" + id, nil},
		{"revise its own filing", "PATCH", "/api/v1/archives/family/entries/" + id, map[string]any{"title": "CHANGED"}},
		{"revise sam's entry", "PATCH", "/api/v1/archives/family/entries/" + samEntry, map[string]any{"title": "CHANGED"}},
		{"delete its own filing", "DELETE", "/api/v1/archives/family/entries/" + id, nil},
		{"list drafts", "GET", "/api/v1/archives/family/drafts", nil},
		{"list tokens", "GET", "/api/v1/auth/tokens", nil},
		{"list invitations", "GET", "/api/v1/archives/family/invitations", nil},
		{"change family display defaults", "PUT", "/api/v1/archives/family/display-defaults", map[string]any{"theme": "plain"}},
	}
	for _, c := range checks {
		var b []byte
		hdr := map[string]string{}
		if c.body != nil {
			b, _ = json.Marshal(c.body)
			hdr["Content-Type"] = "application/json"
		}
		res := e.send(c.method, c.path, capTok, hdr, b)
		if res.code != 403 && res.code != 401 {
			t.Errorf("%s capture-only token: %s -> %s, want 403", tag, c.what, res)
		}
		if strings.Contains(string(res.body), "SAM-OWN") || strings.Contains(string(res.body), "FILED-FAMILY") {
			t.Errorf("%s capture-only token: %s returned entry content", tag, c.what)
		}
	}
	if got := invP2UpRead(t, filepath.Join(dir, "entry.json")); string(got) != string(manBefore) {
		t.Errorf("%s the filed entry changed after refused edits", tag)
	}

	// Never beyond the person: rita is a reader, so her capture token cannot file.
	ritaCap := e.mustCapture(e.rita, "rita-agent", []string{"family"})
	if res := e.postEntry(ritaCap, map[string]any{"visibility": "family", "title": "RITA-AGENT"}); res.code != 403 {
		t.Errorf("%s a reader's capture token files an entry -> %s, want 403 (a token never does more than its owner)", tag, res)
	}

	// Runaway guard: 200 per token per 24 hours.
	guard := e.mustCapture(e.r.tok, "bulk", []string{"private"})
	for i := 0; i < 200; i++ {
		if res := e.postEntry(guard, map[string]any{"visibility": "private", "title": "bulk"}); res.code != 201 {
			t.Fatalf("%s filing %d of 200 -> %s, want 201", tag, i+1, res)
		}
	}
	before := e.r.count(`SELECT COUNT(*) FROM entries`)
	if res := e.postEntry(guard, map[string]any{"visibility": "private", "title": "bulk"}); res.code != 429 || !invPrivExactError(string(res.body), "capture limit reached") {
		t.Errorf("%s the 201st filing in 24 hours -> %s, want 429 {\"error\":\"capture limit reached\"}", tag, res)
	}
	if after := e.r.count(`SELECT COUNT(*) FROM entries`); after != before {
		t.Errorf("%s the refused 201st filing still created an entry", tag)
	}
	if res := e.postEntry(capTok, map[string]any{"visibility": "private", "title": "other token"}); res.code != 201 {
		t.Errorf("%s the limit is per token: another capture token -> %s, want 201", tag, res)
	}
}

// TestInvP3CaptureMediaOnlyByUploadID verifies SCHEMA §11.3: capture tokens
// may attach media ONLY by upload_id and may not send non-empty unlock objects.
func TestInvP3CaptureMediaOnlyByUploadID(t *testing.T) {
	e := invP2UpSetup(t)
	capTok := e.mustCapture(e.r.tok, "media-check", []string{"private"})
	sha := strings.Repeat("a", 64)
	cases := []struct {
		name string
		body map[string]any
	}{
		{"local relpath without upload_id", map[string]any{
			"visibility": "private", "title": "bad1",
			"media": []any{map[string]any{"role": "primary", "origin": "local", "original_relpath": "entry.json", "mime": "audio/ogg", "bytes": 1, "sha256": sha}},
		}},
		{"external immich without upload_id", map[string]any{
			"visibility": "private", "title": "bad2",
			"media": []any{map[string]any{"role": "primary", "origin": "immich", "external_ref": "immich-1", "mime": "image/jpeg", "bytes": 1, "sha256": sha}},
		}},
		{"upload_id combined with original_relpath", map[string]any{
			"visibility": "private", "title": "bad3",
			"media": []any{map[string]any{"upload_id": "0195a8b3-0000-7000-8000-000000000001", "role": "primary", "original_relpath": "entry.json"}},
		}},
		{"non-empty unlock without at_utc", map[string]any{
			"visibility": "private", "title": "bad4",
			"unlock": map[string]any{"note": "future"},
		}},
	}
	before := e.r.count(`SELECT COUNT(*) FROM entries`)
	for _, tc := range cases {
		res := e.postEntry(capTok, tc.body)
		if res.code != 400 {
			t.Errorf("[§11.3] %s -> %s, want 400", tc.name, res)
		}
	}
	if after := e.r.count(`SELECT COUNT(*) FROM entries`); after != before {
		t.Errorf("[§11.3] refused capture filings created %d entries", after-before)
	}
}
