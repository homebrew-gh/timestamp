package api

// Round-4 step-up invariants. INVARIANTS.md rules 12-14; SCHEMA.md §8, Security
// mechanisms 3 (step-up proofs). Findings: R4-A3, R4-A9, R4-A11.
//
// The three step-up forms (exactly one is required; a session alone is never one):
//   - "current_password" in the JSON body (goes through the password limiter);
//   - header "X-TimeStamp-Step-Up: Nostr <base64 kind-27235 event>" carrying this
//     request's u and method, payload = sha256(exact body), and a challenge from
//     POST /auth/nostr/challenge {purpose:"step_up"} issued to this user (single use,
//     5 minutes), signed by a key that was on the account before the request;
//   - a per-request "Authorization: Nostr" event with a payload tag, signed by a key
//     that was on the account before the request.
// An "auth_event" body field is not a step-up form.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func invAuthR4PasswordHash(t *testing.T, r *invAuthRig, userID string) string {
	t.Helper()
	var h *string
	if err := r.db.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&h); err != nil {
		t.Fatalf("password_hash: %v", err)
	}
	if h == nil {
		return ""
	}
	return *h
}

// invAuthR4StepUpExempt: admin routes that match the step-up guard's pattern but
// need only an admin session (SCHEMA §8 mechanism 3 and "Server credentials";
// decided by the user 2026-12-15, PHASE2_PROPOSALS.md §8 Option A). Each needs a
// reason, and TestInvAuthR4StepUpExemptRoutesStayAdminOnly proves every one still
// refuses non-admins and minted tokens.
var invAuthR4StepUpExempt = map[string]string{
	"GET /api/v1/admin/credentials":         "integration secret, not a sign-in credential",
	"POST /api/v1/admin/credentials":        "integration secret, not a sign-in credential",
	"PUT /api/v1/admin/credentials/{id}":    "integration secret, not a sign-in credential",
	"DELETE /api/v1/admin/credentials/{id}": "integration secret, not a sign-in credential",
}

// TestInvAuthR4StepUpExemptRoutesStayAdminOnly: an exemption from step-up is never
// an exemption from the admin check. Every exempt route refuses a member's session
// and the admin's own minted token (401 or 403) and changes nothing; the admin's
// session alone works (no over-block).
func TestInvAuthR4StepUpExemptRoutesStayAdminOnly(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	invAuthEmailMember(t, e.invAuthRig, "family", "bob", "bob@example.com", "bob-password-1")
	bobRes := e.login("bob", "bob-password-1", "", nil, false)
	bob := invAuthR4Token(bobRes)
	if bob == "" {
		t.Fatalf("setup: bob login: %d %s", bobRes.code, bobRes.raw)
	}
	minted := invAuthMint(t, e.invAuthRig, e.admin, map[string]any{"kind": "api", "label": "exempt", "scopes": []string{"read", "write"}})

	registered := invAuthRegisteredRoutes(t)
	for p := range invAuthR4StepUpExempt {
		if _, ok := registered[p]; !ok {
			t.Errorf("[R4-A3] exempt route %q is not registered; remove it from invAuthR4StepUpExempt", p)
		}
	}

	// Positive control: the admin's session alone creates a credential.
	cr := e.send(invAuthReq{method: "POST", path: "/api/v1/admin/credentials", bearer: e.admin,
		jsonBody: map[string]any{"kind": "transcription", "label": "control", "secret": "exempt-secret-1"}})
	credID, _ := cr.body["id"].(string)
	if cr.code != 201 || credID == "" {
		t.Fatalf("[R4-A3] over-block: admin session POST /api/v1/admin/credentials -> %d %s; want 201 without step-up", cr.code, cr.raw)
	}
	state := func() string {
		var n int
		var blob []byte
		var label string
		_ = e.db.QueryRow(`SELECT COUNT(*) FROM credentials`).Scan(&n)
		_ = e.db.QueryRow(`SELECT secret_encrypted, label FROM credentials WHERE id = ?`, credID).Scan(&blob, &label)
		return fmt.Sprintf("%d|%x|%s", n, blob, label)
	}

	type call struct {
		route, method, path string
		body                any
	}
	calls := []call{
		{"GET /api/v1/admin/credentials", "GET", "/api/v1/admin/credentials", nil},
		{"POST /api/v1/admin/credentials", "POST", "/api/v1/admin/credentials", map[string]any{"kind": "transcription", "label": "planted", "secret": "attacker-secret"}},
		{"PUT /api/v1/admin/credentials/{id}", "PUT", "/api/v1/admin/credentials/" + credID, map[string]any{"secret": "attacker-secret"}},
		{"DELETE /api/v1/admin/credentials/{id}", "DELETE", "/api/v1/admin/credentials/" + credID, nil},
	}
	covered := map[string]bool{}
	executed := 0
	for _, c := range calls {
		covered[c.route] = true
		for _, who := range []struct{ name, tok string }{{"member session", bob}, {"admin's minted token", minted}} {
			before := state()
			res := e.send(invAuthReq{method: c.method, path: c.path, bearer: who.tok, jsonBody: c.body})
			executed++
			if res.code != http.StatusUnauthorized && res.code != http.StatusForbidden {
				t.Errorf("[R4-A3] %s as %s -> %d %s; want 401 or 403 (exempt from step-up, never from the admin check)", c.route, who.name, res.code, res.errText())
			}
			if strings.Contains(res.raw, "exempt-secret-1") {
				t.Errorf("[R4-A3][RULE-24] %s as %s leaked the secret", c.route, who.name)
			}
			if after := state(); after != before {
				t.Errorf("[R4-A3] %s as %s changed the credentials table", c.route, who.name)
			}
		}
	}
	for p := range invAuthR4StepUpExempt {
		if !covered[p] {
			t.Errorf("[RULE-23] exempt route %q has no refusal case in TestInvAuthR4StepUpExemptRoutesStayAdminOnly", p)
		}
	}
	if executed != 2*len(calls) || executed == 0 {
		t.Errorf("[RULE-23] exempt-route sweep executed %d of %d cells", executed, 2*len(calls))
	}
}

// TestInvAuthR4AdminCredentialRoutesNeedOwnStepUp: R4-A3. Every admin credential or
// role route needs the acting admin's OWN step-up, on another account and on the
// admin's own: a session alone, a wrong password, the target's password, the target's
// key, the key being attached, or an auth_event body field are all refused with 403
// and change nothing; the admin's own current_password or own key's step-up works.
func TestInvAuthR4AdminCredentialRoutesNeedOwnStepUp(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	invAuthEmailMember(t, e.invAuthRig, "family", "bob", "bob@example.com", "bob-password-1")
	bobID := invAuthUserID(t, e.invAuthRig, "bob")
	skBob, pkBob := invAuthNewKey()
	invAuthAttachKeyDirect(t, e.invAuthRig, bobID, pkBob)
	samPW := invAuthAdminPass

	// Any route that looks like an admin credential or role change must have a case here.
	known := map[string]bool{
		"POST /api/v1/admin/users/{id}/reset-password": true,
		"POST /api/v1/admin/users/{id}/nostr-keys":     true,
	}
	for p := range invAuthRegisteredRoutes(t) {
		lp := strings.ToLower(p)
		if _, ok := invAuthR4StepUpExempt[p]; ok {
			continue
		}
		if (strings.Contains(lp, "/admin/") || strings.Contains(lp, "role") || strings.Contains(lp, "/members")) && !known[p] {
			t.Errorf("[R4-A3] route %q looks like an admin credential or role change but has no step-up case in TestInvAuthR4AdminCredentialRoutesNeedOwnStepUp; add one", p)
		}
	}

	type adminCase struct {
		name     string
		targetID string
		path     string
		attach   bool
	}
	// "reset own password" runs last: whether an admin's self-reset keeps the acting
	// session isn't specified, so the session is refreshed after it.
	cases := []adminCase{
		{"reset bob's password", bobID, "/api/v1/admin/users/" + bobID + "/reset-password", false},
		{"attach key to bob", bobID, "/api/v1/admin/users/" + bobID + "/nostr-keys", true},
		{"attach key to self", e.adminID, "/api/v1/admin/users/" + e.adminID + "/nostr-keys", true},
		{"reset own password", e.adminID, "/api/v1/admin/users/" + e.adminID + "/reset-password", false},
	}
	refresh := func() {
		if lr := e.login(invAuthAdminUser, samPW, "", nil, false); lr.code == 200 {
			e.admin = invAuthR4Token(lr)
		}
	}
	ipN := 0
	nextIP := func() string { ipN++; return fmt.Sprintf("198.18.%d.%d", ipN/200, ipN%200+1) }
	var executed, expected int
	for _, c := range cases {
		// newBody returns a fresh body and the key it attaches (attach cases).
		newBody := func(extra map[string]any) ([]byte, string, string) {
			sk, pk := invAuthNewKey()
			m := map[string]any{}
			if c.attach {
				m["npub"] = pk
			} else {
				m["password"] = fmt.Sprintf("admin-chosen-%d", ipN+100)
			}
			for k, v := range extra {
				m[k] = v
			}
			b, _ := json.Marshal(m)
			return b, sk, pk
		}
		happened := func(pk, hashBefore string) bool {
			if c.attach {
				owner, ok := invAuthKeyAttached(t, e.invAuthRig, pk)
				return ok && owner == c.targetID
			}
			return invAuthR4PasswordHash(t, e.invAuthRig, c.targetID) != hashBefore
		}
		send := func(body []byte, hdr http.Header) invAuthResp {
			if hdr == nil {
				hdr = http.Header{}
			}
			hdr.Set("X-Forwarded-For", nextIP())
			return e.send(invAuthReq{method: "POST", path: c.path, body: body, bearer: e.admin, header: hdr})
		}

		type variant struct {
			name string
			run  func() (invAuthResp, string) // response, attached pk
		}
		negatives := []variant{
			{"session alone", func() (invAuthResp, string) { b, _, pk := newBody(nil); return send(b, nil), pk }},
			{"wrong current_password", func() (invAuthResp, string) {
				b, _, pk := newBody(map[string]any{"current_password": "not-sams-password"})
				return send(b, nil), pk
			}},
			{"step-up signed by a key not on the admin's account (the target's)", func() (invAuthResp, string) {
				b, _, pk := newBody(nil)
				return send(b, e.honestStepUp(e.admin, skBob, "POST", c.path, b)), pk
			}},
			{"auth_event body field signed by the admin's own key", func() (invAuthResp, string) {
				inner, _, pk := newBody(nil)
				var m map[string]any
				_ = json.Unmarshal(inner, &m)
				m["auth_event"] = e.nip98(e.skA, "POST", c.path, inner, invAuthNip98Opts{})
				b, _ := json.Marshal(m)
				return send(b, nil), pk
			}},
		}
		if c.targetID == bobID {
			negatives = append(negatives, variant{"the target's password as current_password", func() (invAuthResp, string) {
				b, _, pk := newBody(map[string]any{"current_password": "bob-password-1"})
				return send(b, nil), pk
			}})
		}
		if c.attach {
			negatives = append(negatives, variant{"step-up signed by the key being attached", func() (invAuthResp, string) {
				b, sk, pk := newBody(nil)
				return send(b, e.honestStepUp(e.admin, sk, "POST", c.path, b)), pk
			}})
		}
		expected += len(negatives) + 2
		for _, v := range negatives {
			before := invAuthR4PasswordHash(t, e.invAuthRig, c.targetID)
			res, pk := v.run()
			executed++
			if res.code != http.StatusForbidden {
				t.Errorf("[R4-A3] %s with %s -> %d %s; want 403 (the acting admin's own step-up is required)", c.name, v.name, res.code, res.errText())
			}
			if happened(pk, before) {
				t.Errorf("[R4-A3] %s with %s took effect", c.name, v.name)
			}
		}

		// Positive controls: the admin's own step-up, both forms.
		before := invAuthR4PasswordHash(t, e.invAuthRig, c.targetID)
		b, _, pk := newBody(map[string]any{"current_password": samPW})
		res := send(b, nil)
		executed++
		if res.code < 200 || res.code >= 300 || !happened(pk, before) {
			t.Errorf("[R4-A3] over-block: %s with the admin's own current_password -> %d %s (effect=%v)", c.name, res.code, res.errText(), happened(pk, before))
		}
		if !c.attach && c.targetID == e.adminID && happened(pk, before) {
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			samPW, _ = m["password"].(string)
			refresh()
		}
		before = invAuthR4PasswordHash(t, e.invAuthRig, c.targetID)
		b, _, pk = newBody(nil)
		res = send(b, e.honestStepUp(e.admin, e.skA, "POST", c.path, b))
		executed++
		if res.code < 200 || res.code >= 300 || !happened(pk, before) {
			t.Errorf("[R4-A3] over-block: %s with a step-up header signed by the admin's own key -> %d %s (effect=%v)", c.name, res.code, res.errText(), happened(pk, before))
		}
		if !c.attach && c.targetID == e.adminID && happened(pk, before) {
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			samPW, _ = m["password"].(string)
			refresh()
		}
	}
	if executed != expected || expected == 0 {
		t.Errorf("[RULE-23] admin step-up sweep executed %d of %d cells", executed, expected)
	}
}

// TestInvAuthR4StolenAdminSessionCannotPlantKey: R4-A3 (the X2 chain). A stolen admin
// session alone can't attach a key to the admin's own account, so no attacker key can
// then act as the admin's step-up.
func TestInvAuthR4StolenAdminSessionCannotPlantKey(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	skX, pkX := invAuthNewKey()
	res := e.send(invAuthReq{method: "POST", path: "/api/v1/admin/users/" + e.adminID + "/nostr-keys", bearer: e.admin, jsonBody: map[string]any{"npub": pkX}})
	if res.code != http.StatusForbidden {
		t.Errorf("[R4-A3] stolen admin session attached a key to its own account without step-up: %d", res.code)
	}
	body := []byte(`{"password":"attacker-pass-123"}`)
	pr := e.send(invAuthReq{method: "PATCH", path: "/api/v1/me/profile", body: body, nostrAuth: e.authNostr(skX, "PATCH", "/api/v1/me/profile", body)})
	if pr.code == 200 {
		t.Errorf("[R4-A3] the planted key set the admin's password through per-request NIP-98")
	}
	path := "/api/v1/me/nostr-keys/" + e.pkA
	dr := e.send(invAuthReq{method: "DELETE", path: path, nostrAuth: e.authNostr(skX, "DELETE", path, nil)})
	if dr.code >= 200 && dr.code < 300 {
		t.Errorf("[R4-A3] the planted key removed the admin's own key")
	}
	if owner, ok := invAuthKeyAttached(t, e.invAuthRig, pkX); ok && owner == e.adminID {
		t.Errorf("[R4-A3] attacker key is attached to the admin")
	}
	if _, ok := invAuthKeyAttached(t, e.invAuthRig, e.pkA); !ok {
		t.Errorf("[R4-A3] the admin's own key is gone")
	}
	if lr := e.login(invAuthAdminUser, invAuthAdminPass, "", nil, false); lr.code != 200 {
		t.Errorf("[R4-A3] the admin's own password stopped working after a stolen-session attack: %d", lr.code)
	}
}

// TestInvAuthR4StepUpProofBinding: R4-A9. A NIP-98 step-up is bound to this request's
// URL, method and exact body, to a single-use, user-bound, 5-minute step_up challenge,
// and to a key that was on the account before the request. Honestly bound proofs work.
// Every failed step-up answers 403 with one body.
func TestInvAuthR4StepUpProofBinding(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	skM, mona := invAuthNostrOnlyMember(t, e.invAuthRig, "mona")
	monaID := invAuthUserID(t, e.invAuthRig, "mona")
	const prof = "/api/v1/me/profile"
	patch := func(body []byte, hdr http.Header) invAuthResp {
		return e.send(invAuthReq{method: "PATCH", path: prof, body: body, bearer: mona, header: hdr})
	}
	stepUp := func(sk, method, path string, body []byte, ch string, o invAuthNip98Opts) http.Header {
		return invAuthHdr("X-TimeStamp-Step-Up", e.stepUpHeader(sk, method, path, body, ch, o))
	}
	freshCh := func() string {
		ch, res := e.stepUpChallenge(mona)
		if ch == "" {
			t.Fatalf("[R4-A9] signed-in mona can't get a step_up challenge (SCHEMA §8 SM 3): %d %s", res.code, res.errText())
		}
		return ch
	}
	var failBodies []string
	refused := func(what string, res invAuthResp, hashBefore string) {
		t.Helper()
		if res.code != http.StatusForbidden {
			t.Errorf("[R4-A9] %s -> %d %s; want 403", what, res.code, res.errText())
		} else {
			failBodies = append(failBodies, what+"\x00"+res.raw)
		}
		if invAuthR4PasswordHash(t, e.invAuthRig, monaID) != hashBefore {
			t.Errorf("[R4-A9] %s changed mona's password", what)
		}
	}

	// Positive control: honestly bound header step-up.
	b1 := []byte(`{"password":"mona-intended-1"}`)
	ch1 := freshCh()
	if res := patch(b1, stepUp(skM, "PATCH", prof, b1, ch1, invAuthNip98Opts{})); res.code != 200 {
		t.Fatalf("[R4-A9] over-block: an honestly bound X-TimeStamp-Step-Up was refused: %d %s", res.code, res.errText())
	}

	h := invAuthR4PasswordHash(t, e.invAuthRig, monaID)
	b2 := []byte(`{"password":"bbbb-chosen-2"}`)
	bA := []byte(`{"password":"aaaa-chosen-1"}`)
	refused("session alone", patch(b2, nil), h)
	refused("event whose payload is for a different body", patch(b2, stepUp(skM, "PATCH", prof, bA, freshCh(), invAuthNip98Opts{})), h)
	refused("event with no payload tag", patch(b2, stepUp(skM, "PATCH", prof, b2, freshCh(), invAuthNip98Opts{payload: "-"})), h)
	refused("challenge already used", patch(b2, stepUp(skM, "PATCH", prof, b2, ch1, invAuthNip98Opts{})), h)
	samCh, _ := e.stepUpChallenge(e.admin)
	refused("challenge issued to another user", patch(b2, stepUp(skM, "PATCH", prof, b2, samCh, invAuthNip98Opts{})), h)
	refused("sign_in challenge", patch(b2, stepUp(skM, "PATCH", prof, b2, invAuthChallenge(t, e.invAuthRig), invAuthNip98Opts{})), h)
	_, akc := doJSON(t, e.c, "POST", e.ts.URL+"/api/v1/auth/nostr/challenge", mona, map[string]any{"purpose": "add_key"})
	addKeyCh, _ := akc["challenge"].(string)
	refused("add_key challenge", patch(b2, stepUp(skM, "PATCH", prof, b2, addKeyCh, invAuthNip98Opts{})), h)
	refused("event for another URL", patch(b2, stepUp(skM, "PATCH", "/api/v1/me/nostr-keys", b2, freshCh(), invAuthNip98Opts{})), h)
	refused("event for another method", patch(b2, stepUp(skM, "POST", prof, b2, freshCh(), invAuthNip98Opts{})), h)
	skS, _ := invAuthNewKey()
	refused("event signed by a key on no account", patch(b2, stepUp(skS, "PATCH", prof, b2, freshCh(), invAuthNip98Opts{})), h)
	{
		ev := e.nip98(skM, "PATCH", prof, b2, invAuthNip98Opts{})
		withEv, _ := json.Marshal(map[string]any{"password": "bbbb-chosen-2", "auth_event": ev})
		refused("auth_event body field (not a step-up form)", patch(withEv, nil), h)
	}
	{
		ch := freshCh()
		e.clock.add(invAuthSpecStepUpTTL + 2*time.Second)
		refused("challenge older than 5 minutes", patch(b2, stepUp(skM, "PATCH", prof, b2, ch, invAuthNip98Opts{})), h)
	}
	{
		ch := freshCh()
		e.clock.add(invAuthSpecStepUpTTL - 30*time.Second)
		b3 := []byte(`{"password":"mona-within-ttl-3"}`)
		if res := patch(b3, stepUp(skM, "PATCH", prof, b3, ch, invAuthNip98Opts{})); res.code != 200 {
			t.Errorf("[R4-A9] over-block: a step-up challenge 4.5 minutes old was refused: %d %s", res.code, res.errText())
		}
	}
	for i := 1; i < len(failBodies); i++ {
		a := strings.SplitN(failBodies[0], "\x00", 2)
		b := strings.SplitN(failBodies[i], "\x00", 2)
		if a[1] != b[1] {
			t.Errorf("[RULE-14] failed step-ups answer different bodies (%s: %q; %s: %q); a failed step-up answers 403 with the same body whatever the reason", a[0], a[1], b[0], b[1])
		}
	}

	// Per-request Authorization: Nostr as the step-up: needs a payload tag, even bodyless.
	_, pkM2 := invAuthNewKey()
	_, pkM3 := invAuthNewKey()
	invAuthAttachKeyDirect(t, e.invAuthRig, monaID, pkM2)
	invAuthAttachKeyDirect(t, e.invAuthRig, monaID, pkM3)
	p2 := "/api/v1/me/nostr-keys/" + pkM2
	noPayload := invAuthB64Event(e.nip98(skM, "DELETE", p2, nil, invAuthNip98Opts{payload: "-"}))
	if res := e.send(invAuthReq{method: "DELETE", path: p2, nostrAuth: noPayload}); res.code != http.StatusForbidden {
		t.Errorf("[R4-A9] DELETE key with per-request NIP-98 lacking a payload tag -> %d; without a payload tag it is not a step-up (want 403)", res.code)
	}
	if _, ok := invAuthKeyAttached(t, e.invAuthRig, pkM2); !ok {
		t.Errorf("[R4-A9] key removed by a per-request NIP-98 event with no payload tag")
	}
	if res := e.send(invAuthReq{method: "DELETE", path: p2, nostrAuth: e.authNostr(skM, "DELETE", p2, nil)}); res.code < 200 || res.code >= 300 {
		t.Errorf("[R4-A9] over-block: DELETE key with per-request NIP-98 and payload=sha256(\"\") -> %d %s", res.code, res.errText())
	}
	p3 := "/api/v1/me/nostr-keys/" + pkM3
	if res := e.send(invAuthReq{method: "DELETE", path: p3, bearer: mona, header: stepUp(skM, "DELETE", p3, nil, freshCh(), invAuthNip98Opts{})}); res.code < 200 || res.code >= 300 {
		t.Errorf("[R4-A9] over-block: bodyless DELETE key with an X-TimeStamp-Step-Up header (payload=sha256(\"\")) -> %d %s", res.code, res.errText())
	}
	pb := []byte(`{"email_reset_allowed":false}`)
	if res := e.send(invAuthReq{method: "PATCH", path: prof, body: pb, nostrAuth: e.authNostr(skM, "PATCH", prof, pb)}); res.code != 200 {
		t.Errorf("[R4-A9] over-block: per-request NIP-98 with a payload tag is a step-up for PATCH /me/profile: %d %s", res.code, res.errText())
	}

	// A key being added can never sign its own step-up.
	skN, pkN := invAuthNewKey()
	ab := e.addKeyBody(mona, skN, nil)
	if res := e.send(invAuthReq{method: "POST", path: "/api/v1/me/nostr-keys", body: ab, bearer: mona,
		header: stepUp(skN, "POST", "/api/v1/me/nostr-keys", ab, freshCh(), invAuthNip98Opts{})}); res.code != http.StatusForbidden {
		t.Errorf("[R4-A9] adding a key whose own signature is the step-up -> %d; want 403", res.code)
	}
	ab = e.addKeyBody(mona, skN, nil)
	if res := e.send(invAuthReq{method: "POST", path: "/api/v1/me/nostr-keys", body: ab, nostrAuth: e.authNostr(skN, "POST", "/api/v1/me/nostr-keys", ab)}); res.code >= 200 && res.code < 300 {
		t.Errorf("[R4-A9] the key being added authorised its own addition through per-request NIP-98: %d", res.code)
	}
	if _, ok := invAuthKeyAttached(t, e.invAuthRig, pkN); ok {
		t.Errorf("[R4-A9] a key signed its own step-up and was attached")
	}
	ab = e.addKeyBody(mona, skN, nil)
	if res := e.send(invAuthReq{method: "POST", path: "/api/v1/me/nostr-keys", body: ab, bearer: mona,
		header: stepUp(skM, "POST", "/api/v1/me/nostr-keys", ab, freshCh(), invAuthNip98Opts{})}); res.code != 201 {
		t.Errorf("[R4-A9] over-block: adding a key with a step-up from an existing key -> %d %s", res.code, res.errText())
	}
}

// invAuthR4GoTypeLeak matches Go-internal type names in an error message.
var invAuthR4GoTypeLeak = regexp.MustCompile(`Go value of type|Go struct field|struct \{|json: cannot unmarshal|json: unknown field|map\[string\]|\[\]string|\b(?:auth|api|nostr|archive|db|config|export|time)\.[A-Z][A-Za-z0-9]*`)

// invAuthR4Mismatch returns a value of the wrong JSON type for v.
func invAuthR4Mismatch(v any) any {
	if _, ok := v.(string); ok {
		return 12345
	}
	return "wrong-type"
}

// TestInvAuthR4MalformedJSONHidesGoTypes: R4-A11. A malformed or mistyped JSON body
// never produces an error that names Go types, on any route that reads a body.
func TestInvAuthR4MalformedJSONHidesGoTypes(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	fx := invAuthSeed(t, e.invAuthRig, "a11")
	var executed, expected atomic.Int32
	var leaks []string
	check := func(what string, res invAuthResp) {
		t.Helper()
		executed.Add(1)
		if m := invAuthR4GoTypeLeak.FindString(res.raw); m != "" {
			leaks = append(leaks, fmt.Sprintf("%s -> %d names %q: %.160s", what, res.code, m, res.raw))
		}
	}
	for _, row := range invAuthRouteTable {
		method := strings.Fields(row.pattern)[0]
		if method == "GET" || row.name == "logout" {
			continue
		}
		path, honest := row.build(fx)
		bodies := map[string][]byte{"array": []byte(`[]`), "string": []byte(`"str"`), "truncated": []byte(`{"a":`)}
		if m, ok := honest.(map[string]any); ok {
			for k, v := range m {
				mm := map[string]any{}
				for k2, v2 := range m {
					mm[k2] = v2
				}
				mm[k] = invAuthR4Mismatch(v)
				b, _ := json.Marshal(mm)
				bodies["mistyped "+k] = b
			}
		}
		expected.Add(int32(len(bodies)))
		bearer := e.admin
		if row.class == invAuthClassPublic || row.class == invAuthClassAccept {
			bearer = ""
		}
		for name, b := range bodies {
			check(fmt.Sprintf("%s %s (%s, %s)", method, path, row.name, name),
				e.send(invAuthReq{method: method, path: path, body: b, bearer: bearer, header: invAuthHdr("Origin", e.baseURL)}))
		}
	}
	extras := []struct{ path, body string }{
		{"/api/v1/auth/login", `{"identifier":123,"password":"x"}`},
		{"/api/v1/auth/nostr/verify", `{"kind":"x","tags":"y"}`},
		{"/api/v1/auth/nostr/challenge", `{"purpose":1}`},
		{"/api/v1/invitations/accept", `{"token":1}`},
		{"/api/v1/invitations/accept", `{"signup_ticket":{},"username":[]}`},
	}
	expected.Add(int32(len(extras)))
	for _, x := range extras {
		check("POST "+x.path+" "+x.body, e.send(invAuthReq{method: "POST", path: x.path, body: []byte(x.body), header: invAuthHdr("Origin", e.baseURL)}))
	}
	// A key-removal body and the step-up header are decoded too.
	expected.Add(2)
	check("DELETE key with mistyped current_password", e.send(invAuthReq{method: "DELETE", path: "/api/v1/me/nostr-keys/" + fx.foreignPK, body: []byte(`{"current_password":{}}`), bearer: e.admin}))
	check("PATCH profile with a malformed X-TimeStamp-Step-Up event", e.send(invAuthReq{method: "PATCH", path: "/api/v1/me/profile", body: []byte(`{"password":"newpassword-1"}`), bearer: e.admin,
		header: invAuthHdr("X-TimeStamp-Step-Up", "Nostr "+base64.StdEncoding.EncodeToString([]byte(`{"kind":"x","tags":[["u"],[]],"created_at":"y"}`)))}))
	if len(leaks) > 0 {
		sort.Strings(leaks)
		show := leaks
		if len(show) > 12 {
			show = show[:12]
		}
		t.Errorf("[R4-A11] %d of %d malformed or mistyped JSON bodies got an error naming Go types; error text must be generic (e.g. \"invalid json\" or \"field x: expected string\"). Examples:\n  %s",
			len(leaks), executed.Load(), strings.Join(show, "\n  "))
	}
	if executed.Load() != expected.Load() || expected.Load() == 0 {
		t.Errorf("[RULE-23] malformed-JSON sweep executed %d of %d cells", executed.Load(), expected.Load())
	}
}
