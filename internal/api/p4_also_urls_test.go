package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/config"
)

func TestP4AlsoURLsAcceptedForCSRFAndNIP98(t *testing.T) {
	const (
		primary = "https://diary.example"
		alsoLAN = "https://timestamp.local"
		alsoTor = "http://abc123.onion"
	)

	r := invAuthNewRig(t, func(c *config.Config) {
		c.PublicURL = primary
		c.AlsoURLs = []string{alsoLAN + "/", alsoTor}
		c.TrustProxy = true
	})

	// 1. NIP-98 sign-in accepts PublicURL and each AlsoURLs entry, even with spoofed Host/XFH,
	//    while still rejecting unlisted origins, wrong schemes, and wrong ports.
	signInPath := "/api/v1/auth/nostr/verify"
	signInCases := []struct {
		name   string
		u      string
		spoof  bool
		wantOK bool
	}{
		{"primary", primary + signInPath, false, true},
		{"also LAN", alsoLAN + signInPath, false, true},
		{"also Tor", alsoTor + signInPath, false, true},
		{"also LAN with spoofed headers", alsoLAN + signInPath, true, true},
		{"evil origin", "https://evil.example" + signInPath, true, false},
		{"primary scheme downgrade", "http://diary.example" + signInPath, true, false},
		{"also LAN wrong port", "https://timestamp.local:9999" + signInPath, false, false},
		{"also Tor scheme upgrade", "https://abc123.onion" + signInPath, false, false},
		{"suffix attack", alsoLAN + ".evil.example" + signInPath, true, false},
	}
	var sessionTok string
	for _, tc := range signInCases {
		ev := signEventForURL(t, r.skA, tc.u, "POST", invAuthChallenge(t, r))
		b, _ := json.Marshal(ev)
		q := invAuthReq{method: "POST", path: signInPath, body: b, header: invAuthHdr()}
		if tc.spoof {
			for k, v := range invAuthSpoofHeaders() {
				q.header.Set(k, v)
			}
		}
		res := invAuthSend(t, r, q)
		gotOK := res.code == 200 && invAuthSessionToken(res.body) != ""
		if gotOK != tc.wantOK {
			t.Errorf("NIP-98 sign-in %s (u=%q): got ok=%v (code=%d), want %v", tc.name, tc.u, gotOK, res.code, tc.wantOK)
		}
		if gotOK && sessionTok == "" {
			sessionTok = invAuthSessionToken(res.body)
		}
	}
	if sessionTok == "" {
		t.Fatal("failed to obtain session token from primary/also URL sign-in")
	}

	// 2. Per-request NIP-98 accepts PublicURL and each AlsoURLs entry, rejects unlisted URLs.
	getPath := "/api/v1/archives"
	for _, tc := range []struct {
		name   string
		u      string
		wantOK bool
	}{
		{"primary", primary + getPath, true},
		{"also LAN", alsoLAN + getPath, true},
		{"also Tor", alsoTor + getPath, true},
		{"evil", "https://evil.example" + getPath, false},
	} {
		ev := signEventForURL(t, r.skA, tc.u, "GET", "")
		res := invAuthSend(t, r, invAuthReq{
			method: "GET",
			path:   getPath,
			header: invAuthHdr("Authorization", "Nostr "+invAuthB64Event(ev)),
		})
		gotOK := res.code == 200
		if gotOK != tc.wantOK {
			t.Errorf("NIP-98 per-request %s (u=%q): got %d, want ok=%v", tc.name, tc.u, res.code, tc.wantOK)
		}
	}

	// 3. Cookie write CSRF accepts Origin matching PublicURL or AlsoURLs, rejects unlisted.
	mutPath := "/api/v1/auth/tokens"
	mutBody := map[string]any{"kind": "api", "label": "also-test", "scopes": []string{"read"}, "archive_ids": []string{"*"}}
	for _, tc := range []struct {
		name   string
		origin string
		wantOK bool
	}{
		{"primary", primary, true},
		{"also LAN", alsoLAN, true},
		{"also Tor", alsoTor, true},
		{"evil", "https://evil.example", false},
		{"primary wrong scheme", "http://diary.example", false},
		{"also LAN wrong port", "https://timestamp.local:9999", false},
	} {
		res := invAuthSend(t, r, invAuthReq{
			method:   "POST",
			path:     mutPath,
			jsonBody: mutBody,
			header:   invAuthHdr("Origin", tc.origin, "Cookie", invAuthSessionCookieName+"="+sessionTok),
		})
		gotOK := res.code == 201
		if gotOK != tc.wantOK {
			t.Errorf("cookie write CSRF %s (Origin=%q): got %d, want ok=%v", tc.name, tc.origin, res.code, tc.wantOK)
		}
	}

	// 4. Verify upload cookie CSRF helper accepts AlsoURLs and rejects unlisted origins.
	for _, tc := range []struct {
		origin string
		wantOK bool
	}{
		{primary, true},
		{alsoLAN, true},
		{alsoTor, true},
		{"https://evil.example", false},
		{"http://timestamp.local", false},
	} {
		req := httptest.NewRequest("POST", "/api/v1/uploads", nil)
		req.Header.Set("Origin", tc.origin)
		err := r.srv.verifyUploadCookieCSRF(req)
		if (err == nil) != tc.wantOK {
			t.Errorf("verifyUploadCookieCSRF(Origin=%q): err=%v, wantOK=%v", tc.origin, err, tc.wantOK)
		}
	}

	// 5. NIP-98 step-up accepts u tag matching AlsoURLs and rejects unlisted URLs.
	// Use email_reset_allowed so handlePatchProfile strictly requires step-up proof without SMTP.
	profPath := "/api/v1/me/profile"
	profBody := []byte(`{"email_reset_allowed":true}`)
	stepUpChallenge := func() string {
		t.Helper()
		res := invAuthSend(t, r, invAuthReq{
			method:   "POST",
			path:     "/api/v1/auth/nostr/challenge",
			jsonBody: map[string]any{"purpose": "step_up"},
			header:   invAuthHdr("Origin", primary, "Cookie", invAuthSessionCookieName+"="+sessionTok),
		})
		if res.code != 200 {
			t.Fatalf("step_up challenge -> %d %v", res.code, res.body)
		}
		ch, _ := res.body["challenge"].(string)
		return ch
	}
	chOK := stepUpChallenge()
	evHdrOK := invAuthNip98Header(t, r.skA, "PATCH", alsoLAN+profPath, profBody, invAuthNip98Opts{challenge: chOK})
	resOK := invAuthSend(t, r, invAuthReq{
		method: "PATCH",
		path:   profPath,
		body:   profBody,
		header: invAuthHdr(
			"Origin", alsoLAN,
			"Cookie", invAuthSessionCookieName+"="+sessionTok,
			"Content-Type", "application/json",
			"X-TimeStamp-Step-Up", "Nostr "+evHdrOK,
		),
	})
	if resOK.code != 200 {
		t.Errorf("NIP-98 step-up via alsoLAN got %d (%v), want 200", resOK.code, resOK.body)
	}
	profBodyBad := []byte(`{"email_reset_allowed":false}`)
	chBad := stepUpChallenge()
	evHdrBad := invAuthNip98Header(t, r.skA, "PATCH", "https://evil.example"+profPath, profBodyBad, invAuthNip98Opts{challenge: chBad})
	resBad := invAuthSend(t, r, invAuthReq{
		method: "PATCH",
		path:   profPath,
		body:   profBodyBad,
		header: invAuthHdr(
			"Origin", alsoLAN,
			"Cookie", invAuthSessionCookieName+"="+sessionTok,
			"Content-Type", "application/json",
			"X-TimeStamp-Step-Up", "Nostr "+evHdrBad,
		),
	})
	if resBad.code != 403 {
		t.Errorf("NIP-98 step-up via evil URL got %d, want 403", resBad.code)
	}

	// 6. Empty AlsoURLs preserves single-PublicURL restriction.
	r.srv.SetAlsoURLs(nil)
	evLanAfterClear := signEventForURL(t, r.skA, alsoLAN+getPath, "GET", "")
	resClear := invAuthSend(t, r, invAuthReq{
		method: "GET",
		path:   getPath,
		header: invAuthHdr("Authorization", "Nostr "+invAuthB64Event(evLanAfterClear)),
	})
	if resClear.code != 401 {
		t.Errorf("after clearing AlsoURLs, NIP-98 via alsoLAN got %d, want 401", resClear.code)
	}
}
