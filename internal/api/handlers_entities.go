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

func (s *Server) handleListEntities(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	allowPriv := p.AllowsVisibility("private")
	query := `SELECT id, kind, visibility, owner_user_id, name, short_name,
	                 birth_date_sort, birth_date_start, birth_date_end, birth_date_precision, birth_date_label,
	                 death_date_sort, death_date_start, death_date_end, death_date_precision, death_date_label,
	                 nostr_pubkey, notes, external_id, extensions_json, created_utc
	            FROM entities
	           WHERE archive_id = ? AND (visibility = 'archive'`
	args := []any{acc.ArchiveID}
	if allowPriv {
		query += ` OR (visibility = 'private' AND owner_user_id = ?)`
		args = append(args, p.UserID)
	}
	query += `) ORDER BY name ASC`

	rows, err := s.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	type entityResp struct {
		ID         string             `json:"id"`
		Kind       string             `json:"kind"`
		Visibility string             `json:"visibility"`
		Name       string             `json:"name"`
		ShortName  *string            `json:"short_name"`
		Birth      *archive.FuzzyDate `json:"birth"`
		Death      *archive.FuzzyDate `json:"death"`
		Notes      *string            `json:"notes"`
		ExternalID *string            `json:"external_id"`
		CreatedUTC string             `json:"created_utc"`
	}
	out := []entityResp{}
	for rows.Next() {
		var er entityResp
		var ownerUID, shortName, nostrPK, notes, extID sql.NullString
		var bSort, bStart, bEnd, bPrec, bLabel sql.NullString
		var dSort, dStart, dEnd, dPrec, dLabel sql.NullString
		var extJSON string
		if err := rows.Scan(
			&er.ID, &er.Kind, &er.Visibility, &ownerUID, &er.Name, &shortName,
			&bSort, &bStart, &bEnd, &bPrec, &bLabel,
			&dSort, &dStart, &dEnd, &dPrec, &dLabel,
			&nostrPK, &notes, &extID, &extJSON, &er.CreatedUTC,
		); err != nil {
			s.writeError(w, err)
			return
		}
		if shortName.Valid {
			er.ShortName = &shortName.String
		}
		if notes.Valid {
			er.Notes = &notes.String
		}
		if extID.Valid {
			er.ExternalID = &extID.String
		}
		if bPrec.Valid {
			er.Birth = nullFuzzyDate(bSort, bStart, bEnd, bPrec, bLabel)
		}
		if dPrec.Valid {
			er.Death = nullFuzzyDate(dSort, dStart, dEnd, dPrec, dLabel)
		}
		out = append(out, er)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"entities": out})
}

func (s *Server) handleCreateEntity(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	status, out, err := s.createEntityCore(r.Context(), acc, p, body, nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, status, out)
}

// createEntityCore is handleCreateEntity after the route checks, shared with draft Approve
// (SCHEMA §12.1), which passes the proposer as draftedBy.
func (s *Server) createEntityCore(ctx context.Context, acc archiveAccess, p *auth.Principal, body []byte, draftedBy *string) (int, map[string]any, error) {
	var req struct {
		Kind        string             `json:"kind"`
		Visibility  string             `json:"visibility"`
		Name        string             `json:"name"`
		ShortName   *string            `json:"short_name"`
		Birth       *archive.FuzzyDate `json:"birth"`
		Death       *archive.FuzzyDate `json:"death"`
		NostrPubkey *string            `json:"nostr_pubkey"`
		Notes       *string            `json:"notes"`
		ExternalID  *string            `json:"external_id"`
		Extensions  map[string]any     `json:"extensions"`
		Color       json.RawMessage    `json:"color"`
	}
	if err := decodeJSON(body, &req); err != nil {
		return 0, nil, err
	}
	color, err := parseEntityColorArg(req.Color)
	if err != nil {
		return 0, nil, err
	}
	if strings.TrimSpace(req.Name) == "" {
		return 0, nil, fmt.Errorf("%w: entity name is required", auth.ErrValidation)
	}
	if req.Kind == "" {
		req.Kind = "person"
	}
	if req.Visibility == "" {
		req.Visibility = "archive"
	}
	if req.Visibility != "archive" && req.Visibility != "private" {
		return 0, nil, fmt.Errorf("%w: visibility must be archive or private", auth.ErrValidation)
	}
	if req.Visibility == "private" && !p.AllowsVisibility("private") {
		return 0, nil, auth.ErrForbidden
	}
	if err := archive.ValidateEntityInput(req.Kind, req.Visibility, req.Birth, req.Death, nil); err != nil {
		return 0, nil, err
	}
	if req.ExternalID != nil && strings.TrimSpace(*req.ExternalID) != "" {
		ext := strings.TrimSpace(*req.ExternalID)
		req.ExternalID = &ext
	} else {
		req.ExternalID = nil
	}
	if req.NostrPubkey != nil && strings.TrimSpace(*req.NostrPubkey) != "" {
		norm, err := auth.NormalizePubkey(*req.NostrPubkey)
		if err != nil {
			return 0, nil, err
		}
		req.NostrPubkey = &norm
	} else {
		req.NostrPubkey = nil
	}

	u, err := uuid.NewV7()
	if err != nil {
		return 0, nil, err
	}
	id := u.String()
	nowStr := s.now().Format(time.RFC3339)
	extMap := nonNilJSONMap(req.Extensions)
	extBytes, _ := json.Marshal(extMap)

	var ownerUID, ownerUsername *string
	if req.Visibility == "private" {
		ownerUID = &p.UserID
		uname := p.Username
		ownerUsername = &uname
	}
	var bSort, bStart, bEnd, bPrec, bLabel *string
	if req.Birth != nil {
		bSort, bStart, bEnd, bPrec, bLabel = req.Birth.Sort, req.Birth.Start, req.Birth.End, req.Birth.Precision, req.Birth.Label
	}
	var dSort, dStart, dEnd, dPrec, dLabel *string
	if req.Death != nil {
		dSort, dStart, dEnd, dPrec, dLabel = req.Death.Sort, req.Death.Start, req.Death.End, req.Death.Precision, req.Death.Label
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	createdBy := p.Username
	entManifest := archive.EntityManifest{
		ID:                id,
		Kind:              req.Kind,
		Visibility:        req.Visibility,
		OwnerUsername:     ownerUsername,
		Name:              req.Name,
		ShortName:         req.ShortName,
		Birth:             req.Birth,
		Death:             req.Death,
		NostrPubkey:       req.NostrPubkey,
		Notes:             req.Notes,
		ExternalID:        req.ExternalID,
		Extensions:        extMap,
		Links:             []archive.RecordLink{},
		CreatedByUsername: &createdBy,
		DraftedBy:         draftedBy,
		CreatedUTC:        nowStr,
	}
	if color != nil {
		entManifest.Color = archive.NewEntityColor(*color)
	}

	unlock := s.locker.LockArchive(archDir)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	release := func() {
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}

	if req.ExternalID != nil {
		exID, exKind, exName, found, qErr := s.lookupExistingEntityByExternalID(ctx, acc.ArchiveID, req.Visibility, p.UserID, *req.ExternalID)
		if qErr != nil {
			release()
			return 0, nil, qErr
		}
		if found {
			release()
			return http.StatusOK, map[string]any{
				"id":         exID,
				"kind":       exKind,
				"visibility": req.Visibility,
				"name":       exName,
			}, nil
		}
	}

	snapOwner := ""
	if req.Visibility == "private" {
		snapOwner = p.Username
	}
	catSnap := archive.CaptureCatalogSnapshot(archDir, snapOwner, false)
	if err := archive.AddEntityOnDisk(nil, archDir, entManifest); err != nil {
		catSnap.Rollback()
		release()
		return 0, nil, err
	}

	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO entities (
			id, archive_id, kind, visibility, owner_user_id, name, short_name,
			birth_date_sort, birth_date_start, birth_date_end, birth_date_precision, birth_date_label,
			death_date_sort, death_date_start, death_date_end, death_date_precision, death_date_label,
			nostr_pubkey, notes, external_id, extensions_json, created_by_user_id, created_utc, color, drafted_by
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, acc.ArchiveID, req.Kind, req.Visibility, ownerUID, req.Name, req.ShortName,
		bSort, bStart, bEnd, bPrec, bLabel,
		dSort, dStart, dEnd, dPrec, dLabel,
		req.NostrPubkey, req.Notes, req.ExternalID, string(extBytes), p.UserID, nowStr, color, draftedBy,
	); err != nil {
		catSnap.Rollback()
		if req.ExternalID != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
			exID, exKind, exName, found, qErr := s.lookupExistingEntityByExternalID(ctx, acc.ArchiveID, req.Visibility, p.UserID, *req.ExternalID)
			if qErr == nil && found {
				release()
				return http.StatusOK, map[string]any{
					"id":         exID,
					"kind":       exKind,
					"visibility": req.Visibility,
					"name":       exName,
				}, nil
			}
		}
		release()
		return 0, nil, err
	}
	release()
	return http.StatusCreated, map[string]any{
		"id":         id,
		"kind":       req.Kind,
		"visibility": req.Visibility,
		"name":       req.Name,
	}, nil
}

func (s *Server) lookupExistingEntityByExternalID(ctx context.Context, archiveID, visibility, userID, ext string) (id, kind, name string, found bool, err error) {
	if visibility == "archive" {
		err = s.db.QueryRowContext(ctx,
			`SELECT id, kind, name FROM entities WHERE archive_id = ? AND visibility = 'archive' AND external_id = ? LIMIT 1`,
			archiveID, ext,
		).Scan(&id, &kind, &name)
	} else {
		err = s.db.QueryRowContext(ctx,
			`SELECT id, kind, name FROM entities WHERE archive_id = ? AND visibility = 'private' AND owner_user_id = ? AND external_id = ? LIMIT 1`,
			archiveID, userID, ext,
		).Scan(&id, &kind, &name)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", false, nil
	}
	if err != nil {
		return "", "", "", false, err
	}
	return id, kind, name, true, nil
}

func (s *Server) loadVisibleEntity(ctx context.Context, archiveID, entityID string, p *auth.Principal) (vis, ownerUID string, err error) {
	var owner sql.NullString
	err = s.db.QueryRowContext(ctx,
		`SELECT visibility, owner_user_id FROM entities WHERE id = ? AND archive_id = ?`,
		entityID, archiveID,
	).Scan(&vis, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", auth.ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if vis == "private" && (!p.AllowsVisibility("private") || !owner.Valid || owner.String != p.UserID) {
		return "", "", auth.ErrNotFound
	}
	return vis, owner.String, nil
}

func (s *Server) loadVisibleEvent(ctx context.Context, archiveID, eventID string, p *auth.Principal) (vis, ownerUID string, err error) {
	var owner sql.NullString
	err = s.db.QueryRowContext(ctx,
		`SELECT visibility, owner_user_id FROM shared_events WHERE id = ? AND archive_id = ?`,
		eventID, archiveID,
	).Scan(&vis, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", auth.ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if vis == "private" && (!p.AllowsVisibility("private") || !owner.Valid || owner.String != p.UserID) {
		return "", "", auth.ErrNotFound
	}
	return vis, owner.String, nil
}

func (s *Server) handleMakeEntityArchiveWide(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	entID := r.PathValue("id")
	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	unlock := s.locker.LockArchive(archDir)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	release := func() {
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}

	vis, _, err := s.loadVisibleEntity(r.Context(), acc.ArchiveID, entID, p)
	if err != nil {
		release()
		s.writeError(w, err)
		return
	}
	var catSnap *archive.CatalogSnapshot
	if vis == "private" {
		var extID sql.NullString
		if qErr := s.db.QueryRowContext(r.Context(), `SELECT external_id FROM entities WHERE id = ? AND archive_id = ?`, entID, acc.ArchiveID).Scan(&extID); qErr == nil && extID.Valid && extID.String != "" {
			var existingID string
			dErr := s.db.QueryRowContext(r.Context(),
				`SELECT id FROM entities WHERE archive_id = ? AND visibility = 'archive' AND external_id = ? AND id != ? LIMIT 1`,
				acc.ArchiveID, extID.String, entID,
			).Scan(&existingID)
			if dErr == nil && existingID != "" {
				release()
				s.writeJSON(w, http.StatusConflict, map[string]any{"error": "conflict", "existing_id": existingID})
				return
			}
			if dErr != nil && !errors.Is(dErr, sql.ErrNoRows) {
				release()
				s.writeError(w, dErr)
				return
			}
		}
		catSnap = archive.CaptureCatalogSnapshot(archDir, p.Username, false)
		if err := archive.PromoteEntityOnDisk(nil, archDir, p.Username, entID); err != nil {
			catSnap.Rollback()
			release()
			s.writeError(w, err)
			return
		}
	}
	if _, err := s.db.ExecContext(r.Context(),
		`UPDATE entities SET visibility = 'archive' WHERE id = ? AND archive_id = ?`,
		entID, acc.ArchiveID,
	); err != nil {
		catSnap.Rollback()
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			var extID sql.NullString
			if qErr := s.db.QueryRowContext(r.Context(), `SELECT external_id FROM entities WHERE id = ? AND archive_id = ?`, entID, acc.ArchiveID).Scan(&extID); qErr == nil && extID.Valid && extID.String != "" {
				var existingID string
				if dErr := s.db.QueryRowContext(r.Context(),
					`SELECT id FROM entities WHERE archive_id = ? AND visibility = 'archive' AND external_id = ? AND id != ? LIMIT 1`,
					acc.ArchiveID, extID.String, entID,
				).Scan(&existingID); dErr == nil && existingID != "" {
					release()
					s.writeJSON(w, http.StatusConflict, map[string]any{"error": "conflict", "existing_id": existingID})
					return
				}
			}
		}
		release()
		s.writeError(w, err)
		return
	}
	release()
	s.writeJSON(w, http.StatusOK, map[string]any{"id": entID, "visibility": "archive"})
}

func (s *Server) handleListEntityLinks(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	rows, err := s.db.QueryContext(r.Context(),
		`SELECT l.id, l.from_entity_id, l.to_entity_id, l.relation, l.start_date, l.end_date, l.notes,
		        l.visibility, COALESCE(l.owner_user_id, ''), ef.visibility, ef.owner_user_id, et.visibility, et.owner_user_id
		   FROM entity_links l
		   JOIN entities ef ON ef.id = l.from_entity_id
		   JOIN entities et ON et.id = l.to_entity_id
		  WHERE l.archive_id = ?`,
		acc.ArchiveID,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	allowPriv := p.AllowsVisibility("private")
	type linkResp struct {
		ID           string  `json:"id"`
		FromEntityID string  `json:"from_entity_id"`
		ToEntityID   string  `json:"to_entity_id"`
		Relation     string  `json:"relation"`
		StartDate    *string `json:"start_date"`
		EndDate      *string `json:"end_date"`
		Notes        *string `json:"notes"`
		Visibility   string  `json:"visibility"`
	}
	out := []linkResp{}
	for rows.Next() {
		var lr linkResp
		var lVis, lOwner string
		var st, en, notes, fv, fo, tv, to sql.NullString
		if err := rows.Scan(&lr.ID, &lr.FromEntityID, &lr.ToEntityID, &lr.Relation, &st, &en, &notes, &lVis, &lOwner, &fv, &fo, &tv, &to); err != nil {
			s.writeError(w, err)
			return
		}
		if lVis == "private" && (!allowPriv || lOwner != p.UserID) {
			continue
		}
		if fv.String == "private" && (!allowPriv || fo.String != p.UserID) {
			continue
		}
		if tv.String == "private" && (!allowPriv || to.String != p.UserID) {
			continue
		}
		lr.Visibility = lVis
		if st.Valid {
			lr.StartDate = &st.String
		}
		if en.Valid {
			lr.EndDate = &en.String
		}
		if notes.Valid {
			lr.Notes = &notes.String
		}
		out = append(out, lr)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"entity_links": out})
}

func (s *Server) handleCreateEntityLink(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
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
		FromEntityID string  `json:"from_entity_id"`
		ToEntityID   string  `json:"to_entity_id"`
		Relation     string  `json:"relation"`
		StartDate    *string `json:"start_date"`
		EndDate      *string `json:"end_date"`
		Notes        *string `json:"notes"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if strings.TrimSpace(req.Relation) == "" {
		s.writeError(w, fmt.Errorf("%w: relation is required", auth.ErrValidation))
		return
	}
	if req.StartDate != nil && *req.StartDate != "" {
		if len(*req.StartDate) > 128 || strings.ContainsAny(*req.StartDate, "\r\n\x00") {
			s.writeError(w, fmt.Errorf("%w: invalid start_date", auth.ErrValidation))
			return
		}
	}
	if req.EndDate != nil && *req.EndDate != "" {
		if len(*req.EndDate) > 128 || strings.ContainsAny(*req.EndDate, "\r\n\x00") {
			s.writeError(w, fmt.Errorf("%w: invalid end_date", auth.ErrValidation))
			return
		}
	}
	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	unlock := s.locker.LockArchive(archDir)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	release := func() {
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}

	privOwner := ""
	linkVis := "archive"
	var linkOwnerUID *string
	for _, eid := range []string{req.FromEntityID, req.ToEntityID} {
		vis, _, err := s.loadVisibleEntity(r.Context(), acc.ArchiveID, eid, p)
		if err != nil {
			release()
			s.writeError(w, err)
			return
		}
		if vis == "private" {
			privOwner = p.Username
			linkVis = "private"
			uid := p.UserID
			linkOwnerUID = &uid
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		release()
		s.writeError(w, err)
		return
	}
	elManifest := archive.EntityLinkManifest{
		ID:           id.String(),
		FromEntityID: req.FromEntityID,
		ToEntityID:   req.ToEntityID,
		Relation:     req.Relation,
		StartDate:    req.StartDate,
		EndDate:      req.EndDate,
		Notes:        req.Notes,
	}
	catSnap := archive.CaptureCatalogSnapshot(archDir, privOwner, false)
	if err := archive.AddEntityLinkOnDisk(nil, archDir, privOwner, elManifest); err != nil {
		catSnap.Rollback()
		release()
		s.writeError(w, err)
		return
	}
	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO entity_links (id, archive_id, from_entity_id, to_entity_id, relation, start_date, end_date, notes, visibility, owner_user_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), acc.ArchiveID, req.FromEntityID, req.ToEntityID, req.Relation, req.StartDate, req.EndDate, req.Notes, linkVis, linkOwnerUID,
	); err != nil {
		catSnap.Rollback()
		release()
		s.writeError(w, err)
		return
	}
	release()
	s.writeJSON(w, http.StatusCreated, map[string]any{"id": id.String(), "visibility": linkVis})
}

func (s *Server) handleMakeEntityLinkArchiveWide(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	linkID := r.PathValue("id")
	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	unlock := s.locker.LockArchive(archDir)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	release := func() {
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}

	var linkVis, ownerUID, fromVis, toVis string
	err = s.db.QueryRowContext(r.Context(),
		`SELECT l.visibility, COALESCE(l.owner_user_id, ''), ef.visibility, et.visibility
		   FROM entity_links l
		   JOIN entities ef ON ef.id = l.from_entity_id
		   JOIN entities et ON et.id = l.to_entity_id
		  WHERE l.id = ? AND l.archive_id = ?`,
		linkID, acc.ArchiveID,
	).Scan(&linkVis, &ownerUID, &fromVis, &toVis)
	if errors.Is(err, sql.ErrNoRows) {
		release()
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		release()
		s.writeError(w, err)
		return
	}
	if linkVis == "private" && (!p.AllowsVisibility("private") || ownerUID != p.UserID) {
		release()
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if fromVis != "archive" || toVis != "archive" {
		release()
		s.writeError(w, fmt.Errorf("%w: both linked entities must be archive-wide first", auth.ErrValidation))
		return
	}
	var catSnap *archive.CatalogSnapshot
	if linkVis == "private" {
		catSnap = archive.CaptureCatalogSnapshot(archDir, p.Username, false)
		if err := archive.PromoteEntityLinkOnDisk(nil, archDir, p.Username, linkID); err != nil {
			catSnap.Rollback()
			release()
			s.writeError(w, err)
			return
		}
	}
	if _, err := s.db.ExecContext(r.Context(),
		`UPDATE entity_links SET visibility = 'archive', owner_user_id = NULL WHERE id = ? AND archive_id = ?`,
		linkID, acc.ArchiveID,
	); err != nil {
		catSnap.Rollback()
		release()
		s.writeError(w, err)
		return
	}
	release()
	s.writeJSON(w, http.StatusOK, map[string]any{"id": linkID, "visibility": "archive"})
}

func (s *Server) handleListSharedEvents(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	query := `SELECT id, visibility, title, date_sort, date_start, date_end, date_precision, summary
	            FROM shared_events
	           WHERE archive_id = ? AND (visibility = 'archive'`
	args := []any{acc.ArchiveID}
	if p.AllowsVisibility("private") {
		query += ` OR (visibility = 'private' AND owner_user_id = ?)`
		args = append(args, p.UserID)
	}
	query += `) ORDER BY date_sort ASC`

	rows, err := s.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	type eventResp struct {
		ID            string  `json:"id"`
		Visibility    string  `json:"visibility"`
		Title         string  `json:"title"`
		DateSort      string  `json:"date_sort"`
		DateStart     string  `json:"date_start"`
		DateEnd       string  `json:"date_end"`
		DatePrecision string  `json:"date_precision"`
		Summary       *string `json:"summary"`
	}
	out := []eventResp{}
	for rows.Next() {
		var ev eventResp
		var sum sql.NullString
		if err := rows.Scan(&ev.ID, &ev.Visibility, &ev.Title, &ev.DateSort, &ev.DateStart, &ev.DateEnd, &ev.DatePrecision, &sum); err != nil {
			s.writeError(w, err)
			return
		}
		if sum.Valid {
			ev.Summary = &sum.String
		}
		out = append(out, ev)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"shared_events": out})
}

func (s *Server) handleCreateSharedEvent(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	status, out, err := s.createSharedEventCore(r.Context(), acc, p, body, nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, status, out)
}

// createSharedEventCore is handleCreateSharedEvent after the route checks, shared with draft Approve
// (SCHEMA §12.1), which passes the proposer as draftedBy.
func (s *Server) createSharedEventCore(ctx context.Context, acc archiveAccess, p *auth.Principal, body []byte, draftedBy *string) (int, map[string]any, error) {
	var req struct {
		Visibility    string  `json:"visibility"`
		Title         string  `json:"title"`
		DateSort      string  `json:"date_sort"`
		DateStart     string  `json:"date_start"`
		DateEnd       string  `json:"date_end"`
		DatePrecision string  `json:"date_precision"`
		Summary       *string `json:"summary"`
	}
	if err := decodeJSON(body, &req); err != nil {
		return 0, nil, err
	}
	if strings.TrimSpace(req.Title) == "" || req.DateSort == "" {
		return 0, nil, fmt.Errorf("%w: title and date_sort required", auth.ErrValidation)
	}
	if req.Visibility == "" {
		req.Visibility = "archive"
	}
	if req.Visibility != "archive" && req.Visibility != "private" {
		return 0, nil, fmt.Errorf("%w: visibility must be archive or private", auth.ErrValidation)
	}
	if req.Visibility == "private" && !p.AllowsVisibility("private") {
		return 0, nil, auth.ErrForbidden
	}
	if req.DateStart == "" {
		req.DateStart = req.DateSort
	}
	if req.DateEnd == "" {
		req.DateEnd = req.DateSort
	}
	if req.DatePrecision == "" {
		req.DatePrecision = "exact"
	}
	for _, ds := range []string{req.DateSort, req.DateStart, req.DateEnd} {
		if err := archive.ValidateDateYYYYMMDD(ds); err != nil {
			return 0, nil, err
		}
	}
	if req.DateStart > req.DateEnd || req.DateSort < req.DateStart || req.DateSort > req.DateEnd {
		return 0, nil, fmt.Errorf("%w: shared_event requires date_start <= date_sort <= date_end", auth.ErrValidation)
	}
	switch req.DatePrecision {
	case "exact", "month", "season", "year", "range", "approx":
	default:
		return 0, nil, fmt.Errorf("%w: invalid date_precision %q", auth.ErrValidation, req.DatePrecision)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return 0, nil, err
	}
	var ownerUID, ownerUsername *string
	if req.Visibility == "private" {
		ownerUID = &p.UserID
		uname := p.Username
		ownerUsername = &uname
	}
	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	createdBy := p.Username
	evManifest := archive.SharedEventManifest{
		ID:                id.String(),
		Visibility:        req.Visibility,
		OwnerUsername:     ownerUsername,
		Title:             req.Title,
		DateSort:          req.DateSort,
		DateStart:         req.DateStart,
		DateEnd:           req.DateEnd,
		DatePrecision:     req.DatePrecision,
		Summary:           req.Summary,
		Links:             []archive.RecordLink{},
		CreatedByUsername: &createdBy,
		DraftedBy:         draftedBy,
	}
	unlock := s.locker.LockArchive(archDir)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	release := func() {
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}

	snapOwner := ""
	if req.Visibility == "private" {
		snapOwner = p.Username
	}
	catSnap := archive.CaptureCatalogSnapshot(archDir, snapOwner, false)
	if err := archive.AddSharedEventOnDisk(nil, archDir, evManifest); err != nil {
		catSnap.Rollback()
		release()
		return 0, nil, err
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO shared_events (id, archive_id, visibility, owner_user_id, title, date_sort, date_start, date_end, date_precision, summary, created_by_user_id, drafted_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), acc.ArchiveID, req.Visibility, ownerUID, req.Title, req.DateSort, req.DateStart, req.DateEnd, req.DatePrecision, req.Summary, p.UserID, draftedBy,
	); err != nil {
		catSnap.Rollback()
		release()
		return 0, nil, err
	}
	release()
	return http.StatusCreated, map[string]any{
		"id":         id.String(),
		"visibility": req.Visibility,
		"title":      req.Title,
	}, nil
}

func (s *Server) handleMakeEventArchiveWide(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	evID := r.PathValue("id")
	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	unlock := s.locker.LockArchive(archDir)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	release := func() {
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}

	vis, _, err := s.loadVisibleEvent(r.Context(), acc.ArchiveID, evID, p)
	if err != nil {
		release()
		s.writeError(w, err)
		return
	}
	var catSnap *archive.CatalogSnapshot
	if vis == "private" {
		catSnap = archive.CaptureCatalogSnapshot(archDir, p.Username, false)
		if err := archive.PromoteSharedEventOnDisk(nil, archDir, p.Username, evID); err != nil {
			catSnap.Rollback()
			release()
			s.writeError(w, err)
			return
		}
	}
	if _, err := s.db.ExecContext(r.Context(),
		`UPDATE shared_events SET visibility = 'archive' WHERE id = ? AND archive_id = ?`,
		evID, acc.ArchiveID,
	); err != nil {
		catSnap.Rollback()
		release()
		s.writeError(w, err)
		return
	}
	release()
	s.writeJSON(w, http.StatusOK, map[string]any{"id": evID, "visibility": "archive"})
}

func nullFuzzyDate(sortV, startV, endV, precV, labelV sql.NullString) *archive.FuzzyDate {
	fd := &archive.FuzzyDate{}
	if sortV.Valid {
		fd.Sort = &sortV.String
	}
	if startV.Valid {
		fd.Start = &startV.String
	}
	if endV.Valid {
		fd.End = &endV.String
	}
	if precV.Valid {
		fd.Precision = &precV.String
	}
	if labelV.Valid {
		fd.Label = &labelV.String
	}
	return fd
}

func nonNilJSONMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// parseEntityColorArg reads an optional "color" request value (SCHEMA §11.6):
// absent or null is nil; otherwise it must be "#rrggbb" and comes back lowercase.
func parseEntityColorArg(raw json.RawMessage) (*string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%w: color must be a #rrggbb string or null", auth.ErrValidation)
	}
	hex, ok := archive.NormalizeEntityColor(v)
	if !ok {
		return nil, fmt.Errorf("%w: color must be a #rrggbb string or null", auth.ErrValidation)
	}
	return &hex, nil
}

// handlePatchEntity changes an entity's colour, the one field it may change
// today (SCHEMA §11.6). Validation happens before disk; the file write and the
// index update are one request's change, undone together if the index fails.
func (s *Server) handlePatchEntity(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	entityID := r.PathValue("id")
	vis, ownerUID, err := s.loadVisibleEntity(r.Context(), acc.ArchiveID, entityID, p)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if vis == "private" && ownerUID != p.UserID {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	var fields map[string]json.RawMessage
	if err := decodeJSON(body, &fields); err != nil {
		s.writeError(w, err)
		return
	}
	rawColor, ok := fields["color"]
	if !ok || len(fields) != 1 {
		s.writeError(w, fmt.Errorf("%w: only color can be changed", auth.ErrValidation))
		return
	}
	color, err := parseEntityColorArg(rawColor)
	if err != nil {
		s.writeError(w, err)
		return
	}
	ownerName := ""
	if vis == "private" {
		ownerName = p.Username
	}
	var newVal any
	if color != nil {
		newVal = *color
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	unlock := s.locker.LockArchive(archDir)
	defer unlock()
	undo, err := archive.SetEntityFieldOnDisk(nil, archDir, vis, ownerName, entityID, "color", newVal)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if _, err := s.db.ExecContext(r.Context(), `UPDATE entities SET color = ? WHERE id = ? AND archive_id = ?`, color, entityID, acc.ArchiveID); err != nil {
		s.writeError(w, errors.Join(err, undo()))
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": entityID, "color": color})
}

// handleClaimEntity is "this is me" (SCHEMA §11.6): it links the caller, and
// only the caller, to one visible person per archive.
func (s *Server) handleClaimEntity(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	s.claimOrUnclaimEntity(w, r, p, true)
}

// handleUnclaimEntity removes a "this is me" link: the linked user, or the
// archive owner for an archive-wide person (SCHEMA §11.6).
func (s *Server) handleUnclaimEntity(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	s.claimOrUnclaimEntity(w, r, p, false)
}

func (s *Server) claimOrUnclaimEntity(w http.ResponseWriter, r *http.Request, p *auth.Principal, claim bool) {
	ctx := r.Context()
	acc, err := s.requireArchiveAccess(ctx, p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	entityID := r.PathValue("id")
	if _, _, err := s.loadVisibleEntity(ctx, acc.ArchiveID, entityID, p); err != nil {
		s.writeError(w, err)
		return
	}
	if !p.HasScope("write") {
		s.writeError(w, auth.ErrForbidden)
		return
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	unlock := s.locker.LockArchive(archDir)
	defer unlock()
	// Re-read under the lock: the rules are checked against what this request will change.
	vis, _, err := s.loadVisibleEntity(ctx, acc.ArchiveID, entityID, p)
	if err != nil {
		s.writeError(w, err)
		return
	}
	var kind string
	if err := s.db.QueryRowContext(ctx, `SELECT kind FROM entities WHERE id = ? AND archive_id = ?`, entityID, acc.ArchiveID).Scan(&kind); err != nil {
		s.writeError(w, err)
		return
	}
	ownerName := ""
	if vis == "private" {
		ownerName = p.Username
	}
	cur, _, err := archive.EntityFieldOnDisk(archDir, vis, ownerName, entityID, "linked_username")
	if err != nil {
		s.writeError(w, err)
		return
	}
	curName, _ := cur.(string)

	if claim {
		if kind != "person" {
			s.writeError(w, fmt.Errorf("%w: only a person can be claimed", auth.ErrValidation))
			return
		}
		if cur != nil && curName == p.Username {
			s.writeJSON(w, http.StatusOK, map[string]any{"id": entityID, "linked_username": p.Username})
			return
		}
		if cur != nil {
			s.writeError(w, fmt.Errorf("%w: this person is already linked to someone else", auth.ErrConflict))
			return
		}
		visCond, visArgs := visibleEntitySQL(p)
		var n int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM entities ent WHERE ent.archive_id = ? AND ent.linked_user_id = ? AND ent.id <> ? AND `+visCond,
			append([]any{acc.ArchiveID, p.UserID, entityID}, visArgs...)...).Scan(&n); err != nil {
			s.writeError(w, err)
			return
		}
		if n > 0 {
			s.writeError(w, fmt.Errorf("%w: you are already linked to another person in this archive", auth.ErrConflict))
			return
		}
	} else {
		if cur == nil {
			s.writeJSON(w, http.StatusOK, map[string]any{"id": entityID, "linked_username": nil})
			return
		}
		if curName != p.Username && !(acc.Role == "owner" && vis == "archive") {
			s.writeError(w, auth.ErrForbidden)
			return
		}
	}

	var newVal any
	var newUID any
	if claim {
		newVal, newUID = p.Username, p.UserID
	}
	undo, err := archive.SetEntityFieldOnDisk(nil, archDir, vis, ownerName, entityID, "linked_username", newVal)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE entities SET linked_user_id = ? WHERE id = ? AND archive_id = ?`, newUID, entityID, acc.ArchiveID); err != nil {
		s.writeError(w, errors.Join(err, undo()))
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": entityID, "linked_username": newVal})
}
