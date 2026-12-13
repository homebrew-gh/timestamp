package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func inviteAlexToFamily(t *testing.T, client *http.Client, baseURL, samTok string) string {
	t.Helper()
	code, invRes := doJSON(t, client, "POST", baseURL+"/api/v1/archives/family/invitations", samTok, map[string]any{
		"role":  "contributor",
		"email": "alex@example.com",
	})
	if code != 201 {
		t.Fatalf("create invite failed (%d): %+v", code, invRes)
	}
	code, accRes := doJSON(t, client, "POST", baseURL+"/api/v1/invitations/accept", "", map[string]any{
		"token":        invRes["token"].(string),
		"username":     "alex",
		"display_name": "Alex",
		"password":     "alex-secret-pass",
	})
	if code != 201 {
		t.Fatalf("accept invite failed (%d): %+v", code, accRes)
	}
	return accRes["session"].(map[string]any)["token"].(string)
}

func TestMustFix13_DraftDoneCannotWidenVisibility(t *testing.T) {
	_, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)

	// 1. Private entity & private entry advanced to revision 3.
	code, entRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind": "person", "visibility": "private", "name": "Secret Aunt",
	})
	if code != 201 {
		t.Fatalf("create private entity (%d): %+v", code, entRes)
	}
	privEntID := entRes["id"].(string)

	code, entryRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "private",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-07-04"}},
		"title":      "Private v1",
		"body":       "Very secret",
		"entity_ids": []string{privEntID},
	})
	if code != 201 {
		t.Fatalf("create private entry (%d): %+v", code, entryRes)
	}
	entryID := entryRes["id"].(string)

	for rev := 1; rev <= 2; rev++ {
		c, r := doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+entryID, sess.Token, map[string]any{
			"expected_revision": rev,
			"title":             fmt.Sprintf("Private v%d", rev+1),
		})
		if c != 200 {
			t.Fatalf("patch rev %d (%d): %+v", rev, c, r)
		}
	}

	// 2. Edit draft attempting to flip private -> family at base_revision=3.
	code, dRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", sess.Token, map[string]any{
		"record_type":   "entry",
		"target_id":     entryID,
		"base_revision": 3,
		"content": map[string]any{
			"visibility": "family",
			"title":      "Leaked via draft Done!",
		},
	})
	if code != 201 {
		t.Fatalf("create edit draft (%d): %+v", code, dRes)
	}
	draftID := dRes["id"].(string)

	code, doneRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts/"+draftID+"/done", sess.Token, nil)
	if code != 400 {
		t.Fatalf("expected 400 when Draft Done tries to widen private -> family, got %d (%+v)", code, doneRes)
	}

	// Verify entry stayed private at revision 3 and Alex cannot see it.
	code, _ = doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries/"+entryID, alexTok, nil)
	if code != 404 {
		t.Fatalf("Alex should NOT see private entry after failed widen, got %d", code)
	}

	// 3. after_death -> family via Draft Done must also fail.
	code, adRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "after_death",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-07-05"}},
		"title":      "Legacy note",
	})
	if code != 201 {
		t.Fatalf("create after_death entry (%d): %+v", code, adRes)
	}
	adID := adRes["id"].(string)
	code, adDraft := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", sess.Token, map[string]any{
		"record_type":   "entry",
		"target_id":     adID,
		"base_revision": 1,
		"content":       map[string]any{"visibility": "family"},
	})
	if code != 201 {
		t.Fatalf("create ad draft (%d): %+v", code, adDraft)
	}
	code, adDone := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts/"+adDraft["id"].(string)+"/done", sess.Token, nil)
	if code != 400 {
		t.Fatalf("expected 400 when Draft Done tries to widen after_death -> family, got %d (%+v)", code, adDone)
	}

	// 4. Narrowing family -> private via Draft Done IS allowed and must move folder & insert entry_removals.
	code, famRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-07-06"}},
		"title":      "Was family",
	})
	if code != 201 {
		t.Fatalf("create family entry (%d): %+v", code, famRes)
	}
	famID := famRes["id"].(string)
	code, narDraft := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", sess.Token, map[string]any{
		"record_type":   "entry",
		"target_id":     famID,
		"base_revision": 1,
		"content":       map[string]any{"visibility": "private"},
	})
	if code != 201 {
		t.Fatalf("create narrow draft (%d): %+v", code, narDraft)
	}
	code, narDone := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts/"+narDraft["id"].(string)+"/done", sess.Token, nil)
	if code != 200 {
		t.Fatalf("expected 200 when Draft Done narrows family -> private, got %d (%+v)", code, narDone)
	}

	sqlDB := h.db.(*sql.DB)
	var rel string
	if err := sqlDB.QueryRow(`SELECT manifest_relpath FROM entries WHERE id = ?`, famID).Scan(&rel); err != nil {
		t.Fatalf("query narrowed entry: %v", err)
	}
	if !strings.HasPrefix(rel, "private/sam/") {
		t.Fatalf("expected folder moved to private/sam/, got %q", rel)
	}
	var remCnt int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM entry_removals WHERE entry_id = ? AND reason = 'narrowed'`, famID).Scan(&remCnt)
	if remCnt != 1 {
		t.Fatalf("expected entry_removals row with reason='narrowed', got %d", remCnt)
	}
}

func TestMustFix14_TokenVisibilitiesAndScopesEnforced(t *testing.T) {
	_, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// Sam creates two private entries (one kept, one soft-deleted) and a private draft.
	code, pRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "private",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-08-01"}},
		"title":      "Private Diary",
	})
	if code != 201 {
		t.Fatalf("create private entry (%d): %+v", code, pRes)
	}
	privID := pRes["id"].(string)

	code, pDelRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "private",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-08-02"}},
		"title":      "Deleted Private",
	})
	if code != 201 {
		t.Fatalf("create 2nd private entry (%d): %+v", code, pDelRes)
	}
	delPrivID := pDelRes["id"].(string)
	code, _ = doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/entries/"+delPrivID, sess.Token, nil)
	if code != 204 {
		t.Fatalf("soft-delete private entry failed: %d", code)
	}

	code, pdRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", sess.Token, map[string]any{
		"record_type": "entry",
		"content": map[string]any{
			"type":       "text",
			"visibility": "private",
			"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-08-03"}},
			"title":      "My Private Draft Content",
		},
	})
	if code != 201 {
		t.Fatalf("create private draft (%d): %+v", code, pdRes)
	}
	privDraftID := pdRes["id"].(string)

	// Mint tokens:
	// a) family-only write token
	code, tokA := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "api", "label": "fam-write", "archive_ids": []string{"*"},
		"allowed_visibilities": []string{"family"}, "scopes": []string{"read", "draft", "write"},
	})
	if code != 201 {
		t.Fatalf("mint fam-write (%d): %+v", code, tokA)
	}
	famWriteTok := tokA["token"].(string)

	// b) family-only read-only token
	code, tokB := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "mcp", "label": "fam-ro", "archive_ids": []string{"*"},
		"allowed_visibilities": []string{"family"}, "scopes": []string{"read"},
	})
	if code != 201 {
		t.Fatalf("mint fam-ro (%d): %+v", code, tokB)
	}
	famReadTok := tokB["token"].(string)

	// c) private+family draft-only token (no write scope)
	code, tokC := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "api", "label": "helper", "archive_ids": []string{"*"},
		"allowed_visibilities": []string{"private", "family"}, "scopes": []string{"read", "draft"},
	})
	if code != 201 {
		t.Fatalf("mint draft-only (%d): %+v", code, tokC)
	}
	draftOnlyTok := tokC["token"].(string)

	// Test famWriteTok CANNOT touch Sam's private entries via share, delete, or restore.
	code, sRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+privID+"/share", famWriteTok, map[string]any{
		"visibility":        "family",
		"expected_revision": 1,
	})
	if code != 404 {
		t.Fatalf("family-only token must get 404 sharing private entry, got %d (%+v)", code, sRes)
	}

	code, dRes := doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/entries/"+privID+"?hard=true", famWriteTok, nil)
	if code != 404 {
		t.Fatalf("family-only token must get 404 deleting private entry, got %d (%+v)", code, dRes)
	}

	code, rRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+delPrivID+"/restore", famWriteTok, nil)
	if code != 404 {
		t.Fatalf("family-only token must get 404 restoring private entry, got %d (%+v)", code, rRes)
	}

	// Verify private entry is still intact for Sam's full session.
	code, _ = doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries/"+privID, sess.Token, nil)
	if code != 200 {
		t.Fatalf("private entry should still exist for owner, got %d", code)
	}

	// Test famReadTok CANNOT see private draft, CANNOT PUT/DELETE/Done drafts.
	code, listRes := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/drafts", famReadTok, nil)
	if code != 200 {
		t.Fatalf("GET /drafts with read token got %d (%+v)", code, listRes)
	}
	drafts := listRes["drafts"].([]any)
	for _, raw := range drafts {
		m := raw.(map[string]any)
		if m["id"] == privDraftID {
			t.Fatalf("family-only read token MUST NOT see private draft %s", privDraftID)
		}
	}

	code, _ = doJSON(t, client, "PUT", ts.URL+"/api/v1/archives/family/drafts/"+privDraftID, famReadTok, map[string]any{
		"content": map[string]any{"title": "tampered"},
	})
	if code != 403 && code != 404 {
		t.Fatalf("read-only token must NOT update draft, got %d", code)
	}

	code, _ = doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/drafts/"+privDraftID, famReadTok, nil)
	if code != 403 && code != 404 {
		t.Fatalf("read-only token must NOT delete draft, got %d", code)
	}

	// Test draftOnlyTok CAN manage private drafts but CANNOT Done them (missing write scope).
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts/"+privDraftID+"/done", draftOnlyTok, nil)
	if code != 403 {
		t.Fatalf("draft-only token without write scope must get 403 on Done, got %d", code)
	}

	// Verify famWriteTok CANNOT create or update/delete a private draft directly.
	code, badPrivDraft := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", famWriteTok, map[string]any{
		"record_type": "entry",
		"content": map[string]any{
			"type": "text", "visibility": "private",
			"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-08-04"}},
		},
	})
	if code != 403 {
		t.Fatalf("family-only token creating private draft must get 403, got %d (%+v)", code, badPrivDraft)
	}
}

func TestMustFix15_404EquivalenceNoExistenceOracle(t *testing.T) {
	_, _, ts, sess := setupReviewServer(t)
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)

	// Sam creates private entity, private shared_event, private entry, and private draft.
	code, entRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind": "person", "visibility": "private", "name": "Hidden Entity",
	})
	if code != 201 {
		t.Fatalf("create private entity: %d", code)
	}
	privEntID := entRes["id"].(string)

	code, evRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/shared-events", sess.Token, map[string]any{
		"visibility": "private", "title": "Hidden Event", "date_sort": "2026-09-01",
	})
	if code != 201 {
		t.Fatalf("create private event: %d", code)
	}
	privEventID := evRes["id"].(string)

	code, eRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "private",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-09-01"}},
		"title":      "Hidden Entry",
	})
	if code != 201 {
		t.Fatalf("create private entry: %d", code)
	}
	privEntryID := eRes["id"].(string)

	fakeID := uuid.Must(uuid.NewV7()).String()

	checkSameResponse := func(name, method, pathPrivate, pathFake, tok string, bodyFn func(string) map[string]any) {
		t.Helper()
		var bPriv, bFake map[string]any
		if bodyFn != nil {
			bPriv = bodyFn(privEntryID)
			bFake = bodyFn(fakeID)
		}
		c1, r1 := doJSON(t, client, method, ts.URL+pathPrivate, tok, bPriv)
		c2, r2 := doJSON(t, client, method, ts.URL+pathFake, tok, bFake)
		if c1 != 404 || c2 != 404 || fmt.Sprint(r1) != fmt.Sprint(r2) {
			t.Fatalf("%s oracle leak: real private=(%d %v) vs nonexistent=(%d %v)", name, c1, r1, c2, r2)
		}
	}

	checkSameResponse("GET entry", "GET",
		"/api/v1/archives/family/entries/"+privEntryID,
		"/api/v1/archives/family/entries/"+fakeID, alexTok, nil)
	checkSameResponse("PATCH entry", "PATCH",
		"/api/v1/archives/family/entries/"+privEntryID,
		"/api/v1/archives/family/entries/"+fakeID, alexTok,
		func(string) map[string]any { return map[string]any{"expected_revision": 1, "title": "hack"} })
	checkSameResponse("DELETE entry", "DELETE",
		"/api/v1/archives/family/entries/"+privEntryID,
		"/api/v1/archives/family/entries/"+fakeID, alexTok, nil)
	checkSameResponse("SHARE entry", "POST",
		"/api/v1/archives/family/entries/"+privEntryID+"/share",
		"/api/v1/archives/family/entries/"+fakeID+"/share", alexTok,
		func(string) map[string]any { return map[string]any{"visibility": "family", "expected_revision": 1} })
	checkSameResponse("DRAFT targeting entry", "POST",
		"/api/v1/archives/family/drafts",
		"/api/v1/archives/family/drafts", alexTok,
		func(id string) map[string]any {
			return map[string]any{"record_type": "entry", "target_id": id, "base_revision": 1, "content": map[string]any{"title": "x"}}
		})

	// Entity ref & shared_event ref oracle: referencing someone else's private entity/event
	// MUST return identical 400 (never 404 vs 400).
	cEnt1, rEnt1 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", alexTok, map[string]any{
		"type":       "text",
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-09-02"}},
		"entity_ids": []string{privEntID},
	})
	cEnt2, rEnt2 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", alexTok, map[string]any{
		"type":       "text",
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-09-02"}},
		"entity_ids": []string{uuid.Must(uuid.NewV7()).String()},
	})
	if cEnt1 != 400 || cEnt2 != 400 {
		t.Fatalf("entity ref oracle: private=%d (%v) vs missing=%d (%v)", cEnt1, rEnt1, cEnt2, rEnt2)
	}

	cEv1, rEv1 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", alexTok, map[string]any{
		"type":            "text",
		"visibility":      "family",
		"times":           map[string]any{"date_about": map[string]any{"date_sort": "2026-09-02"}},
		"shared_event_id": privEventID,
	})
	cEv2, rEv2 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", alexTok, map[string]any{
		"type":            "text",
		"visibility":      "family",
		"times":           map[string]any{"date_about": map[string]any{"date_sort": "2026-09-02"}},
		"shared_event_id": uuid.Must(uuid.NewV7()).String(),
	})
	if cEv1 != 400 || cEv2 != 400 {
		t.Fatalf("shared_event ref oracle: private=%d (%v) vs missing=%d (%v)", cEv1, rEv1, cEv2, rEv2)
	}
}
