package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/jobs"
	"github.com/homebrew-gh/timestamp/internal/media"
	"github.com/homebrew-gh/timestamp/internal/outbound"
)

// SetTranscription configures the whisper endpoint for tests (SCHEMA.md §10.8).
func (s *Server) SetTranscription(rawURL string, local, allowRemote bool) {
	s.seamMu.Lock()
	defer s.seamMu.Unlock()
	s.transcribeURL = strings.TrimSpace(rawURL)
	s.transcribeLocal = local
	s.allowRemoteTx = allowRemote
}

// SetTranscriptionModel sets TRANSCRIBE_MODEL for tests (SCHEMA.md §10.8, §11.1).
func (s *Server) SetTranscriptionModel(model string) {
	s.seamMu.Lock()
	defer s.seamMu.Unlock()
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		trimmed = config.DefaultTranscribeModel
	}
	s.transcribeModel = trimmed
}

// TranscribeEndpointIsLocal returns true only when localFlag is set or rawURL's host
// parses as a literal loopback IP (127.0.0.0/8 or ::1). "localhost" is remote (§10.5).
func (s *Server) TranscribeEndpointIsLocal(rawURL string, localFlag bool) bool {
	if localFlag {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return false
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

func (s *Server) currentTranscriptionConfig() (rawURL, model string, localFlag, allowRemote bool) {
	s.seamMu.RLock()
	defer s.seamMu.RUnlock()
	m := strings.TrimSpace(s.transcribeModel)
	if m == "" {
		m = config.DefaultTranscribeModel
	}
	return s.transcribeURL, m, s.transcribeLocal, s.allowRemoteTx
}

func (s *Server) handleJobWhisper(ctx context.Context, j jobs.Job) error {
	var p mediaJobPayload
	if err := json.Unmarshal([]byte(j.PayloadJSON), &p); err != nil || p.EntryID == "" || p.MediaID == "" {
		return jobs.Permanent(errors.New("invalid whisper payload"))
	}

	txURL, txModel, txLocal, allowRemote := s.currentTranscriptionConfig()
	endpointIsLocal := txURL != "" && s.TranscribeEndpointIsLocal(txURL, txLocal)

	// Stage 1: Re-evaluate §10.5 gate and read audio bytes under EntryLocker.Lock(entryID)
	// immediately before sending any outbound request.
	audioBytes, audioExt, lm, doneNoSend, err := s.prepareWhisperSend(ctx, j.ID, p.EntryID, p.MediaID, txURL, endpointIsLocal, allowRemote, nil)
	if err != nil {
		return err
	}
	if doneNoSend {
		return nil
	}
	if lm.videoRel != "" {
		// SCHEMA §11.7: a video sends only its sound. Extract it without the
		// entry's lock (it can take minutes), then check §10.5 again under the
		// lock immediately before sending.
		extracted, noSound, xErr := extractWhisperAudio(ctx, lm.entryDir, lm.videoRel)
		if xErr != nil {
			fmt.Fprintf(os.Stderr, "whisper audio extraction error (entry=%s media=%s): %v\n", p.EntryID, p.MediaID, xErr)
			return jobs.Transient(errors.New("transcription unavailable"))
		}
		if noSound {
			return s.finishWhisperNoSound(ctx, j.ID, p.EntryID, p.MediaID)
		}
		audioBytes, audioExt, lm, doneNoSend, err = s.prepareWhisperSend(ctx, j.ID, p.EntryID, p.MediaID, txURL, endpointIsLocal, allowRemote, extracted)
		if err != nil {
			return err
		}
		if doneNoSend {
			return nil
		}
	}

	// Stage 2: Outbound HTTP POST with generic filename audio.<ext> ONLY (no title/body/entry metadata).
	wordsJSON, vttStr, modelName, transcriptText, sendErr := s.sendToTranscriptionEndpoint(ctx, txURL, txModel, audioBytes, audioExt)
	if sendErr != nil {
		fmt.Fprintf(os.Stderr, "whisper transcription error (entry=%s media=%s): %v\n", p.EntryID, p.MediaID, sendErr)
		return jobs.Transient(errors.New("transcription unavailable"))
	}

	// Stage 3: Fenced commit under EntryLocker.
	wordsRel := filepath.ToSlash(filepath.Join("media", p.MediaID, "transcript.words.json"))
	vttRel := filepath.ToSlash(filepath.Join("media", p.MediaID, "captions.vtt"))

	defer s.locker.Lock(p.EntryID)()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return jobs.Transient(err)
	}
	defer func() { _ = tx.Rollback() }()

	if !s.worker.VerifyLeaseTx(ctx, tx, j.ID) {
		return jobs.ErrLeaseLost
	}

	// Re-check entry liveness and fresh directory under lock inside tx before committing transcript outputs.
	var archiveSlug, entryRel, encMode string
	var delUTC sql.NullString
	var readOnly, mediaCnt int
	err = tx.QueryRowContext(ctx,
		`SELECT a.slug, e.manifest_relpath, e.encryption_mode, e.deleted_utc, e.read_only,
		        (SELECT COUNT(*) FROM media_assets m WHERE m.id = ? AND m.entry_id = e.id AND m.origin = 'local')
		   FROM entries e
		   JOIN archives a ON a.id = e.archive_id
		  WHERE e.id = ?`,
		p.MediaID, p.EntryID,
	).Scan(&archiveSlug, &entryRel, &encMode, &delUTC, &readOnly, &mediaCnt)
	if err != nil || delUTC.Valid || readOnly != 0 || mediaCnt == 0 {
		if fErr := s.worker.FinishFencedDoneTx(ctx, tx, j.ID); fErr != nil {
			return fErr
		}
		return tx.Commit()
	}
	manifestAbs, jErr := archive.SafeJoinInside(filepath.Join(s.cfg.DataDir, "archives", archiveSlug), filepath.FromSlash(entryRel))
	if jErr != nil {
		return jobs.Permanent(jErr)
	}
	entryDir := filepath.Dir(manifestAbs)
	if encMode != "none" {
		return s.commitWhisperDecisionTx(ctx, tx, j.ID, p.EntryID, p.MediaID, entryDir, "skipped_encrypted")
	}

	entryRaw, err := os.ReadFile(manifestAbs)
	if err != nil {
		if fErr := s.worker.FinishFencedDoneTx(ctx, tx, j.ID); fErr != nil {
			return fErr
		}
		return tx.Commit()
	}
	parsed := archive.ParseEntryForIndex(entryRaw)
	if parsed.Case != archive.ParseCaseValid || parsed.ReadOnly {
		return s.commitWhisperDecisionTx(ctx, tx, j.ID, p.EntryID, p.MediaID, entryDir, "none")
	}
	var em archive.EntryManifest
	if archive.DecodeJSONUseNumber(entryRaw, &em) != nil {
		return s.commitWhisperDecisionTx(ctx, tx, j.ID, p.EntryID, p.MediaID, entryDir, "none")
	}
	if em.Encryption != nil && em.Encryption.Mode != "" && em.Encryption.Mode != "none" {
		return s.commitWhisperDecisionTx(ctx, tx, j.ID, p.EntryID, p.MediaID, entryDir, "skipped_encrypted")
	}

	statePath := filepath.Join(entryDir, "entry.state.json")
	prevStateBytes, rErr := os.ReadFile(statePath)
	hadPrevState := rErr == nil
	if hadPrevState {
		var curSt archive.EntryState
		curSt, _, _ = archive.ParseEntryStateForIndex(prevStateBytes)
		if curSt.DeletedUTC != nil {
			if fErr := s.worker.FinishFencedDoneTx(ctx, tx, j.ID); fErr != nil {
				return fErr
			}
			return tx.Commit()
		}
		if ms, ok := curSt.Media[p.MediaID]; ok && ms.Transcript.Status == "ready" && ms.Transcript.Model != nil && strings.HasPrefix(*ms.Transcript.Model, "client:") {
			if err := s.worker.FinishFencedDoneTx(ctx, tx, j.ID); err != nil {
				return err
			}
			return tx.Commit()
		}
	}

	wordsAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(wordsRel))
	if err != nil {
		return jobs.Permanent(err)
	}
	vttAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(vttRel))
	if err != nil {
		return jobs.Permanent(err)
	}
	if err := os.MkdirAll(filepath.Dir(wordsAbs), 0o755); err != nil {
		return jobs.Transient(err)
	}
	rollbackDisk := func() {
		_ = os.Remove(wordsAbs)
		_ = os.Remove(vttAbs)
		if hadPrevState {
			_ = archive.WriteFileAtomic(statePath, prevStateBytes, 0o644)
		} else {
			_ = os.Remove(statePath)
		}
	}

	if err := archive.WriteFileAtomic(wordsAbs, wordsJSON, 0o644); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	if err := archive.WriteFileAtomic(vttAbs, []byte(vttStr), 0o644); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}

	if err := archive.UpdateEntryStateAtomic(nil, entryDir, p.EntryID, func(st *archive.EntryState) error {
		ms := st.Media[p.MediaID]
		ms.Transcript = archive.TranscriptState{
			Status:       "ready",
			Model:        &modelName,
			WordsRelpath: &wordsRel,
			VTTRelpath:   &vttRel,
			Text:         &transcriptText,
		}
		st.Media[p.MediaID] = ms
		return nil
	}); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}

	indexedText := transcriptText
	if corr, ok := em.TranscriptCorrections[p.MediaID]; ok {
		indexedText = corr
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE media_assets
		    SET transcript_status = 'ready',
		        transcript_model = ?,
		        transcript_text = ?,
		        words_relpath = ?,
		        vtt_relpath = ?
		  WHERE id = ? AND entry_id = ?`,
		modelName, indexedText, wordsRel, vttRel, p.MediaID, p.EntryID,
	); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}

	// Update entries_fts transcript_text column for plain unencrypted entries.
	var trAll strings.Builder
	trRows, qErr := tx.QueryContext(ctx, `SELECT COALESCE(transcript_text, '') FROM media_assets WHERE entry_id = ? ORDER BY rowid ASC`, p.EntryID)
	if qErr != nil {
		rollbackDisk()
		return jobs.Transient(qErr)
	}
	for trRows.Next() {
		var t string
		if trRows.Scan(&t) == nil && t != "" {
			trAll.WriteString(t)
			trAll.WriteByte(' ')
		}
	}
	_ = trRows.Close()
	if _, err := tx.ExecContext(ctx, `UPDATE entries_fts SET transcript_text = ? WHERE entry_id = ?`, strings.TrimSpace(trAll.String()), p.EntryID); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	if err := archive.BumpEntryChangeTx(ctx, tx, p.EntryID); err != nil { // SCHEMA §12.2
		rollbackDisk()
		return jobs.Transient(err)
	}

	if err := s.worker.FinishFencedDoneTx(ctx, tx, j.ID); err != nil {
		rollbackDisk()
		return err
	}
	if err := tx.Commit(); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	return nil
}

func (s *Server) prepareWhisperSend(
	ctx context.Context,
	jobID, entryID, mediaID, txURL string,
	endpointIsLocal, allowRemote bool,
	extracted []byte,
) ([]byte, string, *loadedJobMedia, bool, error) {
	defer s.locker.Lock(entryID)()

	var (
		archiveSlug, entryRel, encMode, origin, mimeType string
		delUTC, origRel, proxyRel                        sql.NullString
		readOnly                                         int
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT a.slug, e.manifest_relpath, e.encryption_mode, e.deleted_utc, e.read_only,
		        m.origin, m.mime, m.original_relpath, m.proxy_relpath
		   FROM entries e
		   JOIN archives a ON a.id = e.archive_id
		   JOIN media_assets m ON m.entry_id = e.id
		  WHERE e.id = ? AND m.id = ?`,
		entryID, mediaID,
	).Scan(&archiveSlug, &entryRel, &encMode, &delUTC, &readOnly, &origin, &mimeType, &origRel, &proxyRel)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil, true, nil
	}
	if err != nil {
		return nil, "", nil, false, jobs.Transient(err)
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", archiveSlug)
	entryManifestAbs, err := archive.SafeJoinInside(archDir, filepath.FromSlash(entryRel))
	if err != nil {
		return nil, "", nil, true, nil
	}
	entryDir := filepath.Dir(entryManifestAbs)
	lm := &loadedJobMedia{
		archiveSlug: archiveSlug,
		entryRel:    entryRel,
		entryDir:    entryDir,
		origRel:     origRel.String,
		mime:        mimeType,
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", nil, false, jobs.Transient(err)
	}
	defer func() { _ = tx.Rollback() }()

	if !s.worker.VerifyLeaseTx(ctx, tx, jobID) {
		return nil, "", nil, false, jobs.ErrLeaseLost
	}

	// Read disk canonical manifests directly under lock so send-time state/opt-in/encryption
	// mutations are always respected even before a restart.
	entryRaw, rErr := os.ReadFile(entryManifestAbs)
	if rErr != nil {
		if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
			return nil, "", nil, false, err
		}
		return nil, "", nil, true, tx.Commit()
	}
	parsed := archive.ParseEntryForIndex(entryRaw)
	var em archive.EntryManifest
	if archive.DecodeJSONUseNumber(entryRaw, &em) != nil {
		if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
			return nil, "", nil, false, err
		}
		return nil, "", nil, true, tx.Commit()
	}

	stateRaw, stErr := os.ReadFile(filepath.Join(entryDir, "entry.state.json"))
	var st archive.EntryState
	if stErr == nil {
		st, _, _ = archive.ParseEntryStateForIndex(stateRaw)
	}

	// Client-supplied transcripts outrank server whisper output (§11.1).
	if ms, ok := st.Media[mediaID]; ok && ms.Transcript.Status == "ready" && ms.Transcript.Model != nil && strings.HasPrefix(*ms.Transcript.Model, "client:") {
		if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
			return nil, "", nil, false, err
		}
		return nil, "", nil, true, tx.Commit()
	}

	// Encrypted entries are never transcribed by server -> skipped_encrypted.
	if encMode != "none" || (em.Encryption != nil && em.Encryption.Mode != "" && em.Encryption.Mode != "none") {
		if err := s.commitWhisperDecisionTx(ctx, tx, jobID, entryID, mediaID, entryDir, "skipped_encrypted"); err != nil {
			return nil, "", nil, false, err
		}
		return nil, "", nil, true, nil
	}

	// Soft-deleted, fail-closed, non-local, or missing source -> finish done without sending.
	if delUTC.Valid || st.DeletedUTC != nil || readOnly != 0 || parsed.Case != archive.ParseCaseValid || parsed.ReadOnly || origin != "local" {
		if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
			return nil, "", nil, false, err
		}
		return nil, "", nil, true, tx.Commit()
	}

	if txURL == "" {
		return nil, "", nil, false, jobs.Permanent(errors.New("transcription unavailable"))
	}

	if !endpointIsLocal {
		allowed := false
		if allowRemote {
			switch parsed.EffectiveVisibility {
			case "private", "after_death":
				allowed = st.AllowRemoteTranscription != nil && *st.AllowRemoteTranscription
			case "family", "public":
				if archRaw, aErr := os.ReadFile(filepath.Join(archDir, "archive.json")); aErr == nil {
					var am archive.ArchiveManifest
					if archive.DecodeJSONUseNumber(archRaw, &am) == nil {
						allowed = am.AllowRemoteTranscription
					}
				}
			}
		}
		if !allowed {
			if err := s.commitWhisperDecisionTx(ctx, tx, jobID, entryID, mediaID, entryDir, "none"); err != nil {
				return nil, "", nil, false, err
			}
			return nil, "", nil, true, nil
		}
	}

	// SCHEMA §11.7: a video never goes out, nor its proxy. The first call
	// names the video to extract from (lm.videoRel); the second, made with
	// the extracted sound after every check above passed again, sends that.
	if classifyJobMediaKind(mimeType, origRel.String) == "video" {
		if extracted != nil {
			return extracted, "ogg", lm, false, nil
		}
		lm.videoRel = strings.TrimSpace(origRel.String)
		if lm.videoRel == "" {
			if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
				return nil, "", nil, false, err
			}
			return nil, "", nil, true, tx.Commit()
		}
		return nil, "", lm, false, nil
	}

	const whisperDirectAudioMaxBytes = 24 << 20
	srcRel := strings.TrimSpace(origRel.String)
	if proxyRel.Valid && strings.TrimSpace(proxyRel.String) != "" {
		useProxy := srcRel == "" || classifyJobMediaKind(mimeType, srcRel) == "video"
		if !useProxy {
			if origAbs, jErr := archive.SafeJoinInside(entryDir, filepath.FromSlash(srcRel)); jErr != nil {
				useProxy = true
			} else if fi, sErr := os.Stat(origAbs); sErr != nil || fi.Size() > whisperDirectAudioMaxBytes {
				useProxy = true
			}
		}
		if useProxy {
			srcRel = strings.TrimSpace(proxyRel.String)
		}
	}
	if srcRel == "" {
		if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
			return nil, "", nil, false, err
		}
		return nil, "", nil, true, tx.Commit()
	}
	srcAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(srcRel))
	if err != nil {
		return nil, "", nil, false, jobs.Permanent(err)
	}
	audioBytes, err := os.ReadFile(srcAbs)
	if err != nil {
		return nil, "", nil, false, jobs.Transient(err)
	}
	ext := strings.TrimPrefix(filepath.Ext(srcRel), ".")
	if ext == "" {
		ext = "wav"
	}
	return audioBytes, ext, lm, false, nil
}

// extractWhisperAudio extracts videoRel's sound to a temp file outside
// archives/ and returns its bytes; the temp dir is always removed. noSound is
// true when ffprobe finds no audio stream (SCHEMA §11.7).
func extractWhisperAudio(ctx context.Context, entryDir, videoRel string) (data []byte, noSound bool, err error) {
	pr, err := media.Probe(ctx, entryDir, videoRel)
	if err != nil {
		return nil, false, err
	}
	if !pr.HasAudio {
		return nil, true, nil
	}
	tmpDir, err := os.MkdirTemp("", "ts-whisper-*")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(tmpDir)
	out := filepath.Join(tmpDir, "audio.ogg")
	if err := media.ExtractAudioForTranscription(ctx, entryDir, videoRel, out); err != nil {
		return nil, false, err
	}
	data, err = os.ReadFile(out)
	return data, false, err
}

// finishWhisperNoSound ends a video's whisper job with status "none" when it
// has no sound to transcribe (SCHEMA §11.7), fenced like every other finish.
func (s *Server) finishWhisperNoSound(ctx context.Context, jobID, entryID, mediaID string) error {
	defer s.locker.Lock(entryID)()
	var archiveSlug, entryRel string
	err := s.db.QueryRowContext(ctx,
		`SELECT a.slug, e.manifest_relpath FROM entries e JOIN archives a ON a.id = e.archive_id WHERE e.id = ?`,
		entryID,
	).Scan(&archiveSlug, &entryRel)
	tx, txErr := s.db.BeginTx(ctx, nil)
	if txErr != nil {
		return jobs.Transient(txErr)
	}
	defer func() { _ = tx.Rollback() }()
	if !s.worker.VerifyLeaseTx(ctx, tx, jobID) {
		return jobs.ErrLeaseLost
	}
	if err != nil {
		if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
			return err
		}
		return tx.Commit()
	}
	archDir := filepath.Join(s.cfg.DataDir, "archives", archiveSlug)
	manifestAbs, jErr := archive.SafeJoinInside(archDir, filepath.FromSlash(entryRel))
	if jErr != nil {
		return jobs.Permanent(jErr)
	}
	if err := s.commitWhisperDecisionTx(ctx, tx, jobID, entryID, mediaID, filepath.Dir(manifestAbs), "none"); err != nil {
		return err
	}
	return nil
}

func (s *Server) commitWhisperDecisionTx(ctx context.Context, tx *sql.Tx, jobID, entryID, mediaID, entryDir, newStatus string) error {
	statePath := filepath.Join(entryDir, "entry.state.json")
	prevStateBytes, readErr := os.ReadFile(statePath)
	hadPrevState := readErr == nil
	rollbackState := func() {
		if hadPrevState {
			_ = archive.WriteFileAtomic(statePath, prevStateBytes, 0o644)
		} else {
			_ = os.Remove(statePath)
		}
	}
	if err := archive.UpdateEntryStateAtomic(nil, entryDir, entryID, func(st *archive.EntryState) error {
		ms := st.Media[mediaID]
		ms.Transcript.Status = newStatus
		st.Media[mediaID] = ms
		return nil
	}); err != nil {
		return jobs.Transient(err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE media_assets SET transcript_status = ? WHERE id = ? AND entry_id = ?`,
		newStatus, mediaID, entryID,
	); err != nil {
		rollbackState()
		return jobs.Transient(err)
	}
	if err := archive.BumpEntryChangeTx(ctx, tx, entryID); err != nil { // SCHEMA §12.2
		rollbackState()
		return jobs.Transient(err)
	}
	if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
		rollbackState()
		return err
	}
	if err := tx.Commit(); err != nil {
		rollbackState()
		return jobs.Transient(err)
	}
	return nil
}

func (s *Server) sendToTranscriptionEndpoint(ctx context.Context, endpoint, reqModel string, audioBytes []byte, ext string) (wordsJSON []byte, vttStr, modelName, transcriptText string, err error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, "", "", "", err
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1/audio/transcriptions"
	}
	if strings.TrimSpace(reqModel) == "" {
		reqModel = config.DefaultTranscribeModel
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "audio."+ext)
	if err != nil {
		return nil, "", "", "", err
	}
	if _, err := fw.Write(audioBytes); err != nil {
		return nil, "", "", "", err
	}
	_ = mw.WriteField("model", reqModel)
	_ = mw.WriteField("response_format", "verbose_json")
	_ = mw.WriteField("timestamp_granularities[]", "word")
	if err := mw.Close(); err != nil {
		return nil, "", "", "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), &body)
	if err != nil {
		return nil, "", "", "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	client := s.outboundClientWithTimeout(false, outbound.DefaultTranscribeTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", "", "", err
	}
	defer resp.Body.Close()

	respBody, err := outbound.ReadBodyLimited(resp.Body, outbound.MaxBodyTranscribeBytes)
	if err != nil {
		return nil, "", "", "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", "", "", fmt.Errorf("transcription status %d", resp.StatusCode)
	}

	type wordItem struct {
		Word  string  `json:"word"`
		Start float64 `json:"start"`
		End   float64 `json:"end"`
	}
	type segmentItem struct {
		Start float64    `json:"start"`
		End   float64    `json:"end"`
		Text  string     `json:"text"`
		Words []wordItem `json:"words"`
	}
	var parsed struct {
		Text     string        `json:"text"`
		Model    string        `json:"model"`
		Words    []wordItem    `json:"words"`
		Segments []segmentItem `json:"segments"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, "", "", "", err
	}
	modelName = parsed.Model
	if modelName == "" {
		modelName = reqModel
	}
	transcriptText = strings.TrimSpace(parsed.Text)

	words := parsed.Words
	if len(words) == 0 {
		for _, seg := range parsed.Segments {
			if len(seg.Words) > 0 {
				words = append(words, seg.Words...)
			} else if strings.TrimSpace(seg.Text) != "" {
				words = append(words, wordItem{Word: strings.TrimSpace(seg.Text), Start: seg.Start, End: seg.End})
			}
		}
	}
	if words == nil {
		words = []wordItem{}
	}
	wordsJSON, err = json.Marshal(words)
	if err != nil {
		return nil, "", "", "", err
	}

	var vtt strings.Builder
	vtt.WriteString("WEBVTT\n\n")
	if len(parsed.Segments) > 0 {
		for _, seg := range parsed.Segments {
			vtt.WriteString(fmt.Sprintf("%s --> %s\n%s\n\n", formatVTTTime(seg.Start), formatVTTTime(seg.End), strings.TrimSpace(seg.Text)))
		}
	} else if transcriptText != "" {
		vtt.WriteString("00:00:00.000 --> 00:00:01.000\n" + transcriptText + "\n\n")
	}
	return wordsJSON, vtt.String(), modelName, transcriptText, nil
}

func formatVTTTime(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	totalMS := int64(sec * 1000.0)
	ms := totalMS % 1000
	s := (totalMS / 1000) % 60
	m := (totalMS / 60000) % 60
	h := totalMS / 3600000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}
