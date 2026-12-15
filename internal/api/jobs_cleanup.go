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
		if dRows.Scan(&rawJSON) == nil && rawJSON != "" {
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
		if uRows.Scan(&r.id, &r.relpath) == nil {
			expired = append(expired, r)
		}
	}
	_ = uRows.Close()

	for _, er := range expired {
		if protected[er.id] {
			continue
		}
		unlock := s.locker.Lock("upload:" + er.id)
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
		if qErr == nil {
			for allRows.Next() {
				var id string
				if allRows.Scan(&id) == nil {
					existing[id] = true
				}
			}
			_ = allRows.Close()
		}
		for _, de := range entries {
			if de.IsDir() || existing[de.Name()] || protected[de.Name()] {
				continue
			}
			info, err := de.Info()
			if err != nil {
				continue
			}
			if now.Sub(info.ModTime().UTC()) >= uploadTTL {
				_ = os.Remove(filepath.Join(stagingDir, de.Name()))
			}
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
				info, iErr := f.Info()
				if iErr != nil {
					continue
				}
				if now.Sub(info.ModTime().UTC()) >= worldStagingTTL {
					_ = os.Remove(filepath.Join(dayDir, f.Name()))
				}
			}
			if rem, rErr := os.ReadDir(dayDir); rErr == nil && len(rem) == 0 {
				_ = os.Remove(dayDir)
			}
		}
	}
	return nil
}

var _ sql.NullString
