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

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/jobs"
	"github.com/homebrew-gh/timestamp/internal/world"
)

type worldJobPayload struct {
	ArchiveID string `json:"archive_id"`
	Slug      string `json:"slug"`
	UTCDate   string `json:"utc_date"`
}

// worldBackfillDays is how far back the scheduler fills in days it missed
// while the server was off (PHASE4_PROPOSALS.md P4-2): Citadel Wire's feed
// holds about two weeks, and staging keeps 14 days.
const worldBackfillDays = 14

// RunSchedulerOnce executes one scheduler pass at the server clock (SCHEMA.md §10.8, §10.9).
// It queues world_capture for each of the last worldBackfillDays finished days in the
// server's time zone (yesterday and the 13 before it) that has no job yet in any status.
func (s *Server) RunSchedulerOnce(ctx context.Context) error {
	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	y, m, d := now.In(s.location()).Date()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for back := worldBackfillDays; back >= 1; back-- {
		// Calendar arithmetic at noon UTC, so no daylight-saving change moves the day.
		day := time.Date(y, m, d-back, 12, 0, 0, 0, time.UTC).Format("2006-01-02")
		dedupeKey := "world_capture:" + day
		var cnt int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE dedupe_key = ?`, dedupeKey).Scan(&cnt); err != nil {
			return err
		}
		if cnt > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
			 VALUES (?, 'world_capture', ?, ?, 'queued', 0, 5, ?, ?)
			 ON CONFLICT DO NOTHING`,
			uuid.NewString(), dedupeKey, fmt.Sprintf(`{"utc_date":%q}`, day), nowStr, nowStr,
		); err != nil {
			return err
		}
	}
	cleanupKey := "cleanup:" + now.Format("2006-01-02T15")
	var cleanupCnt int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE dedupe_key = ?`, cleanupKey).Scan(&cleanupCnt); err != nil {
		return err
	}
	if cleanupCnt == 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
			 VALUES (?, 'cleanup', ?, '{}', 'queued', 0, 3, ?, ?)
			 ON CONFLICT DO NOTHING`,
			uuid.NewString(), cleanupKey, nowStr, nowStr,
		); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.announceUnlocks(ctx, nowStr)
}

// announceUnlocks gives a fresh change number to every undeleted entry whose
// unlock time passed since the last pass, so the sync feed delivers it to
// people who synced while it was locked (SCHEMA §12.2).
func (s *Server) announceUnlocks(ctx context.Context, nowStr string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var since string
	err = tx.QueryRowContext(ctx, `SELECT value FROM server_meta WHERE key = 'unlocks_announced_utc'`).Scan(&since)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		rows, err := tx.QueryContext(ctx,
			`SELECT id FROM entries WHERE deleted_utc IS NULL AND unlock_at_utc IS NOT NULL
			    AND unlock_at_utc > ? AND unlock_at_utc <= ? ORDER BY unlock_at_utc, id`, since, nowStr)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range ids {
			if err := archive.BumpEntryChangeTx(ctx, tx, id); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO server_meta (key, value) VALUES ('unlocks_announced_utc', ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, nowStr); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) handleJobWorldCapture(ctx context.Context, j jobs.Job) error {
	var p worldJobPayload
	if j.PayloadJSON != "" {
		_ = json.Unmarshal([]byte(j.PayloadJSON), &p)
	}
	loc := s.location()
	if p.UTCDate == "" {
		p.UTCDate = s.now().In(loc).Format("2006-01-02")
	}
	utcDate := p.UTCDate
	ctx = world.WithLocation(ctx, loc)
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

		var entryCnt int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM entries WHERE archive_id = ? AND deleted_utc IS NULL AND date_start <= ? AND date_end >= ?`,
			ta.id, utcDate, utcDate,
		).Scan(&entryCnt); err != nil {
			return jobs.Transient(err)
		}
		if entryCnt > 0 {
			if err := s.commitWorldDayForArchive(ctx, j.ID, ta.id, ta.slug, yearStr, utcDate, loc.String(), collected, false); err != nil {
				return err
			}
			continue
		}
		if err := s.stageWorldDay(ta.id, utcDate, loc.String(), collected); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) stageWorldDay(archiveID, utcDate, tz string, newItems []archive.WorldItemManifest) error {
	defer s.locker.Lock("world_stage:" + archiveID + ":" + utcDate)()
	stageAbs, err := archive.SafeJoinInside(s.cfg.StagingWorldDir(), filepath.Join(utcDate, archiveID+".json"))
	if err != nil {
		return jobs.Permanent(err)
	}
	var curDay archive.WorldDayFile
	if prevRaw, err := os.ReadFile(stageAbs); err == nil {
		_ = archive.DecodeJSONUseNumber(prevRaw, &curDay)
	}
	merged := mergeWorldItems(curDay.Items, newItems)
	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	dayFile := archive.WorldDayFile{
		UTCDate:    utcDate,
		Timezone:   worldDayZone(prevExists(stageAbs), curDay.Timezone, tz),
		UpdatedUTC: nowStr,
		Items:      merged,
	}
	dayBytes, err := archive.MarshalCanonical(dayFile)
	if err != nil {
		return jobs.Permanent(err)
	}
	if err := os.MkdirAll(filepath.Dir(stageAbs), 0o755); err != nil {
		return jobs.Transient(err)
	}
	if err := archive.WriteFileAtomic(stageAbs, dayBytes, 0o644); err != nil {
		return jobs.Transient(err)
	}
	_ = os.Chtimes(stageAbs, now, now)
	return nil
}

func (s *Server) handleJobWorldPromote(ctx context.Context, j jobs.Job) error {
	var p worldJobPayload
	if j.PayloadJSON != "" {
		if err := json.Unmarshal([]byte(j.PayloadJSON), &p); err != nil {
			return jobs.Permanent(fmt.Errorf("invalid world_promote payload: %w", err))
		}
	}
	if p.ArchiveID == "" || p.UTCDate == "" {
		return jobs.Permanent(errors.New("world_promote payload missing archive_id or utc_date"))
	}
	tDate, err := time.Parse("2006-01-02", p.UTCDate)
	if err != nil {
		return jobs.Permanent(fmt.Errorf("invalid world utc_date %q", p.UTCDate))
	}
	yearStr := tDate.Format("2006")

	slug := p.Slug
	if slug == "" {
		err := s.db.QueryRowContext(ctx, `SELECT slug FROM archives WHERE id = ?`, p.ArchiveID).Scan(&slug)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return jobs.Transient(err)
		}
	}

	// Strict lock order: world_stage -> LockArchive -> SQLite tx.
	defer s.locker.Lock("world_stage:" + p.ArchiveID + ":" + p.UTCDate)()
	stageAbs, err := archive.SafeJoinInside(s.cfg.StagingWorldDir(), filepath.Join(p.UTCDate, p.ArchiveID+".json"))
	if err != nil {
		return jobs.Permanent(err)
	}
	raw, err := os.ReadFile(stageAbs)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return jobs.Transient(err)
	}
	var dayFile archive.WorldDayFile
	if err := archive.DecodeJSONUseNumber(raw, &dayFile); err != nil {
		return jobs.Permanent(fmt.Errorf("corrupt staged world file %s: %w", stageAbs, err))
	}
	if len(dayFile.Items) > 0 {
		if err := s.commitWorldDayForArchive(ctx, j.ID, p.ArchiveID, slug, yearStr, p.UTCDate, dayFile.Timezone, dayFile.Items, true); err != nil {
			return err
		}
	}
	_ = os.Remove(stageAbs)
	_ = os.Remove(filepath.Dir(stageAbs))
	return nil
}

// enqueueWorldPromoteForEntryInTx queues world_promote jobs for any staged world files
// whose UTC date falls inside the entry's date_about range (SCHEMA.md §10.9).
func (s *Server) enqueueWorldPromoteForEntryInTx(
	ctx context.Context,
	tx *sql.Tx,
	archiveID, slug string,
	m archive.EntryManifest,
	st archive.EntryState,
	now time.Time,
) error {
	if st.DeletedUTC != nil || (m.Encryption != nil && m.Encryption.Mode != "" && m.Encryption.Mode != "none") {
		return nil
	}
	dateStart := strings.TrimSpace(m.Times.DateAbout.DateStart)
	dateEnd := strings.TrimSpace(m.Times.DateAbout.DateEnd)
	dateSort := strings.TrimSpace(m.Times.DateAbout.DateSort)
	if dateStart == "" {
		dateStart = dateSort
	}
	if dateEnd == "" {
		dateEnd = dateSort
	}
	if dateStart == "" || dateEnd == "" || dateStart > dateEnd {
		return nil
	}
	stageRoot := s.cfg.StagingWorldDir()
	dateDirs, err := os.ReadDir(stageRoot)
	if err != nil {
		return nil
	}
	nowStr := now.UTC().Format(time.RFC3339)
	for _, de := range dateDirs {
		if !de.IsDir() {
			continue
		}
		d := de.Name()
		if _, pErr := time.Parse("2006-01-02", d); pErr != nil {
			continue
		}
		if d < dateStart || d > dateEnd {
			continue
		}
		stageAbs, jErr := archive.SafeJoinInside(stageRoot, filepath.Join(d, archiveID+".json"))
		if jErr != nil {
			continue
		}
		fi, sErr := os.Stat(stageAbs)
		if sErr != nil || fi.IsDir() {
			continue
		}
		payload := fmt.Sprintf(`{"archive_id":%q,"slug":%q,"utc_date":%q}`, archiveID, slug, d)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
			 VALUES (?, 'world_promote', ?, ?, 'queued', 0, 5, ?, ?)
			 ON CONFLICT DO NOTHING`,
			uuid.NewString(), "world_promote:"+archiveID+":"+d, payload, nowStr, nowStr,
		); err != nil {
			return fmt.Errorf("enqueue world_promote (%s/%s): %w", archiveID, d, err)
		}
	}
	return nil
}

func mergeWorldItems(existing, incoming []archive.WorldItemManifest) []archive.WorldItemManifest {
	byID := make(map[string]archive.WorldItemManifest, len(existing)+len(incoming))
	for _, it := range existing {
		if it.ID != "" {
			byID[it.ID] = it
		}
	}
	for _, it := range incoming {
		if it.ID != "" {
			byID[it.ID] = it
		}
	}
	merged := make([]archive.WorldItemManifest, 0, len(byID))
	for _, it := range byID {
		merged = append(merged, it)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].ID < merged[j].ID })
	return merged
}

func (s *Server) commitWorldDayForArchive(
	ctx context.Context,
	jobID, archiveID, slug, yearStr, utcDate, tz string,
	newItems []archive.WorldItemManifest,
	finishJob bool,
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

	merged := mergeWorldItems(curDay.Items, newItems)

	nowStr := s.now().UTC().Format(time.RFC3339)
	dayFile := archive.WorldDayFile{
		UTCDate:    utcDate,
		Timezone:   worldDayZone(hadPrev, curDay.Timezone, tz),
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

	if finishJob && jobID != "" {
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

// worldDayZone is the zone a world day file names. A file that already exists
// keeps what it said (none = a UTC day); a new one names the zone it was taken
// in, leaving UTC unnamed as before (PHASE4_PROPOSALS.md P4-1).
func worldDayZone(existed bool, existing, tz string) string {
	if existed {
		return existing
	}
	if tz == "UTC" {
		return ""
	}
	return tz
}

func prevExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
