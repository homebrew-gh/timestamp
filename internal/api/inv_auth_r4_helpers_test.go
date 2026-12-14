package api

// Helpers for the round-4 auth invariant suites (inv_auth_r4_*_test.go).
// INVARIANTS.md rules 12-18 and 23; SCHEMA.md §8 "Security mechanisms (normative)".
//
// Test hooks. The suites run against the spec's default limits unless the Server
// offers these optional hooks, which make them faster and are detected at run time
// (so the suites compile whether or not they exist):
//
//	SetRateLimits(perIP, perAccount int)                     // existing: request rate per address/minute; per-account failure limit
//	SetPasswordLimits(perAddress, perAccount, perDevice int) // optional: the three failure buckets of SCHEMA §8 SM 1
//	SetRateLimiterMaxKeys(n int)                             // optional: capacity of the plain request-rate map
//
// Without SetPasswordLimits the tests assume the spec defaults (20 per address per
// 15 minutes, 50 per account per hour, 5 per device per 15 minutes).

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/nbd-wtf/go-nostr"
)

// Spec values (SCHEMA.md §8, Security mechanisms 1-3).
const (
	invAuthSpecPerAddr       = 20
	invAuthSpecPerAcct       = 50
	invAuthSpecPerDev        = 5
	invAuthSpecAddrWindow    = 15 * time.Minute
	invAuthSpecAcctWindow    = time.Hour
	invAuthSpecDeviceLife    = 180 * 24 * time.Hour
	invAuthSpecDeviceMax     = 10
	invAuthSpecStepUpTTL     = 5 * time.Minute
	invAuthDeviceCookieName  = "timestamp_device"
	invAuthSessionCookieName = "timestamp_session"
	// invAuthRateMapCapFallback is the request-rate map capacity assumed when the
	// server has no SetRateLimiterMaxKeys hook (the value in ratelimit.go at e6afca8).
	invAuthRateMapCapFallback = 32768
)

// invAuthEmptySHA is sha256("") in hex: the payload tag for a bodyless request.
const invAuthEmptySHA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

type invAuthPasswordLimitsHook interface {
	SetPasswordLimits(perAddress, perAccount, perDevice int)
}

type invAuthRateMapCapHook interface {
	SetRateLimiterMaxKeys(n int)
}

// invAuthLimitSet records the failure limits a rig actually runs with.
type invAuthLimitSet struct {
	perAddr, perAcct, perDev int
	hooked                   bool // SetPasswordLimits was available and applied
	rateMapCap               int
	rateMapHooked            bool
}

// invAuthR4Env is a rig with a settable clock (shared by the limiter and the auth
// service), trusted loopback proxy (so X-Forwarded-For picks the client address),
// a high request-rate limit, and the smallest failure limits the server lets us set.
type invAuthR4Env struct {
	*invAuthRig
	t     *testing.T
	clock *invAuthClock
	lim   *invAuthLimitSet
}

// invAuthR4Opts tunes invAuthR4NewEnv.
type invAuthR4Opts struct {
	cfg        func(*config.Config)
	noProxy    bool // leave TrustProxy off (client address = TCP peer)
	rateMapCap int  // >0: ask for this request-rate map capacity (if the hook exists)
	reqPerIP   int  // request rate per address per minute; 0 = effectively unlimited
}

func invAuthR4NewEnv(t *testing.T, o invAuthR4Opts) *invAuthR4Env {
	t.Helper()
	clock := invAuthNewClock(time.Now().UTC())
	lim := &invAuthLimitSet{perAddr: invAuthSpecPerAddr, perAcct: invAuthSpecPerAcct, perDev: invAuthSpecPerDev, rateMapCap: invAuthRateMapCapFallback}
	mut := func(c *config.Config) {
		if !o.noProxy {
			c.TrustProxy = true
		}
		if o.cfg != nil {
			o.cfg(c)
		}
	}
	pre := func(s *Server) {
		s.now = clock.now
		s.auth.WithClock(clock.now)
		if h, ok := any(s).(invAuthPasswordLimitsHook); ok {
			// perAcct must exceed perAddr+6: exhausting one address sends perAddr+6
			// failures and must stay under the account ceiling (ROUND5_PROPOSALS 3a).
			lim.perAddr, lim.perAcct, lim.perDev, lim.hooked = 4, 12, 3, true
			h.SetPasswordLimits(lim.perAddr, lim.perAcct, lim.perDev)
		}
		reqPerIP := 1000000
		if o.reqPerIP > 0 {
			reqPerIP = o.reqPerIP
		}
		s.SetRateLimits(reqPerIP, lim.perAcct)
		if o.rateMapCap > 0 {
			if h, ok := any(s).(invAuthRateMapCapHook); ok {
				h.SetRateLimiterMaxKeys(o.rateMapCap)
				lim.rateMapCap, lim.rateMapHooked = o.rateMapCap, true
			}
		}
	}
	r := invAuthNewRig(t, mut, pre)
	return &invAuthR4Env{invAuthRig: r, t: t, clock: clock, lim: lim}
}

// send is invAuthSend on this env.
func (e *invAuthR4Env) send(q invAuthReq) invAuthResp {
	e.t.Helper()
	return invAuthSend(e.t, e.invAuthRig, q)
}

// invAuthCookieHdr builds a raw Cookie header carrying several cookies.
func invAuthCookieHdr(cks ...*http.Cookie) string {
	var parts []string
	for _, c := range cks {
		if c != nil {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	return strings.Join(parts, "; ")
}

// invAuthR4Login performs a password login from client address ip (via the trusted
// loopback proxy's X-Forwarded-For; "" = loopback), optionally presenting a device
// cookie and asking the server to remember this device.
func (e *invAuthR4Env) login(ident, pw, ip string, dev *http.Cookie, remember bool) invAuthResp {
	e.t.Helper()
	body := map[string]any{"identifier": ident, "password": pw}
	if remember {
		body["remember_device"] = true
	}
	hdr := invAuthHdr("Origin", e.baseURL)
	if ip != "" {
		hdr.Add("X-Forwarded-For", ip)
	}
	return e.send(invAuthReq{method: "POST", path: "/api/v1/auth/login", jsonBody: body, header: hdr, cookie: dev})
}

// invAuthR4Cookie returns the named cookie a response set (nil if absent or a clearing cookie).
func invAuthR4Cookie(res invAuthResp, name string) *http.Cookie {
	for _, c := range res.cookies {
		if c.Name == name && c.Value != "" && c.MaxAge >= 0 {
			return c
		}
	}
	return nil
}

// invAuthR4Cleared reports whether the response clears the named cookie.
func invAuthR4Cleared(res invAuthResp, name string) bool {
	for _, c := range res.cookies {
		if c.Name != name {
			continue
		}
		if c.MaxAge < 0 || c.Value == "" || (!c.Expires.IsZero() && c.Expires.Before(time.Now())) {
			return true
		}
	}
	return false
}

// invAuthR4Token extracts a session token from a login/verify/accept response.
func invAuthR4Token(res invAuthResp) string {
	if tok, ok := res.body["token"].(string); ok && tok != "" {
		return tok
	}
	return invAuthSessionToken(res.body)
}

// rememberedLogin signs in with remember_device from ip and returns (session, device cookie).
func (e *invAuthR4Env) rememberedLogin(ident, pw, ip string) (string, *http.Cookie) {
	e.t.Helper()
	res := e.login(ident, pw, ip, nil, true)
	if res.code != 200 {
		e.t.Fatalf("remembered login %s from %s: %d %s", ident, ip, res.code, res.errText())
	}
	return invAuthR4Token(res), invAuthR4Cookie(res, invAuthDeviceCookieName)
}

// exhaustAddr fails password logins for ident from ip (no device) until the server
// answers 429, at most cap attempts, four at a time. It then checks that the correct
// password from ip (no device) is refused too, and reports whether both held.
func (e *invAuthR4Env) exhaustAddr(ident, pw, ip string, cap int) bool {
	e.t.Helper()
	if cap <= 0 {
		cap = e.lim.perAddr + 6
	}
	seen429 := false
	for sent := 0; sent < cap && !seen429; {
		n := min(4, cap-sent)
		var wg sync.WaitGroup
		var mu sync.Mutex
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				res := e.login(ident, fmt.Sprintf("wrong-guess-%s-%d", ip, sent+i), ip, nil, false)
				if res.code == 429 {
					mu.Lock()
					seen429 = true
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		sent += n
	}
	if !seen429 {
		return false
	}
	return e.login(ident, pw, ip, nil, false).code == 429
}

// deviceWorks tries the correct password from an exhausted address with dev.
// A valid trusted device for ident gets 200; anything else gets 429.
func (e *invAuthR4Env) deviceWorks(ident, pw, ip string, dev *http.Cookie) int {
	e.t.Helper()
	return e.login(ident, pw, ip, dev, false).code
}

// invAuthR4HashCandidates lists the encodings of "SHA-256 of the token" the spec allows:
// of the cookie string itself, or of the 32 raw bytes it encodes.
func invAuthR4HashCandidates(cookieVal string) []string {
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	out := []string{sum([]byte(cookieVal))}
	decs := []func(string) ([]byte, error){
		hex.DecodeString,
		base64.RawURLEncoding.DecodeString, base64.URLEncoding.DecodeString,
		base64.RawStdEncoding.DecodeString, base64.StdEncoding.DecodeString,
	}
	for _, d := range decs {
		if b, err := d(cookieVal); err == nil && len(b) >= 32 {
			out = append(out, sum(b))
		}
	}
	return out
}

// invAuthR4DecodedLen returns the longest raw length the cookie value decodes to.
func invAuthR4DecodedLen(cookieVal string) int {
	best := 0
	for _, d := range []func(string) ([]byte, error){hex.DecodeString, base64.RawURLEncoding.DecodeString, base64.URLEncoding.DecodeString, base64.RawStdEncoding.DecodeString, base64.StdEncoding.DecodeString} {
		if b, err := d(cookieVal); err == nil && len(b) > best {
			best = len(b)
		}
	}
	return best
}

// deviceLive reports whether trusted_devices holds an unexpired row for this cookie.
// err != nil means the table (SCHEMA §8 SM 2) is missing or unreadable.
func (e *invAuthR4Env) deviceLive(cookieVal string) (bool, error) {
	rows, err := e.db.Query(`SELECT token_hash, expires_utc FROM trusted_devices`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	cands := invAuthR4HashCandidates(cookieVal)
	now := e.clock.now()
	for rows.Next() {
		var h string
		var exp *string
		if err := rows.Scan(&h, &exp); err != nil {
			return false, err
		}
		match := false
		for _, c := range cands {
			if strings.EqualFold(h, c) {
				match = true
			}
		}
		if !match {
			continue
		}
		if exp == nil {
			return true, nil
		}
		ts, perr := time.Parse(time.RFC3339Nano, *exp)
		if perr != nil {
			return true, nil
		}
		return ts.After(now), nil
	}
	return false, rows.Err()
}

// liveDevices counts unexpired trusted_devices rows for userID.
func (e *invAuthR4Env) liveDevices(userID string) (int, error) {
	rows, err := e.db.Query(`SELECT expires_utc FROM trusted_devices WHERE user_id = ?`, userID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var exp *string
		if err := rows.Scan(&exp); err != nil {
			return 0, err
		}
		if exp == nil {
			n++
			continue
		}
		if ts, perr := time.Parse(time.RFC3339Nano, *exp); perr != nil || ts.After(e.clock.now()) {
			n++
		}
	}
	return n, rows.Err()
}

// invAuthR4DBHits returns "table.column" for every DB cell whose text contains needle.
func invAuthR4DBHits(t *testing.T, r *invAuthRig, needle string) []string {
	t.Helper()
	trows, err := r.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var tables []string
	for trows.Next() {
		var n string
		_ = trows.Scan(&n)
		tables = append(tables, n)
	}
	trows.Close()
	var hits []string
	for _, tb := range tables {
		rows, err := r.db.Query(`SELECT * FROM "` + tb + `"`)
		if err != nil {
			continue // virtual-table shadows etc.
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if rows.Scan(ptrs...) != nil {
				continue
			}
			for i, v := range vals {
				var s string
				switch x := v.(type) {
				case string:
					s = x
				case []byte:
					s = string(x)
				}
				if s != "" && strings.Contains(s, needle) {
					hits = append(hits, tb+"."+cols[i])
				}
			}
		}
		rows.Close()
	}
	return hits
}

// invAuthR4Nip98 signs a kind-27235 event at the env's clock. The payload tag is
// always present: sha256(body), sha256("") for a bodyless request, unless o.payload
// overrides it ("-" omits it).
func (e *invAuthR4Env) nip98(sk, method, path string, body []byte, o invAuthNip98Opts) *nostr.Event {
	e.t.Helper()
	if o.payload == "" {
		s := sha256.Sum256(body)
		o.payload = hex.EncodeToString(s[:])
	}
	if o.createdAt.IsZero() {
		o.createdAt = e.clock.now()
	}
	return invAuthNip98Event(e.t, sk, method, e.u(path), body, o)
}

func invAuthB64Event(ev *nostr.Event) string {
	b, _ := json.Marshal(ev)
	return base64.StdEncoding.EncodeToString(b)
}

// authNostr returns the value after "Authorization: Nostr " for a per-request
// NIP-98 step-up (payload tag always present).
func (e *invAuthR4Env) authNostr(sk, method, path string, body []byte) string {
	e.t.Helper()
	return invAuthB64Event(e.nip98(sk, method, path, body, invAuthNip98Opts{}))
}

// stepUpChallenge asks for a purpose "step_up" challenge as caller (a session token).
func (e *invAuthR4Env) stepUpChallenge(caller string) (string, invAuthResp) {
	e.t.Helper()
	res := e.send(invAuthReq{method: "POST", path: "/api/v1/auth/nostr/challenge", bearer: caller, jsonBody: map[string]any{"purpose": "step_up"}})
	ch, _ := res.body["challenge"].(string)
	return ch, res
}

// stepUpHeader builds the X-TimeStamp-Step-Up header value ("Nostr <base64 event>")
// for exactly this request: u, method, payload = sha256(body), challenge.
func (e *invAuthR4Env) stepUpHeader(sk, method, path string, body []byte, challenge string, o invAuthNip98Opts) string {
	e.t.Helper()
	o.challenge = challenge
	return "Nostr " + invAuthB64Event(e.nip98(sk, method, path, body, o))
}

// honestStepUp fetches a step_up challenge for caller and returns the header map for
// a request signed by sk.
func (e *invAuthR4Env) honestStepUp(caller, sk, method, path string, body []byte) http.Header {
	e.t.Helper()
	ch, res := e.stepUpChallenge(caller)
	if ch == "" {
		e.t.Errorf("[RULE-14] signed-in caller could not get a step_up challenge (SCHEMA §8 SM 3): %d %s", res.code, res.errText())
		ch = "no-step-up-challenge-issued"
	}
	return invAuthHdr("X-TimeStamp-Step-Up", e.stepUpHeader(sk, method, path, body, ch, invAuthNip98Opts{}))
}

// addKeyBody builds the POST /me/nostr-keys body for newSK using a fresh add_key
// challenge obtained by caller; extra fields are merged in.
func (e *invAuthR4Env) addKeyBody(caller, newSK string, extra map[string]any) []byte {
	e.t.Helper()
	res := e.send(invAuthReq{method: "POST", path: "/api/v1/auth/nostr/challenge", bearer: caller, jsonBody: map[string]any{"purpose": "add_key"}})
	ch, _ := res.body["challenge"].(string)
	if ch == "" {
		e.t.Fatalf("add_key challenge: %d %s", res.code, res.errText())
	}
	ev := invAuthNip98Event(e.t, newSK, "POST", e.u("/api/v1/me/nostr-keys"), nil, invAuthNip98Opts{challenge: ch, createdAt: e.clock.now()})
	body := map[string]any{"label": "r4 key", "event": ev}
	for k, v := range extra {
		body[k] = v
	}
	b, _ := json.Marshal(body)
	return b
}

// signIn signs in with sk through /auth/nostr/verify at the env clock, from client
// address ip ("" = loopback).
func (e *invAuthR4Env) signIn(sk, ip string) invAuthResp {
	e.t.Helper()
	hdr := invAuthHdr("Origin", e.baseURL)
	if ip != "" {
		hdr.Add("X-Forwarded-For", ip)
	}
	chRes := e.send(invAuthReq{method: "POST", path: "/api/v1/auth/nostr/challenge", jsonBody: map[string]any{"purpose": "sign_in"}, header: hdr})
	ch, _ := chRes.body["challenge"].(string)
	if ch == "" {
		return chRes
	}
	ev := invAuthNip98Event(e.t, sk, "POST", e.u("/api/v1/auth/nostr/verify"), nil, invAuthNip98Opts{challenge: ch, payload: "-", createdAt: e.clock.now()})
	return e.send(invAuthReq{method: "POST", path: "/api/v1/auth/nostr/verify", jsonBody: ev, header: hdr})
}

// exhaustAccount fails password logins for ident from many addresses (each under its
// own limit) until a fresh address with the correct password gets 429, i.e. the
// per-account ceiling is reached. Reports whether it was.
func (e *invAuthR4Env) exhaustAccount(ident, pw string) bool {
	e.t.Helper()
	cap := 2*e.lim.perAcct + 24
	for sent := 0; sent < cap; sent += 4 {
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				e.login(ident, fmt.Sprintf("acct-guess-%d", sent+i), fmt.Sprintf("203.0.113.%d", (sent+i)%24+1), nil, false)
			}(i)
		}
		wg.Wait()
		if sent >= e.lim.perAcct-4 {
			if e.login(ident, pw, fmt.Sprintf("192.0.2.%d", 100+sent%100), nil, false).code == 429 {
				return true
			}
		}
	}
	return false
}

// direct serves one request in-process with the given TCP peer address (no
// listener, no proxy headers). Used for high-volume floods.
func (e *invAuthR4Env) direct(method, path, remote, body string) int {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = remote
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, req)
	return w.Code
}

// newKey returns a fresh (secret, public) key pair.
func invAuthNewKey() (string, string) {
	sk := nostr.GeneratePrivateKey()
	pk, _ := nostr.GetPublicKey(sk)
	return sk, pk
}

// tokensFor counts auth_tokens rows for userID.
func invAuthTokensFor(t *testing.T, r *invAuthRig, userID string) int {
	t.Helper()
	return invAuthCount(t, r, `SELECT COUNT(*) FROM auth_tokens WHERE user_id = ?`, userID)
}
