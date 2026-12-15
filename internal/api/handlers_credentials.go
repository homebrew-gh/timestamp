package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/secrets"
)

type credentialView struct {
	ID           string  `json:"id"`
	OwnerUserID  *string `json:"owner_user_id"`
	ArchiveID    *string `json:"archive_id"`
	Adapter      *string `json:"adapter"`
	Kind         string  `json:"kind"`
	Label        string  `json:"label"`
	NeedsReentry bool    `json:"needs_reentry"`
	CreatedUTC   string  `json:"created_utc"`
	LastUsedUTC  *string `json:"last_used_utc"`
}

func (s *Server) currentDerivedKeys() []*secrets.DerivedKey {
	if s.keyRing == nil {
		return nil
	}
	return s.keyRing.Keys()
}

func (s *Server) handleListCredentials(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	if p.Role != "admin" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	rows, err := s.db.QueryContext(r.Context(),
		`SELECT id, owner_user_id, archive_id, adapter, kind, label, secret_encrypted, created_utc, last_used_utc
		   FROM credentials ORDER BY created_utc DESC, id ASC`,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	type rawCred struct {
		view credentialView
		aad  []byte
		blob []byte
	}
	var rawList []rawCred
	for rows.Next() {
		var it rawCred
		var owner, arch, adapter, lastUsed sql.NullString
		if err := rows.Scan(&it.view.ID, &owner, &arch, &adapter, &it.view.Kind, &it.view.Label, &it.blob, &it.view.CreatedUTC, &lastUsed); err != nil {
			_ = rows.Close()
			s.writeError(w, err)
			return
		}
		if owner.Valid {
			v := owner.String
			it.view.OwnerUserID = &v
		}
		if arch.Valid {
			v := arch.String
			it.view.ArchiveID = &v
		}
		if adapter.Valid {
			v := adapter.String
			it.view.Adapter = &v
		}
		if lastUsed.Valid {
			v := lastUsed.String
			it.view.LastUsedUTC = &v
		}
		it.aad = secrets.CredentialAAD(it.view.ID, owner.String, arch.String, it.view.Kind, adapter.String)
		rawList = append(rawList, it)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		s.writeError(w, err)
		return
	}
	_ = rows.Close()

	keys := s.currentDerivedKeys()
	out := make([]credentialView, len(rawList))
	for i, it := range rawList {
		pt, _, decErr := secrets.OpenBlob(keys, it.aad, it.blob)
		for j := range pt {
			pt[j] = 0
		}
		it.view.NeedsReentry = decErr != nil
		out[i] = it.view
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"credentials": out})
}

func (s *Server) handleCreateCredential(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	if p.Role != "admin" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req struct {
		OwnerUserID *string `json:"owner_user_id"`
		ArchiveID   *string `json:"archive_id"`
		Adapter     *string `json:"adapter"`
		Kind        string  `json:"kind"`
		Label       string  `json:"label"`
		Secret      string  `json:"secret"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	req.Kind = strings.TrimSpace(req.Kind)
	req.Label = strings.TrimSpace(req.Label)
	if req.Kind == "" || req.Label == "" || req.Secret == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "kind, label, and secret are required"})
		return
	}
	ownerStr := trimOptStr(req.OwnerUserID)
	archStr := trimOptStr(req.ArchiveID)
	adapterStr := trimOptStr(req.Adapter)
	if adapterStr != nil && archStr == nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "archive_id is required when adapter is set"})
		return
	}
	if s.keyRing == nil || s.keyRing.Current == nil {
		s.writeError(w, errors.New("server key unavailable"))
		return
	}

	id := uuid.NewString()
	nowStr := s.now().UTC().Format(time.RFC3339)
	aad := secrets.CredentialAAD(id, derefStr(ownerStr), derefStr(archStr), req.Kind, derefStr(adapterStr))
	sealed, err := secrets.SealBlob(s.keyRing.Current, aad, []byte(req.Secret))
	if err != nil {
		s.writeError(w, err)
		return
	}

	_, err = s.db.ExecContext(r.Context(),
		`INSERT INTO credentials (id, owner_user_id, archive_id, adapter, kind, label, secret_encrypted, created_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, nullStr(ownerStr), nullStr(archStr), nullStr(adapterStr), req.Kind, req.Label, sealed, nowStr,
	)
	if err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY") || strings.Contains(err.Error(), "CHECK constraint") {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid credential target"})
			return
		}
		s.writeError(w, err)
		return
	}

	s.writeJSON(w, http.StatusCreated, credentialView{
		ID:           id,
		OwnerUserID:  ownerStr,
		ArchiveID:    archStr,
		Adapter:      adapterStr,
		Kind:         req.Kind,
		Label:        req.Label,
		NeedsReentry: false,
		CreatedUTC:   nowStr,
	})
}

func (s *Server) handleUpdateCredential(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	if p.Role != "admin" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	var req struct {
		OwnerUserID *string `json:"owner_user_id"`
		ArchiveID   *string `json:"archive_id"`
		Adapter     *string `json:"adapter"`
		Kind        *string `json:"kind"`
		Label       *string `json:"label"`
		Secret      *string `json:"secret"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if s.keyRing == nil || s.keyRing.Current == nil {
		s.writeError(w, errors.New("server key unavailable"))
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var owner, arch, adapter, lastUsed sql.NullString
	var curKind, curLabel, createdUTC string
	var curBlob []byte
	err = tx.QueryRowContext(r.Context(),
		`SELECT owner_user_id, archive_id, adapter, kind, label, secret_encrypted, created_utc, last_used_utc
		   FROM credentials WHERE id = ?`,
		id,
	).Scan(&owner, &arch, &adapter, &curKind, &curLabel, &curBlob, &createdUTC, &lastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}

	newOwner := nullStrFromNS(owner)
	if req.OwnerUserID != nil {
		newOwner = trimOptStr(req.OwnerUserID)
	}
	newArch := nullStrFromNS(arch)
	if req.ArchiveID != nil {
		newArch = trimOptStr(req.ArchiveID)
	}
	newAdapter := nullStrFromNS(adapter)
	if req.Adapter != nil {
		newAdapter = trimOptStr(req.Adapter)
	}
	if newAdapter != nil && newArch == nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "archive_id is required when adapter is set"})
		return
	}
	newKind := curKind
	if req.Kind != nil {
		k := strings.TrimSpace(*req.Kind)
		if k == "" {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "kind cannot be empty"})
			return
		}
		newKind = k
	}
	newLabel := curLabel
	if req.Label != nil {
		l := strings.TrimSpace(*req.Label)
		if l == "" {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "label cannot be empty"})
			return
		}
		newLabel = l
	}

	aadChanged := derefStr(newOwner) != owner.String || derefStr(newArch) != arch.String || newKind != curKind || derefStr(newAdapter) != adapter.String
	newAAD := secrets.CredentialAAD(id, derefStr(newOwner), derefStr(newArch), newKind, derefStr(newAdapter))

	var newBlob []byte
	var needsReentry bool
	if req.Secret != nil {
		if *req.Secret == "" {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "secret cannot be empty"})
			return
		}
		newBlob, err = secrets.SealBlob(s.keyRing.Current, newAAD, []byte(*req.Secret))
		if err != nil {
			s.writeError(w, err)
			return
		}
		needsReentry = false
	} else {
		oldAAD := secrets.CredentialAAD(id, owner.String, arch.String, curKind, adapter.String)
		pt, _, decErr := secrets.OpenBlob(s.currentDerivedKeys(), oldAAD, curBlob)
		if decErr != nil {
			if aadChanged {
				s.writeJSON(w, http.StatusConflict, map[string]any{"error": "credential needs re-entry before changing binding columns"})
				return
			}
			newBlob = curBlob
			needsReentry = true
		} else {
			newBlob, err = secrets.SealBlob(s.keyRing.Current, newAAD, pt)
			for i := range pt {
				pt[i] = 0
			}
			if err != nil {
				s.writeError(w, err)
				return
			}
			needsReentry = false
		}
	}

	if _, err := tx.ExecContext(r.Context(),
		`UPDATE credentials SET owner_user_id = ?, archive_id = ?, adapter = ?, kind = ?, label = ?, secret_encrypted = ? WHERE id = ?`,
		nullStr(newOwner), nullStr(newArch), nullStr(newAdapter), newKind, newLabel, newBlob, id,
	); err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY") || strings.Contains(err.Error(), "CHECK constraint") {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid credential target"})
			return
		}
		s.writeError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.writeError(w, err)
		return
	}

	s.writeJSON(w, http.StatusOK, credentialView{
		ID:           id,
		OwnerUserID:  newOwner,
		ArchiveID:    newArch,
		Adapter:      newAdapter,
		Kind:         newKind,
		Label:        newLabel,
		NeedsReentry: needsReentry,
		CreatedUTC:   createdUTC,
		LastUsedUTC:  nullStrFromNS(lastUsed),
	})
}

func (s *Server) handleDeleteCredential(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	if p.Role != "admin" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE FROM credentials WHERE id = ?`, id)
	if err != nil {
		s.writeError(w, err)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func trimOptStr(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return nil
	}
	return &v
}

func nullStr(p *string) sql.NullString {
	if p == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *p, Valid: true}
}

func nullStrFromNS(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}
