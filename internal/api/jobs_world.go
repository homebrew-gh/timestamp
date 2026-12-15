package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/jobs"
	"github.com/homebrew-gh/timestamp/internal/world"
)

type worldJobPayload struct {
	ArchiveID string `json:"archive_id"`
	Slug      string `json:"slug"`
	UTCDate   string `json:"utc_date"`
}

func (s *Server) handleJobWorldCapture(ctx context.Context, j jobs.Job) error {
	return s.runWorldCaptureOrPromote(ctx, j)
}

func (s *Server) handleJobWorldPromote(ctx context.Context, j jobs.Job) error {
	return s.runWorldCaptureOrPromote(ctx, j)
}

func (s *Server) runWorldCaptureOrPromote(ctx context.Context, j jobs.Job) error {
	var p worldJobPayload
	if j.PayloadJSON != "" {
		_ = json.Unmarshal([]byte(j.PayloadJSON), &p)
	}
	if p.UTCDate == "" {
		p.UTCDate = s.now().UTC().Format("2006-01-02")
	}
	utcDate := p.UTCDate
	tDate, err := time.Parse("2006-01-02", utcDate)
	if err != nil {
		return jobs.Permanent(fmt.Errorf("invalid world utc_date %q", utcDate))
	}
	yearStr := tDate.Format("2006")

	type targetArchive struct {
		id, slug string
		adapters []archive.WorldAdapterManifest
	}
	var targets []targetArchive

	q := `SELECT id, slug FROM archives WHERE world_context_enabled = 1`
	var qArgs []any
	if p.ArchiveID != "" {
		q += ` AND id = ?`
		qArgs = append(qArgs, p.ArchiveID)
	}
	archRows, err := s.db.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return jobs.Transient(err)
	}
	for archRows.Next() {
		var ta targetArchive
		if archRows.Scan(&ta.id, &ta.slug) == nil {
			targets = append(targets, ta)
		}
	}
	_ = archRows.Close()

	for i := range targets {
		wRows, qErr := s.db.QueryContext(ctx,
			`SELECT adapter, enabled, config_json FROM world_adapters WHERE archive_id = ? AND enabled = 1`,
			targets[i].id,
		)
		if qErr != nil {
			continue
		}
		for wRows.Next() {
			var name, cfgStr string
			var en int
			if wRows.Scan(&name, &en, &cfgStr) == nil && en == 1 {
				cfgMap := map[string]any{}
				_ = json.Unmarshal([]byte(cfgStr), &cfgMap)
				targets[i].adapters = append(targets[i].adapters, archive.WorldAdapterManifest{
					Adapter:    name,
					Enabled:    true,
					ConfigJSON: cfgMap,
				})
			}
		}
		_ = wRows.Close()
	}

	reg := world.Registry()
	for _, ta := range targets {
		var collected []archive.WorldItemManifest
		for _, wa := range ta.adapters {
			ad, ok := reg[wa.Adapter]
			if !ok {
				continue
			}
			client := s.OutboundClient(world.IsUserConfiguredAdapter(wa.Adapter))
			res := world.RunAdapterIsolated(ctx, ad, client, wa.ConfigJSON, utcDate, world.DefaultAdapterTimeout)
			if res.Err != nil {
				fmt.Fprintf(os.Stderr, "world adapter %s error for %s (%s): %v\n", wa.Adapter, ta.slug, utcDate, res.Err)
				continue
			}
			collected = append(collected, res.Items...)
		}
		if len(collected) == 0 {
			continue
		}
		if err := s.commitWorldDayForArchive(ctx, j.ID, ta.id, ta.slug, yearStr, utcDate, collected); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) commitWorldDayForArchive(
	ctx context.Context,
	jobID, archiveID, slug, yearStr, utcDate string,
	newItems []archive.WorldItemManifest,
) error {
	archDir := filepath.Join(s.cfg.DataDir, "archives", slug)
	defer s.locker.LockArchive(archDir)()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return jobs.Transient(err)
	}
	defer func() { _ = tx.Rollback() }()

	if jobID != "" && !s.worker.VerifyLeaseTx(ctx, tx, jobID) {
		return jobs.ErrLeaseLost
	}

	relpath := filepath.ToSlash(filepath.Join("world", yearStr, utcDate+".json"))
	destAbs, err := archive.SafeJoinInside(archDir, filepath.FromSlash(relpath))
	if err != nil {
		return jobs.Permanent(err)
	}

	var curDay archive.WorldDayFile
	var prevBytes []byte
	prevRaw, readErr := os.ReadFile(destAbs)
	hadPrev := readErr == nil
	if hadPrev {
		prevBytes = prevRaw
		_ = archive.DecodeJSONUseNumber(prevRaw, &curDay)
	}

	byID := make(map[string]archive.WorldItemManifest, len(curDay.Items)+len(newItems))
	for _, it := range curDay.Items {
		if it.ID != "" {
			byID[it.ID] = it
		}
	}
	for _, it := range newItems {
		if it.ID != "" {
			byID[it.ID] = it
		}
	}
	merged := make([]archive.WorldItemManifest, 0, len(byID))
	for _, it := range byID {
		merged = append(merged, it)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].ID < merged[j].ID })

	nowStr := s.now().UTC().Format(time.RFC3339)
	dayFile := archive.WorldDayFile{
		UTCDate:    utcDate,
		UpdatedUTC: nowStr,
		Items:      merged,
	}
	dayBytes, err := archive.MarshalCanonical(dayFile)
	if err != nil {
		return jobs.Permanent(err)
	}

	if err := os.MkdirAll(filepath.Dir(destAbs), 0o755); err != nil {
		return jobs.Transient(err)
	}
	rollbackDisk := func() {
		if hadPrev {
			_ = archive.WriteFileAtomic(destAbs, prevBytes, 0o644)
		} else {
			_ = os.Remove(destAbs)
		}
	}

	if err := archive.WriteFileAtomic(destAbs, dayBytes, 0o644); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(archive_id, utc_date) DO UPDATE SET
			snapshot_relpath = excluded.snapshot_relpath,
			updated_utc = excluded.updated_utc`,
		archiveID, utcDate, relpath, nowStr,
	); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM world_items WHERE archive_id = ? AND utc_date = ?`, archiveID, utcDate); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	var worldSB strings.Builder
	for _, item := range merged {
		var provJSON *string
		if item.Provenance != nil {
			if b, mErr := json.Marshal(item.Provenance); mErr == nil {
				sv := string(b)
				provJSON = &sv
			}
		}
		aiInt := 0
		if item.AIGenerated {
			aiInt = 1
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO world_items (id, archive_id, utc_date, item_time, adapter, edition, topic, headline, summary, ai_generated, source_name, source_url, archive_url, provenance_json)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			item.ID, archiveID, utcDate, item.ItemTime, item.Adapter, item.Edition,
			item.Topic, item.Headline, item.Summary, aiInt,
			item.SourceName, item.SourceURL, item.ArchiveURL, provJSON,
		); err != nil {
			rollbackDisk()
			return jobs.Transient(err)
		}
		worldSB.WriteString(item.Headline)
		worldSB.WriteByte(' ')
		if item.Summary != nil {
			worldSB.WriteString(*item.Summary)
			worldSB.WriteByte(' ')
		}
	}
	worldText := strings.TrimSpace(worldSB.String())
	if _, err := tx.ExecContext(ctx,
		`UPDATE entries_fts
		    SET world_text = ?
		  WHERE archive_id = ?
		    AND entry_id IN (SELECT id FROM entries WHERE archive_id = ? AND date_sort = ? AND encryption_mode = 'none' AND deleted_utc IS NULL)`,
		worldText, archiveID, archiveID, utcDate,
	); err != nil && !errors.Is(err, sql.ErrNoRows) {
		rollbackDisk()
		return jobs.Transient(err)
	}

	if jobID != "" {
		if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
			rollbackDisk()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	return nil
}
