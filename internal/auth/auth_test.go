package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/nbd-wtf/go-nostr"
)

func signNIP98(t *testing.T, sk, rawURL, method, challenge string, body []byte, createdAt time.Time) *nostr.Event {
	t.Helper()
	pk, err := nostr.GetPublicKey(sk)
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}
	tags := nostr.Tags{
		{"u", rawURL},
		{"method", method},
	}
	if challenge != "" {
		tags = append(tags, nostr.Tag{"challenge", challenge})
	}
	if len(body) > 0 {
		sum := sha256.Sum256(body)
		tags = append(tags, nostr.Tag{"payload", hex.EncodeToString(sum[:])})
	}
	ev := &nostr.Event{
		PubKey:    pk,
		CreatedAt: nostr.Timestamp(createdAt.Unix()),
		Kind:      27235,
		Tags:      tags,
	}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return ev
}

func TestPasswordNostrAuthInvitesAndKeyRotation(t *testing.T) {
	sqlDB, err := db.Open(filepath.Join(t.TempDir(), "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	now := time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)
	svc := NewService(sqlDB)
	svc.WithClock(func() time.Time { return now })
	ctx := context.Background()

	// Seed an archive row directly for invitation FK.
	if _, err := sqlDB.Exec(`INSERT INTO archives (id, slug, title, kind, disk_dir, created_utc) VALUES ('arch-1','family','Family','family','archives/family',?)`, now.Format(time.RFC3339)); err != nil {
		t.Fatalf("seed archive: %v", err)
	}

	// Bootstrap admin with Nostr key #1 (no password).
	sk1 := nostr.GeneratePrivateKey()
	pk1, _ := nostr.GetPublicKey(sk1)
	npub1, _ := EncodeNpub(pk1)
	bootSess, err := svc.BootstrapAdmin(ctx, "sam", "Sam", "sam@example.com", "", npub1)
	if err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}

	// Sign-in via NIP-98 challenge works.
	ch, _, err := svc.CreateChallenge(ctx, "sign_in", nil)
	if err != nil {
		t.Fatalf("CreateChallenge: %v", err)
	}
	evSignIn := signNIP98(t, sk1, "http://localhost:8765/api/v1/auth/nostr/verify", "POST", ch, nil, now)
	res, err := svc.VerifyNostrSignIn(ctx, evSignIn, "http://localhost:8765/api/v1/auth/nostr/verify", "POST")
	if err != nil || res.Status != "authenticated" || res.Session == nil {
		t.Fatalf("VerifyNostrSignIn: %+v (%v)", res, err)
	}
	key1SessToken := res.Session.Token

	// Reusing the same challenge fails.
	if _, err := svc.VerifyNostrSignIn(ctx, evSignIn, "http://localhost:8765/api/v1/auth/nostr/verify", "POST"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected reused challenge to fail, got %v", err)
	}

	// Unknown key with no invite gets ErrInviteRequired.
	skStranger := nostr.GeneratePrivateKey()
	chStr, _, _ := svc.CreateChallenge(ctx, "sign_in", nil)
	evStranger := signNIP98(t, skStranger, "http://localhost:8765/api/v1/auth/nostr/verify", "POST", chStr, nil, now)
	if _, err := svc.VerifyNostrSignIn(ctx, evStranger, "http://localhost:8765/api/v1/auth/nostr/verify", "POST"); !errors.Is(err, ErrInviteRequired) {
		t.Fatalf("expected ErrInviteRequired for unknown key, got %v", err)
	}

	// Removing last sign-in key must be rejected!
	if err := svc.RemoveNostrKey(ctx, bootSess.User.ID, pk1); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation removing last key, got %v", err)
	}

	// Add Nostr key #2 ("Browser extension"), then remove key #1 -> key #1's session ends!
	sk2 := nostr.GeneratePrivateKey()
	chAdd, _, _ := svc.CreateChallenge(ctx, "add_key", &bootSess.User.ID)
	evAdd := signNIP98(t, sk2, "http://localhost:8765/api/v1/me/nostr-keys", "POST", chAdd, nil, now)
	if _, err := svc.AddNostrKey(ctx, bootSess.User.ID, evAdd, "http://localhost:8765/api/v1/me/nostr-keys", "POST", "Browser extension"); err != nil {
		t.Fatalf("AddNostrKey: %v", err)
	}
	if err := svc.RemoveNostrKey(ctx, bootSess.User.ID, pk1); err != nil {
		t.Fatalf("RemoveNostrKey(pk1): %v", err)
	}
	reqDead := httptest.NewRequest(http.MethodGet, "http://localhost:8765/api/v1/archives", nil)
	reqDead.Header.Set("Authorization", "Bearer "+key1SessToken)
	if _, err := svc.AuthenticateRequest(ctx, reqDead, "http://localhost:8765/api/v1/archives", nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected key1 session revoked after removing key1, got %v", err)
	}

	// Key #2 signs in via per-request NIP-98; replay of exact same event is rejected!
	body := []byte(`{"title":"hello"}`)
	evReq := signNIP98(t, sk2, "http://localhost:8765/api/v1/archives/family/entries", "POST", "", body, now)
	evJSON, _ := json.Marshal(evReq)
	b64 := base64.StdEncoding.EncodeToString(evJSON)
	reqN98 := httptest.NewRequest(http.MethodPost, "http://localhost:8765/api/v1/archives/family/entries", strings.NewReader(string(body)))
	reqN98.Header.Set("Authorization", "Nostr "+b64)
	p, err := svc.AuthenticateRequest(ctx, reqN98, "http://localhost:8765/api/v1/archives/family/entries", body)
	if err != nil || p.Username != "sam" {
		t.Fatalf("per-request NIP-98 auth failed: %v", err)
	}
	if _, err := svc.AuthenticateRequest(ctx, reqN98, "http://localhost:8765/api/v1/archives/family/entries", body); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected per-request NIP-98 replay to fail, got %v", err)
	}

	// Test npub invitation -> signup_ticket -> profile selection flow.
	skInvited := nostr.GeneratePrivateKey()
	pkInvited, _ := nostr.GetPublicKey(skInvited)
	npubInvited, _ := EncodeNpub(pkInvited)
	if _, err := svc.CreateNpubInvite(ctx, "arch-1", bootSess.User.ID, "contributor", npubInvited, 24*time.Hour); err != nil {
		t.Fatalf("CreateNpubInvite: %v", err)
	}
	chInv, _, _ := svc.CreateChallenge(ctx, "sign_in", nil)
	evInv := signNIP98(t, skInvited, "http://localhost:8765/api/v1/auth/nostr/verify", "POST", chInv, nil, now)
	verRes, err := svc.VerifyNostrSignIn(ctx, evInv, "http://localhost:8765/api/v1/auth/nostr/verify", "POST")
	if err != nil || verRes.Status != "needs_profile" || verRes.SignupTicket == "" {
		t.Fatalf("expected needs_profile signup_ticket, got %+v (%v)", verRes, err)
	}
	accRes, err := svc.AcceptNpubInvite(ctx, verRes.SignupTicket, "maya", "Maya")
	if err != nil || accRes.Session.User.Username != "maya" || accRes.Role != "contributor" {
		t.Fatalf("AcceptNpubInvite failed: %+v (%v)", accRes, err)
	}

	// Test email invitation + password login for non-Nostr user.
	emInv, err := svc.CreateEmailInvite(ctx, "arch-1", bootSess.User.ID, "contributor", "alex@example.com", 24*time.Hour)
	if err != nil || emInv.Token == "" {
		t.Fatalf("CreateEmailInvite: %v", err)
	}
	accEm, err := svc.AcceptEmailInvite(ctx, emInv.Token, "alex", "Alex", "correcthorse123")
	if err != nil || accEm.Session.User.Username != "alex" {
		t.Fatalf("AcceptEmailInvite: %v", err)
	}
	if _, err := svc.LoginPassword(ctx, "alex@example.com", "correcthorse123"); err == nil {
		t.Fatalf("expected unverified email from invite not to sign in by email")
	}
	pwSess, err := svc.LoginPassword(ctx, "alex", "correcthorse123")
	if err != nil || pwSess.User.Username != "alex" {
		t.Fatalf("LoginPassword: %v", err)
	}
}

func TestR5A3_TrustedDeviceFailureWindowResetsAfter15Min(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	svc := NewService(sqlDB)
	svc.WithClock(func() time.Time { return now })

	if _, err := svc.BootstrapAdmin(ctx, "sam", "Sam", "sam@example.com", "admin-pass-123", ""); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	devLabel := "Living Room Browser"
	sess, err := svc.LoginPasswordWithDevice(ctx, "sam", "admin-pass-123", &devLabel)
	if err != nil || sess.DeviceCookieValue == "" {
		t.Fatalf("LoginPasswordWithDevice: err=%v dev=%q", err, sess.DeviceCookieValue)
	}
	devID, ok := svc.LookupValidTrustedDevice(ctx, sess.DeviceCookieValue, sess.User.ID)
	if !ok || devID == "" {
		t.Fatalf("LookupValidTrustedDevice failed")
	}

	const limit = 4
	// limit-1 failures inside window 1 do NOT revoke device.
	for i := 0; i < limit-1; i++ {
		if rev := svc.RecordTrustedDeviceFailure(ctx, devID, limit); rev {
			t.Fatalf("failure %d/%d inside window should not revoke", i+1, limit)
		}
	}

	// Advance 16 minutes (> 15m window): window must reset on next failure.
	now = now.Add(16 * time.Minute)
	if rev := svc.RecordTrustedDeviceFailure(ctx, devID, limit); rev {
		t.Fatalf("[R5-A3] failure after 16m window reset revoked device")
	}
	var fails int
	if err := sqlDB.QueryRow(`SELECT failed_attempts FROM trusted_devices WHERE id = ?`, devID).Scan(&fails); err != nil {
		t.Fatalf("query trusted_device: %v", err)
	}
	if fails != 1 {
		t.Fatalf("[R5-A3] expected failed_attempts reset to 1 after 15m window, got %d", fails)
	}

	// TouchTrustedDevice clears failed_attempts and window_start_utc.
	svc.TouchTrustedDevice(ctx, devID)
	var winStart *string
	if err := sqlDB.QueryRow(`SELECT failed_attempts, window_start_utc FROM trusted_devices WHERE id = ?`, devID).Scan(&fails, &winStart); err != nil {
		t.Fatalf("query after touch: %v", err)
	}
	if fails != 0 || winStart != nil {
		t.Fatalf("[R5-A3] expected TouchTrustedDevice to clear fails/window_start_utc, got fails=%d winStart=%v", fails, winStart)
	}

	// Reaching limit failures within one 15m window revokes the device.
	for i := 0; i < limit-1; i++ {
		if rev := svc.RecordTrustedDeviceFailure(ctx, devID, limit); rev {
			t.Fatalf("failure %d/%d should not revoke yet", i+1, limit)
		}
	}
	if rev := svc.RecordTrustedDeviceFailure(ctx, devID, limit); !rev {
		t.Fatalf("[R5-A3] %d failures inside 15m window did not revoke device", limit)
	}
	if _, stillOK := svc.LookupValidTrustedDevice(ctx, sess.DeviceCookieValue, sess.User.ID); stillOK {
		t.Fatalf("[R5-A3] revoked device still valid")
	}
}
