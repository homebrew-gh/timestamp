package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/nbd-wtf/go-nostr"
)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": "0.1.0-dev"})
}

func (s *Server) handleChallenge(w http.ResponseWriter, r *http.Request) {
	if err := s.checkAuthRateLimit(r, ""); err != nil {
		s.writeError(w, err)
		return
	}
	body, err := readBodyBytes(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	var req struct {
		Purpose string `json:"purpose"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}

	var userID *string
	if req.Purpose == "add_key" {
		p, err := s.auth.AuthenticateRequest(r.Context(), r, s.ExpectedRequestURL(r), body)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if p.TokenKind != "session" && p.TokenKind != "nip98" {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		userID = &p.UserID
	}

	ch, exp, err := s.auth.CreateChallenge(r.Context(), req.Purpose, userID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"challenge":   ch,
		"expires_utc": exp,
	})
}

func (s *Server) handleNostrVerify(w http.ResponseWriter, r *http.Request) {
	if err := s.checkAuthIPRateLimit(r); err != nil {
		s.writeError(w, err)
		return
	}
	body, err := readBodyBytes(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.verifyJSONOriginCSRF(r, body); err != nil {
		s.writeError(w, err)
		return
	}
	var ev nostr.Event
	if err := decodeJSON(body, &ev); err != nil {
		s.writeError(w, err)
		return
	}
	// Do NOT touch any per-pubkey bucket before verifying the signature (Must-Fix A2).
	res, err := s.auth.VerifyNostrSignIn(r.Context(), &ev, s.ExpectedRequestURL(r), r.Method)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if res.Session != nil {
		for _, ja := range res.JoinedArchives {
			var archSlug string
			if err := s.db.QueryRowContext(r.Context(), `SELECT slug FROM archives WHERE id = ?`, ja.ArchiveID).Scan(&archSlug); err == nil {
				archDir := filepath.Join(s.cfg.DataDir, "archives", archSlug)
				if _, stErr := os.Stat(archDir); !errors.Is(stErr, os.ErrNotExist) {
					_ = archive.UpdateArchiveMemberOnDisk(s.locker, archDir, res.Session.User.Username, ja.Role)
				}
			}
		}
		s.setSessionCookie(w, r, res.Session.Token)
		s.setKnownDeviceCookie(w, r, res.Session.User.ID)
	}
	s.writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	if p.TokenID != "" {
		if err := s.auth.RevokeToken(r.Context(), p.UserID, p.TokenID); err != nil && !errors.Is(err, auth.ErrNotFound) {
			s.writeError(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePasswordLogin(w http.ResponseWriter, r *http.Request) {
	body, err := readBodyBytes(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.verifyJSONOriginCSRF(r, body); err != nil {
		s.writeError(w, err)
		return
	}
	var req struct {
		Identifier string `json:"identifier"`
		Username   string `json:"username"`
		Email      string `json:"email"`
		Password   string `json:"password"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	ident := req.Identifier
	if ident == "" {
		ident = req.Username
	}
	if ident == "" {
		ident = req.Email
	}
	release, err := s.reservePasswordLoginAttempt(r, ident)
	if err != nil {
		s.writeError(w, err)
		return
	}
	sess, err := s.auth.LoginPassword(r.Context(), ident, req.Password)
	if err != nil {
		// Do not count transient 503 ErrServiceBusy from argon2 timeout as a login failure (Lower item).
		release(errors.Is(err, auth.ErrServiceBusy))
		s.writeError(w, err)
		return
	}
	release(true)
	s.setSessionCookie(w, r, sess.Token)
	s.setKnownDeviceCookie(w, r, sess.User.ID)
	s.writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleAcceptInvitation(w http.ResponseWriter, r *http.Request) {
	if err := s.checkAuthRateLimit(r, ""); err != nil {
		s.writeError(w, err)
		return
	}
	body, err := readBodyBytes(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if s.isCookieAuthRequest(r) {
		if err := s.verifyCookieCSRF(r, body); err != nil {
			s.writeError(w, err)
			return
		}
	} else if err := s.verifyJSONOriginCSRF(r, body); err != nil {
		s.writeError(w, err)
		return
	}

	callerUID := ""
	hasAuthCred := strings.TrimSpace(r.Header.Get("Authorization")) != ""
	if !hasAuthCred {
		if c, cErr := r.Cookie(auth.SessionCookieName); cErr == nil && strings.TrimSpace(c.Value) != "" {
			hasAuthCred = true
		}
	}
	if hasAuthCred {
		p, aErr := s.auth.AuthenticateRequest(r.Context(), r, s.ExpectedRequestURL(r), body)
		if aErr != nil {
			s.writeError(w, aErr)
			return
		}
		// Rule 12 / R3-N4: non-human tokens (api, mcp, peer_app, device_tv) NEVER act on /invitations/accept.
		if p.TokenKind != "session" && p.TokenKind != "nip98" {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		callerUID = p.UserID
	}

	var req struct {
		Token        string       `json:"token"`
		SignupTicket string       `json:"signup_ticket"`
		Username     string       `json:"username"`
		DisplayName  string       `json:"display_name"`
		Password     string       `json:"password"`
		AuthEvent    *nostr.Event `json:"auth_event"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}

	var res *auth.AcceptInviteResult
	if req.SignupTicket != "" {
		if callerUID != "" {
			s.writeError(w, fmt.Errorf("%w: already signed in", auth.ErrForbidden))
			return
		}
		res, err = s.auth.AcceptNpubInvite(r.Context(), req.SignupTicket, req.Username, req.DisplayName)
	} else {
		res, err = s.auth.AcceptEmailInviteWithProof(r.Context(), req.Token, req.Username, req.DisplayName, req.Password, req.AuthEvent, s.ExpectedRequestURL(r), r.Method, callerUID)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	var archSlug string
	if err := s.db.QueryRowContext(r.Context(), `SELECT slug FROM archives WHERE id = ?`, res.ArchiveID).Scan(&archSlug); err != nil {
		s.writeError(w, err)
		return
	}
	archDir := filepath.Join(s.cfg.DataDir, "archives", archSlug)
	if _, statErr := os.Stat(archDir); !errors.Is(statErr, os.ErrNotExist) {
		if err := archive.UpdateArchiveMemberOnDisk(s.locker, archDir, res.User.Username, res.Role); err != nil {
			s.writeError(w, err)
			return
		}
	}
	status := http.StatusCreated
	if res.Session != nil {
		s.setSessionCookie(w, r, res.Session.Token)
		s.setKnownDeviceCookie(w, r, res.Session.User.ID)
	} else {
		status = http.StatusOK
	}
	s.writeJSON(w, status, res)
}

func (s *Server) handleGetProfile(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	u, err := s.auth.GetProfile(r.Context(), p.UserID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, u)
}

func (s *Server) handlePatchProfile(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	var patch auth.ProfilePatch
	if err := decodeJSON(body, &patch); err != nil {
		s.writeError(w, err)
		return
	}
	u, err := s.auth.UpdateProfile(r.Context(), p.UserID, p.TokenID, p.TokenKind, p.SignedInWithPubkey, s.ExpectedRequestURL(r), r.Method, patch)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleListNostrKeys(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	keys, err := s.auth.ListNostrKeys(r.Context(), p.UserID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (s *Server) handleAddNostrKey(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	var req struct {
		Label           string       `json:"label"`
		Event           nostr.Event  `json:"event"`
		CurrentPassword *string      `json:"current_password"`
		AuthEvent       *nostr.Event `json:"auth_event"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	stepUp := auth.StepUpProof{
		TokenKind:       p.TokenKind,
		ActorPubkey:     p.SignedInWithPubkey,
		CurrentPassword: req.CurrentPassword,
		AuthEvent:       req.AuthEvent,
		ExpectedURL:     s.ExpectedRequestURL(r),
		ExpectedMethod:  r.Method,
	}
	k, err := s.auth.AddNostrKeyWithStepUp(r.Context(), p.UserID, &req.Event, s.ExpectedRequestURL(r), r.Method, req.Label, stepUp)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, k)
}

func (s *Server) handleRemoveNostrKey(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	pk := r.PathValue("pubkey")
	var req struct {
		CurrentPassword *string      `json:"current_password"`
		AuthEvent       *nostr.Event `json:"auth_event"`
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := decodeJSON(body, &req); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if req.CurrentPassword == nil {
		if hdrPW := r.Header.Get("X-Current-Password"); hdrPW != "" {
			req.CurrentPassword = &hdrPW
		}
	}
	stepUp := auth.StepUpProof{
		TokenKind:       p.TokenKind,
		ActorPubkey:     p.SignedInWithPubkey,
		CurrentPassword: req.CurrentPassword,
		AuthEvent:       req.AuthEvent,
		ExpectedURL:     s.ExpectedRequestURL(r),
		ExpectedMethod:  r.Method,
	}
	if err := s.auth.RemoveNostrKeyWithStepUp(r.Context(), p.UserID, pk, stepUp); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	toks, err := s.auth.ListTokens(r.Context(), p.UserID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"tokens": toks})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	var req struct {
		Kind                string   `json:"kind"`
		Label               string   `json:"label"`
		ArchiveIDs          []string `json:"archive_ids"`
		AllowedVisibilities []string `json:"allowed_visibilities"`
		Scopes              []string `json:"scopes"`
		TTLSeconds          *int64   `json:"ttl_seconds"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	var ttl *time.Duration
	if req.TTLSeconds != nil {
		d := time.Duration(*req.TTLSeconds) * time.Second
		ttl = &d
	}
	tv, err := s.auth.CreateScopedToken(r.Context(), p, req.Kind, req.Label, req.ArchiveIDs, req.AllowedVisibilities, req.Scopes, ttl)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, tv)
}

func (s *Server) handleRevokeToken(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	if err := s.auth.RevokeToken(r.Context(), p.UserID, r.PathValue("id")); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListInvites(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if acc.Role != "owner" {
		s.writeError(w, fmt.Errorf("%w: only archive owners may view invitations", auth.ErrForbidden))
		return
	}
	invites, err := s.auth.ListInvites(r.Context(), acc.ArchiveID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"invitations": invites})
}

func (s *Server) handleCreateInvite(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if acc.Role != "owner" {
		s.writeError(w, fmt.Errorf("%w: only archive owners may invite members", auth.ErrForbidden))
		return
	}
	var req struct {
		Role        string `json:"role"`
		Email       string `json:"email"`
		NostrPubkey string `json:"nostr_pubkey"`
		Npub        string `json:"npub"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if req.Role == "" {
		req.Role = "contributor"
	}
	npub := req.NostrPubkey
	if npub == "" {
		npub = req.Npub
	}
	var inv *auth.InvitationView
	if npub != "" {
		inv, err = s.auth.CreateNpubInvite(r.Context(), acc.ArchiveID, p.UserID, req.Role, npub, 7*24*time.Hour)
	} else {
		inv, err = s.auth.CreateEmailInvite(r.Context(), acc.ArchiveID, p.UserID, req.Role, req.Email, 7*24*time.Hour)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, inv)
}

func (s *Server) handleRevokeInvite(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if acc.Role != "owner" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if err := s.auth.RevokeInvite(r.Context(), acc.ArchiveID, r.PathValue("id")); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminResetPassword(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	if p.Role != "admin" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.auth.AdminResetPassword(r.Context(), r.PathValue("id"), req.Password); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleAdminAttachNostrKey(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	if p.Role != "admin" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var req struct {
		Npub  string `json:"npub"`
		Label string `json:"label"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	k, err := s.auth.AdminAttachNostrKey(r.Context(), r.PathValue("id"), req.Npub, req.Label)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, k)
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, rawToken string) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    rawToken,
		Path:     "/",
		MaxAge:   int(auth.SessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}
