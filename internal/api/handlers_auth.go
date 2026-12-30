package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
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
	if req.Purpose == "add_key" || req.Purpose == "step_up" {
		if s.isCookieAuthRequest(r) {
			if err := s.verifyCookieCSRF(r, body); err != nil {
				s.writeError(w, err)
				return
			}
		}
		p, err := s.auth.AuthenticateRequestURLs(r.Context(), r, s.ExpectedRequestURLs(r), body)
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
	var opts struct {
		RememberDevice bool   `json:"remember_device"`
		DeviceLabel    string `json:"device_label"`
	}
	if err := decodeJSON(body, &opts); err != nil {
		s.writeError(w, err)
		return
	}
	var ev nostr.Event
	if err := decodeJSON(body, &ev); err != nil {
		s.writeError(w, err)
		return
	}
	var devLabel *string
	if opts.RememberDevice {
		l := strings.TrimSpace(opts.DeviceLabel)
		devLabel = &l
	}
	// Do NOT touch any per-pubkey bucket before verifying the signature (Must-Fix A2 / SM 1).
	res, err := s.auth.VerifyNostrSignInWithDeviceURLs(r.Context(), &ev, s.ExpectedRequestURLs(r), r.Method, devLabel)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if res.Session != nil {
		for _, ja := range res.JoinedArchives {
			var archSlug, dbRole string
			if err := s.db.QueryRowContext(r.Context(),
				`SELECT a.slug, m.role
				   FROM archives a
				   JOIN archive_members m ON m.archive_id = a.id
				  WHERE a.id = ? AND m.user_id = ?`,
				ja.ArchiveID, res.Session.User.ID,
			).Scan(&archSlug, &dbRole); err == nil {
				archDir := filepath.Join(s.cfg.DataDir, "archives", archSlug)
				if _, stErr := os.Stat(archDir); !errors.Is(stErr, os.ErrNotExist) {
					_ = archive.UpdateArchiveMemberOnDisk(s.locker, archDir, res.Session.User.Username, dbRole)
				}
			}
		}
		s.setSessionCookie(w, r, res.Session.Token)
		if res.Session.DeviceCookieValue != "" {
			s.setDeviceCookie(w, r, res.Session.DeviceCookieValue)
		}
	}
	s.writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	body, err := readBodyBytes(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	sessCookie, sessErr := r.Cookie(auth.SessionCookieName)
	hasSessCookie := authz == "" && sessErr == nil && strings.TrimSpace(sessCookie.Value) != ""
	if hasSessCookie {
		if err := s.verifyCookieCSRF(r, body); err != nil {
			s.writeError(w, err)
			return
		}
	}

	p, err := s.auth.AuthenticateRequestURLs(r.Context(), r, s.ExpectedRequestURLs(r), body)
	if err != nil {
		if hasSessCookie {
			// Expired, revoked, or garbage session cookie: answer 2xx and clear cookies (SCHEMA.md §8 / R4-A8).
			s.clearAuthCookies(w, r)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s.writeError(w, err)
		return
	}
	if p.TokenKind != "session" && p.TokenKind != "nip98" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	var devRaw string
	if c, cErr := r.Cookie(auth.DeviceCookieName); cErr == nil {
		devRaw = c.Value
	}
	if err := s.auth.RevokeSessionAndDevice(r.Context(), p.UserID, p.TokenID, p.TrustedDeviceID, devRaw); err != nil {
		s.writeError(w, err)
		return
	}
	s.clearAuthCookies(w, r)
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
		Identifier     string `json:"identifier"`
		Username       string `json:"username"`
		Email          string `json:"email"`
		Password       string `json:"password"`
		RememberDevice bool   `json:"remember_device"`
		DeviceLabel    string `json:"device_label"`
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
	targetUID, _ := s.auth.LookupPasswordTargetAccount(r.Context(), ident)
	release, err := s.reservePasswordCheck(r, targetUID, ident, true)
	if err != nil {
		s.writeError(w, err)
		return
	}
	var devLabel *string
	if req.RememberDevice {
		l := strings.TrimSpace(req.DeviceLabel)
		devLabel = &l
	}
	sess, err := s.auth.LoginPasswordWithDevice(r.Context(), ident, req.Password, devLabel)
	if err != nil {
		release(errors.Is(err, auth.ErrServiceBusy))
		s.writeError(w, err)
		return
	}
	release(true)
	s.setSessionCookie(w, r, sess.Token)
	if sess.DeviceCookieValue != "" {
		s.setDeviceCookie(w, r, sess.DeviceCookieValue)
	}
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

	callerUID := ""
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if authz != "" {
		p, aErr := s.auth.AuthenticateRequestURLs(r.Context(), r, s.ExpectedRequestURLs(r), body)
		if aErr != nil {
			s.writeError(w, aErr)
			return
		}
		if p.TokenKind != "session" && p.TokenKind != "nip98" {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		callerUID = p.UserID
	} else {
		p, aErr := s.auth.AuthenticateRequestURLs(r.Context(), r, s.ExpectedRequestURLs(r), body)
		if aErr == nil {
			if err := s.verifyCookieCSRF(r, body); err != nil {
				s.writeError(w, err)
				return
			}
			if p.TokenKind != "session" && p.TokenKind != "nip98" {
				s.writeError(w, auth.ErrForbidden)
				return
			}
			callerUID = p.UserID
		} else {
			// Revoked or expired session cookie is treated as anonymous (SCHEMA.md §8 / R4-A8).
			if err := s.verifyJSONOriginCSRF(r, body); err != nil {
				s.writeError(w, err)
				return
			}
		}
	}

	var req struct {
		Token          string `json:"token"`
		SignupTicket   string `json:"signup_ticket"`
		Username       string `json:"username"`
		DisplayName    string `json:"display_name"`
		Password       string `json:"password"`
		RememberDevice bool   `json:"remember_device"`
		DeviceLabel    string `json:"device_label"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}

	// Refuse before DB mutation if archive.json on disk is undecodable/unparseable (R4-S1).
	var preSlug string
	if req.SignupTicket != "" {
		_ = s.db.QueryRowContext(r.Context(),
			`SELECT a.slug FROM auth_challenges c JOIN invitations i ON i.id = c.invitation_id JOIN archives a ON a.id = i.archive_id WHERE c.challenge = ?`,
			req.SignupTicket,
		).Scan(&preSlug)
	} else if req.Token != "" {
		_ = s.db.QueryRowContext(r.Context(),
			`SELECT a.slug FROM invitations i JOIN archives a ON a.id = i.archive_id WHERE i.token_hash = ?`,
			auth.HashToken(req.Token),
		).Scan(&preSlug)
	}
	if preSlug != "" {
		preDir := filepath.Join(s.cfg.DataDir, "archives", preSlug)
		if err := archive.CheckArchiveManifestWritable(preDir); err != nil {
			s.writeError(w, err)
			return
		}
	}

	var devLabel *string
	if callerUID == "" && req.RememberDevice {
		l := strings.TrimSpace(req.DeviceLabel)
		devLabel = &l
	}

	var res *auth.AcceptInviteResult
	if req.SignupTicket != "" {
		if callerUID != "" {
			s.writeError(w, fmt.Errorf("%w: already signed in", auth.ErrForbidden))
			return
		}
		res, err = s.auth.AcceptNpubInviteWithDevice(r.Context(), req.SignupTicket, req.Username, req.DisplayName, devLabel)
	} else {
		res, err = s.auth.AcceptEmailInviteFull(r.Context(), req.Token, req.Username, req.DisplayName, req.Password, callerUID, devLabel)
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
		if res.Session.DeviceCookieValue != "" {
			s.setDeviceCookie(w, r, res.Session.DeviceCookieValue)
		}
	} else {
		status = http.StatusOK
	}
	s.writeJSON(w, status, res)
}

func (s *Server) extractStepUpHeaderEvent(r *http.Request) (*nostr.Event, bool, error) {
	hdr := strings.TrimSpace(r.Header.Get("X-TimeStamp-Step-Up"))
	if hdr == "" {
		return nil, false, nil
	}
	if !strings.HasPrefix(hdr, "Nostr ") {
		return nil, true, auth.ErrStepUpRequired
	}
	enc := strings.TrimSpace(strings.TrimPrefix(hdr, "Nostr "))
	rawJSON, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		rawJSON, err = base64.RawURLEncoding.DecodeString(enc)
		if err != nil {
			return nil, true, auth.ErrStepUpRequired
		}
	}
	var ev nostr.Event
	if err := json.Unmarshal(rawJSON, &ev); err != nil {
		return nil, true, auth.ErrStepUpRequired
	}
	return &ev, true, nil
}

// verifyStepUp enforces SCHEMA.md §8 SM 3 uniformly across all credential and admin routes:
// failed step-up ALWAYS returns auth.ErrStepUpRequired (403 {"error":"step-up authentication required"}).
func (s *Server) verifyStepUp(r *http.Request, p *auth.Principal, body []byte, currentPassword *string) error {
	if currentPassword != nil && *currentPassword != "" {
		release, err := s.reservePasswordCheck(r, p.UserID, "", false)
		if err != nil {
			return err
		}
		err = s.auth.VerifyUserPassword(r.Context(), p.UserID, *currentPassword)
		if err != nil {
			if errors.Is(err, auth.ErrServiceBusy) {
				release(true)
				return err
			}
			release(false)
			return auth.ErrStepUpRequired
		}
		release(true)
		return nil
	}
	headerEv, hasHeader, hdrErr := s.extractStepUpHeaderEvent(r)
	if hdrErr != nil {
		return auth.ErrStepUpRequired
	}
	if hasHeader {
		return s.auth.VerifyStepUp(r.Context(), p.UserID, auth.StepUpProof{
			HeaderEvent:    headerEv,
			BodyBytes:      body,
			ExpectedURLs:   s.ExpectedRequestURLs(r),
			ExpectedMethod: r.Method,
		})
	}
	if p.TokenKind == "nip98" && p.NIP98HasPayloadTag {
		return s.auth.VerifyStepUp(r.Context(), p.UserID, auth.StepUpProof{
			TokenKind:          p.TokenKind,
			ActorPubkey:        p.SignedInWithPubkey,
			NIP98HasPayloadTag: true,
		})
	}
	return auth.ErrStepUpRequired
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
	if patch.Email != nil || patch.RemovePassword || patch.Password != nil || patch.EmailResetAllowed != nil {
		if err := s.verifyStepUp(r, p, body, patch.CurrentPassword); err != nil {
			s.writeError(w, err)
			return
		}
		patch.StepUpPreVerified = true
	}
	patch.KeepTrustedDevice = p.TrustedDeviceID
	patch.AllowEmailVerification = s.currentMailer() != nil
	u, err := s.auth.UpdateProfileURLs(r.Context(), p.UserID, p.TokenID, p.TokenKind, p.SignedInWithPubkey, s.ExpectedRequestURLs(r), r.Method, patch)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if patch.Email != nil && u.PendingEmail != nil && *u.PendingEmail != "" {
		_ = s.sendEmailVerificationLink(r.Context(), u.ID, *u.PendingEmail)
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
		Label           string      `json:"label"`
		Event           nostr.Event `json:"event"`
		CurrentPassword *string     `json:"current_password"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.verifyStepUp(r, p, body, req.CurrentPassword); err != nil {
		s.writeError(w, err)
		return
	}
	k, err := s.auth.AddNostrKeyWithStepUpAndDeviceURLs(r.Context(), p.UserID, &req.Event, s.ExpectedRequestURLs(r), r.Method, req.Label, auth.StepUpProof{PreVerified: true}, p.TrustedDeviceID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, k)
}

func (s *Server) handleRemoveNostrKey(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	pk := r.PathValue("pubkey")
	var req struct {
		CurrentPassword *string `json:"current_password"`
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := decodeJSON(body, &req); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if err := s.verifyStepUp(r, p, body, req.CurrentPassword); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.auth.RemoveNostrKeyWithStepUpAndDevice(r.Context(), p.UserID, pk, auth.StepUpProof{PreVerified: true}, p.TrustedDeviceID); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	devs, err := s.auth.ListTrustedDevices(r.Context(), p.UserID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"devices": devs})
}

func (s *Server) handleRevokeDevice(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	if err := s.auth.RevokeTrustedDevice(r.Context(), p.UserID, r.PathValue("id")); err != nil {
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

// handleUpdateToken edits an agent key's access in place (SCHEMA §11.9).
// Only label, archive_ids, allowed_visibilities and scopes may be sent.
func (s *Server) handleUpdateToken(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	var req struct {
		Label               *string   `json:"label"`
		ArchiveIDs          *[]string `json:"archive_ids"`
		AllowedVisibilities *[]string `json:"allowed_visibilities"`
		Scopes              *[]string `json:"scopes"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if len(bytes.TrimSpace(body)) == 0 || dec.Decode(&req) != nil || dec.More() {
		s.writeError(w, auth.ErrInvalidBody)
		return
	}
	tv, err := s.auth.UpdateTokenAccess(r.Context(), p, r.PathValue("id"), auth.TokenEdit{
		Label: req.Label, ArchiveIDs: req.ArchiveIDs, AllowedVisibilities: req.AllowedVisibilities, Scopes: req.Scopes,
	})
	if err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			// Hidden equals missing: another person's key, a session, a revoked
			// key and an unknown id all answer exactly this.
			s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, tv)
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
		Password        string  `json:"password"`
		CurrentPassword *string `json:"current_password"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.verifyStepUp(r, p, body, req.CurrentPassword); err != nil {
		s.writeError(w, err)
		return
	}
	targetID := r.PathValue("id")
	keepTok, keepDev := "", ""
	if targetID == p.UserID {
		keepTok = p.TokenID
		keepDev = p.TrustedDeviceID
	}
	if err := s.auth.AdminResetPasswordWithKeep(r.Context(), targetID, req.Password, keepTok, keepDev); err != nil {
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
		Npub            string  `json:"npub"`
		Label           string  `json:"label"`
		CurrentPassword *string `json:"current_password"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.verifyStepUp(r, p, body, req.CurrentPassword); err != nil {
		s.writeError(w, err)
		return
	}
	targetID := r.PathValue("id")
	keepDev := ""
	if targetID == p.UserID {
		keepDev = p.TrustedDeviceID
	}
	k, err := s.auth.AdminAttachNostrKeyWithKeep(r.Context(), targetID, req.Npub, req.Label, keepDev)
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

func (s *Server) setDeviceCookie(w http.ResponseWriter, r *http.Request, rawCookieValue string) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.DeviceCookieName,
		Value:    rawCookieValue,
		Path:     "/api/v1/auth",
		MaxAge:   int(auth.TrustedDeviceTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearAuthCookies(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     auth.DeviceCookieName,
		Value:    "",
		Path:     "/api/v1/auth",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}
