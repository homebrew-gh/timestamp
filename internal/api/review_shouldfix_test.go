package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/nbd-wtf/go-nostr"
)

func TestShouldFix_RateLimitAndSanitizedErrors(t *testing.T) {
	_, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	h.srv.SetRateLimits(20, 3)

	for i := 0; i < 3; i++ {
		c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/login", "", map[string]any{
			"identifier": "sam", "password": "wrong-password-1",
		})
		if c != 401 {
			t.Fatalf("attempt %d expected 401, got %d", i+1, c)
		}
	}
	c4, res4 := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/login", "", map[string]any{
		"identifier": "sam", "password": "sam-password-123",
	})
	if c4 != 429 {
		t.Fatalf("4th attempt expected 429 rate limited, got %d (%+v)", c4, res4)
	}

	// Sanitized error on duplicate resource (archive slug): must return 409 without leaking SQLite table/column names.
	cDup, resDup := doJSON(t, client, "POST", ts.URL+"/api/v1/archives", sess.Token, map[string]any{
		"slug": "family", "title": "Duplicate",
	})
	if cDup != 409 {
		t.Fatalf("expected 409 on duplicate archive slug, got %d (%+v)", cDup, resDup)
	}
	errMsg, _ := resDup["error"].(string)
	if strings.Contains(errMsg, "UNIQUE constraint") || strings.Contains(errMsg, "archives.slug") {
		t.Fatalf("error leaked raw SQLite internal text: %q", errMsg)
	}
	// Email change without step-up must be cleanly refused (403).
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)
	if cNoStep, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", alexTok, map[string]any{"email": "sam@example.com"}); cNoStep != 403 {
		t.Fatalf("expected 403 changing email without step-up, got %d", cNoStep)
	}
}

func TestShouldFix_ReshareAtomicDeleteIfMatchTranscriptAndDraftedBy(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	sqlDB := h.db.(*sql.DB)

	// 1. Server-derived drafted_by on MCP token drafts.
	code, tokRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "mcp", "label": "Hermes", "archive_ids": []string{"*"},
		"allowed_visibilities": []string{"private", "family"}, "scopes": []string{"read", "draft"},
	})
	if code != 201 {
		t.Fatalf("mint mcp: %d", code)
	}
	mcpTok := tokRes["token"].(string)
	code, dRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", mcpTok, map[string]any{
		"record_type": "entry",
		"drafted_by":  "forged:by-client",
		"content": map[string]any{
			"type": "text", "visibility": "private",
			"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-11-01"}},
			"title": "Agent Draft",
		},
	})
	if code != 201 {
		t.Fatalf("create mcp draft: %d", code)
	}
	code, listD := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/drafts", sess.Token, nil)
	if code != 200 {
		t.Fatalf("list drafts: %d", code)
	}
	foundDrafted := listD["drafts"].([]any)[0].(map[string]any)["drafted_by"]
	if foundDrafted != "agent:Hermes" {
		t.Fatalf("expected server-derived drafted_by 'agent:Hermes', got %v", foundDrafted)
	}
	_ = dRes

	// 2. Entry with media item for If-Match hash, transcript correction ID check, and re-share.
	medID := uuid.Must(uuid.NewV7()).String()
	code, eRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "audio",
		"visibility": "private",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-11-02"}},
		"title":      "Share v1",
		"body":       "Original body",
		"media": []map[string]any{{
			"id": medID, "role": "primary", "origin": "immich", "external_ref": "immich:a1",
			"mime": "audio/mpeg", "bytes": 512, "sha256": strings.Repeat("c", 64),
		}},
	})
	if code != 201 {
		t.Fatalf("create private entry: %d", code)
	}
	privID := eRes["id"].(string)
	serverMedID := eRes["media"].([]any)[0].(map[string]any)["id"].(string)

	// Bad transcript correction media key must fail 400.
	code, _ = doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+privID, sess.Token, map[string]any{
		"expected_revision":      1,
		"transcript_corrections": map[string]any{"bogus-media-id": "fixed"},
	})
	if code != 400 {
		t.Fatalf("expected 400 for unknown transcript media ID, got %d", code)
	}

	// If-Match with current manifest SHA-256 succeeds; stale SHA-256 returns 409.
	var curSHA string
	_ = sqlDB.QueryRow(`SELECT manifest_sha256 FROM entries WHERE id = ?`, privID).Scan(&curSHA)
	patchBytes, _ := json.Marshal(map[string]any{
		"title":                  "Share v2",
		"transcript_corrections": map[string]any{serverMedID: "Accurate transcript"},
	})
	reqIf, _ := http.NewRequest("PATCH", ts.URL+"/api/v1/archives/family/entries/"+privID, bytes.NewReader(patchBytes))
	reqIf.Header.Set("Content-Type", "application/json")
	reqIf.Header.Set("Authorization", "Bearer "+sess.Token)
	reqIf.Header.Set("If-Match", `"`+curSHA+`"`)
	respIf, err := client.Do(reqIf)
	if err != nil {
		t.Fatalf("patch with If-Match sha: %v", err)
	}
	respIf.Body.Close()
	if respIf.StatusCode != 200 {
		t.Fatalf("expected 200 with matching If-Match sha, got %d", respIf.StatusCode)
	}

	reqStale, _ := http.NewRequest("PATCH", ts.URL+"/api/v1/archives/family/entries/"+privID, bytes.NewReader(patchBytes))
	reqStale.Header.Set("Content-Type", "application/json")
	reqStale.Header.Set("Authorization", "Bearer "+sess.Token)
	reqStale.Header.Set("If-Match", `"`+curSHA+`"`)
	respStale, err := client.Do(reqStale)
	if err != nil {
		t.Fatalf("patch stale If-Match sha: %v", err)
	}
	respStale.Body.Close()
	if respStale.StatusCode != 409 {
		t.Fatalf("expected 409 with stale If-Match sha, got %d", respStale.StatusCode)
	}

	// 3. First share creates family copy (201); edit private -> re-share revises existing copy (200) instead of duplicating!
	cS1, sh1 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+privID+"/share", sess.Token, map[string]any{
		"visibility": "family", "expected_revision": 2,
	})
	if cS1 != 201 {
		t.Fatalf("1st share expected 201, got %d (%+v)", cS1, sh1)
	}
	sharedID := sh1["id"].(string)

	cP3, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+privID, sess.Token, map[string]any{
		"expected_revision": 2, "title": "Share v3 Updated",
	})
	if cP3 != 200 {
		t.Fatalf("patch v3: %d", cP3)
	}
	cS2, sh2 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+privID+"/share", sess.Token, map[string]any{
		"visibility": "family", "expected_revision": 3,
	})
	if cS2 != 200 {
		t.Fatalf("re-share expected 200 revising existing copy, got %d (%+v)", cS2, sh2)
	}
	if sh2["id"].(string) != sharedID {
		t.Fatalf("re-share created duplicate entry %s instead of revising %s", sh2["id"], sharedID)
	}
	if int(sh2["revision"].(map[string]any)["version"].(float64)) != 2 || sh2["title"].(string) != "Share v3 Updated" {
		t.Fatalf("expected shared entry revised to v2 with updated title, got %+v", sh2)
	}

	// 4. Hard delete removes drafts targeting the entry and leaves no trash folder on disk.
	cEdD, edDraft := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", sess.Token, map[string]any{
		"record_type": "entry", "target_id": privID, "base_revision": 3,
		"content": map[string]any{"title": "Orphan Draft Should Be Deleted"},
	})
	if cEdD != 201 {
		t.Fatalf("create edit draft: %d (%+v)", cEdD, edDraft)
	}
	var privRel string
	_ = sqlDB.QueryRow(`SELECT manifest_relpath FROM entries WHERE id = ?`, privID).Scan(&privRel)
	privDir := filepath.Dir(filepath.Join(dataDir, "archives", "family", filepath.FromSlash(privRel)))

	cDel, _ := doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/entries/"+privID+"?hard=true", sess.Token, nil)
	if cDel != 204 {
		t.Fatalf("hard delete: %d", cDel)
	}
	if _, err := os.Stat(privDir); !os.IsNotExist(err) {
		t.Fatalf("entry dir still exists after hard delete")
	}
	var draftLeft int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM drafts WHERE target_id = ?`, privID).Scan(&draftLeft)
	if draftLeft != 0 {
		t.Fatalf("expected 0 targeting drafts after hard delete, got %d", draftLeft)
	}
}

func TestShouldFix_MultiArchiveInviteDisabledKeyEmailVerifyTTLAndTargetedDM(t *testing.T) {
	_, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	sqlDB := h.db.(*sql.DB)

	// 1. ttl_seconds <= 0 rejected cleanly.
	for _, ttl := range []int{0, -10} {
		c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
			"kind": "api", "label": "badttl", "ttl_seconds": ttl,
		})
		if c != 400 {
			t.Fatalf("ttl_seconds=%d expected 400, got %d", ttl, c)
		}
	}

	// 2. Unverifiable email change is refused with 400 (R3-N15) even with valid step-up until SMTP lands.
	cUpd, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", sess.Token, map[string]any{
		"email": "sam-new@example.com", "current_password": "sam-password-123",
	})
	if cUpd != 400 {
		t.Fatalf("expected 400 refusing unverifiable email change (R3-N15), got %d", cUpd)
	}

	// 3. Targeted nostr_dm channel disable: seed K2 + two nostr_dm channels (one K1, one K2); removing K1 keeps K2 enabled!
	k1Pub, _ := nostr.GetPublicKey(h.adminSK)
	sk2 := nostr.GeneratePrivateKey()
	pk2, _ := nostr.GetPublicKey(sk2)
	code, chRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", sess.Token, map[string]any{"purpose": "add_key"})
	if code != 200 {
		t.Fatalf("challenge: %d", code)
	}
	evAdd := signEventForURL(t, sk2, ts.URL+"/api/v1/me/nostr-keys", "POST", chRes["challenge"].(string))
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/me/nostr-keys", sess.Token, map[string]any{
		"event": evAdd, "label": "k2", "current_password": "sam-password-123",
	})
	if code != 201 {
		t.Fatalf("add k2: %d", code)
	}
	_, _ = sqlDB.Exec(`INSERT INTO notification_channels (id, user_id, kind, label, config_json, enabled, created_utc) VALUES ('nc-1', ?, 'nostr_dm', 'dm1', ?, 1, '2026-12-13T00:00:00Z')`, sess.User.ID, `{"pubkey":"`+k1Pub+`"}`)
	_, _ = sqlDB.Exec(`INSERT INTO notification_channels (id, user_id, kind, label, config_json, enabled, created_utc) VALUES ('nc-2', ?, 'nostr_dm', 'dm2', ?, 1, '2026-12-13T00:00:00Z')`, sess.User.ID, `{"pubkey":"`+pk2+`"}`)

	code, _ = doJSON(t, client, "DELETE", ts.URL+"/api/v1/me/nostr-keys/"+k1Pub, sess.Token, map[string]any{
		"current_password": "sam-password-123",
	})
	if code != 204 {
		t.Fatalf("remove k1: %d", code)
	}
	var en1, en2 int
	_ = sqlDB.QueryRow(`SELECT enabled FROM notification_channels WHERE id = 'nc-1'`).Scan(&en1)
	_ = sqlDB.QueryRow(`SELECT enabled FROM notification_channels WHERE id = 'nc-2'`).Scan(&en2)
	if en1 != 0 || en2 != 1 {
		t.Fatalf("expected nc-1 disabled (0) and nc-2 kept enabled (1), got %d / %d", en1, en2)
	}

	// Sign back in with password so sess stays active for inviting Bob to 2 archives.
	_, pwLogin := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/login", "", map[string]any{
		"identifier": "sam", "password": "sam-password-123",
	})
	samTok := pwLogin["token"].(string)

	// 4. Inviting existing Nostr user Bob to Archive 2 works + disabled user key returns 401 (never 500)!
	bobSK := nostr.GeneratePrivateKey()
	bobPK, _ := nostr.GetPublicKey(bobSK)
	bobNpub, _ := auth.EncodeNpub(bobPK)

	cInv1, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/invitations", samTok, map[string]any{
		"role": "contributor", "npub": bobNpub,
	})
	if cInv1 != 201 {
		t.Fatalf("invite bob archive 1: %d", cInv1)
	}
	_, bobCh1 := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	_, bobVer1 := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", signEventForURL(t, bobSK, ts.URL+"/api/v1/auth/nostr/verify", "POST", bobCh1["challenge"].(string)))
	cAccBob, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/invitations/accept", "", map[string]any{
		"signup_ticket": bobVer1["signup_ticket"].(string), "username": "bob", "display_name": "Bob",
	})
	if cAccBob != 201 {
		t.Fatalf("bob accept 1: %d", cAccBob)
	}

	// Create 2nd archive and invite existing Bob!
	cA2, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives", samTok, map[string]any{
		"slug": "vault2", "title": "Vault 2", "kind": "family",
	})
	if cA2 != 201 {
		t.Fatalf("create vault2: %d", cA2)
	}
	cInv2, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/vault2/invitations", samTok, map[string]any{
		"role": "contributor", "npub": bobNpub,
	})
	if cInv2 != 201 {
		t.Fatalf("invite existing bob to vault2: %d", cInv2)
	}
	_, bobCh2 := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	cBobVer2, bobVer2 := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", signEventForURL(t, bobSK, ts.URL+"/api/v1/auth/nostr/verify", "POST", bobCh2["challenge"].(string)))
	if cBobVer2 != 200 || bobVer2["status"] != "authenticated" {
		t.Fatalf("expected existing bob verify to authenticate and join vault2, got %d (%+v)", cBobVer2, bobVer2)
	}
	bobTok2 := bobVer2["session"].(map[string]any)["token"].(string)
	if cV2, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/vault2/entries", bobTok2, nil); cV2 != 200 {
		t.Fatalf("expected Bob to read vault2 entries after 2nd archive invite, got %d", cV2)
	}

	// Disable Bob's account -> Nostr verify with Bob's key must return 401 (never 500)!
	_, _ = sqlDB.Exec(`UPDATE users SET status = 'disabled' WHERE username = 'bob'`)
	_, bobCh3 := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	cDis, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", signEventForURL(t, bobSK, ts.URL+"/api/v1/auth/nostr/verify", "POST", bobCh3["challenge"].(string)))
	if cDis != 401 {
		t.Fatalf("disabled Nostr account verify expected 401, got %d", cDis)
	}
	_ = context.Background()
}
