package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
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
	cfg              config.Config
	db               *sql.DB
	auth             *auth.Service
	mux              *http.ServeMux
	locker           *archive.EntryLocker
	limiter          *rateLimiter
	rateLimitPerIP   int
	rateLimitPerAcct int
	now              func() time.Time
}

// NewServer constructs an HTTP handler wired to all Phase 1 routes.
func NewServer(cfg config.Config, sqlDB *sql.DB, authSvc *auth.Service) *Server {
	s := &Server{
		cfg:              cfg,
		db:               sqlDB,
		auth:             authSvc,
		mux:              http.NewServeMux(),
		locker:           archive.NewEntryLocker(),
		limiter:          newRateLimiter(),
		rateLimitPerIP:   120,
		rateLimitPerAcct: 30,
		now:              func() time.Time { return time.Now().UTC() },
	}
	if _, err := archive.ReconcileStartup(context.Background(), cfg.DataDir, sqlDB, s.locker); err != nil {
		fmt.Fprintf(os.Stderr, "startup reconcile warning: %v\n", err)
	}
	s.registerRoutes()
	return s
}

// SetRateLimits overrides the per-IP and per-account per-minute limits on auth routes.
func (s *Server) SetRateLimits(perIP, perAccount int) {
	s.rateLimitPerIP = perIP
	s.rateLimitPerAcct = perAccount
}

func (s *Server) checkAuthRateLimit(r *http.Request, accountKey string) error {
	now := s.now()
	ip := clientIPFromRequest(r, s.cfg.TrustProxy)
	if !s.limiter.Allow("ip:"+ip, now, s.rateLimitPerIP, time.Minute) {
		return ErrRateLimited
	}
	if acct := strings.ToLower(strings.TrimSpace(accountKey)); acct != "" {
		if !s.limiter.Allow("acct:"+acct, now, s.rateLimitPerAcct, time.Minute) {
			return ErrRateLimited
		}
	}
	return nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	// Health
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)

	// Sign-in, invitations, tokens, profile (account/token/admin routes require human session or NIP-98)
	s.mux.HandleFunc("POST /api/v1/auth/nostr/challenge", s.handleChallenge)
	s.mux.HandleFunc("POST /api/v1/auth/nostr/verify", s.handleNostrVerify)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handlePasswordLogin)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.withHumanAuth(s.handleLogout))
	s.mux.HandleFunc("POST /api/v1/invitations/accept", s.handleAcceptInvitation)

	s.mux.HandleFunc("GET /api/v1/me/profile", s.withHumanAuth(s.handleGetProfile))
	s.mux.HandleFunc("PATCH /api/v1/me/profile", s.withHumanAuth(s.handlePatchProfile))
	s.mux.HandleFunc("GET /api/v1/me/nostr-keys", s.withHumanAuth(s.handleListNostrKeys))
	s.mux.HandleFunc("POST /api/v1/me/nostr-keys", s.withHumanAuth(s.handleAddNostrKey))
	s.mux.HandleFunc("DELETE /api/v1/me/nostr-keys/{pubkey}", s.withHumanAuth(s.handleRemoveNostrKey))

	s.mux.HandleFunc("GET /api/v1/auth/tokens", s.withHumanAuth(s.handleListTokens))
	s.mux.HandleFunc("POST /api/v1/auth/tokens", s.withHumanAuth(s.handleCreateToken))
	s.mux.HandleFunc("DELETE /api/v1/auth/tokens/{id}", s.withHumanAuth(s.handleRevokeToken))

	s.mux.HandleFunc("POST /api/v1/admin/users/{id}/reset-password", s.withHumanAuth(s.handleAdminResetPassword))
	s.mux.HandleFunc("POST /api/v1/admin/users/{id}/nostr-keys", s.withHumanAuth(s.handleAdminAttachNostrKey))

	// Archives, members/invitations, preferences, exports
	s.mux.HandleFunc("GET /api/v1/archives", s.withAuth(s.handleListArchives))
	s.mux.HandleFunc("POST /api/v1/archives", s.withAuth(s.handleCreateArchive))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/preferences", s.withAuth(s.handleGetUserPrefs))
	s.mux.HandleFunc("PUT /api/v1/archives/{slug}/preferences", s.withAuth(s.handlePutUserPrefs))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/display-defaults", s.withAuth(s.handleGetArchivePrefs))
	s.mux.HandleFunc("PUT /api/v1/archives/{slug}/display-defaults", s.withAuth(s.handlePutArchivePrefs))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/export/folder", s.withAuth(s.handleExportFolder))

	s.mux.HandleFunc("GET /api/v1/archives/{slug}/invitations", s.withHumanAuth(s.handleListInvites))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/invitations", s.withHumanAuth(s.handleCreateInvite))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/invitations/{id}", s.withHumanAuth(s.handleRevokeInvite))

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

// SetPublicURL updates the server's configured canonical PublicURL (useful for tests or CLI flags).
func (s *Server) SetPublicURL(raw string) {
	s.cfg.PublicURL = strings.TrimRight(strings.TrimSpace(raw), "/")
}

// ExpectedRequestURL computes the canonical absolute URL used for NIP-98 u-tag
// verification from cfg.PublicURL (trusting forwarded headers only if cfg.TrustProxy is set).
func (s *Server) ExpectedRequestURL(r *http.Request) string {
	base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicURL), "/")
	if base == "" {
		addr := strings.TrimSpace(s.cfg.ListenAddr)
		if addr == "" {
			addr = "127.0.0.1:8765"
		}
		base = "http://" + addr
	}
	u, err := url.Parse(base)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return base + r.URL.RequestURI()
	}
	scheme := u.Scheme
	host := u.Host
	if s.cfg.TrustProxy {
		if fp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); fp != "" {
			scheme = fp
		}
		if fh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); fh != "" {
			host = fh
		}
	}
	return fmt.Sprintf("%s://%s%s%s", scheme, host, strings.TrimRight(u.Path, "/"), r.URL.RequestURI())
}

type authedHandler func(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte)

func (s *Server) withAuth(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := readBodyBytes(r)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if s.isCookieAuthRequest(r) && isMutatingMethod(r.Method) {
			if err := s.verifyCookieCSRF(r, body); err != nil {
				s.writeError(w, err)
				return
			}
		}
		p, err := s.auth.AuthenticateRequest(r.Context(), r, s.ExpectedRequestURL(r), body)
		if err != nil {
			s.writeError(w, err)
			return
		}
		next(w, r, p, body)
	}
}

func (s *Server) isCookieAuthRequest(r *http.Request) bool {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(authz, "Bearer ") || strings.HasPrefix(authz, "Nostr ") {
		return false
	}
	c, err := r.Cookie(auth.SessionCookieName)
	return err == nil && strings.TrimSpace(c.Value) != ""
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func (s *Server) isHTTPS(r *http.Request) bool {
	if strings.HasPrefix(strings.ToLower(s.cfg.PublicURL), "https://") {
		return true
	}
	if r.TLS != nil {
		return true
	}
	return s.cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) verifyCookieCSRF(r *http.Request, body []byte) error {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return fmt.Errorf("%w: Origin header required for cookie writes", auth.ErrForbidden)
	}
	expU, err := url.Parse(s.ExpectedRequestURL(r))
	if err != nil {
		return auth.ErrForbidden
	}
	origU, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(origU.Scheme, expU.Scheme) || !strings.EqualFold(origU.Host, expU.Host) {
		return fmt.Errorf("%w: Origin mismatch", auth.ErrForbidden)
	}
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if len(body) > 0 || ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || mt != "application/json" {
			return fmt.Errorf("%w: application/json Content-Type required for cookie writes", auth.ErrForbidden)
		}
	}
	return nil
}

// withHumanAuth enforces that only interactive human sessions or per-request NIP-98
// callers reach account, token-minting, invitation, and admin endpoints (Must-Fix #1).
func (s *Server) withHumanAuth(next authedHandler) http.HandlerFunc {
	return s.withAuth(func(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
		if p.TokenKind != "session" && p.TokenKind != "nip98" {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		next(w, r, p, body)
	})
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
	msg := "internal server error"
	switch {
	case errors.Is(err, ErrRateLimited):
		status = http.StatusTooManyRequests
		msg = err.Error()
	case errors.Is(err, auth.ErrUnauthorized):
		status = http.StatusUnauthorized
		msg = err.Error()
	case errors.Is(err, auth.ErrForbidden), errors.Is(err, auth.ErrInviteRequired), errors.Is(err, export.ErrForbidden):
		status = http.StatusForbidden
		msg = err.Error()
	case errors.Is(err, auth.ErrNotFound), errors.Is(err, archive.ErrNotFound):
		status = http.StatusNotFound
		msg = err.Error()
	case errors.Is(err, auth.ErrConflict), errors.Is(err, archive.ErrConflict):
		status = http.StatusConflict
		msg = err.Error()
	case errors.Is(err, auth.ErrValidation), errors.Is(err, archive.ErrInvalid), errors.Is(err, archive.ErrUnsupportedVersion):
		status = http.StatusBadRequest
		msg = err.Error()
	case strings.Contains(err.Error(), "UNIQUE constraint failed"):
		status = http.StatusConflict
		msg = "conflict: resource already exists"
	default:
		fmt.Fprintf(os.Stderr, "internal server error: %v\n", err)
	}
	s.writeJSON(w, status, map[string]any{"error": msg})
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
// entries alias e to active entries visible to p (SCHEMA.md Rule 10 + token scopes).
func visibleEntryWhere(alias string, p *auth.Principal, nowUTC string, scope string) (string, []any) {
	return visibleEntryAccessWhere(alias, p, nowUTC, scope, "active")
}

func visibleEntryAccessWhere(alias string, p *auth.Principal, nowUTC string, scope string, deletedMode string) (string, []any) {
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

	delCond := fmt.Sprintf("%s.deleted_utc IS NULL", alias)
	if deletedMode == "deleted" {
		delCond = fmt.Sprintf("%s.deleted_utc IS NOT NULL", alias)
	} else if deletedMode == "any" {
		delCond = "1=1"
	}

	cond := fmt.Sprintf(
		"%s AND %s.visibility IN (%s) AND ((%s.visibility IN ('family','public') AND (%s.unlock_at_utc IS NULL OR %s.unlock_at_utc <= ?)) OR %s.owner_user_id = ?)",
		delCond, alias, placeholders, alias, alias, alias, alias,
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
