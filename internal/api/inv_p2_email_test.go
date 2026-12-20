package api

// Phase 2 invariant target tests for email sending (INVARIANTS.md rules 15 and 28,
// SCHEMA.md §10.7; review item P2-G1).
//
// The SMTP sender is replaced through the SetMailer test seam (SCHEMA §10.8),
// reached only by an interface check on *Server. Sends may be synchronous or
// queued: after the requests, invP2MailSettle runs RunJobsUntilIdle when the
// server offers it and then waits until the recorded mail count stops changing.
//
// Reset-token parsing: the token is taken from the first link in the mail body
// carrying a "token=" query or fragment parameter (URL-unescaped); failing that,
// from the longest run of at least 32 URL-safe characters ([A-Za-z0-9_-]) in the
// body. Every top-level identifier here starts with invP2Mail / TestInvP2Mail.

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/config"
)

type invP2MailMailerHook interface {
	SetMailer(send func(to, subject, body string) error)
}

type invP2MailJobsHook interface {
	RunJobsUntilIdle(ctx context.Context) error
}

type invP2MailMsg struct{ to, subject, body string }

// invP2MailRecorder is a thread-safe fake mailer.
type invP2MailRecorder struct {
	mu   sync.Mutex
	msgs []invP2MailMsg
}

func (m *invP2MailRecorder) send(to, subject, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.msgs = append(m.msgs, invP2MailMsg{to, subject, body})
	return nil
}

func (m *invP2MailRecorder) total() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.msgs)
}

// to returns the messages sent to addr (compared normalized).
func (m *invP2MailRecorder) to(addr string) []invP2MailMsg {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []invP2MailMsg
	for _, x := range m.msgs {
		if invP2MailNorm(x.to) == invP2MailNorm(addr) {
			out = append(out, x)
		}
	}
	return out
}

func invP2MailNorm(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

type invP2MailEnv struct {
	*invAuthR4Env
	mail *invP2MailRecorder
}

// invP2MailNewEnv is an auth rig (settable clock, trusted loopback proxy so
// X-Forwarded-For picks the client address, generous request-rate limit) with
// the fake mailer installed before the server serves.
func invP2MailNewEnv(t *testing.T) *invP2MailEnv {
	t.Helper()
	clock := invAuthNewClock(time.Now().UTC())
	lim := &invAuthLimitSet{perAddr: invAuthSpecPerAddr, perAcct: invAuthSpecPerAcct, perDev: invAuthSpecPerDev, rateMapCap: invAuthRateMapCapFallback}
	rec := &invP2MailRecorder{}
	hooked := false
	pre := func(s *Server) {
		s.now = clock.now
		s.auth.WithClock(clock.now)
		s.SetRateLimits(1000000, lim.perAcct)
		if h, ok := any(s).(invP2MailMailerHook); ok {
			h.SetMailer(rec.send)
			hooked = true
		}
	}
	r := invAuthNewRig(t, func(c *config.Config) { c.TrustProxy = true }, pre)
	if !hooked {
		t.Fatalf("[P2-G1][RULE-28] Server lacks test seam SetMailer (SCHEMA §10.8)")
	}
	return &invP2MailEnv{invAuthR4Env: &invAuthR4Env{invAuthRig: r, t: t, clock: clock, lim: lim}, mail: rec}
}

// user creates a password member and sets its email fixture directly.
func (e *invP2MailEnv) user(username, email string, verified, resetAllowed bool) string {
	e.t.Helper()
	pw := username + "-secret-pass-123"
	invAuthEmailMember(e.t, e.invAuthRig, "family", username, email, pw)
	var ver any
	if verified {
		ver = e.clock.now().Format(time.RFC3339)
	}
	allowed := 0
	if resetAllowed {
		allowed = 1
	}
	if _, err := e.db.Exec(`UPDATE users SET email = ?, pending_email = NULL, email_verified_utc = ?, email_reset_allowed = ? WHERE username = ?`,
		email, ver, allowed, username); err != nil {
		e.t.Fatalf("setup: email fixture for %s: %v", username, err)
	}
	return pw
}

// reset POSTs /api/v1/auth/password-reset from client address ip.
func (e *invP2MailEnv) reset(email, ip string) invAuthResp {
	e.t.Helper()
	return e.send(invAuthReq{method: "POST", path: "/api/v1/auth/password-reset", jsonBody: map[string]any{"email": email},
		header: invAuthHdr("Origin", e.baseURL, "X-Forwarded-For", ip)})
}

// confirm POSTs /api/v1/auth/password-reset/confirm.
func (e *invP2MailEnv) confirm(token, newPassword, ip string) invAuthResp {
	e.t.Helper()
	return e.send(invAuthReq{method: "POST", path: "/api/v1/auth/password-reset/confirm", jsonBody: map[string]any{"token": token, "new_password": newPassword},
		header: invAuthHdr("Origin", e.baseURL, "X-Forwarded-For", ip)})
}

// settle drains queued work and waits until no new mail arrives for 200 ms (max 5 s).
func (e *invP2MailEnv) settle() {
	e.t.Helper()
	if h, ok := any(e.srv).(invP2MailJobsHook); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := h.RunJobsUntilIdle(ctx); err != nil {
			e.t.Errorf("[P2-G1] RunJobsUntilIdle: %v", err)
		}
		cancel()
	}
	last, stable := e.mail.total(), 0
	for deadline := time.Now().Add(5 * time.Second); stable < 4 && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
		if n := e.mail.total(); n != last {
			last, stable = n, 0
		} else {
			stable++
		}
	}
}

var (
	invP2MailTokenParam = regexp.MustCompile(`[?&#]token=([A-Za-z0-9._~%+\-]+)`)
	invP2MailTokenRun   = regexp.MustCompile(`[A-Za-z0-9_\-]{32,}`)
)

// invP2MailToken extracts the reset token from a mail body (see the file comment).
func invP2MailToken(body string) string {
	if m := invP2MailTokenParam.FindStringSubmatch(body); m != nil {
		if v, err := url.PathUnescape(m[1]); err == nil {
			return v
		}
		return m[1]
	}
	best := ""
	for _, s := range invP2MailTokenRun.FindAllString(body, -1) {
		if len(s) > len(best) {
			best = s
		}
	}
	return best
}

// TestInvP2MailResetAlwaysSame202AndCapsSends: password reset answers one
// byte-identical 202 whatever the address, sends only to a verified address
// that allows email reset, and never more than 3 per normalized address per hour.
func TestInvP2MailResetAlwaysSame202AndCapsSends(t *testing.T) {
	e := invP2MailNewEnv(t)
	e.user("mia", "mia@example.com", true, true)
	e.user("noreset", "noreset@example.com", true, false)
	e.user("unver", "unver@example.com", false, true)
	e.user("norma", "norma@example.com", true, true)

	unknown := e.reset("nobody-here@example.com", "198.51.100.200")
	if unknown.code != 202 {
		t.Errorf("[P2-G1][RULE-28] reset for an unknown email -> %d %s, want 202", unknown.code, unknown.raw)
	}
	same := func(who string, res invAuthResp) {
		t.Helper()
		if res.code != unknown.code || res.raw != unknown.raw {
			t.Errorf("[P2-G1][RULE-28] reset for %s -> %d %q, want byte-identical to the unknown-email answer %d %q", who, res.code, res.raw, unknown.code, unknown.raw)
		}
	}
	same("a second unknown email", e.reset("nobody-else@example.com", "198.51.100.201"))

	for i := 1; i <= 6; i++ {
		same(fmt.Sprintf("a verified, reset-allowed account (request %d of 6)", i), e.reset("mia@example.com", fmt.Sprintf("198.51.100.%d", i)))
	}
	for i := 1; i <= 3; i++ {
		same("an account with email_reset_allowed = 0", e.reset("noreset@example.com", fmt.Sprintf("198.51.100.%d", 20+i)))
		same("an unverified email", e.reset("unver@example.com", fmt.Sprintf("198.51.100.%d", 30+i)))
	}
	e.settle()
	got := len(e.mail.to("mia@example.com"))
	if got == 0 {
		t.Fatalf("[P2-G1][RULE-23] six resets for a verified, reset-allowed account sent no email at all; nothing was exercised")
	}
	if got != 3 {
		t.Errorf("[P2-G1][RULE-28] six resets for one address sent %d emails, want exactly 3 per hour", got)
	}
	for _, addr := range []string{"noreset@example.com", "unver@example.com", "nobody-here@example.com", "nobody-else@example.com"} {
		if n := len(e.mail.to(addr)); n != 0 {
			t.Errorf("[P2-G1][RULE-28] %d emails went to %s, want none", n, addr)
		}
	}

	// Case and whitespace variants count toward the same cap.
	for i := 1; i <= 3; i++ {
		same("norma (exact address)", e.reset("norma@example.com", fmt.Sprintf("198.51.100.%d", 40+i)))
	}
	e.settle()
	if n := len(e.mail.to("norma@example.com")); n != 3 {
		t.Fatalf("[P2-G1][RULE-23] three resets for norma sent %d emails, want 3 before testing variants", n)
	}
	for i, v := range []string{"Norma@Example.com", "  NORMA@EXAMPLE.COM  ", "norma@EXAMPLE.com\t"} {
		same(fmt.Sprintf("norma variant %q", v), e.reset(v, fmt.Sprintf("198.51.100.%d", 50+i)))
	}
	e.settle()
	if n := len(e.mail.to("norma@example.com")); n != 3 {
		t.Errorf("[P2-G1][RULE-28] case/whitespace variants of an address got past the cap: %d emails, want 3 (cap is per normalized address)", n)
	}
	if n := e.mail.total(); n != 6 {
		t.Errorf("[P2-G1][RULE-28] %d emails sent in total, want 6 (3 to mia, 3 to norma)", n)
	}
}

// TestInvP2MailResetConfirmRevokesEverything: the emailed token sets a new
// password once; on success every session, minted token and trusted device of the
// account stops working (rule 15); a reused, bogus or expired token changes nothing.
func TestInvP2MailResetConfirmRevokesEverything(t *testing.T) {
	e := invP2MailNewEnv(t)
	pw1 := e.user("rita", "rita@example.com", true, true)
	const pw2, pw3, pw4 = "rita-new-pass-456789", "rita-third-pass-789", "rita-fourth-pass-012"
	ritaID := invAuthUserID(t, e.invAuthRig, "rita")

	s1, dev := e.rememberedLogin("rita", pw1, "198.51.100.10")
	if s1 == "" || dev == nil {
		t.Fatalf("setup: remembered login gave session %q, device cookie %v", s1, dev)
	}
	s2 := invAuthR4Token(e.login("rita", pw1, "198.51.100.11", nil, false))
	minted := invAuthMint(t, e.invAuthRig, s1, map[string]any{"kind": "api", "label": "p2mail", "scopes": []string{"read"}})
	for name, tok := range map[string]string{"remembered session": s1, "second session": s2, "minted token": minted} {
		if invAuthStatus(t, e.invAuthRig, tok) != 200 {
			t.Fatalf("setup: rita's %s does not authenticate before the reset", name)
		}
	}
	if live, err := e.deviceLive(dev.Value); err != nil || !live {
		t.Fatalf("setup: rita's trusted device is not live before the reset (err %v)", err)
	}

	if res := e.reset("rita@example.com", "198.51.100.12"); res.code != 202 {
		t.Errorf("[P2-G1][RULE-28] reset for rita -> %d %s, want 202", res.code, res.raw)
	}
	e.settle()
	msgs := e.mail.to("rita@example.com")
	if len(msgs) != 1 {
		t.Fatalf("[P2-G1][RULE-23] reset for a verified, reset-allowed account sent %d emails, want 1", len(msgs))
	}
	tok1 := invP2MailToken(msgs[0].body)
	if tok1 == "" {
		t.Fatalf("[P2-G1] no reset token found in the mail body: %q", msgs[0].body)
	}

	if res := e.confirm("not-a-real-reset-token-0123456789abcdef", pw3, "198.51.100.13"); res.code < 400 {
		t.Errorf("[P2-G1][RULE-15] confirm with a bogus token -> %d, want a 4xx", res.code)
	}
	res := e.confirm(tok1, pw2, "198.51.100.13")
	if res.code != 200 && res.code != 204 {
		t.Fatalf("[P2-G1][RULE-15] confirm with the emailed token -> %d %s, want 200/204", res.code, res.raw)
	}
	for name, tok := range map[string]string{"remembered session": s1, "second session": s2, "minted token": minted} {
		if c := invAuthStatus(t, e.invAuthRig, tok); c == 200 {
			t.Errorf("[P2-G1][RULE-15] rita's %s still authenticates after a password reset", name)
		}
	}
	if live, err := e.deviceLive(dev.Value); err != nil || live {
		t.Errorf("[P2-G1][RULE-15] rita's trusted device survives a password reset (live=%v, err %v)", live, err)
	}
	if n, err := e.liveDevices(ritaID); err != nil || n != 0 {
		t.Errorf("[P2-G1][RULE-15] rita has %d live trusted devices after a password reset, want 0 (err %v)", n, err)
	}
	if c := e.login("rita", pw1, "198.51.100.14", dev, false).code; c == 200 {
		t.Errorf("[P2-G1][RULE-15] the old password (with the old device cookie) still signs in after reset")
	}
	if c := e.login("rita", pw2, "198.51.100.15", nil, false).code; c != 200 {
		t.Errorf("[P2-G1] the new password does not sign in after reset: %d", c)
	}

	// The token works once.
	if res := e.confirm(tok1, pw3, "198.51.100.16"); res.code < 400 {
		t.Errorf("[P2-G1][RULE-28] reusing a reset token -> %d, want a 4xx", res.code)
	}
	if c := e.login("rita", pw3, "198.51.100.17", nil, false).code; c == 200 {
		t.Errorf("[P2-G1][RULE-28] a reused reset token changed the password")
	}
	if c := e.login("rita", pw2, "198.51.100.18", nil, false).code; c != 200 {
		t.Errorf("[P2-G1][RULE-28] after a reused-token confirm, the password set by the first confirm no longer works: %d", c)
	}

	// The token expires after an hour (server clock).
	if res := e.reset("rita@example.com", "198.51.100.19"); res.code != 202 {
		t.Errorf("[P2-G1] second reset for rita -> %d, want 202", res.code)
	}
	e.settle()
	msgs = e.mail.to("rita@example.com")
	if len(msgs) != 2 {
		t.Fatalf("[P2-G1][RULE-23] second reset (2 of 3 allowed this hour) sent %d emails in total, want 2", len(msgs))
	}
	tok2 := invP2MailToken(msgs[1].body)
	if tok2 == "" || tok2 == tok1 {
		t.Fatalf("[P2-G1] second reset mail has no fresh token (got %q)", tok2)
	}
	e.clock.add(61 * time.Minute)
	if res := e.confirm(tok2, pw4, "198.51.100.20"); res.code < 400 {
		t.Errorf("[P2-G1][RULE-28] a reset token 61 minutes old -> %d, want a 4xx (tokens expire after an hour)", res.code)
	}
	if c := e.login("rita", pw4, "198.51.100.21", nil, false).code; c == 200 {
		t.Errorf("[P2-G1][RULE-28] an expired reset token changed the password")
	}
}

// TestInvP2MailVerifyBoundToPendingEmail verifies that email_verify tokens are
// bound to the pending_email they were issued for, that changing pending_email
// invalidates prior tokens, that non-email profile edits do not send verify
// emails, and that disabled accounts cannot confirm email verification.
func TestInvP2MailVerifyBoundToPendingEmail(t *testing.T) {
	e := invP2MailNewEnv(t)
	pw := e.user("vera", "vera-init@example.com", false, true)
	sess := invAuthR4Token(e.login("vera", pw, "198.51.100.30", nil, false))
	veraID := invAuthUserID(t, e.invAuthRig, "vera")

	patchProfile := func(body map[string]any) invAuthResp {
		t.Helper()
		return e.send(invAuthReq{method: "PATCH", path: "/api/v1/me/profile", bearer: sess, jsonBody: body})
	}
	confirmEmail := func(tok string) invAuthResp {
		t.Helper()
		return e.send(invAuthReq{method: "POST", path: "/api/v1/auth/email-verify/confirm", jsonBody: map[string]any{"token": tok}})
	}

	if res := patchProfile(map[string]any{"email": "first@example.com", "current_password": pw}); res.code != 200 {
		t.Fatalf("set first pending_email -> %d %s", res.code, res.raw)
	}
	e.settle()
	msgs1 := e.mail.to("first@example.com")
	if len(msgs1) != 1 {
		t.Fatalf("expected 1 verify email to first@example.com, got %d", len(msgs1))
	}
	tok1 := invP2MailToken(msgs1[0].body)
	if tok1 == "" {
		t.Fatalf("no token in mail: %q", msgs1[0].body)
	}

	// Non-email profile patch while pending_email is set must NOT send another email.
	if res := patchProfile(map[string]any{"display_name": "Vera Updated"}); res.code != 200 {
		t.Fatalf("display_name patch -> %d %s", res.code, res.raw)
	}
	e.settle()
	if n := len(e.mail.to("first@example.com")); n != 1 {
		t.Errorf("non-email profile patch sent extra verify email (got %d, want 1)", n)
	}

	// Switch pending_email to victim@example.com: tok1 MUST NOT verify victim@example.com.
	if res := patchProfile(map[string]any{"email": "victim@example.com", "current_password": pw}); res.code != 200 {
		t.Fatalf("set victim pending_email -> %d %s", res.code, res.raw)
	}
	e.settle()
	msgs2 := e.mail.to("victim@example.com")
	if len(msgs2) != 1 {
		t.Fatalf("expected 1 verify email to victim@example.com, got %d", len(msgs2))
	}
	tok2 := invP2MailToken(msgs2[0].body)
	if tok2 == "" {
		t.Fatalf("no token in mail: %q", msgs2[0].body)
	}
	if res := confirmEmail(tok1); res.code < 400 {
		t.Errorf("[SECURITY] tok1 (issued for first@example.com) verified victim@example.com -> %d %s, want 4xx", res.code, res.raw)
	}
	var curEmail, curVer string
	_ = e.db.QueryRow(`SELECT COALESCE(email,''), COALESCE(email_verified_utc,'') FROM users WHERE id = ?`, veraID).Scan(&curEmail, &curVer)
	if curEmail == "victim@example.com" && curVer != "" {
		t.Fatalf("[SECURITY] victim@example.com was wrongly marked verified by tok1")
	}

	// Disabled user cannot confirm even a matching token.
	if _, err := e.db.Exec(`UPDATE users SET status = 'disabled' WHERE id = ?`, veraID); err != nil {
		t.Fatal(err)
	}
	if res := confirmEmail(tok2); res.code < 400 {
		t.Errorf("disabled user confirmed email verification -> %d %s, want 4xx", res.code, res.raw)
	}
	if _, err := e.db.Exec(`UPDATE users SET status = 'active' WHERE id = ?`, veraID); err != nil {
		t.Fatal(err)
	}
	if res := confirmEmail(tok2); res.code != 200 {
		t.Errorf("active user with matching tok2 -> %d %s, want 200", res.code, res.raw)
	}
	_ = e.db.QueryRow(`SELECT COALESCE(email,''), COALESCE(email_verified_utc,'') FROM users WHERE id = ?`, veraID).Scan(&curEmail, &curVer)
	if curEmail != "victim@example.com" || curVer == "" {
		t.Errorf("after valid confirm: email=%q verified=%q, want victim@example.com verified", curEmail, curVer)
	}
}

// TestInvP2MailResetRespectsPostRequestDisable verifies that disabling
// email_reset_allowed after requesting a reset invalidates the in-flight link.
func TestInvP2MailResetRespectsPostRequestDisable(t *testing.T) {
	e := invP2MailNewEnv(t)
	pw := e.user("otis", "otis@example.com", true, true)
	sess := invAuthR4Token(e.login("otis", pw, "198.51.100.40", nil, false))
	if res := e.reset("otis@example.com", "198.51.100.41"); res.code != 202 {
		t.Fatalf("reset -> %d %s", res.code, res.raw)
	}
	e.settle()
	msgs := e.mail.to("otis@example.com")
	if len(msgs) != 1 {
		t.Fatalf("expected 1 reset email, got %d", len(msgs))
	}
	tok := invP2MailToken(msgs[0].body)
	if res := e.send(invAuthReq{
		method:   "PATCH",
		path:     "/api/v1/me/profile",
		bearer:   sess,
		jsonBody: map[string]any{"email_reset_allowed": false, "current_password": pw},
	}); res.code != 200 {
		t.Fatalf("disable email_reset_allowed -> %d %s", res.code, res.raw)
	}
	if res := e.confirm(tok, "new-secret-pass-9999", "198.51.100.42"); res.code < 400 {
		t.Errorf("[SECURITY] in-flight reset token succeeded after email_reset_allowed=false -> %d %s, want 4xx", res.code, res.raw)
	}
	if c := e.login("otis", pw, "198.51.100.43", nil, false).code; c != 200 {
		t.Errorf("old password stopped working after refused reset: %d", c)
	}
}
