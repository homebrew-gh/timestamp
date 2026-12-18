package db

import (
	"context"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

// TestMigration0010StemsAndKeepsRows: an index written before migration 0010
// keeps every FTS row through the upgrade, and the rows then match stemmed
// words (SCHEMA §11.10). Down and up again keeps them too.
func TestMigration0010StemsAndKeepsRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "timestamp.db")
	sqlDB, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_ = sqlDB.Close()
	migDB, err := openMigrationDB(dbPath)
	if err != nil {
		t.Fatalf("openMigrationDB: %v", err)
	}
	defer migDB.Close()
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	prov, err := goose.NewProvider(goose.DialectSQLite3, migDB, sub)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := prov.DownTo(ctx, 9); err != nil {
		t.Fatalf("DownTo(9): %v", err)
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := migDB.QueryRow(q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	for _, row := range [][2]string{{"e1", "We went farming"}, {"e2", "Two farms down the road"}, {"e3", "Nothing to see"}} {
		if _, err := migDB.Exec(`INSERT INTO entries_fts (entry_id, archive_id, title, body) VALUES (?, 'a', 't', ?)`, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(`SELECT COUNT(*) FROM entries_fts WHERE entries_fts MATCH '"farm"'`); n != 0 {
		t.Fatalf("guard: before 0010, farm matched %d rows (want 0: no stemming)", n)
	}
	if _, err := prov.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if n := count(`SELECT COUNT(*) FROM entries_fts`); n != 3 {
		t.Errorf("after 0010, entries_fts has %d rows, want 3", n)
	}
	if n := count(`SELECT COUNT(*) FROM entries_fts WHERE entries_fts MATCH '"farm"'`); n != 2 {
		t.Errorf("after 0010, farm matched %d rows, want 2 (farming, farms)", n)
	}
	if n := count(`SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'entries_fts_old%'`); n != 0 {
		t.Errorf("0010 left %d entries_fts_old objects behind", n)
	}
	if _, err := prov.DownTo(ctx, 9); err != nil {
		t.Fatalf("DownTo(9) again: %v", err)
	}
	if n := count(`SELECT COUNT(*) FROM entries_fts`); n != 3 {
		t.Errorf("after down, entries_fts has %d rows, want 3", n)
	}
	if _, err := prov.Up(ctx); err != nil {
		t.Fatalf("Up again: %v", err)
	}
}
