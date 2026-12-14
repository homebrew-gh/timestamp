package api

// R1-#4 (open/racy bootstrap) and R2-B2 / R3-N15 (email squatting and half-built
// email change). INVARIANTS.md 12, 14.

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/nbd-wtf/go-nostr"
)

func TestInvAuthBootstrapClosedOverHTTPAndRaceSafe(t *testing.T) {
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dataDir}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	svc := auth.NewService(sqlDB)
	srv := NewServer(cfg, sqlDB, svc)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	srv.SetPublicURL(ts.URL)

	// On a fresh server with no users, no HTTP path may create the first admin.
	for _, path := range []string{"/api/v1/auth/bootstrap", "/api/v1/bootstrap", "/api/v1/admin/bootstrap", "/api/v1/setup"} {
		code, _ := doJSON(t, ts.Client(), "POST", ts.URL+path, "", map[string]any{"username": "eve", "password": "password-123"})
		if code >= 200 && code < 300 {
			t.Errorf("[R1-#4] POST %s on a fresh server -> %d", path, code)
		}
	}
	// Accepting an invitation must not work as a bootstrap either.
	code, _ := doJSON(t, ts.Client(), "POST", ts.URL+"/api/v1/invitations/accept", "", map[string]any{"token": "x", "username": "eve", "password": "password-123"})
	if code >= 200 && code < 300 {
		t.Errorf("[R1-#4] invitation accept created an account on a fresh server: %d", code)
	}
	var users int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users)
	if users != 0 {
		t.Errorf("[R1-#4] %d users exist after HTTP attempts on a fresh server", users)
	}

	// Concurrent CLI bootstraps: exactly one admin. (Nostr-only to avoid argon2 cost.)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sk := nostr.GeneratePrivateKey()
			pk, _ := nostr.GetPublicKey(sk)
			if _, err := svc.BootstrapAdmin(context.Background(), fmt.Sprintf("admin%c", 'a'+i), "", "", "", pk); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	var admins int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&admins)
	if ok != 1 || admins != 1 {
		t.Errorf("[R1-#4] 8 concurrent bootstraps: %d succeeded, %d admins in the database (want 1 and 1)", ok, admins)
	}
	// And bootstrap stays closed once an admin exists.
	if _, err := svc.BootstrapAdmin(context.Background(), "late", "", "", "late-password-1", ""); err == nil {
		t.Errorf("[R1-#4] bootstrap succeeded after an admin already exists")
	}
}

// invAuthHasEmailVerifyRoute reports whether the server registers any route that
// could complete an email verification.
func invAuthHasEmailVerifyRoute(t *testing.T) bool {
	for p := range invAuthRegisteredRoutes(t) {
		lp := strings.ToLower(p)
		if strings.Contains(lp, "email") && strings.Contains(lp, "verif") {
			return true
		}
	}
	return false
}

// TestInvAuthEmailChangeIsRefusedOrVerifiable: R3-N15. An email change must not return
// success and then silently never take effect. Until a verify route exists (SMTP,
// Phase 2) it must be refused.
func TestInvAuthEmailChangeIsRefusedOrVerifiable(t *testing.T) {
	r := invAuthNewRig(t, nil)
	code, res := doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", r.admin, map[string]any{"email": "sam-new@example.com", "current_password": invAuthAdminPass})
	if code >= 200 && code < 300 && !invAuthHasEmailVerifyRoute(t) {
		t.Errorf("[R3-N15] email change returned %d but no route can ever verify it (pending_email=%v); refuse it with a clear message until verification exists", code, res["pending_email"])
	}
}

// TestInvAuthPendingEmailNeverActsAsEmail: R2-B2 / R3-N15. An unverified address
// (pending, or left unverified by an older version) is never usable to sign in and
// never blocks or captures someone else's invitation.
func TestInvAuthPendingEmailNeverActsAsEmail(t *testing.T) {
	r := invAuthNewRig(t, nil)
	mal := invAuthEmailMember(t, r, "family", "mallory", "mallory@x.example", "mallory-pass-1")

	t.Run("pending_via_api", func(t *testing.T) {
		doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", mal, map[string]any{"email": "bob@x.example", "current_password": "mallory-pass-1"})
		if lr := invAuthLogin(t, r, "bob@x.example", "mallory-pass-1", nil); lr.code == 200 {
			t.Errorf("[R2-B2] a pending (unverified) email signs in")
		}
		inv := invAuthEmailInvite(t, r, "family", "bob@x.example")
		code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/invitations/accept", "", map[string]any{"token": inv, "username": "bob", "password": "bob-password-1"})
		if code != 201 {
			t.Errorf("[R2-B2] the real bob could not accept his invite after mallory's pending squat: %d %v", code, res["error"])
		}
	})

	t.Run("pending_via_pre_upgrade_row", func(t *testing.T) {
		// State left by 1ce2e91: email column set but never verified.
		if _, err := r.db.Exec(`UPDATE users SET email = 'carol@x.example', email_verified_utc = NULL WHERE username = 'mallory'`); err != nil {
			t.Fatal(err)
		}
		if lr := invAuthLogin(t, r, "carol@x.example", "mallory-pass-1", nil); lr.code == 200 {
			t.Errorf("[R3-N15] an unverified pre-upgrade email signs in")
		}
		inv := invAuthEmailInvite(t, r, "family", "carol@x.example")
		code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/invitations/accept", "", map[string]any{"token": inv, "username": "carol", "password": "carol-password-1"})
		if code != 201 {
			t.Errorf("[R3-N15] an unverified pre-upgrade email squats carol's invitation: %d %v", code, res["error"])
		}
	})
}

// TestInvAuthEmailCanBeCleared: R3-N15. {"email":""} with a step-up removes the
// account's email (verified or not).
func TestInvAuthEmailCanBeCleared(t *testing.T) {
	r := invAuthNewRig(t, nil)
	code, res := doJSON(t, r.c, "PATCH", r.ts.URL+"/api/v1/me/profile", r.admin, map[string]any{"email": "", "current_password": invAuthAdminPass})
	if code != 200 {
		t.Errorf("[R3-N15] clearing email with current_password refused: %d %v", code, res["error"])
	}
	var email *string
	_ = r.db.QueryRow(`SELECT email FROM users WHERE id = ?`, r.adminID).Scan(&email)
	if email != nil {
		t.Errorf("[R3-N15] {\"email\":\"\"} left email=%q on the account", *email)
	}
}
