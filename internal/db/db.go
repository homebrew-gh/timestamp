package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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

	if err := migrate(sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	if err := seedServerMeta(context.Background(), sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return sqlDB, nil
}

func migrate(sqlDB *sql.DB) error {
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
// naming it timestamp-YYYY-MM-DD.db via an atomic temp rename.
func Backup(ctx context.Context, sqlDB *sql.DB, backupsDir string, now time.Time) (string, error) {
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return "", fmt.Errorf("ensure backups dir: %w", err)
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("generate backup suffix: %w", err)
	}
	finalName := fmt.Sprintf("timestamp-%s.db", now.UTC().Format("2006-01-02"))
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
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", fmt.Errorf("rename backup %s: %w", finalPath, err)
	}
	cleanup = false

	if d, err := os.Open(backupsDir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return finalPath, nil
}
