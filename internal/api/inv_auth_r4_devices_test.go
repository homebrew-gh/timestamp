package api

// Round-4 trusted-device invariants. INVARIANTS.md rules 15 and 17; SCHEMA.md §8,
// Security mechanisms 2 (trusted devices) and 1 (per-device bucket).
// Findings: R4-A4 (fixed bearer cookie), R4-A6 (device blocked by neighbours); the
// rest of the mechanism is [RULE-17].
//
// How the tests tell whether a device token is valid ("the oracle"): a valid trusted
// device's password attempt is counted in its own bucket, so from an address whose
// failure bucket is exhausted, the correct password WITH a valid device gets 200 and
// without one (or with a revoked, expired or foreign one) gets 429. Where that would
// be costly the tests read trusted_devices (whose shape SCHEMA §8 SM 2 fixes) instead.

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/config"
)

// invAuthR4RequireDevice fails the test (with finding) when a remembered login set no device cookie.
func invAuthR4RequireDevice(t *testing.T, finding string, d *http.Cookie) bool {
	t.Helper()
	if d == nil {
		t.Errorf("[%s] a password login with remember_device=true set no %s cookie (SCHEMA §8 SM 2)", finding, invAuthDeviceCookieName)
		return false
	}
	return true
}

func (e *invAuthR4Env) mustLive(finding, what, cookieVal string, want bool) {
	e.t.Helper()
	live, err := e.deviceLive(cookieVal)
	if err != nil {
		e.t.Errorf("[%s] %s: trusted_devices can't be read (SCHEMA §8 SM 2 table): %v", finding, what, err)
		return
	}
	if live != want {
		e.t.Errorf("[%s] %s: device live=%v, want %v", finding, what, live, want)
	}
}

// TestInvAuthR4DeviceTokenIsRandomAndHashed: R4-A4. The device token is 32 random
// bytes per device (two sign-ins of one user on two clients differ), it isn't derived
// from the user id, only its SHA-256 is stored, it is issued only when asked for, and
// the cookie is HttpOnly, SameSite=Strict, Path=/api/v1/auth, Secure on https.
func TestInvAuthR4DeviceTokenIsRandomAndHashed(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	_, d1 := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.1")
	_, d2 := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.2")
	if !invAuthR4RequireDevice(t, "R4-A4", d1) || !invAuthR4RequireDevice(t, "R4-A4", d2) {
		return
	}
	if d1.Value == d2.Value {
		t.Errorf("[R4-A4] two sign-ins of the same user on two clients got the same device token; it must be random per device")
	}
	for _, d := range []*http.Cookie{d1, d2} {
		if strings.Contains(d.Value, e.adminID) || strings.Contains(d.Value, invAuthAdminUser) {
			t.Errorf("[R4-A4] device token %q embeds the user's identity; it must be 32 random bytes", d.Value)
		}
		if n := invAuthR4DecodedLen(d.Value); n < 32 {
			t.Errorf("[R4-A4] device token %q decodes to %d bytes; want 32 random bytes", d.Value, n)
		}
		if !d.HttpOnly || d.SameSite != http.SameSiteStrictMode || d.Path != "/api/v1/auth" {
			t.Errorf("[RULE-17] device cookie attributes HttpOnly=%v SameSite=%v Path=%q; want HttpOnly, SameSite=Strict, Path=/api/v1/auth", d.HttpOnly, d.SameSite, d.Path)
		}
		e.mustLive("R4-A4", "freshly issued device", d.Value, true)
		if hits := invAuthR4DBHits(t, e.invAuthRig, d.Value); len(hits) > 0 {
			t.Errorf("[R4-A4] the raw device token is stored in the database (%v); only its SHA-256 may be", hits)
		}
	}
	if res := e.login(invAuthAdminUser, invAuthAdminPass, "192.0.2.3", nil, false); invAuthR4Cookie(res, invAuthDeviceCookieName) != nil {
		t.Errorf("[RULE-17] a login that did not ask to remember the device got a device cookie; devices are issued only when the client asks")
	}

	hs := invAuthR4NewEnv(t, invAuthR4Opts{cfg: func(c *config.Config) { c.PublicURL = invAuthPublicURL }})
	res := hs.send(invAuthReq{method: "POST", path: "/api/v1/auth/login", jsonBody: map[string]any{"identifier": invAuthAdminUser, "password": invAuthAdminPass, "remember_device": true},
		header: invAuthHdr("Origin", invAuthPublicURL)})
	if d := invAuthR4Cookie(res, invAuthDeviceCookieName); d == nil || !d.Secure {
		t.Errorf("[RULE-17] device cookie missing or not Secure when the public URL is https (login %d)", res.code)
	}
}

// TestInvAuthR4DeviceExpiresServerSide: R4-A4. A device expires 180 days after its
// last use, enforced by the server whatever the cookie says; using it slides the window.
func TestInvAuthR4DeviceExpiresServerSide(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	_, d1 := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.1")
	_, d2 := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.2")
	if !invAuthR4RequireDevice(t, "R4-A4", d1) || !invAuthR4RequireDevice(t, "R4-A4", d2) {
		return
	}
	e.clock.add(invAuthSpecDeviceLife - 24*time.Hour)
	if !e.exhaustAddr(invAuthAdminUser, invAuthAdminPass, "198.51.100.1", 0) {
		t.Fatalf("[RULE-17] precondition: %d failures from one address never produced 429 (per-address bucket, SCHEMA §8 SM 1: %d per 15 minutes)", e.lim.perAddr+6, e.lim.perAddr)
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, "198.51.100.1", d2); c != 200 {
		t.Errorf("[R4-A4] a device used 179 days ago is not honoured: correct password from an exhausted address -> %d (want 200)", c)
	}
	e.clock.add(2 * 24 * time.Hour) // d1: last used 181 days ago; d2: 2 days ago
	if !e.exhaustAddr(invAuthAdminUser, invAuthAdminPass, "198.51.100.2", 0) {
		t.Fatalf("[RULE-17] precondition: second address never produced 429")
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, "198.51.100.2", d1); c != 429 {
		t.Errorf("[R4-A4] a device last used 181 days ago still lifts the limits (%d); it must expire server-side 180 days after last use", c)
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, "198.51.100.2", d2); c != 200 {
		t.Errorf("[R4-A4] over-block: a device used 2 days ago stopped working (%d); expiry slides with use", c)
	}
	e.mustLive("R4-A4", "device unused for 181 days", d1.Value, false)
}

// invAuthR4ListDevices returns the items of GET /me/devices (array or {"devices": [...]}).
func invAuthR4ListDevices(res invAuthResp) []map[string]any {
	var arr []map[string]any
	if json.Unmarshal([]byte(res.raw), &arr) == nil {
		return arr
	}
	var obj struct {
		Devices []map[string]any `json:"devices"`
	}
	_ = json.Unmarshal([]byte(res.raw), &obj)
	return obj.Devices
}

// TestInvAuthR4DeviceCapIsTen: R4-A4. At most 10 devices per user; issuing an
// eleventh removes the least recently used.
func TestInvAuthR4DeviceCapIsTen(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	var devs []*http.Cookie
	for i := 0; i <= invAuthSpecDeviceMax; i++ {
		_, d := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2."+strconv.Itoa(10+i))
		if !invAuthR4RequireDevice(t, "R4-A4", d) {
			return
		}
		devs = append(devs, d)
		e.clock.add(time.Minute)
	}
	if n, err := e.liveDevices(e.adminID); err != nil || n != invAuthSpecDeviceMax {
		t.Errorf("[R4-A4] after %d remembered sign-ins sam has %d live devices (err=%v); the cap is %d", invAuthSpecDeviceMax+1, n, err, invAuthSpecDeviceMax)
	}
	e.mustLive("R4-A4", "least recently used of 11 devices", devs[0].Value, false)
	e.mustLive("R4-A4", "second-oldest of 11 devices", devs[1].Value, true)
	e.mustLive("R4-A4", "newest device", devs[invAuthSpecDeviceMax].Value, true)
	if !e.exhaustAddr(invAuthAdminUser, invAuthAdminPass, "198.51.100.1", 0) {
		t.Fatalf("[RULE-17] precondition: one address never produced 429")
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, "198.51.100.1", devs[0]); c != 429 {
		t.Errorf("[R4-A4] the evicted 11th-oldest device still lifts the limits (%d)", c)
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, "198.51.100.1", devs[1]); c != 200 {
		t.Errorf("[R4-A4] over-block: a device inside the cap of 10 is not honoured (%d)", c)
	}
	res := e.send(invAuthReq{method: "GET", path: "/api/v1/me/devices", bearer: e.admin})
	if list := invAuthR4ListDevices(res); res.code != 200 || len(list) != invAuthSpecDeviceMax {
		t.Errorf("[RULE-17] GET /me/devices -> %d with %d devices; want 200 with %d", res.code, len(list), invAuthSpecDeviceMax)
	}
}

// TestInvAuthR4DeviceRevocation: R4-A4 / rule 15. Logout revokes that device only.
// Every credential change revokes all the user's devices except the one making the
// change (the device issued with the acting session); admin reset and reclaim revoke
// all of the target's devices.
func TestInvAuthR4DeviceRevocation(t *testing.T) {
	t.Parallel()
	// setup: three remembered devices for sam; returns the first one's session and the devices.
	setup := func(t *testing.T) (*invAuthR4Env, string, []*http.Cookie) {
		e := invAuthR4NewEnv(t, invAuthR4Opts{})
		var sess string
		var devs []*http.Cookie
		for i := 0; i < 3; i++ {
			s, d := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2."+strconv.Itoa(20+i))
			if !invAuthR4RequireDevice(t, "R4-A4", d) {
				t.FailNow()
			}
			if i == 0 {
				sess = s
			}
			devs = append(devs, d)
		}
		return e, sess, devs
	}
	// act sends a credential change as the session of devs[0], also presenting its device cookie.
	act := func(e *invAuthR4Env, sess string, dev *http.Cookie, q invAuthReq) invAuthResp {
		q.bearer = sess
		q.header = invAuthHdr("Cookie", invAuthCookieHdr(dev))
		return e.send(q)
	}
	keepsCurrent := func(t *testing.T, e *invAuthR4Env, change string, devs []*http.Cookie) {
		t.Helper()
		e.mustLive("R4-A4", change+": the device making the change", devs[0].Value, true)
		e.mustLive("R4-A4", change+": another device", devs[1].Value, false)
		e.mustLive("R4-A4", change+": a third device", devs[2].Value, false)
	}

	t.Run("logout_revokes_that_device", func(t *testing.T) {
		t.Parallel()
		e, sess, devs := setup(t)
		res := e.send(invAuthReq{method: "POST", path: "/api/v1/auth/logout",
			header: invAuthHdr("Origin", e.baseURL, "Cookie", invAuthSessionCookieName+"="+sess+"; "+invAuthCookieHdr(devs[0]))})
		if res.code >= 300 {
			t.Fatalf("logout: %d %s", res.code, res.errText())
		}
		if !invAuthR4Cleared(res, invAuthDeviceCookieName) {
			t.Errorf("[R4-A4] logout did not clear the device cookie")
		}
		e.mustLive("R4-A4", "logout: the logged-out device", devs[0].Value, false)
		e.mustLive("R4-A4", "logout: another device", devs[1].Value, true)
		if !e.exhaustAddr(invAuthAdminUser, invAuthAdminPass, "198.51.100.1", 0) {
			t.Fatalf("[RULE-17] precondition: one address never produced 429")
		}
		if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, "198.51.100.1", devs[0]); c != 429 {
			t.Errorf("[R4-A4] the device of a logged-out session still lifts the limits (%d)", c)
		}
		if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, "198.51.100.1", devs[1]); c != 200 {
			t.Errorf("[R4-A4] over-block: logout revoked another device too (%d)", c)
		}
	})

	t.Run("password_change", func(t *testing.T) {
		t.Parallel()
		e, sess, devs := setup(t)
		const np = "brand-new-pass-9"
		if res := act(e, sess, devs[0], invAuthReq{method: "PATCH", path: "/api/v1/me/profile", jsonBody: map[string]any{"password": np, "current_password": invAuthAdminPass}}); res.code != 200 {
			t.Fatalf("password change: %d %s", res.code, res.errText())
		}
		keepsCurrent(t, e, "password change", devs)
		if !e.exhaustAddr(invAuthAdminUser, np, "198.51.100.1", 0) {
			t.Fatalf("[RULE-17] precondition: one address never produced 429")
		}
		if c := e.deviceWorks(invAuthAdminUser, np, "198.51.100.1", devs[1]); c != 429 {
			t.Errorf("[R4-A4] a device from before a password change still lifts the limits (%d) (the X3 repro)", c)
		}
		if c := e.deviceWorks(invAuthAdminUser, np, "198.51.100.1", devs[0]); c != 200 {
			t.Errorf("[R4-A4] over-block: the device that made the password change was revoked (%d)", c)
		}
	})

	t.Run("password_removed", func(t *testing.T) {
		t.Parallel()
		e, sess, devs := setup(t)
		if res := act(e, sess, devs[0], invAuthReq{method: "PATCH", path: "/api/v1/me/profile", jsonBody: map[string]any{"remove_password": true, "current_password": invAuthAdminPass}}); res.code != 200 {
			t.Fatalf("remove password: %d %s", res.code, res.errText())
		}
		e.mustLive("R4-A4", "password removed: another device", devs[1].Value, false)
	})

	t.Run("key_added", func(t *testing.T) {
		t.Parallel()
		e, sess, devs := setup(t)
		sk, _ := invAuthNewKey()
		if res := act(e, sess, devs[0], invAuthReq{method: "POST", path: "/api/v1/me/nostr-keys", body: e.addKeyBody(sess, sk, map[string]any{"current_password": invAuthAdminPass})}); res.code != 201 {
			t.Fatalf("add key: %d %s", res.code, res.errText())
		}
		keepsCurrent(t, e, "key added", devs)
	})

	t.Run("key_removed", func(t *testing.T) {
		t.Parallel()
		e, sess, devs := setup(t)
		_, pk := invAuthNewKey()
		invAuthAttachKeyDirect(t, e.invAuthRig, e.adminID, pk)
		if res := act(e, sess, devs[0], invAuthReq{method: "DELETE", path: "/api/v1/me/nostr-keys/" + pk, jsonBody: map[string]any{"current_password": invAuthAdminPass}}); res.code >= 300 {
			t.Fatalf("remove key: %d %s", res.code, res.errText())
		}
		keepsCurrent(t, e, "key removed", devs)
	})

	t.Run("email_cleared", func(t *testing.T) {
		t.Parallel()
		e, sess, devs := setup(t)
		if res := act(e, sess, devs[0], invAuthReq{method: "PATCH", path: "/api/v1/me/profile", jsonBody: map[string]any{"email": "", "current_password": invAuthAdminPass}}); res.code != 200 {
			t.Fatalf("clear email: %d %s", res.code, res.errText())
		}
		keepsCurrent(t, e, "email cleared", devs)
	})

	t.Run("admin_reset", func(t *testing.T) {
		t.Parallel()
		e := invAuthR4NewEnv(t, invAuthR4Opts{})
		invAuthEmailMember(t, e.invAuthRig, "family", "bob", "bob@example.com", "bob-password-1")
		bobID := invAuthUserID(t, e.invAuthRig, "bob")
		_, b1 := e.rememberedLogin("bob", "bob-password-1", "192.0.2.31")
		_, b2 := e.rememberedLogin("bob", "bob-password-1", "192.0.2.32")
		if !invAuthR4RequireDevice(t, "R4-A4", b1) || !invAuthR4RequireDevice(t, "R4-A4", b2) {
			return
		}
		if res := e.send(invAuthReq{method: "POST", path: "/api/v1/admin/users/" + bobID + "/reset-password", bearer: e.admin,
			jsonBody: map[string]any{"password": "reset-by-admin-1", "current_password": invAuthAdminPass}}); res.code != 200 {
			t.Fatalf("admin reset: %d %s", res.code, res.errText())
		}
		e.mustLive("R4-A4", "admin reset: bob's device", b1.Value, false)
		e.mustLive("R4-A4", "admin reset: bob's other device", b2.Value, false)
		if !e.exhaustAddr("bob", "reset-by-admin-1", "198.51.100.1", 0) {
			t.Fatalf("[RULE-17] precondition: one address never produced 429")
		}
		if c := e.deviceWorks("bob", "reset-by-admin-1", "198.51.100.1", b1); c != 429 {
			t.Errorf("[R4-A4] a device from before an admin reset still lifts the limits (%d)", c)
		}
	})

	t.Run("reclaim", func(t *testing.T) {
		t.Parallel()
		e, _, devs := setup(t)
		if _, err := e.svc.ReclaimUser(t.Context(), invAuthAdminUser, "reclaimed-pass-1", "", false, false); err != nil {
			t.Fatalf("reclaim: %v", err)
		}
		for i, d := range devs {
			e.mustLive("R4-A4", "reclaim: device "+strconv.Itoa(i), d.Value, false)
		}
	})
}

// TestInvAuthR4DeviceNeverAuthenticatesAlone: R4-A4 / rule 17. A device cookie on its
// own (no session, no token) is refused with 401 on every gated route, and it is never
// accepted as a session or bearer token either.
func TestInvAuthR4DeviceNeverAuthenticatesAlone(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	_, d := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.1")
	if !invAuthR4RequireDevice(t, "R4-A4", d) {
		return
	}
	fx := invAuthSeed(t, e.invAuthRig, "dev")
	executed, expected := 0, 0
	for _, row := range invAuthRouteTable {
		if row.class == invAuthClassPublic || row.class == invAuthClassLogout {
			continue
		}
		expected++
		method := strings.Fields(row.pattern)[0]
		path, body := row.build(fx)
		if row.class == invAuthClassReader {
			noFollow := *e.c
			noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			req, err := http.NewRequest(method, e.ts.URL+path, nil)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			req.Header.Add("Origin", e.baseURL)
			req.Header.Add("Cookie", invAuthCookieHdr(d))
			resp, err := noFollow.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			_ = resp.Body.Close()
			executed++
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
				t.Errorf("[R4-A4] %s %s (%s) with only a device cookie -> %d Location=%q; want 303 Location=/ (device token never authenticates)", method, path, row.name, resp.StatusCode, resp.Header.Get("Location"))
			}
			continue
		}
		res := e.send(invAuthReq{method: method, path: path, jsonBody: body, header: invAuthHdr("Origin", e.baseURL, "Cookie", invAuthCookieHdr(d))})
		executed++
		if res.code != 401 {
			t.Errorf("[R4-A4] %s %s (%s) with only a device cookie -> %d; a device token never authenticates by itself (want 401)", method, path, row.name, res.code)
		}
	}
	if executed != expected || expected == 0 {
		t.Errorf("[RULE-23] device-only sweep executed %d of %d routes", executed, expected)
	}
	if c := invAuthStatus(t, e.invAuthRig, d.Value); c != 401 {
		t.Errorf("[R4-A4] the device token works as a Bearer token: %d", c)
	}
	if res := e.send(invAuthReq{method: "GET", path: "/api/v1/me/profile", header: invAuthHdr("Cookie", invAuthSessionCookieName+"="+d.Value)}); res.code != 401 {
		t.Errorf("[R4-A4] the device token works as a session cookie: %d", res.code)
	}
}

// TestInvAuthR4DeviceOnlyForItsOwnAccount: R4-A4 / rule 17. Sam's device token gives
// bob's password attempts no exemption.
func TestInvAuthR4DeviceOnlyForItsOwnAccount(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	invAuthEmailMember(t, e.invAuthRig, "family", "bob", "bob@example.com", "bob-password-1")
	_, dS := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.1")
	_, dB := e.rememberedLogin("bob", "bob-password-1", "192.0.2.2")
	if !invAuthR4RequireDevice(t, "R4-A4", dS) || !invAuthR4RequireDevice(t, "R4-A4", dB) {
		return
	}
	if !e.exhaustAddr("bob", "bob-password-1", "198.51.100.1", 0) {
		t.Fatalf("[RULE-17] precondition: one address never produced 429")
	}
	if c := e.deviceWorks("bob", "bob-password-1", "198.51.100.1", dS); c != 429 {
		t.Errorf("[R4-A4] sam's device token lifted the limits for bob's password (%d); a device is valid only for its own account", c)
	}
	if c := e.deviceWorks("bob", "bob-password-1", "198.51.100.1", dB); c != 200 {
		t.Errorf("[R4-A6] over-block: bob's own valid device is blocked from an exhausted address (%d)", c)
	}
}

// TestInvAuthR4DeviceOwnFailureLimit: rule 17. A device has its own small failure
// limit (default 5 per 15 minutes); after it the device token is revoked. Its failures
// count in its own bucket, not the address's.
func TestInvAuthR4DeviceOwnFailureLimit(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	_, d1 := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.1")
	_, d2 := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.2")
	if !invAuthR4RequireDevice(t, "RULE-17", d1) || !invAuthR4RequireDevice(t, "RULE-17", d2) {
		return
	}
	const x = "198.51.100.7"
	for i := 0; i <= e.lim.perDev; i++ { // perDev failures, then one more attempt
		if res := e.login(invAuthAdminUser, "device-wrong-"+strconv.Itoa(i), x, d1, false); res.code != 401 && res.code != 429 {
			t.Errorf("[RULE-17] wrong password with a device -> %d", res.code)
		}
	}
	e.mustLive("RULE-17", "device after its own failure limit", d1.Value, false)
	// The device's failures were not counted against the address: the address still has
	// perAddr-1 failures' room (one attempt above may have counted after revocation).
	for i := 0; i < e.lim.perAddr-2; i++ {
		if res := e.login(invAuthAdminUser, "addr-wrong-"+strconv.Itoa(i), x, nil, false); res.code == 429 {
			t.Errorf("[RULE-17] the address was limited after %d of its own failures; a valid device's failures must count in the device's bucket, not the address's", i+1)
			break
		}
	}
	if !e.exhaustAddr(invAuthAdminUser, invAuthAdminPass, "198.51.100.8", 0) {
		t.Fatalf("[RULE-17] precondition: one address never produced 429")
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, "198.51.100.8", d1); c != 429 {
		t.Errorf("[RULE-17] a device past its own failure limit still lifts the limits (%d); it must be revoked", c)
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, "198.51.100.8", d2); c != 200 {
		t.Errorf("[RULE-17] over-block: another device of the same user stopped working (%d)", c)
	}
}

// TestInvAuthR4ValidDeviceNotBlockedByNeighbours: R4-A6. Someone else's failures,
// even from the same /64 or the same address, and even past the account ceiling,
// never block the owner signing in with a valid trusted device or a Nostr signature.
func TestInvAuthR4ValidDeviceNotBlockedByNeighbours(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	const owner, attacker = "2001:db8:1:1::10", "2001:db8:1:1::666"
	_, d := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, owner)
	if !invAuthR4RequireDevice(t, "R4-A6", d) {
		return
	}
	if !e.exhaustAddr(invAuthAdminUser, invAuthAdminPass, attacker, 0) {
		t.Fatalf("[RULE-17] precondition: the attacker's address never produced 429")
	}
	if c := e.login(invAuthAdminUser, invAuthAdminPass, owner, nil, false).code; c != 429 {
		t.Errorf("[RULE-17] the owner's /64 neighbour exhausted the /64 but the owner's no-device login still got %d (IPv6 must be grouped by /64)", c)
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, owner, d); c != 200 {
		t.Errorf("[R4-A6] the owner's valid device is blocked by a neighbour's failures on the same /64 (%d)", c)
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, attacker, d); c != 200 {
		t.Errorf("[R4-A6] the owner's valid device is blocked from the attacker's own address (%d)", c)
	}
	if !e.exhaustAccount(invAuthAdminUser, invAuthAdminPass) {
		t.Errorf("[RULE-17] precondition: no per-account ceiling after %d failures from many addresses", 2*e.lim.perAcct+24)
	}
	if c := e.deviceWorks(invAuthAdminUser, invAuthAdminPass, owner, d); c != 200 {
		t.Errorf("[R4-A6] the owner's valid device is blocked once attackers reach the account ceiling (%d)", c)
	}
	if vr := e.signIn(e.skA, attacker); vr.code != 200 || invAuthSessionToken(vr.body) == "" {
		t.Errorf("[R4-A6] the owner's Nostr sign-in from the attacker's address is blocked by password failures: %d %s", vr.code, vr.errText())
	}
}

// TestInvAuthR4DevicesRoutes: rule 17 / SCHEMA §8 SM 2. GET/DELETE /me/devices list
// and revoke the caller's own devices, never show a token or hash, and are human-only.
func TestInvAuthR4DevicesRoutes(t *testing.T) {
	t.Parallel()
	e := invAuthR4NewEnv(t, invAuthR4Opts{})
	bob := invAuthEmailMember(t, e.invAuthRig, "family", "bob", "bob@example.com", "bob-password-1")
	_, d1 := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.1")
	_, d2 := e.rememberedLogin(invAuthAdminUser, invAuthAdminPass, "192.0.2.2")
	e.rememberedLogin("bob", "bob-password-1", "192.0.2.3")
	if !invAuthR4RequireDevice(t, "RULE-17", d1) || !invAuthR4RequireDevice(t, "RULE-17", d2) {
		return
	}
	res := e.send(invAuthReq{method: "GET", path: "/api/v1/me/devices", bearer: e.admin})
	list := invAuthR4ListDevices(res)
	if res.code != 200 || len(list) != 2 {
		t.Fatalf("[RULE-17] GET /me/devices -> %d with %d devices; want 200 listing sam's 2 devices only (%s)", res.code, len(list), res.raw)
	}
	for _, d := range []*http.Cookie{d1, d2} {
		for _, needle := range append([]string{d.Value}, invAuthR4HashCandidates(d.Value)...) {
			if strings.Contains(strings.ToLower(res.raw), strings.ToLower(needle)) {
				t.Errorf("[RULE-17] GET /me/devices reveals a device token or its hash")
			}
		}
	}
	// Find d1's id.
	var d1ID string
	for _, h := range invAuthR4HashCandidates(d1.Value) {
		_ = e.db.QueryRow(`SELECT id FROM trusted_devices WHERE token_hash = ?`, h).Scan(&d1ID)
		if d1ID != "" {
			break
		}
	}
	if d1ID == "" {
		d1ID, _ = list[0]["id"].(string)
	}
	path := "/api/v1/me/devices/" + d1ID
	if r := e.send(invAuthReq{method: "DELETE", path: path, bearer: bob}); r.code != 404 {
		t.Errorf("[RULE-17] bob revoking sam's device -> %d; another person's device is hidden (want 404)", r.code)
	}
	tok := invAuthMint(t, e.invAuthRig, e.admin, map[string]any{"kind": "api", "label": "full", "scopes": []string{"read", "write", "draft"}, "allowed_visibilities": []string{"private", "family", "after_death", "public"}})
	if r := e.send(invAuthReq{method: "GET", path: "/api/v1/me/devices", bearer: tok}); r.code != 401 && r.code != 403 {
		t.Errorf("[R1-#1] an API token listed devices: %d", r.code)
	}
	if r := e.send(invAuthReq{method: "DELETE", path: path, bearer: tok}); r.code != 401 && r.code != 403 {
		t.Errorf("[R1-#1] an API token revoked a device: %d", r.code)
	}
	e.mustLive("RULE-17", "after refused revocations", d1.Value, true)
	if r := e.send(invAuthReq{method: "GET", path: "/api/v1/me/devices", nostrAuth: e.authNostr(e.skA, "GET", "/api/v1/me/devices", nil)}); r.code != 200 {
		t.Errorf("[RULE-17] over-block: per-request NIP-98 can't list devices: %d", r.code)
	}
	if r := e.send(invAuthReq{method: "DELETE", path: path, bearer: e.admin}); r.code < 200 || r.code >= 300 {
		t.Errorf("[RULE-17] sam can't revoke his own device: %d %s", r.code, r.errText())
	}
	e.mustLive("RULE-17", "after DELETE /me/devices/{id}", d1.Value, false)
	e.mustLive("RULE-17", "the other device after revoking one", d2.Value, true)
}
