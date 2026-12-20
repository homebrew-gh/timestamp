package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
)

func draftEffectiveVisibility(contentJSON string, targetVis sql.NullString) string {
	var parsed struct {
		Visibility string `json:"visibility"`
	}
	if err := json.Unmarshal([]byte(contentJSON), &parsed); err == nil && parsed.Visibility != "" {
		return parsed.Visibility
	}
	if targetVis.Valid && targetVis.String != "" {
		return targetVis.String
	}
	return "private"
}

func collectDraftUploadIDsJSON(explicit []string, content json.RawMessage) string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range explicit {
		add(id)
	}
	var parsed struct {
		Media []struct {
			UploadID string `json:"upload_id"`
		} `json:"media"`
	}
	if len(content) > 0 && json.Unmarshal(content, &parsed) == nil {
		for _, m := range parsed.Media {
			add(m.UploadID)
		}
	}
	if out == nil {
		return "[]"
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// draftTokenScope limits a token to the drafts it made itself (SCHEMA §12.1):
// a person's drafts are theirs, and one agent's proposals aren't another's.
// It is empty for the person (a session), else the token id; callers add
// a clause that matches every draft when it is empty and else only that token's.
func draftTokenScope(p *auth.Principal) string {
	if p == nil || p.TokenKind == "session" || p.TokenKind == "nip98" {
		return ""
	}
	if p.TokenID == "" {
		return "-" // a token with no id matches no draft
	}
	return p.TokenID
}

// draftRecordTypeOK is what Approve can write (SCHEMA §12.1, §12.4):
// entries, new entities and shared events and edits to them, and links.
func draftRecordTypeOK(recordType string, targetID *string) error {
	switch recordType {
	case "entry", "entity", "shared_event":
		return nil
	case "link":
		if targetID != nil {
			return fmt.Errorf("%w: a link draft has no target_id", auth.ErrValidation)
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown record_type %q", auth.ErrValidation, recordType)
	}
}

func (s *Server) handleListDrafts(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	query := `SELECT d.id, d.record_type, d.target_id, d.base_revision, d.content_json, d.content_encrypted, d.drafted_by, d.note, d.created_utc, d.updated_utc, e.visibility, COALESCE(e.hidden_from_agents, 0)
	            FROM drafts d
	            LEFT JOIN entries e ON e.id = d.target_id AND d.record_type = 'entry'
	           WHERE d.user_id = ? AND d.archive_id = ?`
	scope := draftTokenScope(p)
	query += ` AND (? = '' OR d.drafted_by_token_id = ?)`
	args := []any{p.UserID, acc.ArchiveID, scope, scope}
	switch dbFilter := strings.TrimSpace(r.URL.Query().Get("drafted_by")); dbFilter {
	case "":
	case "any":
		query += ` AND d.drafted_by IS NOT NULL`
	default:
		query += ` AND d.drafted_by LIKE ?`
		args = append(args, dbFilter+":%")
	}
	query += ` ORDER BY d.updated_utc DESC`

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
	type draftRow struct {
		dv                            draftView
		targetID, draftedBy, note, tv sql.NullString
		baseRev                       sql.NullInt64
		content                       string
		enc, targetAgentHidden        int
	}
	var all []draftRow
	for rows.Next() {
		var d draftRow
		if err := rows.Scan(&d.dv.ID, &d.dv.RecordType, &d.targetID, &d.baseRev, &d.content, &d.enc, &d.draftedBy, &d.note, &d.dv.CreatedUTC, &d.dv.UpdatedUTC, &d.tv, &d.targetAgentHidden); err != nil {
			_ = rows.Close()
			s.writeError(w, err)
			return
		}
		all = append(all, d)
	}
	_ = rows.Close()
	out := []draftView{}
	for _, d := range all {
		dv, targetID, draftedBy, note, targetVis, baseRev, contentStr, encInt := d.dv, d.targetID, d.draftedBy, d.note, d.tv, d.baseRev, d.content, d.enc
		if d.dv.RecordType == "entry" && targetID.Valid && p.IsAgentKey() && d.targetAgentHidden != 0 {
			continue
		}
		if d.dv.RecordType == "entry" && targetVis.Valid && !p.AllowsVisibility(targetVis.String) {
			continue
		}
		if !p.AllowsVisibility(s.draftAudience(r.Context(), acc.ArchiveID, d.dv.RecordType, targetID, contentStr, targetVis)) {
			continue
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
		UploadIDs        []string        `json:"upload_ids"`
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
	if err := draftRecordTypeOK(req.RecordType, req.TargetID); err != nil {
		s.writeError(w, err)
		return
	}
	if len(req.Content) == 0 {
		req.Content = json.RawMessage("{}")
	}
	if req.RecordType == "entry" {
		if err := refuseAgentHiddenFromKey(p, req.Content); err != nil {
			s.writeError(w, err)
			return
		}
	}
	var targetVis sql.NullString
	switch {
	case (req.RecordType == "entity" || req.RecordType == "shared_event") && req.TargetID != nil:
		if err := s.checkEditDraft(r.Context(), acc, p, req.RecordType, *req.TargetID, req.Content); err != nil {
			s.writeError(w, err)
			return
		}
	case req.RecordType == "link":
		if _, _, _, err := s.checkLinkDraft(r.Context(), acc, p, req.Content); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if req.RecordType == "entry" && req.TargetID != nil {
		meta, err := s.loadVisibleEntry(r.Context(), acc.ArchiveID, *req.TargetID, p, false)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if meta.OwnerUID != p.UserID {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		targetVis = sql.NullString{String: meta.Visibility, Valid: true}
		if req.BaseRevision == nil {
			req.BaseRevision = &meta.CurrentRev
		}
	}
	var tid sql.NullString
	if req.TargetID != nil {
		tid = sql.NullString{String: *req.TargetID, Valid: true}
	}
	if !p.AllowsVisibility(s.draftAudience(r.Context(), acc.ArchiveID, req.RecordType, tid, string(req.Content), targetVis)) {
		s.writeError(w, auth.ErrForbidden)
		return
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

	uploadIDsJSON := collectDraftUploadIDsJSON(req.UploadIDs, req.Content)
	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO drafts (id, user_id, archive_id, record_type, target_id, base_revision, content_json, content_encrypted, upload_ids_json, drafted_by, drafted_by_token_id, note, created_utc, updated_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), p.UserID, acc.ArchiveID, req.RecordType, req.TargetID, req.BaseRevision,
		string(req.Content), encInt, uploadIDsJSON, serverDraftedBy(p), tokID, req.Note, nowStr, nowStr,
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
	if (!p.HasScope("write") && !p.HasScope("draft")) || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req struct {
		Content   json.RawMessage `json:"content"`
		UploadIDs []string        `json:"upload_ids"`
		Note      *string         `json:"note"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	draftID := r.PathValue("id")
	var oldContent, recType string
	var targetVis, targetID sql.NullString
	var targetAgentHidden int
	err = s.db.QueryRowContext(r.Context(),
		`SELECT d.content_json, d.record_type, d.target_id, e.visibility, COALESCE(e.hidden_from_agents, 0)
		   FROM drafts d
		   LEFT JOIN entries e ON e.id = d.target_id AND d.record_type = 'entry'
		  WHERE d.id = ? AND d.user_id = ? AND d.archive_id = ? AND (? = '' OR d.drafted_by_token_id = ?)`,
		draftID, p.UserID, acc.ArchiveID, draftTokenScope(p), draftTokenScope(p),
	).Scan(&oldContent, &recType, &targetID, &targetVis, &targetAgentHidden)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if (recType == "entry" && targetID.Valid && p.IsAgentKey() && targetAgentHidden != 0) ||
		(targetVis.Valid && !p.AllowsVisibility(targetVis.String)) ||
		!p.AllowsVisibility(s.draftAudience(r.Context(), acc.ArchiveID, recType, targetID, oldContent, targetVis)) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if recType == "entry" {
		if err := refuseAgentHiddenFromKey(p, req.Content); err != nil {
			s.writeError(w, err)
			return
		}
	}
	switch {
	case (recType == "entity" || recType == "shared_event") && targetID.Valid:
		if err := s.checkEditDraft(r.Context(), acc, p, recType, targetID.String, req.Content); err != nil {
			s.writeError(w, err)
			return
		}
	case recType == "link":
		if _, _, _, err := s.checkLinkDraft(r.Context(), acc, p, req.Content); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if !p.AllowsVisibility(s.draftAudience(r.Context(), acc.ArchiveID, recType, targetID, string(req.Content), targetVis)) {
		s.writeError(w, auth.ErrForbidden)
		return
	}

	nowStr := s.now().Format(time.RFC3339)
	uploadIDsJSON := collectDraftUploadIDsJSON(req.UploadIDs, req.Content)
	res, err := s.db.ExecContext(r.Context(),
		`UPDATE drafts SET content_json = ?, upload_ids_json = ?, note = COALESCE(?, note), updated_utc = ?
		  WHERE id = ? AND user_id = ? AND archive_id = ?`,
		string(req.Content), uploadIDsJSON, req.Note, nowStr, draftID, p.UserID, acc.ArchiveID,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": draftID, "updated_utc": nowStr})
}

func (s *Server) handleDeleteDraft(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if (!p.HasScope("write") && !p.HasScope("draft")) || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	draftID := r.PathValue("id")
	var oldContent, recType string
	var targetVis, targetID sql.NullString
	var targetAgentHidden int
	err = s.db.QueryRowContext(r.Context(),
		`SELECT d.content_json, d.record_type, d.target_id, e.visibility, COALESCE(e.hidden_from_agents, 0)
		   FROM drafts d
		   LEFT JOIN entries e ON e.id = d.target_id AND d.record_type = 'entry'
		  WHERE d.id = ? AND d.user_id = ? AND d.archive_id = ? AND (? = '' OR d.drafted_by_token_id = ?)`,
		draftID, p.UserID, acc.ArchiveID, draftTokenScope(p), draftTokenScope(p),
	).Scan(&oldContent, &recType, &targetID, &targetVis, &targetAgentHidden)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if (recType == "entry" && targetID.Valid && p.IsAgentKey() && targetAgentHidden != 0) ||
		(targetVis.Valid && !p.AllowsVisibility(targetVis.String)) ||
		!p.AllowsVisibility(s.draftAudience(r.Context(), acc.ArchiveID, recType, targetID, oldContent, targetVis)) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	res, err := s.db.ExecContext(r.Context(),
		`DELETE FROM drafts WHERE id = ? AND user_id = ? AND archive_id = ?`,
		draftID, p.UserID, acc.ArchiveID,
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
	var targetID, draftedBy, targetVis sql.NullString
	var baseRev, targetRO sql.NullInt64
	var contentEnc, targetAgentHidden int
	err = s.db.QueryRowContext(r.Context(),
		`SELECT d.record_type, d.target_id, d.base_revision, d.content_json, d.content_encrypted, d.drafted_by, e.visibility, e.read_only, COALESCE(e.hidden_from_agents, 0)
		   FROM drafts d
		   LEFT JOIN entries e ON e.id = d.target_id AND d.record_type = 'entry'
		  WHERE d.id = ? AND d.user_id = ? AND d.archive_id = ?`,
		draftID, p.UserID, acc.ArchiveID,
	).Scan(&recType, &targetID, &baseRev, &contentJSON, &contentEnc, &draftedBy, &targetVis, &targetRO, &targetAgentHidden)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if (recType == "entry" && targetID.Valid && p.IsAgentKey() && targetAgentHidden != 0) ||
		(targetVis.Valid && !p.AllowsVisibility(targetVis.String)) ||
		!p.AllowsVisibility(s.draftAudience(r.Context(), acc.ArchiveID, recType, targetID, contentJSON, targetVis)) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if recType == "entry" {
		if err := refuseAgentHiddenFromKey(p, []byte(contentJSON)); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if targetID.Valid && targetRO.Valid && targetRO.Int64 == 1 {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}
	if contentEnc == 1 || draftRecordTypeOK(recType, nil) != nil {
		s.writeError(w, fmt.Errorf("%w: Done supports unencrypted entry, entity, shared event and link drafts", auth.ErrValidation))
		return
	}

	var draftedPtr *string
	if draftedBy.Valid {
		draftedPtr = &draftedBy.String
	} else {
		draftedPtr = serverDraftedBy(p)
	}

	if recType == "link" {
		code, out, err := s.approveLinkDraft(r.Context(), acc, p, draftID, []byte(contentJSON), draftedPtr)
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, code, out)
		return
	}
	if (recType == "entity" || recType == "shared_event") && targetID.Valid {
		// SCHEMA §12.4: Approve runs the edit with every check PATCH runs.
		patch := s.patchEntityCore
		if recType == "shared_event" {
			patch = s.patchEventCore
		}
		out, err := patch(r.Context(), acc, p, targetID.String, []byte(contentJSON))
		if err != nil {
			s.writeError(w, err)
			return
		}
		if err := s.deleteDraft(r.Context(), draftID, p.UserID); err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, out)
		return
	}
	if recType == "entity" || recType == "shared_event" {
		// SCHEMA §12.1: Approve creates the proposed record exactly as its own
		// route would, recording the proposer, then deletes the draft.
		create := s.createEntityCore
		if recType == "shared_event" {
			create = s.createSharedEventCore
		}
		_, out, err := create(r.Context(), acc, p, []byte(contentJSON), draftedPtr)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if _, err := s.db.ExecContext(r.Context(), `DELETE FROM drafts WHERE id = ? AND user_id = ?`, draftID, p.UserID); err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, out)
		return
	}

	var resultEntry archive.EntryManifest
	if !targetID.Valid {
		var payload createEntryPayload
		if err := json.Unmarshal([]byte(contentJSON), &payload); err != nil {
			s.writeError(w, auth.ErrInvalidBody)
			return
		}
		m, _, _, _, err := s.createEntryOnDiskAndDB(r.Context(), acc, p, payload, draftedPtr, draftID)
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
			s.writeError(w, auth.ErrInvalidBody)
			return
		}
		defer s.locker.Lock(targetID.String)()
		next, err := s.reviseEntryCore(r.Context(), acc, p, targetID.String, int(baseRev.Int64), "", []byte(contentJSON), rawFields, draftedPtr, draftID)
		if err != nil {
			s.writeError(w, err)
			return
		}
		resultEntry = next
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
	defer s.locker.Lock(entryID)()
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
	var relpath, ownerUID, vis, entryDateSort string
	var ro int
	query := fmt.Sprintf(`SELECT e.manifest_relpath, e.owner_user_id, e.visibility, e.date_sort, e.read_only FROM entries e WHERE e.archive_id = ? AND e.id = ? AND %s`, visCond)
	args := append([]any{acc.ArchiveID, entryID}, visArgs...)
	if err := s.db.QueryRowContext(r.Context(), query, args...).Scan(&relpath, &ownerUID, &vis, &entryDateSort, &ro); err != nil {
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
	if ro == 1 {
		s.writeError(w, archive.ErrReadOnlyEntry)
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
	if utcDate != entryDateSort {
		s.writeError(w, fmt.Errorf("%w: world_item date %s does not match entry date %s", auth.ErrValidation, utcDate, entryDateSort))
		return
	}

	entryDir := filepath.Dir(filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(relpath)))
	snap, snapErr := archive.CaptureEntryDirSnapshot(entryDir)
	if snapErr != nil {
		s.writeError(w, snapErr)
		return
	}
	if err := archive.UpdateEntryStateAtomic(nil, entryDir, entryID, func(st *archive.EntryState) error {
		for _, pin := range st.WorldPins {
			if pin.WorldItemID == req.WorldItemID {
				return nil
			}
		}
		st.WorldPins = append(st.WorldPins, archive.WorldPin{
			WorldItemID:      req.WorldItemID,
			UTCDate:          utcDate,
			PinnedByUsername: p.Username,
			PinnedUTC:        nowStr,
		})
		return nil
	}); err != nil {
		snap.Rollback(entryDir, entryDir)
		s.writeError(w, err)
		return
	}

	if err := s.execEntryChange(r.Context(), entryID,
		`INSERT OR IGNORE INTO entry_world_pins (entry_id, world_item_id, pinned_by_user_id, created_utc) VALUES (?, ?, ?, ?)`,
		entryID, req.WorldItemID, p.UserID, nowStr,
	); err != nil {
		snap.Rollback(entryDir, entryDir)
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
	defer s.locker.Lock(entryID)()
	worldItemID := r.PathValue("worldItemId")
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
	var relpath, ownerUID, vis string
	var ro int
	query := fmt.Sprintf(`SELECT e.manifest_relpath, e.owner_user_id, e.visibility, e.read_only FROM entries e WHERE e.archive_id = ? AND e.id = ? AND %s`, visCond)
	args := append([]any{acc.ArchiveID, entryID}, visArgs...)
	if err := s.db.QueryRowContext(r.Context(), query, args...).Scan(&relpath, &ownerUID, &vis, &ro); err != nil {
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
	if ro == 1 {
		s.writeError(w, archive.ErrReadOnlyEntry)
		return
	}

	entryDir := filepath.Dir(filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(relpath)))
	if ownerUID != p.UserID {
		var pinnedBy sql.NullString
		err := s.db.QueryRowContext(r.Context(),
			`SELECT COALESCE(pinned_by_user_id, '') FROM entry_world_pins WHERE entry_id = ? AND world_item_id = ?`,
			entryID, worldItemID,
		).Scan(&pinnedBy)
		if err == nil {
			if pinnedBy.String != p.UserID {
				s.writeError(w, auth.ErrForbidden)
				return
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, err)
			return
		}
	}

	snap, snapErr := archive.CaptureEntryDirSnapshot(entryDir)
	if snapErr != nil {
		s.writeError(w, snapErr)
		return
	}
	if err := archive.UpdateEntryStateAtomic(nil, entryDir, entryID, func(st *archive.EntryState) error {
		kept := make([]archive.WorldPin, 0, len(st.WorldPins))
		for _, pin := range st.WorldPins {
			if pin.WorldItemID == worldItemID {
				if ownerUID != p.UserID && pin.PinnedByUsername != p.Username {
					return auth.ErrForbidden
				}
				continue
			}
			kept = append(kept, pin)
		}
		st.WorldPins = kept
		return nil
	}); err != nil {
		snap.Rollback(entryDir, entryDir)
		s.writeError(w, err)
		return
	}
	if err := s.execEntryChange(r.Context(), entryID, `DELETE FROM entry_world_pins WHERE entry_id = ? AND world_item_id = ?`, entryID, worldItemID); err != nil {
		snap.Rollback(entryDir, entryDir)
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

// execEntryChange runs one statement and gives the entry a fresh change
// number in the same transaction (SCHEMA §12.2).
func (s *Server) execEntryChange(ctx context.Context, entryID, query string, args ...any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return err
	}
	if err := archive.BumpEntryChangeTx(ctx, tx, entryID); err != nil {
		return err
	}
	return tx.Commit()
}
