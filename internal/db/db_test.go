package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pressly/goose/v3"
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

func dumpSchemaMaster(t *testing.T, sqlDB *sql.DB) string {
	t.Helper()
	rows, err := sqlDB.Query(`
		SELECT type, name, tbl_name, COALESCE(sql, '')
		  FROM sqlite_master
		 WHERE name NOT LIKE 'goose_%'
		   AND name NOT LIKE 'sqlite_%'
		 ORDER BY type, name, tbl_name`)
	if err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var tp, nm, tbl, s string
		if err := rows.Scan(&tp, &nm, &tbl, &s); err != nil {
			t.Fatalf("scan sqlite_master: %v", err)
		}
		fmt.Fprintf(&b, "%s|%s|%s|%s\n", tp, nm, tbl, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows sqlite_master: %v", err)
	}
	return b.String()
}

func TestMigrations0003_0004SchemaMatchesLegacy(t *testing.T) {
	wantRaw, err := os.ReadFile(filepath.Join("testdata", "legacy_sqlite_master.txt"))
	if err != nil {
		t.Fatalf("read legacy schema golden: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "fresh.db")
	migDB, err := openMigrationDB(dbPath)
	if err != nil {
		t.Fatalf("openMigrationDB: %v", err)
	}
	defer migDB.Close()
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	prov, err := goose.NewProvider(goose.DialectSQLite3, migDB, sub)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}
	if _, err := prov.UpTo(context.Background(), 4); err != nil {
		t.Fatalf("UpTo(4): %v", err)
	}

	got := dumpSchemaMaster(t, migDB)
	if got != string(wantRaw) {
		t.Fatalf("[R5-D4] sqlite_master after migrations 0003/0004 differs from legacy output.\nwant len=%d got len=%d", len(wantRaw), len(got))
	}

	// Migrations must execute with goose-owned transactions and zero foreign key violations.
	rows, err := migDB.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatalf("[R5-D4] unexpected foreign_key_check violation after UpTo(4)")
	}
}

func TestMigration0005UploadsTableAndFKCheck(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v5.db")
	sqlDB, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	for _, name := range []string{"uploads", "idx_uploads_owner", "idx_uploads_expires"} {
		var count int
		if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&count); err != nil || count != 1 {
			_ = sqlDB.Close()
			t.Fatalf("expected sqlite object %s after migration 0005, count=%d err=%v", name, count, err)
		}
	}
	rows, err := sqlDB.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("foreign_key_check: %v", err)
	}
	if rows.Next() {
		_ = rows.Close()
		_ = sqlDB.Close()
		t.Fatalf("unexpected foreign_key_check violation after Open")
	}
	_ = rows.Close()
	_ = sqlDB.Close()

	// Verify Down migration (v6 -> v4) symmetrically drops user_themes + uploads and restores auth_challenges v4 CHECK.
	wantV4Raw, err := os.ReadFile(filepath.Join("testdata", "legacy_sqlite_master.txt"))
	if err != nil {
		t.Fatalf("read legacy schema golden: %v", err)
	}
	migDB, err := openMigrationDB(dbPath)
	if err != nil {
		t.Fatalf("openMigrationDB: %v", err)
	}
	defer migDB.Close()
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	prov, err := goose.NewProvider(goose.DialectSQLite3, migDB, sub)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}
	if _, err := prov.DownTo(context.Background(), 4); err != nil {
		t.Fatalf("prov.DownTo(4): %v", err)
	}
	if got := dumpSchemaMaster(t, migDB); got != string(wantV4Raw) {
		t.Fatalf("[P2-R4] sqlite_master after DownTo(4) differs from v4 golden schema")
	}
	if _, err := prov.Up(context.Background()); err != nil {
		t.Fatalf("prov.Up back to latest failed: %v", err)
	}
}

func TestMigration0006UserThemesAndFKCheck(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v6.db")
	sqlDB, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	for _, name := range []string{"user_themes", "idx_user_themes_serve_key"} {
		var count int
		if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&count); err != nil || count != 1 {
			_ = sqlDB.Close()
			t.Fatalf("expected sqlite object %s after migration 0006, count=%d err=%v", name, count, err)
		}
	}
	rows, err := sqlDB.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("foreign_key_check: %v", err)
	}
	if rows.Next() {
		_ = rows.Close()
		_ = sqlDB.Close()
		t.Fatalf("unexpected foreign_key_check violation after Open")
	}
	_ = rows.Close()
	_ = sqlDB.Close()

	migDB, err := openMigrationDB(dbPath)
	if err != nil {
		t.Fatalf("openMigrationDB: %v", err)
	}
	defer migDB.Close()
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	prov, err := goose.NewProvider(goose.DialectSQLite3, migDB, sub)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}
	if _, err := prov.DownTo(context.Background(), 5); err != nil {
		t.Fatalf("prov.DownTo(5): %v", err)
	}
	var cnt int
	if err := migDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'user_themes'`).Scan(&cnt); err != nil || cnt != 0 {
		t.Fatalf("expected user_themes dropped on Down, count=%d err=%v", cnt, err)
	}
	if _, err := prov.Up(context.Background()); err != nil {
		t.Fatalf("prov.Up (0005 -> 0006): %v", err)
	}
	if err := migDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'user_themes'`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("expected user_themes recreated on Up, count=%d err=%v", cnt, err)
	}
}

func TestMigration0007CaptureFilingsAndFKCheck(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v7.db")
	sqlDB, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	for _, name := range []string{"capture_filings", "idx_capture_filings_token_time"} {
		var count int
		if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&count); err != nil || count != 1 {
			_ = sqlDB.Close()
			t.Fatalf("expected sqlite object %s after migration 0007, count=%d err=%v", name, count, err)
		}
	}
	rows, err := sqlDB.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("foreign_key_check: %v", err)
	}
	if rows.Next() {
		_ = rows.Close()
		_ = sqlDB.Close()
		t.Fatalf("unexpected foreign_key_check violation after Open")
	}
	_ = rows.Close()
	_ = sqlDB.Close()

	migDB, err := openMigrationDB(dbPath)
	if err != nil {
		t.Fatalf("openMigrationDB: %v", err)
	}
	defer migDB.Close()
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	prov, err := goose.NewProvider(goose.DialectSQLite3, migDB, sub)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}
	if _, err := prov.DownTo(context.Background(), 6); err != nil {
		t.Fatalf("prov.DownTo(6): %v", err)
	}
	var cnt int
	if err := migDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'capture_filings'`).Scan(&cnt); err != nil || cnt != 0 {
		t.Fatalf("expected capture_filings dropped on DownTo(6), count=%d err=%v", cnt, err)
	}
	if _, err := prov.Up(context.Background()); err != nil {
		t.Fatalf("prov.Up (6 -> 7): %v", err)
	}
	if err := migDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'capture_filings'`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("expected capture_filings recreated on Up, count=%d err=%v", cnt, err)
	}
}

func TestMigration0004DeduplicatesExternalIDsFromV3(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v3.db")
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)", filepath.ToSlash(dbPath))
	rawDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	rawDB.SetMaxOpenConns(1)

	// Migrate only up to version 3 (00001..0003).
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	v3FS := fstest.MapFS{}
	for _, name := range []string{"00001_v01_schema.sql", "0002_rereview_fixes.sql", "0003_round4_invariants.sql"} {
		data, rErr := fs.ReadFile(sub, name)
		if rErr != nil {
			t.Fatalf("read %s: %v", name, rErr)
		}
		// Strip NO TRANSACTION if present so test stays valid both before/after fix.
		cleaned := strings.ReplaceAll(string(data), "-- +goose NO TRANSACTION\n", "")
		cleaned = strings.ReplaceAll(cleaned, "PRAGMA foreign_keys = OFF;\n", "")
		cleaned = strings.ReplaceAll(cleaned, "BEGIN IMMEDIATE;\n", "")
		cleaned = strings.ReplaceAll(cleaned, "COMMIT;\n", "")
		cleaned = strings.ReplaceAll(cleaned, "PRAGMA foreign_keys = ON;\n", "")
		v3FS[name] = &fstest.MapFile{Data: []byte(cleaned)}
	}
	if _, err := rawDB.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("fk off: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, rawDB, v3FS)
	if err != nil {
		t.Fatalf("goose v3 provider: %v", err)
	}
	if _, err := provider.UpTo(context.Background(), 3); err != nil {
		t.Fatalf("migrate up to v3: %v", err)
	}
	if _, err := rawDB.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatalf("fk on: %v", err)
	}

	// Seed users, archive, colliding v3 entries (private vs family, same owner + external_id;
	// private sorts later than family in plain byte order, even though private was created first),
	// and colliding v3 archive entities (different created_by_user_id).
	stmts := []string{
		`INSERT INTO users (id, username, display_name, status, role, created_utc) VALUES ('u1','sam','Sam','active','admin','2026-12-13T00:00:00Z')`,
		`INSERT INTO users (id, username, display_name, status, role, created_utc) VALUES ('u2','kate','Kate','active','member','2026-12-13T00:00:00Z')`,
		`INSERT INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc) VALUES ('a1','family','Family','family','archives/family',1,'2026-12-13T00:00:00Z')`,
		`INSERT INTO entries (id, archive_id, owner_user_id, entry_type, visibility, recorded_utc, recorded_timezone, date_sort, date_start, date_end, date_precision, date_timezone, external_id, manifest_relpath, manifest_sha256, change_seq) VALUES
			('e_priv','a1','u1','text','private','2026-12-13T00:00:00Z','UTC','1990-01-01','1990-01-01','1990-01-01','exact','UTC','ext-1','private/sam/1990/1990-01-01_e_priv/entry.json','sha1',1),
			('e_fam','a1','u1','text','family','2026-12-13T00:00:00Z','UTC','1990-01-01','1990-01-01','1990-01-01','exact','UTC','ext-1','family/1990/1990-01-01_e_fam/entry.json','sha2',2)`,
		`INSERT INTO entities (id, archive_id, kind, visibility, name, external_id, created_by_user_id, created_utc) VALUES
			('ent_b','a1','person','archive','Bob B','gedcom:I1','u2','2026-12-13T00:00:00Z'),
			('ent_a','a1','person','archive','Bob A','gedcom:I1','u1','2026-12-13T00:00:00Z')`,
	}
	for _, s := range stmts {
		if _, err := rawDB.Exec(s); err != nil {
			t.Fatalf("seed v3 db (%s): %v", s, err)
		}
	}
	_ = rawDB.Close()

	// Opening with embedded migrations must succeed through 0004 and resolve collisions per SCHEMA §6.
	upgraded, err := Open(dbPath)
	if err != nil {
		t.Fatalf("[R5-D4] Open upgrading v3 DB with duplicate external_id through 0004 failed: %v", err)
	}
	defer upgraded.Close()

	var famExt, privExt sql.NullString
	if err := upgraded.QueryRow(`SELECT external_id FROM entries WHERE id = 'e_fam'`).Scan(&famExt); err != nil {
		t.Fatalf("query e_fam: %v", err)
	}
	if err := upgraded.QueryRow(`SELECT external_id FROM entries WHERE id = 'e_priv'`).Scan(&privExt); err != nil {
		t.Fatalf("query e_priv: %v", err)
	}
	if !famExt.Valid || famExt.String != "ext-1" || privExt.Valid {
		t.Fatalf("[R5-D4] entry external_id winner mismatch: family=%v, private=%v", famExt, privExt)
	}

	var entAExt, entBExt sql.NullString
	if err := upgraded.QueryRow(`SELECT external_id FROM entities WHERE id = 'ent_a'`).Scan(&entAExt); err != nil {
		t.Fatalf("query ent_a: %v", err)
	}
	if err := upgraded.QueryRow(`SELECT external_id FROM entities WHERE id = 'ent_b'`).Scan(&entBExt); err != nil {
		t.Fatalf("query ent_b: %v", err)
	}
	if !entAExt.Valid || entAExt.String != "gedcom:I1" || entBExt.Valid {
		t.Fatalf("[R5-D4] entity external_id winner mismatch: ent_a=%v, ent_b=%v", entAExt, entBExt)
	}
}

func TestMigration0003And0004OwnedTransactionsAndFKCheck(t *testing.T) {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	// Verify 0003, 0004, and 0005 do not opt out of goose transactions.
	for _, name := range []string{"0003_round4_invariants.sql", "0004_round5_mechanisms.sql", "0005_phase2_uploads.sql"} {
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		s := string(b)
		if strings.Contains(s, "NO TRANSACTION") || strings.Contains(s, "BEGIN IMMEDIATE") {
			t.Fatalf("[R5-D4] %s must let goose own the transaction (found NO TRANSACTION or BEGIN IMMEDIATE)", name)
		}
	}

	// Verify a mid-migration failure inside a broken migration rolls back cleanly inside goose's transaction.
	dbPath := filepath.Join(t.TempDir(), "rollback.db")
	sqlDB, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_ = sqlDB.Close()

	badFS := fstest.MapFS{}
	entries, _ := fs.ReadDir(sub, ".")
	for _, de := range entries {
		data, _ := fs.ReadFile(sub, de.Name())
		badFS[de.Name()] = &fstest.MapFile{Data: data}
	}
	badFS["0099_broken.sql"] = &fstest.MapFile{Data: []byte("-- +goose Up\nCREATE TABLE should_roll_back (id TEXT PRIMARY KEY);\nTHIS IS INVALID SQL;\n")}

	migDB, err := openMigrationDB(dbPath)
	if err != nil {
		t.Fatalf("openMigrationDB: %v", err)
	}
	defer migDB.Close()
	prov, err := goose.NewProvider(goose.DialectSQLite3, migDB, badFS)
	if err != nil {
		t.Fatalf("goose provider: %v", err)
	}
	if _, err := prov.Up(context.Background()); err == nil {
		t.Fatalf("expected 0099_broken.sql to fail")
	}
	var exists int
	if err := migDB.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'should_roll_back'`).Scan(&exists); err != nil {
		t.Fatalf("check rollback table: %v", err)
	}
	if exists != 0 {
		t.Fatalf("[R5-D4] partial DDL from failed migration survived rollback")
	}
}
