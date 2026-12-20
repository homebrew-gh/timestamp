package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/world"
)

func (s *Server) handleListWorldAdapters(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	rows, err := s.db.QueryContext(r.Context(),
		`SELECT adapter, enabled, config_json FROM world_adapters WHERE archive_id = ? ORDER BY adapter ASC`,
		acc.ArchiveID,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	adapters := []archive.WorldAdapterManifest{}
	for rows.Next() {
		var name, cfgStr string
		var enabledInt int
		if err := rows.Scan(&name, &enabledInt, &cfgStr); err != nil {
			s.writeError(w, err)
			return
		}
		cfgMap := map[string]any{}
		if cfgStr != "" {
			_ = json.Unmarshal([]byte(cfgStr), &cfgMap)
		}
		if cfgMap == nil {
			cfgMap = map[string]any{}
		}
		adapters = append(adapters, archive.WorldAdapterManifest{
			Adapter:    name,
			Enabled:    enabledInt == 1,
			ConfigJSON: cfgMap,
		})
	}
	if err := rows.Err(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"adapters": adapters})
}

func (s *Server) handlePutWorldAdapters(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if acc.Role != "owner" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req struct {
		Adapters []archive.WorldAdapterManifest `json:"adapters"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	seen := map[string]bool{}
	for i := range req.Adapters {
		name := strings.TrimSpace(req.Adapters[i].Adapter)
		if name == "" || seen[name] {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "adapter names must be unique and non-empty"})
			return
		}
		seen[name] = true
		req.Adapters[i].Adapter = name
		if req.Adapters[i].ConfigJSON == nil {
			req.Adapters[i].ConfigJSON = map[string]any{}
		}
		if !world.IsUserConfiguredAdapter(name) {
			if uVal, hasURL := req.Adapters[i].ConfigJSON["url"]; hasURL && uVal != nil {
				if uStr, ok := uVal.(string); !ok || strings.TrimSpace(uStr) != "" {
					if p.Role != "admin" {
						s.writeError(w, auth.ErrForbidden)
						return
					}
				}
			}
		}
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	defer s.locker.LockArchive(archDir)()

	if err := archive.CheckArchiveManifestWritable(archDir); err != nil {
		s.writeError(w, err)
		return
	}
	snap := archive.CaptureCatalogSnapshot(archDir, "", true)
	committed := false
	defer func() {
		if !committed {
			snap.Rollback()
		}
	}()

	if err := archive.UpdateArchiveAdaptersPreservingUnknown(archDir, req.Adapters); err != nil {
		s.writeError(w, err)
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(r.Context(), `DELETE FROM world_adapters WHERE archive_id = ?`, acc.ArchiveID); err != nil {
		s.writeError(w, err)
		return
	}
	for _, wa := range req.Adapters {
		cfgBytes, err := json.Marshal(wa.ConfigJSON)
		if err != nil {
			s.writeError(w, err)
			return
		}
		en := 0
		if wa.Enabled {
			en = 1
		}
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO world_adapters (archive_id, adapter, enabled, config_json) VALUES (?, ?, ?, ?)`,
			acc.ArchiveID, wa.Adapter, en, string(cfgBytes),
		); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.writeError(w, err)
		return
	}
	committed = true
	s.writeJSON(w, http.StatusOK, map[string]any{"adapters": req.Adapters})
}
