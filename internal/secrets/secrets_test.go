package secrets

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/db"
)

func setupTestSecretsDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	sqlDB, err := db.Open(filepath.Join(dir, "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return dir, sqlDB
}

func randomRawKey(t *testing.T) []byte {
	t.Helper()
	b := make([]byte, KeySize)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBlobAndChannelRoundTripAndAADBinding(t *testing.T) {
	k, err := Derive(randomRawKey(t))
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	aad := CredentialAAD("c1", "u1", "a1", "immich", "immich_adapter")
	blob, err := SealBlob(k, aad, []byte("top-secret-token"))
	if err != nil {
		t.Fatalf("SealBlob: %v", err)
	}
	if blob[0] != VersionByte || len(blob) != 1+KIDSize+NonceSize+len("top-secret-token")+16 {
		t.Fatalf("unexpected blob length/header: len=%d head=%x", len(blob), blob[0])
	}
	pt, kid, err := OpenBlob([]*DerivedKey{k}, aad, blob)
	if err != nil || string(pt) != "top-secret-token" || kid != k.KID {
		t.Fatalf("OpenBlob failed: pt=%q kid=%x err=%v", pt, kid, err)
	}
	// Wrong AAD must fail.
	badAAD := CredentialAAD("c2", "u1", "a1", "immich", "immich_adapter")
	if _, _, err := OpenBlob([]*DerivedKey{k}, badAAD, blob); err == nil {
		t.Fatalf("expected OpenBlob to fail with altered AAD")
	}

	// Channel JSON envelope round-trip + tamper check.
	cAAD := ChannelAAD("ch1", "u1", "webhook")
	env, err := SealChannelJSON(k, cAAD, []byte(`{"url":"https://example.com/hook"}`))
	if err != nil {
		t.Fatalf("SealChannelJSON: %v", err)
	}
	cpt, _, err := OpenChannelJSON([]*DerivedKey{k}, cAAD, env)
	if err != nil || string(cpt) != `{"url":"https://example.com/hook"}` {
		t.Fatalf("OpenChannelJSON: %q err=%v", cpt, err)
	}
	if _, _, err := OpenChannelJSON([]*DerivedKey{k}, ChannelAAD("ch2", "u1", "webhook"), env); err == nil {
		t.Fatalf("expected OpenChannelJSON to fail with altered AAD")
	}
}

func TestRecoverAndLoadKeysCrashCasesAndRotation(t *testing.T) {
	dir, sqlDB := setupTestSecretsDB(t)
	secretsDir := filepath.Join(dir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Case 1: Fresh start generates server.key when none exists.
	ring, rep, err := RecoverAndLoadKeys(dir, sqlDB)
	if err != nil || ring.Current == nil || rep.Warning != "" {
		t.Fatalf("initial RecoverAndLoadKeys: ring=%v rep=%+v err=%v", ring, rep, err)
	}

	// Insert credential + notification channel (need a user first for FK on notification_channels).
	if _, err := sqlDB.Exec(`INSERT INTO users (id, username, display_name, role, status, created_utc) VALUES ('u1', 'alice', 'Alice', 'admin', 'active', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	blob, err := SealBlob(ring.Current, CredentialAAD("cred1", "", "", "transcription", ""), []byte("secret-value-1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO credentials (id, owner_user_id, archive_id, adapter, kind, label, secret_encrypted, created_utc) VALUES ('cred1', NULL, NULL, NULL, 'transcription', 'lbl', ?, '2026-01-01T00:00:00Z')`, blob); err != nil {
		t.Fatal(err)
	}
	chJSON, err := SealChannelJSON(ring.Current, ChannelAAD("ch1", "u1", "webhook"), []byte(`{"url":"https://hook.test"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO notification_channels (id, user_id, kind, label, config_json, created_utc) VALUES ('ch1', 'u1', 'webhook', 'hook', ?, '2026-01-01T00:00:00Z')`, chJSON); err != nil {
		t.Fatal(err)
	}

	// Simulate RotateKey step 3 crash where server.key was moved to .prev before .next -> server.key,
	// after DB rows were committed under .next.
	k2Raw := randomRawKey(t)
	k2, err := Derive(k2Raw)
	if err != nil {
		t.Fatal(err)
	}
	newBlob, _ := SealBlob(k2, CredentialAAD("cred1", "", "", "transcription", ""), []byte("secret-value-1"))
	newChJSON, _ := SealChannelJSON(k2, ChannelAAD("ch1", "u1", "webhook"), []byte(`{"url":"https://hook.test"}`))
	if _, err := sqlDB.Exec(`UPDATE credentials SET secret_encrypted = ? WHERE id = 'cred1'`, newBlob); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`UPDATE notification_channels SET config_json = ? WHERE id = 'ch1'`, newChJSON); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(secretsDir, "server.key"), filepath.Join(secretsDir, "server.key.prev")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "server.key.next"), k2Raw, 0o600); err != nil {
		t.Fatal(err)
	}

	ring2, rep2, err := RecoverAndLoadKeys(dir, sqlDB)
	if err != nil || rep2.Warning != "" {
		t.Fatalf("crash recovery failed: rep=%+v err=%v", rep2, err)
	}
	if !bytes.Equal(ring2.Current.Raw, k2Raw) {
		t.Fatalf("expected server.key.next to be promoted to server.key")
	}
	if _, err := os.Stat(filepath.Join(secretsDir, "server.key.next")); !os.IsNotExist(err) {
		t.Fatalf("server.key.next should be gone after recovery")
	}
	if _, err := os.Stat(filepath.Join(secretsDir, "server.key.prev")); !os.IsNotExist(err) {
		t.Fatalf("unused server.key.prev should be cleaned up")
	}

	// Clean rotation test.
	if err := RotateKey(dir, sqlDB); err != nil {
		t.Fatalf("RotateKey: %v", err)
	}
	curBytes, err := os.ReadFile(filepath.Join(secretsDir, "server.key"))
	if err != nil || bytes.Equal(curBytes, k2Raw) {
		t.Fatalf("expected fresh server.key after RotateKey")
	}
	// Clean startup removes .prev and keeps everything decryptable.
	_, rep3, err := RecoverAndLoadKeys(dir, sqlDB)
	if err != nil || rep3.Warning != "" {
		t.Fatalf("post-rotate RecoverAndLoadKeys: rep=%+v err=%v", rep3, err)
	}
	if _, err := os.Stat(filepath.Join(secretsDir, "server.key.prev")); !os.IsNotExist(err) {
		t.Fatalf("expected post-rotate startup to clean up unused .prev")
	}
}
