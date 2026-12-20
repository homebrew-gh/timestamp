package api

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/homebrew-gh/timestamp/internal/media"
	"github.com/homebrew-gh/timestamp/internal/richtext"
)

type createMediaItem struct {
	archive.MediaManifest
	UploadID   *string                  `json:"upload_id"`
	Transcript *suppliedTranscriptInput `json:"transcript,omitempty"`
}

type createEntryPayload struct {
	Type             string               `json:"type"`
	Provenance       string               `json:"provenance"`
	AuthorEntityID   *string              `json:"author_entity_id"`
	Visibility       string               `json:"visibility"`
	Unlock           archive.UnlockInfo   `json:"unlock"`
	Times            archive.TimesInfo    `json:"times"`
	Title            *string              `json:"title"`
	Body             *string              `json:"body"`
	BodyFormat       *string              `json:"body_format"`
	HiddenFromAgents *bool                `json:"hidden_from_agents"`
	Caption          *string              `json:"caption"`
	Location         archive.LocationInfo `json:"location"`
	Tags             []string             `json:"tags"`
	EntityIDs        []string             `json:"entity_ids"`
	SharedEventID    *string              `json:"shared_event_id"`
	Links            []archive.RecordLink `json:"links"`
	Sources          []archive.SourceRef  `json:"sources"`
	Media            []createMediaItem    `json:"media"`
	ExternalID       *string              `json:"external_id"`
	Extensions       map[string]any       `json:"extensions"`
}

// errAgentHiddenByKey: only a person can hide an entry from agents (SCHEMA §12.5).
var errAgentHiddenByKey = fmt.Errorf("%w: only a person can hide an entry from agents", auth.ErrValidation)

// refuseAgentHiddenFromKey refuses a key's write that names hidden_from_agents
// anywhere at the top level of body (SCHEMA §12.5).
func refuseAgentHiddenFromKey(p *auth.Principal, body []byte) error {
	if !p.IsAgentKey() {
		return nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return nil // the caller's own decode reports it
	}
	if _, has := top["hidden_from_agents"]; has {
		return errAgentHiddenByKey
	}
	return nil
}

func serverDraftedBy(p *auth.Principal) *string {
	if p == nil || p.TokenKind == "session" || p.TokenKind == "nip98" {
		return nil
	}
	prefix := "agent"
	if p.TokenKind == "peer_app" {
		prefix = "importer"
	}
	lbl := strings.TrimSpace(p.TokenLabel)
	if lbl == "" {
		lbl = p.TokenID
	}
	v := prefix + ":" + lbl
	return &v
}

func (s *Server) handleListEntries(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}

	q := r.URL.Query()
	scope := q.Get("scope")
	if scope == "" {
		scope = "all"
	}
	limit, ok := parseEntriesLimit(q.Get("limit"))
	if !ok {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid limit"})
		return
	}
	mode, err := s.parseSearchMode(r.Context(), q)
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if mode.ranked {
		// Search by meaning or by relevance (SCHEMA §11.10).
		s.writeRankedList(w, r, p, acc.ArchiveID, scope, limit, mode)
		return
	}
	var after *entriesCursor
	if raw := q.Get("cursor"); raw != "" {
		c, ok := decodeEntriesCursor(raw)
		if !ok {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid cursor"})
			return
		}
		after = &c
	}
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, scope)

	var sb strings.Builder
	args := []any{}
	sb.WriteString(entrySummarySelect)

	ftsQuery := strings.TrimSpace(q.Get("q"))
	if ftsQuery != "" {
		sb.WriteString(` JOIN entries_fts f ON f.entry_id = e.id AND f.archive_id = e.archive_id`)
	}
	entFilter := strings.TrimSpace(q.Get("entity"))
	if entFilter != "" {
		sb.WriteString(` JOIN entry_entities ee ON ee.entry_id = e.id AND ee.entity_id = ?`)
		args = append(args, entFilter)
		sb.WriteString(` JOIN entities ent ON ent.id = ee.entity_id AND ent.archive_id = e.archive_id`)
	}

	sb.WriteString(` WHERE e.archive_id = ? AND `)
	args = append(args, acc.ArchiveID)
	sb.WriteString(visCond)
	args = append(args, visArgs...)
	if entFilter != "" {
		visEntCond, visEntArgs := visibleEntitySQL(p)
		sb.WriteString(` AND e.encryption_mode = 'none' AND ` + visEntCond)
		args = append(args, visEntArgs...)
	}

	if ftsQuery != "" {
		sb.WriteString(` AND entries_fts MATCH ?`)
		args = append(args, sanitizeFTSQuery(ftsQuery))
	}
	if typ := strings.TrimSpace(q.Get("type")); typ != "" {
		sb.WriteString(` AND e.entry_type = ?`)
		args = append(args, typ)
	}
	if from := strings.TrimSpace(q.Get("from")); from != "" {
		sb.WriteString(` AND e.date_sort >= ?`)
		args = append(args, from)
	}
	if to := strings.TrimSpace(q.Get("to")); to != "" {
		sb.WriteString(` AND e.date_sort <= ?`)
		args = append(args, to)
	}
	if after != nil {
		// Keyset paging in the list's own order (SCHEMA §8): strictly after
		// the last entry of the previous page.
		sb.WriteString(` AND (e.date_sort < ? OR (e.date_sort = ? AND e.id < ?))`)
		args = append(args, after.DateSort, after.DateSort, after.ID)
	}
	// One extra row tells us whether another page follows.
	sb.WriteString(` ORDER BY e.date_sort DESC, e.id DESC LIMIT ?`)
	args = append(args, limit+1)

	rows, err := s.db.QueryContext(r.Context(), sb.String(), args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	out := []entrySummary{}
	for rows.Next() {
		it, err := scanEntrySummary(rows, p, nowStr)
		if err != nil {
			s.writeError(w, err)
			return
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		s.writeError(w, err)
		return
	}
	var next any // JSON null when this is the last page
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeEntriesCursor(entriesCursor{DateSort: last.DateSort, ID: last.ID})
	}
	resp := map[string]any{"entries": out, "next_cursor": next}
	if mode.hasSection {
		resp["search"] = mode.section()
	}
	s.writeJSON(w, http.StatusOK, resp)
}

// entrySummarySelect is the list query's columns and joins; callers add
// WHERE, ORDER and LIMIT (SCHEMA §8; §11.10 reuses it for ranked lists).
const entrySummarySelect = `SELECT e.id, e.owner_user_id, u.username, e.entry_type, e.provenance, e.visibility,
	                       e.shared_from_entry_id, e.shared_from_sha256,
	                       sf.visibility, COALESCE(sf.unlock_at_utc, ''), COALESCE(sf.deleted_utc, ''), COALESCE(sf.hidden_from_agents, 0),
	                       e.date_sort, e.date_start, e.date_end, e.date_precision, e.date_timezone, e.date_display_label,
	                       e.recorded_utc, e.recorded_timezone, e.title, e.body, e.caption,
	                       e.location_label, e.tags_json, e.shared_event_id, e.current_revision, e.ots_status,
	                       e.body_format
	                  FROM entries e
	                  LEFT JOIN users u ON u.id = e.owner_user_id
	                  LEFT JOIN entries sf ON sf.id = e.shared_from_entry_id`

// entrySummary is one item of an entry list.
type entrySummary struct {
	ID               string   `json:"id"`
	OwnerUsername    string   `json:"owner_username"`
	Type             string   `json:"type"`
	Provenance       string   `json:"provenance"`
	Visibility       string   `json:"visibility"`
	SharedFromID     *string  `json:"shared_from_entry_id,omitempty"`
	DateSort         string   `json:"date_sort"`
	DateStart        string   `json:"date_start"`
	DateEnd          string   `json:"date_end"`
	DatePrecision    string   `json:"date_precision"`
	DateDisplayLabel *string  `json:"date_display_label"`
	RecordedUTC      string   `json:"recorded_utc"`
	Title            *string  `json:"title"`
	Body             *string  `json:"body"`
	BodyFormat       *string  `json:"body_format"`
	Caption          *string  `json:"caption"`
	LocationLabel    *string  `json:"location_label"`
	Tags             []string `json:"tags"`
	SharedEventID    *string  `json:"shared_event_id"`
	CurrentRevision  int      `json:"current_revision"`
	OTSStatus        string   `json:"ots_status"`
}

// scanEntrySummary reads one entrySummarySelect row for caller p.
func scanEntrySummary(rows *sql.Rows, p *auth.Principal, nowStr string) (entrySummary, error) {
	var it entrySummary
	var ownerUID, ownerName, sharedFromID, sharedFromSHA, sfVis, dateTZ, dispLabel, recTZ, title, body, caption, locLabel, tagsJ, sharedEv sql.NullString
	var sfUnlock, sfDel string
	var sfAgentHidden int
	var bodyFmt sql.NullString
	if err := rows.Scan(
		&it.ID, &ownerUID, &ownerName, &it.Type, &it.Provenance, &it.Visibility,
		&sharedFromID, &sharedFromSHA,
		&sfVis, &sfUnlock, &sfDel, &sfAgentHidden,
		&it.DateSort, &it.DateStart, &it.DateEnd, &it.DatePrecision, &dateTZ, &dispLabel,
		&it.RecordedUTC, &recTZ, &title, &body, &caption,
		&locLabel, &tagsJ, &sharedEv, &it.CurrentRevision, &it.OTSStatus,
		&bodyFmt,
	); err != nil {
		return it, err
	}
	// Keep RecordedTimezone scan aligned: re-assign DateDisplayLabel cleanly!
	if ownerName.Valid {
		it.OwnerUsername = ownerName.String
	}
	if ownerUID.String == p.UserID && sharedFromID.Valid && sfVis.Valid && sfDel == "" &&
		p.AllowsVisibility(sfVis.String) && (sfUnlock == "" || sfUnlock <= nowStr) &&
		(!p.IsAgentKey() || sfAgentHidden == 0) {
		it.SharedFromID = &sharedFromID.String
	}
	if dispLabel.Valid {
		it.DateDisplayLabel = &dispLabel.String
	} else {
		it.DateDisplayLabel = nil
	}
	if title.Valid {
		it.Title = &title.String
	}
	if body.Valid {
		it.Body = &body.String
	}
	if bodyFmt.Valid {
		it.BodyFormat = &bodyFmt.String
	}
	if caption.Valid {
		it.Caption = &caption.String
	}
	if locLabel.Valid {
		it.LocationLabel = &locLabel.String
	}
	if sharedEv.Valid {
		it.SharedEventID = &sharedEv.String
	}
	it.Tags = []string{}
	if tagsJ.Valid {
		_ = json.Unmarshal([]byte(tagsJ.String), &it.Tags)
	}
	return it, nil
}

// Entry list paging (SCHEMA §8, "Entries, Timelines & Search").
const (
	entriesDefaultLimit = 200
	entriesMaxLimit     = 200
)

// parseEntriesLimit accepts "" (the default) or a whole number 1–200.
func parseEntriesLimit(raw string) (int, bool) {
	if raw == "" {
		return entriesDefaultLimit, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > entriesMaxLimit {
		return 0, false
	}
	return n, true
}

// entriesCursor is the position of the last entry on a page. On the wire it
// is opaque: base64url (no padding) of "<date_sort>|<id>".
type entriesCursor struct {
	DateSort string
	ID       string
}

func encodeEntriesCursor(c entriesCursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.DateSort + "|" + c.ID))
}

func decodeEntriesCursor(raw string) (entriesCursor, bool) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return entriesCursor{}, false
	}
	date, id, found := strings.Cut(string(b), "|")
	if !found || id == "" || len(id) > 64 || strings.ContainsAny(id, "|") {
		return entriesCursor{}, false
	}
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return entriesCursor{}, false
	}
	return entriesCursor{DateSort: date, ID: id}, true
}

func (s *Server) handleCreateEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	capture := isCaptureOnly(p)
	if (!p.HasScope("write") && !capture) || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if err := refuseAgentHiddenFromKey(p, body); err != nil {
		s.writeError(w, err)
		return
	}
	var req createEntryPayload
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	var recordCapture func(string) error
	if capture {
		if err := validateCaptureBody(body, req); err != nil {
			s.writeError(w, err)
			return
		}
		rec, release, err := s.reserveCapture(r.Context(), p.TokenID)
		if err != nil {
			s.writeError(w, err)
			return
		}
		defer release()
		recordCapture = rec
	}
	manifest, st, _, created, err := s.createEntryOnDiskAndDB(r.Context(), acc, p, req, serverDraftedBy(p), "")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if capture {
		if !created {
			// An existing external_id: a capture token may not read it back.
			s.writeError(w, auth.ErrConflict)
			return
		}
		if err := recordCapture(manifest.ID); err != nil {
			s.writeError(w, err)
			return
		}
	}
	_ = st
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	s.writeJSON(w, status, manifest)
}

// agentHiddenRaw is the entry.json value for a hidden_from_agents request
// field: written only when true (SCHEMA §12.5).
func agentHiddenRaw(v *bool) json.RawMessage {
	if v != nil && *v {
		return archive.AgentHiddenTrue
	}
	return nil
}

func (s *Server) createEntryOnDiskAndDB(ctx context.Context, acc archiveAccess, p *auth.Principal, req createEntryPayload, draftedBy *string, deleteDraftID string) (archive.EntryManifest, archive.EntryState, string, bool, error) {
	if p.IsAgentKey() && req.HiddenFromAgents != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, errAgentHiddenByKey
	}
	if req.Type == "" {
		req.Type = "text"
	}
	if req.Provenance == "" {
		req.Provenance = "typed"
	}
	if req.Visibility == "" {
		req.Visibility = "private"
	}
	// P4-1: an entry that names no zone takes the server's; one sent with no
	// date is dated today in its own zone. A date that is sent is kept.
	if req.Times.RecordedTimezone == "" {
		req.Times.RecordedTimezone = s.location().String()
	}
	if req.Times.DateAbout.Timezone == "" {
		req.Times.DateAbout.Timezone = req.Times.RecordedTimezone
	}
	if req.Times.DateAbout.DateSort == "" && req.Times.DateAbout.DateStart == "" && req.Times.DateAbout.DateEnd == "" {
		loc, err := time.LoadLocation(req.Times.DateAbout.Timezone)
		if err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, fmt.Errorf("%w: invalid date_about.timezone %q", auth.ErrValidation, req.Times.DateAbout.Timezone)
		}
		req.Times.DateAbout.DateSort = s.now().In(loc).Format("2006-01-02")
		if req.Times.DateAbout.Precision == "" {
			req.Times.DateAbout.Precision = "exact"
		}
	}
	if req.Times.DateAbout.DateStart == "" {
		req.Times.DateAbout.DateStart = req.Times.DateAbout.DateSort
	}
	if req.Times.DateAbout.DateEnd == "" {
		req.Times.DateAbout.DateEnd = req.Times.DateAbout.DateSort
	}
	if req.Times.DateAbout.Precision == "" {
		req.Times.DateAbout.Precision = "exact"
	}
	if !isValidEntryVisibility(req.Visibility) {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, fmt.Errorf("%w: invalid visibility %q", auth.ErrValidation, req.Visibility)
	}
	if err := checkRichBody(req.Body, req.BodyFormat, true); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}
	if !p.AllowsVisibility(req.Visibility) {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, auth.ErrForbidden
	}

	nowStr := s.now().Format(time.RFC3339)

	// Idempotent external_id check per SCHEMA.md §8 SM 4: scoped strictly per (archive, owner)
	// across all live visibilities. Hidden collision through a narrower token returns 409 {"error":"conflict"}.
	if req.ExternalID != nil && *req.ExternalID != "" {
		var existingID, existingRelpath string
		err := s.db.QueryRowContext(ctx,
			`SELECT id, manifest_relpath
			   FROM entries
			  WHERE archive_id = ? AND owner_user_id = ? AND external_id = ? AND deleted_utc IS NULL
			  LIMIT 1`,
			acc.ArchiveID, p.UserID, *req.ExternalID,
		).Scan(&existingID, &existingRelpath)
		if err == nil {
			visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
			var canSee int
			q := fmt.Sprintf(`SELECT COUNT(*) FROM entries e WHERE e.archive_id = ? AND e.id = ? AND %s`, visCond)
			if s.db.QueryRowContext(ctx, q, append([]any{acc.ArchiveID, existingID}, visArgs...)...).Scan(&canSee) != nil || canSee == 0 {
				return archive.EntryManifest{}, archive.EntryState{}, "", false, auth.ErrConflict
			}
			absPath := filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(existingRelpath))
			if raw, rErr := os.ReadFile(absPath); rErr == nil {
				var cur archive.EntryManifest
				if archive.DecodeJSONUseNumber(raw, &cur) == nil {
					if deleteDraftID != "" {
						if _, dErr := s.db.ExecContext(ctx, `DELETE FROM drafts WHERE id = ? AND user_id = ?`, deleteDraftID, p.UserID); dErr != nil {
							return archive.EntryManifest{}, archive.EntryState{}, "", false, dErr
						}
					}
					return cur, archive.EntryState{}, filepath.Dir(absPath), false, nil
				}
			}
			return archive.EntryManifest{}, archive.EntryState{}, "", false, auth.ErrConflict
		} else if !errors.Is(err, sql.ErrNoRows) {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
	}

	if err := s.validateEntryRefs(ctx, acc.ArchiveID, p, req.Visibility, req.AuthorEntityID, req.EntityIDs, req.SharedEventID, req.Links); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}

	if req.Times.RecordedUTC == "" {
		req.Times.RecordedUTC = nowStr
	}

	// Acquire sorted per-upload locks before building media manifests / writing disk / starting DB tx.
	var uploadIDs []string
	seenUploadIDs := map[string]bool{}
	for _, it := range req.Media {
		if it.UploadID != nil && strings.TrimSpace(*it.UploadID) != "" {
			uid := strings.TrimSpace(*it.UploadID)
			if seenUploadIDs[uid] {
				return archive.EntryManifest{}, archive.EntryState{}, "", false, fmt.Errorf("%w: duplicate upload_id %q", auth.ErrValidation, uid)
			}
			seenUploadIDs[uid] = true
			uploadIDs = append(uploadIDs, uid)
		}
	}
	sort.Strings(uploadIDs)
	for _, uid := range uploadIDs {
		unlock := s.locker.Lock("upload:" + uid)
		defer unlock()
	}

	type uploadAttachPlan struct {
		uploadID   string
		stagingAbs string
		origRel    string
	}
	type pendingTranscriptFile struct {
		wordsRel  string
		wordsJSON []byte
		vttRel    string
		vttStr    string
	}
	var attachPlans []uploadAttachPlan
	var transcriptFiles []pendingTranscriptFile
	initState := archive.EntryState{
		Media: map[string]archive.MediaState{},
	}
	txURL, _, _, _ := s.currentTranscriptionConfig()

	// Media IDs are always assigned by the server (SCHEMA.md §8 SM 4 / R4-P4).
	mediaList := make([]archive.MediaManifest, len(req.Media))
	for i, it := range req.Media {
		mid, err := uuid.NewV7()
		if err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
		mm := it.MediaManifest
		mm.ID = mid.String()
		if it.UploadID != nil && strings.TrimSpace(*it.UploadID) != "" {
			uid := strings.TrimSpace(*it.UploadID)
			var filename, detectedMIME, relpath string
			var expectedBytes int64
			var shaVal sql.NullString
			err := s.db.QueryRowContext(ctx,
				`SELECT filename, detected_mime, expected_bytes, sha256, relpath
				   FROM uploads
				  WHERE id = ? AND archive_id = ? AND owner_user_id = ? AND status = 'complete'`,
				uid, acc.ArchiveID, p.UserID,
			).Scan(&filename, &detectedMIME, &expectedBytes, &shaVal, &relpath)
			if errors.Is(err, sql.ErrNoRows) {
				return archive.EntryManifest{}, archive.EntryState{}, "", false, auth.ErrNotFound
			}
			if err != nil {
				return archive.EntryManifest{}, archive.EntryState{}, "", false, err
			}
			stagingAbs, err := archive.SafeJoinInside(s.cfg.DataDir, filepath.FromSlash(relpath))
			if err != nil {
				return archive.EntryManifest{}, archive.EntryState{}, "", false, auth.ErrNotFound
			}
			fi, err := os.Stat(stagingAbs)
			if err != nil || fi.IsDir() || fi.Size() != expectedBytes {
				return archive.EntryManifest{}, archive.EntryState{}, "", false, fmt.Errorf("%w: upload staging size mismatch", auth.ErrValidation)
			}
			ext := media.CleanExtension(filename)
			if !media.AllowedUploadExtensions[ext] {
				return archive.EntryManifest{}, archive.EntryState{}, "", false, fmt.Errorf("%w: disallowed upload extension %q", auth.ErrValidation, ext)
			}
			if ext != "age" {
				if dm, dErr := media.DetectFile(stagingAbs); dErr == nil && dm != "" {
					detectedMIME = dm
				}
				if _, ok := media.MatchesExtension(filename, detectedMIME); !ok {
					return archive.EntryManifest{}, archive.EntryState{}, "", false, fmt.Errorf("%w: file bytes do not match extension %q", auth.ErrValidation, ext)
				}
			}
			shaHex := shaVal.String
			if shaHex == "" {
				sumHex, err := archive.SHA256File(stagingAbs)
				if err != nil {
					return archive.EntryManifest{}, archive.EntryState{}, "", false, err
				}
				shaHex = sumHex
			}
			origRel := filepath.ToSlash(filepath.Join("media", mm.ID, "original."+ext))
			if mm.Role == "" {
				mm.Role = "primary"
			}
			mm.Origin = "local"
			mm.ExternalRef = nil
			mm.OriginalRelpath = &origRel
			mm.Mime = media.DefaultMIMEForExt(ext, detectedMIME)
			mm.Bytes = expectedBytes
			mm.SHA256 = shaHex
			attachPlans = append(attachPlans, uploadAttachPlan{
				uploadID:   uid,
				stagingAbs: stagingAbs,
				origRel:    origRel,
			})
		}

		if it.Transcript != nil {
			cleanText, cleanSource, cleanLang, wordsJSON, vttStr, vErr := validateSuppliedTranscript(it.Transcript, mm.DurationSec)
			if vErr != nil {
				return archive.EntryManifest{}, archive.EntryState{}, "", false, vErr
			}
			wordsRel := filepath.ToSlash(filepath.Join("media", mm.ID, "transcript.words.json"))
			vttRel := filepath.ToSlash(filepath.Join("media", mm.ID, "captions.vtt"))
			modelName := "client:" + cleanSource
			suppliedNow := nowStr
			initState.Media[mm.ID] = archive.MediaState{
				Transcript: archive.TranscriptState{
					Status:             "ready",
					Model:              &modelName,
					WordsRelpath:       &wordsRel,
					VTTRelpath:         &vttRel,
					Text:               &cleanText,
					Language:           cleanLang,
					SuppliedByUsername: &p.Username,
					SuppliedUTC:        &suppliedNow,
				},
			}
			transcriptFiles = append(transcriptFiles, pendingTranscriptFile{
				wordsRel:  wordsRel,
				wordsJSON: wordsJSON,
				vttRel:    vttRel,
				vttStr:    vttStr,
			})
		} else if mm.Origin == "local" && mm.OriginalRelpath != nil && strings.TrimSpace(*mm.OriginalRelpath) != "" {
			mk := classifyJobMediaKind(mm.Mime, *mm.OriginalRelpath)
			if mk == "audio" || mk == "video" {
				trStatus := "none"
				if txURL != "" {
					trStatus = "pending"
				}
				initState.Media[mm.ID] = archive.MediaState{
					Transcript: archive.TranscriptState{Status: trStatus},
				}
			}
		}

		mediaList[i] = mm
	}

	m := archive.EntryManifest{
		ArchiveID: acc.ArchiveID,
		Revision: archive.RevisionInfo{
			CreatedUTC:        nowStr,
			CreatedByUsername: p.Username,
			DraftedBy:         draftedBy,
		},
		Type:             req.Type,
		Provenance:       req.Provenance,
		OwnerUsername:    p.Username,
		AuthorEntityID:   req.AuthorEntityID,
		Visibility:       req.Visibility,
		Unlock:           req.Unlock,
		Times:            req.Times,
		Title:            req.Title,
		Body:             req.Body,
		BodyFormat:       req.BodyFormat,
		HiddenFromAgents: agentHiddenRaw(req.HiddenFromAgents),
		Caption:          req.Caption,
		Location:         req.Location,
		Tags:             req.Tags,
		EntityIDs:        req.EntityIDs,
		SharedEventID:    req.SharedEventID,
		Links:            req.Links,
		Sources:          req.Sources,
		Media:            mediaList,
		ExternalID:       req.ExternalID,
		Extensions:       req.Extensions,
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	entryDir, shaHex, err := archive.WriteNewEntry(archDir, m, initState)
	if err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}
	type movedUploadFile struct {
		stagingAbs string
		destAbs    string
	}
	var movedFiles []movedUploadFile
	committed := false
	defer func() {
		if !committed {
			for i := len(movedFiles) - 1; i >= 0; i-- {
				mv := movedFiles[i]
				_ = os.Rename(mv.destAbs, mv.stagingAbs)
			}
			_ = archive.RemoveEntryDirAndEmptyYear(entryDir)
		}
	}()
	for _, pl := range attachPlans {
		destAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(pl.origRel))
		if err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
		if err := os.MkdirAll(filepath.Dir(destAbs), 0o755); err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
		if err := os.Rename(pl.stagingAbs, destAbs); err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, fmt.Errorf("move staged upload %s: %w", pl.uploadID, err)
		}
		movedFiles = append(movedFiles, movedUploadFile{stagingAbs: pl.stagingAbs, destAbs: destAbs})
	}
	for _, tf := range transcriptFiles {
		wordsAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(tf.wordsRel))
		if err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
		vttAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(tf.vttRel))
		if err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
		if err := os.MkdirAll(filepath.Dir(wordsAbs), 0o755); err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
		if err := archive.WriteFileAtomic(wordsAbs, tf.wordsJSON, 0o644); err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
		if err := archive.WriteFileAtomic(vttAbs, []byte(tf.vttStr), 0o644); err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
	}
	// Reload canonical entry.json so assigned ID / normalized fields match disk verbatim.
	raw, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
	if err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}
	var st archive.EntryState
	if rawSt, err := os.ReadFile(filepath.Join(entryDir, "entry.state.json")); err == nil {
		_ = archive.DecodeJSONUseNumber(rawSt, &st)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}
	defer func() { _ = tx.Rollback() }()

	for _, pl := range attachPlans {
		res, err := tx.ExecContext(ctx,
			`UPDATE uploads SET status = 'attached', updated_utc = ? WHERE id = ? AND status = 'complete'`,
			nowStr, pl.uploadID,
		)
		if err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, auth.ErrNotFound
		}
	}

	if err := s.indexEntryInTx(ctx, tx, acc.ArchiveID, archDir, entryDir, m, st, shaHex, p.UserID, p.UserID); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}
	if err := archive.EnqueueEntryJobsInTx(ctx, tx, m, st, shaHex, s.cfg.OTSEnabled, s.now().UTC()); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}
	if err := s.enqueueWorldPromoteForEntryInTx(ctx, tx, acc.ArchiveID, acc.Slug, m, st, s.now().UTC()); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}
	if deleteDraftID != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM drafts WHERE id = ? AND user_id = ?`, deleteDraftID, p.UserID); err != nil {
			return archive.EntryManifest{}, archive.EntryState{}, "", false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", false, err
	}
	committed = true
	return m, st, entryDir, true, nil
}

func (s *Server) handleGetEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	entryID := r.PathValue("id")
	defer s.locker.Lock(entryID)()
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")

	var relpath, ownerUID, otsStatus, dateSort string
	var curRev int
	query := fmt.Sprintf(
		`SELECT e.manifest_relpath, e.owner_user_id, e.current_revision, e.ots_status, e.date_sort
		   FROM entries e
		  WHERE e.archive_id = ? AND e.id = ? AND %s`,
		visCond,
	)
	args := append([]any{acc.ArchiveID, entryID}, visArgs...)
	err = s.db.QueryRowContext(r.Context(), query, args...).Scan(&relpath, &ownerUID, &curRev, &otsStatus, &dateSort)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}

	absPath := filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(relpath))
	raw, err := os.ReadFile(absPath)
	if err != nil {
		s.writeError(w, err)
		return
	}
	var entryMap map[string]any
	if err := archive.DecodeJSONUseNumber(raw, &entryMap); err != nil {
		s.writeError(w, err)
		return
	}
	isOwner := ownerUID == p.UserID
	if !isOwner {
		entryMap["shared_from"] = nil
		if revObj, ok := entryMap["revision"].(map[string]any); ok {
			revObj["drafted_by"] = nil
		}
	} else if sf, ok := entryMap["shared_from"].(map[string]any); ok && sf != nil {
		if sfID, _ := sf["entry_id"].(string); sfID != "" && !s.isRefCallerVisible(r.Context(), acc.ArchiveID, p, "timestamp:entry:"+sfID) {
			entryMap["shared_from"] = nil
		}
	}
	if rawLinks, ok := entryMap["links"].([]any); ok {
		filtered := make([]any, 0, len(rawLinks))
		for _, item := range rawLinks {
			if lm, ok := item.(map[string]any); ok {
				if ref, _ := lm["ref"].(string); strings.HasPrefix(ref, "timestamp:") && !s.isRefCallerVisible(r.Context(), acc.ArchiveID, p, ref) {
					continue
				}
			}
			filtered = append(filtered, item)
		}
		entryMap["links"] = filtered
	}

	var st any = archive.EntryState{}
	var pins any = []archive.WorldPin{}
	if rawSt, err := os.ReadFile(filepath.Join(filepath.Dir(absPath), "entry.state.json")); err == nil {
		var stMap map[string]any
		if archive.DecodeJSONUseNumber(rawSt, &stMap) == nil {
			st = stMap
			if wp, ok := stMap["world_pins"]; ok && wp != nil {
				pins = wp
			}
		}
	}

	// Revisions list.
	revRows, err := s.db.QueryContext(r.Context(),
		`SELECT r.version, r.manifest_sha256, r.created_utc, u.username, r.drafted_by
		   FROM entry_revisions r
		   LEFT JOIN users u ON u.id = r.created_by_user_id
		  WHERE r.entry_id = ? ORDER BY r.version ASC`,
		entryID,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	type revItem struct {
		Version           int     `json:"version"`
		SHA256            string  `json:"manifest_sha256"`
		CreatedUTC        string  `json:"created_utc"`
		CreatedByUsername *string `json:"created_by_username"`
		DraftedBy         *string `json:"drafted_by"`
	}
	revs := []revItem{}
	for revRows.Next() {
		var rv revItem
		var uName, dBy sql.NullString
		if err := revRows.Scan(&rv.Version, &rv.SHA256, &rv.CreatedUTC, &uName, &dBy); err != nil {
			_ = revRows.Close()
			s.writeError(w, err)
			return
		}
		if uName.Valid {
			rv.CreatedByUsername = &uName.String
		}
		if isOwner && dBy.Valid {
			rv.DraftedBy = &dBy.String
		}
		revs = append(revs, rv)
	}
	_ = revRows.Close()

	worldItems, _ := s.loadWorldItemsForDate(r.Context(), acc.ArchiveID, dateSort)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"entry":      entryMap,
		"state":      st,
		"revisions":  revs,
		"world_day":  worldItems,
		"world_pins": pins,
	})
}

type visibleEntryMeta struct {
	Relpath     string
	OwnerUID    string
	Visibility  string
	CurrentRev  int
	SHA256      string
	ReadOnly    bool
	AgentHidden bool
	DeletedUTC  string
	UnlockAtUTC string
}

func (s *Server) loadVisibleEntry(ctx context.Context, archiveID, entryID string, p *auth.Principal, deletedOnly bool) (visibleEntryMeta, error) {
	mode := "active"
	if deletedOnly {
		mode = "deleted"
	}
	return s.loadVisibleEntryMode(ctx, archiveID, entryID, p, mode)
}

func (s *Server) loadVisibleEntryMode(ctx context.Context, archiveID, entryID string, p *auth.Principal, mode string) (visibleEntryMeta, error) {
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryAccessWhere("e", p, nowStr, "all", mode)
	var meta visibleEntryMeta
	var ro, ah int
	query := fmt.Sprintf(
		`SELECT e.manifest_relpath, e.owner_user_id, e.visibility, e.current_revision, e.manifest_sha256,
		        e.read_only, e.hidden_from_agents, COALESCE(e.deleted_utc, ''), COALESCE(e.unlock_at_utc, '')
		   FROM entries e
		  WHERE e.archive_id = ? AND e.id = ? AND %s`,
		visCond,
	)
	args := append([]any{archiveID, entryID}, visArgs...)
	err := s.db.QueryRowContext(ctx, query, args...).Scan(
		&meta.Relpath, &meta.OwnerUID, &meta.Visibility, &meta.CurrentRev, &meta.SHA256,
		&ro, &ah, &meta.DeletedUTC, &meta.UnlockAtUTC,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return visibleEntryMeta{}, auth.ErrNotFound
	}
	if err != nil {
		return visibleEntryMeta{}, err
	}
	meta.ReadOnly = ro == 1
	meta.AgentHidden = ah == 1
	return meta, nil
}

func (s *Server) reviseEntryCore(
	ctx context.Context,
	acc archiveAccess,
	p *auth.Principal,
	entryID string,
	expectedRev int,
	expectedSHA string,
	body []byte,
	rawFields map[string]json.RawMessage,
	draftedBy *string,
	deleteDraftID string,
) (archive.EntryManifest, error) {
	if p.IsAgentKey() {
		if _, has := rawFields["hidden_from_agents"]; has {
			return archive.EntryManifest{}, errAgentHiddenByKey
		}
	}
	meta, err := s.loadVisibleEntry(ctx, acc.ArchiveID, entryID, p, false)
	if err != nil {
		return archive.EntryManifest{}, err
	}
	if expectedSHA != "" {
		if !strings.EqualFold(expectedSHA, meta.SHA256) {
			return archive.EntryManifest{}, fmt.Errorf("%w: If-Match manifest hash mismatch", archive.ErrConflict)
		}
		expectedRev = meta.CurrentRev
	}

	isOwner := meta.OwnerUID == p.UserID
	if !isOwner {
		// SCHEMA.md §2: non-owner contributor/owner on a visible family entry may ONLY correct transcripts.
		if meta.Visibility != "family" && meta.Visibility != "public" {
			return archive.EntryManifest{}, auth.ErrNotFound
		}
		for k := range rawFields {
			if k != "expected_revision" && k != "transcript_corrections" {
				return archive.EntryManifest{}, fmt.Errorf("%w: only the owner may edit %q", auth.ErrForbidden, k)
			}
		}
	}

	if meta.ReadOnly {
		return archive.EntryManifest{}, archive.ErrReadOnlyEntry
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	absPath := filepath.Join(archDir, filepath.FromSlash(meta.Relpath))
	entryDir := filepath.Dir(absPath)
	rawCur, err := os.ReadFile(absPath)
	if err != nil {
		return archive.EntryManifest{}, err
	}
	parsedCur := archive.ParseEntryForIndex(rawCur)
	if parsedCur.Case == archive.ParseCaseUnparseable {
		return archive.EntryManifest{}, archive.ErrReadOnlyEntry
	}
	if parsedCur.ReadOnly {
		return archive.EntryManifest{}, archive.ErrReadOnlyEntry
	}
	next := parsedCur.Manifest
	if next.Encryption != nil && next.Encryption.Mode != "none" {
		return archive.EntryManifest{}, fmt.Errorf("%w: encrypted entries cannot be modified via JSON patch in Phase 1", auth.ErrValidation)
	}

	wasAgentHidden, _ := parsedCur.Manifest.AgentHidden()
	if err := s.applyEntryPatch(&next, body, rawFields); err != nil {
		return archive.EntryManifest{}, err
	}
	if len(next.TranscriptCorrections) > 0 {
		mediaSet := make(map[string]bool, len(next.Media))
		for _, med := range next.Media {
			mediaSet[med.ID] = true
		}
		for mid := range next.TranscriptCorrections {
			if !mediaSet[mid] {
				return archive.EntryManifest{}, fmt.Errorf("%w: transcript_corrections key %q does not match any media ID on entry", auth.ErrValidation, mid)
			}
		}
	}
	if !isValidEntryVisibility(next.Visibility) {
		return archive.EntryManifest{}, fmt.Errorf("%w: invalid visibility %q", auth.ErrValidation, next.Visibility)
	}
	if !p.AllowsVisibility(next.Visibility) {
		return archive.EntryManifest{}, auth.ErrForbidden
	}
	// Never widen visibility via PATCH or Draft Done (use POST /share for widening).
	if !isNarrowerOrSameVisibility(meta.Visibility, next.Visibility) {
		return archive.EntryManifest{}, fmt.Errorf("%w: widening visibility requires POST /share", auth.ErrValidation)
	}
	if err := s.validateEntryRefs(ctx, acc.ArchiveID, p, next.Visibility, next.AuthorEntityID, next.EntityIDs, next.SharedEventID, next.Links); err != nil {
		return archive.EntryManifest{}, err
	}
	nowStr := s.now().Format(time.RFC3339)
	next.Revision.CreatedUTC = nowStr
	next.Revision.CreatedByUsername = p.Username
	next.Revision.DraftedBy = draftedBy

	origDir := entryDir
	snap, snapErr := archive.CaptureEntryDirSnapshot(origDir)
	if snapErr != nil {
		return archive.EntryManifest{}, snapErr
	}
	committed := false
	defer func() {
		if !committed {
			snap.Rollback(entryDir, origDir)
		}
	}()

	newSHA, err := archive.ReviseEntry(entryDir, next, expectedRev)
	if err != nil {
		return archive.EntryManifest{}, err
	}

	if next.Visibility != meta.Visibility {
		movedDir, err := archive.MoveEntryForVisibility(archDir, entryDir, next.Visibility, next.OwnerUsername)
		if err != nil {
			return archive.EntryManifest{}, err
		}
		entryDir = movedDir
	}

	rawNew, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
	if err != nil {
		return archive.EntryManifest{}, err
	}
	_ = archive.DecodeJSONUseNumber(rawNew, &next)
	var st archive.EntryState
	if rawSt, err := os.ReadFile(filepath.Join(entryDir, "entry.state.json")); err == nil {
		_ = archive.DecodeJSONUseNumber(rawSt, &st)
	}
	s.ensureLocalAudioTranscriptStates(entryDir, entryID, next, &st)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return archive.EntryManifest{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.indexEntryInTx(ctx, tx, acc.ArchiveID, archDir, entryDir, next, st, newSHA, meta.OwnerUID, p.UserID); err != nil {
		return archive.EntryManifest{}, err
	}
	if err := archive.EnqueueEntryJobsInTx(ctx, tx, next, st, newSHA, s.cfg.OTSEnabled, s.now().UTC()); err != nil {
		return archive.EntryManifest{}, err
	}
	if err := s.enqueueWorldPromoteForEntryInTx(ctx, tx, acc.ArchiveID, acc.Slug, next, st, s.now().UTC()); err != nil {
		return archive.EntryManifest{}, err
	}
	// Narrowed (SCHEMA §12.2): visible to others just before this write and not after it,
	// whether by a visibility move or a new time lock.
	var afterVis, afterUnlock, afterDeleted string
	if err := tx.QueryRowContext(ctx,
		`SELECT visibility, COALESCE(unlock_at_utc, ''), COALESCE(deleted_utc, '') FROM entries WHERE id = ?`, entryID,
	).Scan(&afterVis, &afterUnlock, &afterDeleted); err != nil {
		return archive.EntryManifest{}, err
	}
	narrowed := archive.OthersCouldSee(meta.Visibility, meta.UnlockAtUTC, meta.DeletedUTC, nowStr) &&
		!archive.OthersCouldSee(afterVis, afterUnlock, afterDeleted, nowStr)
	owner := meta.OwnerUID
	if narrowed {
		if err := archive.RecordRemovalTx(ctx, tx, entryID, acc.ArchiveID, &owner, meta.Visibility, "narrowed", false, wasAgentHidden, nowStr); err != nil {
			return archive.EntryManifest{}, err
		}
	}
	// Hidden from agents (SCHEMA §12.5): a narrowing for keys. One removal row
	// is enough when the write also narrowed it for everyone else.
	if nowAgentHidden, _ := next.AgentHidden(); nowAgentHidden && !wasAgentHidden && !narrowed && afterDeleted == "" {
		locked := !archive.OthersCouldSee(afterVis, afterUnlock, afterDeleted, nowStr)
		if err := archive.RecordRemovalTx(ctx, tx, entryID, acc.ArchiveID, &owner, afterVis, "narrowed", locked, false, nowStr); err != nil {
			return archive.EntryManifest{}, err
		}
	}
	if deleteDraftID != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM drafts WHERE id = ? AND user_id = ?`, deleteDraftID, p.UserID); err != nil {
			return archive.EntryManifest{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return archive.EntryManifest{}, err
	}
	committed = true
	return next, nil
}

func (s *Server) handlePatchEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}

	rawFields := map[string]json.RawMessage{}
	if err := decodeJSON(body, &rawFields); err != nil {
		s.writeError(w, err)
		return
	}
	if err := refuseAgentHiddenFromKey(p, body); err != nil {
		s.writeError(w, err)
		return
	}
	expectedRev, expectedSHA := extractExpectedCondition(r, rawFields)
	if expectedRev <= 0 && expectedSHA == "" {
		s.writeError(w, fmt.Errorf("%w: expected_revision or If-Match is required", auth.ErrValidation))
		return
	}

	entryID := r.PathValue("id")
	defer s.locker.Lock(entryID)()
	next, err := s.reviseEntryCore(r.Context(), acc, p, entryID, expectedRev, expectedSHA, body, rawFields, serverDraftedBy(p), "")
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, next)
}

func (s *Server) handleDeleteEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	hard := r.URL.Query().Get("hard") == "true"
	lookupMode := "active"
	if hard {
		lookupMode = "any"
	}
	entryID := r.PathValue("id")
	defer s.locker.Lock(entryID)()
	meta, err := s.loadVisibleEntryMode(r.Context(), acc.ArchiveID, entryID, p, lookupMode)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if meta.OwnerUID != p.UserID {
		if meta.DeletedUTC != "" {
			// Another user's soft-deleted family entry is hidden: return 404 byte-identical to missing (R4-P5).
			s.writeError(w, auth.ErrNotFound)
			return
		}
		s.writeError(w, auth.ErrForbidden)
		return
	}

	absManifest := filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(meta.Relpath))
	entryDir := filepath.Dir(absManifest)
	nowStr := s.now().Format(time.RFC3339)

	if hard {
		// Atomic hard delete: move out of indexed tree to .trash-<id> before DB commit,
		// remove any drafts targeting this entry, commit, then delete trashDir.
		trashDir := filepath.Join(filepath.Dir(entryDir), ".trash-"+entryID)
		_ = os.RemoveAll(trashDir)
		if err := os.Rename(entryDir, trashDir); err != nil {
			s.writeError(w, err)
			return
		}
		movedToTrash := true
		defer func() {
			if movedToTrash {
				_ = os.Rename(trashDir, entryDir)
			}
		}()

		tx, err := s.db.BeginTx(r.Context(), nil)
		if err != nil {
			s.writeError(w, err)
			return
		}
		defer func() { _ = tx.Rollback() }()

		if _, err := tx.ExecContext(r.Context(), `DELETE FROM entries_fts WHERE entry_id = ?`, entryID); err != nil {
			s.writeError(w, err)
			return
		}
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM drafts WHERE target_id = ? AND archive_id = ?`, entryID, acc.ArchiveID); err != nil {
			s.writeError(w, err)
			return
		}
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM entries WHERE id = ?`, entryID); err != nil {
			s.writeError(w, err)
			return
		}
		owner := meta.OwnerUID
		wasLocked := (meta.Visibility == "family" || meta.Visibility == "public") &&
			!archive.OthersCouldSee(meta.Visibility, meta.UnlockAtUTC, meta.DeletedUTC, nowStr)
		if err := archive.RecordRemovalTx(r.Context(), tx, entryID, acc.ArchiveID, &owner, meta.Visibility, "hard_delete", wasLocked, meta.AgentHidden, nowStr); err != nil {
			s.writeError(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			s.writeError(w, err)
			return
		}
		movedToTrash = false
		_ = os.RemoveAll(trashDir)
		s.forgetEmbeddings(r.Context(), entryID) // §11.10: its vectors go with it
		w.WriteHeader(http.StatusNoContent)
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	snap, snapErr := archive.CaptureEntryDirSnapshot(entryDir)
	if snapErr != nil {
		s.writeError(w, snapErr)
		return
	}
	if err := archive.UpdateEntryStateAtomic(nil, entryDir, entryID, func(st *archive.EntryState) error {
		st.DeletedUTC = &nowStr
		return nil
	}); err != nil {
		snap.Rollback(entryDir, entryDir)
		s.writeError(w, err)
		return
	}
	softCommitted := false
	defer func() {
		if !softCommitted {
			snap.Rollback(entryDir, entryDir)
		}
	}()
	seq, err := db.NextChangeSeq(r.Context(), tx)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(),
		`UPDATE entries SET deleted_utc = ?, change_seq = ? WHERE id = ?`,
		nowStr, seq, entryID,
	); err != nil {
		s.writeError(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM entries_fts WHERE entry_id = ?`, entryID); err != nil {
		s.writeError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.writeError(w, err)
		return
	}
	softCommitted = true
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRestoreEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	entryID := r.PathValue("id")
	defer s.locker.Lock(entryID)()
	var meta visibleEntryMeta
	var ro, ah int
	err = s.db.QueryRowContext(r.Context(),
		`SELECT manifest_relpath, owner_user_id, visibility, current_revision, manifest_sha256,
		        read_only, hidden_from_agents, COALESCE(unlock_at_utc, '')
		   FROM entries
		  WHERE archive_id = ? AND id = ? AND deleted_utc IS NOT NULL`,
		acc.ArchiveID, entryID,
	).Scan(&meta.Relpath, &meta.OwnerUID, &meta.Visibility, &meta.CurrentRev, &meta.SHA256, &ro, &ah, &meta.UnlockAtUTC)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if p.IsAgentKey() && ah != 0 {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	meta.ReadOnly = ro == 1
	meta.AgentHidden = ah == 1

	isOwner := meta.OwnerUID == p.UserID
	if !p.AllowsVisibility(meta.Visibility) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if !isOwner {
		// Admin restore requires human session/nip98 and applies ONLY to unlocked family/public entries (R4-P6 / SM 4).
		nowStr := s.now().Format(time.RFC3339)
		if p.Role != "admin" || (p.TokenKind != "session" && p.TokenKind != "nip98") {
			s.writeError(w, auth.ErrNotFound)
			return
		}
		if (meta.Visibility != "family" && meta.Visibility != "public") || (meta.UnlockAtUTC != "" && meta.UnlockAtUTC > nowStr) {
			s.writeError(w, auth.ErrNotFound)
			return
		}
	}
	if meta.ReadOnly {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	absManifest := filepath.Join(archDir, filepath.FromSlash(meta.Relpath))
	entryDir := filepath.Dir(absManifest)
	rawM, err := os.ReadFile(absManifest)
	if err != nil {
		s.writeError(w, err)
		return
	}
	parsedM := archive.ParseEntryForIndex(rawM)
	if parsedM.Case == archive.ParseCaseUnparseable || parsedM.ReadOnly {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}
	m := parsedM.Manifest

	// R4-P1 & R4-P6: check external_id per (archive, owner) across ALL visibilities, never echoing external_id.
	if m.ExternalID != nil && *m.ExternalID != "" {
		var dup int
		if qErr := s.db.QueryRowContext(r.Context(),
			`SELECT COUNT(*) FROM entries
			  WHERE archive_id = ? AND owner_user_id = ? AND external_id = ? AND deleted_utc IS NULL AND id != ?`,
			acc.ArchiveID, meta.OwnerUID, *m.ExternalID, entryID,
		).Scan(&dup); qErr != nil {
			s.writeError(w, qErr)
			return
		} else if dup > 0 {
			s.writeError(w, auth.ErrConflict)
			return
		}
	}

	snap, snapErr := archive.CaptureEntryDirSnapshot(entryDir)
	if snapErr != nil {
		s.writeError(w, snapErr)
		return
	}
	if err := archive.UpdateEntryStateAtomic(nil, entryDir, entryID, func(st *archive.EntryState) error {
		st.DeletedUTC = nil
		return nil
	}); err != nil {
		snap.Rollback(entryDir, entryDir)
		s.writeError(w, err)
		return
	}
	restoreCommitted := false
	defer func() {
		if !restoreCommitted {
			snap.Rollback(entryDir, entryDir)
		}
	}()

	var st archive.EntryState
	if rawSt, err := os.ReadFile(filepath.Join(entryDir, "entry.state.json")); err == nil {
		_ = json.Unmarshal(rawSt, &st)
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.indexEntryInTx(r.Context(), tx, acc.ArchiveID, archDir, entryDir, m, st, meta.SHA256, meta.OwnerUID, p.UserID); err != nil {
		s.writeError(w, err)
		return
	}
	if err := archive.EnqueueEntryJobsInTx(r.Context(), tx, m, st, meta.SHA256, s.cfg.OTSEnabled, s.now().UTC()); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.enqueueWorldPromoteForEntryInTx(r.Context(), tx, acc.ArchiveID, acc.Slug, m, st, s.now().UTC()); err != nil {
		s.writeError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.writeError(w, err)
		return
	}
	restoreCommitted = true
	s.writeJSON(w, http.StatusOK, map[string]any{"status": "restored", "id": entryID})
}

func (s *Server) handleShareEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req struct {
		Visibility          string   `json:"visibility"`
		ExpectedRevision    int      `json:"expected_revision"`
		AllowedExternalRefs []string `json:"allowed_external_refs"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if req.Visibility == "" {
		req.Visibility = "family"
	}
	if req.Visibility != "family" && req.Visibility != "public" {
		s.writeError(w, fmt.Errorf("%w: share visibility must be family or public", auth.ErrValidation))
		return
	}
	if !p.AllowsVisibility(req.Visibility) {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if req.ExpectedRevision <= 0 {
		s.writeError(w, fmt.Errorf("%w: expected_revision is required", auth.ErrValidation))
		return
	}

	entryID := r.PathValue("id")
	defer s.locker.Lock(entryID)()
	meta, err := s.loadVisibleEntry(r.Context(), acc.ArchiveID, entryID, p, false)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if meta.OwnerUID != p.UserID {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if meta.ReadOnly {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}
	if meta.Visibility == req.Visibility || (meta.Visibility == "public" && req.Visibility == "family") {
		s.writeError(w, fmt.Errorf("%w: entry already has %q visibility or wider", auth.ErrValidation, req.Visibility))
		return
	}
	if meta.CurrentRev != req.ExpectedRevision {
		s.writeError(w, fmt.Errorf("%w: expected revision %d, current is %d", archive.ErrConflict, req.ExpectedRevision, meta.CurrentRev))
		return
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	srcDir := filepath.Dir(filepath.Join(archDir, filepath.FromSlash(meta.Relpath)))
	rawSrc, err := os.ReadFile(filepath.Join(srcDir, "entry.json"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	parsedSrc := archive.ParseEntryForIndex(rawSrc)
	if parsedSrc.Case == archive.ParseCaseUnparseable || parsedSrc.ReadOnly {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}
	srcManifest := parsedSrc.Manifest
	if srcManifest.Encryption != nil && srcManifest.Encryption.Mode != "" && srcManifest.Encryption.Mode != "none" {
		s.writeError(w, fmt.Errorf("%w: encrypted entries cannot be shared in Phase 1", auth.ErrValidation))
		return
	}

	// Only archive-wide entities/shared_events/timestamp links are carried to the shared copy.
	allowedEnts := map[string]bool{}
	eRows, err := s.db.QueryContext(r.Context(), `SELECT id FROM entities WHERE archive_id = ? AND visibility = 'archive'`, acc.ArchiveID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	for eRows.Next() {
		var id string
		if eRows.Scan(&id) == nil {
			allowedEnts[id] = true
		}
	}
	_ = eRows.Close()

	keepEvent := false
	if srcManifest.SharedEventID != nil {
		var vis string
		if s.db.QueryRowContext(r.Context(), `SELECT visibility FROM shared_events WHERE id = ? AND archive_id = ?`, *srcManifest.SharedEventID, acc.ArchiveID).Scan(&vis) == nil && vis == "archive" {
			keepEvent = true
		}
	}

	allowedTSRefs := map[string]bool{}
	for _, ln := range srcManifest.Links {
		if strings.HasPrefix(ln.Ref, "timestamp:") && s.isRefArchiveVisible(r.Context(), acc.ArchiveID, ln.Ref) {
			allowedTSRefs[ln.Ref] = true
		}
	}
	allowedExt := map[string]bool{}
	for _, ref := range req.AllowedExternalRefs {
		allowedExt[ref] = true
	}

	shareOpts := archive.ShareOptions{
		TargetVisibility:     req.Visibility,
		AllowedEntityIDs:     allowedEnts,
		KeepSharedEvent:      keepEvent,
		AllowedTimeStampRefs: allowedTSRefs,
		AllowedExternalRefs:  allowedExt,
		CreatedByUsername:    p.Username,
		CreatedUTC:           s.now().Format(time.RFC3339),
	}

	// Should-Fix: re-sharing revises the existing active shared copy rather than duplicating it.
	var existingID, existingOwner, existingRel, existingUnlock, existingDel string
	var existingRev, existingRO, existingAgentHidden int
	findErr := s.db.QueryRowContext(r.Context(),
		`SELECT id, owner_user_id, manifest_relpath, current_revision, read_only,
		        COALESCE(unlock_at_utc, ''), COALESCE(deleted_utc, ''), hidden_from_agents
		   FROM entries
		  WHERE archive_id = ? AND shared_from_entry_id = ? AND visibility = ? AND deleted_utc IS NULL
		  LIMIT 1`,
		acc.ArchiveID, entryID, req.Visibility,
	).Scan(&existingID, &existingOwner, &existingRel, &existingRev, &existingRO, &existingUnlock, &existingDel, &existingAgentHidden)

	var destDir, resultSHA string
	var copied archive.EntryManifest
	var sharedSnap *archive.EntryDirSnapshot
	isNewSharedDir := false
	statusCode := http.StatusCreated
	if findErr == nil {
		if existingRO == 1 {
			s.writeError(w, archive.ErrReadOnlyEntry)
			return
		}
		if existingID != entryID {
			defer s.locker.Lock(existingID)()
		}
		destDir = filepath.Dir(filepath.Join(archDir, filepath.FromSlash(existingRel)))
		copied, resultSHA, sharedSnap, err = archive.ReviseSharedCopy(srcDir, destDir, existingRev, shareOpts)
		if err != nil {
			s.writeError(w, err)
			return
		}
		statusCode = http.StatusOK
	} else if errors.Is(findErr, sql.ErrNoRows) {
		destDir, copied, resultSHA, err = archive.ShareEntryCopy(archDir, srcDir, shareOpts)
		if err != nil {
			s.writeError(w, err)
			return
		}
		existingOwner = p.UserID
		isNewSharedDir = true
	} else {
		s.writeError(w, findErr)
		return
	}

	committed := false
	defer func() {
		if !committed {
			if isNewSharedDir {
				_ = archive.RemoveEntryDirAndEmptyYear(destDir)
			} else if sharedSnap != nil {
				sharedSnap.Rollback(destDir, destDir)
			}
		}
	}()

	var st archive.EntryState
	if rawSt, err := os.ReadFile(filepath.Join(destDir, "entry.state.json")); err == nil {
		_ = archive.DecodeJSONUseNumber(rawSt, &st)
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.indexEntryInTx(r.Context(), tx, acc.ArchiveID, archDir, destDir, copied, st, resultSHA, existingOwner, p.UserID); err != nil {
		s.writeError(w, err)
		return
	}
	if err := archive.EnqueueEntryJobsInTx(r.Context(), tx, copied, st, resultSHA, s.cfg.OTSEnabled, s.now().UTC()); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.enqueueWorldPromoteForEntryInTx(r.Context(), tx, acc.ArchiveID, acc.Slug, copied, st, s.now().UTC()); err != nil {
		s.writeError(w, err)
		return
	}
	if !isNewSharedDir {
		nowStr := s.now().UTC().Format(time.RFC3339)
		var afterVis, afterUnlock, afterDeleted string
		var afterAgentHidden int
		if err := tx.QueryRowContext(r.Context(),
			`SELECT visibility, COALESCE(unlock_at_utc, ''), COALESCE(deleted_utc, ''), hidden_from_agents FROM entries WHERE id = ?`,
			existingID,
		).Scan(&afterVis, &afterUnlock, &afterDeleted, &afterAgentHidden); err != nil {
			s.writeError(w, err)
			return
		}
		narrowed := archive.OthersCouldSee(req.Visibility, existingUnlock, existingDel, nowStr) &&
			!archive.OthersCouldSee(afterVis, afterUnlock, afterDeleted, nowStr)
		owner := existingOwner
		if narrowed {
			if err := archive.RecordRemovalTx(r.Context(), tx, existingID, acc.ArchiveID, &owner, req.Visibility, "narrowed", false, existingAgentHidden == 1, nowStr); err != nil {
				s.writeError(w, err)
				return
			}
		} else if afterAgentHidden == 1 && existingAgentHidden == 0 && afterDeleted == "" {
			locked := !archive.OthersCouldSee(afterVis, afterUnlock, afterDeleted, nowStr)
			if err := archive.RecordRemovalTx(r.Context(), tx, existingID, acc.ArchiveID, &owner, afterVis, "narrowed", locked, false, nowStr); err != nil {
				s.writeError(w, err)
				return
			}
		}
	}
	if err := tx.Commit(); err != nil {
		s.writeError(w, err)
		return
	}
	committed = true
	s.writeJSON(w, statusCode, copied)
}

func (s *Server) indexEntryInTx(
	ctx context.Context,
	tx *sql.Tx,
	archiveID, archDir, entryDir string,
	m archive.EntryManifest,
	st archive.EntryState,
	shaHex, ownerUID, actorUID string,
) error {
	return archive.IndexEntryInTx(ctx, tx, archive.IndexEntryOptions{
		DataDir:     s.cfg.DataDir,
		ArchiveID:   archiveID,
		ArchDir:     archDir,
		EntryDir:    entryDir,
		Manifest:    m,
		State:       st,
		ManifestSHA: shaHex,
		OwnerUserID: ownerUID,
		ActorUserID: actorUID,
	})
}

func (s *Server) applyEntryPatch(next *archive.EntryManifest, body []byte, rawFields map[string]json.RawMessage) error {
	var p struct {
		Type           *string             `json:"type"`
		Provenance     *string             `json:"provenance"`
		AuthorEntityID *string             `json:"author_entity_id"`
		Visibility     *string             `json:"visibility"`
		Unlock         *archive.UnlockInfo `json:"unlock"`
		Times          *struct {
			RecordedUTC      *string `json:"recorded_utc"`
			RecordedTimezone *string `json:"recorded_timezone"`
			DateAbout        *struct {
				DateSort     *string `json:"date_sort"`
				DateStart    *string `json:"date_start"`
				DateEnd      *string `json:"date_end"`
				Precision    *string `json:"precision"`
				Timezone     *string `json:"timezone"`
				DisplayLabel *string `json:"display_label"`
			} `json:"date_about"`
		} `json:"times"`
		Title                 *string               `json:"title"`
		Body                  *string               `json:"body"`
		BodyFormat            *string               `json:"body_format"`
		HiddenFromAgents      *bool                 `json:"hidden_from_agents"`
		Caption               *string               `json:"caption"`
		Location              *archive.LocationInfo `json:"location"`
		Tags                  *[]string             `json:"tags"`
		EntityIDs             *[]string             `json:"entity_ids"`
		SharedEventID         *string               `json:"shared_event_id"`
		Links                 *[]archive.RecordLink `json:"links"`
		Sources               *[]archive.SourceRef  `json:"sources"`
		TranscriptCorrections map[string]string     `json:"transcript_corrections"`
		Extensions            map[string]any        `json:"extensions"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return auth.ErrInvalidBody
	}
	if p.Type != nil {
		next.Type = *p.Type
	}
	if p.Provenance != nil {
		next.Provenance = *p.Provenance
	}
	if _, ok := rawFields["author_entity_id"]; ok {
		next.AuthorEntityID = p.AuthorEntityID
	}
	if p.Visibility != nil {
		next.Visibility = *p.Visibility
	}
	if p.Unlock != nil {
		next.Unlock = *p.Unlock
	}
	if p.Times != nil {
		if p.Times.RecordedUTC != nil {
			next.Times.RecordedUTC = *p.Times.RecordedUTC
		}
		if p.Times.RecordedTimezone != nil {
			next.Times.RecordedTimezone = *p.Times.RecordedTimezone
		}
		if da := p.Times.DateAbout; da != nil {
			prevSort := next.Times.DateAbout.DateSort
			if da.DateSort != nil {
				next.Times.DateAbout.DateSort = *da.DateSort
				if da.DateStart == nil && (next.Times.DateAbout.DateStart == "" || next.Times.DateAbout.DateStart == prevSort) {
					next.Times.DateAbout.DateStart = *da.DateSort
				}
				if da.DateEnd == nil && (next.Times.DateAbout.DateEnd == "" || next.Times.DateAbout.DateEnd == prevSort) {
					next.Times.DateAbout.DateEnd = *da.DateSort
				}
			}
			if da.DateStart != nil {
				next.Times.DateAbout.DateStart = *da.DateStart
			}
			if da.DateEnd != nil {
				next.Times.DateAbout.DateEnd = *da.DateEnd
			}
			if da.Precision != nil {
				next.Times.DateAbout.Precision = *da.Precision
			}
			if da.Timezone != nil {
				next.Times.DateAbout.Timezone = *da.Timezone
			}
			if da.DisplayLabel != nil {
				next.Times.DateAbout.DisplayLabel = da.DisplayLabel
			}
		}
	}
	if _, ok := rawFields["title"]; ok {
		next.Title = p.Title
	}
	if _, ok := rawFields["body"]; ok {
		next.Body = p.Body
	}
	if _, ok := rawFields["hidden_from_agents"]; ok {
		next.HiddenFromAgents = agentHiddenRaw(p.HiddenFromAgents)
	}
	_, setFormat := rawFields["body_format"]
	if setFormat {
		next.BodyFormat = p.BodyFormat
	}
	if _, setBody := rawFields["body"]; setBody || setFormat {
		// SCHEMA §11.8: a body is checked against the format it will have; a
		// format the request didn't set (even one TimeStamp doesn't know,
		// kept from disk under rule 4) stays as it is.
		if err := checkRichBody(next.Body, next.BodyFormat, setFormat); err != nil {
			return err
		}
	}
	if _, ok := rawFields["caption"]; ok {
		next.Caption = p.Caption
	}
	if p.Location != nil {
		next.Location = *p.Location
	}
	if p.Tags != nil {
		next.Tags = *p.Tags
	}
	if p.EntityIDs != nil {
		next.EntityIDs = *p.EntityIDs
	}
	if _, ok := rawFields["shared_event_id"]; ok {
		next.SharedEventID = p.SharedEventID
	}
	if p.Links != nil {
		next.Links = *p.Links
	}
	if p.Sources != nil {
		next.Sources = *p.Sources
	}
	if _, ok := rawFields["transcript_corrections"]; ok {
		if next.TranscriptCorrections == nil {
			next.TranscriptCorrections = map[string]string{}
		}
		for k, v := range p.TranscriptCorrections {
			next.TranscriptCorrections[k] = v
		}
	}
	if _, ok := rawFields["extensions"]; ok {
		next.Extensions = p.Extensions
	}
	return nil
}

func (s *Server) validateEntryRefs(ctx context.Context, archiveID string, p *auth.Principal, entryVis string, authorEntID *string, entityIDs []string, sharedEventID *string, links []archive.RecordLink) error {
	userID := p.UserID
	allowPriv := p.AllowsVisibility("private")
	allEnts := make([]string, 0, len(entityIDs)+1)
	if authorEntID != nil && *authorEntID != "" {
		allEnts = append(allEnts, *authorEntID)
	}
	allEnts = append(allEnts, entityIDs...)
	for _, eid := range allEnts {
		var vis string
		var owner sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT visibility, owner_user_id FROM entities WHERE id = ? AND archive_id = ?`, eid, archiveID).Scan(&vis, &owner)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: unknown record reference", auth.ErrValidation)
		}
		if err != nil {
			return err
		}
		if vis == "private" {
			if !allowPriv || owner.String != userID {
				return fmt.Errorf("%w: unknown record reference", auth.ErrValidation)
			}
			if entryVis == "family" || entryVis == "public" {
				return fmt.Errorf("%w: unknown record reference", auth.ErrValidation)
			}
		}
	}
	if sharedEventID != nil && *sharedEventID != "" {
		var vis string
		var owner sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT visibility, owner_user_id FROM shared_events WHERE id = ? AND archive_id = ?`, *sharedEventID, archiveID).Scan(&vis, &owner)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: unknown record reference", auth.ErrValidation)
		}
		if err != nil {
			return err
		}
		if vis == "private" {
			if !allowPriv || owner.String != userID {
				return fmt.Errorf("%w: unknown record reference", auth.ErrValidation)
			}
			if entryVis == "family" || entryVis == "public" {
				return fmt.Errorf("%w: unknown record reference", auth.ErrValidation)
			}
		}
	}
	for _, ln := range links {
		if !strings.HasPrefix(ln.Ref, "timestamp:") {
			continue
		}
		if entryVis == "family" || entryVis == "public" {
			if !s.isRefArchiveVisible(ctx, archiveID, ln.Ref) || s.refHiddenFromKey(ctx, archiveID, p, ln.Ref) {
				return fmt.Errorf("%w: unknown record reference", auth.ErrValidation)
			}
		} else {
			if !s.isRefCallerVisible(ctx, archiveID, p, ln.Ref) {
				return fmt.Errorf("%w: unknown record reference", auth.ErrValidation)
			}
		}
	}
	return nil
}

func isValidEntryVisibility(v string) bool {
	return v == "private" || v == "family" || v == "after_death" || v == "public"
}

func (s *Server) isRefArchiveVisible(ctx context.Context, archiveID, ref string) bool {
	parts := strings.SplitN(ref, ":", 3)
	if len(parts) != 3 || parts[0] != "timestamp" {
		return false
	}
	nowStr := s.now().Format(time.RFC3339)
	var vis string
	switch parts[1] {
	case "entry":
		err := s.db.QueryRowContext(ctx,
			`SELECT visibility FROM entries
			  WHERE id = ? AND archive_id = ? AND deleted_utc IS NULL
			    AND (unlock_at_utc IS NULL OR unlock_at_utc <= ?)`,
			parts[2], archiveID, nowStr,
		).Scan(&vis)
		return err == nil && (vis == "family" || vis == "public")
	case "entity":
		err := s.db.QueryRowContext(ctx, `SELECT visibility FROM entities WHERE id = ? AND archive_id = ?`, parts[2], archiveID).Scan(&vis)
		return err == nil && vis == "archive"
	case "event":
		err := s.db.QueryRowContext(ctx, `SELECT visibility FROM shared_events WHERE id = ? AND archive_id = ?`, parts[2], archiveID).Scan(&vis)
		return err == nil && vis == "archive"
	default:
		return false
	}
}

func (s *Server) isRefCallerVisible(ctx context.Context, archiveID string, p *auth.Principal, ref string) bool {
	parts := strings.SplitN(ref, ":", 3)
	if len(parts) != 3 || parts[0] != "timestamp" {
		return false
	}
	nowStr := s.now().Format(time.RFC3339)
	switch parts[1] {
	case "entry":
		visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
		var cnt int
		q := fmt.Sprintf(`SELECT COUNT(*) FROM entries e WHERE e.id = ? AND e.archive_id = ? AND %s`, visCond)
		return s.db.QueryRowContext(ctx, q, append([]any{parts[2], archiveID}, visArgs...)...).Scan(&cnt) == nil && cnt > 0
	case "entity":
		var vis string
		var owner sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT visibility, owner_user_id FROM entities WHERE id = ? AND archive_id = ?`, parts[2], archiveID).Scan(&vis, &owner)
		return err == nil && (vis == "archive" || (vis == "private" && p.AllowsVisibility("private") && owner.String == p.UserID))
	case "event":
		var vis string
		var owner sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT visibility, owner_user_id FROM shared_events WHERE id = ? AND archive_id = ?`, parts[2], archiveID).Scan(&vis, &owner)
		return err == nil && (vis == "archive" || (vis == "private" && p.AllowsVisibility("private") && owner.String == p.UserID))
	default:
		return false
	}
}

func extractExpectedCondition(r *http.Request, rawFields map[string]json.RawMessage) (int, string) {
	if raw, ok := rawFields["expected_revision"]; ok {
		var n int
		if json.Unmarshal(raw, &n) == nil && n > 0 {
			return n, ""
		}
	}
	if h := strings.TrimSpace(r.Header.Get("If-Match")); h != "" {
		h = strings.TrimPrefix(h, "W/")
		h = strings.Trim(strings.TrimSpace(h), `"`)
		if len(h) == 64 && isHexString(h) {
			return 0, strings.ToLower(h)
		}
		if n, err := strconv.Atoi(h); err == nil && n > 0 {
			return n, ""
		}
	}
	return 0, ""
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func isNarrowerOrSameVisibility(cur, next string) bool {
	if cur == next {
		return true
	}
	if cur == "public" {
		return next == "family" || next == "after_death" || next == "private"
	}
	if cur == "family" {
		return next == "after_death" || next == "private"
	}
	if cur == "after_death" {
		return next == "private"
	}
	return false
}

func sanitizeFTSQuery(q string) string {
	fields := strings.Fields(q)
	for i, f := range fields {
		escaped := strings.ReplaceAll(f, `"`, `""`)
		fields[i] = `"` + escaped + `"`
	}
	return strings.Join(fields, " ")
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// checkRichBody enforces SCHEMA §11.8 on a body about to be written. A
// body_format the caller set must be absent/null or "html"; an "html" body
// must be TimeStamp rich text v1. formatFromCaller is false when the format
// was kept from disk, so an unknown kept value is left alone.
func checkRichBody(body, format *string, formatFromCaller bool) error {
	if format == nil {
		return nil
	}
	if *format != richtext.FormatHTML {
		if formatFromCaller {
			return errInvalidRichText
		}
		return nil
	}
	b := ""
	if body != nil {
		b = *body
	}
	if richtext.Validate(b) != nil {
		return errInvalidRichText
	}
	return nil
}
