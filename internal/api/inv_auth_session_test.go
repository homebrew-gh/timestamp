package api

// INVARIANTS.md 18: cookie-authenticated writes, login included, require a matching
// Origin and application/json. R1-#19 (sessions, logout, cookie, CSRF), R2-C3 (login CSRF).

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
)

func invAuthSessionCookie(t *testing.T, r *invAuthRig) *http.Cookie {
	t.Helper()
	res := invAuthLogin(t, r, invAuthAdminUser, invAuthAdminPass, invAuthHdr("Origin", r.baseURL))
	for _, c := range res.cookies {
		if c.Name == auth.SessionCookieName && c.Value != "" {
			return c
		}
	}
	t.Fatalf("login set no session cookie: %d %s", res.code, res.raw)
	return nil
}

func TestInvAuthCookieWritesRequireOriginAndJSON(t *testing.T) {
	r := invAuthNewRig(t, nil)
	ck := invAuthSessionCookie(t, r)
	same := r.baseURL
	writes := []struct {
		method, path string
		body         string
	}{
		{"POST", "/api/v1/auth/tokens", `{"kind":"api","label":"csrf","scopes":["read","write"]}`},
		{"POST", invAuthF + "/entries", `{"type":"text","visibility":"family","times":{"date_about":{"date_sort":"2026-12-03"}},"title":"csrf"}`},
		{"PUT", invAuthF + "/preferences", `{"theme":"csrf"}`},
		{"PATCH", "/api/v1/me/profile", `{"display_name":"csrf"}`},
		{"PATCH", "/api/v1/auth/tokens/nonexistent", `{"label":"csrf"}`},
		{"POST", invAuthF + "/invitations", `{"email":"csrf@x.example"}`},
	}
	bad := []struct {
		name, ct, origin string
	}{
		{"text/plain + evil origin", "text/plain", "https://evil.example"},
		{"json + evil origin", "application/json", "https://evil.example"},
		{"json + no origin", "application/json", ""},
		{"text/plain + same origin", "text/plain", same},
		{"form + same origin", "application/x-www-form-urlencoded", same},
		{"json + null origin", "application/json", "null"},
		{"json + same-host other scheme", "application/json", strings.Replace(same, "http://", "https://", 1)},
		{"json + same-host other port", "application/json", same + "1"},
	}
	for _, w := range writes {
		for _, b := range bad {
			var hdr http.Header
			if b.origin != "" {
				hdr = invAuthHdr("Origin", b.origin)
			}
			res := invAuthSend(t, r, invAuthReq{method: w.method, path: w.path, body: []byte(w.body), contentType: b.ct, cookie: ck, header: hdr})
			if res.code != http.StatusForbidden && res.code != http.StatusUnauthorized {
				t.Errorf("[R1-#19] cookie %s %s with %s was not refused: %d", w.method, w.path, b.name, res.code)
			}
		}
	}
	// Bodyless cookie DELETE from a foreign origin.
	res := invAuthSend(t, r, invAuthReq{method: "DELETE", path: "/api/v1/auth/tokens/nonexistent", cookie: ck, header: invAuthHdr("Origin", "https://evil.example")})
	if res.code != http.StatusForbidden {
		t.Errorf("[R1-#19] cross-origin bodyless cookie DELETE not refused: %d", res.code)
	}
	// Positive controls: the same writes from the app's own origin work.
	if res := invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/auth/tokens", body: []byte(writes[0].body),
		contentType: "application/json; charset=utf-8", cookie: ck, header: invAuthHdr("Origin", same)}); res.code != 201 {
		t.Errorf("[R1-#19] over-block: same-origin JSON cookie write refused: %d %s", res.code, res.errText())
	}
}

func TestInvAuthLoginAndSignInRejectCrossSite(t *testing.T) {
	r := invAuthNewRig(t, nil)
	login := []byte(`{"identifier":"` + invAuthAdminUser + `","password":"` + invAuthAdminPass + `"}`)
	cases := []struct {
		name string
		ct   string
		hdr  http.Header
	}{
		{"text/plain cross-site form", "text/plain", invAuthHdr("Origin", "https://evil.example")},
		{"json + evil origin", "application/json", invAuthHdr("Origin", "https://evil.example")},
		{"json + Sec-Fetch-Site cross-site", "application/json", invAuthHdr("Sec-Fetch-Site", "cross-site")},
		{"json + Sec-Fetch-Site same-site", "application/json", invAuthHdr("Sec-Fetch-Site", "same-site")},
		{"form-urlencoded, no origin", "application/x-www-form-urlencoded", nil},
		{"text/plain, no origin", "text/plain", nil},
	}
	for _, path := range []string{"/api/v1/auth/login", "/api/v1/auth/nostr/verify", "/api/v1/invitations/accept"} {
		for _, tc := range cases {
			res := invAuthSend(t, r, invAuthReq{method: "POST", path: path, body: login, contentType: tc.ct, header: tc.hdr})
			if res.code != http.StatusForbidden {
				t.Errorf("[R2-C3] %s with %s was not refused before processing: %d", path, tc.name, res.code)
			}
			if path == "/api/v1/auth/login" && res.header.Get("Set-Cookie") != "" {
				t.Errorf("[R2-C3] cross-site login (%s) set a session cookie", tc.name)
			}
		}
	}
	if res := invAuthLogin(t, r, invAuthAdminUser, invAuthAdminPass, invAuthHdr("Origin", r.baseURL, "Sec-Fetch-Site", "same-origin")); res.code != 200 {
		t.Errorf("[R2-C3] over-block: same-origin login refused: %d %s", res.code, res.errText())
	}
}

func TestInvAuthSessionCookieAttributes(t *testing.T) {
	r := invAuthNewRig(t, nil)
	ck := invAuthSessionCookie(t, r)
	if !ck.HttpOnly {
		t.Errorf("[R1-#19] session cookie is not HttpOnly")
	}
	if ck.SameSite != http.SameSiteLaxMode && ck.SameSite != http.SameSiteStrictMode {
		t.Errorf("[R1-#19] session cookie SameSite=%v, want Lax or Strict", ck.SameSite)
	}
	if ck.MaxAge <= 0 || time.Duration(ck.MaxAge)*time.Second > 31*24*time.Hour {
		t.Errorf("[R1-#19] session cookie Max-Age=%d, want a bounded positive lifetime", ck.MaxAge)
	}

	rs := invAuthNewRig(t, func(c *config.Config) { c.PublicURL = invAuthPublicURL })
	res := invAuthLogin(t, rs, invAuthAdminUser, invAuthAdminPass, invAuthHdr("Origin", invAuthPublicURL))
	found := false
	for _, c := range res.cookies {
		if c.Name == auth.SessionCookieName {
			found = true
			if !c.Secure {
				t.Errorf("[R1-#19] session cookie lacks Secure when the public URL is https")
			}
		}
	}
	if !found {
		t.Errorf("[R1-#19] https login set no session cookie: %d %s", res.code, res.errText())
	}
}

func TestInvAuthLogoutAndExpiry(t *testing.T) {
	t.Run("cookie_logout", func(t *testing.T) {
		r := invAuthNewRig(t, nil)
		ck := invAuthSessionCookie(t, r)
		// Cross-site logout must not work (logout CSRF).
		if res := invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/auth/logout", cookie: ck, header: invAuthHdr("Origin", "https://evil.example")}); res.code != http.StatusForbidden {
			t.Errorf("[R1-#19] cross-site cookie logout not refused: %d", res.code)
		}
		if res := invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/auth/logout", cookie: ck, header: invAuthHdr("Origin", r.baseURL)}); res.code >= 300 {
			t.Fatalf("[R1-#19] same-origin logout failed: %d %s", res.code, res.errText())
		}
		if res := invAuthSend(t, r, invAuthReq{method: "GET", path: "/api/v1/me/profile", cookie: ck}); res.code != 401 {
			t.Errorf("[R1-#19] session cookie still valid after logout: %d", res.code)
		}
	})
	t.Run("bearer_logout", func(t *testing.T) {
		r := invAuthNewRig(t, nil)
		if c, _ := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/logout", r.admin, nil); c >= 300 {
			t.Fatalf("logout: %d", c)
		}
		if c := invAuthStatus(t, r, r.admin); c != 401 {
			t.Errorf("[R1-#19] bearer session still valid after logout: %d", c)
		}
	})
	t.Run("session_expiry", func(t *testing.T) {
		clock := invAuthNewClock(time.Now().UTC())
		r := invAuthNewRig(t, nil, func(s *Server) { s.auth.WithClock(clock.now) })
		if c := invAuthStatus(t, r, r.admin); c != 200 {
			t.Fatalf("fresh session: %d", c)
		}
		clock.add(auth.SessionTTL + time.Hour)
		if c := invAuthStatus(t, r, r.admin); c != 401 {
			t.Errorf("[R1-#19] session still valid after its TTL: %d", c)
		}
		// Sessions with a NULL expiry (pre-upgrade rows) must not live forever (R2-C10).
		clock.set(time.Now().UTC())
		lr := invAuthLogin(t, r, invAuthAdminUser, invAuthAdminPass, nil)
		tok, _ := lr.body["token"].(string)
		if _, err := r.db.Exec(`UPDATE auth_tokens SET expires_utc = NULL WHERE token_hash = ?`, auth.HashToken(tok)); err != nil {
			t.Fatal(err)
		}
		if c := invAuthStatus(t, r, tok); c != 401 {
			t.Errorf("[R2-C10] a session row with NULL expiry authenticates: %d", c)
		}
	})
	t.Run("token_ttl", func(t *testing.T) {
		clock := invAuthNewClock(time.Now().UTC())
		r := invAuthNewRig(t, nil, func(s *Server) { s.auth.WithClock(clock.now) })
		tok := invAuthMint(t, r, r.admin, map[string]any{"kind": "api", "label": "short", "scopes": []string{"read"}, "ttl_seconds": 60})
		if c := invAuthStatus(t, r, tok); c != 200 {
			t.Fatalf("fresh token: %d", c)
		}
		clock.add(2 * time.Minute)
		if c := invAuthStatus(t, r, tok); c != 401 {
			t.Errorf("[R1-#19] token valid past ttl_seconds: %d", c)
		}
	})
}

// TestInvAuthCookieCSRFChallengeMailAndAuthzFallback verifies Rule 18 and
// consistent Authorization header parsing (no silent fallback to cookies).
func TestInvAuthCookieCSRFChallengeMailAndAuthzFallback(t *testing.T) {
	r := invAuthNewRig(t, nil)
	ck := invAuthSessionCookie(t, r)

	for _, purpose := range []string{"add_key", "step_up"} {
		// Cookie challenge write without Origin -> 403.
		res := invAuthSend(t, r, invAuthReq{
			method:   "POST",
			path:     "/api/v1/auth/nostr/challenge",
			cookie:   ck,
			jsonBody: map[string]any{"purpose": purpose},
		})
		if res.code != 403 {
			t.Errorf("[RULE-18] cookie challenge (%s) without Origin -> %d %s, want 403", purpose, res.code, res.raw)
		}
		// With matching Origin + application/json -> 200.
		res = invAuthSend(t, r, invAuthReq{
			method:   "POST",
			path:     "/api/v1/auth/nostr/challenge",
			cookie:   ck,
			header:   invAuthHdr("Origin", r.baseURL),
			jsonBody: map[string]any{"purpose": purpose},
		})
		if res.code != 200 {
			t.Errorf("cookie challenge (%s) with Origin -> %d %s, want 200", purpose, res.code, res.raw)
		}
	}

	mailRoutes := []struct {
		path string
		body map[string]any
	}{
		{"/api/v1/auth/password-reset", map[string]any{"email": "nobody@example.com"}},
		{"/api/v1/auth/password-reset/confirm", map[string]any{"token": "invalid", "new_password": "new-password-12345"}},
		{"/api/v1/auth/email-verify/confirm", map[string]any{"token": "invalid"}},
	}
	for _, mr := range mailRoutes {
		res := invAuthSend(t, r, invAuthReq{
			method:   "POST",
			path:     mr.path,
			cookie:   ck,
			jsonBody: mr.body,
		})
		if res.code != 403 {
			t.Errorf("[RULE-18] cookie POST %s without Origin -> %d %s, want 403", mr.path, res.code, res.raw)
		}
	}

	// Non-Bearer/non-Nostr Authorization must NOT fall back to session cookie.
	res := invAuthSend(t, r, invAuthReq{
		method: "GET",
		path:   "/api/v1/me/profile",
		cookie: ck,
		header: invAuthHdr("Authorization", "Basic dGVzdDp0ZXN0"),
	})
	if res.code != 401 {
		t.Errorf("GET /api/v1/me/profile with Basic auth + session cookie -> %d %s, want 401", res.code, res.raw)
	}
	res = invAuthSend(t, r, invAuthReq{
		method: "POST",
		path:   "/api/v1/auth/logout",
		cookie: ck,
		header: invAuthHdr("Authorization", "Basic dGVzdDp0ZXN0"),
	})
	if res.code != 401 {
		t.Errorf("POST /api/v1/auth/logout with Basic auth + session cookie -> %d %s, want 401", res.code, res.raw)
	}
}
