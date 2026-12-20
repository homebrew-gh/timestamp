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
	"github.com/homebrew-gh/timestamp/internal/export"
)

func (s *Server) createArchiveRecord(ctx context.Context, slug, title, kind string, worldEnabled bool, ownerUserID, ownerUsername string) (string, error) {
	if kind == "" {
		kind = "family"
	}
	if strings.TrimSpace(slug) == "" || strings.ContainsAny(slug, `/\`) || slug == "." || slug == ".." || strings.Contains(slug, "..") {
		return "", fmt.Errorf("%w: unsafe archive slug %q", archive.ErrInvalid, slug)
	}
	u, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	id := u.String()
	nowStr := s.now().Format(time.RFC3339)

	// Check before creating on disk so a pre-existing directory is never overwritten or removed on rollback.
	archPath, err := archive.SafeJoinInside(filepath.Join(s.cfg.DataDir, "archives"), slug)
	if err != nil {
		return "", fmt.Errorf("%w: unsafe archive slug %q", archive.ErrInvalid, slug)
	}
	if _, statErr := os.Stat(archPath); statErr == nil {
		return "", fmt.Errorf("%w: archive slug %q already exists", auth.ErrConflict, slug)
	}

	m := archive.ArchiveManifest{
		ID:                  id,
		Slug:                slug,
		Title:               title,
		Kind:                kind,
		WorldContextEnabled: worldEnabled,
		CreatedUTC:          nowStr,
		Members:             []archive.ArchiveMember{{Username: ownerUsername, Role: "owner"}},
		WorldAdapters:       []archive.WorldAdapterManifest{},
	}
	createdDir, err := archive.InitArchive(s.cfg.DataDir, m)
	if err != nil {
		return "", err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(createdDir)
		}
	}()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	wInt := 0
	if worldEnabled {
		wInt = 1
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, slug, title, kind, filepath.ToSlash(filepath.Join("archives", slug)), wInt, nowStr,
	); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "", fmt.Errorf("%w: archive slug %q already exists", auth.ErrConflict, slug)
		}
		return "", err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, 'owner')`,
		id, ownerUserID,
	); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	committed = true
	return id, nil
}

func (s *Server) handleListArchives(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	rows, err := s.db.QueryContext(r.Context(),
		`SELECT a.id, a.slug, a.title, a.kind, a.world_context_enabled, a.created_utc, m.role
		   FROM archives a
		   JOIN archive_members m ON m.archive_id = a.id
		  WHERE m.user_id = ?
		  ORDER BY a.created_utc ASC`,
		p.UserID,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	type item struct {
		ID                  string `json:"id"`
		Slug                string `json:"slug"`
		Title               string `json:"title"`
		Kind                string `json:"kind"`
		WorldContextEnabled bool   `json:"world_context_enabled"`
		CreatedUTC          string `json:"created_utc"`
		Role                string `json:"role"`
	}
	out := []item{}
	for rows.Next() {
		var it item
		var wInt int
		if err := rows.Scan(&it.ID, &it.Slug, &it.Title, &it.Kind, &wInt, &it.CreatedUTC, &it.Role); err != nil {
			s.writeError(w, err)
			return
		}
		if !p.AllowsArchive(it.ID) {
			continue
		}
		it.WorldContextEnabled = wInt == 1
		out = append(out, it)
	}
	if !p.HasScope("read") {
		// SCHEMA §11.4: a capture-only key learns only where it may file.
		type slim struct {
			ID    string `json:"id"`
			Slug  string `json:"slug"`
			Title string `json:"title"`
		}
		lim := []slim{}
		for _, it := range out {
			if !p.AllowsArchive("*") {
				lim = append(lim, slim{ID: it.ID, Slug: it.Slug, Title: it.Title})
			}
		}
		s.writeJSON(w, http.StatusOK, map[string]any{"archives": lim})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"archives": out})
}

func (s *Server) handleCreateArchive(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	if !p.HasScope("write") || !p.AllowsArchive("*") {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req struct {
		Slug                string `json:"slug"`
		Title               string `json:"title"`
		Kind                string `json:"kind"`
		WorldContextEnabled *bool  `json:"world_context_enabled"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := auth.ValidateArchiveSlug(req.Slug); err != nil {
		s.writeError(w, err)
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		req.Title = req.Slug
	}
	worldOn := true
	if req.WorldContextEnabled != nil {
		worldOn = *req.WorldContextEnabled
	}
	id, err := s.createArchiveRecord(r.Context(), req.Slug, req.Title, req.Kind, worldOn, p.UserID, p.Username)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{
		"id":    id,
		"slug":  req.Slug,
		"title": req.Title,
		"kind":  req.Kind,
	})
}

func (s *Server) handleGetUserPrefs(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	var raw string
	err = s.db.QueryRowContext(r.Context(),
		`SELECT prefs_json FROM user_preferences WHERE user_id = ? AND archive_id = ?`,
		p.UserID, acc.ArchiveID,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		raw = "{}"
	} else if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write([]byte(raw))
}

func (s *Server) handlePutUserPrefs(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	var obj map[string]any
	if err := decodeJSON(body, &obj); err != nil {
		s.writeError(w, err)
		return
	}
	norm, _ := json.Marshal(obj)
	nowStr := s.now().Format(time.RFC3339)
	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO user_preferences (user_id, archive_id, prefs_json, updated_utc)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(user_id, archive_id) DO UPDATE SET prefs_json = excluded.prefs_json, updated_utc = excluded.updated_utc`,
		p.UserID, acc.ArchiveID, string(norm), nowStr,
	); err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(norm)
}

func (s *Server) handleGetArchivePrefs(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	var raw string
	err = s.db.QueryRowContext(r.Context(),
		`SELECT prefs_json FROM archive_preferences WHERE archive_id = ?`,
		acc.ArchiveID,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		raw = "{}"
	} else if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write([]byte(raw))
}

func (s *Server) handlePutArchivePrefs(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if acc.Role != "owner" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var obj map[string]any
	if err := decodeJSON(body, &obj); err != nil {
		s.writeError(w, err)
		return
	}
	if rawTheme, hasTheme := obj["theme"]; hasTheme && rawTheme != nil {
		themeID, ok := rawTheme.(string)
		themeID = strings.TrimSpace(themeID)
		if !ok || !s.isValidArchiveDefaultTheme(r.Context(), acc.ArchiveID, themeID) {
			s.writeError(w, errUnknownTheme)
			return
		}
		obj["theme"] = themeID
	}
	norm, _ := json.Marshal(obj)
	nowStr := s.now().Format(time.RFC3339)
	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO archive_preferences (archive_id, prefs_json, updated_utc)
		 VALUES (?, ?, ?)
		 ON CONFLICT(archive_id) DO UPDATE SET prefs_json = excluded.prefs_json, updated_utc = excluded.updated_utc`,
		acc.ArchiveID, string(norm), nowStr,
	); err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(norm)
}

func (s *Server) handleExportFolder(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req struct {
		IncludeOwnPrivate bool   `json:"include_own_private"`
		IncludeOwnLegacy  bool   `json:"include_own_legacy"`
		Scope             string `json:"scope"`
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := decodeJSON(body, &req); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if req.IncludeOwnPrivate && !p.AllowsVisibility("private") {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if req.IncludeOwnLegacy && !p.AllowsVisibility("after_death") {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if req.Scope == "private" && !p.AllowsVisibility("private") {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	allowedVis := make([]string, len(p.AllowedVisibilities))
	copy(allowedVis, p.AllowedVisibilities)
	res, err := export.ExportFolder(r.Context(), s.cfg.DataDir, s.db, acc.Slug, p.Username, acc.Role == "owner", export.Options{
		IncludeOwnPrivate:   req.IncludeOwnPrivate,
		IncludeOwnLegacy:    req.IncludeOwnLegacy,
		AllowedVisibilities: allowedVis,
		Scope:               req.Scope,
		ExcludeAgentHidden:  p.IsAgentKey(),
		Now:                 s.now(),
	})
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}
