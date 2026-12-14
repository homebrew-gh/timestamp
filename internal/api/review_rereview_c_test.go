package api

import (
	"database/sql"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/nbd-wtf/go-nostr"
)

func TestRereviewC1_ValidationTimesSharedEventsLinksAndNullBirth(t *testing.T) {
	_, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// 1. Invalid recorded_utc or invalid recorded_timezone -> 400.
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "text", "visibility": "family",
		"times": map[string]any{
			"recorded_utc": "not-a-timestamp",
			"date_about":   map[string]any{"date_sort": "2026-12-01"},
		},
	}); c != 400 {
		t.Fatalf("invalid recorded_utc expected 400, got %d", c)
	}
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "text", "visibility": "family",
		"times": map[string]any{
			"recorded_timezone": "Mars/Olympus_Mons",
			"date_about":        map[string]any{"date_sort": "2026-12-01"},
		},
	}); c != 400 {
		t.Fatalf("invalid recorded_timezone expected 400, got %d", c)
	}

	// 2. PATCH sending partial times (only date_about, no recorded_utc) MUST preserve recorded_utc!
	_, cr := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "text", "visibility": "family",
		"times": map[string]any{
			"recorded_utc":      "2026-12-01T12:34:56Z",
			"recorded_timezone": "America/New_York",
			"date_about":        map[string]any{"date_sort": "2026-12-01"},
		},
	})
	eID := cr["id"].(string)
	cPatch, resPatch := doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+eID, sess.Token, map[string]any{
		"expected_revision": 1,
		"times":             map[string]any{"date_about": map[string]any{"date_sort": "2026-12-02"}},
	})
	if cPatch != 200 {
		t.Fatalf("partial times PATCH failed (%d): %+v", cPatch, resPatch)
	}
	timesMap := resPatch["times"].(map[string]any)
	if timesMap["recorded_utc"] != "2026-12-01T12:34:56Z" {
		t.Fatalf("partial times PATCH blanked recorded_utc! got %+v", timesMap)
	}

	// 3. Shared-event accepts 'season' and 'approx'.
	for _, prec := range []string{"season", "approx"} {
		if c, r := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/shared-events", sess.Token, map[string]any{
			"visibility": "archive", "title": "Event " + prec, "date_sort": "2026-07-01", "date_precision": prec,
		}); c != 201 {
			t.Fatalf("shared-event precision %q expected 201, got %d (%+v)", prec, c, r)
		}
	}

	// 4. Entity with all-null birth {} MUST succeed (201), and entity-link start_date: "1950" MUST succeed (201).
	cEnt, entRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind": "person", "visibility": "archive", "name": "Unknown Birthday", "birth": map[string]any{},
	})
	if cEnt != 201 {
		t.Fatalf("all-null birth {} expected 201, got %d (%+v)", cEnt, entRes)
	}
	entID := entRes["id"].(string)
	if cLink, rLink := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entity-links", sess.Token, map[string]any{
		"from_entity_id": entID, "to_entity_id": entID, "relation": "note", "start_date": "1950",
	}); cLink != 201 {
		t.Fatalf("free-text entity-link start_date '1950' expected 201, got %d (%+v)", cLink, rLink)
	}
}

func TestRereviewC2_ReshareRefreshesMediaAndTranscriptsAndRefusesAlreadyFamily(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// Seed a private entry with one media item, share it, then add local media file + transcript_corrections on private entry and re-share.
	_, cr := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "audio", "visibility": "private",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-01"}},
		"title": "Diary v1",
	})
	privID := cr["id"].(string)
	cSh1, sh1 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+privID+"/share", sess.Token, map[string]any{
		"visibility": "family", "expected_revision": 1,
	})
	if cSh1 != 201 {
		t.Fatalf("first share: %d", cSh1)
	}
	famID := sh1["id"].(string)

	// Re-sharing an ALREADY family entry to 'family' MUST fail (400) without duplicating.
	if cDup, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+famID+"/share", sess.Token, map[string]any{
		"visibility": "family", "expected_revision": 1,
	}); cDup != 400 {
		t.Fatalf("sharing already-family entry to family expected 400, got %d", cDup)
	}

	// Update private entry directly on disk with local media + transcript correction (rev 2),
	// sync SQLite via Reindex, then re-share with expected_revision: 2!
	privGlob, _ := filepath.Glob(filepath.Join(dataDir, "archives", "family", "private", "sam", "2026", "*_"+privID))
	privDir := privGlob[0]
	medID := uuid.Must(uuid.NewV7()).String()
	relMed := "media/" + medID + "/clip.txt"
	_ = archive.WriteFileAtomic(filepath.Join(privDir, filepath.FromSlash(relMed)), []byte("hello world audio"), 0o644)
	rawP, _ := os.ReadFile(filepath.Join(privDir, "entry.json"))
	var pm archive.EntryManifest
	_ = archive.DecodeJSONUseNumber(rawP, &pm)
	pm.Media = []archive.MediaManifest{{ID: medID, Role: "primary", Origin: "local", OriginalRelpath: &relMed, Mime: "text/plain", Bytes: 17, SHA256: strings.Repeat("b", 64)}}
	pm.TranscriptCorrections = map[string]string{medID: "fixed transcript line"}
	if _, err := archive.ReviseEntry(privDir, pm, 1); err != nil {
		t.Fatalf("ReviseEntry priv: %v", err)
	}
	if _, err := archive.Reindex(t.Context(), dataDir, h.db.(*sql.DB)); err != nil {
		t.Fatalf("Reindex before reshare: %v", err)
	}
	cSh2, sh2 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+privID+"/share", sess.Token, map[string]any{
		"visibility": "family", "expected_revision": 2,
	})
	if cSh2 != 200 {
		t.Fatalf("reshare failed (%d): %+v", cSh2, sh2)
	}
	shMeds, _ := sh2["media"].([]any)
	if len(shMeds) != 1 {
		t.Fatalf("C2 reshare did not refresh media on family copy: %+v", sh2)
	}
	shCorr, _ := sh2["transcript_corrections"].(map[string]any)
	if len(shCorr) != 1 {
		t.Fatalf("C2 reshare did not refresh transcript_corrections on family copy: %+v", sh2)
	}
}

func TestRereviewC3_LoginAndNostrVerifyRejectCrossSiteCSRF(t *testing.T) {
	_, _, ts, _ := setupReviewServer(t)
	client := ts.Client()

	for _, endpoint := range []string{"/api/v1/auth/login", "/api/v1/auth/nostr/verify"} {
		// 1. Cross-site form POST.
		form := url.Values{"identifier": {"sam"}, "password": {"sam-password-123"}}
		req, _ := http.NewRequest("POST", ts.URL+endpoint, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://evil.example")
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("form POST %s: %v", endpoint, err)
		}
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Fatalf("C3 cross-site form POST to %s expected 403, got %d", endpoint, res.StatusCode)
		}

		// 2. JSON POST with cross-site Origin header -> 403.
		req2, _ := http.NewRequest("POST", ts.URL+endpoint, strings.NewReader(`{"identifier":"sam","password":"sam-password-123"}`))
		req2.Header.Set("Content-Type", "application/json")
		req2.Header.Set("Origin", "https://evil.example")
		res2, err := client.Do(req2)
		if err != nil {
			t.Fatalf("cross-origin JSON POST %s: %v", endpoint, err)
		}
		res2.Body.Close()
		if res2.StatusCode != 403 {
			t.Fatalf("C3 cross-origin JSON POST to %s expected 403, got %d", endpoint, res2.StatusCode)
		}
	}
}

func TestRereviewC5AndC7AndC9_ErrorsLiveMediaRevisionsPinsAndNarrowing(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	sqlDB := h.db.(*sql.DB)

	// C5: Invalid token scopes must not leak SQLite CHECK text; export error must not leak dataDir.
	cTok, resTok := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "invalid_kind", "label": "bad", "archive_ids": []string{"*"}, "allowed_visibilities": []string{"family"}, "scopes": []string{"read"},
	})
	if cTok != 400 {
		t.Fatalf("bad token expected 400, got %d", cTok)
	}
	if strings.Contains(resTok["error"].(string), "CHECK") {
		t.Fatalf("C5 token error leaked SQLite CHECK constraint: %q", resTok["error"])
	}
	cExp, resExp := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/export/folder", sess.Token, map[string]any{
		"scope": "invalid_scope",
	})
	if cExp >= 400 && strings.Contains(resExp["error"].(string), dataDir) {
		t.Fatalf("C5 export error leaked dataDir %q: %q", dataDir, resExp["error"])
	}

	// C7: Live POST + PATCH fills media_assets AND historical entry_revisions points to revisions/v1_*.json!
	medID := uuid.Must(uuid.NewV7()).String()
	_, eRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "photo", "visibility": "public",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-01"}},
		"title": "Public v1",
		"media": []map[string]any{{"id": medID, "role": "primary", "origin": "immich", "external_ref": "immich:99", "mime": "image/jpeg", "bytes": 100, "sha256": strings.Repeat("e", 64)}},
	})
	eID := eRes["id"].(string)
	serverMedID := eRes["media"].([]any)[0].(map[string]any)["id"].(string)
	var liveMedCnt int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM media_assets WHERE id = ?`, serverMedID).Scan(&liveMedCnt)
	if liveMedCnt != 1 {
		t.Fatalf("C7 live POST did not populate media_assets! count=%d", liveMedCnt)
	}

	// C9: PATCH narrowing public -> family MUST succeed (200), AND v1 entry_revisions relpath must move to revisions/v1_*.json!
	if cNar, rNar := doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+eID, sess.Token, map[string]any{
		"expected_revision": 1, "visibility": "family",
	}); cNar != 200 {
		t.Fatalf("C9 public->family narrowing expected 200, got %d (%+v)", cNar, rNar)
	}
	var rev1Rel string
	_ = sqlDB.QueryRow(`SELECT manifest_relpath FROM entry_revisions WHERE entry_id = ? AND version = 1`, eID).Scan(&rev1Rel)
	if !strings.Contains(rev1Rel, "/revisions/v1_") {
		t.Fatalf("C7 live entry_revisions v1 relpath should point to revisions/v1_*.json, got %q", rev1Rel)
	}

	// C9: Pinning a world_item from another date MUST be rejected (400)!
	var archID string
	_ = sqlDB.QueryRow(`SELECT id FROM archives WHERE slug = 'family'`).Scan(&archID)
	wID := uuid.Must(uuid.NewV7()).String()
	if _, err := sqlDB.Exec(`INSERT INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?, '2026-12-09', 'world/2026/2026-12-09.json', '2026-12-09T00:00:00Z')`, archID); err != nil {
		t.Fatalf("seed world_days: %v", err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO world_items (id, archive_id, utc_date, adapter, edition, topic, headline, ai_generated, source_name) VALUES (?, ?, '2026-12-09', 'citadel', 'daily', 'news', 'Wrong day news', 0, 'Citadel')`, wID, archID); err != nil {
		t.Fatalf("seed world_items: %v", err)
	}
	if cPin, rPin := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+eID+"/pins", sess.Token, map[string]any{
		"world_item_id": wID,
	}); cPin != 400 {
		t.Fatalf("C9 pinning world_item from different date expected 400, got %d (%+v)", cPin, rPin)
	}
}

func TestRereviewC10_NullSessionExpiryBacklinkScopeAndNostrUserEmailInvite(t *testing.T) {
	_, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	sqlDB := h.db.(*sql.DB)

	// 1. Pre-upgrade session with NULL expires_utc MUST be rejected (401).
	rawNullTok, nullHash, _ := auth.GenerateOpaqueToken()
	var samID string
	_ = sqlDB.QueryRow(`SELECT id FROM users WHERE username = 'sam'`).Scan(&samID)
	_, err := sqlDB.Exec(
		`INSERT INTO auth_tokens (id, user_id, token_hash, kind, label, archive_ids_json, allowed_visibilities_json, scopes_json, expires_utc, created_utc)
		 VALUES (?, ?, ?, 'session', 'legacy-null', '["*"]', '["family"]', '["read"]', NULL, '2026-01-01T00:00:00Z')`,
		uuid.Must(uuid.NewV7()).String(), samID, nullHash,
	)
	if err != nil {
		t.Fatalf("insert null-expiry session: %v", err)
	}
	if c, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries", rawNullTok, nil); c != 401 {
		t.Fatalf("C10 session with NULL expires_utc accepted (%d), expected 401", c)
	}

	// 2. Minting a token with scope 'backlink' MUST succeed (201).
	if c, res := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "api", "label": "backlinker", "archive_ids": []string{"*"}, "allowed_visibilities": []string{"family"}, "scopes": []string{"read", "backlink"},
	}); c != 201 {
		t.Fatalf("C10 minting token with 'backlink' scope expected 201, got %d (%+v)", c, res)
	}

	// 3. Existing Nostr-only user with verified email accepts email invitation to a second archive!
	bobSK := nostr.GeneratePrivateKey()
	bobPK, _ := nostr.GetPublicKey(bobSK)
	bobNpub, _ := auth.EncodeNpub(bobPK)
	doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/invitations", sess.Token, map[string]any{"role": "contributor", "npub": bobNpub})
	_, ch := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	_, ver := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", signEventForURL(t, bobSK, ts.URL+"/api/v1/auth/nostr/verify", "POST", ch["challenge"].(string)))
	_, acc := doJSON(t, client, "POST", ts.URL+"/api/v1/invitations/accept", "", map[string]any{
		"signup_ticket": ver["signup_ticket"].(string), "username": "bobnostr", "display_name": "Bob Nostr",
	})
	bobUID := acc["session"].(map[string]any)["user"].(map[string]any)["id"].(string)
	_, _ = sqlDB.Exec(`UPDATE users SET email = 'bobnostr@example.com', email_verified_utc = '2026-12-01T00:00:00Z' WHERE id = ?`, bobUID)

	doJSON(t, client, "POST", ts.URL+"/api/v1/archives", sess.Token, map[string]any{"slug": "work", "kind": "personal"})
	_, invRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/work/invitations", sess.Token, map[string]any{"role": "contributor", "email": "bobnostr@example.com"})

	// Anonymous email invite matching verified Nostr user must fail 401 (R4-A1), while signed-in user accepts 200.
	if cAnon, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/invitations/accept", "", map[string]any{
		"token": invRes["token"].(string),
	}); cAnon != 401 {
		t.Fatalf("R4-A1 anonymous email invite for existing verified user expected 401, got %d", cAnon)
	}
	bobTok := acc["session"].(map[string]any)["token"].(string)
	if cAcc2, rAcc2 := doJSON(t, client, "POST", ts.URL+"/api/v1/invitations/accept", bobTok, map[string]any{
		"token": invRes["token"].(string),
	}); cAcc2 != 200 {
		t.Fatalf("C10 existing Nostr-only user accepting email invite signed in expected 200, got %d (%+v)", cAcc2, rAcc2)
	}
}
