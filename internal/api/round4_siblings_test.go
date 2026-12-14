package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/nbd-wtf/go-nostr"
)

func TestRound4Siblings_SoftDeleteRollbackOnDBFailure(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	sqlDB := h.db.(*sql.DB)

	code, eRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"visibility": "family",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-06-01"}},
		"title":      "Rollback soft delete",
	})
	if code != 201 {
		t.Fatalf("create entry: %d %+v", code, eRes)
	}
	id := eRes["id"].(string)

	var rel string
	_ = sqlDB.QueryRow(`SELECT manifest_relpath FROM entries WHERE id = ?`, id).Scan(&rel)
	statePath := filepath.Join(dataDir, "archives", "family", filepath.Dir(filepath.FromSlash(rel)), "entry.state.json")

	// Inject a transient DB failure after entry.state.json is written.
	if _, err := sqlDB.Exec(`CREATE TRIGGER trg_abort_softdel BEFORE UPDATE OF deleted_utc ON entries WHEN NEW.deleted_utc IS NOT NULL BEGIN SELECT RAISE(ABORT, 'injected db failure'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	delCode, _ := doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/entries/"+id, sess.Token, nil)
	_, _ = sqlDB.Exec(`DROP TRIGGER IF EXISTS trg_abort_softdel`)
	if delCode < 500 {
		t.Fatalf("expected 500 on injected DB failure, got %d", delCode)
	}

	rawSt, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var st archive.EntryState
	if err := json.Unmarshal(rawSt, &st); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if st.DeletedUTC != nil {
		t.Fatalf("[R3-N9 sibling] failed soft-delete left deleted_utc=%q in entry.state.json", *st.DeletedUTC)
	}

	// Reindex should keep the entry active.
	if _, err := archive.Reindex(context.Background(), dataDir, sqlDB); err != nil {
		t.Fatalf("reindex: %v", err)
	}
	if gCode, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries/"+id, sess.Token, nil); gCode != 200 {
		t.Fatalf("entry vanished after failed soft delete + reindex: %d", gCode)
	}
}

func TestRound4Siblings_PromoteEntityExternalIDIsolation(t *testing.T) {
	_, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)

	// Sam has an archive entity and a private entity with the SAME external_id.
	if c, r := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"name": "Sam Archive", "visibility": "archive", "external_id": "dup:ext",
	}); c != 201 {
		t.Fatalf("sam archive entity: %d %+v", c, r)
	}
	cPriv, samPriv := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"name": "Sam Private", "visibility": "private", "external_id": "dup:ext",
	})
	if cPriv != 201 {
		t.Fatalf("sam private entity: %d %+v", cPriv, samPriv)
	}
	// Promoting Sam's private entity collides with Sam's archive entity -> 409 conflict without mutating disk!
	cProm, promRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities/"+samPriv["id"].(string)+"/make-archive-wide", sess.Token, nil)
	if cProm != 409 {
		t.Fatalf("[R3-N10 sibling] promote colliding external_id expected 409, got %d %+v", cProm, promRes)
	}
	if strings.Contains(strings.ToLower(fmt.Sprint(promRes["error"])), "revision") {
		t.Fatalf("[R3-L-conflict] non-revision conflict used revision wording: %v", promRes["error"])
	}

	// Alex has a private entity with the SAME archive external_id: promoting Alex's converges/conflicts per R4-S6b (409 conflict + existing_id).
	cAP, alexPriv := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", alexTok, map[string]any{
		"name": "Alex Private", "visibility": "private", "external_id": "dup:ext",
	})
	if cAP != 201 {
		t.Fatalf("alex private entity: %d %+v", cAP, alexPriv)
	}
	if cAProm, rAProm := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities/"+alexPriv["id"].(string)+"/make-archive-wide", alexTok, nil); cAProm != 409 || rAProm["existing_id"] == "" {
		t.Fatalf("[R4-S6b] alex promote colliding archive external_id expected 409 with existing_id, got %d %+v", cAProm, rAProm)
	}
	_ = h
}

func TestRound4Siblings_StepUpClearEmailAndPasswordKeyRemoval(t *testing.T) {
	_, h, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// Clearing email requires step-up (403 without current_password, 200 with it).
	if c, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", sess.Token, map[string]any{"email": ""}); c != 403 {
		t.Fatalf("[R3-N5 sibling] clear email without step-up expected 403, got %d", c)
	}
	if c, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", sess.Token, map[string]any{"email": "", "current_password": "sam-password-123"}); c != 200 {
		t.Fatalf("[R3-N15 sibling] clear email with step-up expected 200, got %d", c)
	}

	// Add 2 extra keys using current_password, then test DELETE via X-Current-Password and via JSON current_password.
	sk2 := nostr.GeneratePrivateKey()
	pk2, _ := nostr.GetPublicKey(sk2)
	_, ch2 := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", sess.Token, map[string]any{"purpose": "add_key"})
	if c, r := doJSON(t, client, "POST", ts.URL+"/api/v1/me/nostr-keys", sess.Token, map[string]any{
		"event": signEventForURL(t, sk2, ts.URL+"/api/v1/me/nostr-keys", "POST", ch2["challenge"].(string)),
		"label": "k2", "current_password": "sam-password-123",
	}); c != 201 {
		t.Fatalf("add k2: %d %+v", c, r)
	}

	// DELETE without step-up refused 403.
	if c, _ := doJSON(t, client, "DELETE", ts.URL+"/api/v1/me/nostr-keys/"+pk2, sess.Token, nil); c != 403 {
		t.Fatalf("[R3-N5 sibling] DELETE key without step-up expected 403, got %d", c)
	}

	// X-Current-Password header is NOT accepted (SM 1 & 3); returns 403 step-up required.
	reqHdr, _ := http.NewRequest("DELETE", ts.URL+"/api/v1/me/nostr-keys/"+pk2, nil)
	reqHdr.Header.Set("Authorization", "Bearer "+sess.Token)
	reqHdr.Header.Set("X-Current-Password", "sam-password-123")
	respHdr, err := client.Do(reqHdr)
	if err != nil {
		t.Fatalf("delete key with header: %v", err)
	}
	respHdr.Body.Close()
	if respHdr.StatusCode != 403 {
		t.Fatalf("[R4-A3] DELETE key with X-Current-Password expected 403, got %d", respHdr.StatusCode)
	}
	// JSON body current_password succeeds 204.
	if cDel, rDel := doJSON(t, client, "DELETE", ts.URL+"/api/v1/me/nostr-keys/"+pk2, sess.Token, map[string]any{"current_password": "sam-password-123"}); cDel != 204 {
		t.Fatalf("[R3-N5 sibling] DELETE key with JSON current_password expected 204, got %d %+v", cDel, rDel)
	}
	_ = h
}

func TestRound4Siblings_KnownDeviceCookieRule17AndLoopbackOriginCSRF(t *testing.T) {
	_, h, ts, _ := setupReviewServer(t)
	h.srv.cfg.TrustProxy = true
	t0 := time.Now().UTC()
	h.srv.now = func() time.Time { return t0 }
	h.srv.SetPublicURL("http://127.0.0.1:8765")
	client := ts.Client()

	// 1. CSRF allows http://localhost:8765 <-> http://127.0.0.1:8765, rejects mismatched port/host/scheme.
	loginWithOrigin := func(origin, xff string, cookies ...*http.Cookie) (*http.Response, map[string]any) {
		b, _ := json.Marshal(map[string]any{"identifier": "sam", "password": "sam-password-123", "remember_device": true})
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/login", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("login: %v", err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return resp, out
	}

	if rBad, _ := loginWithOrigin("http://localhost:9999", ""); rBad.StatusCode != 403 {
		t.Fatalf("[R3-L-origin] mismatched port origin expected 403, got %d", rBad.StatusCode)
	}
	if rEvil, _ := loginWithOrigin("http://evil.example:8765", ""); rEvil.StatusCode != 403 {
		t.Fatalf("[R3-L-origin] non-loopback origin expected 403, got %d", rEvil.StatusCode)
	}
	rOwner, _ := loginWithOrigin("http://localhost:8765", "198.51.100.1")
	if rOwner.StatusCode != 200 {
		t.Fatalf("[R3-L-origin] localhost synonym origin expected 200, got %d", rOwner.StatusCode)
	}
	var devCookie *http.Cookie
	for _, ck := range rOwner.Cookies() {
		if ck.Name == auth.DeviceCookieName {
			devCookie = ck
		}
	}
	if devCookie == nil {
		t.Fatalf("[R3-N12 sibling] expected %s cookie set on login", auth.DeviceCookieName)
	}

	// Verify NIP-98 u tag still rejects localhost when PublicURL is 127.0.0.1:8765 (Rule 16 exact binding)!
	evWrongHost := signEventForURL(t, h.adminSK, "http://localhost:8765/api/v1/me/profile", "GET", "")
	evJSON, _ := json.Marshal(evWrongHost)
	reqN98, _ := http.NewRequest("GET", ts.URL+"/api/v1/me/profile", nil)
	reqN98.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(evJSON))
	respN98, err := client.Do(reqN98)
	if err != nil {
		t.Fatalf("nip98 check: %v", err)
	}
	respN98.Body.Close()
	if respN98.StatusCode != 401 {
		t.Fatalf("[Rule 16] NIP-98 with localhost host expected 401 when PublicURL=127.0.0.1:8765, got %d", respN98.StatusCode)
	}

	// 2. Distributed attacker across 70 IPs hits global ceiling; unknown IP without device cookie gets 429,
	// whereas owner WITH timestamp_device cookie from a new IP signs in 200 (Rule 17).
	for i := 0; i < 70; i++ {
		b, _ := json.Marshal(map[string]any{"identifier": "sam", "password": "wrong"})
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/login", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.115.%d", i+1))
		resp, _ := client.Do(req)
		resp.Body.Close()
	}
	rUnk, _ := loginWithOrigin("", "198.51.100.250")
	if rUnk.StatusCode != 429 {
		t.Fatalf("[R3-N12 sibling] unknown device after global ceiling expected 429, got %d", rUnk.StatusCode)
	}
	rKnown, _ := loginWithOrigin("http://localhost:8765", "198.51.100.251", devCookie)
	if rKnown.StatusCode != 200 {
		t.Fatalf("[R3-N12 sibling] known device expected 200 despite attacker exhausting global ceiling, got %d", rKnown.StatusCode)
	}
}

func TestRound4Siblings_CLIReclaimRejectsEmptyPasswordPrompt(t *testing.T) {
	bin := buildTestCLI(t)
	work := t.TempDir()
	dataDir := filepath.Join(work, "data")
	if out, err := exec.Command(bin, "bootstrap", "--data", dataDir, "--username", "sam", "--password", "sam-password-123").CombinedOutput(); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, out)
	}
	for _, suf := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(filepath.Join(dataDir, "timestamp.db"+suf))
	}
	if out, err := exec.Command(bin, "reindex", "--data", dataDir).CombinedOutput(); err != nil {
		t.Fatalf("reindex: %v\n%s", err, out)
	}

	cmd := exec.Command(bin, "reclaim", "sam", "--data", dataDir, "--password-prompt", "--admin")
	cmd.Stdin = strings.NewReader("\n")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("[R3-L-cli] reclaim with empty password prompt unexpectedly succeeded: %s", out)
	}

	sqlDB, err := db.Open(filepath.Join(dataDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer sqlDB.Close()
	var status string
	_ = sqlDB.QueryRow(`SELECT status FROM users WHERE username = 'sam'`).Scan(&status)
	if status != "unclaimed" {
		t.Fatalf("[R3-L-cli] sam status became %q after refused empty reclaim, want 'unclaimed'", status)
	}
}
