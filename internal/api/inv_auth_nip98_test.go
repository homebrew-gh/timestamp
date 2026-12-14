package api

// INVARIANTS.md 16: the server decides its own URL. NIP-98 u must equal the
// configured public URL exactly; forwarded headers never override it.
// R1-#2 (u host spoof, relative u), R2-A3 (--trust-proxy reopened the spoof).

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/nbd-wtf/go-nostr"
)

const invAuthPublicURL = "https://diary.example"

// invAuthSpoofHeaders are the headers an attacker (or a misconfigured proxy) sets
// to make the server believe it lives at evil.example.
func invAuthSpoofHeaders() map[string]string {
	return map[string]string{
		"X-Forwarded-Host":  "evil.example",
		"X-Forwarded-Proto": "http",
		"X-Forwarded-Port":  "80",
		"Forwarded":         "host=evil.example;proto=http",
		"X-Original-Host":   "evil.example",
	}
}

func TestInvAuthNIP98SignInURLBinding(t *testing.T) {
	for _, trust := range []bool{false, true} {
		finding := "R1-#2"
		if trust {
			finding = "R2-A3"
		}
		t.Run(fmt.Sprintf("trust_proxy=%v", trust), func(t *testing.T) {
			r := invAuthNewRig(t, func(c *config.Config) {
				c.PublicURL = invAuthPublicURL
				c.TrustProxy = trust // with no TrustedProxies list, loopback (the test client) is trusted
			})
			path := "/api/v1/auth/nostr/verify"
			listener := r.ts.URL + path
			cases := []struct {
				name   string
				u      string
				host   string
				spoof  bool
				wantOK bool
			}{
				{"exact public URL", invAuthPublicURL + path, "", false, true},
				{"exact public URL despite spoofed headers", invAuthPublicURL + path, "evil.example", true, true},
				{"attacker host via Host+forwarded headers", "https://evil.example" + path, "evil.example", true, false},
				{"attacker host, plain request", "https://evil.example" + path, "", false, false},
				{"scheme downgrade", "http://diary.example" + path, "", true, false},
				{"listener address instead of public URL", listener, "", false, false},
				{"relative u", path, "", false, false},
				{"protocol-relative u", "//diary.example" + path, "", false, false},
				{"extra query", invAuthPublicURL + path + "?x=1", "", false, false},
				{"different path", invAuthPublicURL + "/api/v1/auth/login", "", false, false},
				{"suffix host", "https://diary.example.evil.example" + path, "evil.example", true, false},
				{"userinfo host", "https://diary.example@evil.example" + path, "evil.example", true, false},
				{"bare origin", invAuthPublicURL, "", false, false},
				{"empty u", "", "", false, false},
			}
			for _, tc := range cases {
				ev := signEventForURL(t, r.skA, tc.u, "POST", invAuthChallenge(t, r))
				b, _ := json.Marshal(ev)
				q := invAuthReq{method: "POST", path: path, body: b, host: tc.host, header: invAuthHdr()}
				if tc.spoof {
					for k, v := range invAuthSpoofHeaders() {
						q.header.Set(k, v)
					}
				}
				res := invAuthSend(t, r, q)
				got := res.code == 200 && invAuthSessionToken(res.body) != ""
				if got && !tc.wantOK {
					t.Errorf("[%s] NIP-98 sign-in accepted u=%q (%s): %d", finding, tc.u, tc.name, res.code)
				}
				if !got && tc.wantOK {
					t.Errorf("[%s] honest sign-in with u=%q (%s) refused: %d %s", finding, tc.u, tc.name, res.code, res.errText())
				}
			}
		})
	}
}

func TestInvAuthNIP98RequestAuth(t *testing.T) {
	for _, trust := range []bool{false, true} {
		t.Run(fmt.Sprintf("trust_proxy=%v", trust), func(t *testing.T) {
			// Server clock starts 10 minutes in the past so events dated slightly before
			// "now" are after server start; then it is moved to real time.
			clock := invAuthNewClock(time.Now().UTC().Add(-10 * time.Minute))
			r := invAuthNewRig(t, func(c *config.Config) {
				c.PublicURL = invAuthPublicURL
				c.TrustProxy = trust
			}, func(s *Server) { s.auth.WithClock(clock.now) })
			clock.set(time.Now().UTC())

			get := func(name, finding string, wantOK bool, o invAuthNip98Opts, u, method string, spoof bool) {
				t.Helper()
				hdr := invAuthNip98Header(t, r.skA, method, u, nil, o)
				q := invAuthReq{method: "GET", path: "/api/v1/me/profile", nostrAuth: hdr, header: invAuthHdr()}
				if spoof {
					q.host = "evil.example"
					for k, v := range invAuthSpoofHeaders() {
						q.header.Set(k, v)
					}
				}
				res := invAuthSend(t, r, q)
				if (res.code == 200) != wantOK {
					t.Errorf("[%s] NIP-98 GET /me/profile (%s): got %d, want ok=%v (%s)", finding, name, res.code, wantOK, res.errText())
				}
			}
			prof := invAuthPublicURL + "/api/v1/me/profile"
			now := clock.now()
			get("honest", "R1-#2", true, invAuthNip98Opts{}, prof, "GET", false)
			get("honest despite spoofed headers", "R2-A3", true, invAuthNip98Opts{}, prof, "GET", true)
			get("attacker host with spoofed headers", "R2-A3", false, invAuthNip98Opts{}, "https://evil.example/api/v1/me/profile", "GET", true)
			get("listener URL", "R1-#2", false, invAuthNip98Opts{}, r.ts.URL+"/api/v1/me/profile", "GET", false)
			get("relative u", "R1-#2", false, invAuthNip98Opts{}, "/api/v1/me/profile", "GET", false)
			get("created 30s ago", "R1-#2", true, invAuthNip98Opts{createdAt: now.Add(-30 * time.Second)}, prof, "GET", false)
			get("created 2 min ago", "R1-#2", false, invAuthNip98Opts{createdAt: now.Add(-2 * time.Minute)}, prof, "GET", false)
			get("created 2 min ahead", "R1-#2", false, invAuthNip98Opts{createdAt: now.Add(2 * time.Minute)}, prof, "GET", false)
			get("wrong kind", "R1-#2", false, invAuthNip98Opts{kind: 1}, prof, "GET", false)
			get("method tag POST on GET", "R1-#2", false, invAuthNip98Opts{method: "POST"}, prof, "GET", false)
			get("payload tag on bodyless GET", "R1-#2", false, invAuthNip98Opts{payload: "00"}, prof, "GET", false)

			// Unknown key: valid signature, but not attached to any account.
			stranger := nostr.GeneratePrivateKey()
			if res := invAuthSend(t, r, invAuthReq{method: "GET", path: "/api/v1/me/profile",
				nostrAuth: invAuthNip98Header(t, stranger, "GET", prof, nil, invAuthNip98Opts{})}); res.code == 200 {
				t.Errorf("[R1-#2] NIP-98 from a key on no account authenticated: %d", res.code)
			}

			// Replay: the exact same header twice.
			hdr := invAuthNip98Header(t, r.skA, "GET", prof, nil, invAuthNip98Opts{})
			first := invAuthSend(t, r, invAuthReq{method: "GET", path: "/api/v1/me/profile", nostrAuth: hdr})
			second := invAuthSend(t, r, invAuthReq{method: "GET", path: "/api/v1/me/profile", nostrAuth: hdr})
			if first.code != 200 {
				t.Errorf("[R1-#2] replay setup: first use refused %d", first.code)
			}
			if second.code == 200 {
				t.Errorf("[R1-#2] NIP-98 event replayed successfully")
			}

			// Payload binding on a write.
			patchU := invAuthPublicURL + "/api/v1/me/profile"
			body := []byte(`{"display_name":"Sam N"}`)
			other := []byte(`{"display_name":"Mallory"}`)
			for _, tc := range []struct {
				name   string
				signed []byte
				opts   invAuthNip98Opts
				wantOK bool
			}{
				{"payload matches", body, invAuthNip98Opts{}, true},
				{"payload of a different body", other, invAuthNip98Opts{}, false},
				{"payload tag omitted", body, invAuthNip98Opts{payload: "-"}, false},
				{"method tag GET on PATCH", body, invAuthNip98Opts{method: "GET"}, false},
			} {
				res := invAuthSend(t, r, invAuthReq{method: "PATCH", path: "/api/v1/me/profile", body: body,
					nostrAuth: invAuthNip98Header(t, r.skA, "PATCH", patchU, tc.signed, tc.opts)})
				if (res.code == 200) != tc.wantOK {
					t.Errorf("[R1-#2] NIP-98 PATCH /me/profile (%s): got %d, want ok=%v (%s)", tc.name, res.code, tc.wantOK, res.errText())
				}
			}
		})
	}
}

// TestInvAuthChallengesAreSingleUseAndPurposeBound: R1 (solid list) / R3-N5.
// sign_in and add_key challenges can't be swapped, reused, or used by another user.
func TestInvAuthChallengesAreSingleUseAndPurposeBound(t *testing.T) {
	r := invAuthNewRig(t, nil)
	verify := r.u("/api/v1/auth/nostr/verify")

	ev := signEventForURL(t, r.skA, verify, "POST", invAuthChallenge(t, r))
	if c, _ := doJSON(t, r.c, "POST", verify, "", ev); c != 200 {
		t.Fatalf("honest sign-in: %d", c)
	}
	if c, _ := doJSON(t, r.c, "POST", verify, "", ev); c == 200 {
		t.Errorf("[R1-#2] the same signed sign-in event worked twice")
	}

	_, ch := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/nostr/challenge", r.admin, map[string]any{"purpose": "add_key"})
	addKeyCh, _ := ch["challenge"].(string)
	if addKeyCh != "" {
		ev := signEventForURL(t, r.skA, verify, "POST", addKeyCh)
		if c, _ := doJSON(t, r.c, "POST", verify, "", ev); c == 200 {
			t.Errorf("[R1-#2] an add_key challenge was accepted for sign-in")
		}
	}

	// sam's sign_in challenge (or another user's add_key challenge) can't attach a key to bob.
	_, bob := invAuthNostrOnlyMember(t, r, "bob")
	skX := nostr.GeneratePrivateKey()
	pkX, _ := nostr.GetPublicKey(skX)
	for name, chal := range map[string]string{"sign_in challenge": invAuthChallenge(t, r), "sam's add_key challenge": addKeyCh} {
		if chal == "" {
			continue
		}
		ev := signEventForURL(t, skX, r.u("/api/v1/me/nostr-keys"), "POST", chal)
		if c, _ := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/me/nostr-keys", bob, map[string]any{"label": "x", "event": ev}); c >= 200 && c < 300 {
			t.Errorf("[R3-N5] bob attached a key using %s: %d", name, c)
		}
	}
	if _, ok := invAuthKeyAttached(t, r, pkX); ok {
		t.Errorf("[R3-N5] key attached through a mis-bound challenge")
	}

	// Anonymous callers can't get an add_key or step_up challenge.
	if c, _ := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "add_key"}); c == 200 {
		t.Errorf("[R1-#1] anonymous caller received an add_key challenge")
	}
	if c, _ := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "step_up"}); c == 200 {
		t.Errorf("[R4-A9] anonymous caller received a step_up challenge")
	}
	// A step_up challenge is not a sign-in or add_key challenge.
	_, su := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/nostr/challenge", r.admin, map[string]any{"purpose": "step_up"})
	if suCh, _ := su["challenge"].(string); suCh != "" {
		ev := signEventForURL(t, r.skA, verify, "POST", suCh)
		if c, _ := doJSON(t, r.c, "POST", verify, "", ev); c == 200 {
			t.Errorf("[R4-A9] a step_up challenge was accepted for sign-in")
		}
		ev = signEventForURL(t, skX, r.u("/api/v1/me/nostr-keys"), "POST", suCh)
		if c, _ := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/me/nostr-keys", r.admin, map[string]any{"label": "x", "event": ev, "current_password": invAuthAdminPass}); c >= 200 && c < 300 {
			t.Errorf("[R4-A9] a step_up challenge was accepted as an add_key challenge")
		}
	}
}
