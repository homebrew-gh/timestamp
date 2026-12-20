package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/jobs"
)

const worldStagingTTL = 14 * 24 * time.Hour

func (s *Server) isUploadReferencedByDraft(ctx context.Context, uploadID string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT upload_ids_json FROM drafts`)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var rawJSON string
		if err := rows.Scan(&rawJSON); err != nil {
			return false, err
		}
		if rawJSON == "" {
			continue
		}
		var ids []string
		if json.Unmarshal([]byte(rawJSON), &ids) == nil {
			for _, id := range ids {
				if strings.TrimSpace(id) == uploadID {
					return true, nil
				}
			}
		}
	}
	return false, rows.Err()
}

// handleJobCleanup removes expired ('uploading'/'complete') uploads unless referenced in
// any draft's upload_ids_json, plus orphan upload staging files >24h old with no uploads row
// (SCHEMA.md §10.3), and staged world files >= 14 days old (SCHEMA.md §10.9).
func (s *Server) handleJobCleanup(ctx context.Context, _ jobs.Job) error {
	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)

	protected := map[string]bool{}
	dRows, err := s.db.QueryContext(ctx, `SELECT upload_ids_json FROM drafts`)
	if err != nil {
		return jobs.Transient(err)
	}
	for dRows.Next() {
		var rawJSON string
		if err := dRows.Scan(&rawJSON); err != nil {
			_ = dRows.Close()
			return jobs.Transient(err)
		}
		if rawJSON != "" {
			var ids []string
			if json.Unmarshal([]byte(rawJSON), &ids) == nil {
				for _, id := range ids {
					if trimmed := strings.TrimSpace(id); trimmed != "" {
						protected[trimmed] = true
					}
				}
			}
		}
	}
	if err := dRows.Err(); err != nil {
		_ = dRows.Close()
		return jobs.Transient(err)
	}
	_ = dRows.Close()

	type expRow struct {
		id, relpath string
	}
	var expired []expRow
	uRows, err := s.db.QueryContext(ctx,
		`SELECT id, relpath FROM uploads WHERE status IN ('uploading', 'complete') AND expires_utc <= ?`,
		nowStr,
	)
	if err != nil {
		return jobs.Transient(err)
	}
	for uRows.Next() {
		var r expRow
		if err := uRows.Scan(&r.id, &r.relpath); err != nil {
			_ = uRows.Close()
			return jobs.Transient(err)
		}
		expired = append(expired, r)
	}
	if err := uRows.Err(); err != nil {
		_ = uRows.Close()
		return jobs.Transient(err)
	}
	_ = uRows.Close()

	for _, er := range expired {
		if protected[er.id] {
			continue
		}
		unlock := s.locker.Lock("upload:" + er.id)
		ref, refErr := s.isUploadReferencedByDraft(ctx, er.id)
		if refErr != nil {
			unlock()
			return jobs.Transient(refErr)
		}
		if ref {
			unlock()
			continue
		}
		res, delErr := s.db.ExecContext(ctx,
			`DELETE FROM uploads WHERE id = ? AND status IN ('uploading', 'complete') AND expires_utc <= ?`,
			er.id, nowStr,
		)
		if delErr == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				if abs, jErr := archive.SafeJoinInside(s.cfg.DataDir, filepath.FromSlash(er.relpath)); jErr == nil {
					_ = os.Remove(abs)
				}
			}
		}
		unlock()
	}

	// Clean up orphan files in staging/uploads older than 24h with no DB row.
	stagingDir := s.cfg.StagingUploadsDir()
	if entries, err := os.ReadDir(stagingDir); err == nil {
		existing := map[string]bool{}
		allRows, qErr := s.db.QueryContext(ctx, `SELECT id FROM uploads`)
		if qErr != nil {
			return jobs.Transient(qErr)
		}
		for allRows.Next() {
			var id string
			if err := allRows.Scan(&id); err != nil {
				_ = allRows.Close()
				return jobs.Transient(err)
			}
			existing[id] = true
		}
		if err := allRows.Err(); err != nil {
			_ = allRows.Close()
			return jobs.Transient(err)
		}
		_ = allRows.Close()
		for _, de := range entries {
			if de.IsDir() || existing[de.Name()] || protected[de.Name()] {
				continue
			}
			info, err := de.Info()
			if err != nil {
				continue
			}
			if now.Sub(info.ModTime().UTC()) < uploadTTL {
				continue
			}
			unlock := s.locker.Lock("upload:" + de.Name())
			var cnt int
			if qErr := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM uploads WHERE id = ?`, de.Name()).Scan(&cnt); qErr != nil {
				unlock()
				return jobs.Transient(qErr)
			}
			if cnt > 0 {
				unlock()
				continue
			}
			ref, refErr := s.isUploadReferencedByDraft(ctx, de.Name())
			if refErr != nil {
				unlock()
				return jobs.Transient(refErr)
			}
			if !ref {
				fp := filepath.Join(stagingDir, de.Name())
				if fi, sErr := os.Stat(fp); sErr == nil && !fi.IsDir() && now.Sub(fi.ModTime().UTC()) >= uploadTTL {
					_ = os.Remove(fp)
				}
			}
			unlock()
		}
	}

	// Clean up staged world day files older than 14 days (SCHEMA.md §10.9).
	worldStageDir := s.cfg.StagingWorldDir()
	if dateDirs, err := os.ReadDir(worldStageDir); err == nil {
		for _, dd := range dateDirs {
			if !dd.IsDir() {
				continue
			}
			dayDir := filepath.Join(worldStageDir, dd.Name())
			files, rErr := os.ReadDir(dayDir)
			if rErr != nil {
				continue
			}
			for _, f := range files {
				if f.IsDir() {
					continue
				}
				fp := filepath.Join(dayDir, f.Name())
				archiveID := strings.TrimSuffix(f.Name(), ".json")
				unlock := s.locker.Lock("world_stage:" + archiveID + ":" + dd.Name())
				if fi, iErr := os.Stat(fp); iErr == nil && !fi.IsDir() && now.Sub(fi.ModTime().UTC()) >= worldStagingTTL {
					_ = os.Remove(fp)
				}
				unlock()
			}
			if rem, rErr := os.ReadDir(dayDir); rErr == nil && len(rem) == 0 {
				_ = os.Remove(dayDir)
			}
		}
	}
	return nil
}

var _ sql.NullString
