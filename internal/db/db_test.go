package db

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenMigrationsTriggersConstraintsAndBackup(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "timestamp.db")

	sqlDB, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sqlDB.Close()

	// Verify WAL mode and foreign_keys.
	var jm string
	if err := sqlDB.QueryRow(`PRAGMA journal_mode;`).Scan(&jm); err != nil {
		t.Fatalf("pragma journal_mode: %v", err)
	}
	if strings.ToLower(jm) != "wal" {
		t.Fatalf("expected wal mode, got %q", jm)
	}
	var fk int
	if err := sqlDB.QueryRow(`PRAGMA foreign_keys;`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("expected foreign_keys=1, got %d (%v)", fk, err)
	}

	// Verify NextChangeSeq increments monotonically.
	tx, err := sqlDB.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	s1, err := NextChangeSeq(context.Background(), tx)
	if err != nil {
		t.Fatalf("NextChangeSeq 1: %v", err)
	}
	s2, err := NextChangeSeq(context.Background(), tx)
	if err != nil {
		t.Fatalf("NextChangeSeq 2: %v", err)
	}
	if s1 != 1 || s2 != 2 {
		t.Fatalf("expected change_seq 1 then 2, got %d, %d", s1, s2)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Verify active account trigger guards both key deletion and status transitions.
	_, err = sqlDB.Exec(`INSERT INTO users (id, username, display_name, status, created_utc) VALUES ('u1','sam','Sam','active','2026-12-13T00:00:00Z')`)
	if err != nil {
		t.Fatalf("insert Nostr user: %v", err)
	}
	pubkey := strings.Repeat("a", 64)
	_, err = sqlDB.Exec(`INSERT INTO user_nostr_keys (pubkey, user_id, label, added_utc) VALUES (?, 'u1', 'Amber', '2026-12-13T00:00:00Z')`, pubkey)
	if err != nil {
		t.Fatalf("insert nostr key: %v", err)
	}
	if _, err := sqlDB.Exec(`DELETE FROM user_nostr_keys WHERE pubkey = ?`, pubkey); err == nil {
		t.Fatalf("expected trg_keep_one_signin_key to block deleting the last sign-in key")
	}

	_, err = sqlDB.Exec(`INSERT INTO users (id, username, display_name, status, created_utc) VALUES ('u2','ghost','Ghost','unclaimed','2026-12-13T00:00:00Z')`)
	if err != nil {
		t.Fatalf("insert unclaimed user: %v", err)
	}
	if _, err := sqlDB.Exec(`UPDATE users SET status = 'active' WHERE id = 'u2'`); err == nil {
		t.Fatalf("expected trg_keep_one_signin_user to block activating an account with no sign-in method")
	}

	// Verify auth_tokens CHECKs: mcp cannot hold write; password_reset must have empty scopes & expiry.
	if _, err := sqlDB.Exec(`INSERT INTO auth_tokens (id, user_id, token_hash, kind, label, scopes_json, created_utc) VALUES ('t_bad_mcp','u1','h1','mcp','agent','["read","write"]','2026-12-13T00:00:00Z')`); err == nil {
		t.Fatalf("expected CHECK to reject write scope on mcp token")
	}
	if _, err := sqlDB.Exec(`INSERT INTO auth_tokens (id, user_id, token_hash, kind, label, created_utc) VALUES ('t_bad_reset','u1','h2','password_reset','reset','2026-12-13T00:00:00Z')`); err == nil {
		t.Fatalf("expected CHECK to reject default read scope / null expires_utc on password_reset token")
	}
	if _, err := sqlDB.Exec(`INSERT INTO auth_tokens (id, user_id, token_hash, kind, label, scopes_json, expires_utc, created_utc) VALUES ('t_ok_reset','u1','h3','password_reset','reset','[]','2026-12-13T01:00:00Z','2026-12-13T00:00:00Z')`); err != nil {
		t.Fatalf("valid password_reset token failed: %v", err)
	}

	// Verify VACUUM INTO backup produces an openable standalone database.
	backupsDir := filepath.Join(dir, "backups")
	backupPath, err := Backup(context.Background(), sqlDB, backupsDir, time.Date(2026, 12, 13, 2, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	backupDB, err := Open(backupPath)
	if err != nil {
		t.Fatalf("open backup DB: %v", err)
	}
	defer backupDB.Close()

	var count int
	if err := backupDB.QueryRow(`SELECT count(*) FROM users`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("expected 2 users in backup DB, got %d (%v)", count, err)
	}
}
