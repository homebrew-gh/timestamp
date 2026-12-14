package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

// TestInvStoreArchiveJSONFallbackKeepsMembers: a missing or hand-broken
// archive.json must never remove members (everyone would get 404), must never
// cascade-delete [db] state, and must leave a usable archive.json behind so the
// next rebuild from disk alone still knows the members (R3-N2, R2-B7, R1-#9).
// Only a missing archive.json is regenerated; an unparseable one stays
// byte-identical in place with a copy in quarantine (SCHEMA §6, rule 1).
func TestInvStoreArchiveJSONFallbackKeepsMembers(t *testing.T) {
	for _, mode := range []string{"missing", "typo", "empty"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := invStoreNewRig(t)
			code, alexTok := r.inviteMember("alex")
			r.mustOK("invite alex", code, nil, 201)
			id := r.mustCreate(map[string]any{"visibility": "family", "title": "family entry"})
			code, res := r.do("POST", "/drafts", map[string]any{"record_type": "entry", "content": invStoreEntry(map[string]any{"visibility": "private", "title": "WIP"})})
			r.mustOK("draft", code, res, 201)
			code, res = r.do("PUT", "/preferences", map[string]any{"theme": "heirloom"})
			r.mustOK("prefs", code, res, 200, 204)
			code, res = r.do("POST", "/invitations", map[string]any{"role": "contributor", "email": "later@example.com"})
			r.mustOK("pending invite", code, res, 201)
			counts := func() [4]int {
				return [4]int{r.count(`SELECT count(*) FROM archive_members`), r.count(`SELECT count(*) FROM drafts`),
					r.count(`SELECT count(*) FROM user_preferences`), r.count(`SELECT count(*) FROM invitations`)}
			}
			before := counts()

			ap := filepath.Join(r.archDir(), "archive.json")
			raw, _ := os.ReadFile(ap)
			switch mode {
			case "missing":
				_ = os.Remove(ap)
			case "typo":
				_ = os.WriteFile(ap, []byte(strings.Replace(string(raw), `"slug"`, `,"slug"`, 1)), 0o644)
			case "empty":
				_ = os.WriteFile(ap, nil, 0o644)
			}
			rep, err := archive.Reindex(context.Background(), r.dataDir, r.db)
			if err != nil {
				t.Fatalf("[R2-B7] reindex with %s archive.json failed: %v", mode, err)
			}
			after := counts()
			names := []string{"archive_members", "drafts", "user_preferences", "invitations"}
			for i := range names {
				if after[i] != before[i] {
					t.Errorf("[R3-N2] %s archive.json: %s went %d -> %d during reindex (warnings=%v)", mode, names[i], before[i], after[i], rep.Warnings)
				}
			}
			for who, tok := range map[string]string{"sam": r.tok, "alex": alexTok} {
				if code, _ := r.doAs(tok, "GET", "/entries/"+id, nil); code != 200 {
					t.Errorf("[R3-N2] %s archive.json: %s locked out of their archive after reindex (GET entry -> %d)", mode, who, code)
				}
			}
			if mode != "missing" {
				// SCHEMA §6 case 1: an unparseable archive.json is copied to
				// quarantine and the original stays byte-identical in place;
				// the server must not regenerate over it (rule 1).
				broken := map[string][]byte{"typo": []byte(strings.Replace(string(raw), `"slug"`, `,"slug"`, 1)), "empty": nil}[mode]
				if got, err := os.ReadFile(ap); err != nil || string(got) != string(broken) {
					t.Errorf("[RULE-1] %s archive.json was moved or rewritten in place by reindex (err=%v); the original must stay byte-identical", mode, err)
				}
				copied := false
				for _, f := range invStoreListFiles(filepath.Join(r.absData, "quarantine")) {
					if strings.Contains(f, "archive.json") {
						if b, _ := os.ReadFile(filepath.Join(r.absData, "quarantine", f)); string(b) == string(broken) {
							copied = true
						}
					}
				}
				if !copied {
					t.Errorf("[RULE-1] %s archive.json: no byte-identical copy in data/quarantine/", mode)
				}
				r.restart()
				for who, tok := range map[string]string{"sam": r.tok, "alex": alexTok} {
					if code, _ := r.doAs(tok, "GET", "/entries/"+id, nil); code != 200 {
						t.Errorf("[R3-N2] %s archive.json: %s locked out after restart (GET entry -> %d)", mode, who, code)
					}
				}
				return
			}
			// The next rebuild from disk alone must still know both members.
			m, err := archive.ReadArchiveManifest(r.archDir())
			if err != nil {
				t.Errorf("[R3-N2] %s archive.json: no readable archive.json left after reindex (%v); a later DB loss would drop every member", mode, err)
			} else {
				got := map[string]string{}
				for _, mem := range m.Members {
					got[mem.Username] = mem.Role
				}
				if got["sam"] != "owner" || got["alex"] != "contributor" {
					t.Errorf("[R3-N2] %s archive.json: regenerated members = %v, want sam=owner alex=contributor", mode, got)
				}
				if m.ID != r.archID {
					t.Errorf("[R3-N2] %s archive.json: archive ID changed %s -> %s", mode, r.archID, m.ID)
				}
			}
			fresh, _ := invStoreFreshReindex(t, r.absData)
			var n int
			_ = fresh.QueryRow(`SELECT count(*) FROM archive_members`).Scan(&n)
			if n != 2 {
				t.Errorf("[R3-N2] %s archive.json: rebuild from disk alone has %d members, want 2", mode, n)
			}
		})
	}
}

// TestInvStoreDBOnlyStateSurvivesReindex: drafts, preferences and invitations
// are [db]-only; a normal reindex must not touch them (R1-#9).
func TestInvStoreDBOnlyStateSurvivesReindex(t *testing.T) {
	r := invStoreNewRig(t)
	code, res := r.do("POST", "/drafts", map[string]any{"record_type": "entry", "content": invStoreEntry(map[string]any{"visibility": "private", "title": "WIP"})})
	r.mustOK("draft", code, res, 201)
	code, res = r.do("PUT", "/preferences", map[string]any{"theme": "heirloom"})
	r.mustOK("prefs", code, res, 200, 204)
	code, res = r.do("PUT", "/display-defaults", map[string]any{"theme": "heirloom"})
	r.mustOK("display defaults", code, res, 200, 204)
	code, res = r.do("POST", "/invitations", map[string]any{"role": "contributor", "email": "x@example.com"})
	r.mustOK("invite", code, res, 201)
	tables := []string{"drafts", "user_preferences", "archive_preferences", "invitations", "auth_tokens", "users"}
	before := map[string]int{}
	for _, tb := range tables {
		before[tb] = r.count("SELECT count(*) FROM " + tb)
	}
	if _, err := archive.Reindex(context.Background(), r.dataDir, r.db); err != nil {
		t.Fatal(err)
	}
	for _, tb := range tables {
		if n := r.count("SELECT count(*) FROM " + tb); n != before[tb] {
			t.Errorf("[R1-#9] reindex changed [db]-only table %s: %d -> %d rows", tb, before[tb], n)
		}
	}
	if code, _ := r.do("GET", "/entries", nil); code != 200 {
		t.Errorf("[R1-#9] session stopped working after reindex: %d", code)
	}
}

// TestInvStoreDuplicateFolderNextEditHitsCurrent: after reindex/restore with a
// stale copy of an entry lying around, the next PATCH must edit the current
// revision, never fork the stale one (R3-N3).
func TestInvStoreDuplicateFolderNextEditHitsCurrent(t *testing.T) {
	r := invStoreNewRig(t)
	id := r.mustCreate(map[string]any{"visibility": "family", "title": "dup v1"})
	code, res := r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 1, "title": "dup v2"})
	r.mustOK("patch", code, res, 200)
	ed := r.entryDir(id)
	revs, _ := filepath.Glob(filepath.Join(ed, "revisions", "v1_*.json"))
	if len(revs) != 1 {
		t.Fatalf("setup: v1 revision missing: %v", revs)
	}
	b, _ := os.ReadFile(revs[0])
	cp := filepath.Join(r.archDir(), "family", "1989", "1989-01-01_"+id) // sorts before the real folder
	_ = os.MkdirAll(cp, 0o755)
	_ = os.WriteFile(filepath.Join(cp, "entry.json"), b, 0o644)

	if _, err := archive.Reindex(context.Background(), r.dataDir, r.db); err != nil {
		t.Fatalf("[R3-N3] reindex: %v", err)
	}
	code, got := r.do("GET", "/entries/"+id, nil)
	if code != 200 {
		t.Fatalf("[R3-N3] GET after reindex -> %d", code)
	}
	e := got["entry"].(map[string]any)
	rev := int(e["revision"].(map[string]any)["version"].(float64))
	if rev != 2 || e["title"] != "dup v2" {
		t.Errorf("[R3-N3] after reindex the API serves the stale copy: rev=%d title=%v (want rev 2 'dup v2')", rev, e["title"])
	}
	code, res = r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": rev, "title": "edit after reindex"})
	if code != 200 {
		t.Errorf("[R3-N3] PATCH after reindex -> %d %v", code, res)
	}
	cur, _ := os.ReadFile(filepath.Join(ed, "entry.json"))
	var m map[string]any
	_ = json.Unmarshal(cur, &m)
	if m["title"] != "edit after reindex" {
		t.Errorf("[R3-N3] the edit did not land on the current folder %s (title there = %v); it forked the stale copy", ed, m["title"])
	}
	if rv, _ := m["revision"].(map[string]any)["version"].(float64); int(rv) != 3 {
		t.Errorf("[R3-N3] current folder is at revision %v after the edit, want 3", m["revision"])
	}
}
