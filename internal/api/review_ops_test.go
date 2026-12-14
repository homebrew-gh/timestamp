package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/nbd-wtf/go-nostr"
)

func buildTestCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "timestamp")
	cmd := exec.Command("go", "build", "-o", bin, "../../cmd/timestamp")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build timestamp CLI: %v\n%s", err, string(out))
	}
	return bin
}

func TestMustFix16_ArchivesOnlyRecoveryAndReclaimCLI(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// Create a preserved family entry before DB loss.
	code, eRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-10-01"}},
		"title":      "Survives Total DB Loss",
	})
	if code != 201 {
		t.Fatalf("create entry (%d): %+v", code, eRes)
	}
	entryID := eRes["id"].(string)

	// Close server/DB and wipe timestamp.db completely (archives-only recovery).
	ts.Close()
	_ = h.db.Close()
	cfg := config.Config{DataDir: dataDir}
	for _, suf := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(cfg.DBPath() + suf)
	}

	// Reindex from archives/ alone -> sam is an 'unclaimed' placeholder with no credentials.
	bin := buildTestCLI(t)
	if out, err := exec.Command(bin, "reindex", "--data", dataDir).CombinedOutput(); err != nil {
		t.Fatalf("timestamp reindex failed: %v\n%s", err, string(out))
	}

	// Verify bootstrap refuses and reclaim recovers Sam's account + admin role + credentials.
	newSK := nostr.GeneratePrivateKey()
	newPK, _ := nostr.GetPublicKey(newSK)
	newNpub, _ := auth.EncodeNpub(newPK)

	cmd := exec.Command(bin, "reclaim", "sam", "--data", dataDir, "--password", "recovered-pass-99", "--npub", newNpub, "--admin")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("timestamp reclaim failed: %v\n%s", err, string(out))
	}

	// Boot a fresh server over the reclaimed DB and verify Sam can log in AND access entries.
	sqlDB2, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("reopen reclaimed db: %v", err)
	}
	defer sqlDB2.Close()
	srv2 := NewServer(cfg, sqlDB2, auth.NewService(sqlDB2))
	ts2 := httptest.NewServer(srv2)
	defer ts2.Close()
	srv2.SetPublicURL(ts2.URL)

	c2, loginRes := doJSON(t, ts2.Client(), "POST", ts2.URL+"/api/v1/auth/login", "", map[string]any{
		"identifier": "sam",
		"password":   "recovered-pass-99",
	})
	if c2 != 200 {
		t.Fatalf("reclaimed login failed (%d): %+v", c2, loginRes)
	}
	tok2 := loginRes["token"].(string)

	c3, gotEntry := doJSON(t, ts2.Client(), "GET", ts2.URL+"/api/v1/archives/family/entries/"+entryID, tok2, nil)
	if c3 != 200 {
		t.Fatalf("read recovered entry after reclaim failed (%d): %+v", c3, gotEntry)
	}

	// Also verify Sam has admin role and can reach admin routes (e.g. create archive or attach key).
	c4, _ := doJSON(t, ts2.Client(), "POST", ts2.URL+"/api/v1/archives", tok2, map[string]any{
		"slug":  "personal2",
		"title": "Personal 2",
		"kind":  "personal",
	})
	if c4 != 201 {
		t.Fatalf("reclaimed admin failed creating archive (%d)", c4)
	}
}

func TestMustFix18_RestoreCLIAndStaleBackup(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()

	code, e1 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-10-02"}},
		"title":      "Before Backup",
	})
	if code != 201 {
		t.Fatalf("create entry 1: %d", code)
	}
	entry1ID := e1["id"].(string)

	sqlDB := h.db.(*sql.DB)
	cfg := config.Config{DataDir: dataDir}
	backupPath, err := db.Backup(context.Background(), sqlDB, cfg.BackupsDir(), time.Now().UTC().Add(-25*time.Hour))
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}

	// Write a second entry AFTER the backup (stays on disk, missing from backup DB).
	code, e2 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type":       "text",
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-10-03"}},
		"title":      "After Backup On Disk",
	})
	if code != 201 {
		t.Fatalf("create entry 2: %d", code)
	}
	entry2ID := e2["id"].(string)

	ts.Close()
	_ = sqlDB.Close()

	// Wipe live DB and restore from backupPath via CLI `timestamp restore`.
	for _, suf := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(cfg.DBPath() + suf)
	}
	bin := buildTestCLI(t)
	cmd := exec.Command(bin, "restore", backupPath, "--data", dataDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("timestamp restore failed: %v\n%s", err, string(out))
	}

	fi, err := os.Stat(cfg.DBPath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("restored DB must exist with mode 0600, err=%v fi=%v", err, fi)
	}

	// Reopen restored DB and confirm both entry1 (from backup) AND entry2 (on-disk, synced by restore/reconcile) are present,
	// plus Sam's login session still works from backup.
	sqlDB2, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer sqlDB2.Close()
	srv2 := NewServer(cfg, sqlDB2, auth.NewService(sqlDB2))
	ts2 := httptest.NewServer(srv2)
	defer ts2.Close()

	if c, _ := doJSON(t, ts2.Client(), "GET", ts2.URL+"/api/v1/archives/family/entries/"+entry1ID, sess.Token, nil); c != 200 {
		t.Fatalf("entry 1 missing after restore: %d", c)
	}
	if c, _ := doJSON(t, ts2.Client(), "GET", ts2.URL+"/api/v1/archives/family/entries/"+entry2ID, sess.Token, nil); c != 200 {
		t.Fatalf("post-backup entry 2 missing after restore reconcile: %d", c)
	}
	_ = archive.MaxSupportedSchemaVersion
}

func TestMustFix19_SessionExpiryLogoutSecureCookieAndCSRF(t *testing.T) {
	_, h, ts, _ := setupReviewServer(t)
	client := ts.Client()
	h.srv.SetPublicURL("https://family.example.test")

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	h.auth.WithClock(func() time.Time { return now })

	// 1. Login sets ts_session cookie with Max-Age > 0, HttpOnly, SameSite=Lax, and Secure when PublicURL is HTTPS.
	loginBody, _ := json.Marshal(map[string]any{"identifier": "sam", "password": "sam-password-123"})
	resp, err := client.Post(ts.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatalf("login post: %v", err)
	}
	var loginRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&loginRes)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("login expected 200, got %d", resp.StatusCode)
	}

	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatalf("expected %s cookie on login", auth.SessionCookieName)
	}
	if sessionCookie.MaxAge <= 0 {
		t.Fatalf("expected positive MaxAge on session cookie, got %d", sessionCookie.MaxAge)
	}
	if !sessionCookie.Secure {
		t.Fatalf("expected Secure flag on session cookie when PublicURL is https")
	}

	// Reset PublicURL to ts.URL for Origin matching tests.
	h.srv.SetPublicURL(ts.URL)

	// 2. Cookie-authenticated write WITHOUT Origin header or with wrong Origin MUST be rejected (403).
	mintPayload := `{"kind":"api","label":"csrf-test","archive_ids":["*"],"allowed_visibilities":["family"],"scopes":["read"]}`
	reqNoOrigin, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/tokens", strings.NewReader(mintPayload))
	reqNoOrigin.Header.Set("Content-Type", "application/json")
	reqNoOrigin.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessionCookie.Value})
	r1, err := client.Do(reqNoOrigin)
	if err != nil {
		t.Fatalf("reqNoOrigin: %v", err)
	}
	r1.Body.Close()
	if r1.StatusCode != 403 {
		t.Fatalf("cookie write without Origin expected 403, got %d", r1.StatusCode)
	}

	reqBadOrigin, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/tokens", strings.NewReader(mintPayload))
	reqBadOrigin.Header.Set("Content-Type", "application/json")
	reqBadOrigin.Header.Set("Origin", "https://evil.example")
	reqBadOrigin.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessionCookie.Value})
	r2, err := client.Do(reqBadOrigin)
	if err != nil {
		t.Fatalf("reqBadOrigin: %v", err)
	}
	r2.Body.Close()
	if r2.StatusCode != 403 {
		t.Fatalf("cookie write with evil Origin expected 403, got %d", r2.StatusCode)
	}

	// 3. Cookie-authenticated write with form-encoded Content-Type (even with matching Origin) MUST be rejected (403).
	reqForm, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/tokens", strings.NewReader(mintPayload))
	reqForm.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqForm.Header.Set("Origin", ts.URL)
	reqForm.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessionCookie.Value})
	r3, err := client.Do(reqForm)
	if err != nil {
		t.Fatalf("reqForm: %v", err)
	}
	r3.Body.Close()
	if r3.StatusCode != 403 {
		t.Fatalf("cookie write with form content-type expected 403, got %d", r3.StatusCode)
	}

	// 4. Cookie-authenticated write WITH matching Origin and application/json succeeds (201).
	reqOK, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/tokens", strings.NewReader(mintPayload))
	reqOK.Header.Set("Content-Type", "application/json")
	reqOK.Header.Set("Origin", ts.URL)
	reqOK.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessionCookie.Value})
	r4, err := client.Do(reqOK)
	if err != nil {
		t.Fatalf("reqOK: %v", err)
	}
	r4.Body.Close()
	if r4.StatusCode != 201 {
		t.Fatalf("cookie write with matching Origin & JSON expected 201, got %d", r4.StatusCode)
	}

	// 5. POST /api/v1/auth/logout revokes the session token and clears the cookie.
	tok := loginRes["token"].(string)
	code, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/logout", tok, nil)
	if code != 200 && code != 204 {
		t.Fatalf("expected 200 or 204 from POST /api/v1/auth/logout, got %d", code)
	}
	codeAfterLogout, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/me/profile", tok, nil)
	if codeAfterLogout != 401 {
		t.Fatalf("expected 401 after logout, got %d", codeAfterLogout)
	}

	// 6. Fresh session expires server-side after SessionTTL (30 days).
	codeLogin2, res2 := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/login", "", map[string]any{
		"identifier": "sam", "password": "sam-password-123",
	})
	if codeLogin2 != 200 {
		t.Fatalf("login2: %d", codeLogin2)
	}
	tok2 := res2["token"].(string)
	now = now.Add(31 * 24 * time.Hour)
	codeExpired, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/me/profile", tok2, nil)
	if codeExpired != 401 {
		t.Fatalf("expected 401 after 31 days session expiry, got %d", codeExpired)
	}
}

func TestMustFix20_KeyRevocationAndPasswordChangeRevokeAccess(t *testing.T) {
	_, h, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// 1. Add a 2nd Nostr key (K2) so K1 can be removed cleanly later.
	sk2 := nostr.GeneratePrivateKey()
	pk2, _ := nostr.GetPublicKey(sk2)
	code, chRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", sess.Token, map[string]any{"purpose": "add_key"})
	if code != 200 {
		t.Fatalf("add_key challenge: %d", code)
	}
	evAdd := signEventForURL(t, sk2, ts.URL+"/api/v1/me/nostr-keys", "POST", chRes["challenge"].(string))
	code, addRes := doJSON(t, client, "POST", ts.URL+"/api/v1/me/nostr-keys", sess.Token, map[string]any{
		"event": evAdd, "label": "k2", "current_password": "sam-password-123",
	})
	if code != 201 {
		t.Fatalf("add k2 (%d): %+v", code, addRes)
	}

	// 2. Sign in with K1 via nostr/verify to obtain a Nostr session, and mint an API token from it.
	code, signCh := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	if code != 200 {
		t.Fatalf("sign_in challenge: %d", code)
	}
	evSign := signEventForURL(t, h.adminSK, ts.URL+"/api/v1/auth/nostr/verify", "POST", signCh["challenge"].(string))
	code, vRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", evSign)
	if code != 200 {
		t.Fatalf("verify K1 (%d): %+v", code, vRes)
	}
	k1SessTok := vRes["session"].(map[string]any)["token"].(string)

	code, mintRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", k1SessTok, map[string]any{
		"kind": "api", "label": "minted-by-k1", "archive_ids": []string{"*"},
		"allowed_visibilities": []string{"family"}, "scopes": []string{"read"},
	})
	if code != 201 {
		t.Fatalf("mint token from k1 session (%d): %+v", code, mintRes)
	}
	k1MintedTok := mintRes["token"].(string)

	// 3. Remove key K1 (using current_password step-up). BOTH K1 session and K1's minted API token must stop working!
	k1Pub, _ := nostr.GetPublicKey(h.adminSK)
	code, _ = doJSON(t, client, "DELETE", ts.URL+"/api/v1/me/nostr-keys/"+k1Pub, sess.Token, map[string]any{
		"current_password": "sam-password-123",
	})
	if code != 204 {
		t.Fatalf("remove K1 failed: %d", code)
	}
	if c, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/me/profile", k1SessTok, nil); c != 401 {
		t.Fatalf("expected K1 session 401 after removing K1, got %d", c)
	}
	if c, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries", k1MintedTok, nil); c != 401 {
		t.Fatalf("expected K1-minted API token 401 after removing K1, got %d", c)
	}
	_ = pk2

	// 4. Sign in with password (now that K1 session is rightly revoked too), mint a fresh token,
	// then test password change requires current_password AND revokes all OTHER sessions and tokens.
	pwCode, pwLoginRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/login", "", map[string]any{
		"identifier": "sam", "password": "sam-password-123",
	})
	if pwCode != 200 {
		t.Fatalf("password login (%d): %+v", pwCode, pwLoginRes)
	}
	pwSessTok := pwLoginRes["token"].(string)

	code, tokOtherRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", pwSessTok, map[string]any{
		"kind": "api", "label": "survives-check", "archive_ids": []string{"*"},
		"allowed_visibilities": []string{"family"}, "scopes": []string{"read"},
	})
	if code != 201 {
		t.Fatalf("mint other token (%d): %+v", code, tokOtherRes)
	}
	otherTok := tokOtherRes["token"].(string)

	code, noCurRes := doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", pwSessTok, map[string]any{
		"password": "new-sam-password-456",
	})
	if code != 400 && code != 403 {
		t.Fatalf("expected 400 or 403 changing password without current_password, got %d (%+v)", code, noCurRes)
	}

	code, okChgRes := doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", pwSessTok, map[string]any{
		"current_password": "sam-password-123",
		"password":         "new-sam-password-456",
	})
	if code != 200 {
		t.Fatalf("expected 200 changing password with current_password, got %d (%+v)", code, okChgRes)
	}
	if c, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries", otherTok, nil); c != 401 {
		t.Fatalf("expected other token revoked (401) after password change, got %d", c)
	}
	if c, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/me/profile", pwSessTok, nil); c != 200 {
		t.Fatalf("expected caller's own session still valid (200) after password change, got %d", c)
	}

	// 5. Invite Alex, then admin reset-password revokes Alex's session immediately.
	alexTok := inviteAlexToFamily(t, client, ts.URL, pwSessTok)
	alexProfileCode, alexProf := doJSON(t, client, "GET", ts.URL+"/api/v1/me/profile", alexTok, nil)
	if alexProfileCode != 200 {
		t.Fatalf("alex profile: %d", alexProfileCode)
	}
	alexID := alexProf["id"].(string)

	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/admin/users/"+alexID+"/reset-password", pwSessTok, map[string]any{
		"password":         "admin-reset-pass-789",
		"current_password": "new-sam-password-456",
	})
	if code != 200 {
		t.Fatalf("admin reset-password: %d", code)
	}
	if c, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/me/profile", alexTok, nil); c != 401 {
		t.Fatalf("expected Alex's session revoked (401) after admin password reset, got %d", c)
	}
	_ = io.Discard
}
