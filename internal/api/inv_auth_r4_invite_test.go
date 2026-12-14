package api

// Round-4 invitation-acceptance invariants. INVARIANTS.md rules 12, 17, 18;
// SCHEMA.md §8 "Auth, Pairing & Scoped Tokens" (POST /invitations/accept, logout).
// Findings: R4-A1, R4-A7, R4-A8, R4-A10 (PHASE1_ROUND4_REVIEW.md).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

// invAuthR4EveInvitesSam: eve (an ordinary contributor) creates her own archive and
// invites the admin's verified email to it, as an owner. Returns the invite token.
func invAuthR4EveInvitesSam(t *testing.T, e *invAuthR4Env, slug string) string {
	t.Helper()
	eve := invAuthEmailMember(t, e.invAuthRig, "family", "eve", "eve@example.com", "eve-password-1")
	if code, res := doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/archives", eve, map[string]any{"slug": slug, "title": "x", "kind": "family"}); code != 201 {
		t.Fatalf("eve creates archive: %d %v", code, res)
	}
	code, inv := doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/archives/"+slug+"/invitations", eve, map[string]any{"email": invAuthAdminEmail, "role": "owner"})
	itok, _ := inv["token"].(string)
	if code != 201 || itok == "" {
		t.Fatalf("eve invites sam: %d %v", code, inv)
	}
	return itok
}

// TestInvAuthR4InviteAcceptNeverChecksExistingPassword: R4-A1. An anonymous accept
// whose invitation email belongs to an existing account is 401 whatever password is
// sent: the password is never checked, so there is no oracle, no session and no
// way around the login limiter. The signed-in path adds the membership and mints nothing.
func TestInvAuthR4InviteAcceptNeverChecksExistingPassword(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	itok := invAuthR4EveInvitesSam(t, e, "evearch")
	var archID string
	if err := e.db.QueryRow(`SELECT id FROM archives WHERE slug = 'evearch'`).Scan(&archID); err != nil {
		t.Fatal(err)
	}
	accept := func(body map[string]any, ip string) invAuthResp {
		return e.send(invAuthReq{method: "POST", path: "/api/v1/invitations/accept", jsonBody: body,
			header: invAuthHdr("Origin", e.baseURL, "X-Forwarded-For", ip)})
	}

	cases := []struct {
		name string
		body map[string]any
	}{
		{"correct password", map[string]any{"token": itok, "password": invAuthAdminPass}},
		{"wrong password", map[string]any{"token": itok, "password": "wrong-password-1"}},
		{"no password", map[string]any{"token": itok}},
		{"correct password + new username", map[string]any{"token": itok, "username": "sam2", "password": invAuthAdminPass}},
	}
	var bodies []string
	for i, tc := range cases {
		res := accept(tc.body, fmt.Sprintf("198.51.100.%d", 10+i))
		if res.code != 401 {
			t.Errorf("[R4-A1] anonymous accept of an invitation addressed to an existing account (%s) -> %d %s; want 401 without checking any password",
				tc.name, res.code, res.errText())
		}
		if tok := invAuthR4Token(res); tok != "" {
			t.Errorf("[R4-A1] anonymous accept (%s) minted a session for the existing account", tc.name)
		}
		if c := invAuthR4Cookie(res, invAuthSessionCookieName); c != nil {
			t.Errorf("[R4-A1] anonymous accept (%s) set a session cookie", tc.name)
		}
		if c := invAuthR4Cookie(res, invAuthDeviceCookieName); c != nil {
			t.Errorf("[R4-A1] anonymous accept (%s) set a trusted-device cookie", tc.name)
		}
		bodies = append(bodies, res.raw)
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] {
			t.Errorf("[R4-A1] anonymous accept bodies differ (%s: %q vs %s: %q); the response must not depend on the password", cases[0].name, bodies[0], cases[i].name, bodies[i])
		}
	}
	if n := invAuthCount(t, e.invAuthRig, `SELECT COUNT(*) FROM archive_members WHERE archive_id = ? AND user_id = ?`, archID, e.adminID); n != 0 {
		t.Errorf("[R4-A1] anonymous accept made sam a member of eve's archive")
	}
	if n := invAuthCount(t, e.invAuthRig, `SELECT COUNT(*) FROM users WHERE username = 'sam2'`); n != 0 {
		t.Errorf("[R4-A1] anonymous accept created a second account for an existing account's email")
	}

	// The X1 repro: with the login limiter already refusing sam, accept still gives
	// nothing for the right password (and never counts as a password check).
	for i := 0; i < 25; i++ {
		accept(map[string]any{"token": itok, "password": fmt.Sprintf("guess-%d", i)}, "198.51.100.200")
	}
	if res := accept(map[string]any{"token": itok, "password": invAuthAdminPass}, "198.51.100.200"); res.code == 200 || res.code == 201 || invAuthR4Token(res) != "" {
		t.Errorf("[R4-A1] after 25 guesses, the correct password on /invitations/accept -> %d with a session=%v", res.code, invAuthR4Token(res) != "")
	}
	// Accept attempts never check sam's password, so they can't lock sam out either.
	if lr := e.login(invAuthAdminUser, invAuthAdminPass, "192.0.2.44", nil, false); lr.code != 200 {
		t.Errorf("[R4-A1] sam's own login refused after anonymous accept attempts against his invitation: %d %s", lr.code, lr.errText())
	}

	// Positive control: signed in, sam sends only {token}; the membership is added and
	// nothing is minted.
	before := invAuthTokensFor(t, e.invAuthRig, e.adminID)
	res := e.send(invAuthReq{method: "POST", path: "/api/v1/invitations/accept", bearer: e.admin, jsonBody: map[string]any{"token": itok}})
	if res.code < 200 || res.code >= 300 {
		t.Errorf("[R4-A1] over-block: signed-in sam could not accept his invitation with {token}: %d %s", res.code, res.errText())
	}
	if n := invAuthCount(t, e.invAuthRig, `SELECT COUNT(*) FROM archive_members WHERE archive_id = ? AND user_id = ?`, archID, e.adminID); n != 1 {
		t.Errorf("[R4-A1] signed-in accept did not add sam's membership")
	}
	if after := invAuthTokensFor(t, e.invAuthRig, e.adminID); after != before || invAuthR4Token(res) != "" ||
		invAuthR4Cookie(res, invAuthSessionCookieName) != nil || invAuthR4Cookie(res, invAuthDeviceCookieName) != nil {
		t.Errorf("[R4-A1] signed-in accept minted something (tokens %d -> %d, body token=%v, cookies=%v); it must only add the membership",
			before, after, invAuthR4Token(res) != "", res.cookies)
	}
}

// invAuthR4ArchiveRole reads a member's role from archives/<slug>/archive.json.
func invAuthR4ArchiveRole(t *testing.T, r *invAuthRig, slug, username string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.srv.cfg.DataDir, "archives", slug, "archive.json"))
	if err != nil {
		t.Fatalf("read archive.json: %v", err)
	}
	var m struct {
		Members []struct {
			Username string `json:"username"`
			Role     string `json:"role"`
		} `json:"members"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse archive.json: %v", err)
	}
	for _, mm := range m.Members {
		if mm.Username == username {
			return mm.Role
		}
	}
	return ""
}

func invAuthR4DBRole(t *testing.T, r *invAuthRig, archID, userID string) string {
	t.Helper()
	var role string
	_ = r.db.QueryRow(`SELECT role FROM archive_members WHERE archive_id = ? AND user_id = ?`, archID, userID).Scan(&role)
	return role
}

// TestInvAuthR4AcceptAsExistingMemberIsConflict: R4-A7. Accepting an invitation for
// an archive the caller already belongs to is 409 and changes no role, in the DB or
// in archive.json; reindex then agrees with the live DB.
func TestInvAuthR4AcceptAsExistingMemberIsConflict(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	// carol joins family as a reader.
	code, inv := doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/archives/family/invitations", e.admin, map[string]any{"email": "carol@example.com", "role": "reader"})
	itok, _ := inv["token"].(string)
	code, acc := doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/invitations/accept", "", map[string]any{"token": itok, "username": "carol", "password": "carol-password-1"})
	carol := invAuthSessionToken(acc)
	if code != 201 || carol == "" {
		t.Fatalf("carol accept: %d %v", code, acc)
	}
	carolID := invAuthUserID(t, e.invAuthRig, "carol")

	for _, tc := range []struct {
		name, who, tok, userID, inviteRole, wantRole string
	}{
		{"reader accepts an owner invite (elevation)", "carol", carol, carolID, "owner", "reader"},
		{"owner accepts a reader invite (demotion)", invAuthAdminUser, e.admin, e.adminID, "reader", "owner"},
	} {
		email := "carol@example.com"
		if tc.who == invAuthAdminUser {
			email = invAuthAdminEmail
		}
		_, inv := doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/archives/family/invitations", e.admin, map[string]any{"email": email, "role": tc.inviteRole})
		tok, _ := inv["token"].(string)
		if tok == "" {
			t.Fatalf("%s: invite: %v", tc.name, inv)
		}
		res := e.send(invAuthReq{method: "POST", path: "/api/v1/invitations/accept", bearer: tc.tok, jsonBody: map[string]any{"token": tok}})
		if res.code != 409 {
			t.Errorf("[R4-A7] %s: accept -> %d %s; want 409 (role changes are a separate owner action)", tc.name, res.code, res.errText())
		}
		if got := invAuthR4DBRole(t, e.invAuthRig, e.archID, tc.userID); got != tc.wantRole {
			t.Errorf("[R4-A7] %s: DB role changed to %q (want %q)", tc.name, got, tc.wantRole)
		}
		if got := invAuthR4ArchiveRole(t, e.invAuthRig, "family", tc.who); got != tc.wantRole {
			t.Errorf("[R4-A7] %s: archive.json role is %q but the DB role is %q; they must never disagree", tc.name, got, tc.wantRole)
		}
	}
	if _, err := archive.Reindex(context.Background(), e.srv.cfg.DataDir, e.db); err != nil {
		t.Fatalf("reindex: %v", err)
	}
	if got := invAuthR4DBRole(t, e.invAuthRig, e.archID, carolID); got != "reader" {
		t.Errorf("[R4-A7] after reindex carol's role is %q (live was reader): live != rebuilt", got)
	}
	if got := invAuthR4DBRole(t, e.invAuthRig, e.archID, e.adminID); got != "owner" {
		t.Errorf("[R4-A7] after reindex sam's role is %q (live was owner): live != rebuilt", got)
	}
}

// TestInvAuthR4StaleCookieLogoutAndAccept: R4-A8. Logout works with an expired or
// revoked session cookie (it then just clears the cookies), and invitation accept
// treats a stale session cookie as anonymous.
func TestInvAuthR4StaleCookieLogoutAndAccept(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	sessCookie := func(res invAuthResp) *http.Cookie { return invAuthR4Cookie(res, invAuthSessionCookieName) }
	logout := func(cookies string) invAuthResp {
		return e.send(invAuthReq{method: "POST", path: "/api/v1/auth/logout", header: invAuthHdr("Origin", e.baseURL, "Cookie", cookies)})
	}

	// revoked: log in, log out, log out again with the same cookie.
	lr := e.login(invAuthAdminUser, invAuthAdminPass, "", nil, true)
	ck := sessCookie(lr)
	dev := invAuthR4Cookie(lr, invAuthDeviceCookieName)
	if ck == nil {
		t.Fatalf("login set no session cookie: %d %s", lr.code, lr.errText())
	}
	both := ck.Name + "=" + ck.Value
	if dev != nil {
		both += "; " + dev.Name + "=" + dev.Value
	}
	if res := logout(both); res.code >= 300 {
		t.Fatalf("first logout: %d %s", res.code, res.errText())
	}
	res := logout(both)
	if res.code < 200 || res.code >= 300 {
		t.Errorf("[R4-A8] logout with a revoked session cookie -> %d %s; it must succeed and clear the cookies", res.code, res.errText())
	}
	if !invAuthR4Cleared(res, invAuthSessionCookieName) {
		t.Errorf("[R4-A8] logout with a revoked session cookie did not clear %s (Set-Cookie: %v)", invAuthSessionCookieName, res.header.Values("Set-Cookie"))
	}
	if dev != nil && !invAuthR4Cleared(res, invAuthDeviceCookieName) {
		t.Errorf("[R4-A8] logout with a revoked session cookie did not clear %s", invAuthDeviceCookieName)
	}

	// garbage cookie value.
	if res := logout(invAuthSessionCookieName + "=not-a-real-session-token"); res.code < 200 || res.code >= 300 || !invAuthR4Cleared(res, invAuthSessionCookieName) {
		t.Errorf("[R4-A8] logout with an unknown session cookie -> %d (cleared=%v); it must just clear the cookies", res.code, invAuthR4Cleared(res, invAuthSessionCookieName))
	}

	// expired: log in, move the clock past the session lifetime.
	lr2 := e.login(invAuthAdminUser, invAuthAdminPass, "", nil, false)
	ck2 := sessCookie(lr2)
	if ck2 == nil {
		t.Fatalf("second login set no session cookie: %d", lr2.code)
	}
	e.clock.add(31 * 24 * time.Hour)
	if res := logout(ck2.Name + "=" + ck2.Value); res.code < 200 || res.code >= 300 || !invAuthR4Cleared(res, invAuthSessionCookieName) {
		t.Errorf("[R4-A8] logout with an expired session cookie -> %d (cleared=%v); it must just clear the cookies", res.code, invAuthR4Cleared(res, invAuthSessionCookieName))
	}

	// accept with a stale cookie is anonymous: a new person can still join. (The
	// admin's own session expired with the clock move, so sign in again to invite.)
	if fr := e.login(invAuthAdminUser, invAuthAdminPass, "", nil, false); fr.code == 200 {
		e.admin = invAuthR4Token(fr)
	}
	itok := invAuthEmailInvite(t, e.invAuthRig, "family", "newbie@example.com")
	ar := e.send(invAuthReq{method: "POST", path: "/api/v1/invitations/accept",
		jsonBody: map[string]any{"token": itok, "username": "newbie", "password": "newbie-pass-1"},
		header:   invAuthHdr("Origin", e.baseURL, "Cookie", ck.Name+"="+ck.Value)})
	if ar.code != 201 || invAuthR4Token(ar) == "" {
		t.Errorf("[R4-A8] accept with a stale session cookie -> %d %s; a stale cookie must be treated as anonymous", ar.code, ar.errText())
	}
}

// TestInvAuthR4EmailInviteDoesNotVerifyEmail: R4-A10. Accepting an email invitation
// doesn't mark the email verified; the invitation token, not the address, is the
// credential. So login by that address fails until it is verified, and a member who
// claims someone else's address through their own archive can't capture invitations
// sent to it.
func TestInvAuthR4EmailInviteDoesNotVerifyEmail(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	invAuthEmailMember(t, e.invAuthRig, "family", "bob", "bob@example.com", "bob-password-1")
	var verified *string
	if err := e.db.QueryRow(`SELECT email_verified_utc FROM users WHERE username = 'bob'`).Scan(&verified); err != nil {
		t.Fatal(err)
	}
	if verified != nil {
		t.Errorf("[R4-A10] accepting an email invitation set email_verified_utc=%s; until verification exists it must stay NULL", *verified)
	}
	if lr := e.login("bob@example.com", "bob-password-1", "", nil, false); lr.code == 200 {
		t.Errorf("[R4-A10] login by an unverified (invitation) email address works")
	}
	if lr := e.login("bob", "bob-password-1", "", nil, false); lr.code != 200 {
		t.Errorf("[R4-A10] over-block: bob can't sign in by username: %d %s", lr.code, lr.errText())
	}

	// The squat: eve invites dave@ into her own archive and accepts it herself.
	eve := invAuthEmailMember(t, e.invAuthRig, "family", "eve", "eve@example.com", "eve-password-1")
	doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/archives", eve, map[string]any{"slug": "evearch", "title": "x", "kind": "family"})
	_, inv := doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/archives/evearch/invitations", eve, map[string]any{"email": "dave@example.com", "role": "reader"})
	squat, _ := inv["token"].(string)
	doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/invitations/accept", "", map[string]any{"token": squat, "username": "dave2", "password": "eve-squat-pass-1"})
	realInv := invAuthEmailInvite(t, e.invAuthRig, "family", "dave@example.com")
	code, res := doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/invitations/accept", "", map[string]any{"token": realInv, "username": "dave", "password": "real-dave-pass-1"})
	if code != 201 || invAuthSessionToken(res) == "" {
		t.Errorf("[R4-A10] the real dave can't accept his invitation after eve claimed dave@ through her own archive: %d %v", code, res["error"])
	}
	if lr := e.login("dave@example.com", "eve-squat-pass-1", "", nil, false); lr.code == 200 {
		t.Errorf("[R4-A10] eve signs in with the address she claimed through her own invitation")
	}
}
