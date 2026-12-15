package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Open opens or creates the SQLite index at dbPath with WAL, foreign keys, and
// busy_timeout configured on every connection, applies embedded goose
// migrations, and seeds initial server_meta keys if missing.
func Open(dbPath string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("create db parent dir: %w", err)
	}
	// Create or tighten permissions to 0600 before opening SQLite (Must-Fix #17).
	f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("ensure db file %s: %w", dbPath, err)
	}
	_ = f.Close()
	_ = os.Chmod(dbPath, 0o600)

	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)",
		filepath.ToSlash(dbPath),
	)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	// Single-connection pool prevents SQLITE_BUSY write contention in Phase 1
	// while keeping WAL behavior predictable.
	sqlDB.SetMaxOpenConns(1)

	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite %s: %w", dbPath, err)
	}

	if err := migratePath(dbPath); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	if err := seedServerMeta(context.Background(), sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	for _, suf := range []string{"", "-wal", "-shm"} {
		if _, stErr := os.Stat(dbPath + suf); stErr == nil {
			_ = os.Chmod(dbPath+suf, 0o600)
		}
	}

	return sqlDB, nil
}

// openMigrationDB opens a dedicated single-connection SQLite handle with
// foreign_keys=OFF outside any transaction so goose-owned table-rebuild
// migrations run atomically inside SQLite transactions (R5-D4).
func openMigrationDB(dbPath string) (*sql.DB, error) {
	migDSN := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(OFF)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)",
		filepath.ToSlash(dbPath),
	)
	migDB, err := sql.Open("sqlite", migDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite migration connection %s: %w", dbPath, err)
	}
	migDB.SetMaxOpenConns(1)
	if err := migDB.Ping(); err != nil {
		_ = migDB.Close()
		return nil, fmt.Errorf("ping sqlite migration connection %s: %w", dbPath, err)
	}
	if _, err := migDB.Exec(`PRAGMA foreign_keys = OFF;`); err != nil {
		_ = migDB.Close()
		return nil, fmt.Errorf("disable foreign_keys for migration: %w", err)
	}
	var fk int
	if err := migDB.QueryRow(`PRAGMA foreign_keys;`).Scan(&fk); err != nil {
		_ = migDB.Close()
		return nil, fmt.Errorf("verify foreign_keys off: %w", err)
	}
	if fk != 0 {
		_ = migDB.Close()
		return nil, fmt.Errorf("expected foreign_keys=0 before migration, got %d", fk)
	}
	return migDB, nil
}

func migratePath(dbPath string) error {
	migDB, err := openMigrationDB(dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = migDB.Close() }()

	if err := migrateWithDB(migDB); err != nil {
		return err
	}
	if _, err := migDB.Exec(`PRAGMA foreign_keys = ON;`); err != nil {
		return fmt.Errorf("re-enable foreign_keys after migration: %w", err)
	}
	rows, err := migDB.Query(`PRAGMA foreign_key_check;`)
	if err != nil {
		return fmt.Errorf("post-migration foreign_key_check: %w", err)
	}
	var violation string
	if rows.Next() {
		var tbl, parent string
		var rowid, fkid int64
		if scanErr := rows.Scan(&tbl, &rowid, &parent, &fkid); scanErr == nil {
			violation = fmt.Sprintf("table=%s rowid=%d parent=%s fkid=%d", tbl, rowid, parent, fkid)
		} else {
			violation = fmt.Sprintf("scan error: %v", scanErr)
		}
	}
	closeErr := rows.Close()
	if violation != "" {
		return fmt.Errorf("post-migration foreign_key_check failed (%s)", violation)
	}
	if closeErr != nil {
		return fmt.Errorf("close foreign_key_check rows: %w", closeErr)
	}
	return nil
}

func migrateWithDB(sqlDB *sql.DB) error {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("open embedded migrations: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB, sub)
	if err != nil {
		return fmt.Errorf("init goose provider: %w", err)
	}
	if _, err := provider.Up(context.Background()); err != nil {
		return fmt.Errorf("apply sqlite migrations: %w", err)
	}
	return nil
}

func seedServerMeta(ctx context.Context, sqlDB *sql.DB) error {
	epoch, err := RandomEpochHex()
	if err != nil {
		return err
	}
	seeds := []struct {
		key string
		val string
	}{
		{"change_seq", "0"},
		{"sync_epoch", epoch},
		{"removals_pruned_seq", "0"},
	}
	for _, s := range seeds {
		if _, err := sqlDB.ExecContext(ctx,
			`INSERT INTO server_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`,
			s.key, s.val,
		); err != nil {
			return fmt.Errorf("seed server_meta %s: %w", s.key, err)
		}
	}
	return nil
}

// RandomEpochHex returns a random 16-byte hex string suitable for server_meta.sync_epoch.
func RandomEpochHex() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate sync_epoch: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// RotateSyncEpoch generates and persists a new server_meta.sync_epoch value so
// sync clients detect stale cursors after a database restore.
func RotateSyncEpoch(ctx context.Context, sqlDB *sql.DB) (string, error) {
	epoch, err := RandomEpochHex()
	if err != nil {
		return "", err
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO server_meta (key, value) VALUES ('sync_epoch', ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		epoch,
	); err != nil {
		return "", fmt.Errorf("rotate sync_epoch: %w", err)
	}
	return epoch, nil
}

// NextChangeSeq increments server_meta.change_seq inside tx and returns the new value.
func NextChangeSeq(ctx context.Context, tx *sql.Tx) (int64, error) {
	var seq int64
	err := tx.QueryRowContext(ctx,
		`UPDATE server_meta
		    SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT)
		  WHERE key = 'change_seq'
		RETURNING CAST(value AS INTEGER)`,
	).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("allocate change_seq: %w", err)
	}
	return seq, nil
}

// Backup writes a consistent snapshot of sqlDB using VACUUM INTO into backupsDir,
// sets mode 0600, fsyncs the temp file before renaming, and fsyncs the directory.
func Backup(ctx context.Context, sqlDB *sql.DB, backupsDir string, now time.Time) (string, error) {
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return "", fmt.Errorf("ensure backups dir: %w", err)
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("generate backup suffix: %w", err)
	}
	finalName := fmt.Sprintf("timestamp-%s.db", now.UTC().Format("2006-01-02T150405Z"))
	finalPath := filepath.Join(backupsDir, finalName)
	tmpPath := filepath.Join(backupsDir, finalName+".tmp-"+hex.EncodeToString(suffix[:]))

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := sqlDB.ExecContext(ctx, `VACUUM INTO ?`, tmpPath); err != nil {
		return "", fmt.Errorf("vacuum into %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return "", fmt.Errorf("chmod backup %s: %w", tmpPath, err)
	}
	if bf, err := os.OpenFile(tmpPath, os.O_RDONLY, 0o600); err == nil {
		_ = bf.Sync()
		_ = bf.Close()
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", fmt.Errorf("rename backup %s: %w", finalPath, err)
	}
	cleanup = false
	_ = os.Chmod(finalPath, 0o600)
	_ = os.Chtimes(finalPath, now.UTC(), now.UTC())

	if d, err := os.Open(backupsDir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return finalPath, nil
}

// BackupIfStale checks backupsDir for recent timestamp-*.db snapshots and takes a
// new backup if none exist or the newest snapshot is older than maxAge. When keepCount > 0,
// older timestamp-*.db snapshots beyond the newest keepCount are pruned.
func BackupIfStale(ctx context.Context, sqlDB *sql.DB, backupsDir string, now time.Time, maxAge time.Duration, keepCount int) (string, bool, error) {
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return "", false, fmt.Errorf("ensure backups dir: %w", err)
	}
	existing, err := listBackups(backupsDir)
	if err != nil {
		return "", false, err
	}
	needBackup := len(existing) == 0
	if !needBackup {
		newest := existing[len(existing)-1]
		ts, ok := parseBackupTime(newest)
		if !ok {
			if fi, err := os.Stat(newest); err == nil {
				ts = fi.ModTime().UTC()
				ok = true
			}
		}
		if !ok || now.UTC().Sub(ts) >= maxAge {
			needBackup = true
		}
	}

	var outPath string
	if needBackup {
		outPath, err = Backup(ctx, sqlDB, backupsDir, now)
		if err != nil {
			return "", false, err
		}
		existing, err = listBackups(backupsDir)
		if err != nil {
			return outPath, true, err
		}
	}
	if keepCount > 0 && len(existing) > keepCount {
		for _, old := range existing[:len(existing)-keepCount] {
			_ = os.Remove(old)
		}
	}
	return outPath, needBackup, nil
}

func listBackups(backupsDir string) ([]string, error) {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasPrefix(name, "timestamp-") && strings.HasSuffix(name, ".db") && !strings.Contains(name, ".tmp-") {
			out = append(out, filepath.Join(backupsDir, name))
		}
	}
	sort.Strings(out)
	return out, nil
}

func parseBackupTime(path string) (time.Time, bool) {
	base := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "timestamp-"), ".db")
	for _, layout := range []string{"2006-01-02T150405Z", "2006-01-02"} {
		if t, err := time.Parse(layout, base); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// Restore validates backupPath as an intact SQLite database, writes it atomically
// to targetDBPath with mode 0600, and clears any stale -wal / -shm sidecars.
func Restore(backupPath, targetDBPath string) error {
	// Verify backup opens cleanly and passes integrity check.
	dsn := fmt.Sprintf("file:%s?mode=ro", filepath.ToSlash(backupPath))
	checkDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("open backup %s: %w", backupPath, err)
	}
	var integrity string
	if err := checkDB.QueryRow(`PRAGMA quick_check`).Scan(&integrity); err != nil {
		_ = checkDB.Close()
		return fmt.Errorf("verify backup %s: %w", backupPath, err)
	}
	_ = checkDB.Close()
	if integrity != "ok" {
		return fmt.Errorf("backup %s failed integrity check: %s", backupPath, integrity)
	}

	if err := os.MkdirAll(filepath.Dir(targetDBPath), 0o755); err != nil {
		return fmt.Errorf("mkdir db dir: %w", err)
	}
	src, err := os.Open(backupPath)
	if err != nil {
		return fmt.Errorf("open backup %s: %w", backupPath, err)
	}
	defer src.Close()

	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	tmpPath := targetDBPath + ".restore-tmp-" + hex.EncodeToString(suffix[:])
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create restore temp %s: %w", tmpPath, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = dst.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(dst, src); err != nil {
		return fmt.Errorf("copy backup: %w", err)
	}
	if err := dst.Sync(); err != nil {
		return fmt.Errorf("fsync restored db: %w", err)
	}
	if err := dst.Close(); err != nil {
		return fmt.Errorf("close restored db: %w", err)
	}

	for _, suf := range []string{"-wal", "-shm"} {
		_ = os.Remove(targetDBPath + suf)
	}
	if err := os.Rename(tmpPath, targetDBPath); err != nil {
		return fmt.Errorf("rename restored db: %w", err)
	}
	cleanup = false
	_ = os.Chmod(targetDBPath, 0o600)
	if d, err := os.Open(filepath.Dir(targetDBPath)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
