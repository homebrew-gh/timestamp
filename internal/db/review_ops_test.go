package db

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMustFix17_DBAndBackupPermissions0600(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "timestamp.db")
	sqlDB, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sqlDB.Close()

	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected timestamp.db permissions 0600, got %04o", perm)
	}
	for _, suf := range []string{"-wal", "-shm"} {
		if wfi, err := os.Stat(dbPath + suf); err == nil {
			if perm := wfi.Mode().Perm(); perm != 0o600 {
				t.Fatalf("expected timestamp.db%s permissions 0600, got %04o", suf, perm)
			}
		}
	}

	backupsDir := filepath.Join(dir, "backups")
	outPath, err := Backup(context.Background(), sqlDB, backupsDir, time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	bfi, err := os.Stat(outPath)
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if perm := bfi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected backup file permissions 0600, got %04o", perm)
	}
}

func TestMustFix18_BackupIfStaleRetentionAndRestore(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "timestamp.db")
	backupsDir := filepath.Join(dir, "backups")
	sqlDB, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sqlDB.Close()

	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// 1. No backups yet -> writes first backup.
	p1, ran, err := BackupIfStale(ctx, sqlDB, backupsDir, t0, 24*time.Hour, 2)
	if err != nil || !ran || p1 == "" {
		t.Fatalf("first BackupIfStale: ran=%v path=%q err=%v", ran, p1, err)
	}

	// 2. 2 hours later -> fresh, skips backup.
	_, ran2, err := BackupIfStale(ctx, sqlDB, backupsDir, t0.Add(2*time.Hour), 24*time.Hour, 2)
	if err != nil || ran2 {
		t.Fatalf("expected fresh BackupIfStale to skip, ran=%v err=%v", ran2, err)
	}

	// 3. 25 hours later -> stale, writes 2nd backup.
	p2, ran3, err := BackupIfStale(ctx, sqlDB, backupsDir, t0.Add(25*time.Hour), 24*time.Hour, 2)
	if err != nil || !ran3 || p2 == "" {
		t.Fatalf("stale BackupIfStale #2: ran=%v err=%v", ran3, err)
	}

	// 4. Another 25 hours later with keepCount=2 -> writes 3rd and prunes oldest (leaving 2).
	p3, ran4, err := BackupIfStale(ctx, sqlDB, backupsDir, t0.Add(50*time.Hour), 24*time.Hour, 2)
	if err != nil || !ran4 || p3 == "" {
		t.Fatalf("stale BackupIfStale #3: ran=%v err=%v", ran4, err)
	}
	remaining, _ := listBackups(backupsDir)
	if len(remaining) != 2 {
		t.Fatalf("expected retention keepCount=2 backups remaining, got %d (%v)", len(remaining), remaining)
	}

	// 5. Corrupt backup file must be rejected by Restore.
	badPath := filepath.Join(backupsDir, "corrupt.db")
	_ = os.WriteFile(badPath, []byte("not a sqlite file"), 0o600)
	if err := Restore(badPath, dbPath); err == nil {
		t.Fatalf("expected Restore to reject corrupt backup")
	}
}

func TestThemesIncludedInBackupAndRestore(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "timestamp.db")
	backupsDir := filepath.Join(dir, "backups")
	sqlDB, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sqlDB.Close()

	themeFile := filepath.Join(dir, "themes", "user", "u1", "my-theme", "theme.json")
	if err := os.MkdirAll(filepath.Dir(themeFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(themeFile, []byte(`{"id":"my-theme"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	outPath, err := Backup(context.Background(), sqlDB, backupsDir, time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	themesZip := CompanionThemesBackupPath(outPath)
	if themesZip == "" {
		t.Fatalf("expected companion themes-*.zip next to %s", outPath)
	}

	// Remove themes dir and restore from backup zip.
	_ = os.RemoveAll(filepath.Join(dir, "themes"))
	if err := RestoreThemes(themesZip, dir); err != nil {
		t.Fatalf("RestoreThemes: %v", err)
	}
	got, err := os.ReadFile(themeFile)
	if err != nil || string(got) != `{"id":"my-theme"}` {
		t.Fatalf("expected restored theme file, got %q err=%v", string(got), err)
	}
}
