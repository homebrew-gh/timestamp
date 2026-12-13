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
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
)

func (s *Server) handleListDrafts(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	query := `SELECT id, record_type, target_id, base_revision, content_json, content_encrypted, drafted_by, note, created_utc, updated_utc
	            FROM drafts
	           WHERE user_id = ? AND archive_id = ?`
	args := []any{p.UserID, acc.ArchiveID}
	if dbFilter := strings.TrimSpace(r.URL.Query().Get("drafted_by")); dbFilter != "" {
		query += ` AND drafted_by LIKE ?`
		args = append(args, dbFilter+":%")
	}
	query += ` ORDER BY updated_utc DESC`

	rows, err := s.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	type draftView struct {
		ID               string          `json:"id"`
		RecordType       string          `json:"record_type"`
		TargetID         *string         `json:"target_id"`
		BaseRevision     *int            `json:"base_revision"`
		Content          json.RawMessage `json:"content"`
		ContentEncrypted bool            `json:"content_encrypted"`
		DraftedBy        *string         `json:"drafted_by"`
		Note             *string         `json:"note"`
		CreatedUTC       string          `json:"created_utc"`
		UpdatedUTC       string          `json:"updated_utc"`
	}
	out := []draftView{}
	for rows.Next() {
		var dv draftView
		var targetID, draftedBy, note sql.NullString
		var baseRev sql.NullInt64
		var contentStr string
		var encInt int
		if err := rows.Scan(&dv.ID, &dv.RecordType, &targetID, &baseRev, &contentStr, &encInt, &draftedBy, &note, &dv.CreatedUTC, &dv.UpdatedUTC); err != nil {
			s.writeError(w, err)
			return
		}
		if targetID.Valid {
			dv.TargetID = &targetID.String
		}
		if baseRev.Valid {
			v := int(baseRev.Int64)
			dv.BaseRevision = &v
		}
		dv.Content = json.RawMessage(contentStr)
		dv.ContentEncrypted = encInt == 1
		if draftedBy.Valid {
			dv.DraftedBy = &draftedBy.String
		}
		if note.Valid {
			dv.Note = &note.String
		}
		out = append(out, dv)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"drafts": out})
}

func (s *Server) handleCreateDraft(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if (!p.HasScope("write") && !p.HasScope("draft")) || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req struct {
		RecordType       string          `json:"record_type"`
		TargetID         *string         `json:"target_id"`
		BaseRevision     *int            `json:"base_revision"`
		Content          json.RawMessage `json:"content"`
		ContentEncrypted bool            `json:"content_encrypted"`
		DraftedBy        *string         `json:"drafted_by"`
		Note             *string         `json:"note"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if req.RecordType == "" {
		req.RecordType = "entry"
	}
	if len(req.Content) == 0 {
		req.Content = json.RawMessage("{}")
	}
	if req.RecordType == "entry" && req.TargetID != nil && req.BaseRevision == nil {
		var cur int
		err := s.db.QueryRowContext(r.Context(),
			`SELECT current_revision FROM entries WHERE id = ? AND archive_id = ? AND owner_user_id = ? AND deleted_utc IS NULL`,
			*req.TargetID, acc.ArchiveID, p.UserID,
		).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, auth.ErrNotFound)
			return
		}
		if err != nil {
			s.writeError(w, err)
			return
		}
		req.BaseRevision = &cur
	}

	id, err := uuid.NewV7()
	if err != nil {
		s.writeError(w, err)
		return
	}
	nowStr := s.now().Format(time.RFC3339)
	encInt := 0
	if req.ContentEncrypted {
		encInt = 1
	}
	var tokID *string
	if p.TokenID != "" {
		tokID = &p.TokenID
	}

	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO drafts (id, user_id, archive_id, record_type, target_id, base_revision, content_json, content_encrypted, drafted_by, drafted_by_token_id, note, created_utc, updated_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), p.UserID, acc.ArchiveID, req.RecordType, req.TargetID, req.BaseRevision,
		string(req.Content), encInt, req.DraftedBy, tokID, req.Note, nowStr, nowStr,
	); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			s.writeError(w, fmt.Errorf("%w: an open draft already exists for this record", auth.ErrConflict))
			return
		}
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{
		"id":            id.String(),
		"record_type":   req.RecordType,
		"target_id":     req.TargetID,
		"base_revision": req.BaseRevision,
	})
}

func (s *Server) handleUpdateDraft(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	var req struct {
		Content json.RawMessage `json:"content"`
		Note    *string         `json:"note"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	nowStr := s.now().Format(time.RFC3339)
	res, err := s.db.ExecContext(r.Context(),
		`UPDATE drafts SET content_json = ?, note = COALESCE(?, note), updated_utc = ?
		  WHERE id = ? AND user_id = ? AND archive_id = ?`,
		string(req.Content), req.Note, nowStr, r.PathValue("id"), p.UserID, acc.ArchiveID,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": r.PathValue("id"), "updated_utc": nowStr})
}

func (s *Server) handleDeleteDraft(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	res, err := s.db.ExecContext(r.Context(),
		`DELETE FROM drafts WHERE id = ? AND user_id = ? AND archive_id = ?`,
		r.PathValue("id"), p.UserID, acc.ArchiveID,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDoneDraft(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}

	draftID := r.PathValue("id")
	var recType, contentJSON string
	var targetID, draftedBy sql.NullString
	var baseRev sql.NullInt64
	var contentEnc int
	err = s.db.QueryRowContext(r.Context(),
		`SELECT record_type, target_id, base_revision, content_json, content_encrypted, drafted_by
		   FROM drafts WHERE id = ? AND user_id = ? AND archive_id = ?`,
		draftID, p.UserID, acc.ArchiveID,
	).Scan(&recType, &targetID, &baseRev, &contentJSON, &contentEnc, &draftedBy)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if recType != "entry" || contentEnc == 1 {
		s.writeError(w, fmt.Errorf("%w: phase 1 Done supports unencrypted entry drafts", auth.ErrValidation))
		return
	}

	var draftedPtr *string
	if draftedBy.Valid {
		draftedPtr = &draftedBy.String
	}

	var resultEntry archive.EntryManifest
	if !targetID.Valid {
		var payload createEntryPayload
		if err := json.Unmarshal([]byte(contentJSON), &payload); err != nil {
			s.writeError(w, err)
			return
		}
		m, _, _, err := s.createEntryOnDiskAndDB(r.Context(), acc, p, payload, draftedPtr)
		if err != nil {
			s.writeError(w, err)
			return
		}
		resultEntry = m
	} else {
		if !baseRev.Valid {
			s.writeError(w, fmt.Errorf("%w: missing base_revision on edit draft", auth.ErrValidation))
			return
		}
		rawFields := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(contentJSON), &rawFields); err != nil {
			s.writeError(w, err)
			return
		}
		var relpath, ownerUID string
		err := s.db.QueryRowContext(r.Context(),
			`SELECT manifest_relpath, owner_user_id FROM entries WHERE id = ? AND archive_id = ? AND deleted_utc IS NULL`,
			targetID.String, acc.ArchiveID,
		).Scan(&relpath, &ownerUID)
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, auth.ErrNotFound)
			return
		}
		if ownerUID != p.UserID {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
		entryDir := filepath.Dir(filepath.Join(archDir, filepath.FromSlash(relpath)))
		rawCur, err := os.ReadFile(filepath.Join(entryDir, "entry.json"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		var next archive.EntryManifest
		_ = json.Unmarshal(rawCur, &next)
		if err := s.applyEntryPatch(&next, []byte(contentJSON), rawFields); err != nil {
			s.writeError(w, err)
			return
		}
		nowStr := s.now().Format(time.RFC3339)
		next.Revision.CreatedUTC = nowStr
		next.Revision.CreatedByUsername = p.Username
		next.Revision.DraftedBy = draftedPtr

		// If conflict occurs, draft stays untouched and 409 is returned!
		newSHA, err := archive.ReviseEntry(entryDir, next, int(baseRev.Int64))
		if err != nil {
			s.writeError(w, err)
			return
		}
		rawNew, _ := os.ReadFile(filepath.Join(entryDir, "entry.json"))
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
		if err := tx.Commit(); err != nil {
			s.writeError(w, err)
			return
		}
		resultEntry = next
	}

	if _, err := s.db.ExecContext(r.Context(), `DELETE FROM drafts WHERE id = ? AND user_id = ?`, draftID, p.UserID); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, resultEntry)
}

func (s *Server) handleTimelineWall(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	year := strings.TrimSpace(r.URL.Query().Get("year"))
	if len(year) != 4 {
		year = s.now().Format("2006")
	}
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")

	query := fmt.Sprintf(
		`SELECT e.date_sort, count(*)
		   FROM entries e
		  WHERE e.archive_id = ? AND e.date_sort BETWEEN ? AND ? AND %s
		  GROUP BY e.date_sort
		  ORDER BY e.date_sort ASC`,
		visCond,
	)
	args := append([]any{acc.ArchiveID, year + "-01-01", year + "-12-31"}, visArgs...)
	rows, err := s.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	type dayCount struct {
		Date  string `json:"date"`
		Count int    `json:"count"`
	}
	days := []dayCount{}
	for rows.Next() {
		var d dayCount
		if err := rows.Scan(&d.Date, &d.Count); err != nil {
			s.writeError(w, err)
			return
		}
		days = append(days, d)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"year": year, "days": days})
}

func (s *Server) handleTimelineDial(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	year := strings.TrimSpace(r.URL.Query().Get("year"))
	if year == "" {
		year = "ALL"
	}
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")

	var sb strings.Builder
	args := []any{acc.ArchiveID}
	sb.WriteString(`SELECT e.id, e.date_sort, e.entry_type, e.author_entity_id, e.shared_event_id, e.title
	                  FROM entries e
	                 WHERE e.archive_id = ?`)
	if year != "ALL" && len(year) == 4 {
		sb.WriteString(` AND e.date_sort BETWEEN ? AND ?`)
		args = append(args, year+"-01-01", year+"-12-31")
	}
	sb.WriteString(" AND " + visCond + ` ORDER BY e.date_sort ASC`)
	args = append(args, visArgs...)

	rows, err := s.db.QueryContext(r.Context(), sb.String(), args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	type dialPoint struct {
		ID             string  `json:"id"`
		DateSort       string  `json:"date_sort"`
		Type           string  `json:"type"`
		AuthorEntityID *string `json:"author_entity_id"`
		SharedEventID  *string `json:"shared_event_id"`
		Title          *string `json:"title"`
	}
	points := []dialPoint{}
	for rows.Next() {
		var pt dialPoint
		var aEnt, shEv, title sql.NullString
		if err := rows.Scan(&pt.ID, &pt.DateSort, &pt.Type, &aEnt, &shEv, &title); err != nil {
			s.writeError(w, err)
			return
		}
		if aEnt.Valid {
			pt.AuthorEntityID = &aEnt.String
		}
		if shEv.Valid {
			pt.SharedEventID = &shEv.String
		}
		if title.Valid {
			pt.Title = &title.String
		}
		points = append(points, pt)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"year": year, "entries": points})
}

func (s *Server) handleWorldDate(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	dateStr := r.PathValue("date")
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")

	// Rule 10: a world day is returned ONLY if caller can see at least one entry on dateStr.
	query := fmt.Sprintf(`SELECT count(*) FROM entries e WHERE e.archive_id = ? AND e.date_sort = ? AND %s`, visCond)
	args := append([]any{acc.ArchiveID, dateStr}, visArgs...)
	var visibleCount int
	if err := s.db.QueryRowContext(r.Context(), query, args...).Scan(&visibleCount); err != nil {
		s.writeError(w, err)
		return
	}
	if visibleCount == 0 {
		s.writeJSON(w, http.StatusOK, map[string]any{"utc_date": dateStr, "items": []any{}})
		return
	}
	items, err := s.loadWorldItemsForDate(r.Context(), acc.ArchiveID, dateStr)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"utc_date": dateStr, "items": items})
}

func (s *Server) handleAddPin(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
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
		WorldItemID string `json:"world_item_id"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}

	entryID := r.PathValue("id")
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
	var relpath, ownerUID, vis string
	query := fmt.Sprintf(`SELECT e.manifest_relpath, e.owner_user_id, e.visibility FROM entries e WHERE e.archive_id = ? AND e.id = ? AND %s`, visCond)
	args := append([]any{acc.ArchiveID, entryID}, visArgs...)
	if err := s.db.QueryRowContext(r.Context(), query, args...).Scan(&relpath, &ownerUID, &vis); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, auth.ErrNotFound)
			return
		}
		s.writeError(w, err)
		return
	}
	if ownerUID != p.UserID && vis != "family" && vis != "public" {
		s.writeError(w, auth.ErrForbidden)
		return
	}

	var utcDate string
	err = s.db.QueryRowContext(r.Context(),
		`SELECT utc_date FROM world_items WHERE id = ? AND archive_id = ?`, req.WorldItemID, acc.ArchiveID,
	).Scan(&utcDate)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}

	entryDir := filepath.Dir(filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(relpath)))
	statePath := filepath.Join(entryDir, "entry.state.json")
	var st archive.EntryState
	if rawSt, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(rawSt, &st)
	}
	found := false
	for _, pin := range st.WorldPins {
		if pin.WorldItemID == req.WorldItemID {
			found = true
			break
		}
	}
	if !found {
		st.WorldPins = append(st.WorldPins, archive.WorldPin{
			WorldItemID:      req.WorldItemID,
			UTCDate:          utcDate,
			PinnedByUsername: p.Username,
			PinnedUTC:        nowStr,
		})
	}
	rawSt, _ := archive.MarshalCanonical(st)
	if err := archive.WriteFileAtomic(statePath, rawSt, 0o644); err != nil {
		s.writeError(w, err)
		return
	}

	if _, err := s.db.ExecContext(r.Context(),
		`INSERT OR IGNORE INTO entry_world_pins (entry_id, world_item_id, pinned_by_user_id, created_utc) VALUES (?, ?, ?, ?)`,
		entryID, req.WorldItemID, p.UserID, nowStr,
	); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{"entry_id": entryID, "world_item_id": req.WorldItemID})
}

func (s *Server) handleDeletePin(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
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
	worldItemID := r.PathValue("worldItemId")
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
	var relpath, ownerUID, vis string
	query := fmt.Sprintf(`SELECT e.manifest_relpath, e.owner_user_id, e.visibility FROM entries e WHERE e.archive_id = ? AND e.id = ? AND %s`, visCond)
	args := append([]any{acc.ArchiveID, entryID}, visArgs...)
	if err := s.db.QueryRowContext(r.Context(), query, args...).Scan(&relpath, &ownerUID, &vis); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, auth.ErrNotFound)
			return
		}
		s.writeError(w, err)
		return
	}
	if ownerUID != p.UserID && vis != "family" && vis != "public" {
		s.writeError(w, auth.ErrForbidden)
		return
	}

	entryDir := filepath.Dir(filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(relpath)))
	statePath := filepath.Join(entryDir, "entry.state.json")
	var st archive.EntryState
	if rawSt, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(rawSt, &st)
	}
	kept := make([]archive.WorldPin, 0, len(st.WorldPins))
	for _, pin := range st.WorldPins {
		if pin.WorldItemID != worldItemID {
			kept = append(kept, pin)
		}
	}
	st.WorldPins = kept
	rawSt, _ := archive.MarshalCanonical(st)
	if err := archive.WriteFileAtomic(statePath, rawSt, 0o644); err != nil {
		s.writeError(w, err)
		return
	}
	if _, err := s.db.ExecContext(r.Context(), `DELETE FROM entry_world_pins WHERE entry_id = ? AND world_item_id = ?`, entryID, worldItemID); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) loadWorldItemsForDate(ctx context.Context, archiveID, dateStr string) ([]archive.WorldItemManifest, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, item_time, adapter, edition, topic, headline, summary, ai_generated, source_name, source_url, archive_url, provenance_json
		   FROM world_items WHERE archive_id = ? AND utc_date = ? ORDER BY item_time ASC, id ASC`,
		archiveID, dateStr,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []archive.WorldItemManifest{}
	for rows.Next() {
		var it archive.WorldItemManifest
		var itemTime, edition, summary, srcURL, archURL, provJ sql.NullString
		var aiInt int
		if err := rows.Scan(&it.ID, &itemTime, &it.Adapter, &edition, &it.Topic, &it.Headline, &summary, &aiInt, &it.SourceName, &srcURL, &archURL, &provJ); err != nil {
			return nil, err
		}
		if itemTime.Valid {
			it.ItemTime = &itemTime.String
		}
		if edition.Valid {
			it.Edition = &edition.String
		}
		if summary.Valid {
			it.Summary = &summary.String
		}
		if srcURL.Valid {
			it.SourceURL = &srcURL.String
		}
		if archURL.Valid {
			it.ArchiveURL = &archURL.String
		}
		it.AIGenerated = aiInt == 1
		if provJ.Valid {
			_ = json.Unmarshal([]byte(provJ.String), &it.Provenance)
		}
		items = append(items, it)
	}
	return items, rows.Err()
}
