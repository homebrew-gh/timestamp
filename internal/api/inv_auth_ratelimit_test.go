package api

// INVARIANTS.md 17: limits can't be dodged or turned against the owner.
// R3-N12 (atomic reserve, one bucket per account, IPv6 /64), R3-N13 (every XFF line),
// R2-A2 (no lockout of a correct credential from another address, Nostr limits only
// after the signature), R2-B10 (right-most XFF, untrusted peers, eviction).
//
// Wall-clock independence: the server's limiter clock (srv.now) is pinned so every
// attempt falls into one window, and counts are asserted rather than durations.

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/nbd-wtf/go-nostr"
)

// invAuthLimits pins the limiter clock (one window for every attempt) and sets the
// per-IP / per-account limits before the server starts.
func invAuthLimits(perIP, perAcct int) func(*Server) {
	return func(s *Server) {
		t0 := time.Now().UTC()
		s.now = func() time.Time { return t0 }
		s.SetRateLimits(perIP, perAcct)
	}
}

// invAuthChallengeFrom sends an anonymous sign_in challenge request (per-IP limited,
// no argon2) with the given extra header lines; returns the status.
func invAuthChallengeFrom(t *testing.T, r *invAuthRig, hdr http.Header) int {
	t.Helper()
	return invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/auth/nostr/challenge",
		jsonBody: map[string]any{"purpose": "sign_in"}, header: hdr}).code
}

func TestInvAuthLoginFailuresReservedAtomically(t *testing.T) {
	const perAcct = 5
	r := invAuthNewRig(t, func(c *config.Config) { c.TrustProxy = true }, invAuthLimits(10000, perAcct))
	var evaluated, limited, other atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res := invAuthLogin(t, r, invAuthAdminUser, fmt.Sprintf("guess-%d", i), invAuthHdr("X-Forwarded-For", "198.51.100.77"))
			switch res.code {
			case 401:
				evaluated.Add(1)
			case 429:
				limited.Add(1)
			default:
				other.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if n := evaluated.Load(); n > perAcct {
		t.Errorf("[R3-N12] %d concurrent wrong guesses from one IP were evaluated against a per-account limit of %d (limited=%d other=%d); the attempt must be reserved before the password check",
			n, perAcct, limited.Load(), other.Load())
	}
}

func TestInvAuthLoginUsernameAndEmailShareOneBucket(t *testing.T) {
	const perAcct = 5
	r := invAuthNewRig(t, func(c *config.Config) { c.TrustProxy = true }, invAuthLimits(10000, perAcct))
	evaluated := 0
	idents := []string{invAuthAdminUser, invAuthAdminEmail, "SAM@EXAMPLE.COM"}
	for i := 0; i < 12; i++ {
		res := invAuthLogin(t, r, idents[i%len(idents)], fmt.Sprintf("guess-%d", i), invAuthHdr("X-Forwarded-For", "198.51.100.9"))
		if res.code == 401 {
			evaluated++
		}
	}
	if evaluated > perAcct {
		t.Errorf("[R3-N12] alternating username/email identifiers got %d guesses evaluated from one IP against a per-account limit of %d; one account must have one bucket", evaluated, perAcct)
	}
}

// TestInvAuthCorrectPasswordFromOtherIPNotLockedOut: R2-A2. An attacker who has used
// up one address's failure bucket (but not the account's ceiling) doesn't lock the
// owner out from another address. (Past the account ceiling only a trusted device or
// Nostr gets through: TestInvAuthR4ValidDeviceNotBlockedByNeighbours.)
func TestInvAuthCorrectPasswordFromOtherIPNotLockedOut(t *testing.T) {
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	if e.lim.perAddr+6 >= e.lim.perAcct {
		t.Fatalf("test needs per-address (%d) well below per-account (%d)", e.lim.perAddr, e.lim.perAcct)
	}
	if !e.exhaustAddr(invAuthAdminUser, invAuthAdminPass, "203.0.113.66", 0) {
		t.Errorf("[R3-N12] %d failures from one address never produced 429 (per-address limit %d)", e.lim.perAddr+6, e.lim.perAddr)
	}
	if res := e.login(invAuthAdminUser, invAuthAdminPass, "198.51.100.7", nil, false); res.code != 200 {
		t.Errorf("[R2-A2] owner's correct password from a different IP refused after an attacker's failures: %d %s", res.code, res.errText())
	}
}

func TestInvAuthNostrJunkNamingVictimDoesNotLockOut(t *testing.T) {
	r := invAuthNewRig(t, nil, invAuthLimits(120, 30))
	for i := 0; i < 40; i++ {
		junk := fmt.Sprintf(`{"pubkey":%q,"kind":27235,"sig":"00","id":"%02d","created_at":%d,"tags":[]}`, r.pkA, i, time.Now().Unix())
		invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/auth/nostr/verify", body: []byte(junk)})
	}
	if vr := invAuthNostrSignIn(t, r, r.skA); vr.code != 200 {
		t.Errorf("[R2-A2] genuine Nostr sign-in refused after unsigned junk events naming the victim's key: %d %s", vr.code, vr.errText())
	}
}

func TestInvAuthForwardedForHandling(t *testing.T) {
	const perIP = 5
	const n = 20
	type tc struct {
		name    string
		finding string
		cfg     func(*config.Config)
		hdr     func(i int) http.Header
		minLim  int // at least this many of n must be limited
	}
	trusted := func(c *config.Config) { c.TrustProxy = true }
	cases := []tc{
		{"comma-joined XFF, rotating left-most (client-controlled) entry", "R2-B10", trusted,
			func(i int) http.Header { return invAuthHdr("X-Forwarded-For", fmt.Sprintf("10.9.%d.1, 192.0.2.66", i)) }, n - perIP - 1},
		{"second X-Forwarded-For header line carries the real client", "R3-N13", trusted,
			func(i int) http.Header {
				return invAuthHdr("X-Forwarded-For", fmt.Sprintf("10.66.%d.1", i), "X-Forwarded-For", "192.0.2.66")
			}, n - perIP - 1},
		{"rotating addresses inside one IPv6 /64", "R3-N12", trusted,
			func(i int) http.Header { return invAuthHdr("X-Forwarded-For", fmt.Sprintf("2001:db8:1:1::%x", i+1)) }, n - perIP - 1},
		{"trust-proxy off ignores XFF", "R2-B10", nil,
			func(i int) http.Header { return invAuthHdr("X-Forwarded-For", fmt.Sprintf("10.1.%d.1", i)) }, n - perIP - 1},
		{"untrusted peer's XFF ignored", "R2-B10", func(c *config.Config) { c.TrustProxy = true; c.TrustedProxies = []string{"10.0.0.1"} },
			func(i int) http.Header { return invAuthHdr("X-Forwarded-For", fmt.Sprintf("10.1.%d.1", i)) }, n - perIP - 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := invAuthNewRig(t, c.cfg, invAuthLimits(perIP, 10000))
			limited := 0
			for i := 0; i < n; i++ {
				if invAuthChallengeFrom(t, r, c.hdr(i)) == 429 {
					limited++
				}
			}
			if limited < c.minLim {
				t.Errorf("[%s] %s: only %d of %d requests limited with a per-IP limit of %d (want >= %d)", c.finding, c.name, limited, n, perIP, c.minLim)
			}
		})
	}

	// Distinct real clients behind a trusted proxy must NOT share a bucket (no over-limit).
	t.Run("distinct real clients behind trusted proxy", func(t *testing.T) {
		r := invAuthNewRig(t, func(c *config.Config) { c.TrustProxy = true }, invAuthLimits(perIP, 10000))
		limited := 0
		for i := 0; i < n; i++ {
			if invAuthChallengeFrom(t, r, invAuthHdr("X-Forwarded-For", fmt.Sprintf("198.51.%d.10", i))) == 429 {
				limited++
			}
		}
		if limited != 0 {
			t.Errorf("[R2-B10] over-limit: %d of %d distinct real clients behind a trusted proxy were limited", limited, n)
		}
	})
}

func TestInvAuthLimiterForgetsExpiredKeys(t *testing.T) {
	rl := newRateLimiter()
	now := time.Now()
	for i := 0; i < 3000; i++ {
		rl.Allow(fmt.Sprintf("k%d", i), now, 30, time.Minute)
	}
	rl.Allow("x", now.Add(2*time.Minute), 30, time.Minute)
	// Give any timer-based sweeper a moment; never assert on its exact schedule.
	deadline := time.Now().Add(2 * time.Second)
	for rl.Len() > 64 && time.Now().Before(deadline) {
		rl.Sweep(now.Add(2*time.Minute), time.Minute)
	}
	if n := rl.Len(); n > 64 {
		t.Errorf("[R2-B10] limiter still holds %d keys after their window passed", n)
	}
}

// TestInvAuthNostrSignInStillRateLimitedPerIP: the A2 fix (no per-pubkey bucket before
// the signature) must not have removed the per-IP limit on verify. R2-A2 / R2-B10.
func TestInvAuthNostrSignInStillRateLimitedPerIP(t *testing.T) {
	r := invAuthNewRig(t, nil, invAuthLimits(5, 10000))
	sk := nostr.GeneratePrivateKey()
	limited := 0
	for i := 0; i < 15; i++ {
		ev := signEventForURL(t, sk, r.u("/api/v1/auth/nostr/verify"), "POST", fmt.Sprintf("bogus-%d", i))
		if res := invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/auth/nostr/verify", jsonBody: ev}); res.code == 429 {
			limited++
		}
	}
	if limited < 9 {
		t.Errorf("[R2-B10] /auth/nostr/verify not limited per IP: %d of 15 limited with a limit of 5", limited)
	}
}
