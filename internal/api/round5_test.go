package api

import (
	"bytes"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/auth"
)

func TestRound5_MakeEntityLinkArchiveWideAuthAndRollback(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	samTok := sess.Token
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, samTok)

	// Invite a reader member.
	cInv, invRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/invitations", samTok, map[string]any{
		"role": "reader", "email": "reader@example.com",
	})
	if cInv != 201 {
		t.Fatalf("invite reader: %d", cInv)
	}
	cAcc, accRes := doJSON(t, client, "POST", ts.URL+"/api/v1/invitations/accept", "", map[string]any{
		"token": invRes["token"].(string), "username": "ruth", "display_name": "Ruth", "password": "ruth-password-123",
	})
	if cAcc != 201 {
		t.Fatalf("accept reader: %d", cAcc)
	}
	ruthTok := accRes["session"].(map[string]any)["token"].(string)

	// Seed one archive-wide entity, one private entity, and a private link between them.
	_, ae := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", samTok, map[string]any{
		"name": "Archive One", "visibility": "archive",
	})
	_, pe := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", samTok, map[string]any{
		"name": "Private Two", "visibility": "private",
	})
	cL, linkRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entity-links", samTok, map[string]any{
		"from_entity_id": pe["id"].(string), "to_entity_id": ae["id"].(string), "relation": "sibling_of",
	})
	if cL != 201 {
		t.Fatalf("create private link: %d %+v", cL, linkRes)
	}
	linkID := linkRes["id"].(string)
	path := "/api/v1/archives/family/entity-links/" + linkID + "/make-archive-wide"

	// Anonymous -> 401; reader -> 403.
	if c, _ := doJSON(t, client, "POST", ts.URL+path, "", nil); c != 401 {
		t.Fatalf("anonymous expected 401, got %d", c)
	}
	if c, _ := doJSON(t, client, "POST", ts.URL+path, ruthTok, nil); c != 403 {
		t.Fatalf("reader expected 403, got %d", c)
	}

	// Token without private visibility -> 404 (byte-identical to missing).
	_, famTokRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", samTok, map[string]any{
		"kind": "api", "label": "fam", "archive_ids": []string{"*"}, "allowed_visibilities": []string{"family"}, "scopes": []string{"read", "write"},
	})
	if c, _ := doJSON(t, client, "POST", ts.URL+path, famTokRes["token"].(string), nil); c != 404 {
		t.Fatalf("non-private token expected 404, got %d", c)
	}

	// Non-owner -> 404.
	if c, _ := doJSON(t, client, "POST", ts.URL+path, alexTok, nil); c != 404 {
		t.Fatalf("non-owner expected 404, got %d", c)
	}

	// Still-private endpoint -> 400.
	if c, _ := doJSON(t, client, "POST", ts.URL+path, samTok, nil); c != 400 {
		t.Fatalf("private endpoint expected 400, got %d", c)
	}

	// Promote entity first; link remains private on disk & in API.
	if c, r := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities/"+pe["id"].(string)+"/make-archive-wide", samTok, nil); c != 200 {
		t.Fatalf("promote entity: %d %+v", c, r)
	}

	// Inject DB UPDATE trigger failure on entity_links: disk files must remain byte-identical!
	archEntPath := filepath.Join(dataDir, "archives", "family", "entities.json")
	privEntPath := filepath.Join(dataDir, "archives", "family", "private", "sam", "entities.json")
	beforeArch, _ := os.ReadFile(archEntPath)
	beforePriv, _ := os.ReadFile(privEntPath)

	sqlDB := h.db.(*sql.DB)
	if _, err := sqlDB.Exec(`CREATE TEMP TRIGGER fail_el_upd BEFORE UPDATE ON entity_links BEGIN SELECT RAISE(ABORT, 'injected db fail'); END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if cFail, _ := doJSON(t, client, "POST", ts.URL+path, samTok, nil); cFail < 400 {
		t.Fatalf("expected failure with injected DB error, got %d", cFail)
	}
	_, _ = sqlDB.Exec(`DROP TRIGGER fail_el_upd;`)

	afterArch, _ := os.ReadFile(archEntPath)
	afterPriv, _ := os.ReadFile(privEntPath)
	if !bytes.Equal(beforeArch, afterArch) || !bytes.Equal(beforePriv, afterPriv) {
		t.Fatalf("DB failure during make-archive-wide mutated disk catalog files")
	}

	// Without injected error, owner promotion succeeds 200.
	if cOK, resOK := doJSON(t, client, "POST", ts.URL+path, samTok, nil); cOK != 200 || resOK["visibility"] != "archive" {
		t.Fatalf("expected 200 visibility=archive, got %d %+v", cOK, resOK)
	}
}

func TestRound5_ReaderExportForbiddenAndDraftedByRedaction(t *testing.T) {
	_, _, ts, sess := setupReviewServer(t)
	samTok := sess.Token
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, samTok)

	// Reader cannot export folder (403).
	cInv, invRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/invitations", samTok, map[string]any{
		"role": "reader", "email": "ruth2@example.com",
	})
	if cInv != 201 {
		t.Fatalf("invite: %d", cInv)
	}
	_, accRes := doJSON(t, client, "POST", ts.URL+"/api/v1/invitations/accept", "", map[string]any{
		"token": invRes["token"].(string), "username": "ruth2", "display_name": "Ruth 2", "password": "ruth-password-123",
	})
	ruthTok := accRes["session"].(map[string]any)["token"].(string)
	if cExp, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/export/folder", ruthTok, map[string]any{}); cExp != http.StatusForbidden {
		t.Fatalf("reader export expected 403, got %d", cExp)
	}

	// Owner creates an MCP-drafted family entry and publishes via Done.
	cTok, mcpRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", samTok, map[string]any{
		"kind": "mcp", "label": "StudioAgent", "archive_ids": []string{"*"}, "allowed_visibilities": []string{"private", "family"}, "scopes": []string{"read", "draft"},
	})
	if cTok != 201 {
		t.Fatalf("mint mcp: %d %+v", cTok, mcpRes)
	}
	mcpTok := mcpRes["token"].(string)
	cDraft, draftRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", mcpTok, map[string]any{
		"record_type": "entry",
		"content": map[string]any{
			"type": "text", "visibility": "family",
			"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-01"}},
			"title": "MCP Authored Family Entry",
		},
	})
	if cDraft != 201 {
		t.Fatalf("create mcp draft: %d %+v", cDraft, draftRes)
	}
	cEd, entRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts/"+draftRes["id"].(string)+"/done", samTok, nil)
	if cEd != 200 {
		t.Fatalf("done mcp draft: %d %+v", cEd, entRes)
	}
	eid := entRes["id"].(string)

	// Owner sees drafted_by; non-owner sees drafted_by redacted to nil.
	cOwn, gOwn := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries/"+eid, samTok, nil)
	if cOwn != 200 {
		t.Fatalf("owner get: %d", cOwn)
	}
	if gOwn["entry"].(map[string]any)["revision"].(map[string]any)["drafted_by"] != "agent:StudioAgent" {
		t.Fatalf("owner expected drafted_by preserved, got %+v", gOwn["entry"])
	}
	cAlex, gAlex := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries/"+eid, alexTok, nil)
	if cAlex != 200 {
		t.Fatalf("alex get: %d", cAlex)
	}
	if gAlex["entry"].(map[string]any)["revision"].(map[string]any)["drafted_by"] != nil {
		t.Fatalf("non-owner expected entry.revision.drafted_by nil, got %+v", gAlex["entry"])
	}
	for _, r := range gAlex["revisions"].([]any) {
		if r.(map[string]any)["drafted_by"] != nil {
			t.Fatalf("non-owner expected revisions[*].drafted_by nil, got %+v", r)
		}
	}
	_ = auth.SessionCookieName
}
