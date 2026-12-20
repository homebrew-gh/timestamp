package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/jobs"
	"github.com/homebrew-gh/timestamp/internal/media"
)

func (s *Server) registerJobHandlers() {
	s.worker.Register("ffmpeg_proxy", s.handleJobFFmpegProxy)
	s.worker.Register("thumb", s.handleJobThumb)
	s.worker.Register("whisper", s.handleJobWhisper)
	s.worker.Register("notify", s.handleJobNotify)
	s.worker.Register("ots_stamp", s.handleJobOTSStamp)
	s.worker.Register("ots_upgrade", s.handleJobOTSUpgrade)
	s.worker.Register("world_capture", s.handleJobWorldCapture)
	s.worker.Register("world_promote", s.handleJobWorldPromote)
	s.worker.Register("cleanup", s.handleJobCleanup)
}

// RunJobsUntilIdle runs eligible queued/expired jobs until idle (SCHEMA.md §10.8 test seam).
func (s *Server) RunJobsUntilIdle(ctx context.Context) error {
	s.worker.SetNowForTest(s.now)
	return s.worker.RunUntilIdle(ctx)
}

// StartWorker runs the scheduler (startup + every minute) and background job worker loop
// until ctx is cancelled (cmd/timestamp serve only).
func (s *Server) StartWorker(ctx context.Context) {
	s.bgWg.Add(2)
	go func() {
		defer s.bgWg.Done()
		if err := s.RunSchedulerOnce(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "startup scheduler error: %v\n", err)
		}
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.RunSchedulerOnce(ctx); err != nil {
					fmt.Fprintf(os.Stderr, "scheduler error: %v\n", err)
				}
			}
		}
	}()
	go func() {
		defer s.bgWg.Done()
		s.worker.RunLoop(ctx, 2*time.Second)
	}()
	s.StartEmbedder(ctx) // search by meaning (SCHEMA §11.10); idle when off
}

type mediaJobPayload struct {
	EntryID string `json:"entry_id"`
	MediaID string `json:"media_id"`
}

type loadedJobMedia struct {
	archiveSlug string
	entryRel    string
	entryDir    string
	origRel     string
	mime        string
	mediaKind   string
	videoRel    string // whisper: the video whose sound must be extracted first (SCHEMA §11.7)
	deleted     bool
	encrypted   bool
	readOnly    bool
}

func (s *Server) lookupJobMedia(ctx context.Context, entryID, mediaID string) (*loadedJobMedia, bool, error) {
	var (
		archiveSlug, entryRel, encMode, origin, mimeType string
		delUTC, origRel                                  sql.NullString
		readOnly                                         int
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT a.slug, e.manifest_relpath, e.encryption_mode, e.deleted_utc, e.read_only,
		        m.origin, m.mime, m.original_relpath
		   FROM entries e
		   JOIN archives a ON a.id = e.archive_id
		   JOIN media_assets m ON m.entry_id = e.id
		  WHERE e.id = ? AND m.id = ?`,
		entryID, mediaID,
	).Scan(&archiveSlug, &entryRel, &encMode, &delUTC, &readOnly, &origin, &mimeType, &origRel)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if delUTC.Valid || encMode != "none" || readOnly != 0 || origin != "local" || !origRel.Valid || strings.TrimSpace(origRel.String) == "" {
		return &loadedJobMedia{
			archiveSlug: archiveSlug,
			entryRel:    entryRel,
			deleted:     delUTC.Valid,
			encrypted:   encMode != "none",
			readOnly:    readOnly != 0,
		}, false, nil
	}
	entryManifestAbs, err := archive.SafeJoinInside(filepath.Join(s.cfg.DataDir, "archives", archiveSlug), filepath.FromSlash(entryRel))
	if err != nil {
		return nil, false, nil
	}
	entryDir := filepath.Dir(entryManifestAbs)
	mk := classifyJobMediaKind(mimeType, origRel.String)
	return &loadedJobMedia{
		archiveSlug: archiveSlug,
		entryRel:    entryRel,
		entryDir:    entryDir,
		origRel:     origRel.String,
		mime:        mimeType,
		mediaKind:   mk,
	}, true, nil
}

func classifyJobMediaKind(mime, rel string) string {
	low := strings.ToLower(strings.TrimSpace(mime))
	switch {
	case strings.HasPrefix(low, "video/"):
		return "video"
	case strings.HasPrefix(low, "audio/"):
		return "audio"
	case strings.HasPrefix(low, "image/"):
		return "image"
	}
	switch media.CleanExtension(rel) {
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

func (s *Server) handleJobFFmpegProxy(ctx context.Context, j jobs.Job) error {
	var p mediaJobPayload
	if err := json.Unmarshal([]byte(j.PayloadJSON), &p); err != nil || p.EntryID == "" || p.MediaID == "" {
		return jobs.Permanent(errors.New("invalid ffmpeg_proxy payload"))
	}

	lm, ok, err := s.lookupJobMedia(ctx, p.EntryID, p.MediaID)
	if err != nil {
		return jobs.Transient(err)
	}
	if !ok || (lm.mediaKind != "video" && lm.mediaKind != "audio") {
		return nil
	}

	// Verify magic-byte agreement before handing anything to ffmpeg (§10.2 / §10.6).
	origAbs, err := archive.SafeJoinInside(lm.entryDir, filepath.FromSlash(lm.origRel))
	if err != nil {
		return jobs.Permanent(err)
	}
	detected, err := media.DetectFile(origAbs)
	if err != nil {
		return jobs.Permanent(err)
	}
	if _, match := media.MatchesExtension(lm.origRel, detected); !match {
		return jobs.Permanent(fmt.Errorf("hostile or mismatched media input %q (%s)", lm.origRel, detected))
	}

	probeRes, pErr := media.Probe(ctx, lm.entryDir, lm.origRel)
	if pErr != nil {
		return jobs.Permanent(pErr)
	}

	proxyName := "proxy.mp4"
	if lm.mediaKind == "audio" {
		proxyName = "proxy.opus"
	}
	stagingRoot := filepath.Join(s.cfg.DataDir, "staging")
	if err := os.MkdirAll(stagingRoot, 0o700); err != nil {
		return jobs.Transient(err)
	}
	tmpDir, err := os.MkdirTemp(stagingRoot, "ts-proxy-*")
	if err != nil {
		return jobs.Transient(err)
	}
	defer os.RemoveAll(tmpDir)
	tmpOut := filepath.Join(tmpDir, proxyName)
	if err := media.TranscodeProxy(ctx, lm.entryDir, lm.origRel, lm.mediaKind, tmpOut); err != nil {
		return jobs.Permanent(err)
	}
	if err := media.VerifyNonEmptyFile(tmpOut); err != nil {
		return jobs.Permanent(err)
	}

	rel := filepath.ToSlash(filepath.Join("media", p.MediaID, proxyName))
	return s.commitDerivedMediaSources(ctx, j.ID, p.EntryID, p.MediaID, lm, &probeRes, nil, map[string]string{
		rel: tmpOut,
	}, func(st *archive.EntryState) {
		ms := st.Media[p.MediaID]
		ms.ProxyRelpath = &rel
		applyProbeToState(&ms, &probeRes)
		st.Media[p.MediaID] = ms
	})
}

func (s *Server) handleJobThumb(ctx context.Context, j jobs.Job) error {
	var p mediaJobPayload
	if err := json.Unmarshal([]byte(j.PayloadJSON), &p); err != nil || p.EntryID == "" || p.MediaID == "" {
		return jobs.Permanent(errors.New("invalid thumb payload"))
	}

	lm, ok, err := s.lookupJobMedia(ctx, p.EntryID, p.MediaID)
	if err != nil {
		return jobs.Transient(err)
	}
	if !ok || (lm.mediaKind != "image" && lm.mediaKind != "video") {
		return nil
	}

	origAbs, err := archive.SafeJoinInside(lm.entryDir, filepath.FromSlash(lm.origRel))
	if err != nil {
		return jobs.Permanent(err)
	}
	detected, err := media.DetectFile(origAbs)
	if err != nil {
		return jobs.Permanent(err)
	}
	if _, match := media.MatchesExtension(lm.origRel, detected); !match {
		return jobs.Permanent(fmt.Errorf("hostile or mismatched media input %q (%s)", lm.origRel, detected))
	}

	probeRes, pErr := media.Probe(ctx, lm.entryDir, lm.origRel)
	if pErr != nil && lm.mediaKind == "video" {
		return jobs.Permanent(pErr)
	}

	tmpDir, err := os.MkdirTemp("", "ts-thumb-*")
	if err != nil {
		return jobs.Transient(err)
	}
	defer os.RemoveAll(tmpDir)

	tmp400 := filepath.Join(tmpDir, "thumb_400.jpg")
	if err := media.GenerateThumbnail(ctx, lm.entryDir, lm.origRel, lm.mediaKind, 400, tmp400); err != nil {
		return jobs.Permanent(err)
	}
	b400, err := os.ReadFile(tmp400)
	if err != nil {
		return jobs.Transient(err)
	}

	tmp1080 := filepath.Join(tmpDir, "thumb_1080.jpg")
	if err := media.GenerateThumbnail(ctx, lm.entryDir, lm.origRel, lm.mediaKind, 1080, tmp1080); err != nil {
		return jobs.Permanent(err)
	}
	b1080, err := os.ReadFile(tmp1080)
	if err != nil {
		return jobs.Transient(err)
	}

	rel400 := filepath.ToSlash(filepath.Join("media", p.MediaID, "thumb_400.jpg"))
	rel1080 := filepath.ToSlash(filepath.Join("media", p.MediaID, "thumb_1080.jpg"))
	var probePtr *media.ProbeResult
	if pErr == nil {
		probePtr = &probeRes
	}
	return s.commitDerivedMedia(ctx, j.ID, p.EntryID, p.MediaID, lm, probePtr, map[string][]byte{
		rel400:  b400,
		rel1080: b1080,
	}, func(st *archive.EntryState) {
		ms := st.Media[p.MediaID]
		ms.Thumb400Relpath = &rel400
		ms.Thumb1080Relpath = &rel1080
		applyProbeToState(&ms, probePtr)
		st.Media[p.MediaID] = ms
	})
}

func applyProbeToState(ms *archive.MediaState, pr *media.ProbeResult) {
	if pr == nil || (pr.DurationSec == nil && pr.Width == nil && pr.Height == nil) {
		return
	}
	ms.Probe = &archive.MediaProbe{
		DurationSec: pr.DurationSec,
		Width:       pr.Width,
		Height:      pr.Height,
	}
}

func (s *Server) commitDerivedMedia(
	ctx context.Context,
	jobID, entryID, mediaID string,
	lm *loadedJobMedia,
	probe *media.ProbeResult,
	files map[string][]byte,
	mutateState func(*archive.EntryState),
) error {
	return s.commitDerivedMediaSources(ctx, jobID, entryID, mediaID, lm, probe, files, nil, mutateState)
}

func (s *Server) commitDerivedMediaSources(
	ctx context.Context,
	jobID, entryID, mediaID string,
	lm *loadedJobMedia,
	probe *media.ProbeResult,
	files map[string][]byte,
	filePaths map[string]string,
	mutateState func(*archive.EntryState),
) error {
	defer s.locker.Lock(entryID)()

	// Step 1: Re-check entry liveness and active lease inside EntryLocker before touching disk or state.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return jobs.Transient(err)
	}
	defer func() { _ = tx.Rollback() }()

	if !s.worker.VerifyLeaseTx(ctx, tx, jobID) {
		return jobs.ErrLeaseLost
	}
	var archiveSlug, entryRel, encMode string
	var delUTC sql.NullString
	var readOnly, mediaCnt int
	err = tx.QueryRowContext(ctx,
		`SELECT a.slug, e.manifest_relpath, e.encryption_mode, e.deleted_utc, e.read_only,
		        (SELECT COUNT(*) FROM media_assets m WHERE m.id = ? AND m.entry_id = e.id AND m.origin = 'local')
		   FROM entries e
		   JOIN archives a ON a.id = e.archive_id
		  WHERE e.id = ?`,
		mediaID, entryID,
	).Scan(&archiveSlug, &entryRel, &encMode, &delUTC, &readOnly, &mediaCnt)
	if err != nil || delUTC.Valid || encMode != "none" || readOnly != 0 || mediaCnt == 0 {
		// Entry vanished/deleted/encrypted/fail-closed while worker ran -> finish done without writing files.
		if fErr := s.worker.FinishFencedDoneTx(ctx, tx, jobID); fErr != nil {
			return fErr
		}
		return tx.Commit()
	}

	manifestAbs, jErr := archive.SafeJoinInside(filepath.Join(s.cfg.DataDir, "archives", archiveSlug), filepath.FromSlash(entryRel))
	if jErr != nil {
		return jobs.Permanent(jErr)
	}
	entryDir := filepath.Dir(manifestAbs)

	// Step 2: Snapshot prior entry.state.json for rollback if DB fenced update returns 0 rows.
	statePath := filepath.Join(entryDir, "entry.state.json")
	prevStateBytes, readErr := os.ReadFile(statePath)
	hadPrevState := readErr == nil

	var writtenFiles []string
	rollbackDisk := func() {
		for _, p := range writtenFiles {
			_ = os.Remove(p)
		}
		if hadPrevState {
			_ = archive.WriteFileAtomic(statePath, prevStateBytes, 0o644)
		} else {
			_ = os.Remove(statePath)
		}
	}

	for rel, content := range files {
		destAbs, jErr := archive.SafeJoinInside(entryDir, filepath.FromSlash(rel))
		if jErr != nil {
			rollbackDisk()
			return jobs.Permanent(jErr)
		}
		if err := os.MkdirAll(filepath.Dir(destAbs), 0o755); err != nil {
			rollbackDisk()
			return jobs.Transient(err)
		}
		if err := archive.WriteFileAtomic(destAbs, content, 0o644); err != nil {
			rollbackDisk()
			return jobs.Transient(err)
		}
		writtenFiles = append(writtenFiles, destAbs)
	}
	for rel, srcAbs := range filePaths {
		destAbs, jErr := archive.SafeJoinInside(entryDir, filepath.FromSlash(rel))
		if jErr != nil {
			rollbackDisk()
			return jobs.Permanent(jErr)
		}
		if err := os.MkdirAll(filepath.Dir(destAbs), 0o755); err != nil {
			rollbackDisk()
			return jobs.Transient(err)
		}
		if err := archive.CopyFileAtomic(srcAbs, destAbs, 0o644); err != nil {
			rollbackDisk()
			return jobs.Transient(err)
		}
		writtenFiles = append(writtenFiles, destAbs)
	}

	if err := archive.UpdateEntryStateAtomic(nil, entryDir, entryID, func(st *archive.EntryState) error {
		mutateState(st)
		return nil
	}); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}

	// Reload resulting state to sync exact columns into media_assets.
	var st archive.EntryState
	if raw, rErr := os.ReadFile(statePath); rErr == nil {
		_ = archive.DecodeJSONUseNumber(raw, &st)
	}
	mst := st.Media[mediaID]
	var dur *float64
	var w, h *int
	if mst.Probe != nil {
		dur, w, h = mst.Probe.DurationSec, mst.Probe.Width, mst.Probe.Height
	} else if probe != nil {
		dur, w, h = probe.DurationSec, probe.Width, probe.Height
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE media_assets
		    SET proxy_relpath = COALESCE(?, proxy_relpath),
		        thumb_400_relpath = COALESCE(?, thumb_400_relpath),
		        thumb_1080_relpath = COALESCE(?, thumb_1080_relpath),
		        duration_sec = COALESCE(?, duration_sec),
		        width = COALESCE(?, width),
		        height = COALESCE(?, height)
		  WHERE id = ? AND entry_id = ?`,
		mst.ProxyRelpath, mst.Thumb400Relpath, mst.Thumb1080Relpath, dur, w, h, mediaID, entryID,
	); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	if err := archive.BumpEntryChangeTx(ctx, tx, entryID); err != nil { // SCHEMA §12.2
		rollbackDisk()
		return jobs.Transient(err)
	}

	// Step 3: Fenced job completion check.
	if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
		rollbackDisk()
		return err
	}
	if err := tx.Commit(); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	return nil
}
