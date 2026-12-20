package semantic

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"

	_ "modernc.org/sqlite"
)

// Store is the vector cache (SCHEMA §11.10): /data/index/embeddings.db, a
// separate SQLite file that nothing else depends on. Losing it costs only
// the time to embed again.
type Store struct {
	db *sql.DB

	mu        sync.Mutex
	gen       uint64
	loadedGen uint64
	loadedKey string
	byEntry   map[string][][]float32
}

const storeDDL = `
CREATE TABLE IF NOT EXISTS vectors (
  model_key TEXT NOT NULL,
  text_sha256 TEXT NOT NULL,
  vec BLOB NOT NULL,
  PRIMARY KEY (model_key, text_sha256)
);
CREATE TABLE IF NOT EXISTS entry_passages (
  model_key TEXT NOT NULL,
  entry_id TEXT NOT NULL,
  passage_no INTEGER NOT NULL,
  text_sha256 TEXT NOT NULL,
  PRIMARY KEY (model_key, entry_id, passage_no)
);
CREATE INDEX IF NOT EXISTS idx_entry_passages_hash ON entry_passages (model_key, text_sha256);
CREATE INDEX IF NOT EXISTS idx_entry_passages_entry ON entry_passages (entry_id);
CREATE TABLE IF NOT EXISTS entry_sources (
  model_key TEXT NOT NULL,
  entry_id TEXT NOT NULL,
  source_sha256 TEXT NOT NULL,
  PRIMARY KEY (model_key, entry_id)
);
`

// OpenStore opens (creating if needed) the cache at path. Its folder is
// private to the server (0700): vectors can be partly turned back into text.
func OpenStore(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create index dir: %w", err)
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)", path)
	d, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	d.SetMaxOpenConns(1)
	if _, err := d.Exec(storeDDL); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("create vector cache tables: %w", err)
	}
	_ = os.Chmod(path, 0o600)
	return &Store{db: d}, nil
}

// Close closes the cache.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) changed() {
	s.mu.Lock()
	s.gen++
	s.mu.Unlock()
}

// Sources returns entry id -> source text hash for modelKey.
func (s *Store) Sources(ctx context.Context, modelKey string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT entry_id, source_sha256 FROM entry_sources WHERE model_key = ?`, modelKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, sha string
		if err := rows.Scan(&id, &sha); err != nil {
			return nil, err
		}
		out[id] = sha
	}
	return out, rows.Err()
}

// Missing returns the hashes in want that have no vector for modelKey.
func (s *Store) Missing(ctx context.Context, modelKey string, want []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, h := range want {
		if seen[h] {
			continue
		}
		seen[h] = true
		var one int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM vectors WHERE model_key = ? AND text_sha256 = ?`, modelKey, h).Scan(&one)
		if err == sql.ErrNoRows {
			out = append(out, h)
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PutVectors stores new vectors (existing ones are kept).
func (s *Store) PutVectors(ctx context.Context, modelKey string, vecs map[string][]float32) error {
	if len(vecs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for h, v := range vecs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO vectors (model_key, text_sha256, vec) VALUES (?, ?, ?)`, modelKey, h, encodeVec(v)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PutEntry records an entry's passages and source hash, replacing what it had.
func (s *Store) PutEntry(ctx context.Context, modelKey, entryID, sourceSHA string, passageHashes []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM entry_passages WHERE model_key = ? AND entry_id = ?`, modelKey, entryID); err != nil {
		return err
	}
	for i, h := range passageHashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO entry_passages (model_key, entry_id, passage_no, text_sha256) VALUES (?, ?, ?, ?)`, modelKey, entryID, i, h); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO entry_sources (model_key, entry_id, source_sha256) VALUES (?, ?, ?)
		ON CONFLICT (model_key, entry_id) DO UPDATE SET source_sha256 = excluded.source_sha256`, modelKey, entryID, sourceSHA); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.changed()
	return nil
}

// Forget removes entries' passages and sources under every model, then any
// vector no passage points at.
func (s *Store) Forget(ctx context.Context, entryIDs []string) error {
	if len(entryIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range entryIDs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM entry_passages WHERE entry_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM entry_sources WHERE entry_id = ?`, id); err != nil {
			return err
		}
	}
	if _, err := gcTx(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.changed()
	return nil
}

// Prune keeps only modelKey's rows for the entries in keep, and the vectors
// those rows point at. It bumps the cache generation only when rows are deleted.
func (s *Store) Prune(ctx context.Context, modelKey string, keep map[string]bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	changed := false
	for _, tbl := range []string{"entry_passages", "entry_sources", "vectors"} {
		res, err := tx.ExecContext(ctx, `DELETE FROM `+tbl+` WHERE model_key <> ?`, modelKey)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			changed = true
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT entry_id FROM entry_sources WHERE model_key = ?
		UNION SELECT entry_id FROM entry_passages WHERE model_key = ?`, modelKey, modelKey)
	if err != nil {
		return err
	}
	var drop []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		if !keep[id] {
			drop = append(drop, id)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range drop {
		if _, err := tx.ExecContext(ctx, `DELETE FROM entry_passages WHERE entry_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM entry_sources WHERE entry_id = ?`, id); err != nil {
			return err
		}
		changed = true
	}
	gcDel, err := gcTx(ctx, tx)
	if err != nil {
		return err
	}
	if gcDel > 0 {
		changed = true
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if changed {
		s.changed()
	}
	return nil
}

func gcTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM vectors WHERE NOT EXISTS (
		SELECT 1 FROM entry_passages p WHERE p.model_key = vectors.model_key AND p.text_sha256 = vectors.text_sha256)`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// EntryVectors returns entry id -> its passage vectors for modelKey. The map
// is cached until the store changes; callers must not modify it.
func (s *Store) EntryVectors(ctx context.Context, modelKey string) (map[string][][]float32, error) {
	s.mu.Lock()
	if s.byEntry != nil && s.loadedGen == s.gen && s.loadedKey == modelKey {
		m := s.byEntry
		s.mu.Unlock()
		return m, nil
	}
	gen := s.gen
	s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx, `SELECT p.entry_id, v.vec FROM entry_passages p
		JOIN vectors v ON v.model_key = p.model_key AND v.text_sha256 = p.text_sha256
		WHERE p.model_key = ? ORDER BY p.entry_id, p.passage_no`, modelKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][][]float32{}
	for rows.Next() {
		var id string
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			return nil, err
		}
		if v := decodeVec(blob); v != nil {
			out[id] = append(out[id], v)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.gen == gen {
		s.byEntry, s.loadedGen, s.loadedKey = out, gen, modelKey
	}
	s.mu.Unlock()
	return out, nil
}

func encodeVec(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

func decodeVec(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}
