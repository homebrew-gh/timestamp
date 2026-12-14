package api

// INVARIANTS.md 12, 14, 15: tokens can't become people; every credential change
// needs a step-up; removing a credential ends what it started.

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/nbd-wtf/go-nostr"
)

// invAuthAddKeyAttempt asks for an add_key challenge as caller and submits an
// add-key event signed by newSK. Returns the add-key response code.
func invAuthAddKeyAttempt(t *testing.T, r *invAuthRig, caller, newSK string) (int, map[string]any) {
	t.Helper()
	code, ch := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/nostr/challenge", caller, map[string]any{"purpose": "add_key"})
	chs, _ := ch["challenge"].(string)
	if code != 200 || chs == "" {
		// Refusing to even issue the challenge without step-up is also acceptable.
		return code, ch
	}
	ev := signEventForURL(t, newSK, r.u("/api/v1/me/nostr-keys"), "POST", chs)
	return doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/me/nostr-keys", caller, map[string]any{"label": "planted", "event": ev})
}

// TestInvAuthCredentialChangesRequireStepUp: a session alone (e.g. a stolen cookie)
// must not be able to change any credential. R3-N5 (key add/remove), R2-B1
// (password plant), R1-#20 (password change without current), R3-N15/N5 (email).
func TestInvAuthCredentialChangesRequireStepUp(t *testing.T) {
	r := invAuthNewRig(t, nil)

	t.Run("add_key_nostr_only_victim", func(t *testing.T) {
		_, stolen := invAuthNostrOnlyMember(t, r, "bobadd")
		skM := nostr.GeneratePrivateKey()
		pkM, _ := nostr.GetPublicKey(skM)
		code, res := invAuthAddKeyAttempt(t, r, stolen, skM)
		if code >= 200 && code < 300 {
			t.Errorf("[R3-N5] stolen session attached an attacker key with no step-up proof: %d %v", code, res)
		}
		if _, ok := invAuthKeyAttached(t, r, pkM); ok {
			t.Errorf("[R3-N5] attacker key is attached to the victim's account after a session-only add_key")
		}
	})

	t.Run("add_key_password_victim", func(t *testing.T) {
		skM := nostr.GeneratePrivateKey()
		pkM, _ := nostr.GetPublicKey(skM)
		code, res := invAuthAddKeyAttempt(t, r, r.admin, skM)
		if code >= 200 && code < 300 {
			t.Errorf("[R3-N5] session attached a new key without current_password or NIP-98 from an existing key: %d %v", code, res)
		}
		if _, ok := invAuthKeyAttached(t, r, pkM); ok {
			t.Errorf("[R3-N5] key attached to sam without step-up")
		}
	})

	t.Run("remove_key", func(t *testing.T) {
		skV, stolen := invAuthNostrOnlyMember(t, r, "bobrm")
		pkV, _ := nostr.GetPublicKey(skV)
		// A second legitimate key so the last-key trigger can't be what stops removal.
		skV2 := nostr.GeneratePrivateKey()
		pkV2, _ := nostr.GetPublicKey(skV2)
		invAuthAttachKeyDirect(t, r, invAuthUserID(t, r, "bobrm"), pkV2)
		code, res := doJSON(t, r.c, "DELETE", r.ts.URL+"/api/v1/me/nostr-keys/"+pkV, stolen, nil)
		if code >= 200 && code < 300 {
			t.Errorf("[R3-N5] stolen session removed the victim's key with no step-up proof: %d %v", code, res)
		}
		if _, ok := invAuthKeyAttached(t, r, pkV); !ok {
			t.Errorf("[R3-N5] victim key %s is gone after a session-only DELETE", pkV[:12])
		}
	})

	t.Run("set_password_nostr_only", func(t *testing.T) {
		_, stolen := invAuthNostrOnlyMember(t, r, "bobpw")
		code, res := doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", stolen, map[string]any{"password": "attacker-planted-1"})
		if code >= 200 && code < 300 {
			t.Errorf("[R2-B1] stolen session of a Nostr-only user planted a password: %d %v", code, res)
		}
		if lr := invAuthLogin(t, r, "bobpw", "attacker-planted-1", nil); lr.code == 200 {
			t.Errorf("[R2-B1] planted password signs in")
		}
	})

	t.Run("change_password", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body map[string]any
		}{
			{"no current_password", map[string]any{"password": "new-password-22"}},
			{"wrong current_password", map[string]any{"password": "new-password-22", "current_password": "not-it-at-all"}},
			{"remove without current_password", map[string]any{"remove_password": true}},
		} {
			code, res := doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", r.admin, tc.body)
			if code >= 200 && code < 300 {
				t.Errorf("[R1-#20] password change (%s) accepted from a session alone: %d %v", tc.name, code, res)
			}
		}
		if lr := invAuthLogin(t, r, invAuthAdminUser, invAuthAdminPass, nil); lr.code != 200 {
			t.Errorf("[R1-#20] sam's original password no longer works after refused changes: %d", lr.code)
		}
	})

	t.Run("change_email", func(t *testing.T) {
		code, res := doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", r.admin, map[string]any{"email": "attacker@evil.example"})
		if code >= 200 && code < 300 {
			t.Errorf("[R3-N5] email change accepted from a session with no step-up proof: %d %v", code, res)
		}
		var pending, email *string
		_ = r.db.QueryRow(`SELECT pending_email, email FROM users WHERE id = ?`, r.adminID).Scan(&pending, &email)
		if (pending != nil && *pending == "attacker@evil.example") || (email != nil && *email == "attacker@evil.example") {
			t.Errorf("[R3-N5] attacker address recorded on sam's account after a session-only email change")
		}
	})

	t.Run("change_email_reset_allowed", func(t *testing.T) {
		// SCHEMA §8 SM 3: changing email_reset_allowed needs a step-up.
		code, res := doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", r.admin, map[string]any{"email_reset_allowed": false})
		if code >= 200 && code < 300 {
			t.Errorf("[RULE-14] email_reset_allowed changed from a session with no step-up proof: %d %v", code, res["error"])
		}
		var allowed int
		_ = r.db.QueryRow(`SELECT email_reset_allowed FROM users WHERE id = ?`, r.adminID).Scan(&allowed)
		if allowed != 1 {
			t.Errorf("[RULE-14] email_reset_allowed is %d after a session-only change", allowed)
		}
	})
}

// TestInvAuthStolenSessionCannotTakeOverNostrOnlyAccount replays the round-3 chain
// end to end: plant key, remove victim key, use planted key to set a password.
// Whatever the individual steps return, the victim must still be able to sign in
// with their own key and the attacker must hold no credential on the account.
func TestInvAuthStolenSessionCannotTakeOverNostrOnlyAccount(t *testing.T) {
	r := invAuthNewRig(t, nil)
	skV, stolen := invAuthNostrOnlyMember(t, r, "bob")
	pkV, _ := nostr.GetPublicKey(skV)
	skM := nostr.GeneratePrivateKey()
	pkM, _ := nostr.GetPublicKey(skM)

	invAuthAddKeyAttempt(t, r, stolen, skM)
	doJSON(t, r.c, "DELETE", r.ts.URL+"/api/v1/me/nostr-keys/"+pkV, stolen, nil)
	body := []byte(`{"password":"attacker-planted-2"}`)
	invAuthSend(t, r, invAuthReq{method: "PATCH", path: "/api/v1/me/profile", body: body,
		nostrAuth: invAuthNip98Header(t, skM, "PATCH", r.u("/api/v1/me/profile"), body, invAuthNip98Opts{})})

	if owner, ok := invAuthKeyAttached(t, r, pkM); ok && owner == invAuthUserID(t, r, "bob") {
		t.Errorf("[R3-N5] attacker key ended up attached to the victim")
	}
	if vr := invAuthNostrSignIn(t, r, skV); vr.code != 200 || invAuthSessionToken(vr.body) == "" {
		t.Errorf("[R3-N5] victim locked out of their own Nostr sign-in after a stolen-session attack: %d %s", vr.code, vr.errText())
	}
	if lr := invAuthLogin(t, r, "bob", "attacker-planted-2", nil); lr.code == 200 {
		t.Errorf("[R3-N5] attacker signs in as the victim with a planted password")
	}
}

// TestInvAuthKeyRemovalEndsItsSessionsAndMintedTokens: removing key A (with a
// step-up: per-request NIP-98 with a payload tag, signed by another key already on
// the account; SCHEMA §8 SM 3) ends every session A started and every token minted
// from those sessions, and nothing else. R1-#20.
func TestInvAuthKeyRemovalEndsItsSessionsAndMintedTokens(t *testing.T) {
	r := invAuthNewRig(t, nil)
	skB := nostr.GeneratePrivateKey()
	pkB, _ := nostr.GetPublicKey(skB)
	invAuthAttachKeyDirect(t, r, r.adminID, pkB)

	vr := invAuthNostrSignIn(t, r, r.skA)
	sessA := invAuthSessionToken(vr.body)
	if sessA == "" {
		t.Fatalf("sign in with key A: %d %s", vr.code, vr.raw)
	}
	mintedA := invAuthMint(t, r, sessA, map[string]any{"kind": "api", "label": "fromA", "scopes": []string{"read", "write"}, "allowed_visibilities": []string{"private", "family"}})
	vrB := invAuthNostrSignIn(t, r, skB)
	sessB := invAuthSessionToken(vrB.body)
	lr := invAuthLogin(t, r, invAuthAdminUser, invAuthAdminPass, nil)
	sessPW, _ := lr.body["token"].(string)
	if sessB == "" || sessPW == "" {
		t.Fatalf("setup sessions: B=%d pw=%d", vrB.code, lr.code)
	}

	path := "/api/v1/me/nostr-keys/" + r.pkA
	res := invAuthSend(t, r, invAuthReq{method: "DELETE", path: path, nostrAuth: invAuthNip98Header(t, skB, "DELETE", r.u(path), nil, invAuthNip98Opts{payload: invAuthEmptySHA})})
	if res.code != 204 && res.code != 200 {
		t.Fatalf("[R1-#20] removing key A with a NIP-98 step-up from key B failed: %d %s", res.code, res.errText())
	}
	for name, tok := range map[string]string{"key-A session": sessA, "token minted by key-A session": mintedA, "bootstrap session (key A)": r.admin} {
		if c := invAuthStatus(t, r, tok); c == 200 {
			t.Errorf("[R1-#20] %s still works after key A was removed", name)
		}
	}
	for name, tok := range map[string]string{"key-B session": sessB, "password session": sessPW} {
		if c := invAuthStatus(t, r, tok); c != 200 {
			t.Errorf("[R1-#20] %s was revoked by removing an unrelated key: %d", name, c)
		}
	}
	if vr := invAuthNostrSignIn(t, r, r.skA); vr.code == 200 {
		t.Errorf("[R1-#20] removed key A can still sign in")
	}
}

// TestInvAuthPasswordChangeRevokesOthersKeepsCurrent: R1-#20.
func TestInvAuthPasswordChangeRevokesOthersKeepsCurrent(t *testing.T) {
	r := invAuthNewRig(t, nil)
	lr := invAuthLogin(t, r, invAuthAdminUser, invAuthAdminPass, nil)
	cur, _ := lr.body["token"].(string)
	if cur == "" {
		t.Fatalf("login: %d %s", lr.code, lr.raw)
	}
	mintedCur := invAuthMint(t, r, cur, map[string]any{"kind": "api", "label": "m", "scopes": []string{"read"}})
	mintedOther := invAuthMint(t, r, r.admin, map[string]any{"kind": "mcp", "label": "m2", "scopes": []string{"read"}})

	code, res := doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", cur, map[string]any{"password": "brand-new-pass-9", "current_password": invAuthAdminPass})
	if code != 200 {
		t.Fatalf("[R1-#20] legitimate password change refused: %d %v", code, res)
	}
	if c := invAuthStatus(t, r, cur); c != 200 {
		t.Errorf("[R1-#20] the session that changed the password was revoked: %d", c)
	}
	for name, tok := range map[string]string{"other session": r.admin, "token minted by current session": mintedCur, "token minted by other session": mintedOther} {
		if c := invAuthStatus(t, r, tok); c == 200 {
			t.Errorf("[R1-#20] %s survives a password change", name)
		}
	}
	if l := invAuthLogin(t, r, invAuthAdminUser, invAuthAdminPass, nil); l.code == 200 {
		t.Errorf("[R1-#20] old password still signs in")
	}
	if l := invAuthLogin(t, r, invAuthAdminUser, "brand-new-pass-9", nil); l.code != 200 {
		t.Errorf("[R1-#20] new password does not sign in: %d", l.code)
	}

	// Admin reset revokes everything the target had. It needs the acting admin's own
	// step-up (R4-A3): sam's current password, which is now the new one.
	r.admin = cur // the bootstrap session is (correctly) gone; continue as the surviving session
	bob := invAuthEmailMember(t, r, "family", "bobreset", "bobreset@x.example", "bob-password-1")
	bobTok := invAuthMint(t, r, bob, map[string]any{"kind": "api", "label": "b", "scopes": []string{"read"}})
	bobID := invAuthUserID(t, r, "bobreset")
	if code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/admin/users/"+bobID+"/reset-password", cur, map[string]any{"password": "reset-by-admin-1", "current_password": "brand-new-pass-9"}); code != 200 {
		t.Fatalf("admin reset: %d %v", code, res)
	}
	for name, tok := range map[string]string{"bob session": bob, "bob minted token": bobTok} {
		if c := invAuthStatus(t, r, tok); c == 200 {
			t.Errorf("[R1-#20] %s survives an admin password reset", name)
		}
	}
}

// TestInvAuthReclaimRevokesAccess: R2-B9.
func TestInvAuthReclaimRevokesAccess(t *testing.T) {
	r := invAuthNewRig(t, nil)
	tok := invAuthMint(t, r, r.admin, map[string]any{"kind": "api", "label": "attacker", "scopes": []string{"read"}})
	if _, err := r.svc.ReclaimUser(context.Background(), invAuthAdminUser, "reclaimed-pass-1", "", false, false); err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if invAuthStatus(t, r, tok) == 200 || invAuthStatus(t, r, r.admin) == 200 {
		t.Errorf("[R2-B9] reclaim leaves earlier sessions or tokens alive")
	}
	if _, err := r.db.Exec(`UPDATE users SET status='disabled' WHERE id = ?`, r.adminID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.ReclaimUser(context.Background(), invAuthAdminUser, "reclaimed-pass-2", "", false, false); err == nil {
		t.Errorf("[R2-B9] reclaim re-enabled a disabled account without the explicit enable flag")
	}
}

// TestInvAuthInvitationAcceptNeverTurnsTokensIntoSessions: R3-N4 / R4-A1. Bob's
// read-only (or any non-session) token plus an invite to Bob's email must not yield a
// session or a membership. A signed-in caller (session or per-request NIP-98) sends
// only {token}: it gets the membership and nothing is minted. An anonymous accept of
// an invitation addressed to an existing account is 401 and never checks a password.
func TestInvAuthInvitationAcceptNeverTurnsTokensIntoSessions(t *testing.T) {
	r := invAuthNewRig(t, nil)
	bobSess := invAuthEmailMember(t, r, "family", "bob", "bob@x.example", "bob-password-1")
	bobID := invAuthUserID(t, r, "bob")
	tokens := map[string]map[string]any{
		"ro-mcp":   {"kind": "mcp", "label": "tv", "scopes": []string{"read"}, "allowed_visibilities": []string{"family"}, "archive_ids": []string{r.archID}},
		"api-rw":   {"kind": "api", "label": "rw", "scopes": []string{"read", "write"}, "allowed_visibilities": []string{"family"}},
		"peer-app": {"kind": "peer_app", "label": "peer", "scopes": []string{"read", "draft"}},
	}
	for name, mint := range tokens {
		t.Run(name, func(t *testing.T) {
			tok := invAuthMint(t, r, bobSess, mint)
			slug := "n4-" + name
			archID := invAuthCreateArchive(t, r, slug)
			inv := invAuthEmailInvite(t, r, slug, "bob@x.example")
			code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/invitations/accept", tok, map[string]any{"token": inv})
			if full := invAuthSessionToken(res); full != "" {
				t.Errorf("[R3-N4] %s token was accepted as the caller and minted a full session (%d)", name, code)
				if c, nt := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/tokens", full, map[string]any{
					"kind": "api", "label": "persist", "scopes": []string{"read", "write"}, "allowed_visibilities": []string{"private", "family"},
				}); c == 201 {
					t.Errorf("[R3-N4] ...and that session minted a private+write token: %v", nt["kind"])
				}
			} else if code >= 200 && code < 300 {
				t.Errorf("[R3-N4] %s token was accepted as the caller of /invitations/accept: %d %v", name, code, res)
			}
			if n := invAuthCount(t, r, `SELECT COUNT(*) FROM archive_members WHERE archive_id = ? AND user_id = ?`, archID, bobID); n != 0 {
				t.Errorf("[R3-N4] %s token alone made bob a member of %s", name, slug)
			}
		})
	}

	t.Run("nip98_header_caller_allowed", func(t *testing.T) {
		// Per-request NIP-98 is a human caller: allowed to accept for its own account.
		skBob := nostr.GeneratePrivateKey()
		pkBob, _ := nostr.GetPublicKey(skBob)
		invAuthAttachKeyDirect(t, r, bobID, pkBob)
		slug := "n4-nip98"
		archID := invAuthCreateArchive(t, r, slug)
		inv := invAuthEmailInvite(t, r, slug, "bob@x.example")
		body := []byte(`{"token":"` + inv + `"}`)
		before := invAuthTokensFor(t, r, bobID)
		res := invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/invitations/accept", body: body,
			nostrAuth: invAuthNip98Header(t, skBob, "POST", r.u("/api/v1/invitations/accept"), body, invAuthNip98Opts{})})
		if res.code >= 400 {
			t.Errorf("[R3-N4] over-block: bob's own NIP-98 request could not accept his invite: %d %s", res.code, res.errText())
		}
		if n := invAuthCount(t, r, `SELECT COUNT(*) FROM archive_members WHERE archive_id = ? AND user_id = ?`, archID, bobID); n != 1 {
			t.Errorf("[R3-N4] NIP-98 accept did not add bob's membership")
		}
		if after := invAuthTokensFor(t, r, bobID); after != before || invAuthSessionToken(res.body) != "" {
			t.Errorf("[R4-A1] a signed-in (NIP-98) accept minted something (tokens %d -> %d); it must only add the membership", before, after)
		}
	})

	t.Run("session_caller_no_new_session", func(t *testing.T) {
		slug := "n4-session"
		archID := invAuthCreateArchive(t, r, slug)
		inv := invAuthEmailInvite(t, r, slug, "bob@x.example")
		before := invAuthTokensFor(t, r, bobID)
		code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/invitations/accept", bobSess, map[string]any{"token": inv})
		if code >= 400 {
			t.Fatalf("[R3-N4] over-block: bob's own session could not accept his invite: %d %v", code, res)
		}
		if n := invAuthCount(t, r, `SELECT COUNT(*) FROM archive_members WHERE archive_id = ? AND user_id = ?`, archID, bobID); n != 1 {
			t.Errorf("[R3-N4] session accept did not add bob's membership")
		}
		if tok := invAuthSessionToken(res); tok != "" && tok != bobSess {
			t.Errorf("[R3-N4] accepting as an existing session caller minted a second session; it should only add the membership")
		}
		if after := invAuthTokensFor(t, r, bobID); after != before {
			t.Errorf("[R4-A1] a signed-in accept minted %d token(s); it must only add the membership", after-before)
		}
	})

	t.Run("anonymous_existing_user_is_401_without_password_check", func(t *testing.T) {
		// bob (a contributor) creates an archive and invites sam's verified email.
		slug := "n4-anon"
		if code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/archives", bobSess, map[string]any{"slug": slug, "title": slug, "kind": "family"}); code != 201 {
			t.Fatalf("bob creates archive: %d %v", code, res)
		}
		code, invRes := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/archives/"+slug+"/invitations", bobSess, map[string]any{"email": invAuthAdminEmail, "role": "reader"})
		inv, _ := invRes["token"].(string)
		if code != 201 || inv == "" {
			t.Fatalf("bob invites sam: %d %v", code, invRes)
		}
		for name, body := range map[string]map[string]any{
			"no credential":    {"token": inv},
			"wrong password":   {"token": inv, "password": "wrong-password-1"},
			"correct password": {"token": inv, "password": invAuthAdminPass},
		} {
			if code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/invitations/accept", "", body); code != 401 || invAuthSessionToken(res) != "" {
				t.Errorf("[R4-A1] anonymous accept for an existing account (%s) -> %d (session=%v); want 401 without checking the password", name, code, invAuthSessionToken(res) != "")
			}
		}
	})
}

// TestInvAuthAcceptWhileSignedInNeverCreatesSecondAccount: R2-C10 leftover. A signed-in
// Nostr-only user accepting an email invite (with a username/password in the body)
// must not end up with a second account.
func TestInvAuthAcceptWhileSignedInNeverCreatesSecondAccount(t *testing.T) {
	r := invAuthNewRig(t, nil)
	_, bob := invAuthNostrOnlyMember(t, r, "bob")
	invAuthCreateArchive(t, r, "c10")
	inv := invAuthEmailInvite(t, r, "c10", "bob-c10@x.example")
	before := invAuthCount(t, r, `SELECT COUNT(*) FROM users`)
	code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/invitations/accept", bob, map[string]any{"token": inv, "username": "bob2", "password": "bob-password-2"})
	if after := invAuthCount(t, r, `SELECT COUNT(*) FROM users`); after != before {
		t.Errorf("[R2-C10] signed-in bob accepting an email invite created a second account (%d -> %d users, %d %v)", before, after, code, res["error"])
	}
}

// TestInvAuthLastKeyRemovalErrorIsClean: R2-C5. Removing the last way into an account
// is refused with a clean message, not raw SQLite text. The request carries a NIP-98
// step-up from that very key (with the payload tag of the empty body) so any step-up
// rule is satisfied.
func TestInvAuthLastKeyRemovalErrorIsClean(t *testing.T) {
	r := invAuthNewRig(t, nil)
	sk, _ := invAuthNostrOnlyMember(t, r, "bob")
	pk, _ := nostr.GetPublicKey(sk)
	path := "/api/v1/me/nostr-keys/" + pk
	res := invAuthSend(t, r, invAuthReq{method: "DELETE", path: path, nostrAuth: invAuthNip98Header(t, sk, "DELETE", r.u(path), nil, invAuthNip98Opts{payload: invAuthEmptySHA})})
	if res.code < 400 || res.code >= 500 {
		t.Errorf("[R2-C5] removing the last key should be a clean 4xx refusal, got %d %s", res.code, res.errText())
	}
	low := strings.ToLower(res.errText())
	for _, raw := range []string{"constraint", "sqlite", "trigger", "(1811)", "(787)", "raise("} {
		if strings.Contains(low, raw) {
			t.Errorf("[R2-C5] last-key refusal leaks raw database text (%q): %s", raw, res.errText())
			break
		}
	}
	if _, ok := invAuthKeyAttached(t, r, pk); !ok {
		t.Errorf("[R2-C5] the last key was removed")
	}
}

// TestInvAuthTokenMintingRules: R1-#1 / R2-C10 / should-fix ttl. Kinds and scopes are
// whitelisted, ttl must be positive, backlink can be minted.
func TestInvAuthTokenMintingRules(t *testing.T) {
	r := invAuthNewRig(t, nil)
	bad := []map[string]any{
		{"kind": "session", "label": "s"},
		{"kind": "device_tv", "label": "s"},
		{"kind": "email_verify", "label": "s"},
		{"kind": "api", "label": "s", "scopes": []string{"admin"}},
		{"kind": "api", "label": "s", "allowed_visibilities": []string{"everyone"}},
		{"kind": "api", "label": "s", "ttl_seconds": 0},
		{"kind": "api", "label": "s", "ttl_seconds": -5},
	}
	for _, b := range bad {
		if code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/tokens", r.admin, b); code == 201 {
			t.Errorf("[R1-#1] minted a token that must be refused %v: %v", b, res["kind"])
		}
	}
	if code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/tokens", r.admin, map[string]any{"kind": "peer_app", "label": "bl", "scopes": []string{"backlink"}}); code != 201 {
		t.Errorf("[R2-C10] backlink-scoped peer_app token cannot be minted: %d %v", code, res)
	}
	// A minted token can never mint, even with every scope.
	full := invAuthMint(t, r, r.admin, map[string]any{"kind": "api", "label": "full", "scopes": []string{"read", "draft", "write", "backlink"}, "allowed_visibilities": []string{"private", "family", "after_death", "public"}})
	req := invAuthReq{method: "POST", path: "/api/v1/auth/tokens", bearer: full, jsonBody: map[string]any{"kind": "api", "label": "child"}}
	if res := invAuthSend(t, r, req); res.code != http.StatusForbidden && res.code != http.StatusUnauthorized {
		t.Errorf("[R1-#1] a full-scope api token minted another token: %d", res.code)
	}
}
