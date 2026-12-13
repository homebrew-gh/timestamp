package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/export"
)

const maxJSONBodyBytes = 4 << 20 // 4 MiB

// Server implements the TimeStamp /api/v1 HTTP surface.
type Server struct {
	cfg  config.Config
	db   *sql.DB
	auth *auth.Service
	mux  *http.ServeMux
	now  func() time.Time
}

// NewServer constructs an HTTP handler wired to all Phase 1 routes.
func NewServer(cfg config.Config, sqlDB *sql.DB, authSvc *auth.Service) *Server {
	s := &Server{
		cfg:  cfg,
		db:   sqlDB,
		auth: authSvc,
		mux:  http.NewServeMux(),
		now:  func() time.Time { return time.Now().UTC() },
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	// Health & Bootstrap
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("POST /api/v1/auth/bootstrap", s.handleBootstrap)

	// Sign-in, keys, tokens, invitations, profile
	s.mux.HandleFunc("POST /api/v1/auth/nostr/challenge", s.handleChallenge)
	s.mux.HandleFunc("POST /api/v1/auth/nostr/verify", s.handleNostrVerify)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handlePasswordLogin)
	s.mux.HandleFunc("POST /api/v1/invitations/accept", s.handleAcceptInvitation)

	s.mux.HandleFunc("GET /api/v1/me/profile", s.withAuth(s.handleGetProfile))
	s.mux.HandleFunc("PATCH /api/v1/me/profile", s.withAuth(s.handlePatchProfile))
	s.mux.HandleFunc("GET /api/v1/me/nostr-keys", s.withAuth(s.handleListNostrKeys))
	s.mux.HandleFunc("POST /api/v1/me/nostr-keys", s.withAuth(s.handleAddNostrKey))
	s.mux.HandleFunc("DELETE /api/v1/me/nostr-keys/{pubkey}", s.withAuth(s.handleRemoveNostrKey))

	s.mux.HandleFunc("GET /api/v1/auth/tokens", s.withAuth(s.handleListTokens))
	s.mux.HandleFunc("POST /api/v1/auth/tokens", s.withAuth(s.handleCreateToken))
	s.mux.HandleFunc("DELETE /api/v1/auth/tokens/{id}", s.withAuth(s.handleRevokeToken))

	s.mux.HandleFunc("POST /api/v1/admin/users/{id}/reset-password", s.withAuth(s.handleAdminResetPassword))
	s.mux.HandleFunc("POST /api/v1/admin/users/{id}/nostr-keys", s.withAuth(s.handleAdminAttachNostrKey))

	// Archives, members/invitations, preferences, exports
	s.mux.HandleFunc("GET /api/v1/archives", s.withAuth(s.handleListArchives))
	s.mux.HandleFunc("POST /api/v1/archives", s.withAuth(s.handleCreateArchive))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/preferences", s.withAuth(s.handleGetUserPrefs))
	s.mux.HandleFunc("PUT /api/v1/archives/{slug}/preferences", s.withAuth(s.handlePutUserPrefs))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/display-defaults", s.withAuth(s.handleGetArchivePrefs))
	s.mux.HandleFunc("PUT /api/v1/archives/{slug}/display-defaults", s.withAuth(s.handlePutArchivePrefs))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/export/folder", s.withAuth(s.handleExportFolder))

	s.mux.HandleFunc("GET /api/v1/archives/{slug}/invitations", s.withAuth(s.handleListInvites))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/invitations", s.withAuth(s.handleCreateInvite))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/invitations/{id}", s.withAuth(s.handleRevokeInvite))

	// Entities, entity links, shared events
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entities", s.withAuth(s.handleListEntities))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entities", s.withAuth(s.handleCreateEntity))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entities/{id}/make-archive-wide", s.withAuth(s.handleMakeEntityArchiveWide))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entity-links", s.withAuth(s.handleListEntityLinks))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entity-links", s.withAuth(s.handleCreateEntityLink))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/shared-events", s.withAuth(s.handleListSharedEvents))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/shared-events", s.withAuth(s.handleCreateSharedEvent))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/shared-events/{id}/make-archive-wide", s.withAuth(s.handleMakeEventArchiveWide))

	// Entries, drafts, sharing, timelines, world snapshots, pins
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entries", s.withAuth(s.handleListEntries))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entries", s.withAuth(s.handleCreateEntry))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entries/{id}", s.withAuth(s.handleGetEntry))
	s.mux.HandleFunc("PATCH /api/v1/archives/{slug}/entries/{id}", s.withAuth(s.handlePatchEntry))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/entries/{id}", s.withAuth(s.handleDeleteEntry))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entries/{id}/restore", s.withAuth(s.handleRestoreEntry))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entries/{id}/share", s.withAuth(s.handleShareEntry))

	s.mux.HandleFunc("GET /api/v1/archives/{slug}/drafts", s.withAuth(s.handleListDrafts))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/drafts", s.withAuth(s.handleCreateDraft))
	s.mux.HandleFunc("PUT /api/v1/archives/{slug}/drafts/{id}", s.withAuth(s.handleUpdateDraft))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/drafts/{id}", s.withAuth(s.handleDeleteDraft))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/drafts/{id}/done", s.withAuth(s.handleDoneDraft))

	s.mux.HandleFunc("GET /api/v1/archives/{slug}/timeline/wall", s.withAuth(s.handleTimelineWall))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/timeline/dial", s.withAuth(s.handleTimelineDial))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/world/{date}", s.withAuth(s.handleWorldDate))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entries/{id}/pins", s.withAuth(s.handleAddPin))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/entries/{id}/pins/{worldItemId}", s.withAuth(s.handleDeletePin))
}

type authedHandler func(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte)

func (s *Server) withAuth(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := readBodyBytes(r)
		if err != nil {
			s.writeError(w, err)
			return
		}
		p, err := s.auth.AuthenticateRequest(r.Context(), r, body)
		if err != nil {
			s.writeError(w, err)
			return
		}
		next(w, r, p, body)
	}
}

func readBodyBytes(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	if len(b) > maxJSONBodyBytes {
		return nil, fmt.Errorf("%w: request body too large", auth.ErrValidation)
	}
	return b, nil
}

func decodeJSON(body []byte, dst any) error {
	if len(strings.TrimSpace(string(body))) == 0 {
		return fmt.Errorf("%w: empty json body", auth.ErrValidation)
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("%w: invalid json: %v", auth.ErrValidation, err)
	}
	return nil
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) writeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, auth.ErrUnauthorized):
		status = http.StatusUnauthorized
	case errors.Is(err, auth.ErrForbidden), errors.Is(err, auth.ErrInviteRequired), errors.Is(err, export.ErrForbidden):
		status = http.StatusForbidden
	case errors.Is(err, auth.ErrNotFound), errors.Is(err, archive.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, auth.ErrConflict), errors.Is(err, archive.ErrConflict):
		status = http.StatusConflict
	case errors.Is(err, auth.ErrValidation), errors.Is(err, archive.ErrInvalid):
		status = http.StatusBadRequest
	}
	s.writeJSON(w, status, map[string]any{"error": err.Error()})
}

type archiveAccess struct {
	ArchiveID string
	Slug      string
	Kind      string
	Title     string
	Role      string
}

func (s *Server) requireArchiveAccess(ctx context.Context, p *auth.Principal, slug string) (archiveAccess, error) {
	var acc archiveAccess
	err := s.db.QueryRowContext(ctx,
		`SELECT a.id, a.slug, a.kind, a.title, m.role
		   FROM archives a
		   JOIN archive_members m ON m.archive_id = a.id
		  WHERE a.slug = ? AND m.user_id = ?`,
		slug, p.UserID,
	).Scan(&acc.ArchiveID, &acc.Slug, &acc.Kind, &acc.Title, &acc.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return archiveAccess{}, auth.ErrNotFound
	}
	if err != nil {
		return archiveAccess{}, err
	}
	if !p.AllowsArchive(acc.ArchiveID) {
		return archiveAccess{}, auth.ErrForbidden
	}
	return acc, nil
}

// visibleEntryWhere returns a SQL condition (and arguments) restricting rows on
// entries alias e to what p is allowed to see (SCHEMA.md Rule 10 + token scopes).
func visibleEntryWhere(alias string, p *auth.Principal, nowUTC string, scope string) (string, []any) {
	var args []any
	visList := allowedVisibilitySet(p.AllowedVisibilities)
	if len(visList) == 0 {
		return "0=1", nil
	}
	placeholders := strings.Repeat("?,", len(visList))
	placeholders = placeholders[:len(placeholders)-1]
	for _, v := range visList {
		args = append(args, v)
	}

	cond := fmt.Sprintf(
		"%s.deleted_utc IS NULL AND %s.visibility IN (%s) AND ((%s.visibility IN ('family','public') AND (%s.unlock_at_utc IS NULL OR %s.unlock_at_utc <= ?)) OR %s.owner_user_id = ?)",
		alias, alias, placeholders, alias, alias, alias, alias,
	)
	args = append(args, nowUTC, p.UserID)

	switch scope {
	case "family":
		cond += fmt.Sprintf(" AND %s.visibility IN ('family', 'public')", alias)
	case "mine":
		cond += fmt.Sprintf(" AND %s.owner_user_id = ?", alias)
		args = append(args, p.UserID)
	}
	return cond, args
}

func allowedVisibilitySet(in []string) []string {
	valid := make([]string, 0, len(in))
	for _, v := range in {
		switch v {
		case "private", "family", "after_death", "public":
			valid = append(valid, v)
		}
	}
	return valid
}

func (s *Server) syncArchiveJSON(ctx context.Context, archiveID string) error {
	var m archive.ArchiveManifest
	var worldInt int
	err := s.db.QueryRowContext(ctx,
		`SELECT id, slug, title, kind, world_context_enabled, created_utc FROM archives WHERE id = ?`,
		archiveID,
	).Scan(&m.ID, &m.Slug, &m.Title, &m.Kind, &worldInt, &m.CreatedUTC)
	if err != nil {
		return err
	}
	m.WorldContextEnabled = worldInt == 1

	rows, err := s.db.QueryContext(ctx,
		`SELECT u.username, am.role
		   FROM archive_members am
		   JOIN users u ON u.id = am.user_id
		  WHERE am.archive_id = ?
		  ORDER BY u.username ASC`,
		archiveID,
	)
	if err != nil {
		return err
	}
	m.Members = []archive.ArchiveMember{}
	for rows.Next() {
		var mem archive.ArchiveMember
		if err := rows.Scan(&mem.Username, &mem.Role); err != nil {
			_ = rows.Close()
			return err
		}
		m.Members = append(m.Members, mem)
	}
	_ = rows.Close()

	wRows, err := s.db.QueryContext(ctx,
		`SELECT adapter, enabled, config_json FROM world_adapters WHERE archive_id = ? ORDER BY adapter ASC`,
		archiveID,
	)
	if err != nil {
		return err
	}
	m.WorldAdapters = []archive.WorldAdapterManifest{}
	for wRows.Next() {
		var wa archive.WorldAdapterManifest
		var enInt int
		var cfgStr string
		if err := wRows.Scan(&wa.Adapter, &enInt, &cfgStr); err != nil {
			_ = wRows.Close()
			return err
		}
		wa.Enabled = enInt == 1
		wa.ConfigJSON = map[string]any{}
		_ = json.Unmarshal([]byte(cfgStr), &wa.ConfigJSON)
		m.WorldAdapters = append(m.WorldAdapters, wa)
	}
	_ = wRows.Close()

	raw, err := archive.MarshalCanonical(m)
	if err != nil {
		return err
	}
	archJSONPath := filepath.Join(s.cfg.DataDir, "archives", m.Slug, "archive.json")
	if _, err := os.Stat(filepath.Dir(archJSONPath)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return archive.WriteFileAtomic(archJSONPath, raw, 0o644)
}
