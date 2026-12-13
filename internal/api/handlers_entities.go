package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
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
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		s.writeError(w, fmt.Errorf("%w: entity name is required", auth.ErrValidation))
		return
	}
	if req.Kind == "" {
		req.Kind = "person"
	}
	if req.Visibility == "" {
		req.Visibility = "archive"
	}
	if req.Visibility != "archive" && req.Visibility != "private" {
		s.writeError(w, fmt.Errorf("%w: visibility must be archive or private", auth.ErrValidation))
		return
	}
	if req.NostrPubkey != nil && strings.TrimSpace(*req.NostrPubkey) != "" {
		norm, err := auth.NormalizePubkey(*req.NostrPubkey)
		if err != nil {
			s.writeError(w, err)
			return
		}
		req.NostrPubkey = &norm
	} else {
		req.NostrPubkey = nil
	}

	u, err := uuid.NewV7()
	if err != nil {
		s.writeError(w, err)
		return
	}
	id := u.String()
	nowStr := s.now().Format(time.RFC3339)
	extBytes, _ := json.Marshal(nonNilJSONMap(req.Extensions))

	var ownerUID *string
	if req.Visibility == "private" {
		ownerUID = &p.UserID
	}
	var bSort, bStart, bEnd, bPrec, bLabel *string
	if req.Birth != nil {
		bSort, bStart, bEnd, bPrec, bLabel = req.Birth.Sort, req.Birth.Start, req.Birth.End, req.Birth.Precision, req.Birth.Label
	}
	var dSort, dStart, dEnd, dPrec, dLabel *string
	if req.Death != nil {
		dSort, dStart, dEnd, dPrec, dLabel = req.Death.Sort, req.Death.Start, req.Death.End, req.Death.Precision, req.Death.Label
	}

	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO entities (
			id, archive_id, kind, visibility, owner_user_id, name, short_name,
			birth_date_sort, birth_date_start, birth_date_end, birth_date_precision, birth_date_label,
			death_date_sort, death_date_start, death_date_end, death_date_precision, death_date_label,
			nostr_pubkey, notes, external_id, extensions_json, created_by_user_id, created_utc
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, acc.ArchiveID, req.Kind, req.Visibility, ownerUID, req.Name, req.ShortName,
		bSort, bStart, bEnd, bPrec, bLabel,
		dSort, dStart, dEnd, dPrec, dLabel,
		req.NostrPubkey, req.Notes, req.ExternalID, string(extBytes), p.UserID, nowStr,
	); err != nil {
		s.writeError(w, err)
		return
	}

	if err := s.syncEntitiesFiles(r.Context(), acc.Slug, acc.ArchiveID); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{
		"id":         id,
		"kind":       req.Kind,
		"visibility": req.Visibility,
		"name":       req.Name,
	})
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
	var vis string
	var ownerUID sql.NullString
	err = s.db.QueryRowContext(r.Context(),
		`SELECT visibility, owner_user_id FROM entities WHERE id = ? AND archive_id = ?`,
		entID, acc.ArchiveID,
	).Scan(&vis, &ownerUID)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if vis == "private" && (!ownerUID.Valid || ownerUID.String != p.UserID) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if _, err := s.db.ExecContext(r.Context(),
		`UPDATE entities SET visibility = 'archive' WHERE id = ? AND archive_id = ?`,
		entID, acc.ArchiveID,
	); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.syncEntitiesFiles(r.Context(), acc.Slug, acc.ArchiveID); err != nil {
		s.writeError(w, err)
		return
	}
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
		        ef.visibility, ef.owner_user_id, et.visibility, et.owner_user_id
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
	}
	out := []linkResp{}
	for rows.Next() {
		var lr linkResp
		var st, en, notes, fv, fo, tv, to sql.NullString
		if err := rows.Scan(&lr.ID, &lr.FromEntityID, &lr.ToEntityID, &lr.Relation, &st, &en, &notes, &fv, &fo, &tv, &to); err != nil {
			s.writeError(w, err)
			return
		}
		if fv.String == "private" && (!allowPriv || fo.String != p.UserID) {
			continue
		}
		if tv.String == "private" && (!allowPriv || to.String != p.UserID) {
			continue
		}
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
	for _, eid := range []string{req.FromEntityID, req.ToEntityID} {
		var vis string
		var owner sql.NullString
		err := s.db.QueryRowContext(r.Context(),
			`SELECT visibility, owner_user_id FROM entities WHERE id = ? AND archive_id = ?`, eid, acc.ArchiveID,
		).Scan(&vis, &owner)
		if errors.Is(err, sql.ErrNoRows) || (vis == "private" && owner.String != p.UserID) {
			s.writeError(w, auth.ErrNotFound)
			return
		}
		if err != nil {
			s.writeError(w, err)
			return
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		s.writeError(w, err)
		return
	}
	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO entity_links (id, archive_id, from_entity_id, to_entity_id, relation, start_date, end_date, notes)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), acc.ArchiveID, req.FromEntityID, req.ToEntityID, req.Relation, req.StartDate, req.EndDate, req.Notes,
	); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.syncEntitiesFiles(r.Context(), acc.Slug, acc.ArchiveID); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{"id": id.String()})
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
		s.writeError(w, err)
		return
	}
	if strings.TrimSpace(req.Title) == "" || req.DateSort == "" {
		s.writeError(w, fmt.Errorf("%w: title and date_sort required", auth.ErrValidation))
		return
	}
	if req.Visibility == "" {
		req.Visibility = "archive"
	}
	if req.Visibility != "archive" && req.Visibility != "private" {
		s.writeError(w, fmt.Errorf("%w: visibility must be archive or private", auth.ErrValidation))
		return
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
	id, err := uuid.NewV7()
	if err != nil {
		s.writeError(w, err)
		return
	}
	var ownerUID *string
	if req.Visibility == "private" {
		ownerUID = &p.UserID
	}
	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO shared_events (id, archive_id, visibility, owner_user_id, title, date_sort, date_start, date_end, date_precision, summary, created_by_user_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), acc.ArchiveID, req.Visibility, ownerUID, req.Title, req.DateSort, req.DateStart, req.DateEnd, req.DatePrecision, req.Summary, p.UserID,
	); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.syncEntitiesFiles(r.Context(), acc.Slug, acc.ArchiveID); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{
		"id":         id.String(),
		"visibility": req.Visibility,
		"title":      req.Title,
	})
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
	var vis string
	var owner sql.NullString
	err = s.db.QueryRowContext(r.Context(),
		`SELECT visibility, owner_user_id FROM shared_events WHERE id = ? AND archive_id = ?`,
		evID, acc.ArchiveID,
	).Scan(&vis, &owner)
	if errors.Is(err, sql.ErrNoRows) || (vis == "private" && owner.String != p.UserID) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if _, err := s.db.ExecContext(r.Context(),
		`UPDATE shared_events SET visibility = 'archive' WHERE id = ? AND archive_id = ?`,
		evID, acc.ArchiveID,
	); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.syncEntitiesFiles(r.Context(), acc.Slug, acc.ArchiveID); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": evID, "visibility": "archive"})
}

// syncEntitiesFiles atomically rewrites entities.json and per-user
// private/<username>/entities.json on disk from SQLite.
func (s *Server) syncEntitiesFiles(ctx context.Context, archiveSlug, archiveID string) error {
	archiveDir := filepath.Join(s.cfg.DataDir, "archives", archiveSlug)
	archFile := archive.EntitiesFile{
		Entities:     []archive.EntityManifest{},
		EntityLinks:  []archive.EntityLinkManifest{},
		SameAs:       []archive.EntitySameAsPair{},
		SharedEvents: []archive.SharedEventManifest{},
	}
	privFiles := map[string]*archive.EntitiesFile{}
	getPriv := func(username string) *archive.EntitiesFile {
		if f, ok := privFiles[username]; ok {
			return f
		}
		f := &archive.EntitiesFile{
			Entities:     []archive.EntityManifest{},
			EntityLinks:  []archive.EntityLinkManifest{},
			SameAs:       []archive.EntitySameAsPair{},
			SharedEvents: []archive.SharedEventManifest{},
		}
		privFiles[username] = f
		return f
	}

	entOwner := map[string]string{} // entity id -> private owner username (empty if archive-wide)

	rows, err := s.db.QueryContext(ctx,
		`SELECT e.id, e.kind, e.visibility, uo.username, e.name, e.short_name,
		        e.birth_date_sort, e.birth_date_start, e.birth_date_end, e.birth_date_precision, e.birth_date_label,
		        e.death_date_sort, e.death_date_start, e.death_date_end, e.death_date_precision, e.death_date_label,
		        ul.username, e.nostr_pubkey, e.notes, e.external_id, e.extensions_json, uc.username, e.drafted_by, e.created_utc
		   FROM entities e
		   LEFT JOIN users uo ON uo.id = e.owner_user_id
		   LEFT JOIN users ul ON ul.id = e.linked_user_id
		   LEFT JOIN users uc ON uc.id = e.created_by_user_id
		  WHERE e.archive_id = ?
		  ORDER BY e.id ASC`,
		archiveID,
	)
	if err != nil {
		return err
	}
	for rows.Next() {
		var em archive.EntityManifest
		var ownerName, shortName, linkedName, nostrPK, notes, extID, createdBy, draftedBy sql.NullString
		var bSort, bStart, bEnd, bPrec, bLabel sql.NullString
		var dSort, dStart, dEnd, dPrec, dLabel sql.NullString
		var extJSON string
		if err := rows.Scan(
			&em.ID, &em.Kind, &em.Visibility, &ownerName, &em.Name, &shortName,
			&bSort, &bStart, &bEnd, &bPrec, &bLabel,
			&dSort, &dStart, &dEnd, &dPrec, &dLabel,
			&linkedName, &nostrPK, &notes, &extID, &extJSON, &createdBy, &draftedBy, &em.CreatedUTC,
		); err != nil {
			_ = rows.Close()
			return err
		}
		if ownerName.Valid {
			em.OwnerUsername = &ownerName.String
		}
		if shortName.Valid {
			em.ShortName = &shortName.String
		}
		if bPrec.Valid {
			em.Birth = nullFuzzyDate(bSort, bStart, bEnd, bPrec, bLabel)
		}
		if dPrec.Valid {
			em.Death = nullFuzzyDate(dSort, dStart, dEnd, dPrec, dLabel)
		}
		if linkedName.Valid {
			em.LinkedUsername = &linkedName.String
		}
		if nostrPK.Valid {
			em.NostrPubkey = &nostrPK.String
		}
		if notes.Valid {
			em.Notes = &notes.String
		}
		if extID.Valid {
			em.ExternalID = &extID.String
		}
		if createdBy.Valid {
			em.CreatedByUsername = &createdBy.String
		}
		if draftedBy.Valid {
			em.DraftedBy = &draftedBy.String
		}
		em.Extensions = map[string]any{}
		_ = json.Unmarshal([]byte(extJSON), &em.Extensions)
		em.Links = []archive.RecordLink{}

		if em.Visibility == "private" && ownerName.Valid {
			entOwner[em.ID] = ownerName.String
			f := getPriv(ownerName.String)
			f.Entities = append(f.Entities, em)
		} else {
			archFile.Entities = append(archFile.Entities, em)
		}
	}
	_ = rows.Close()

	lRows, err := s.db.QueryContext(ctx,
		`SELECT id, from_entity_id, to_entity_id, relation, start_date, end_date, notes
		   FROM entity_links WHERE archive_id = ? ORDER BY id ASC`,
		archiveID,
	)
	if err != nil {
		return err
	}
	for lRows.Next() {
		var el archive.EntityLinkManifest
		var st, en, notes sql.NullString
		if err := lRows.Scan(&el.ID, &el.FromEntityID, &el.ToEntityID, &el.Relation, &st, &en, &notes); err != nil {
			_ = lRows.Close()
			return err
		}
		if st.Valid {
			el.StartDate = &st.String
		}
		if en.Valid {
			el.EndDate = &en.String
		}
		if notes.Valid {
			el.Notes = &notes.String
		}
		if privOwner := entOwner[el.FromEntityID]; privOwner != "" {
			f := getPriv(privOwner)
			f.EntityLinks = append(f.EntityLinks, el)
		} else if privOwner := entOwner[el.ToEntityID]; privOwner != "" {
			f := getPriv(privOwner)
			f.EntityLinks = append(f.EntityLinks, el)
		} else {
			archFile.EntityLinks = append(archFile.EntityLinks, el)
		}
	}
	_ = lRows.Close()

	evRows, err := s.db.QueryContext(ctx,
		`SELECT se.id, se.visibility, uo.username, se.title, se.date_sort, se.date_start, se.date_end, se.date_precision, se.summary, uc.username, se.drafted_by
		   FROM shared_events se
		   LEFT JOIN users uo ON uo.id = se.owner_user_id
		   LEFT JOIN users uc ON uc.id = se.created_by_user_id
		  WHERE se.archive_id = ? ORDER BY se.id ASC`,
		archiveID,
	)
	if err != nil {
		return err
	}
	for evRows.Next() {
		var ev archive.SharedEventManifest
		var ownerName, summary, createdBy, draftedBy sql.NullString
		if err := evRows.Scan(&ev.ID, &ev.Visibility, &ownerName, &ev.Title, &ev.DateSort, &ev.DateStart, &ev.DateEnd, &ev.DatePrecision, &summary, &createdBy, &draftedBy); err != nil {
			_ = evRows.Close()
			return err
		}
		if ownerName.Valid {
			ev.OwnerUsername = &ownerName.String
		}
		if summary.Valid {
			ev.Summary = &summary.String
		}
		if createdBy.Valid {
			ev.CreatedByUsername = &createdBy.String
		}
		if draftedBy.Valid {
			ev.DraftedBy = &draftedBy.String
		}
		ev.Links = []archive.RecordLink{}
		if ev.Visibility == "private" && ownerName.Valid {
			f := getPriv(ownerName.String)
			f.SharedEvents = append(f.SharedEvents, ev)
		} else {
			archFile.SharedEvents = append(archFile.SharedEvents, ev)
		}
	}
	_ = evRows.Close()

	rawArch, err := archive.MarshalCanonical(archFile)
	if err != nil {
		return err
	}
	if err := archive.WriteFileAtomic(filepath.Join(archiveDir, "entities.json"), rawArch, 0o644); err != nil {
		return err
	}

	users := make([]string, 0, len(privFiles))
	for u := range privFiles {
		users = append(users, u)
	}
	sort.Strings(users)
	for _, uname := range users {
		rawPriv, err := archive.MarshalCanonical(privFiles[uname])
		if err != nil {
			return err
		}
		p := filepath.Join(archiveDir, "private", uname, "entities.json")
		if err := archive.WriteFileAtomic(p, rawPriv, 0o644); err != nil {
			return err
		}
	}
	return nil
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
