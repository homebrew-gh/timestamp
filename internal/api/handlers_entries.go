package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/db"
)

type createEntryPayload struct {
	Type           string                `json:"type"`
	Provenance     string                `json:"provenance"`
	AuthorEntityID *string               `json:"author_entity_id"`
	Visibility     string                `json:"visibility"`
	Unlock         archive.UnlockInfo    `json:"unlock"`
	Times          archive.TimesInfo     `json:"times"`
	Title          *string               `json:"title"`
	Body           *string               `json:"body"`
	Caption        *string               `json:"caption"`
	Location       archive.LocationInfo  `json:"location"`
	Tags           []string              `json:"tags"`
	EntityIDs      []string              `json:"entity_ids"`
	SharedEventID  *string               `json:"shared_event_id"`
	Links          []archive.RecordLink  `json:"links"`
	Sources        []archive.SourceRef   `json:"sources"`
	ExternalID     *string               `json:"external_id"`
	Extensions     map[string]any        `json:"extensions"`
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
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, scope)

	var sb strings.Builder
	args := []any{}
	sb.WriteString(`SELECT e.id, e.owner_user_id, u.username, e.entry_type, e.provenance, e.visibility,
	                       e.shared_from_entry_id, e.shared_from_sha256,
	                       e.date_sort, e.date_start, e.date_end, e.date_precision, e.date_timezone, e.date_display_label,
	                       e.recorded_utc, e.recorded_timezone, e.title, e.body, e.caption,
	                       e.location_label, e.tags_json, e.shared_event_id, e.current_revision, e.ots_status
	                  FROM entries e
	                  LEFT JOIN users u ON u.id = e.owner_user_id`)

	ftsQuery := strings.TrimSpace(q.Get("q"))
	if ftsQuery != "" {
		sb.WriteString(` JOIN entries_fts f ON f.entry_id = e.id AND f.archive_id = e.archive_id`)
	}
	if entFilter := strings.TrimSpace(q.Get("entity")); entFilter != "" {
		sb.WriteString(` JOIN entry_entities ee ON ee.entry_id = e.id AND ee.entity_id = ?`)
		args = append(args, entFilter)
	}

	sb.WriteString(` WHERE e.archive_id = ? AND `)
	args = append(args, acc.ArchiveID)
	sb.WriteString(visCond)
	args = append(args, visArgs...)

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
	sb.WriteString(` ORDER BY e.date_sort DESC, e.id DESC LIMIT 200`)

	rows, err := s.db.QueryContext(r.Context(), sb.String(), args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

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
		Caption          *string  `json:"caption"`
		LocationLabel    *string  `json:"location_label"`
		Tags             []string `json:"tags"`
		SharedEventID    *string  `json:"shared_event_id"`
		CurrentRevision  int      `json:"current_revision"`
		OTSStatus        string   `json:"ots_status"`
	}
	out := []entrySummary{}
	for rows.Next() {
		var it entrySummary
		var ownerUID, ownerName, sharedFromID, sharedFromSHA, dateTZ, dispLabel, recTZ, title, body, caption, locLabel, tagsJ, sharedEv sql.NullString
		if err := rows.Scan(
			&it.ID, &ownerUID, &ownerName, &it.Type, &it.Provenance, &it.Visibility,
			&sharedFromID, &sharedFromSHA,
			&it.DateSort, &it.DateStart, &it.DateEnd, &it.DatePrecision, &dateTZ, &dispLabel,
			&it.RecordedUTC, &recTZ, &title, &body, &caption,
			&locLabel, &tagsJ, &sharedEv, &it.CurrentRevision, &it.OTSStatus,
		); err != nil {
			s.writeError(w, err)
			return
		}
		// Keep RecordedTimezone scan aligned: re-assign DateDisplayLabel cleanly!
		if ownerName.Valid {
			it.OwnerUsername = ownerName.String
		}
		if sharedFromID.Valid {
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
		out = append(out, it)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"entries": out})
}

func (s *Server) handleCreateEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req createEntryPayload
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	manifest, st, _, err := s.createEntryOnDiskAndDB(r.Context(), acc, p, req, nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	_ = st
	s.writeJSON(w, http.StatusCreated, manifest)
}

func (s *Server) createEntryOnDiskAndDB(ctx context.Context, acc archiveAccess, p *auth.Principal, req createEntryPayload, draftedBy *string) (archive.EntryManifest, archive.EntryState, string, error) {
	if req.Type == "" {
		req.Type = "text"
	}
	if req.Provenance == "" {
		req.Provenance = "typed"
	}
	if req.Visibility == "" {
		req.Visibility = "private"
	}
	if req.Times.RecordedTimezone == "" {
		req.Times.RecordedTimezone = "UTC"
	}
	if req.Times.DateAbout.Timezone == "" {
		req.Times.DateAbout.Timezone = req.Times.RecordedTimezone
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
	if !p.AllowsVisibility(req.Visibility) {
		return archive.EntryManifest{}, archive.EntryState{}, "", auth.ErrForbidden
	}

	if err := s.validateEntryRefs(ctx, acc.ArchiveID, p.UserID, req.Visibility, req.AuthorEntityID, req.EntityIDs, req.SharedEventID); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", err
	}

	nowStr := s.now().Format(time.RFC3339)
	if req.Times.RecordedUTC == "" {
		req.Times.RecordedUTC = nowStr
	}

	m := archive.EntryManifest{
		ArchiveID: acc.ArchiveID,
		Revision: archive.RevisionInfo{
			CreatedUTC:        nowStr,
			CreatedByUsername: p.Username,
			DraftedBy:         draftedBy,
		},
		Type:           req.Type,
		Provenance:     req.Provenance,
		OwnerUsername:  p.Username,
		AuthorEntityID: req.AuthorEntityID,
		Visibility:     req.Visibility,
		Unlock:         req.Unlock,
		Times:          req.Times,
		Title:          req.Title,
		Body:           req.Body,
		Caption:        req.Caption,
		Location:       req.Location,
		Tags:           req.Tags,
		EntityIDs:      req.EntityIDs,
		SharedEventID:  req.SharedEventID,
		Links:          req.Links,
		Sources:        req.Sources,
		Media:          []archive.MediaManifest{},
		ExternalID:     req.ExternalID,
		Extensions:     req.Extensions,
	}

	// Idempotent external_id retry check per SCHEMA.md §2.
	if m.ExternalID != nil && *m.ExternalID != "" {
		var existingRelpath string
		err := s.db.QueryRowContext(ctx,
			`SELECT manifest_relpath FROM entries WHERE archive_id = ? AND external_id = ? AND deleted_utc IS NULL`,
			acc.ArchiveID, *m.ExternalID,
		).Scan(&existingRelpath)
		if err == nil {
			absPath := filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(existingRelpath))
			if raw, rErr := os.ReadFile(absPath); rErr == nil {
				var cur archive.EntryManifest
				if json.Unmarshal(raw, &cur) == nil {
					return cur, archive.EntryState{}, filepath.Dir(absPath), nil
				}
			}
		}
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	entryDir, shaHex, err := archive.WriteNewEntry(archDir, m, archive.EntryState{})
	if err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", err
	}
	// Reload canonical entry.json so assigned ID / normalized fields match disk verbatim.
	raw, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
	if err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", err
	}
	var st archive.EntryState
	if rawSt, err := os.ReadFile(filepath.Join(entryDir, "entry.state.json")); err == nil {
		_ = json.Unmarshal(rawSt, &st)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", err
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.indexEntryInTx(ctx, tx, acc.ArchiveID, archDir, entryDir, m, st, shaHex, p.UserID, p.UserID); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return archive.EntryManifest{}, archive.EntryState{}, "", err
	}
	return m, st, entryDir, nil
}

func (s *Server) handleGetEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	entryID := r.PathValue("id")
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")

	var relpath, otsStatus, dateSort string
	var curRev int
	query := fmt.Sprintf(
		`SELECT e.manifest_relpath, e.current_revision, e.ots_status, e.date_sort
		   FROM entries e
		  WHERE e.archive_id = ? AND e.id = ? AND %s`,
		visCond,
	)
	args := append([]any{acc.ArchiveID, entryID}, visArgs...)
	err = s.db.QueryRowContext(r.Context(), query, args...).Scan(&relpath, &curRev, &otsStatus, &dateSort)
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
	var m archive.EntryManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		s.writeError(w, err)
		return
	}
	var st archive.EntryState
	if rawSt, err := os.ReadFile(filepath.Join(filepath.Dir(absPath), "entry.state.json")); err == nil {
		_ = json.Unmarshal(rawSt, &st)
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
		if dBy.Valid {
			rv.DraftedBy = &dBy.String
		}
		revs = append(revs, rv)
	}
	_ = revRows.Close()

	worldItems, _ := s.loadWorldItemsForDate(r.Context(), acc.ArchiveID, dateSort)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"entry":      m,
		"state":      st,
		"revisions":  revs,
		"world_day":  worldItems,
		"world_pins": st.WorldPins,
	})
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
	expectedRev := extractExpectedRevision(r, rawFields)
	if expectedRev <= 0 {
		s.writeError(w, fmt.Errorf("%w: expected_revision is required", auth.ErrValidation))
		return
	}

	entryID := r.PathValue("id")
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
	var relpath, ownerUID, curVis string
	var curRev int
	query := fmt.Sprintf(`SELECT e.manifest_relpath, e.owner_user_id, e.visibility, e.current_revision FROM entries e WHERE e.archive_id = ? AND e.id = ? AND %s`, visCond)
	args := append([]any{acc.ArchiveID, entryID}, visArgs...)
	if err := s.db.QueryRowContext(r.Context(), query, args...).Scan(&relpath, &ownerUID, &curVis, &curRev); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, auth.ErrNotFound)
			return
		}
		s.writeError(w, err)
		return
	}

	isOwner := ownerUID == p.UserID
	if !isOwner {
		// SCHEMA.md §2: non-owner contributor/owner on a visible family entry may ONLY correct transcripts.
		if curVis != "family" && curVis != "public" {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		for k := range rawFields {
			if k != "expected_revision" && k != "transcript_corrections" {
				s.writeError(w, fmt.Errorf("%w: only the owner may edit %q", auth.ErrForbidden, k))
				return
			}
		}
	}

	absPath := filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(relpath))
	entryDir := filepath.Dir(absPath)
	rawCur, err := os.ReadFile(absPath)
	if err != nil {
		s.writeError(w, err)
		return
	}
	var next archive.EntryManifest
	if err := json.Unmarshal(rawCur, &next); err != nil {
		s.writeError(w, err)
		return
	}

	// Apply requested patches onto next.
	if err := s.applyEntryPatch(&next, body, rawFields); err != nil {
		s.writeError(w, err)
		return
	}
	// Never widen visibility via PATCH (use /share for widening).
	if isNarrowerOrSameVisibility(curVis, next.Visibility) == false {
		s.writeError(w, fmt.Errorf("%w: widening visibility requires POST /share", auth.ErrValidation))
		return
	}
	if err := s.validateEntryRefs(r.Context(), acc.ArchiveID, p.UserID, next.Visibility, next.AuthorEntityID, next.EntityIDs, next.SharedEventID); err != nil {
		s.writeError(w, err)
		return
	}
	next.Revision.CreatedUTC = nowStr
	next.Revision.CreatedByUsername = p.Username
	next.Revision.DraftedBy = nil

	newSHA, err := archive.ReviseEntry(entryDir, next, expectedRev)
	if err != nil {
		s.writeError(w, err)
		return
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	narrowedFromWider := false
	if next.Visibility != curVis {
		movedDir, err := archive.MoveEntryForVisibility(archDir, entryDir, next.Visibility, next.OwnerUsername)
		if err != nil {
			s.writeError(w, err)
			return
		}
		entryDir = movedDir
		if (curVis == "family" || curVis == "public") && (next.Visibility == "private" || next.Visibility == "after_death") {
			narrowedFromWider = true
		}
	}

	// Reload manifest & state and re-index row in SQLite.
	rawNew, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	_ = json.Unmarshal(rawNew, &next)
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

	if err := s.indexEntryInTx(r.Context(), tx, acc.ArchiveID, archDir, entryDir, next, st, newSHA, ownerUID, p.UserID); err != nil {
		s.writeError(w, err)
		return
	}
	if narrowedFromWider {
		remSeq, err := db.NextChangeSeq(r.Context(), tx)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO entry_removals (change_seq, entry_id, archive_id, owner_user_id, was_visibility, reason, removed_utc)
			 VALUES (?, ?, ?, ?, ?, 'narrowed', ?)`,
			remSeq, entryID, acc.ArchiveID, ownerUID, curVis, nowStr,
		); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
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
	entryID := r.PathValue("id")
	var relpath, ownerUID, vis string
	var delUTC sql.NullString
	err = s.db.QueryRowContext(r.Context(),
		`SELECT manifest_relpath, owner_user_id, visibility, deleted_utc FROM entries WHERE archive_id = ? AND id = ?`,
		acc.ArchiveID, entryID,
	).Scan(&relpath, &ownerUID, &vis, &delUTC)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if ownerUID != p.UserID {
		s.writeError(w, auth.ErrForbidden)
		return
	}

	absManifest := filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(relpath))
	entryDir := filepath.Dir(absManifest)
	nowStr := s.now().Format(time.RFC3339)

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	hard := r.URL.Query().Get("hard") == "true"
	if hard {
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM entries_fts WHERE entry_id = ?`, entryID); err != nil {
			s.writeError(w, err)
			return
		}
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM entries WHERE id = ?`, entryID); err != nil {
			s.writeError(w, err)
			return
		}
		remSeq, err := db.NextChangeSeq(r.Context(), tx)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO entry_removals (change_seq, entry_id, archive_id, owner_user_id, was_visibility, reason, removed_utc)
			 VALUES (?, ?, ?, ?, ?, 'hard_delete', ?)`,
			remSeq, entryID, acc.ArchiveID, ownerUID, vis, nowStr,
		); err != nil {
			s.writeError(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			s.writeError(w, err)
			return
		}
		_ = os.RemoveAll(entryDir)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Soft delete: mark deleted_utc in entry.state.json + SQLite, remove from FTS5.
	var st archive.EntryState
	statePath := filepath.Join(entryDir, "entry.state.json")
	if rawSt, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(rawSt, &st)
	}
	st.DeletedUTC = &nowStr
	rawSt, err := archive.MarshalCanonical(st)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := archive.WriteFileAtomic(statePath, rawSt, 0o644); err != nil {
		s.writeError(w, err)
		return
	}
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
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRestoreEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	if p.Role != "admin" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	entryID := r.PathValue("id")
	var relpath, ownerUID, shaHex string
	err = s.db.QueryRowContext(r.Context(),
		`SELECT manifest_relpath, owner_user_id, manifest_sha256 FROM entries WHERE archive_id = ? AND id = ? AND deleted_utc IS NOT NULL`,
		acc.ArchiveID, entryID,
	).Scan(&relpath, &ownerUID, &shaHex)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	absManifest := filepath.Join(archDir, filepath.FromSlash(relpath))
	entryDir := filepath.Dir(absManifest)
	rawM, err := os.ReadFile(absManifest)
	if err != nil {
		s.writeError(w, err)
		return
	}
	var m archive.EntryManifest
	_ = json.Unmarshal(rawM, &m)
	var st archive.EntryState
	statePath := filepath.Join(entryDir, "entry.state.json")
	if rawSt, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(rawSt, &st)
	}
	st.DeletedUTC = nil
	rawSt, _ := archive.MarshalCanonical(st)
	if err := archive.WriteFileAtomic(statePath, rawSt, 0o644); err != nil {
		s.writeError(w, err)
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.indexEntryInTx(r.Context(), tx, acc.ArchiveID, archDir, entryDir, m, st, shaHex, ownerUID, p.UserID); err != nil {
		s.writeError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.writeError(w, err)
		return
	}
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
	if req.ExpectedRevision <= 0 {
		s.writeError(w, fmt.Errorf("%w: expected_revision is required", auth.ErrValidation))
		return
	}

	entryID := r.PathValue("id")
	var relpath, ownerUID string
	var curRev int
	err = s.db.QueryRowContext(r.Context(),
		`SELECT manifest_relpath, owner_user_id, current_revision
		   FROM entries WHERE archive_id = ? AND id = ? AND deleted_utc IS NULL`,
		acc.ArchiveID, entryID,
	).Scan(&relpath, &ownerUID, &curRev)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if ownerUID != p.UserID {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if curRev != req.ExpectedRevision {
		s.writeError(w, fmt.Errorf("%w: expected revision %d, current is %d", archive.ErrConflict, req.ExpectedRevision, curRev))
		return
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	srcDir := filepath.Dir(filepath.Join(archDir, filepath.FromSlash(relpath)))
	rawSrc, err := os.ReadFile(filepath.Join(srcDir, "entry.json"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	var srcManifest archive.EntryManifest
	if err := json.Unmarshal(rawSrc, &srcManifest); err != nil {
		s.writeError(w, err)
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

	destDir, copied, copiedSHA, err := archive.ShareEntryCopy(archDir, srcDir, archive.ShareOptions{
		TargetVisibility:     req.Visibility,
		AllowedEntityIDs:     allowedEnts,
		KeepSharedEvent:      keepEvent,
		AllowedTimeStampRefs: allowedTSRefs,
		AllowedExternalRefs:  allowedExt,
		CreatedByUsername:    p.Username,
		CreatedUTC:           s.now().Format(time.RFC3339),
	})
	if err != nil {
		s.writeError(w, err)
		return
	}

	var st archive.EntryState
	if rawSt, err := os.ReadFile(filepath.Join(destDir, "entry.state.json")); err == nil {
		_ = json.Unmarshal(rawSt, &st)
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.indexEntryInTx(r.Context(), tx, acc.ArchiveID, archDir, destDir, copied, st, copiedSHA, p.UserID, p.UserID); err != nil {
		s.writeError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, copied)
}

func (s *Server) indexEntryInTx(
	ctx context.Context,
	tx *sql.Tx,
	archiveID, archDir, entryDir string,
	m archive.EntryManifest,
	st archive.EntryState,
	shaHex, ownerUID, actorUID string,
) error {
	relManifest, err := filepath.Rel(archDir, filepath.Join(entryDir, "entry.json"))
	if err != nil {
		return err
	}
	relManifest = filepath.ToSlash(relManifest)

	seq, err := db.NextChangeSeq(ctx, tx)
	if err != nil {
		return err
	}

	var sharedFromID, sharedFromSHA *string
	if m.SharedFrom != nil {
		sharedFromID = &m.SharedFrom.EntryID
		sharedFromSHA = &m.SharedFrom.SHA256
	}
	encMode := "none"
	var encPayload *string
	if m.Encryption != nil {
		encMode = m.Encryption.Mode
		encPayload = &m.Encryption.PayloadRelpath
	}

	var tagsJ, sourcesJ *string
	if len(m.Tags) > 0 {
		b, _ := json.Marshal(m.Tags)
		s := string(b)
		tagsJ = &s
	}
	if len(m.Sources) > 0 {
		b, _ := json.Marshal(m.Sources)
		s := string(b)
		sourcesJ = &s
	}
	extB, _ := json.Marshal(nonNilJSONMap(m.Extensions))

	var titleV, bodyV, captionV, locLabel *string
	var locLat, locLon *float64
	if encMode == "none" {
		titleV = m.Title
		bodyV = m.Body
		captionV = m.Caption
		locLabel = m.Location.Label
		locLat = m.Location.Lat
		locLon = m.Location.Lon
	}
	otsStat := st.OTS.Status
	if otsStat == "" {
		otsStat = "none"
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entries (
			id, archive_id, owner_user_id, author_entity_id, shared_event_id,
			entry_type, provenance, visibility, shared_from_entry_id, shared_from_sha256,
			unlock_at_utc, encryption_mode, encrypted_payload_relpath,
			recorded_utc, recorded_timezone, date_sort, date_start, date_end,
			date_precision, date_timezone, date_display_label,
			title, body, caption, location_label, location_lat, location_lon,
			tags_json, sources_json, ots_status, ots_btc_block, ots_verified_utc,
			external_id, extensions_json, manifest_relpath, manifest_sha256,
			current_revision, deleted_utc, change_seq
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			author_entity_id = excluded.author_entity_id,
			shared_event_id = excluded.shared_event_id,
			entry_type = excluded.entry_type,
			provenance = excluded.provenance,
			visibility = excluded.visibility,
			unlock_at_utc = excluded.unlock_at_utc,
			date_sort = excluded.date_sort,
			date_start = excluded.date_start,
			date_end = excluded.date_end,
			date_precision = excluded.date_precision,
			date_timezone = excluded.date_timezone,
			date_display_label = excluded.date_display_label,
			title = excluded.title,
			body = excluded.body,
			caption = excluded.caption,
			location_label = excluded.location_label,
			location_lat = excluded.location_lat,
			location_lon = excluded.location_lon,
			tags_json = excluded.tags_json,
			sources_json = excluded.sources_json,
			ots_status = excluded.ots_status,
			extensions_json = excluded.extensions_json,
			manifest_relpath = excluded.manifest_relpath,
			manifest_sha256 = excluded.manifest_sha256,
			current_revision = excluded.current_revision,
			deleted_utc = excluded.deleted_utc,
			change_seq = excluded.change_seq`,
		m.ID, archiveID, ownerUID, m.AuthorEntityID, m.SharedEventID,
		m.Type, m.Provenance, m.Visibility, sharedFromID, sharedFromSHA,
		m.Unlock.AtUTC, encMode, encPayload,
		m.Times.RecordedUTC, m.Times.RecordedTimezone,
		m.Times.DateAbout.DateSort, m.Times.DateAbout.DateStart, m.Times.DateAbout.DateEnd,
		m.Times.DateAbout.Precision, m.Times.DateAbout.Timezone, m.Times.DateAbout.DisplayLabel,
		titleV, bodyV, captionV, locLabel, locLat, locLon,
		tagsJ, sourcesJ, otsStat, st.OTS.BTCBlock, st.OTS.VerifiedUTC,
		m.ExternalID, string(extB), relManifest, shaHex,
		m.Revision.Version, st.DeletedUTC, seq,
	); err != nil {
		return err
	}

	revID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entry_revisions (id, entry_id, version, manifest_relpath, manifest_sha256, ots_proof_relpath, created_utc, created_by_user_id, drafted_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(entry_id, version) DO UPDATE SET manifest_relpath = excluded.manifest_relpath, manifest_sha256 = excluded.manifest_sha256`,
		revID.String(), m.ID, m.Revision.Version, relManifest, shaHex, st.OTS.ProofRelpath, m.Revision.CreatedUTC, actorUID, m.Revision.DraftedBy,
	); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM entry_entities WHERE entry_id = ?`, m.ID); err != nil {
		return err
	}
	for _, eid := range m.EntityIDs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO entry_entities (entry_id, entity_id, role) VALUES (?, ?, 'mentioned')`, m.ID, eid); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM record_links WHERE from_entry_id = ?`, m.ID); err != nil {
		return err
	}
	for _, ln := range m.Links {
		lid, _ := uuid.NewV7()
		rel := ln.Relation
		if rel == "" {
			rel = "related"
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO record_links (id, archive_id, from_entry_id, to_ref, relation, created_by_user_id, created_utc)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			lid.String(), archiveID, m.ID, ln.Ref, rel, actorUID, m.Revision.CreatedUTC,
		); err != nil {
			return err
		}
	}

	// Refresh FTS5 row.
	if _, err := tx.ExecContext(ctx, `DELETE FROM entries_fts WHERE entry_id = ?`, m.ID); err != nil {
		return err
	}
	if encMode == "none" && st.DeletedUTC == nil {
		var corrSB strings.Builder
		for _, c := range m.TranscriptCorrections {
			corrSB.WriteString(c)
			corrSB.WriteByte(' ')
		}
		tRows, err := tx.QueryContext(ctx, `SELECT transcript_text FROM media_assets WHERE entry_id = ? AND transcript_text IS NOT NULL`, m.ID)
		if err == nil {
			for tRows.Next() {
				var txt string
				if tRows.Scan(&txt) == nil {
					corrSB.WriteString(txt)
					corrSB.WriteByte(' ')
				}
			}
			_ = tRows.Close()
		}
		var worldSB strings.Builder
		wRows, err := tx.QueryContext(ctx, `SELECT headline, summary FROM world_items WHERE archive_id = ? AND utc_date = ?`, archiveID, m.Times.DateAbout.DateSort)
		if err == nil {
			for wRows.Next() {
				var hl string
				var sum sql.NullString
				if wRows.Scan(&hl, &sum) == nil {
					worldSB.WriteString(hl)
					worldSB.WriteByte(' ')
					if sum.Valid {
						worldSB.WriteString(sum.String)
						worldSB.WriteByte(' ')
					}
				}
			}
			_ = wRows.Close()
		}

		if _, err := tx.ExecContext(ctx,
			`INSERT INTO entries_fts (entry_id, archive_id, title, body, caption, transcript_text, location_label, tags_text, world_text)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.ID, archiveID, derefStr(m.Title), derefStr(m.Body), derefStr(m.Caption),
			strings.TrimSpace(corrSB.String()), derefStr(m.Location.Label),
			strings.Join(m.Tags, " "), strings.TrimSpace(worldSB.String()),
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) applyEntryPatch(next *archive.EntryManifest, body []byte, rawFields map[string]json.RawMessage) error {
	var p struct {
		Type                  *string               `json:"type"`
		Provenance            *string               `json:"provenance"`
		AuthorEntityID        *string               `json:"author_entity_id"`
		Visibility            *string               `json:"visibility"`
		Unlock                *archive.UnlockInfo   `json:"unlock"`
		Times                 *archive.TimesInfo    `json:"times"`
		Title                 *string               `json:"title"`
		Body                  *string               `json:"body"`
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
		return fmt.Errorf("%w: %v", auth.ErrValidation, err)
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
		next.Times = *p.Times
	}
	if _, ok := rawFields["title"]; ok {
		next.Title = p.Title
	}
	if _, ok := rawFields["body"]; ok {
		next.Body = p.Body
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

func (s *Server) validateEntryRefs(ctx context.Context, archiveID, userID, entryVis string, authorEntID *string, entityIDs []string, sharedEventID *string) error {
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
			return fmt.Errorf("%w: unknown entity %s", auth.ErrValidation, eid)
		}
		if err != nil {
			return err
		}
		if vis == "private" {
			if owner.String != userID {
				return auth.ErrNotFound
			}
			if entryVis == "family" || entryVis == "public" {
				return fmt.Errorf("%w: family entry cannot reference private entity %s (promote it first)", auth.ErrValidation, eid)
			}
		}
	}
	if sharedEventID != nil && *sharedEventID != "" {
		var vis string
		var owner sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT visibility, owner_user_id FROM shared_events WHERE id = ? AND archive_id = ?`, *sharedEventID, archiveID).Scan(&vis, &owner)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: unknown shared_event %s", auth.ErrValidation, *sharedEventID)
		}
		if err != nil {
			return err
		}
		if vis == "private" {
			if owner.String != userID {
				return auth.ErrNotFound
			}
			if entryVis == "family" || entryVis == "public" {
				return fmt.Errorf("%w: family entry cannot reference private shared_event %s (promote it first)", auth.ErrValidation, *sharedEventID)
			}
		}
	}
	return nil
}

func (s *Server) isRefArchiveVisible(ctx context.Context, archiveID, ref string) bool {
	parts := strings.SplitN(ref, ":", 3)
	if len(parts) != 3 || parts[0] != "timestamp" {
		return false
	}
	var vis string
	switch parts[1] {
	case "entry":
		err := s.db.QueryRowContext(ctx, `SELECT visibility FROM entries WHERE id = ? AND archive_id = ? AND deleted_utc IS NULL`, parts[2], archiveID).Scan(&vis)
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

func extractExpectedRevision(r *http.Request, rawFields map[string]json.RawMessage) int {
	if raw, ok := rawFields["expected_revision"]; ok {
		var n int
		if json.Unmarshal(raw, &n) == nil && n > 0 {
			return n
		}
	}
	if h := strings.TrimSpace(r.Header.Get("If-Match")); h != "" {
		h = strings.Trim(h, `"`)
		if n, err := strconv.Atoi(h); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func isNarrowerOrSameVisibility(cur, next string) bool {
	if cur == next {
		return true
	}
	if cur == "family" || cur == "public" {
		return next == "private" || next == "after_death"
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
