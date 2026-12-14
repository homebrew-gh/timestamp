package api

// Round-4 password-limiter invariants. INVARIANTS.md rule 17; SCHEMA.md §8,
// Security mechanisms 1 (one limiter; failure buckets never evicted; a full
// request-rate map refuses new keys) and 3 (current_password step-up goes through
// the limiter). Findings: R4-A2, R4-A5.

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

// TestInvAuthR4FailureBucketsSurviveFlood: R4-A2. Once an account has reached its
// failure ceiling, a flood of cheap requests from more than twice the limiter's
// capacity of distinct IPv6 /64s must not evict that ceiling. And a full
// request-rate map refuses new clients with 429 instead of evicting old ones.
func TestInvAuthR4FailureBucketsSurviveFlood(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{noProxy: true, rateMapCap: 256, reqPerIP: 50})
	invAuthR4FloodCheck(t, e, 2*e.lim.rateMapCap+512)
}

// invAuthR4FloodCheck burns the account ceiling, floods the limiter with flood
// distinct /64s and checks nothing was evicted. e must have noProxy set.
func invAuthR4FloodCheck(t *testing.T, e *invAuthR4Env, flood int) {
	t.Helper()
	login := func(remote, pw string) int {
		return e.direct("POST", "/api/v1/auth/login", remote+":1234", fmt.Sprintf(`{"identifier":%q,"password":%q}`, invAuthAdminUser, pw))
	}
	junk := func(remote string) int { return e.direct("POST", "/api/v1/auth/nostr/verify", remote, `{}`) }

	// Clients the server knows before the flood: P1/P2 probe the account ceiling,
	// P3 is an ordinary client, P4 has used up its request rate.
	const p1, p2, p3, p4 = "192.0.2.201", "192.0.2.202", "[2001:db8:ffff:3::1]:1", "[2001:db8:ffff:4::1]:1"
	login(p1, "warm-up-guess-1")
	login(p2, "warm-up-guess-2")
	junk(p3)
	p4Limited := false
	for i := 0; i < 5000 && !p4Limited; i++ {
		p4Limited = junk(p4) == 429
	}

	// Burn the account ceiling from many addresses (each stays under its own limit).
	ceiling := false
	limitCap := 2*e.lim.perAcct + 24
	for sent := 0; sent < limitCap && !ceiling; sent += 4 {
		var wg sync.WaitGroup
		var mu sync.Mutex
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if login(fmt.Sprintf("203.0.113.%d", (sent+i)%24+1), fmt.Sprintf("g-%d", sent+i)) == 429 {
					mu.Lock()
					ceiling = true
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
	}
	if c := login(p1, "pre-flood-guess"); !ceiling || c != 429 {
		t.Fatalf("[R4-A2] precondition: after up to %d failures from 24 addresses the account still evaluates guesses from a known address (%d); there is no per-account ceiling (SCHEMA §8 SM 1: %d per hour)",
			limitCap, c, e.lim.perAcct)
	}

	// Flood: more than twice the map capacity of distinct /64s, cheap requests.
	start := time.Now()
	for i := 0; i < flood; i++ {
		junk(fmt.Sprintf("[2001:db8:%x:%x::1]:1234", i>>16, i&0xffff))
	}
	t.Logf("flooded %d distinct /64s in %v (map capacity %d, hook=%v)", flood, time.Since(start), e.lim.rateMapCap, e.lim.rateMapHooked)

	if c := login(p2, "post-flood-guess"); c != 429 {
		t.Errorf("[R4-A2] after a flood of %d distinct /64s the account's failure ceiling is gone: a guess from a known address -> %d (want 429). Failure buckets are never evicted before they expire.", flood, c)
	}
	if c := junk("[2001:db8:eeee:1::1]:1"); c != 429 {
		t.Errorf("[R4-A2] a brand-new client after the request-rate map filled -> %d; a full map refuses new keys with 429 (fail closed)%s", c,
			map[bool]string{true: "", false: fmt.Sprintf(" [no SetRateLimiterMaxKeys hook: capacity assumed <= %d]", e.lim.rateMapCap)}[e.lim.rateMapHooked])
	}
	if c := junk(p3); c == 429 {
		t.Errorf("[R4-A2] over-block: a client known before the flood is refused afterwards (%d); only new keys are refused", c)
	}
	if p4Limited {
		if c := junk(p4); c != 429 {
			t.Errorf("[R4-A2] a client that had used up its request rate is served again after the flood (%d): its key was evicted", c)
		}
	}
}

// invAuthR4StepUpGuess is one wrong-current_password attempt on a step-up route.
type invAuthR4StepUpGuess struct {
	name  string
	build func(e *invAuthR4Env, pw string) invAuthReq
}

// invAuthR4StepUpRoutes lists every route that accepts a current_password step-up.
func invAuthR4StepUpRoutes(bobID, pkB string) []invAuthR4StepUpGuess {
	return []invAuthR4StepUpGuess{
		{"PATCH /me/profile password", func(e *invAuthR4Env, pw string) invAuthReq {
			return invAuthReq{method: "PATCH", path: "/api/v1/me/profile", bearer: e.admin, jsonBody: map[string]any{"password": "attacker-pass-1", "current_password": pw}}
		}},
		{"PATCH /me/profile email (cookie session)", func(e *invAuthR4Env, pw string) invAuthReq {
			return invAuthReq{method: "PATCH", path: "/api/v1/me/profile", jsonBody: map[string]any{"email": "", "current_password": pw},
				header: invAuthHdr("Origin", e.baseURL, "Cookie", invAuthSessionCookieName+"="+e.admin)}
		}},
		{"PATCH /me/profile email_reset_allowed", func(e *invAuthR4Env, pw string) invAuthReq {
			return invAuthReq{method: "PATCH", path: "/api/v1/me/profile", bearer: e.admin, jsonBody: map[string]any{"email_reset_allowed": false, "current_password": pw}}
		}},
		{"POST /me/nostr-keys", func(e *invAuthR4Env, pw string) invAuthReq {
			sk := nostr.GeneratePrivateKey()
			return invAuthReq{method: "POST", path: "/api/v1/me/nostr-keys", bearer: e.admin, body: e.addKeyBody(e.admin, sk, map[string]any{"current_password": pw})}
		}},
		{"DELETE /me/nostr-keys/{pk}", func(e *invAuthR4Env, pw string) invAuthReq {
			return invAuthReq{method: "DELETE", path: "/api/v1/me/nostr-keys/" + pkB, bearer: e.admin, jsonBody: map[string]any{"current_password": pw}}
		}},
		{"POST /admin/users/{id}/reset-password", func(e *invAuthR4Env, pw string) invAuthReq {
			return invAuthReq{method: "POST", path: "/api/v1/admin/users/" + bobID + "/reset-password", bearer: e.admin, jsonBody: map[string]any{"password": "admin-chosen-1", "current_password": pw}}
		}},
		{"POST /admin/users/{id}/nostr-keys", func(e *invAuthR4Env, pw string) invAuthReq {
			_, pk := invAuthNewKey()
			return invAuthReq{method: "POST", path: "/api/v1/admin/users/" + bobID + "/nostr-keys", bearer: e.admin, jsonBody: map[string]any{"npub": pk, "current_password": pw}}
		}},
	}
}

// TestInvAuthR4StepUpPasswordFailuresAreLimited: R4-A5. Wrong current_password
// step-ups, spread across every step-up route and both session forms, count in the
// account's password buckets: they hit 429 at the limit, the correct password is
// then refused (on step-up and on login) until the window passes, and works after.
func TestInvAuthR4StepUpPasswordFailuresAreLimited(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	invAuthEmailMember(t, e.invAuthRig, "family", "bob", "bob@example.com", "bob-password-1")
	bobID := invAuthUserID(t, e.invAuthRig, "bob")
	_, pkB := invAuthNewKey()
	invAuthAttachKeyDirect(t, e.invAuthRig, e.adminID, pkB)
	routes := invAuthR4StepUpRoutes(bobID, pkB)

	limit := min(e.lim.perAddr, e.lim.perAcct) // every guess comes from one address
	attempts := limit + 2*len(routes)
	evaluated, limited := 0, 0
	other := map[string]int{}
	sample := map[string]string{}
	covered := map[string]bool{}
	for i := 0; i < attempts; i++ {
		rt := routes[i%len(routes)]
		res := e.send(rt.build(e, fmt.Sprintf("wrong-current-%d", i)))
		covered[rt.name] = true
		switch res.code {
		case http.StatusForbidden:
			evaluated++
		case http.StatusTooManyRequests:
			limited++
		default:
			k := fmt.Sprintf("%s -> %d", rt.name, res.code)
			if other[k] == 0 {
				sample[k] = res.errText()
			}
			other[k]++
		}
	}
	if len(covered) != len(routes) {
		t.Errorf("[RULE-23] the step-up limiter loop covered %d of %d routes", len(covered), len(routes))
	}
	for k, n := range other {
		t.Errorf("[R4-A5] wrong current_password answered neither 403 nor 429 (%d times): %s (%.80s)", n, k, sample[k])
	}
	if evaluated > limit {
		t.Errorf("[R4-A5] %d wrong current_password step-ups were evaluated from one address against a password limit of %d (limited=%d); step-up must go through the one password limiter",
			evaluated, limit, limited)
	}
	if limited == 0 {
		t.Errorf("[R4-A5] %d wrong current_password step-ups never produced 429", attempts)
	}

	correct := func() invAuthResp {
		return e.send(invAuthReq{method: "PATCH", path: "/api/v1/me/profile", bearer: e.admin, jsonBody: map[string]any{"email_reset_allowed": false, "current_password": invAuthAdminPass}})
	}
	if res := correct(); res.code != 429 {
		t.Errorf("[R4-A5] the correct current_password right after the limit -> %d; it must be refused (429) until the window passes", res.code)
	}
	if lr := e.login(invAuthAdminUser, invAuthAdminPass, "", nil, false); lr.code != 429 {
		t.Errorf("[R4-A5] password login from the same address after step-up failures -> %d; login and step-up share one limiter (want 429)", lr.code)
	}
	e.clock.add(invAuthSpecAcctWindow + time.Minute)
	if res := correct(); res.code != 200 {
		t.Errorf("[R4-A5] over-block: the correct current_password still refused after the window passed: %d %s", res.code, res.errText())
	}
}
