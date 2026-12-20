package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
)

var (
	errInvalidTranscript    = errors.New("invalid transcript")
	errInvalidRichText      = errors.New("invalid rich text")
	validTranscriptSourceRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,64}$`)
)

type suppliedTranscriptWord struct {
	Word       string   `json:"word"`
	Start      float64  `json:"start"`
	End        float64  `json:"end"`
	Confidence *float64 `json:"confidence,omitempty"`
}

type suppliedTranscriptInput struct {
	Text     string                   `json:"text"`
	Source   string                   `json:"source"`
	Language *string                  `json:"language,omitempty"`
	Words    []suppliedTranscriptWord `json:"words,omitempty"`
}

const (
	maxTranscriptTextBytes = 1 << 20
	maxTranscriptWords     = 200000
	maxVTTCueSeconds       = 7.0
	maxVTTCueWords         = 12
)

func validateSuppliedTranscript(in *suppliedTranscriptInput, durationSec *float64) (cleanText, cleanSource string, cleanLang *string, wordsJSON []byte, vttStr string, err error) {
	if in == nil {
		return "", "", nil, nil, "", errInvalidTranscript
	}
	if !validTranscriptSourceRe.MatchString(in.Source) {
		return "", "", nil, nil, "", errInvalidTranscript
	}
	cleanSource = in.Source
	if len(in.Text) > maxTranscriptTextBytes {
		return "", "", nil, nil, "", errInvalidTranscript
	}
	cleanText = strings.TrimSpace(in.Text)
	if cleanText == "" {
		return "", "", nil, nil, "", errInvalidTranscript
	}
	if in.Language != nil {
		if trimmed := strings.TrimSpace(*in.Language); trimmed != "" {
			cleanLang = &trimmed
		}
	}
	if len(in.Words) > maxTranscriptWords {
		return "", "", nil, nil, "", errInvalidTranscript
	}

	normalizedWords := make([]suppliedTranscriptWord, len(in.Words))
	for i, w := range in.Words {
		if math.IsNaN(w.Start) || math.IsInf(w.Start, 0) || math.IsNaN(w.End) || math.IsInf(w.End, 0) {
			return "", "", nil, nil, "", errInvalidTranscript
		}
		if w.Start < 0 || w.End < w.Start {
			return "", "", nil, nil, "", errInvalidTranscript
		}
		if i > 0 && w.Start < in.Words[i-1].Start {
			return "", "", nil, nil, "", errInvalidTranscript
		}
		if durationSec != nil && !math.IsNaN(*durationSec) && !math.IsInf(*durationSec, 0) && *durationSec >= 0 {
			if w.End > *durationSec+1.0 {
				return "", "", nil, nil, "", errInvalidTranscript
			}
		}
		normalizedWords[i] = suppliedTranscriptWord{
			Word:       strings.TrimSpace(w.Word),
			Start:      w.Start,
			End:        w.End,
			Confidence: w.Confidence,
		}
	}

	if len(normalizedWords) > 0 {
		fields := strings.Fields(cleanText)
		if len(fields) != len(normalizedWords) {
			return "", "", nil, nil, "", errInvalidTranscript
		}
		for i, f := range fields {
			if f != normalizedWords[i].Word {
				return "", "", nil, nil, "", errInvalidTranscript
			}
		}
	}

	wordsJSON, err = json.Marshal(normalizedWords)
	if err != nil {
		return "", "", nil, nil, "", errInvalidTranscript
	}
	vttStr = buildCaptionsVTT(cleanText, normalizedWords, durationSec)
	return cleanText, cleanSource, cleanLang, wordsJSON, vttStr, nil
}

func buildCaptionsVTT(cleanText string, words []suppliedTranscriptWord, durationSec *float64) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	if len(words) == 0 {
		endDur := 1.0
		if durationSec != nil && !math.IsNaN(*durationSec) && *durationSec > 0 {
			endDur = *durationSec
		}
		b.WriteString(fmt.Sprintf("%s --> %s\n%s\n\n", formatVTTTime(0), formatVTTTime(endDur), cleanText))
		return b.String()
	}

	cueStart := words[0].Start
	cueEnd := words[0].End
	cueWords := make([]string, 0, maxVTTCueWords)
	flush := func() {
		if len(cueWords) == 0 {
			return
		}
		b.WriteString(fmt.Sprintf("%s --> %s\n%s\n\n", formatVTTTime(cueStart), formatVTTTime(cueEnd), strings.Join(cueWords, " ")))
		cueWords = cueWords[:0]
	}

	for _, w := range words {
		if len(cueWords) > 0 && (len(cueWords) >= maxVTTCueWords || w.End-cueStart > maxVTTCueSeconds) {
			flush()
			cueStart = w.Start
			cueEnd = w.End
		}
		cueWords = append(cueWords, w.Word)
		if w.End > cueEnd {
			cueEnd = w.End
		}
	}
	flush()
	return b.String()
}

func (s *Server) handlePutMediaTranscript(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	mediaID := strings.TrimSpace(r.PathValue("mediaId"))
	if mediaID == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	visCond, visArgs := visibleEntryAccessWhere("e", p, nowStr, "all", "active")

	var (
		archiveID, archiveSlug, entryID, entryRel, ownerUID, vis, encMode, role string
		readOnly                                                                int
		durNull                                                                 sql.NullFloat64
	)
	query := fmt.Sprintf(
		`SELECT a.id, a.slug, e.id, e.manifest_relpath, e.owner_user_id, e.visibility, e.encryption_mode, e.read_only, am.role, m.duration_sec
		   FROM media_assets m
		   JOIN entries e ON e.id = m.entry_id
		   JOIN archives a ON a.id = e.archive_id
		   JOIN archive_members am ON am.archive_id = a.id AND am.user_id = ?
		  WHERE m.id = ?
		    AND %s`,
		visCond,
	)
	args := make([]any, 0, 2+len(visArgs))
	args = append(args, p.UserID, mediaID)
	args = append(args, visArgs...)

	err := s.db.QueryRowContext(r.Context(), query, args...).Scan(
		&archiveID, &archiveSlug, &entryID, &entryRel, &ownerUID, &vis, &encMode, &readOnly, &role, &durNull,
	)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.AllowsArchive(archiveID) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if (encMode != "none" || readOnly != 0) && ownerUID != p.UserID {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if ownerUID != p.UserID && vis != "family" && vis != "public" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if encMode != "none" || readOnly != 0 {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}

	var in suppliedTranscriptInput
	if len(strings.TrimSpace(string(body))) == 0 || json.Unmarshal(body, &in) != nil {
		s.writeError(w, errInvalidTranscript)
		return
	}

	var durPtr *float64
	if durNull.Valid {
		d := durNull.Float64
		durPtr = &d
	}
	if _, _, _, _, _, err := validateSuppliedTranscript(&in, durPtr); err != nil {
		s.writeError(w, err)
		return
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", archiveSlug)
	entryManifestAbs, err := archive.SafeJoinInside(archDir, filepath.FromSlash(entryRel))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	entryDir := filepath.Dir(entryManifestAbs)

	defer s.locker.Lock(entryID)()

	// Re-resolve fresh entry path under lock in case visibility moved it.
	if err := s.db.QueryRowContext(r.Context(), `SELECT manifest_relpath FROM entries WHERE id = ?`, entryID).Scan(&entryRel); err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	entryManifestAbs, err = archive.SafeJoinInside(archDir, filepath.FromSlash(entryRel))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	entryDir = filepath.Dir(entryManifestAbs)

	// Re-check disk manifest & state under lock before touching any file.
	entryRaw, err := os.ReadFile(entryManifestAbs)
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	parsed := archive.ParseEntryForIndex(entryRaw)
	if parsed.Case == archive.ParseCaseUnparseable || parsed.Case == archive.ParseCaseNoIdentity {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}
	if parsed.ReadOnly {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}
	em := parsed.Manifest
	if hidden, _ := em.AgentHidden(); hidden && p.IsAgentKey() {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if em.OwnerUsername != p.Username && em.Unlock.AtUTC != nil && *em.Unlock.AtUTC > s.now().UTC().Format(time.RFC3339) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if em.Encryption != nil && em.Encryption.Mode != "" && em.Encryption.Mode != "none" {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}

	var diskMedia *archive.MediaManifest
	for i := range em.Media {
		if em.Media[i].ID == mediaID {
			diskMedia = &em.Media[i]
			break
		}
	}
	if diskMedia == nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	statePath := filepath.Join(entryDir, "entry.state.json")
	prevStateBytes, prevStErr := os.ReadFile(statePath)
	hadPrevState := prevStErr == nil
	var curSt archive.EntryState
	if hadPrevState {
		curSt, _, _ = archive.ParseEntryStateForIndex(prevStateBytes)
	}
	if curSt.DeletedUTC != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	if mst, ok := curSt.Media[mediaID]; ok && mst.Probe != nil && mst.Probe.DurationSec != nil {
		d := *mst.Probe.DurationSec
		durPtr = &d
	} else if diskMedia.DurationSec != nil {
		d := *diskMedia.DurationSec
		durPtr = &d
	}
	cleanText, cleanSource, cleanLang, wordsJSON, vttStr, err := validateSuppliedTranscript(&in, durPtr)
	if err != nil {
		s.writeError(w, err)
		return
	}

	wordsRel := filepath.ToSlash(filepath.Join("media", mediaID, "transcript.words.json"))
	vttRel := filepath.ToSlash(filepath.Join("media", mediaID, "captions.vtt"))
	wordsAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(wordsRel))
	if err != nil {
		s.writeError(w, err)
		return
	}
	vttAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(vttRel))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(wordsAbs), 0o755); err != nil {
		s.writeError(w, err)
		return
	}

	prevWords, wordsReadErr := os.ReadFile(wordsAbs)
	hadPrevWords := wordsReadErr == nil
	prevVTT, vttReadErr := os.ReadFile(vttAbs)
	hadPrevVTT := vttReadErr == nil

	rollbackDisk := func() {
		if hadPrevWords {
			_ = archive.WriteFileAtomic(wordsAbs, prevWords, 0o644)
		} else {
			_ = os.Remove(wordsAbs)
		}
		if hadPrevVTT {
			_ = archive.WriteFileAtomic(vttAbs, prevVTT, 0o644)
		} else {
			_ = os.Remove(vttAbs)
		}
		if hadPrevState {
			_ = archive.WriteFileAtomic(statePath, prevStateBytes, 0o644)
		}
	}

	if err := archive.WriteFileAtomic(wordsAbs, wordsJSON, 0o644); err != nil {
		rollbackDisk()
		s.writeError(w, err)
		return
	}
	if err := archive.WriteFileAtomic(vttAbs, []byte(vttStr), 0o644); err != nil {
		rollbackDisk()
		s.writeError(w, err)
		return
	}

	modelName := "client:" + cleanSource
	newTrState := archive.TranscriptState{
		Status:             "ready",
		Model:              &modelName,
		WordsRelpath:       &wordsRel,
		VTTRelpath:         &vttRel,
		Text:               &cleanText,
		Language:           cleanLang,
		SuppliedByUsername: &p.Username,
		SuppliedUTC:        &nowStr,
	}
	if err := archive.UpdateEntryStateAtomic(nil, entryDir, entryID, func(st *archive.EntryState) error {
		ms := st.Media[mediaID]
		ms.Transcript = newTrState
		st.Media[mediaID] = ms
		return nil
	}); err != nil {
		rollbackDisk()
		s.writeError(w, err)
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		rollbackDisk()
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	indexedText := cleanText
	if corr, ok := em.TranscriptCorrections[mediaID]; ok {
		indexedText = corr
	}
	if _, err := tx.ExecContext(r.Context(),
		`UPDATE media_assets
		    SET transcript_status = 'ready',
		        transcript_model = ?,
		        transcript_text = ?,
		        words_relpath = ?,
		        vtt_relpath = ?
		  WHERE id = ? AND entry_id = ?`,
		modelName, indexedText, wordsRel, vttRel, mediaID, entryID,
	); err != nil {
		rollbackDisk()
		s.writeError(w, err)
		return
	}

	if err := refreshEntryFTSTranscriptsTx(r.Context(), tx, entryID); err != nil {
		rollbackDisk()
		s.writeError(w, err)
		return
	}
	if err := archive.BumpEntryChangeTx(r.Context(), tx, entryID); err != nil { // SCHEMA §12.2
		rollbackDisk()
		s.writeError(w, err)
		return
	}

	if _, err := tx.ExecContext(r.Context(),
		`UPDATE jobs
		    SET status = 'done',
		        leased_by = NULL,
		        lease_expires_utc = NULL,
		        last_error = NULL
		  WHERE kind = 'whisper' AND dedupe_key = ? AND status = 'queued'`,
		"whisper:"+entryID+":"+mediaID,
	); err != nil {
		rollbackDisk()
		s.writeError(w, err)
		return
	}

	if err := tx.Commit(); err != nil {
		rollbackDisk()
		s.writeError(w, err)
		return
	}

	s.writeJSON(w, http.StatusOK, newTrState)
}

func refreshEntryFTSTranscriptsTx(ctx context.Context, tx *sql.Tx, entryID string) error {
	var trAll strings.Builder
	trRows, err := tx.QueryContext(ctx,
		`SELECT COALESCE(transcript_text, '') FROM media_assets WHERE entry_id = ? ORDER BY rowid ASC`,
		entryID,
	)
	if err != nil {
		return err
	}
	for trRows.Next() {
		var t string
		if trRows.Scan(&t) == nil && t != "" {
			trAll.WriteString(t)
			trAll.WriteByte(' ')
		}
	}
	_ = trRows.Close()
	_, err = tx.ExecContext(ctx, `UPDATE entries_fts SET transcript_text = ? WHERE entry_id = ?`, strings.TrimSpace(trAll.String()), entryID)
	return err
}

func (s *Server) ensureLocalAudioTranscriptStates(entryDir, entryID string, em archive.EntryManifest, st *archive.EntryState) {
	if st == nil || (em.Encryption != nil && em.Encryption.Mode != "" && em.Encryption.Mode != "none") {
		return
	}
	txURL, _, _, _ := s.currentTranscriptionConfig()
	needUpdate := false
	for _, med := range em.Media {
		if med.Origin != "local" || med.OriginalRelpath == nil || strings.TrimSpace(*med.OriginalRelpath) == "" {
			continue
		}
		mk := classifyJobMediaKind(med.Mime, *med.OriginalRelpath)
		if (mk == "audio" || mk == "video") && st.Media[med.ID].Transcript.Status == "" {
			needUpdate = true
			break
		}
	}
	if !needUpdate {
		return
	}
	_ = archive.UpdateEntryStateAtomic(nil, entryDir, entryID, func(cur *archive.EntryState) error {
		for _, med := range em.Media {
			if med.Origin != "local" || med.OriginalRelpath == nil || strings.TrimSpace(*med.OriginalRelpath) == "" {
				continue
			}
			mk := classifyJobMediaKind(med.Mime, *med.OriginalRelpath)
			if mk != "audio" && mk != "video" {
				continue
			}
			ms := cur.Media[med.ID]
			if ms.Transcript.Status == "" {
				if txURL != "" {
					ms.Transcript.Status = "pending"
				} else {
					ms.Transcript.Status = "none"
				}
				cur.Media[med.ID] = ms
			}
		}
		return nil
	})
	if rawSt, err := os.ReadFile(filepath.Join(entryDir, "entry.state.json")); err == nil {
		_ = archive.DecodeJSONUseNumber(rawSt, st)
	}
}
