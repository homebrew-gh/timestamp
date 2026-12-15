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

// TestInvStoreShareKeepsUnknownFields: rule 4 on the share path (R5-D5). Sharing
// builds a new stamped entry.json from the private source; every field the
// code doesn't know, at any depth, must come across with its exact value, and
// again on a re-share. Media items are copied under new media IDs, so their
// unknown fields must follow the item, not the old ID. Exact 64-bit integers
// and decimal spellings in extensions must survive byte for byte.
func TestInvStoreShareKeepsUnknownFields(t *testing.T) {
	r := invStoreNewRig(t)
	src := r.mustCreate(map[string]any{"visibility": "private", "title": "src",
		"media": []any{invStoreMedia("0195a8b3-1111-7000-8000-0000000005d5", "immich:asset:5d5")}})
	// What a newer client or a bolt-on app could have written into the
	// stamped file: unknown fields at the top level, nested in times, inside
	// a media item and a source, plus exact numbers in extensions.
	invStoreEditJSON(t, filepath.Join(r.entryDir(src), "entry.json"), func(m map[string]any) {
		m["certainty"] = "keep-top-level"
		m["times"].(map[string]any)["date_about"].(map[string]any)["calendar"] = "keep-nested-times"
		media := m["media"].([]any)
		media[0].(map[string]any)["exif_camera"] = "keep-media-item"
		m["sources"] = []any{map[string]any{"citation": "c", "page": "keep-source-item"}}
		m["extensions"] = map[string]any{"org.example": map[string]any{"big_id": json.Number("9007199254740993"), "f": json.Number("1.50"), "note": "keep-extension"}}
	})
	if w := r.restart(); len(w) > 0 {
		t.Logf("restart warnings: %v", w)
	}
	var ro int
	_ = r.db.QueryRow(`SELECT read_only FROM entries WHERE id=?`, src).Scan(&ro)
	if ro != 0 {
		t.Fatalf("[RULE-4] unknown fields alone made the source read-only; unknown fields are not invalid (SCHEMA §6)")
	}

	want := []string{"keep-top-level", "keep-nested-times", "keep-media-item", "keep-source-item", "keep-extension", "1.50", "9007199254740993"}
	check := func(stage, copyID string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(r.entryDir(copyID), "entry.json"))
		if err != nil {
			t.Fatalf("%s: read shared copy: %v", stage, err)
		}
		s := string(raw) // "1.50" must keep its exact spelling, not become 1.5
		for _, k := range want {
			if !strings.Contains(s, k) {
				t.Errorf("[R5-D5] %s: the shared copy's entry.json lost %s (rule 4: unknown fields survive every share)", stage, k)
			}
		}
		if strings.Contains(string(raw), "9007199254740992") || strings.Contains(string(raw), "9.007199254740993e") {
			t.Errorf("[R5-D5] %s: the 64-bit integer in extensions was re-encoded as a float", stage)
		}
		// The unknown media field must sit on the copy's media item (new ID), not vanish with the old one.
		var m map[string]any
		_ = archive.DecodeJSONUseNumber(raw, &m)
		items, _ := m["media"].([]any)
		found := false
		for _, it := range items {
			if mi, ok := it.(map[string]any); ok && mi["exif_camera"] == "keep-media-item" {
				found = true
				if mi["id"] == "0195a8b3-1111-7000-8000-0000000005d5" {
					t.Errorf("[R5-D5] %s: the shared copy reuses the source's media ID", stage)
				}
			}
		}
		if !found {
			t.Errorf("[R5-D5] %s: no media item in the shared copy carries the source item's unknown field", stage)
		}
	}

	code, res := r.do("POST", "/entries/"+src+"/share", map[string]any{"expected_revision": 1})
	r.mustOK("share", code, res, 201)
	copyID, _ := res["id"].(string)
	if copyID == "" {
		t.Fatalf("share returned no id: %v", res)
	}
	check("share", copyID)

	// Re-share after the owner revises the source: the copy is revised and must keep them all.
	code, res = r.do("PATCH", "/entries/"+src, map[string]any{"expected_revision": 1, "body": "revised before re-share"})
	r.mustOK("revise source", code, res, 200)
	code, res = r.do("POST", "/entries/"+src+"/share", map[string]any{"expected_revision": 2})
	r.mustOK("re-share", code, res, 200, 201)
	check("re-share", copyID)

	if n := r.assertLiveEqualsRebuilt("[RULE-2]"); n != 0 {
		t.Errorf("[RULE-2] %d rows differ between live and rebuilt after sharing an entry with unknown fields", n)
	}
}

// TestInvStoreDuplicateImportIDsOnDiskNeverHideEntries: two entries of one
// owner carrying the same external_id on disk (a hand edit, a restore, or data
// from before the uniqueness rule). SCHEMA §6, "Duplicate import IDs on disk":
// neither is skipped or hidden; the one whose manifest_relpath sorts first
// keeps the ID, the other is indexed with external_id NULL and a warning; the
// choice depends only on disk, so startup and a fresh rebuild agree; an
// importer retrying the ID gets the winner.
//
// The case is built so the winner is NOT the entry that already held the ID:
// "late" is created first with the ID, then "early" (which sorts first) gains
// the same ID by a disk edit. Reconcile must move the ID to "early".
func TestInvStoreDuplicateImportIDsOnDiskNeverHideEntries(t *testing.T) {
	r := invStoreNewRig(t)
	const ext = "immich:asset:dup-1"
	// Two family entries on the same date: their folder names differ only by
	// UUIDv7, which is time-ordered, so the first created sorts first.
	early := r.mustCreate(map[string]any{"visibility": "family", "title": "early"})
	late := r.mustCreate(map[string]any{"visibility": "family", "title": "late", "external_id": ext})
	if !(r.relOf(early) < r.relOf(late)) {
		t.Fatalf("setup: expected %s to sort before %s", r.relOf(early), r.relOf(late))
	}
	invStoreEditJSON(t, filepath.Join(r.entryDir(early), "entry.json"), func(m map[string]any) {
		m["external_id"] = ext
	})

	verify := func(stage string, extOf func(id string) (string, bool), warnings []string) {
		t.Helper()
		e, eok := extOf(early)
		l, lok := extOf(late)
		if !eok || !lok {
			t.Errorf("[RULE-1] %s: an entry with a colliding import ID was skipped (early indexed=%v, late indexed=%v)", stage, eok, lok)
			return
		}
		if e != ext || l != "" {
			t.Errorf("[RULE-6] %s: the entry that sorts first must keep the import ID and the later one get NULL; got early=%q late=%q", stage, e, l)
		}
		if warnings == nil {
			return // a stable restart need not warn again
		}
		named := false
		for _, w := range warnings {
			if strings.Contains(w, early) && strings.Contains(w, late) {
				named = true
			}
		}
		if !named {
			t.Errorf("[RULE-1] %s: no warning names both entries of the duplicate import ID (warnings: %v)", stage, warnings)
		}
	}
	liveExt := func(id string) (string, bool) {
		var v *string
		if err := r.db.QueryRow(`SELECT external_id FROM entries WHERE id=? AND deleted_utc IS NULL`, id).Scan(&v); err != nil {
			return "", false
		}
		if v == nil {
			return "", true
		}
		return *v, true
	}

	warns := r.restart()
	verify("startup reconcile", liveExt, warns)
	for _, id := range []string{early, late} {
		if code, res := r.do("GET", "/entries/"+id, nil); code != 200 {
			t.Errorf("[RULE-1] after restart the owner can't read entry %s: %d %v", id, code, res)
		}
	}

	fresh, rep := invStoreFreshReindex(t, r.absData)
	freshExt := func(id string) (string, bool) {
		var v *string
		if err := fresh.QueryRow(`SELECT external_id FROM entries WHERE id=?`, id).Scan(&v); err != nil {
			return "", false
		}
		if v == nil {
			return "", true
		}
		return *v, true
	}
	verify("fresh rebuild", freshExt, rep.Warnings)
	if n := r.assertLiveEqualsRebuilt("[RULE-2]"); n != 0 {
		t.Errorf("[RULE-2] %d rows differ between live and rebuilt with a duplicate import ID on disk", n)
	}

	// An importer retrying the ID converges on the winner, and nothing new is created.
	before := r.count(`SELECT COUNT(*) FROM entries`)
	code, res := r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "retry", "external_id": ext}))
	if code != 200 || res["id"] != early {
		t.Errorf("[RULE-10] importer retry of a duplicated import ID -> %d id=%v, want 200 with the winning entry %s", code, res["id"], early)
	}
	if after := r.count(`SELECT COUNT(*) FROM entries`); after != before {
		t.Errorf("[RULE-10] importer retry created %d new entries", after-before)
	}

	// A second restart changes nothing (rule 5).
	r.restart()
	verify("second restart", liveExt, nil)
}

// TestInvStoreStateFileKeepsUnknownFields: rule 4 for entry.state.json (SCHEMA
// §10.2). A revision, a pin and a share rewrite the state file; fields the
// code doesn't know, at the top level and inside a media item, and the
// owner's allow_remote_transcription opt-in, must survive every rewrite.
func TestInvStoreStateFileKeepsUnknownFields(t *testing.T) {
	r := invStoreNewRig(t)
	const mid = "0195a8b3-1111-7000-8000-0000000005e5"
	src := r.mustCreate(map[string]any{"visibility": "private", "title": "state",
		"media": []any{invStoreMedia(mid, "immich:asset:5e5")}})
	statePath := filepath.Join(r.entryDir(src), "entry.state.json")
	if _, err := os.Stat(statePath); err != nil {
		b, _ := json.MarshalIndent(map[string]any{"entry_id": src, "for_revision": 1, "media": map[string]any{}}, "", "  ")
		if err := os.WriteFile(statePath, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	invStoreEditJSON(t, statePath, func(m map[string]any) {
		m["allow_remote_transcription"] = true
		m["future_state_field"] = "keep-state-top"
		media, _ := m["media"].(map[string]any)
		if media == nil {
			media = map[string]any{}
			m["media"] = media
		}
		item, _ := media[mid].(map[string]any)
		if item == nil {
			item = map[string]any{}
			media[mid] = item
		}
		item["future_media_state"] = "keep-state-media"
	})
	r.restart()

	check := func(stage string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(r.entryDir(src), "entry.state.json"))
		if err != nil {
			t.Fatalf("%s: read entry.state.json: %v", stage, err)
		}
		for _, k := range []string{"keep-state-top", "keep-state-media", `"allow_remote_transcription": true`} {
			if !strings.Contains(string(raw), k) {
				t.Errorf("[RULE-4] %s: entry.state.json lost %s (SCHEMA §10.2: every rewrite keeps unknown fields and the opt-in)", stage, k)
			}
		}
	}
	check("after restart")
	code, res := r.do("PATCH", "/entries/"+src, map[string]any{"expected_revision": 1, "body": "revised"})
	r.mustOK("revise", code, res, 200)
	check("after a revision")
}
