package api

// Phase 2 invariant target tests for stored secrets (INVARIANTS.md rule 24,
// SCHEMA.md §10.1 and §8 "Server credentials"; review items P2-C1, P2-C3, P2-C4).
//
// These tests know the exact envelope SCHEMA §10.1 specifies and check it from
// the outside: they read credentials.secret_encrypted straight from SQLite and
// decrypt it themselves, and they craft rows (and key files) of their own to
// drive the startup crash-recovery rules. Every top-level identifier here
// starts with invP2Sec / TestInvP2Sec.
//
// Envelope (SCHEMA §10.1):
//
//	enc_key = HKDF-SHA256(ikm = secrets/server.key, salt = nil, info = "timestamp:secrets:v1:aead", 32 bytes)
//	kid     = HKDF-SHA256(ikm = secrets/server.key, salt = nil, info = "timestamp:secrets:v1:kid") first 8 bytes
//	blob    = 0x01 ‖ kid (8) ‖ nonce (24) ‖ XChaCha20-Poly1305(enc_key, nonce, plaintext, aad)
//	aad     = "credentials:v1" \0 id \0 owner_user_id \0 archive_id \0 kind \0 adapter   (NULL as empty)

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	invP2SecInfoAEAD = "timestamp:secrets:v1:aead"
	invP2SecInfoKID  = "timestamp:secrets:v1:kid"
	invP2SecWarnTail = "cannot be decrypted with the current server.key"

	// Distinctive secrets: every 4-character window holds one of #!$&%@^*, so no
	// window can turn up by accident in JSON, UUIDs or timestamps.
	invP2SecSecretA  = "Zq7#Xw9!Kp2$Vm4&Rt8%"
	invP2SecSecretB  = "Hb3@Lc6^Nd1*Pf5#Gj0!"
	invP2SecSecretC  = "Wy2$Qa8&Es4%Tu6@Io1^"
	invP2SecSecretD  = "Ok9*Ml3#Nj7!Bh5$Vg2&"
	invP2SecSecretA2 = "Fe8^Dc4@Sx6*Az0%Rw3#"
)

// invP2SecRow is one credentials row as stored.
type invP2SecRow struct {
	id, owner, archive, kind, adapter, label string
	blob                                     []byte
}

// invP2SecDerive derives (enc_key, kid) from a raw server.key per SCHEMA §10.1.
func invP2SecDerive(t *testing.T, key []byte) ([]byte, []byte) {
	t.Helper()
	enc, err := hkdf.Key(sha256.New, key, nil, invP2SecInfoAEAD, 32)
	if err != nil {
		t.Fatalf("hkdf enc_key: %v", err)
	}
	kid, err := hkdf.Key(sha256.New, key, nil, invP2SecInfoKID, 8)
	if err != nil {
		t.Fatalf("hkdf kid: %v", err)
	}
	return enc, kid
}

// invP2SecAAD is the credentials associated data (NULL columns written as "").
func invP2SecAAD(id, owner, archiveID, kind, adapter string) []byte {
	return []byte("credentials:v1\x00" + id + "\x00" + owner + "\x00" + archiveID + "\x00" + kind + "\x00" + adapter)
}

// invP2SecSeal builds a §10.1 envelope under key for a row with the given AAD.
func invP2SecSeal(t *testing.T, key, aad []byte, plaintext string) []byte {
	t.Helper()
	enc, kid := invP2SecDerive(t, key)
	aead, err := chacha20poly1305.NewX(enc)
	if err != nil {
		t.Fatalf("NewX: %v", err)
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	out := []byte{0x01}
	out = append(out, kid...)
	out = append(out, nonce...)
	return aead.Seal(out, nonce, []byte(plaintext), aad)
}

// invP2SecOpen decrypts row.blob with key, explaining exactly which part of the
// envelope is wrong when it can't.
func invP2SecOpen(t *testing.T, key []byte, row invP2SecRow) (string, error) {
	t.Helper()
	enc, kid := invP2SecDerive(t, key)
	b := row.blob
	if len(b) < 1+8+chacha20poly1305.NonceSizeX+chacha20poly1305.Overhead {
		return "", fmt.Errorf("blob is %d bytes, shorter than 0x01 ‖ kid(8) ‖ nonce(24) ‖ tag(16)", len(b))
	}
	if b[0] != 0x01 {
		return "", fmt.Errorf("version byte is 0x%02x, want 0x01", b[0])
	}
	if !bytes.Equal(b[1:9], kid) {
		return "", fmt.Errorf("kid is %x, want %x (HKDF of the current server.key, info %q)", b[1:9], kid, invP2SecInfoKID)
	}
	aead, err := chacha20poly1305.NewX(enc)
	if err != nil {
		return "", err
	}
	nonce := b[9 : 9+chacha20poly1305.NonceSizeX]
	pt, err := aead.Open(nil, nonce, b[9+chacha20poly1305.NonceSizeX:], invP2SecAAD(row.id, row.owner, row.archive, row.kind, row.adapter))
	if err != nil {
		return "", fmt.Errorf("XChaCha20-Poly1305 open with enc_key and the row's AAD failed: %v", err)
	}
	return string(pt), nil
}

// invP2SecGetRow reads one credentials row (ok=false if it doesn't exist).
func invP2SecGetRow(t *testing.T, d *sql.DB, id string) (invP2SecRow, bool) {
	t.Helper()
	var owner, arch, adapter sql.NullString
	row := invP2SecRow{id: id}
	err := d.QueryRow(`SELECT owner_user_id, archive_id, kind, adapter, label, secret_encrypted FROM credentials WHERE id = ?`, id).
		Scan(&owner, &arch, &row.kind, &adapter, &row.label, &row.blob)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false
	}
	if err != nil {
		t.Fatalf("read credentials row %s: %v", id, err)
	}
	row.owner, row.archive, row.adapter = owner.String, arch.String, adapter.String
	return row, true
}

// invP2SecInsert writes a server-wide credentials row encrypted under key,
// exactly as the server would store it.
func invP2SecInsert(t *testing.T, d *sql.DB, key []byte, id, kind, label, secret string) {
	t.Helper()
	blob := invP2SecSeal(t, key, invP2SecAAD(id, "", "", kind, ""), secret)
	if _, err := d.Exec(`INSERT INTO credentials (id, owner_user_id, archive_id, adapter, kind, label, secret_encrypted, created_utc)
		VALUES (?, NULL, NULL, NULL, ?, ?, ?, ?)`, id, kind, label, blob, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("setup: insert credentials row: %v", err)
	}
}

func invP2SecKeyPath(r *invStoreRig, name string) string {
	return filepath.Join(r.absData, "secrets", name)
}

func invP2SecReadKey(t *testing.T, r *invStoreRig) []byte {
	t.Helper()
	b, err := os.ReadFile(invP2SecKeyPath(r, "server.key"))
	if err != nil {
		t.Fatalf("read server.key: %v", err)
	}
	return b
}

func invP2SecNewKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, config.ServerKeySize)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

func invP2SecWriteKey(t *testing.T, r *invStoreRig, name string, key []byte) {
	t.Helper()
	if err := os.WriteFile(invP2SecKeyPath(r, name), key, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// invP2SecFile returns the file's bytes, or nil if it doesn't exist.
func invP2SecFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// invP2SecReq sends one request to an absolute API path and returns the raw body too.
func invP2SecReq(t *testing.T, r *invStoreRig, tok, method, path string, body any) (int, string, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, r.ts.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := r.ts.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, string(raw), out
}

func invP2SecClip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}

// invP2SecList GETs /api/v1/admin/credentials and returns items by id.
func invP2SecList(t *testing.T, r *invStoreRig, tok string) (int, string, map[string]map[string]any) {
	t.Helper()
	code, raw, res := invP2SecReq(t, r, tok, "GET", "/api/v1/admin/credentials", nil)
	items := map[string]map[string]any{}
	if list, ok := res["credentials"].([]any); ok {
		for _, it := range list {
			if m, ok := it.(map[string]any); ok {
				if id, _ := m["id"].(string); id != "" {
					items[id] = m
				}
			}
		}
	}
	return code, raw, items
}

// invP2SecReentry returns needs_reentry for each id as the admin sees it;
// it fails the test if the list route or any id is missing.
func invP2SecReentry(t *testing.T, r *invStoreRig, tag string, ids ...string) map[string]bool {
	t.Helper()
	code, raw, items := invP2SecList(t, r, r.tok)
	if code != 200 {
		t.Fatalf("[%s][RULE-24] admin GET /api/v1/admin/credentials -> %d %s (want 200 with needs_reentry per item, SCHEMA §8 Server credentials)", tag, code, invP2SecClip(raw))
	}
	out := map[string]bool{}
	for _, id := range ids {
		it, ok := items[id]
		if !ok {
			t.Fatalf("[%s][RULE-24] credential %s is missing from GET /api/v1/admin/credentials (a row that can't be decrypted must be listed, not dropped): %s", tag, id, invP2SecClip(raw))
		}
		v, ok := it["needs_reentry"].(bool)
		if !ok {
			t.Fatalf("[%s][RULE-24] credential %s has no boolean needs_reentry: %v", tag, id, it)
		}
		out[id] = v
	}
	return out
}

// invP2SecNoLeak fails if text holds any secret or any 4-character window of one.
func invP2SecNoLeak(t *testing.T, tag, where, text string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(text, s) {
			t.Errorf("[%s][RULE-24] %s contains a whole stored secret", tag, where)
			continue
		}
		for i := 0; i+4 <= len(s); i++ {
			if strings.Contains(text, s[i:i+4]) {
				t.Errorf("[%s][RULE-24] %s contains part of a stored secret (%q)", tag, where, s[i:i+4])
				break
			}
		}
	}
}

func invP2SecPostCred(t *testing.T, r *invStoreRig, tag string, body map[string]any) string {
	t.Helper()
	code, raw, res := invP2SecReq(t, r, r.tok, "POST", "/api/v1/admin/credentials", body)
	if code != 201 {
		t.Fatalf("[%s][RULE-24] admin POST /api/v1/admin/credentials %v -> %d %s (want 201, SCHEMA §8 Server credentials)", tag, body["label"], code, invP2SecClip(raw))
	}
	if s, _ := body["secret"].(string); s != "" {
		invP2SecNoLeak(t, tag, "POST /api/v1/admin/credentials response", raw, s)
	}
	id, _ := res["id"].(string)
	if id == "" {
		t.Fatalf("[%s] POST /api/v1/admin/credentials returned no id: %s", tag, invP2SecClip(raw))
	}
	return id
}

func invP2SecHasWarning(warnings []string, want string) bool {
	for _, w := range warnings {
		if strings.Contains(w, want) {
			return true
		}
	}
	return false
}

// TestInvP2SecCredentialsEncryptedAndBoundToRow: a credential created through the
// admin API is stored as the §10.1 envelope under the current server.key and bound
// to its row; the list never shows it; a blob moved to another row, or a row whose
// AAD columns changed behind the server's back, asks for re-entry without
// stopping the server; PUT re-enters it; non-admins and tokens never see the list.
func TestInvP2SecCredentialsEncryptedAndBoundToRow(t *testing.T) {
	r := invStoreNewRig(t)
	entryID := r.mustCreate(map[string]any{"visibility": "family", "title": "still readable"})
	secrets := []string{invP2SecSecretA, invP2SecSecretB, invP2SecSecretC, invP2SecSecretD, invP2SecSecretA2}

	id1 := invP2SecPostCred(t, r, "P2-C1", map[string]any{"kind": "transcription", "label": "x", "secret": invP2SecSecretA})
	key := invP2SecReadKey(t, r)
	row1, ok := invP2SecGetRow(t, r.db, id1)
	if !ok {
		t.Fatalf("[P2-C1][RULE-24] POST returned id %s but no credentials row exists", id1)
	}
	if bytes.Contains(row1.blob, []byte(invP2SecSecretA)) {
		t.Errorf("[P2-C1][RULE-24] credentials.secret_encrypted holds the plaintext secret")
	}
	if row1.owner != "" {
		t.Errorf("[P2-C1] admin credential has owner_user_id %q, want NULL (server-wide)", row1.owner)
	}
	if pt, err := invP2SecOpen(t, key, row1); err != nil {
		t.Errorf("[P2-C1][RULE-24] stored blob does not follow SCHEMA §10.1: %v", err)
	} else if pt != invP2SecSecretA {
		t.Errorf("[P2-C1][RULE-24] blob decrypts to a different value than the secret posted")
	}

	id2 := invP2SecPostCred(t, r, "P2-C1", map[string]any{"kind": "transcription", "label": "y", "secret": invP2SecSecretB})
	id3 := invP2SecPostCred(t, r, "P2-C1", map[string]any{"kind": "fred", "label": "label-only change", "secret": invP2SecSecretC})
	id4 := invP2SecPostCred(t, r, "P2-C1", map[string]any{"kind": "fred", "label": "kind change", "secret": invP2SecSecretD})
	for _, id := range []string{id2, id3, id4} {
		row, ok := invP2SecGetRow(t, r.db, id)
		if !ok {
			t.Fatalf("[P2-C1] credentials row %s missing after 201", id)
		}
		if _, err := invP2SecOpen(t, key, row); err != nil {
			t.Errorf("[P2-C1][RULE-24] credential %s: %v", id, err)
		}
	}

	// The list: every item present, none needs re-entry, nothing of any secret.
	code, raw, items := invP2SecList(t, r, r.tok)
	if code != 200 {
		t.Fatalf("[P2-C1] admin GET /api/v1/admin/credentials -> %d %s", code, invP2SecClip(raw))
	}
	invP2SecNoLeak(t, "P2-C1", "GET /api/v1/admin/credentials", raw, secrets...)
	for _, id := range []string{id1, id2, id3, id4} {
		it, ok := items[id]
		if !ok {
			t.Errorf("[P2-C1] credential %s missing from the admin list", id)
			continue
		}
		if v, ok := it["needs_reentry"].(bool); !ok || v {
			t.Errorf("[P2-C1][RULE-24] fresh credential %s: needs_reentry = %v, want false", id, it["needs_reentry"])
		}
		for k := range it {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "secret") || strings.Contains(lk, "len") || strings.Contains(lk, "hint") {
				t.Errorf("[P2-C1][RULE-24] list item exposes %q (never the secret, any part of it, or its length)", k)
			}
		}
	}

	// Non-admins and minted tokens get refused and never see the list.
	_, mia := r.inviteMember("mia")
	if mia == "" {
		t.Fatalf("setup: invite contributor mia failed")
	}
	_, mint := invStoreHTTP(t, r.ts.Client(), "POST", r.ts.URL+"/api/v1/auth/tokens", r.tok, map[string]any{"kind": "api", "label": "p2sec", "scopes": []string{"read", "write"}})
	minted, _ := mint["token"].(string)
	if minted == "" {
		t.Fatalf("setup: mint admin api token: %v", mint)
	}
	before := r.count(`SELECT COUNT(*) FROM credentials`)
	for _, c := range []struct{ who, tok string }{{"contributor session", mia}, {"admin's minted token", minted}} {
		code, raw, _ := invP2SecList(t, r, c.tok)
		if code != 401 && code != 403 && code != 404 {
			t.Errorf("[P2-C1] %s GET /api/v1/admin/credentials -> %d, want a refusal (401/403/404)", c.who, code)
		}
		if strings.Contains(raw, id1) || strings.Contains(raw, "label-only change") {
			t.Errorf("[P2-C1] %s saw the admin credential list: %s", c.who, invP2SecClip(raw))
		}
		code, _, _ = invP2SecReq(t, r, c.tok, "POST", "/api/v1/admin/credentials", map[string]any{"kind": "fred", "label": "sneak", "secret": "sneaky-secret-1"})
		if code < 400 {
			t.Errorf("[P2-C1] %s POST /api/v1/admin/credentials -> %d, want a refusal", c.who, code)
		}
		code, _, _ = invP2SecReq(t, r, c.tok, "PUT", "/api/v1/admin/credentials/"+id1, map[string]any{"secret": "sneaky-secret-2"})
		if code < 400 {
			t.Errorf("[P2-C1] %s PUT /api/v1/admin/credentials/{id} -> %d, want a refusal", c.who, code)
		}
	}
	if after := r.count(`SELECT COUNT(*) FROM credentials`); after != before {
		t.Errorf("[P2-C1] a refused caller changed the credentials table (%d -> %d rows)", before, after)
	}
	if code, _, _ := invP2SecReq(t, r, r.tok, "PUT", "/api/v1/admin/credentials/"+uuid.NewString(), map[string]any{"secret": "x-secret-123"}); code != 404 {
		t.Errorf("[P2-C1] admin PUT on a missing credential id -> %d, want 404", code)
	}

	// Move blobs between rows, and change AAD columns behind the server's back.
	r2, _ := invP2SecGetRow(t, r.db, id2)
	if _, err := r.db.Exec(`UPDATE credentials SET secret_encrypted = ? WHERE id = ?`, r2.blob, id1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`UPDATE credentials SET secret_encrypted = ? WHERE id = ?`, row1.blob, id2); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`UPDATE credentials SET label = 'renamed outside AAD' WHERE id = ?`, id3); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`UPDATE credentials SET kind = 'transcription' WHERE id = ?`, id4); err != nil {
		t.Fatal(err)
	}
	warnings := r.restart()
	wantWarn := "3 credentials and 0 notification channels " + invP2SecWarnTail
	if !invP2SecHasWarning(warnings, wantWarn) {
		t.Errorf("[P2-C1][RULE-24] after moving two blobs and changing one row's kind, startup warnings %q lack %q (SCHEMA §10.1)", warnings, wantWarn)
	}
	if code, res := r.do("GET", "/entries/"+entryID, nil); code != 200 {
		t.Errorf("[P2-C1][RULE-24] undecryptable credentials blocked the archive: GET entry -> %d %v", code, res)
	}
	if code, _, _ := invP2SecReq(t, r, r.tok, "GET", "/api/v1/me/profile", nil); code != 200 {
		t.Errorf("[P2-C1][RULE-24] undecryptable credentials blocked sign-in state: GET /me/profile -> %d", code)
	}
	got := invP2SecReentry(t, r, "P2-C1", id1, id2, id3, id4)
	for id, want := range map[string]bool{id1: true, id2: true, id3: false, id4: true} {
		if got[id] != want {
			t.Errorf("[P2-C1][RULE-24] credential %s needs_reentry = %v, want %v (moved blob / changed AAD column must not decrypt; label is not in the AAD)", id, got[id], want)
		}
	}
	code, raw, _ = invP2SecList(t, r, r.tok)
	invP2SecNoLeak(t, "P2-C1", "GET /api/v1/admin/credentials after restart", raw, secrets...)

	// PUT re-enters a secret and clears needs_reentry for that row only.
	code, raw, _ = invP2SecReq(t, r, r.tok, "PUT", "/api/v1/admin/credentials/"+id1, map[string]any{"secret": invP2SecSecretA2})
	if code != 200 {
		t.Fatalf("[P2-C1] admin PUT /api/v1/admin/credentials/{id} -> %d %s (want 200)", code, invP2SecClip(raw))
	}
	invP2SecNoLeak(t, "P2-C1", "PUT /api/v1/admin/credentials response", raw, secrets...)
	got = invP2SecReentry(t, r, "P2-C1", id1, id2)
	if got[id1] || !got[id2] {
		t.Errorf("[P2-C1][RULE-24] after PUT on %s: needs_reentry = %v/%v, want false for it and still true for %s", id1, got[id1], got[id2], id2)
	}
	if row, ok := invP2SecGetRow(t, r.db, id1); ok {
		if pt, err := invP2SecOpen(t, invP2SecReadKey(t, r), row); err != nil || pt != invP2SecSecretA2 {
			t.Errorf("[P2-C1][RULE-24] re-entered secret is not stored as a §10.1 envelope of the new value (err %v)", err)
		}
	}
}

// TestInvP2SecMissingServerKeyFailsClosedNotDown: losing secrets/server.key (a new
// one generated in its place) never stops startup or blocks the archive; the
// server warns once with counts and shows the row as needing re-entry, and it
// keeps the row and the new key exactly as they are (P2-C3).
func TestInvP2SecMissingServerKeyFailsClosedNotDown(t *testing.T) {
	r := invStoreNewRig(t)
	entryID := r.mustCreate(map[string]any{"visibility": "family", "title": "survives key loss"})
	key0 := invP2SecReadKey(t, r)
	id := uuid.NewString()
	invP2SecInsert(t, r.db, key0, id, "transcription", "lost key", invP2SecSecretA)
	row0, _ := invP2SecGetRow(t, r.db, id)
	blob0 := row0.blob

	// Control: with the right key, nothing is reported.
	if w := r.restart(); invP2SecHasWarning(w, invP2SecWarnTail) {
		t.Errorf("[P2-C3] with the right server.key, startup still warns: %q", w)
	}

	if err := os.Remove(invP2SecKeyPath(r, "server.key")); err != nil {
		t.Fatal(err)
	}
	key1, err := config.EnsureServerKey(r.dataDir)
	if err != nil {
		t.Fatalf("EnsureServerKey: %v", err)
	}
	if bytes.Equal(key0, key1) {
		t.Fatalf("setup: EnsureServerKey regenerated the same key")
	}
	warnings := r.restart()
	wantWarn := "1 credentials and 0 notification channels " + invP2SecWarnTail
	if !invP2SecHasWarning(warnings, wantWarn) {
		t.Errorf("[P2-C3][RULE-24] after server.key was replaced, startup warnings %q lack %q (SCHEMA §10.1)", warnings, wantWarn)
	}
	n := 0
	for _, w := range warnings {
		if strings.Contains(w, invP2SecWarnTail) {
			n++
		}
	}
	if n > 1 {
		t.Errorf("[P2-C3] startup added %d undecryptable-secret warnings, want exactly one", n)
	}
	if got := invP2SecFile(t, invP2SecKeyPath(r, "server.key")); !bytes.Equal(got, key1) {
		t.Errorf("[P2-C3][RULE-24] startup replaced or removed the current server.key")
	}
	if row, ok := invP2SecGetRow(t, r.db, id); !ok {
		t.Errorf("[P2-C3][RULE-24] startup deleted the credential it could not decrypt")
	} else if !bytes.Equal(row.blob, blob0) {
		t.Errorf("[P2-C3][RULE-24] startup rewrote the undecryptable blob")
	}
	if code, res := r.do("GET", "/entries/"+entryID, nil); code != 200 {
		t.Errorf("[P2-C3][RULE-24] a lost server.key blocked the archive: GET entry -> %d %v", code, res)
	}
	got := invP2SecReentry(t, r, "P2-C3", id)
	if !got[id] {
		t.Errorf("[P2-C3][RULE-24] credential encrypted under the lost key shows needs_reentry = false")
	}
}

// TestInvP2SecRotationCrashRecovery crafts the on-disk state a crash leaves at each
// step of `secrets rotate-key` (SCHEMA §10.1) and checks what startup does with it.
func TestInvP2SecRotationCrashRecovery(t *testing.T) {
	type keys struct{ cur, next, prev []byte } // nil = file absent
	cases := []struct {
		name     string
		files    func(k1, k2 []byte) keys
		rowKey   func(k1, k2 []byte) [][]byte // one row per key
		wantCur  func(k1, k2 []byte) []byte
		wantPrev func(k1, k2 []byte) []byte // nil = must be gone
	}{
		{
			// Step 2 committed (rows under K2), crash before step 3: finish step 3,
			// then .prev (K1) is unused and goes.
			name:     "A_crash_after_commit",
			files:    func(k1, k2 []byte) keys { return keys{cur: k1, next: k2} },
			rowKey:   func(k1, k2 []byte) [][]byte { return [][]byte{k2, k2} },
			wantCur:  func(k1, k2 []byte) []byte { return k2 },
			wantPrev: func(k1, k2 []byte) []byte { return nil },
		},
		{
			// Crash before step 2 committed: rows still under K1, .next is dropped.
			name:     "B_crash_before_commit",
			files:    func(k1, k2 []byte) keys { return keys{cur: k1, next: k2} },
			rowKey:   func(k1, k2 []byte) [][]byte { return [][]byte{k1, k1} },
			wantCur:  func(k1, k2 []byte) []byte { return k1 },
			wantPrev: func(k1, k2 []byte) []byte { return nil },
		},
		{
			// A row still names .prev's kid: .prev must be kept and still decrypt it.
			name:     "C_prev_still_used",
			files:    func(k1, k2 []byte) keys { return keys{cur: k2, prev: k1} },
			rowKey:   func(k1, k2 []byte) [][]byte { return [][]byte{k1, k2} },
			wantCur:  func(k1, k2 []byte) []byte { return k2 },
			wantPrev: func(k1, k2 []byte) []byte { return k1 },
		},
		{
			// Crash between the two renames of step 3: server.key is already .prev.
			name:     "D_crash_between_renames",
			files:    func(k1, k2 []byte) keys { return keys{next: k2, prev: k1} },
			rowKey:   func(k1, k2 []byte) [][]byte { return [][]byte{k2} },
			wantCur:  func(k1, k2 []byte) []byte { return k2 },
			wantPrev: func(k1, k2 []byte) []byte { return nil },
		},
		{
			// Clean rotation (step 4): the first clean start deletes the unused .prev.
			name:     "E_clean_start_after_rotation",
			files:    func(k1, k2 []byte) keys { return keys{cur: k2, prev: k1} },
			rowKey:   func(k1, k2 []byte) [][]byte { return [][]byte{k2} },
			wantCur:  func(k1, k2 []byte) []byte { return k2 },
			wantPrev: func(k1, k2 []byte) []byte { return nil },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := invStoreNewRig(t)
			k1, k2 := invP2SecNewKey(t), invP2SecNewKey(t)
			ks := tc.files(k1, k2)
			for name, k := range map[string][]byte{"server.key": ks.cur, "server.key.next": ks.next, "server.key.prev": ks.prev} {
				if k == nil {
					_ = os.Remove(invP2SecKeyPath(r, name))
				} else {
					invP2SecWriteKey(t, r, name, k)
				}
			}
			var ids []string
			for i, k := range tc.rowKey(k1, k2) {
				id := uuid.NewString()
				invP2SecInsert(t, r.db, k, id, "transcription", fmt.Sprintf("row %d", i), invP2SecSecretA)
				ids = append(ids, id)
			}
			warnings := r.restart()
			if invP2SecHasWarning(warnings, invP2SecWarnTail) {
				t.Errorf("[P2-C1][RULE-24] %s: startup reports undecryptable rows although every row's key is on disk: %q", tc.name, warnings)
			}
			if got, want := invP2SecFile(t, invP2SecKeyPath(r, "server.key")), tc.wantCur(k1, k2); !bytes.Equal(got, want) {
				t.Errorf("[P2-C1][RULE-24] %s: secrets/server.key after startup is %s, want %s", tc.name, invP2SecWhich(got, k1, k2), invP2SecWhich(want, k1, k2))
			}
			if got := invP2SecFile(t, invP2SecKeyPath(r, "server.key.next")); got != nil {
				t.Errorf("[P2-C1] %s: secrets/server.key.next (%s) still exists after startup", tc.name, invP2SecWhich(got, k1, k2))
			}
			got, want := invP2SecFile(t, invP2SecKeyPath(r, "server.key.prev")), tc.wantPrev(k1, k2)
			switch {
			case want == nil && got != nil:
				t.Errorf("[P2-C1] %s: secrets/server.key.prev (%s) still exists although no row uses it", tc.name, invP2SecWhich(got, k1, k2))
			case want != nil && !bytes.Equal(got, want):
				t.Errorf("[P2-C1][RULE-24] %s: startup deleted or changed secrets/server.key.prev (%s) although a row still uses it", tc.name, invP2SecWhich(got, k1, k2))
			}
			// Rows are never touched by startup recovery.
			for _, id := range ids {
				if _, ok := invP2SecGetRow(t, r.db, id); !ok {
					t.Errorf("[P2-C1][RULE-24] %s: startup deleted credential %s", tc.name, id)
				}
			}
			reentry := invP2SecReentry(t, r, "P2-C1", ids...)
			for _, id := range ids {
				if reentry[id] {
					t.Errorf("[P2-C1][RULE-24] %s: credential %s needs_reentry = true although its key is on disk", tc.name, id)
				}
			}
		})
	}
}

// invP2SecWhich names a key for failure messages.
func invP2SecWhich(b, k1, k2 []byte) string {
	switch {
	case b == nil:
		return "absent"
	case bytes.Equal(b, k1):
		return "K1"
	case bytes.Equal(b, k2):
		return "K2"
	}
	return fmt.Sprintf("an unknown %d-byte key", len(b))
}

// invP2SecRun runs the real binary with a timeout and returns (exit code, output).
func invP2SecRun(t *testing.T, bin string, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return -1, string(out) + " (still running after timeout)"
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), string(out)
	}
	if err != nil {
		return -1, err.Error()
	}
	return 0, string(out)
}

// invP2SecDirListing lists secrets/ as "name=sha256" lines.
func invP2SecDirListing(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var out []string
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		s := sha256.Sum256(b)
		out = append(out, e.Name()+"="+hex.EncodeToString(s[:8]))
	}
	sort.Strings(out)
	return out
}

// TestInvP2SecCLIRotateKey: `timestamp secrets rotate-key --data <dir>` with no
// server running re-encrypts every row under a new key; with the data-dir lock
// held (as a running serve holds it) it refuses and changes nothing; a missing
// data dir is refused without creating it (P2-C1, rule 19).
func TestInvP2SecCLIRotateKey(t *testing.T) {
	bin := invStoreBinary(t)
	r := invStoreNewRig(t)
	key0 := invP2SecReadKey(t, r)
	id := uuid.NewString()
	invP2SecInsert(t, r.db, key0, id, "transcription", "rotate me", invP2SecSecretA)
	// Stop the in-process server and close the DB, as an admin stops serve first.
	r.ts.Close()
	r.ts = nil
	_ = r.db.Close()
	dbPath := filepath.Join(r.absData, "timestamp.db")
	secretsDir := filepath.Join(r.absData, "secrets")

	code, out := invP2SecRun(t, bin, "secrets", "rotate-key", "--data", r.absData)
	if code != 0 {
		t.Fatalf("[P2-C1][RULE-24] `timestamp secrets rotate-key --data <dir>` exited %d: %s", code, invP2SecClip(out))
	}
	key1 := invP2SecFile(t, filepath.Join(secretsDir, "server.key"))
	if len(key1) != config.ServerKeySize || bytes.Equal(key1, key0) {
		t.Fatalf("[P2-C1] after rotate-key, server.key is %d bytes and unchanged=%v; want a new 32-byte key", len(key1), bytes.Equal(key1, key0))
	}
	if b := invP2SecFile(t, filepath.Join(secretsDir, "server.key.next")); b != nil {
		t.Errorf("[P2-C1] rotate-key left secrets/server.key.next behind")
	}
	if prev := invP2SecFile(t, filepath.Join(secretsDir, "server.key.prev")); prev != nil && !bytes.Equal(prev, key0) {
		t.Errorf("[P2-C1] secrets/server.key.prev holds something other than the old key")
	}
	d, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer d.Close()
	row, ok := invP2SecGetRow(t, d, id)
	if !ok {
		t.Fatalf("[P2-C1][RULE-24] rotate-key lost credential %s", id)
	}
	if pt, err := invP2SecOpen(t, key1, row); err != nil {
		t.Errorf("[P2-C1][RULE-24] after rotate-key the row does not open under the new key: %v", err)
	} else if pt != invP2SecSecretA {
		t.Errorf("[P2-C1][RULE-24] after rotate-key the row decrypts to a different secret")
	}
	_ = d.Close()

	// With the data-dir lock held (a running serve), the command refuses and changes nothing.
	lock, err := archive.AcquireDataDirLock(r.absData, true)
	if err != nil {
		t.Fatalf("setup: acquire data-dir lock: %v", err)
	}
	beforeDir := invP2SecDirListing(t, secretsDir)
	code, out = invP2SecRun(t, bin, "secrets", "rotate-key", "--data", r.absData)
	lock.Release()
	if code == 0 {
		t.Errorf("[P2-C1][RULE-24] rotate-key ran while the data dir was locked by a server: %s", invP2SecClip(out))
	}
	if after := invP2SecDirListing(t, secretsDir); strings.Join(after, ",") != strings.Join(beforeDir, ",") {
		t.Errorf("[P2-C1][RULE-24] a refused rotate-key changed secrets/: %v -> %v", beforeDir, after)
	}
	d, err = db.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer d.Close()
	if row2, ok := invP2SecGetRow(t, d, id); !ok || !bytes.Equal(row2.blob, row.blob) {
		t.Errorf("[P2-C1][RULE-24] a refused rotate-key changed the credentials row")
	}

	// A mistyped --data is refused without creating anything (rule 19).
	typo := filepath.Join(t.TempDir(), "typo", "data")
	if code, out := invP2SecRun(t, bin, "secrets", "rotate-key", "--data", typo); code == 0 {
		t.Errorf("[P2-C1] rotate-key with a nonexistent --data succeeded: %s", invP2SecClip(out))
	}
	if _, err := os.Stat(filepath.Dir(typo)); err == nil {
		t.Errorf("[P2-C1] rotate-key created a stray folder %s", filepath.Dir(typo))
	}
}

// TestInvP2SecExportNeverCarriesSecrets: no export, and no file anywhere in the
// data dir outside secrets/ (archives, archive.json, the DB and its backups),
// holds a stored secret or the server key; exports never contain secrets/ (P2-C4).
func TestInvP2SecExportNeverCarriesSecrets(t *testing.T) {
	r := invStoreNewRig(t)
	r.mustCreate(map[string]any{"visibility": "family", "title": "export me"})
	r.mustCreate(map[string]any{"visibility": "private", "title": "export me too"})
	key := invP2SecReadKey(t, r)
	// A row exactly as the store writes it, so the export sweep has a secret to
	// look for even before the admin route exists.
	invP2SecInsert(t, r.db, key, uuid.NewString(), "fred", "direct", invP2SecSecretD)
	secrets := []string{invP2SecSecretD}
	for _, body := range []map[string]any{
		{"kind": "transcription", "label": "api server-wide", "secret": invP2SecSecretA},
		{"kind": "fred", "label": "api archive", "secret": invP2SecSecretB, "archive_id": r.archID},
	} {
		code, raw, _ := invP2SecReq(t, r, r.tok, "POST", "/api/v1/admin/credentials", body)
		if code != 201 {
			t.Errorf("[P2-C4][RULE-24] admin POST /api/v1/admin/credentials %v -> %d %s (want 201); export sweep runs with the directly stored row only", body["label"], code, invP2SecClip(raw))
			continue
		}
		secrets = append(secrets, body["secret"].(string))
	}

	needles := map[string][]byte{
		"server.key (raw)":    key,
		"server.key (hex)":    []byte(hex.EncodeToString(key)),
		"server.key (base64)": []byte(base64.StdEncoding.EncodeToString(key)),
		"server.key (b64url)": []byte(base64.RawURLEncoding.EncodeToString(key)),
	}
	for _, s := range secrets {
		needles["secret "+s[:4]+"…"] = []byte(s)
	}

	var exportDirs []string
	for _, body := range []map[string]any{{}, {"scope": "private"}} {
		code, res := r.do("POST", "/export/folder", body)
		if code != 200 {
			t.Fatalf("setup: export %v -> %d %v", body, code, res)
		}
		dir, _ := res["export_dir"].(string)
		if dir == "" {
			t.Fatalf("setup: export %v returned no export_dir: %v", body, res)
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(r.absData, dir)
		}
		exportDirs = append(exportDirs, dir)
	}

	scan := func(root string, isExport bool, skip func(rel string) bool) int {
		files := 0
		err := filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			if skip != nil && skip(filepath.ToSlash(rel)) {
				if de.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			low := strings.ToLower(filepath.ToSlash(rel))
			if isExport {
				if strings.Contains(low, "secret") || strings.Contains(low, "server.key") || strings.Contains(low, "credential") ||
					strings.HasSuffix(low, ".db") || strings.Contains(low, ".db-") {
					t.Errorf("[P2-C4][RULE-24] export %s contains %s", root, rel)
				}
			}
			if de.IsDir() {
				return nil
			}
			files++
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for what, n := range needles {
				if bytes.Contains(b, n) {
					t.Errorf("[P2-C4][RULE-24] %s holds %s", p, what)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
		return files
	}
	for _, dir := range exportDirs {
		if n := scan(dir, true, nil); n == 0 {
			t.Errorf("[P2-C4][RULE-23] export %s holds no files; the sweep checked nothing", dir)
		}
	}
	// Everything in the data dir except secrets/ itself: archives (archive.json,
	// exports), the database, its WAL and nightly copies.
	if n := scan(r.absData, false, func(rel string) bool { return rel == "secrets" || strings.HasPrefix(rel, "secrets/") }); n < 3 {
		t.Errorf("[P2-C4][RULE-23] data-dir sweep checked only %d files", n)
	}
}

// TestInvP2SecRemoveNostrKeyDisablesEncryptedNostrDM verifies SCHEMA §7: removing
// a Nostr key disables encrypted nostr_dm notification channels targeting that
// key (whether stored as hex or npub), while leaving channels for other keys enabled.
func TestInvP2SecRemoveNostrKeyDisablesEncryptedNostrDM(t *testing.T) {
	r := invStoreNewRig(t)
	sk1, pk1 := invAuthNewKey()
	sk2, pk2 := invAuthNewKey()
	npub1, err := auth.EncodeNpub(pk1)
	if err != nil {
		t.Fatal(err)
	}
	// Attach both keys to sam using password step-up.
	addKey := func(pk, sk, label string) {
		t.Helper()
		code, _, chRes := invP2SecReq(t, r, r.tok, "POST", "/api/v1/auth/nostr/challenge", map[string]any{"purpose": "add_key"})
		if code != 200 {
			t.Fatalf("challenge -> %d %v", code, chRes)
		}
		ev := signEventForURL(t, sk, r.ts.URL+"/api/v1/me/nostr-keys", "POST", chRes["challenge"].(string))
		code, raw, _ := invP2SecReq(t, r, r.tok, "POST", "/api/v1/me/nostr-keys", map[string]any{
			"label":            label,
			"event":            ev,
			"current_password": invStoreSamPassword,
		})
		if code != 201 {
			t.Fatalf("add nostr key %s -> %d %s", label, code, invP2SecClip(raw))
		}
		_ = pk
	}
	addKey(pk1, sk1, "phone")
	addKey(pk2, sk2, "desktop")

	postDM := func(label, target string) string {
		t.Helper()
		code, raw, res := invP2SecReq(t, r, r.tok, "POST", "/api/v1/me/notifications/channels", map[string]any{
			"kind":   "nostr_dm",
			"label":  label,
			"pubkey": target,
		})
		if code != 201 {
			t.Fatalf("create nostr_dm %s -> %d %s", label, code, invP2SecClip(raw))
		}
		return res["id"].(string)
	}
	ch1 := postDM("phone-dm", npub1)
	ch2 := postDM("desktop-dm", pk2)

	// Remove pk1; ch1 must be disabled while ch2 stays enabled.
	code, raw, _ := invP2SecReq(t, r, r.tok, "DELETE", "/api/v1/me/nostr-keys/"+pk1, map[string]any{
		"current_password": invStoreSamPassword,
	})
	if code != 204 {
		t.Fatalf("remove pk1 -> %d %s", code, invP2SecClip(raw))
	}
	var en1, en2 int
	if err := r.db.QueryRow(`SELECT enabled FROM notification_channels WHERE id = ?`, ch1).Scan(&en1); err != nil {
		t.Fatal(err)
	}
	if err := r.db.QueryRow(`SELECT enabled FROM notification_channels WHERE id = ?`, ch2).Scan(&en2); err != nil {
		t.Fatal(err)
	}
	if en1 != 0 {
		t.Errorf("[SCHEMA §7] encrypted nostr_dm channel targeting removed key stayed enabled (enabled=%d)", en1)
	}
	if en2 != 1 {
		t.Errorf("nostr_dm channel targeting kept key was unexpectedly disabled (enabled=%d)", en2)
	}
}

// TestInvP2SecNotifyErrorLogRedactsSecrets verifies that *url.Error values
// containing bot tokens or webhook secrets are stripped before logging.
func TestInvP2SecNotifyErrorLogRedactsSecrets(t *testing.T) {
	const secret = "SUPERSECRET_NOTIFY_TOKEN_987654"
	cases := []error{
		&url.Error{Op: "Post", URL: "https://gotify.example.com/message?token=" + secret, Err: errors.New("dial tcp: timeout")},
		&url.Error{Op: "Post", URL: "https://api.telegram.org/bot123:" + secret + "/sendMessage", Err: errors.New("connection reset")},
		&url.Error{Op: "Post", URL: "https://discord.com/api/webhooks/123/" + secret, Err: errors.New("bad gateway")},
	}
	for _, tc := range cases {
		got := sanitizeOutboundErr(tc)
		if strings.Contains(got, secret) || strings.Contains(got, "https://") {
			t.Errorf("[RULE-24] sanitizeOutboundErr leaked URL/secret: %q", got)
		}
		if got == "" {
			t.Errorf("sanitizeOutboundErr returned empty string for %v", tc)
		}
	}
}
