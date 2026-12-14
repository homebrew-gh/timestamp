package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/nbd-wtf/go-nostr"
)

func TestRereviewA1_RelativeAndAbsoluteDataDir(t *testing.T) {
	runCase := func(t *testing.T, rawDataDir string, useChdir bool) {
		t.Helper()
		if useChdir {
			t.Chdir(t.TempDir())
		}
		if err := config.EnsureLayout(rawDataDir); err != nil {
			t.Fatalf("EnsureLayout(%q): %v", rawDataDir, err)
		}
		cfg := config.Config{DataDir: rawDataDir, DefaultArchiveSlug: "family"}
		sqlDB, err := db.Open(cfg.DBPath())
		if err != nil {
			t.Fatalf("db.Open(%q): %v", cfg.DBPath(), err)
		}
		defer sqlDB.Close()

		authSvc := auth.NewService(sqlDB)
		srv := NewServer(cfg, sqlDB, authSvc)
		ts := httptest.NewServer(srv)
		defer ts.Close()
		srv.SetPublicURL(ts.URL)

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

		client := ts.Client()
		// 1. Create family entry.
		c1, eRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
			"type":       "text",
			"visibility": "family",
			"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-12-01"}},
			"title":      "Relative Path Entry",
			"body":       "Stored cleanly",
		})
		if c1 != 201 {
			t.Fatalf("POST /entries (%q) failed (%d): %+v", rawDataDir, c1, eRes)
		}
		entryID := eRes["id"].(string)

		// 2. Narrow family -> private (tests MoveEntryForVisibility + Reindex/Rel).
		c2, pRes := doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+entryID, sess.Token, map[string]any{
			"expected_revision": 1,
			"visibility":        "private",
			"title":             "Narrowed To Private",
		})
		if c2 != 200 {
			t.Fatalf("PATCH narrow (%q) failed (%d): %+v", rawDataDir, c2, pRes)
		}

		// 3. Export folder.
		c3, expRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/export/folder", sess.Token, map[string]any{
			"include_own_private": true,
		})
		if c3 != 200 || int(expRes["entry_count"].(float64)) != 1 {
			t.Fatalf("export (%q) failed (%d): %+v", rawDataDir, c3, expRes)
		}

		// 4. Delete DB + run Reindex on rawDataDir.
		_ = sqlDB.Close()
		for _, suf := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(cfg.DBPath() + suf)
		}
		sqlDB2, err := db.Open(cfg.DBPath())
		if err != nil {
			t.Fatalf("reopen db: %v", err)
		}
		defer sqlDB2.Close()
		rep, err := archive.Reindex(context.Background(), rawDataDir, sqlDB2)
		if err != nil {
			t.Fatalf("Reindex(%q): %v", rawDataDir, err)
		}
		if rep.Entries != 1 {
			t.Fatalf("Reindex(%q) expected 1 entry, got %+v", rawDataDir, rep)
		}

		// 5. Simulate misplaced folder (still inside private, move visibility in entry.json back to family without moving folder),
		// then verify ReconcileStartup works cleanly on rawDataDir!
		var rel string
		if err := sqlDB2.QueryRow(`SELECT manifest_relpath FROM entries WHERE id = ?`, entryID).Scan(&rel); err != nil {
			t.Fatalf("query relpath: %v", err)
		}
		absMan := filepath.Join(rawDataDir, "archives", "family", filepath.FromSlash(rel))
		rawM, err := os.ReadFile(absMan)
		if err != nil {
			t.Fatalf("read manifest: %v", err)
		}
		flipped := strings.Replace(string(rawM), `"visibility": "private"`, `"visibility": "family"`, 1)
		_ = archive.WriteFileAtomic(absMan, []byte(flipped), 0o644)

		recRep, err := archive.ReconcileStartup(context.Background(), rawDataDir, sqlDB2, archive.NewEntryLocker())
		if err != nil {
			t.Fatalf("ReconcileStartup(%q): %v", rawDataDir, err)
		}
		if recRep.FoldersMoved != 1 {
			t.Fatalf("ReconcileStartup(%q) expected 1 folder moved, got %+v (warnings=%v)", rawDataDir, recRep, recRep.Warnings)
		}
	}

	t.Run("default_relative_dot_data", func(t *testing.T) {
		runCase(t, "./data", true)
	})
	t.Run("nested_relative_data", func(t *testing.T) {
		runCase(t, "nested/store", true)
	})
	t.Run("absolute_data", func(t *testing.T) {
		runCase(t, filepath.Join(t.TempDir(), "abs-data"), false)
	})
}

func TestRereviewA1_RealBinaryDefaultFlagsE2E(t *testing.T) {
	bin := buildTestCLI(t)
	workDir := t.TempDir()

	runCLI := func(args ...string) string {
		t.Helper()
		c := exec.Command(bin, args...)
		c.Dir = workDir
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("cli %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}

	// Default --data=./data for bootstrap & check
	runCLI("bootstrap", "--username", "sam", "--password", "sam-password-123", "--archive", "family")
	runCLI("check")

	// Allocate a free localhost port so we don't collide with other running servers.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen free port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	baseURL := "http://" + addr
	srvCmd := exec.Command(bin, "serve", "--listen", addr, "--public-url", baseURL)
	srvCmd.Dir = workDir
	if err := srvCmd.Start(); err != nil {
		t.Fatalf("start serve: %v", err)
	}
	stopped := false
	defer func() {
		if !stopped && srvCmd.Process != nil {
			_ = srvCmd.Process.Signal(syscall.SIGTERM)
			_, _ = srvCmd.Process.Wait()
		}
	}()

	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := client.Get(baseURL + "/api/v1/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("server failed to become ready at %s", baseURL)
		}
		time.Sleep(50 * time.Millisecond)
	}

	cLogin, loginRes := doJSON(t, client, "POST", baseURL+"/api/v1/auth/login", "", map[string]any{
		"identifier": "sam", "password": "sam-password-123",
	})
	if cLogin != 200 {
		t.Fatalf("login failed (%d): %+v", cLogin, loginRes)
	}
	tok := loginRes["token"].(string)

	cCreate, eRes := doJSON(t, client, "POST", baseURL+"/api/v1/archives/family/entries", tok, map[string]any{
		"type": "text", "visibility": "family",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-13"}},
		"title": "Binary Default E2E", "body": "Works on ./data",
	})
	if cCreate != 201 {
		t.Fatalf("create entry with default --data failed (%d): %+v", cCreate, eRes)
	}
	entryID := eRes["id"].(string)

	cPatch, _ := doJSON(t, client, "PATCH", baseURL+"/api/v1/archives/family/entries/"+entryID, tok, map[string]any{
		"expected_revision": 1, "visibility": "private", "title": "Narrowed Default",
	})
	if cPatch != 200 {
		t.Fatalf("patch narrow failed: %d", cPatch)
	}

	cShare, _ := doJSON(t, client, "POST", baseURL+"/api/v1/archives/family/entries/"+entryID+"/share", tok, map[string]any{
		"visibility": "family", "expected_revision": 2,
	})
	if cShare != 201 {
		t.Fatalf("share failed: %d", cShare)
	}

	cExp, expRes := doJSON(t, client, "POST", baseURL+"/api/v1/archives/family/export/folder", tok, map[string]any{
		"include_own_private": true,
	})
	if cExp != 200 || int(expRes["entry_count"].(float64)) != 2 {
		t.Fatalf("export failed (%d): %+v", cExp, expRes)
	}

	_ = srvCmd.Process.Signal(syscall.SIGTERM)
	_, _ = srvCmd.Process.Wait()
	stopped = true

	runCLI("backup")
	for _, suf := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(filepath.Join(workDir, "data", "timestamp.db"+suf))
	}
	reOut := runCLI("reindex")
	if !strings.Contains(reOut, "reindexed 1 archive(s), 2 entries") {
		t.Fatalf("expected reindex output with 1 archive and 2 entries, got: %s", reOut)
	}
	_ = fmt.Sprint(tok)
}

func TestRereviewA2_RateLimitNoAccountLockoutNostrSignatureOrderAndEviction(t *testing.T) {
	_, h, ts, _ := setupReviewServer(t)
	h.srv.cfg.TrustProxy = true
	h.srv.SetRateLimits(5, 3)
	client := ts.Client()

	// 1. Wrong password attempts across 10 different client IPs MUST NOT lock out Sam from an 11th IP.
	for i := 1; i <= 10; i++ {
		body, _ := json.Marshal(map[string]any{"identifier": "sam", "password": "bad-password-guess"})
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("login %d: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("wrong password attempt %d from unique IP got %d (want 401, not 429)", i, resp.StatusCode)
		}
	}
	// Correct login from an 11th IP MUST still succeed.
	goodBody, _ := json.Marshal(map[string]any{"identifier": "sam", "password": "sam-password-123"})
	reqGood, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/login", bytes.NewReader(goodBody))
	reqGood.Header.Set("Content-Type", "application/json")
	reqGood.Header.Set("X-Forwarded-For", "203.0.113.200")
	respGood, err := client.Do(reqGood)
	if err != nil {
		t.Fatalf("good login: %v", err)
	}
	respGood.Body.Close()
	if respGood.StatusCode != 200 {
		t.Fatalf("victim locked out by multi-IP attacker! got %d, want 200", respGood.StatusCode)
	}

	// 2. XFF left-most spoofing bypass (B10): rotating client-controlled left-most IP while right-most real proxy hop stays 198.51.100.42
	// MUST STILL hit 429!
	for i := 1; i <= 6; i++ {
		body, _ := json.Marshal(map[string]any{"identifier": "sam", "password": "wrong"})
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("10.0.0.%d, 198.51.100.42", i))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("xff bypass attempt %d: %v", i, err)
		}
		resp.Body.Close()
		if i == 6 && resp.StatusCode != 429 {
			t.Fatalf("expected 429 despite spoofed left-most XFF on 6th request from 198.51.100.42, got %d", resp.StatusCode)
		}
	}

	// 3. Invalid-signature Nostr events naming victim's pubkey MUST NOT lock out victim's valid Nostr login.
	victimPK, _ := nostr.GetPublicKey(h.adminSK)
	postWithXFF := func(path, xff string, payload any) (int, map[string]any) {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest("POST", ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	for i := 0; i < 6; i++ {
		ip := fmt.Sprintf("203.0.114.%d", i+1)
		cCh, chRes := postWithXFF("/api/v1/auth/nostr/challenge", ip, map[string]any{"purpose": "sign_in"})
		if cCh != 200 {
			t.Fatalf("challenge %d: %d", i, cCh)
		}
		fakeEv := nostr.Event{
			PubKey:    victimPK,
			CreatedAt: nostr.Timestamp(time.Now().Unix()),
			Kind:      27235,
			Tags: nostr.Tags{
				{"u", ts.URL + "/api/v1/auth/nostr/verify"},
				{"method", "POST"},
				{"challenge", chRes["challenge"].(string)},
			},
			Sig: strings.Repeat("00", 64),
		}
		cVer, _ := postWithXFF("/api/v1/auth/nostr/verify", ip, fakeEv)
		if cVer != 401 {
			t.Fatalf("forged nostr verify %d expected 401, got %d", i, cVer)
		}
	}
	cCh, chRes := postWithXFF("/api/v1/auth/nostr/challenge", "203.0.114.250", map[string]any{"purpose": "sign_in"})
	if cCh != 200 {
		t.Fatalf("victim challenge: %d", cCh)
	}
	realEv := signEventForURL(t, h.adminSK, ts.URL+"/api/v1/auth/nostr/verify", "POST", chRes["challenge"].(string))
	cReal, _ := postWithXFF("/api/v1/auth/nostr/verify", "203.0.114.250", realEv)
	if cReal != 200 {
		t.Fatalf("valid victim nostr verify blocked by attacker junk events: got %d", cReal)
	}
}

func TestRereviewA3_TrustProxyNeverSpoofsPublicURLHost(t *testing.T) {
	for _, trustProxy := range []bool{false, true} {
		t.Run(fmt.Sprintf("trust_proxy_%v", trustProxy), func(t *testing.T) {
			_, h, ts, _ := setupReviewServer(t)
			h.srv.cfg.TrustProxy = trustProxy
			h.srv.SetPublicURL("https://archive.example.org")
			client := ts.Client()

			// Sign NIP-98 event targeting attacker host.
			evEvil := signEventForURL(t, h.adminSK, "https://evil.attacker/api/v1/me/profile", "GET", "")
			rawEv, _ := json.Marshal(evEvil)
			authHdr := "Nostr " + base64.StdEncoding.EncodeToString(rawEv)

			req, _ := http.NewRequest("GET", ts.URL+"/api/v1/me/profile", nil)
			req.Host = "evil.attacker"
			req.Header.Set("X-Forwarded-Host", "evil.attacker")
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set("Authorization", authHdr)

			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("do request: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != 401 {
				t.Fatalf("trustProxy=%v allowed X-Forwarded-Host spoof! expected 401, got %d", trustProxy, resp.StatusCode)
			}

			// Canonical PublicURL still works regardless of spoofed X-Forwarded-Host!
			evGood := signEventForURL(t, h.adminSK, "https://archive.example.org/api/v1/me/profile", "GET", "")
			rawGood, _ := json.Marshal(evGood)
			reqGood, _ := http.NewRequest("GET", ts.URL+"/api/v1/me/profile", nil)
			reqGood.Header.Set("X-Forwarded-Host", "evil.attacker")
			reqGood.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(rawGood))
			respGood, err := client.Do(reqGood)
			if err != nil {
				t.Fatalf("do good request: %v", err)
			}
			respGood.Body.Close()
			if respGood.StatusCode != 200 {
				t.Fatalf("canonical PublicURL should succeed under trustProxy=%v, got %d", trustProxy, respGood.StatusCode)
			}
		})
	}
}

func TestRereviewA4_ExternalIDIsolatedPerOwnerAndVisibility(t *testing.T) {
	_, _, ts, sess := setupReviewServer(t)
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)

	// Sam creates private, after_death, and future time-locked family entries with external_ids.
	specs := []struct {
		extID string
		vis   string
		extra map[string]any
		title string
	}{
		{"ext-priv-secret", "private", nil, "Sam Private Secret"},
		{"ext-ad-secret", "after_death", nil, "Sam After Death Secret"},
		{"ext-locked-secret", "family", map[string]any{"at_utc": "2099-01-01T00:00:00Z"}, "Sam Future Locked"},
	}
	samIDs := map[string]string{}
	for _, sp := range specs {
		payload := map[string]any{
			"type": "text", "visibility": sp.vis, "external_id": sp.extID,
			"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-02"}},
			"title": sp.title, "body": "Sam confidential body " + sp.extID,
		}
		if sp.extra != nil {
			payload["unlock"] = sp.extra
		}
		c, res := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, payload)
		if c != 201 {
			t.Fatalf("create Sam %s failed (%d): %+v", sp.vis, c, res)
		}
		samIDs[sp.extID] = res["id"].(string)
	}

	// Alex MUST NOT receive Sam's entries via POST /entries OR via Draft Done!
	for _, sp := range specs {
		c, res := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", alexTok, map[string]any{
			"type": "text", "visibility": "family", "external_id": sp.extID,
			"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-03"}},
			"title": "Alex Own " + sp.extID, "body": "Alex content",
		})
		if c != 201 {
			t.Fatalf("Alex POST /entries with extID %s expected 201, got %d (%+v)", sp.extID, c, res)
		}
		if res["id"] == samIDs[sp.extID] || res["title"] == sp.title {
			t.Fatalf("LEAKED Sam's %s entry via external_id %s! got %+v", sp.vis, sp.extID, res)
		}
	}

	// Alex retrying her OWN external_id IS idempotent (200 OK).
	cDup, resDup := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", alexTok, map[string]any{
		"type": "text", "visibility": "family", "external_id": "ext-priv-secret",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-03"}},
		"title": "Retry",
	})
	if cDup != 200 || resDup["title"] != "Alex Own ext-priv-secret" {
		t.Fatalf("expected Alex idempotent retry to return 200 with her own entry, got %d (%+v)", cDup, resDup)
	}

	// Sam retrying her own private external_id via a family-only token MUST NOT return the private entry.
	cMint, tokRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "api", "label": "fam-only", "archive_ids": []string{"*"},
		"allowed_visibilities": []string{"family"}, "scopes": []string{"read", "write"},
	})
	if cMint != 201 {
		t.Fatalf("mint fam-only: %d", cMint)
	}
	cLeak, leakRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", tokRes["token"].(string), map[string]any{
		"type": "text", "visibility": "family", "external_id": "ext-priv-secret",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-02"}},
		"title": "Leak probe",
	})
	if cLeak == 201 && leakRes["id"] == samIDs["ext-priv-secret"] {
		t.Fatalf("family-only token leaked private entry via external_id retry: %+v", leakRes)
	}
}

func TestRereviewA5_PrivateExportOutsideScannedTreeSurvivesReindexAndReconcile(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)

	// Alex creates a private entry and exports her private timeline.
	cE, eRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", alexTok, map[string]any{
		"type": "text", "visibility": "private",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-04"}},
		"title": "Alex Live v1", "body": "Live body",
	})
	if cE != 201 {
		t.Fatalf("create alex entry: %d", cE)
	}
	entryID := eRes["id"].(string)

	cExp, expRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/export/folder", alexTok, map[string]any{
		"include_own_private": true,
	})
	if cExp != 200 {
		t.Fatalf("alex private export failed (%d): %+v", cExp, expRes)
	}
	expRel := expRes["export_dir"].(string)
	if !strings.HasPrefix(expRel, "archives/family/exports/private/alex/") {
		t.Fatalf("expected export outside private/ under exports/private/alex/, got %q", expRel)
	}

	sqlDB := h.db.(*sql.DB)
	// Reindex MUST succeed without duplicate entry ID error!
	rep, err := archive.Reindex(context.Background(), dataDir, sqlDB)
	if err != nil {
		t.Fatalf("Reindex after private export failed: %v", err)
	}
	if rep.Entries != 1 {
		t.Fatalf("expected 1 entry on reindex after export, got %+v", rep)
	}

	// ReconcileStartup + PATCH MUST keep pointing at live entry under private/alex/, not the export copy!
	if _, err := archive.ReconcileStartup(context.Background(), dataDir, sqlDB, archive.NewEntryLocker()); err != nil {
		t.Fatalf("ReconcileStartup after export: %v", err)
	}
	cP, pRes := doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+entryID, alexTok, map[string]any{
		"expected_revision": 1, "title": "Alex Live v2",
	})
	if cP != 200 {
		t.Fatalf("PATCH after export + reconcile: %d (%+v)", cP, pRes)
	}
	var dbRel string
	_ = sqlDB.QueryRow(`SELECT manifest_relpath FROM entries WHERE id = ?`, entryID).Scan(&dbRel)
	if !strings.HasPrefix(dbRel, "private/alex/") || strings.Contains(dbRel, "exports/") {
		t.Fatalf("manifest_relpath hijacked by export copy! got %q", dbRel)
	}
}

func TestRereviewB10_RateLimiterEvictionAndUntrustedProxy(t *testing.T) {
	rl := newRateLimiter()
	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 2000; i++ {
		rl.Allow(fmt.Sprintf("ip:203.0.%d.%d", i/256, i%256), t0, 5, time.Minute)
	}
	if rl.Len() != 0 {
		// Force sweep 24 hours later -> must evict all expired keys to 0!
		rl.Sweep(t0.Add(24*time.Hour), time.Minute)
	}
	if rl.Len() != 0 {
		t.Fatalf("expected 0 keys after 24h expiry sweep, got %d", rl.Len())
	}

	// Untrusted peer IP cannot spoof X-Forwarded-For even with trustProxy=true.
	trusted := parseTrustedProxyCIDRs([]string{"10.0.0.1/32"}, true)
	req, _ := http.NewRequest("POST", "http://example/auth/login", nil)
	req.RemoteAddr = "198.51.100.7:12345"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8")
	gotIP := clientIPFromRequest(req, true, trusted)
	if gotIP != "198.51.100.7" {
		t.Fatalf("untrusted peer allowed to spoof XFF! got %q want 198.51.100.7", gotIP)
	}
}
