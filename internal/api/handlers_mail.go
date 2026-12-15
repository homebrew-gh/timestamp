package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/outbound"
)

const (
	emailTokenTTL     = 1 * time.Hour
	emailSendCapCount = 3
	emailSendCapWin   = 1 * time.Hour
)

// SetMailer installs an email delivery function for tests (SCHEMA.md §10.8).
func (s *Server) SetMailer(send func(to, subject, body string) error) {
	s.seamMu.Lock()
	defer s.seamMu.Unlock()
	s.mailerFn = send
}

func (s *Server) currentMailer() func(to, subject, body string) error {
	s.seamMu.RLock()
	fn := s.mailerFn
	s.seamMu.RUnlock()
	if fn != nil {
		return fn
	}
	if strings.TrimSpace(s.cfg.SMTPHost) == "" {
		return nil
	}
	return s.sendViaSMTP
}

func normalizeEmailAddress(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// sendEmailWithCap enforces the §10.7 3/hr per-normalized-address cap shared across
// password reset links, email verification links, and email notification tests.
// Returns (sent, capped, err). When mailer is unconfigured, returns (false, false, errNotConfigured).
func (s *Server) sendEmailWithCap(to, subject, body string) (bool, bool, error) {
	norm := normalizeEmailAddress(to)
	if norm == "" || !strings.Contains(norm, "@") || strings.ContainsAny(norm, "\r\n") {
		return false, false, errors.New("invalid recipient email")
	}
	mailer := s.currentMailer()
	if mailer == nil {
		return false, false, errors.New("mailer not configured")
	}
	now := s.now().UTC()
	if !s.emailSendLimiter.Allow("mail:"+norm, now, emailSendCapCount, emailSendCapWin) {
		return false, true, nil
	}
	if err := mailer(norm, subject, body); err != nil {
		return false, false, err
	}
	return true, false, nil
}

func (s *Server) sendViaSMTP(to, subject, body string) error {
	host := strings.TrimSpace(s.cfg.SMTPHost)
	port := s.cfg.SMTPPort
	if port <= 0 {
		port = 587
	}
	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	from := strings.TrimSpace(s.cfg.SMTPFrom)
	if from == "" {
		from = "timestamp@localhost"
	}

	ctx, cancel := context.WithTimeout(context.Background(), outbound.DefaultRequestTimeout)
	defer cancel()
	conn, err := outbound.DialContext(ctx, s.outboundPolicy(false, outbound.DefaultRequestTimeout), "tcp", addr)
	if err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer func() { _ = c.Quit() }()

	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if s.cfg.SMTPUser != "" {
		if err := c.Auth(smtp.PlainAuth("", s.cfg.SMTPUser, s.cfg.SMTPPass, host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	wc, err := c.Data()
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n", from, to, subject, body)
	if _, err := wc.Write([]byte(msg)); err != nil {
		_ = wc.Close()
		return err
	}
	return wc.Close()
}

func (s *Server) publicBaseURL() string {
	base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicURL), "/")
	if base != "" {
		return base
	}
	addr := strings.TrimSpace(s.cfg.ListenAddr)
	if addr == "" {
		addr = "127.0.0.1:8765"
	}
	return "http://" + addr
}

func (s *Server) sendEmailVerificationLink(ctx context.Context, userID, pendingEmail string) error {
	if s.currentMailer() == nil {
		return nil
	}
	tok, err := s.auth.CreateEmailChallenge(ctx, userID, "email_verify", emailTokenTTL)
	if err != nil {
		return err
	}
	link := fmt.Sprintf("%s/verify-email?token=%s", s.publicBaseURL(), tok)
	body := fmt.Sprintf("Confirm your TimeStamp email address by visiting:\n\n%s\n\nThis link expires in 1 hour.\n", link)
	_, _, err = s.sendEmailWithCap(pendingEmail, "Verify your TimeStamp email", body)
	return err
}

func (s *Server) handlePasswordResetRequest(w http.ResponseWriter, r *http.Request) {
	if err := s.checkAuthIPRateLimit(r); err != nil {
		s.writeError(w, err)
		return
	}
	body, err := readBodyBytes(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if s.isCookieAuthRequest(r) {
		if err := s.verifyJSONOriginCSRF(r, body); err != nil {
			s.writeError(w, err)
			return
		}
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}

	// Fixed 202 response regardless of account existence, verification, permission,
	// mailer presence, or 3/hr send cap (SCHEMA.md §10.7).
	ack := func() {
		s.writeJSON(w, http.StatusAccepted, map[string]any{
			"status": "If an eligible verified account matches that email, a password reset link has been sent.",
		})
	}

	if s.currentMailer() == nil {
		ack()
		return
	}
	uid, normEmail, ok, err := s.auth.LookupPasswordResetCandidate(r.Context(), req.Email)
	if err != nil || !ok {
		ack()
		return
	}
	tok, err := s.auth.CreateEmailChallenge(r.Context(), uid, "password_reset", emailTokenTTL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "password reset challenge error: %v\n", err)
		ack()
		return
	}
	link := fmt.Sprintf("%s/reset-password?token=%s", s.publicBaseURL(), tok)
	mailBody := fmt.Sprintf("A password reset was requested for your TimeStamp account.\n\nReset link: %s\n\nThis link works once and expires in 1 hour.\n", link)
	if _, _, err := s.sendEmailWithCap(normEmail, "Reset your TimeStamp password", mailBody); err != nil {
		fmt.Fprintf(os.Stderr, "password reset send error: %v\n", err)
	}
	ack()
}

func (s *Server) handlePasswordResetConfirm(w http.ResponseWriter, r *http.Request) {
	if err := s.checkAuthIPRateLimit(r); err != nil {
		s.writeError(w, err)
		return
	}
	body, err := readBodyBytes(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if s.isCookieAuthRequest(r) {
		if err := s.verifyJSONOriginCSRF(r, body); err != nil {
			s.writeError(w, err)
			return
		}
	}
	var req struct {
		Token       string `json:"token"`
		NewPassword string `json:"new_password"`
		Password    string `json:"password"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	pw := req.NewPassword
	if pw == "" {
		pw = req.Password
	}
	if err := s.auth.ConfirmPasswordReset(r.Context(), req.Token, pw); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleEmailVerifyConfirm(w http.ResponseWriter, r *http.Request) {
	if err := s.checkAuthIPRateLimit(r); err != nil {
		s.writeError(w, err)
		return
	}
	body, err := readBodyBytes(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if s.isCookieAuthRequest(r) {
		if err := s.verifyJSONOriginCSRF(r, body); err != nil {
			s.writeError(w, err)
			return
		}
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.auth.ConfirmEmailVerification(r.Context(), req.Token); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}
