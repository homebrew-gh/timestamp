package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/nbd-wtf/go-nostr"
)

func setupReviewServer(t *testing.T) (string, *dbHolder, *httptest.Server, *auth.SessionResult) {
	t.Helper()
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	cfg := config.Config{DataDir: dataDir}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	authSvc := auth.NewService(sqlDB)
	srv := NewServer(cfg, sqlDB, authSvc)
	ts := httptest.NewServer(srv)
	srv.SetPublicURL(ts.URL)
	t.Cleanup(func() {
		ts.Close()
		_ = sqlDB.Close()
	})

	// Bootstrap admin sam + archive "family" directly via Service + DB/disk helper
	// so tests stay independent of whether HTTP /bootstrap exists.
	sk := nostr.GeneratePrivateKey()
	pk, _ := nostr.GetPublicKey(sk)
	npub, _ := auth.EncodeNpub(pk)
	sess, err := authSvc.BootstrapAdmin(context.Background(), "sam", "Sam", "sam@example.com", "sam-password-123", npub)
	if err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	if _, err := srv.createArchiveRecord(context.Background(), "family", "Family", "family", true, sess.User.ID, sess.User.Username); err != nil {
		t.Fatalf("createArchiveRecord: %v", err)
	}
	return dataDir, &dbHolder{db: sqlDB, auth: authSvc, srv: srv, adminSK: sk}, ts, sess
}

type dbHolder struct {
	db      interface{ Close() error }
	auth    *auth.Service
	srv     *Server
	adminSK string
}

func TestMustFix01_ReadOnlyTokenCannotEscalateOrTouchAccountRoutes(t *testing.T) {
	_, h, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// Mint a read-only, family-only MCP token from Sam's human session.
	code, tokRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind":                 "mcp",
		"label":                "Hermes RO",
		"archive_ids":          []string{"*"},
		"allowed_visibilities": []string{"family"},
		"scopes":               []string{"read"},
	})
	if code != 201 {
		t.Fatalf("mint mcp token failed (%d): %+v", code, tokRes)
	}
	mcpTok := tokRes["token"].(string)

	// 1. Read-only MCP token must NOT mint broader API tokens.
	code, mintAttempt := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", mcpTok, map[string]any{
		"kind":                 "api",
		"label":                "escalated",
		"archive_ids":          []string{"*"},
		"allowed_visibilities": []string{"private", "family"},
		"scopes":               []string{"read", "draft", "write"},
	})
	if code != 403 {
		t.Fatalf("expected 403 when mcp token tries to mint tokens, got %d (%+v)", code, mintAttempt)
	}

	// 2. Read-only MCP token must NOT reach /me/profile.
	code, _ = doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", mcpTok, map[string]any{
		"password": "attacker-password-999",
	})
	if code != 403 {
		t.Fatalf("expected 403 on PATCH /me/profile with mcp token, got %d", code)
	}

	// 3. Read-only MCP token must NOT attach a Nostr key.
	skAtt := nostr.GeneratePrivateKey()
	ev := signEventForURL(t, skAtt, ts.URL+"/api/v1/me/nostr-keys", "POST", "fake")
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/me/nostr-keys", mcpTok, map[string]any{
		"label": "attacker",
		"event": ev,
	})
	if code != 403 {
		t.Fatalf("expected 403 on POST /me/nostr-keys with mcp token, got %d", code)
	}

	// 4. Read-only MCP token must NOT create invitations.
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/invitations", mcpTok, map[string]any{
		"role":  "owner",
		"email": "evil@example.com",
	})
	if code != 403 {
		t.Fatalf("expected 403 on POST /invitations with mcp token, got %d", code)
	}

	// 5. Read-only MCP token must NOT reach admin routes.
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/admin/users/"+sess.User.ID+"/reset-password", mcpTok, map[string]any{
		"password": "hacked-password-123",
	})
	if code != 403 {
		t.Fatalf("expected 403 on admin reset-password with mcp token, got %d", code)
	}

	// 6. Human session minting an API token with read-only API token subset check:
	// first test that even an API token cannot mint a token (non-human), and human
	// cannot mint an invalid scope name.
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind":   "api",
		"label":  "badscope",
		"scopes": []string{"superuser"},
	})
	if code != 400 {
		t.Fatalf("expected 400 on unknown scope name, got %d", code)
	}
	_ = h
}

func TestMustFix02_NIP98RejectsSpoofedHostAndRelativeURL(t *testing.T) {
	_, h, ts, _ := setupReviewServer(t)
	client := ts.Client()

	// Helper to get a sign_in challenge.
	getCh := func() string {
		code, res := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
		if code != 200 {
			t.Fatalf("challenge failed: %d", code)
		}
		return res["challenge"].(string)
	}

	// 1. Event signed for https://evil.example/... sent with spoofed Host: evil.example must be rejected.
	evEvil := signEventForURL(t, h.adminSK, "https://evil.example/api/v1/auth/nostr/verify", "POST", getCh())
	bEvil, _ := json.Marshal(evEvil)
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/nostr/verify", bytes.NewReader(bEvil))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "evil.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do spoofed host request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401 for spoofed Host NIP-98 event, got %d", resp.StatusCode)
	}

	// 2. Event signed with relative u tag "/api/v1/auth/nostr/verify" must be rejected.
	evRel := signEventForURL(t, h.adminSK, "/api/v1/auth/nostr/verify", "POST", getCh())
	code, resRel := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", evRel)
	if code != 401 {
		t.Fatalf("expected 401 for relative u tag, got %d (%+v)", code, resRel)
	}
}

func TestMustFix03_RejectsPathTraversalInDateSort(t *testing.T) {
	dataDir, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	badDates := []string{
		"../../../escaped",
		"x/../../../other/family/2001/2001-01-01",
		"2026-13-45",
		"not-a-date",
	}
	for _, ds := range badDates {
		code, res := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
			"type":       "text",
			"visibility": "private",
			"times": map[string]any{
				"date_about": map[string]any{
					"date_sort": ds,
				},
			},
			"title": "Traversal attempt",
		})
		if code != 400 {
			t.Fatalf("date_sort %q expected 400, got %d (%+v)", ds, code, res)
		}
	}

	// Confirm nothing escaped outside dataDir/archives/family/private/sam.
	parentMatches, _ := filepath.Glob(filepath.Join(filepath.Dir(dataDir), "*escaped*"))
	if len(parentMatches) > 0 {
		t.Fatalf("path traversal escaped dataDir: %v", parentMatches)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "archives", "other")); err == nil {
		t.Fatalf("path traversal created sibling archive dir")
	}
}

func TestMustFix04_BootstrapHTTPDisabled(t *testing.T) {
	_, _, ts, _ := setupReviewServer(t)
	client := ts.Client()

	raw, _ := json.Marshal(map[string]any{
		"username": "secondadmin",
		"password": "password1234",
	})
	resp, err := client.Post(ts.URL+"/api/v1/auth/bootstrap", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("post bootstrap: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 && resp.StatusCode != 405 {
		t.Fatalf("expected 404 or 405 on removed /api/v1/auth/bootstrap, got %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	_ = time.Second
}
