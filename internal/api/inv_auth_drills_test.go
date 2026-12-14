//go:build drills

package api

// Slow or timing-sensitive auth drills. Run with:
//   go test -tags drills ./internal/api -run TestInvAuthDrill -v
// INVARIANTS.md 17.

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/config"
)

// TestInvAuthDrillPerAccountCeilingAcrossManyIPs: R3-N12. With default limits, a
// distributed attacker (one guess per address) must hit an account-wide ceiling.
// 150 guesses inside one limiter window; more than 100 evaluated means there is no
// meaningful ceiling (>144k guesses/day).
func TestInvAuthDrillPerAccountCeilingAcrossManyIPs(t *testing.T) {
	r := invAuthNewRig(t, func(c *config.Config) { c.TrustProxy = true }, func(s *Server) {
		t0 := time.Now().UTC()
		s.now = func() time.Time { return t0 }
	})
	evaluated := 0
	for i := 0; i < 150; i++ {
		ip := fmt.Sprintf("203.0.%d.%d", i/250, i%250+1)
		if res := invAuthLogin(t, r, invAuthAdminUser, fmt.Sprintf("guess-%d", i), invAuthHdr("X-Forwarded-For", ip)); res.code == 401 {
			evaluated++
		}
	}
	if evaluated > 100 {
		t.Errorf("[R3-N12] %d of 150 guesses from 150 addresses were evaluated against one account inside one window; there is no account-wide ceiling", evaluated)
	}
}

// TestInvAuthDrillConcurrentGuessesDefaultLimits: R3-N12 at default limits and the
// review's original scale (110 concurrent guesses, one IP, one identifier).
func TestInvAuthDrillConcurrentGuessesDefaultLimits(t *testing.T) {
	r := invAuthNewRig(t, func(c *config.Config) { c.TrustProxy = true }, func(s *Server) {
		t0 := time.Now().UTC()
		s.now = func() time.Time { return t0 }
	})
	// From one address the binding limit is the per-address default (SCHEMA §8 SM 1).
	perAcct := min(invAuthSpecPerAddr, invAuthSpecPerAcct)
	var evaluated atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 110; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if res := invAuthLogin(t, r, invAuthAdminUser, fmt.Sprintf("g%d", i), invAuthHdr("X-Forwarded-For", "198.51.100.77")); res.code == 401 {
				evaluated.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if n := int(evaluated.Load()); n > perAcct {
		t.Errorf("[R3-N12] %d of 110 concurrent guesses evaluated with a per-account limit of %d", n, perAcct)
	}
}

// TestInvAuthDrillLimiterCostDoesNotGrowWithKeys: R3-N13. Past 1,024 keys the limiter
// swept the whole map on every request (2.3 ms/request at 32k keys). With 8,000 live
// keys a request must still cost well under 100 µs on average (a map operation is
// ~1 µs; the bound leaves a wide margin for slow or -race runs).
func TestInvAuthDrillLimiterCostDoesNotGrowWithKeys(t *testing.T) {
	rl := newRateLimiter()
	now := time.Now()
	for i := 0; i < 8000; i++ {
		rl.Allow(fmt.Sprintf("fail:nouser%d|2001:db8::%x", i, i), now, 30, time.Minute)
	}
	const probes = 500
	start := time.Now()
	for i := 0; i < probes; i++ {
		rl.Allow(fmt.Sprintf("probe-%d", i), now, 30, time.Minute)
	}
	per := time.Since(start) / probes
	if per > 100*time.Microsecond {
		t.Errorf("[R3-N13] limiter costs %v per request with 8,000 live keys; sweeping must not run on every request", per)
	}
}

// TestInvAuthDrillFloodAtDefaultCapacity: R4-A2 at real volume. Whatever hooks exist,
// the limiter runs with its default request-rate capacity and the spec's default
// failure limits; 140,000 distinct /64s (more than twice any default capacity up to
// 65,536) must not evict the account ceiling, and must leave the map refusing new keys.
func TestInvAuthDrillFloodAtDefaultCapacity(t *testing.T) {
	e := invAuthR4NewEnv(t, invAuthR4Opts{noProxy: true, reqPerIP: 50})
	e.lim.rateMapCap = 65536
	invAuthR4FloodCheck(t, e, 140000)
}

// TestInvAuthDrillStepUpOracleAtDefaults: R4-A5 at the review's scale. 150 wrong
// current_password step-ups through one stolen session, default limits: at most the
// spec's per-address default (20) may be evaluated, and the correct password is then
// refused.
func TestInvAuthDrillStepUpOracleAtDefaults(t *testing.T) {
	clock := invAuthNewClock(time.Now().UTC())
	r := invAuthNewRig(t, nil, func(s *Server) { s.now = clock.now; s.auth.WithClock(clock.now) })
	evaluated := 0
	for i := 0; i < 150; i++ {
		code, _ := doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", r.admin, map[string]any{"password": "attacker-pass-1", "current_password": fmt.Sprintf("guess-%d", i)})
		if code == 403 {
			evaluated++
		}
	}
	if evaluated > invAuthSpecPerAddr {
		t.Errorf("[R4-A5] %d of 150 wrong current_password step-ups were evaluated at default limits (per-address default %d)", evaluated, invAuthSpecPerAddr)
	}
	if code, _ := doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", r.admin, map[string]any{"password": "attacker-pass-1", "current_password": invAuthAdminPass}); code != 429 {
		t.Errorf("[R4-A5] after 150 guesses the correct current_password -> %d; want 429 until the window passes", code)
	}
}

// TestInvAuthDrillInviteAcceptOracleAtDefaults: R4-A1 at the review's scale (X1).
// With sam's login already at its ceiling, 100 anonymous accepts of an invitation to
// sam's email, then the correct password: every one is 401 and none mints a session.
func TestInvAuthDrillInviteAcceptOracleAtDefaults(t *testing.T) {
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	itok := invAuthR4EveInvitesSam(t, e, "evearch")
	e.exhaustAccount(invAuthAdminUser, invAuthAdminPass)
	for i := 0; i <= 100; i++ {
		pw := fmt.Sprintf("wrong-%d", i)
		if i == 100 {
			pw = invAuthAdminPass
		}
		res := e.send(invAuthReq{method: "POST", path: "/api/v1/invitations/accept", jsonBody: map[string]any{"token": itok, "password": pw},
			header: invAuthHdr("Origin", e.baseURL, "X-Forwarded-For", "198.51.100.200")})
		if res.code != 401 && res.code != 429 {
			t.Errorf("[R4-A1] anonymous accept guess %d -> %d %s", i, res.code, res.errText())
		}
		if invAuthR4Token(res) != "" {
			t.Fatalf("[R4-A1] anonymous accept minted a session for sam on guess %d", i)
		}
	}
}
