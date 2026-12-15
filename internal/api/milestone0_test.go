package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

func doJSONWithHeaders(t *testing.T, client *http.Client, method, url string, body any, headers map[string]string) int {
	t.Helper()
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(method, url, bytes.NewReader(b))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do %s %s: %v", method, url, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestR5A2_AdminSelfPasswordResetKeepsActingSession(t *testing.T) {
	_, h, ts, sess1 := setupReviewServer(t)
	client := ts.Client()
	sqlDB := h.db.(*sql.DB)

	// Log in a second session for the same admin.
	c2, lRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/login", "", map[string]any{
		"identifier": "sam", "password": "sam-password-123",
	})
	if c2 != 200 {
		t.Fatalf("second admin login: %d %+v", c2, lRes)
	}
	sess2Tok := lRes["token"].(string)

	// Also invite Alex and log him in so we verify resetting another user still revokes their sessions.
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess1.Token)
	var alexUID string
	if err := sqlDB.QueryRow(`SELECT id FROM users WHERE username = 'alex'`).Scan(&alexUID); err != nil {
		t.Fatalf("select alex id: %v", err)
	}

	// Admin resets OWN password with step-up current_password using sess1.
	cSelf, rSelf := doJSON(t, client, "POST", ts.URL+"/api/v1/admin/users/"+sess1.User.ID+"/reset-password", sess1.Token, map[string]any{
		"password":         "sam-new-secret-123",
		"current_password": "sam-password-123",
	})
	if cSelf != 200 {
		t.Fatalf("admin self reset: %d %+v", cSelf, rSelf)
	}

	// Acting session (sess1) MUST still work!
	if cMe, rMe := doJSON(t, client, "GET", ts.URL+"/api/v1/me/profile", sess1.Token, nil); cMe != 200 {
		t.Errorf("[R5-A2] acting admin session rejected after self password reset: %d %+v", cMe, rMe)
	}
	// Other admin session (sess2) MUST be revoked!
	if cOther, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/me/profile", sess2Tok, nil); cOther != 401 {
		t.Errorf("[R5-A2] other admin session survived self password reset: got %d want 401", cOther)
	}

	// Admin resets Alex's password with updated current_password -> Alex's session must be revoked.
	cAl, rAl := doJSON(t, client, "POST", ts.URL+"/api/v1/admin/users/"+alexUID+"/reset-password", sess1.Token, map[string]any{
		"password":         "alex-new-pass-123",
		"current_password": "sam-new-secret-123",
	})
	if cAl != 200 {
		t.Fatalf("admin reset alex: %d %+v", cAl, rAl)
	}
	if cAlexMe, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/me/profile", alexTok, nil); cAlexMe != 401 {
		t.Errorf("[R5-A2] target user session survived admin reset: got %d want 401", cAlexMe)
	}
}

func TestR5A6_UnknownLoginIdentifiersBoundedWithoutAffectingRealAccounts(t *testing.T) {
	_, h, ts, _ := setupReviewServer(t)
	srv := h.srv
	srv.cfg.TrustProxy = true
	srv.unknownAcctLimiter.SetMaxKeys(8)
	srv.SetRateLimits(10000, 10000)
	srv.SetPasswordLimits(100, 5, 3)

	t0 := time.Now().UTC()
	srv.now = func() time.Time { return t0 }
	client := ts.Client()

	// Saturate real account "sam" failure ceiling first.
	for i := 0; i < 6; i++ {
		doJSONWithHeaders(t, client, "POST", ts.URL+"/api/v1/auth/login", map[string]any{
			"identifier": "sam", "password": "wrong",
		}, map[string]string{"X-Forwarded-For": fmt.Sprintf("198.51.100.%d", i+1)})
	}
	cCeiling := doJSONWithHeaders(t, client, "POST", ts.URL+"/api/v1/auth/login", map[string]any{
		"identifier": "sam", "password": "wrong",
	}, map[string]string{"X-Forwarded-For": "198.51.100.200"})
	if cCeiling != 429 {
		t.Fatalf("precondition: expected sam at 429 ceiling, got %d", cCeiling)
	}
	pwBucketsBefore := srv.pwLimiter.Len()

	// Flood 40 distinct unknown usernames across distinct IPs.
	got429 := 0
	for i := 0; i < 40; i++ {
		c := doJSONWithHeaders(t, client, "POST", ts.URL+"/api/v1/auth/login", map[string]any{
			"identifier": fmt.Sprintf("nonexistent-user-%d", i), "password": "wrong",
		}, map[string]string{"X-Forwarded-For": fmt.Sprintf("203.0.113.%d", i+1)})
		if c == 429 {
			got429++
		}
	}
	if got429 == 0 {
		t.Errorf("[R5-A6] expected unknownAcctLimiter cap (8) to fail closed with 429 on flood")
	}
	if gotUnknown := srv.unknownAcctLimiter.Len(); gotUnknown > 8 {
		t.Errorf("[R5-A6] unknownAcctLimiter exceeded cap 8: got %d", gotUnknown)
	}
	// pwLimiter must NOT grow with acct:raw:* buckets from unknown users.
	srv.pwLimiter.mu.Lock()
	rawKeys := 0
	for k := range srv.pwLimiter.buckets {
		if len(k) >= 9 && k[:9] == "acct:raw:" {
			rawKeys++
		}
	}
	srv.pwLimiter.mu.Unlock()
	if rawKeys > 0 {
		t.Errorf("[R5-A6] pwLimiter accumulated %d unbounded acct:raw:* keys (total before=%d now=%d)", rawKeys, pwBucketsBefore, srv.pwLimiter.Len())
	}

	// Real account ceiling must still hold untouched.
	cAfter := doJSONWithHeaders(t, client, "POST", ts.URL+"/api/v1/auth/login", map[string]any{
		"identifier": "sam", "password": "wrong",
	}, map[string]string{"X-Forwarded-For": "198.51.100.201"})
	if cAfter != 429 {
		t.Errorf("[R5-A6] real account failure ceiling was evicted/broken after unknown flood: got %d want 429", cAfter)
	}
}

func TestR5D2_APIMalformedEncryptionHiddenAndReadOnly(t *testing.T) {
	dataDir, _, ts, sess := setupReviewServer(t)
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)

	cCr, resCr := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"visibility": "family",
		"title":      "Initially Family Plaintext",
		"body":       "Family visible text",
		"times": map[string]any{
			"recorded_utc": "2026-12-13T10:00:00Z", "recorded_timezone": "UTC",
			"date_about": map[string]any{"date_sort": "2026-12-13", "date_start": "2026-12-13", "date_end": "2026-12-13", "precision": "exact", "timezone": "UTC"},
		},
	})
	if cCr != 201 {
		t.Fatalf("create family entry: %d %+v", cCr, resCr)
	}
	eid := resCr["id"].(string)

	// Hand-edit on disk to empty encryption object "encryption": {}.
	entryJSON := filepath.Join(dataDir, "archives", "family", "family", "2026", "2026-12-13_"+eid, "entry.json")
	raw, err := os.ReadFile(entryJSON)
	if err != nil {
		t.Fatalf("read entry.json: %v", err)
	}
	var m map[string]any
	_ = archive.DecodeJSONUseNumber(raw, &m)
	m["encryption"] = map[string]any{}
	patched, _ := archive.MarshalCanonical(m)
	if err := archive.WriteFileAtomic(entryJSON, patched, 0o644); err != nil {
		t.Fatalf("write entry.json: %v", err)
	}

	// Reopen server on same DataDir so startup reconcile processes the edit.
	cfg2 := config.Config{DataDir: dataDir}
	db2, err := db.Open(cfg2.DBPath())
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer db2.Close()
	srv2 := NewServer(cfg2, db2, auth.NewService(db2))
	ts2 := httptest.NewServer(srv2)
	defer ts2.Close()
	srv2.SetPublicURL(ts2.URL)
	c2 := ts2.Client()

	// Non-owner (alex) gets 404; owner PATCH returns 409 read-only.
	if cGet, _ := doJSON(t, c2, "GET", ts2.URL+"/api/v1/archives/family/entries/"+eid, alexTok, nil); cGet != 404 {
		t.Errorf("[R5-D2] non-owner GET of malformed-encryption entry returned %d, want 404", cGet)
	}
	if cPatch, _ := doJSON(t, c2, "PATCH", ts2.URL+"/api/v1/archives/family/entries/"+eid, sess.Token, map[string]any{
		"expected_revision": 1, "body": "should refuse",
	}); cPatch != 409 {
		t.Errorf("[R5-D2] owner PATCH of malformed-encryption entry returned %d, want 409 read-only", cPatch)
	}
}
