package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

type jobSpec struct {
	kind      string
	dedupeKey string
	payload   map[string]any
}

func classifyMediaKind(mime, relpath string) string {
	lowMime := strings.ToLower(strings.TrimSpace(mime))
	switch {
	case strings.HasPrefix(lowMime, "video/"):
		return "video"
	case strings.HasPrefix(lowMime, "audio/"):
		return "audio"
	case strings.HasPrefix(lowMime, "image/"):
		return "image"
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(relpath), "."))
	switch ext {
	case "mp4", "mov", "webm":
		return "video"
	case "m4a", "mp3", "wav", "ogg", "opus", "flac":
		return "audio"
	case "jpg", "jpeg", "png", "webp", "heic":
		return "image"
	default:
		return ""
	}
}

// RequeueMissingJobs sweeps live, unencrypted, non-fail-closed entries and inserts
// queued jobs (ON CONFLICT DO NOTHING) for any missing derived output (SCHEMA.md §10.2).
// On normal startup (!isReindex), it skips dedupe_keys whose most recent job is 'failed'.
// After a reindex (isReindex=true), history is cleared so failed keys get one fresh set.
func RequeueMissingJobs(ctx context.Context, sqlDB *sql.DB, isReindex, otsEnabled bool) error {
	if sqlDB == nil {
		return nil
	}

	if isReindex {
		if _, err := sqlDB.ExecContext(ctx, `DELETE FROM jobs WHERE status IN ('done', 'failed')`); err != nil {
			// Continue cleanly if jobs table isn't populated or locked? Still return error.
			return fmt.Errorf("clear stale jobs on reindex: %w", err)
		}
	}

	rows, err := sqlDB.QueryContext(ctx,
		`SELECT e.id, e.manifest_sha256, e.ots_status,
		        m.id, m.origin, m.mime, COALESCE(m.original_relpath, ''),
		        m.proxy_relpath, m.thumb_400_relpath, m.thumb_1080_relpath, m.transcript_status
		   FROM entries e
		   LEFT JOIN media_assets m ON m.entry_id = e.id
		  WHERE e.deleted_utc IS NULL
		    AND e.encryption_mode = 'none'
		    AND e.read_only = 0`,
	)
	if err != nil {
		return fmt.Errorf("sweep eligible entries: %w", err)
	}

	var specs []jobSpec
	seen := map[string]bool{}
	addSpec := func(sp jobSpec) {
		if sp.dedupeKey != "" && seen[sp.dedupeKey] {
			return
		}
		if sp.dedupeKey != "" {
			seen[sp.dedupeKey] = true
		}
		specs = append(specs, sp)
	}

	for rows.Next() {
		var (
			entryID, manifestSHA, otsStatus               string
			mediaID, origin, mimeType, origRel            sql.NullString
			proxyRel, thumb400Rel, thumb1080Rel, trStatus sql.NullString
		)
		if err := rows.Scan(
			&entryID, &manifestSHA, &otsStatus,
			&mediaID, &origin, &mimeType, &origRel,
			&proxyRel, &thumb400Rel, &thumb1080Rel, &trStatus,
		); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan sweep row: %w", err)
		}

		if otsEnabled {
			switch otsStatus {
			case "none":
				addSpec(jobSpec{
					kind:      "ots_stamp",
					dedupeKey: "ots_stamp:" + entryID + ":" + manifestSHA,
					payload:   map[string]any{"entry_id": entryID, "manifest_sha256": manifestSHA},
				})
			case "pending":
				addSpec(jobSpec{
					kind:      "ots_upgrade",
					dedupeKey: "ots_upgrade:" + entryID + ":" + manifestSHA,
					payload:   map[string]any{"entry_id": entryID, "manifest_sha256": manifestSHA},
				})
			}
		}

		if !mediaID.Valid || mediaID.String == "" || origin.String != "local" || strings.TrimSpace(origRel.String) == "" {
			continue
		}
		mid := mediaID.String
		mk := classifyMediaKind(mimeType.String, origRel.String)
		if (mk == "video" || mk == "audio") && (!proxyRel.Valid || strings.TrimSpace(proxyRel.String) == "") {
			addSpec(jobSpec{
				kind:      "ffmpeg_proxy",
				dedupeKey: "proxy:" + entryID + ":" + mid,
				payload:   map[string]any{"entry_id": entryID, "media_id": mid},
			})
		}
		if (mk == "image" || mk == "video") && (!thumb400Rel.Valid || strings.TrimSpace(thumb400Rel.String) == "" || !thumb1080Rel.Valid || strings.TrimSpace(thumb1080Rel.String) == "") {
			addSpec(jobSpec{
				kind:      "thumb",
				dedupeKey: "thumb:" + entryID + ":" + mid,
				payload:   map[string]any{"entry_id": entryID, "media_id": mid},
			})
		}
		if trStatus.Valid && trStatus.String == "pending" {
			addSpec(jobSpec{
				kind:      "whisper",
				dedupeKey: "whisper:" + entryID + ":" + mid,
				payload:   map[string]any{"entry_id": entryID, "media_id": mid},
			})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	if len(specs) == 0 {
		return nil
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	for _, sp := range specs {
		if !isReindex && sp.dedupeKey != "" {
			var latestStatus string
			err := sqlDB.QueryRowContext(ctx,
				`SELECT status FROM jobs WHERE dedupe_key = ? ORDER BY created_utc DESC, rowid DESC LIMIT 1`,
				sp.dedupeKey,
			).Scan(&latestStatus)
			if err == nil && latestStatus == "failed" {
				continue
			}
		}
		payloadBytes, _ := json.Marshal(sp.payload)
		if _, err := sqlDB.ExecContext(ctx,
			`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
			 VALUES (?, ?, ?, ?, 'queued', 0, 5, ?, ?)
			 ON CONFLICT DO NOTHING`,
			uuid.NewString(), sp.kind, sp.dedupeKey, string(payloadBytes), nowStr, nowStr,
		); err != nil {
			return fmt.Errorf("enqueue %s (%s): %w", sp.kind, sp.dedupeKey, err)
		}
	}
	return nil
}

// EnqueueEntryJobsInTx inserts queued media/OTS jobs for a newly written or revised entry.
func EnqueueEntryJobsInTx(ctx context.Context, tx *sql.Tx, m EntryManifest, st EntryState, manifestSHA string, otsEnabled bool, now time.Time) error {
	if st.DeletedUTC != nil || (m.Encryption != nil && m.Encryption.Mode != "" && m.Encryption.Mode != "none") {
		return nil
	}
	var specs []jobSpec
	otsStatus := st.OTS.Status
	if otsStatus == "" {
		otsStatus = "none"
	}
	if otsEnabled {
		if otsStatus == "none" {
			specs = append(specs, jobSpec{
				kind:      "ots_stamp",
				dedupeKey: "ots_stamp:" + m.ID + ":" + manifestSHA,
				payload:   map[string]any{"entry_id": m.ID, "manifest_sha256": manifestSHA},
			})
		} else if otsStatus == "pending" {
			specs = append(specs, jobSpec{
				kind:      "ots_upgrade",
				dedupeKey: "ots_upgrade:" + m.ID + ":" + manifestSHA,
				payload:   map[string]any{"entry_id": m.ID, "manifest_sha256": manifestSHA},
			})
		}
	}
	for _, med := range m.Media {
		if med.Origin != "local" || med.OriginalRelpath == nil || strings.TrimSpace(*med.OriginalRelpath) == "" {
			continue
		}
		mst := st.Media[med.ID]
		mk := classifyMediaKind(med.Mime, *med.OriginalRelpath)
		if (mk == "video" || mk == "audio") && (mst.ProxyRelpath == nil || strings.TrimSpace(*mst.ProxyRelpath) == "") {
			specs = append(specs, jobSpec{
				kind:      "ffmpeg_proxy",
				dedupeKey: "proxy:" + m.ID + ":" + med.ID,
				payload:   map[string]any{"entry_id": m.ID, "media_id": med.ID},
			})
		}
		if (mk == "image" || mk == "video") && (mst.Thumb400Relpath == nil || strings.TrimSpace(*mst.Thumb400Relpath) == "" || mst.Thumb1080Relpath == nil || strings.TrimSpace(*mst.Thumb1080Relpath) == "") {
			specs = append(specs, jobSpec{
				kind:      "thumb",
				dedupeKey: "thumb:" + m.ID + ":" + med.ID,
				payload:   map[string]any{"entry_id": m.ID, "media_id": med.ID},
			})
		}
		if mst.Transcript.Status == "pending" {
			specs = append(specs, jobSpec{
				kind:      "whisper",
				dedupeKey: "whisper:" + m.ID + ":" + med.ID,
				payload:   map[string]any{"entry_id": m.ID, "media_id": med.ID},
			})
		}
	}
	nowStr := now.UTC().Format(time.RFC3339)
	for _, sp := range specs {
		payloadBytes, _ := json.Marshal(sp.payload)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
			 VALUES (?, ?, ?, ?, 'queued', 0, 5, ?, ?)
			 ON CONFLICT DO NOTHING`,
			uuid.NewString(), sp.kind, sp.dedupeKey, string(payloadBytes), nowStr, nowStr,
		); err != nil {
			return fmt.Errorf("enqueue entry job %s: %w", sp.dedupeKey, err)
		}
	}
	return nil
}
