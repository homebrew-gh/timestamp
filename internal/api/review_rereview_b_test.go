package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/homebrew-gh/timestamp/internal/export"
	"github.com/nbd-wtf/go-nostr"
)

func TestRereviewB1_NostrOnlyRequiresFreshNIP98ToSetPassword(t *testing.T) {
	_, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// Invite Bob as Nostr-only user (no password).
	bobSK := nostr.GeneratePrivateKey()
	bobPK, _ := nostr.GetPublicKey(bobSK)
	bobNpub, _ := auth.EncodeNpub(bobPK)
	doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/invitations", sess.Token, map[string]any{"role": "contributor", "npub": bobNpub})
	_, ch := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	_, ver := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", signEventForURL(t, bobSK, ts.URL+"/api/v1/auth/nostr/verify", "POST", ch["challenge"].(string)))
	_, acc := doJSON(t, client, "POST", ts.URL+"/api/v1/invitations/accept", "", map[string]any{
		"signup_ticket": ver["signup_ticket"].(string), "username": "bob", "display_name": "Bob",
	})
	bobTok := acc["session"].(map[string]any)["token"].(string)

	// Stolen session WITHOUT fresh NIP-98 proof MUST NOT set a password (403).
	cFail, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", bobTok, map[string]any{
		"password": "attacker-planted-password",
	})
	if cFail != 403 {
		t.Fatalf("stolen Nostr-only session planted password without NIP-98 proof! got %d", cFail)
	}

	// Providing a fresh NIP-98 X-TimeStamp-Step-Up header signed by Bob succeeds (200).
	cOK, resOK := doJSONStepUp(t, client, ts.URL, "PATCH", ts.URL+"/api/v1/me/profile", bobTok, bobSK, map[string]any{
		"password": "bobs-chosen-password",
	})
	if cOK != 200 {
		t.Fatalf("setting password with fresh NIP-98 step-up failed (%d): %+v", cOK, resOK)
	}
}

func TestRereviewB2_EmailChangePendingNoSquatting(t *testing.T) {
	_, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)

	// Invite bob@example.com; Mallory (Alex) attempts to change email to bob@example.com:
	// refused without step-up (403) and refused until SMTP verification exists (400).
	cInv, invRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/invitations", sess.Token, map[string]any{
		"role": "contributor", "email": "bob@example.com",
	})
	if cInv != 201 {
		t.Fatalf("invite bob: %d", cInv)
	}
	if cNoStep, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", alexTok, map[string]any{
		"email": "bob@example.com",
	}); cNoStep != 403 {
		t.Fatalf("expected 403 without step-up, got %d", cNoStep)
	}
	if cPatch, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/me/profile", alexTok, map[string]any{
		"email": "bob@example.com", "current_password": "alex-secret-pass",
	}); cPatch != 400 {
		t.Fatalf("expected 400 refusing unverifiable email change (R3-N15), got %d", cPatch)
	}
	// Even if an unverified users.email row exists from pre-upgrade state, it must never block Bob!
	if _, err := h.db.(*sql.DB).Exec(`UPDATE users SET email = 'bob@example.com', email_verified_utc = NULL WHERE username = 'alex'`); err != nil {
		t.Fatalf("seed unverified email row: %v", err)
	}

	// Bob MUST still be able to accept his invitation with his own password cleanly (201)!
	cAcc, accRes := doJSON(t, client, "POST", ts.URL+"/api/v1/invitations/accept", "", map[string]any{
		"token": invRes["token"].(string), "username": "bob", "display_name": "Bob", "password": "bobs-password-999",
	})
	if cAcc != 201 {
		t.Fatalf("Bob blocked by Alex unverified email! got %d (%+v)", cAcc, accRes)
	}
}

func TestRereviewB3_TwoServeProcessesCannotShareDataDir(t *testing.T) {
	bin := buildTestCLI(t)
	workDir := t.TempDir()
	dataDir := filepath.Join(workDir, "data")

	cBoot := exec.Command(bin, "bootstrap", "--data", dataDir, "--username", "sam", "--password", "sam-password-123", "--archive", "family")
	if out, err := cBoot.CombinedOutput(); err != nil {
		t.Fatalf("bootstrap: %v\n%s", err, string(out))
	}
	ln1, _ := net.Listen("tcp", "127.0.0.1:0")
	addr1 := ln1.Addr().String()
	_ = ln1.Close()

	srv1 := exec.Command(bin, "serve", "--data", dataDir, "--listen", addr1)
	if err := srv1.Start(); err != nil {
		t.Fatalf("start srv1: %v", err)
	}
	defer func() {
		if srv1.Process != nil {
			_ = srv1.Process.Signal(syscall.SIGTERM)
			_, _ = srv1.Process.Wait()
		}
	}()
	time.Sleep(400 * time.Millisecond)

	ln2, _ := net.Listen("tcp", "127.0.0.1:0")
	addr2 := ln2.Addr().String()
	_ = ln2.Close()
	ctx2, cancel2 := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel2()
	srv2 := exec.CommandContext(ctx2, bin, "serve", "--data", dataDir, "--listen", addr2)
	out2, err2 := srv2.CombinedOutput()
	if err2 == nil || ctx2.Err() == context.DeadlineExceeded {
		t.Fatalf("second serve process MUST NOT acquire data lock on same dataDir! err=%v output=%s", err2, string(out2))
	}
}

func TestRereviewB4_UniquenessAndValidationBeforeDiskNoOrphans(t *testing.T) {
	dataDir, _, ts, sess := setupReviewServer(t)
	client := ts.Client()

	// 1. Archive-wide entity external_id is idempotent (200 returning existing entity, zero duplicate on disk).
	c1, ent1 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind": "person", "visibility": "archive", "name": "Ent 1", "external_id": "dup-ext-1",
	})
	if c1 != 201 {
		t.Fatalf("entity 1: %d", c1)
	}
	c2, ent2 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind": "person", "visibility": "archive", "name": "Ent 2 Duplicate", "external_id": "dup-ext-1",
	})
	if c2 != 200 || ent2["id"] != ent1["id"] {
		t.Fatalf("duplicate archive external_id expected 200 converging on %v, got %d (%+v)", ent1["id"], c2, ent2)
	}
	rawEnts, _ := os.ReadFile(filepath.Join(dataDir, "archives", "family", "entities.json"))
	if strings.Contains(string(rawEnts), "Ent 2 Duplicate") {
		t.Fatalf("converged entity wrote duplicate into entities.json!")
	}

	// 2. Client-sent media ID is ignored and replaced server-side (R4-P4): reusing it succeeds 201 with distinct server UUID.
	medID := uuid.Must(uuid.NewV7()).String()
	cE1, e1 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "photo", "visibility": "family",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-05"}},
		"title": "Media Owner 1",
		"media": []map[string]any{{"id": medID, "role": "primary", "origin": "immich", "external_ref": "immich:asset-1", "mime": "image/jpeg", "bytes": 10, "sha256": strings.Repeat("d", 64)}},
	})
	if cE1 != 201 {
		t.Fatalf("entry 1: %d", cE1)
	}
	cE2, e2 := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "photo", "visibility": "family",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-06"}},
		"title": "Media Reused Client ID",
		"media": []map[string]any{{"id": medID, "role": "primary", "origin": "immich", "external_ref": "immich:asset-1", "mime": "image/jpeg", "bytes": 10, "sha256": strings.Repeat("d", 64)}},
	})
	if cE2 != 201 {
		t.Fatalf("reused client media ID expected 201 (R4-P4), got %d", cE2)
	}
	m1 := e1["media"].([]any)[0].(map[string]any)["id"].(string)
	m2 := e2["media"].([]any)[0].(map[string]any)["id"].(string)
	if m1 == medID || m2 == medID || m1 == m2 {
		t.Fatalf("expected fresh distinct server-assigned media IDs, got m1=%s m2=%s (client=%s)", m1, m2, medID)
	}

	// 3. Shared event precision 'circa' -> 400 (never written to disk and never 500).
	cEv, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/shared-events", sess.Token, map[string]any{
		"visibility": "archive", "title": "Bad Circa Event", "date_sort": "2026-12-01", "date_precision": "circa",
	})
	if cEv != 400 {
		t.Fatalf("shared-event precision 'circa' expected 400, got %d", cEv)
	}
	rawEnts2, _ := os.ReadFile(filepath.Join(dataDir, "archives", "family", "entities.json"))
	if strings.Contains(string(rawEnts2), "Bad Circa Event") {
		t.Fatalf("rejected shared-event wrote orphan into entities.json!")
	}
}

func TestRereviewB5_RestoreStaleBackupReconcilesDeletesEntitiesAndRotatesEpoch(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	sqlDB := h.db.(*sql.DB)

	// Entries created BEFORE backup: one to be hard-deleted after backup, one to be soft-deleted after backup.
	_, eHardRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "text", "visibility": "family", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-01"}}, "title": "Will Hard Delete",
	})
	hardID := eHardRes["id"].(string)
	_, eSoftRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "text", "visibility": "family", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-01"}}, "title": "Will Soft Delete",
	})
	softID := eSoftRes["id"].(string)

	var oldEpoch string
	_ = sqlDB.QueryRow(`SELECT value FROM server_meta WHERE key = 'sync_epoch'`).Scan(&oldEpoch)

	cfg := config.Config{DataDir: dataDir}
	backupPath, err := db.Backup(t.Context(), sqlDB, cfg.BackupsDir(), time.Now().UTC().Add(-25*time.Hour))
	if err != nil {
		t.Fatalf("backup: %v", err)
	}

	// Post-backup mutations: new entity + mention, hard-delete hardID, soft-delete softID!
	_, entRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind": "person", "visibility": "archive", "name": "Post Backup Entity",
	})
	postEntID := entRes["id"].(string)
	doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "text", "visibility": "family", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-02"}},
		"title": "Post Backup Entry", "entity_ids": []string{postEntID},
	})
	doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/entries/"+hardID+"?hard=true", sess.Token, nil)
	doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/entries/"+softID, sess.Token, nil)

	ts.Close()
	_ = sqlDB.Close()

	bin := buildTestCLI(t)
	if out, err := exec.Command(bin, "restore", "--data", dataDir, backupPath).CombinedOutput(); err != nil {
		t.Fatalf("restore failed: %v\n%s", err, string(out))
	}

	sqlDB2, _ := db.Open(cfg.DBPath())
	defer sqlDB2.Close()
	srv2 := NewServer(cfg, sqlDB2, auth.NewService(sqlDB2))
	ts2 := httptest.NewServer(srv2)
	defer ts2.Close()

	// Post-backup entity recovered, hard-deleted entry gone (404), soft-deleted entry still hidden (404), sync_epoch rotated!
	_, ents := doJSON(t, ts2.Client(), "GET", ts2.URL+"/api/v1/archives/family/entities", sess.Token, nil)
	if len(ents["entities"].([]any)) != 1 {
		t.Fatalf("post-backup entity missing after restore: %+v", ents)
	}
	if c, _ := doJSON(t, ts2.Client(), "GET", ts2.URL+"/api/v1/archives/family/entries/"+hardID, sess.Token, nil); c != 404 {
		t.Fatalf("hard-deleted entry came back as ghost (%d)", c)
	}
	if c, _ := doJSON(t, ts2.Client(), "GET", ts2.URL+"/api/v1/archives/family/entries/"+softID, sess.Token, nil); c != 404 {
		t.Fatalf("soft-deleted entry reappeared (%d)", c)
	}
	var newEpoch string
	_ = sqlDB2.QueryRow(`SELECT value FROM server_meta WHERE key = 'sync_epoch'`).Scan(&newEpoch)
	if newEpoch == "" || newEpoch == oldEpoch {
		t.Fatalf("sync_epoch did not rotate on restore: old=%s new=%s", oldEpoch, newEpoch)
	}
	_ = json.Marshal
}

func TestRereviewB8AndB9_CLIFlagFormsTokenRevocationAndDisabledProtection(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	sqlDB := h.db.(*sql.DB)

	// Add a secondary token before DB loss / reclaim check.
	_, mint := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "api", "label": "old-tok", "archive_ids": []string{"*"}, "allowed_visibilities": []string{"family"}, "scopes": []string{"read"},
	})
	oldTok := mint["token"].(string)

	// Mark Alex disabled to verify reclaim protects disabled accounts without --enable.
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)
	_ = alexTok
	_, _ = sqlDB.Exec(`UPDATE users SET status = 'disabled' WHERE username = 'alex'`)

	cfg := config.Config{DataDir: dataDir}
	backupPath, _ := db.Backup(t.Context(), sqlDB, cfg.BackupsDir(), time.Now().UTC())
	ts.Close()
	_ = sqlDB.Close()

	bin := buildTestCLI(t)
	// Test documented Go flag orderings (-data X -username sam ...) AND positional forms!
	if out, err := exec.Command(bin, "reclaim", "-data", dataDir, "-username", "alex", "-password", "alex-new-pass-12").CombinedOutput(); err == nil {
		t.Fatalf("reclaim must refuse disabled account without --enable, output: %s", string(out))
	}
	if out, err := exec.Command(bin, "reclaim", "-data", dataDir, "-username", "alex", "-password", "alex-new-pass-12", "--enable").CombinedOutput(); err != nil {
		t.Fatalf("reclaim disabled user with --enable failed: %v\n%s", err, string(out))
	}
	if out, err := exec.Command(bin, "reclaim", "-data", dataDir, "-username", "sam", "-password", "sam-reclaimed-99", "--admin").CombinedOutput(); err != nil {
		t.Fatalf("reclaim -data X -username sam failed: %v\n%s", err, string(out))
	}
	if out, err := exec.Command(bin, "restore", "-data", dataDir, backupPath).CombinedOutput(); err != nil {
		t.Fatalf("restore -data X <backup> failed: %v\n%s", err, string(out))
	}

	// Verify old sessions & tokens were revoked by reclaiming Sam right now!
	if out, err := exec.Command(bin, "reclaim", "sam", "--data", dataDir, "--password", "sam-reclaimed-100", "--admin").CombinedOutput(); err != nil {
		t.Fatalf("reclaim positional failed: %v\n%s", err, string(out))
	}
	sqlDB2, _ := db.Open(cfg.DBPath())
	defer sqlDB2.Close()
	srv2 := NewServer(cfg, sqlDB2, auth.NewService(sqlDB2))
	ts2 := httptest.NewServer(srv2)
	defer ts2.Close()

	if c, _ := doJSON(t, ts2.Client(), "GET", ts2.URL+"/api/v1/me/profile", sess.Token, nil); c != 401 {
		t.Fatalf("old session stayed alive after reclaim (%d)", c)
	}
	if c, _ := doJSON(t, ts2.Client(), "GET", ts2.URL+"/api/v1/archives/family/entries", oldTok, nil); c != 401 {
		t.Fatalf("old API token stayed alive after reclaim (%d)", c)
	}
}

func TestRereviewB11AndB13_EncryptedEntriesAndRestorePermissions(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)
	sqlDB := h.db.(*sql.DB)

	// Seed an encrypted entry on disk + index via Reindex.
	archDir := filepath.Join(dataDir, "archives", "family")
	encID := uuid.Must(uuid.NewV7()).String()
	_, _, err := archive.WriteNewEntry(archDir, archive.EntryManifest{
		ID: encID, ArchiveID: uuid.Must(uuid.NewV7()).String(), Type: "text", Provenance: "typed", OwnerUsername: "sam", Visibility: "private",
		Encryption: &archive.EncryptionInfo{Mode: "age-scrypt-v1", PayloadRelpath: "payload.json.age"},
		Times: archive.TimesInfo{
			RecordedUTC: "2026-12-01T10:00:00Z", RecordedTimezone: "UTC",
			DateAbout: archive.DateAbout{DateSort: "2026-12-01", DateStart: "2026-12-01", DateEnd: "2026-12-01", Precision: "exact", Timezone: "UTC"},
		},
		Revision: archive.RevisionInfo{CreatedUTC: "2026-12-01T10:00:00Z", CreatedByUsername: "sam"},
	}, archive.EntryState{})
	if err != nil {
		t.Fatalf("WriteNewEntry enc: %v", err)
	}
	// Fix archive_id to real family archive ID on disk then reindex.
	var realArchID string
	_ = sqlDB.QueryRow(`SELECT id FROM archives WHERE slug = 'family'`).Scan(&realArchID)
	matches, _ := filepath.Glob(filepath.Join(archDir, "private", "sam", "2026", "*_"+encID, "entry.json"))
	raw, _ := os.ReadFile(matches[0])
	var em archive.EntryManifest
	_ = json.Unmarshal(raw, &em)
	em.ArchiveID = realArchID
	b, _ := archive.MarshalCanonical(em)
	_ = archive.WriteFileAtomic(matches[0], b, 0o644)
	_, _ = archive.Reindex(t.Context(), dataDir, sqlDB)

	// B11: PATCH, Draft Done, and Share on encrypted entry MUST all fail (400).
	if c, _ := doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+encID, sess.Token, map[string]any{
		"expected_revision": 1, "body": "plaintext leak",
	}); c != 400 {
		t.Fatalf("PATCH encrypted entry expected 400, got %d", c)
	}
	_, encDrRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", sess.Token, map[string]any{
		"record_type": "entry", "target_id": encID,
		"content": map[string]any{"expected_revision": 1, "body": "plaintext via draft done"},
	})
	if cDone, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts/"+encDrRes["id"].(string)+"/done", sess.Token, nil); cDone != 400 {
		t.Fatalf("Draft Done on encrypted entry expected 400, got %d", cDone)
	}
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+encID+"/share", sess.Token, map[string]any{
		"visibility": "family", "expected_revision": 1,
	}); c != 400 {
		t.Fatalf("Share encrypted entry expected 400, got %d", c)
	}

	// B13: Non-admin Alex soft-deletes her own private entry -> Alex CAN restore it (200); Admin Sam CAN restore it (200, status only);
	// another non-admin OR family-only admin token gets 404!
	_, alexE := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", alexTok, map[string]any{
		"type": "text", "visibility": "private", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-07"}}, "title": "Alex Secret",
	})
	alexEntID := alexE["id"].(string)
	doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/entries/"+alexEntID, alexTok, nil)

	// Family-only admin token MUST NOT restore another user's private entry -> 404!
	_, famAdmMint := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "api", "label": "fam-admin", "archive_ids": []string{"*"}, "allowed_visibilities": []string{"family"}, "scopes": []string{"write", "read"},
	})
	famAdmTok := famAdmMint["token"].(string)
	if cFamAdm, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+alexEntID+"/restore", famAdmTok, nil); cFamAdm != 404 {
		t.Fatalf("family-only admin token restoring private entry expected 404, got %d", cFamAdm)
	}

	// 1. Owner Alex restores her own private deleted entry (even though non-admin!).
	cOwn, ownRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+alexEntID+"/restore", alexTok, nil)
	if cOwn != 200 || ownRes["status"] != "restored" {
		t.Fatalf("owner Alex failed to restore her own soft-deleted private entry: %d (%+v)", cOwn, ownRes)
	}

	// 2. Soft-delete again -> Admin Sam CANNOT restore Alex's private entry (404 per R4-P6),
	// whereas Admin Sam CAN restore Alex's soft-deleted family entry (200 with {status,id}).
	doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/entries/"+alexEntID, alexTok, nil)
	if cAdmPriv, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+alexEntID+"/restore", sess.Token, nil); cAdmPriv != 404 {
		t.Fatalf("admin restore of private entry expected 404 (R4-P6), got %d", cAdmPriv)
	}
	_, alexFam := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", alexTok, map[string]any{
		"type": "text", "visibility": "family", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-07"}}, "title": "Alex Family Entry",
	})
	alexFamID := alexFam["id"].(string)
	doJSON(t, client, "DELETE", ts.URL+"/api/v1/archives/family/entries/"+alexFamID, alexTok, nil)
	cAdm, admRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+alexFamID+"/restore", sess.Token, nil)
	if cAdm != 200 || len(admRes) != 2 || admRes["status"] != "restored" {
		t.Fatalf("admin restore of family entry expected 200 with only {status,id}, got %d (%+v)", cAdm, admRes)
	}
}

func TestRereviewB12_FullRouteMatrixScopeKindVisibility(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	client := ts.Client()
	alexTok := inviteAlexToFamily(t, client, ts.URL, sess.Token)
	sqlDB := h.db.(*sql.DB)

	// Seed Sam's private entity, Sam's private shared event, family entry, and a second archive.
	_, samEntRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", sess.Token, map[string]any{
		"kind": "person", "visibility": "private", "name": "Sam Private Ent",
	})
	samEntID := samEntRes["id"].(string)
	_, samEvRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/shared-events", sess.Token, map[string]any{
		"visibility": "private", "title": "Sam Private Event", "date_sort": "2026-12-01",
	})
	samEvID := samEvRes["id"].(string)
	_, samPrivEntry := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "text", "visibility": "private", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-03"}}, "title": "Sam Private Entry",
	})
	samPrivEntryID := samPrivEntry["id"].(string)
	_, famEntry := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries", sess.Token, map[string]any{
		"type": "text", "visibility": "family", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-03"}}, "title": "Family Entry",
	})
	famEntryID := famEntry["id"].(string)
	_, secondArch := doJSON(t, client, "POST", ts.URL+"/api/v1/archives", sess.Token, map[string]any{
		"slug": "other", "title": "Other", "kind": "personal",
	})
	otherArchID := secondArch["id"].(string)
	_, samDraftRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", sess.Token, map[string]any{
		"record_type": "entry", "content": map[string]any{"type": "text", "visibility": "family", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-04"}}, "title": "Sam Draft"},
	})
	samDraftID := samDraftRes["id"].(string)

	// Mint scoped tokens for Sam:
	// 1. read-only token
	_, readMint := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "api", "label": "read-only", "archive_ids": []string{"*"}, "allowed_visibilities": []string{"family", "public"}, "scopes": []string{"read"},
	})
	readTok := readMint["token"].(string)

	// 2. draft-only token
	_, draftMint := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "mcp", "label": "draft-only", "archive_ids": []string{"*"}, "allowed_visibilities": []string{"family"}, "scopes": []string{"draft"},
	})
	draftTok := draftMint["token"].(string)

	// 3. write family-only token (NO private visibility!)
	_, famWriteMint := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "api", "label": "fam-write", "archive_ids": []string{"*"}, "allowed_visibilities": []string{"family"}, "scopes": []string{"read", "write"},
	})
	famWriteTok := famWriteMint["token"].(string)

	// 4. archive-limited write token (ONLY otherArchID)
	_, archLimMint := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/tokens", sess.Token, map[string]any{
		"kind": "api", "label": "other-only", "archive_ids": []string{otherArchID}, "allowed_visibilities": []string{"family", "private"}, "scopes": []string{"read", "write"},
	})
	archLimTok := archLimMint["token"].(string)

	// --- Sweep read-only token: MUST allow GET reads, MUST reject EVERY mutating route (403) ---
	for _, getPath := range []string{
		"/api/v1/archives",
		"/api/v1/archives/family/preferences",
		"/api/v1/archives/family/display-defaults",
		"/api/v1/archives/family/entities",
		"/api/v1/archives/family/entity-links",
		"/api/v1/archives/family/shared-events",
		"/api/v1/archives/family/entries",
		"/api/v1/archives/family/entries/" + famEntryID,
		"/api/v1/archives/family/drafts",
		"/api/v1/archives/family/timeline/wall",
		"/api/v1/archives/family/timeline/dial?year=2026",
		"/api/v1/archives/family/world/2026-12-03",
	} {
		if c, _ := doJSON(t, client, "GET", ts.URL+getPath, readTok, nil); c != 200 {
			t.Fatalf("read-only token GET %s expected 200, got %d", getPath, c)
		}
	}
	readMutations := []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/archives", map[string]any{"slug": "badnew", "kind": "personal"}},
		{"PUT", "/api/v1/archives/family/preferences", map[string]any{"theme": "dark"}},
		{"PUT", "/api/v1/archives/family/display-defaults", map[string]any{"theme": "dark"}},
		{"POST", "/api/v1/archives/family/export/folder", map[string]any{"scope": "family"}},
		{"POST", "/api/v1/archives/family/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "Bad"}},
		{"POST", "/api/v1/archives/family/entities/" + samEntID + "/make-archive-wide", nil},
		{"POST", "/api/v1/archives/family/entity-links", map[string]any{"from_entity_id": samEntID, "to_entity_id": samEntID, "relation": "self"}},
		{"POST", "/api/v1/archives/family/shared-events", map[string]any{"visibility": "archive", "title": "Bad", "date_sort": "2026-12-01"}},
		{"POST", "/api/v1/archives/family/shared-events/" + samEvID + "/make-archive-wide", nil},
		{"POST", "/api/v1/archives/family/entries", map[string]any{"type": "text", "visibility": "family", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-03"}}}},
		{"PATCH", "/api/v1/archives/family/entries/" + famEntryID, map[string]any{"expected_revision": 1, "title": "No"}},
		{"DELETE", "/api/v1/archives/family/entries/" + famEntryID, nil},
		{"POST", "/api/v1/archives/family/entries/" + famEntryID + "/restore", nil},
		{"POST", "/api/v1/archives/family/entries/" + famEntryID + "/share", map[string]any{"visibility": "public", "expected_revision": 1}},
		{"POST", "/api/v1/archives/family/entries/" + famEntryID + "/pins", map[string]any{"world_item_id": "x"}},
		{"DELETE", "/api/v1/archives/family/entries/" + famEntryID + "/pins/x", nil},
		{"POST", "/api/v1/archives/family/drafts", map[string]any{"record_type": "entry", "content": map[string]any{"type": "text"}}},
		{"PUT", "/api/v1/archives/family/drafts/" + samDraftID, map[string]any{"content": map[string]any{"type": "text"}}},
		{"DELETE", "/api/v1/archives/family/drafts/" + samDraftID, nil},
		{"POST", "/api/v1/archives/family/drafts/" + samDraftID + "/done", nil},
	}
	for _, tc := range readMutations {
		if c, _ := doJSON(t, client, tc.method, ts.URL+tc.path, readTok, tc.body); c != 403 {
			t.Fatalf("read-only token %s %s expected 403, got %d", tc.method, tc.path, c)
		}
	}

	// --- Sweep draft-only token: drafts allowed (except /done), all other GET/writes forbidden ---
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", draftTok, map[string]any{
		"record_type": "entry", "content": map[string]any{"type": "text", "visibility": "family", "times": map[string]any{"date_about": map[string]any{"date_sort": "2026-12-03"}}},
	}); c != 201 {
		t.Fatalf("draft-only POST /drafts expected 201, got %d", c)
	}
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts/"+samDraftID+"/done", draftTok, nil); c != 403 {
		t.Fatalf("draft-only POST /drafts/done expected 403, got %d", c)
	}
	if c, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries", draftTok, nil); c != 403 {
		t.Fatalf("draft-only GET /entries expected 403, got %d", c)
	}
	if c, _ := doJSON(t, client, "PUT", ts.URL+"/api/v1/archives/family/preferences", draftTok, map[string]any{}); c != 403 {
		t.Fatalf("draft-only PUT /preferences expected 403, got %d", c)
	}

	// --- Sweep write family-only token (cannot create/promote/export private items) ---
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", famWriteTok, map[string]any{
		"kind": "person", "visibility": "private", "name": "Blocked Private Ent",
	}); c != 403 {
		t.Fatalf("family-only token creating private entity expected 403, got %d", c)
	}
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/shared-events", famWriteTok, map[string]any{
		"visibility": "private", "title": "Blocked Private Ev", "date_sort": "2026-12-01",
	}); c != 403 {
		t.Fatalf("family-only token creating private shared event expected 403, got %d", c)
	}
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities/"+samEntID+"/make-archive-wide", famWriteTok, nil); c != 404 {
		t.Fatalf("family-only token promoting private entity expected 404, got %d", c)
	}
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/shared-events/"+samEvID+"/make-archive-wide", famWriteTok, nil); c != 404 {
		t.Fatalf("family-only token promoting private event expected 404, got %d", c)
	}
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entity-links", famWriteTok, map[string]any{
		"from_entity_id": samEntID, "to_entity_id": samEntID, "relation": "self",
	}); c != 404 {
		t.Fatalf("family-only token linking private entity expected 404, got %d", c)
	}
	// Family-only token requesting private export MUST fail (403) and NEVER export Sam's private entry!
	if c, res := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/export/folder", famWriteTok, map[string]any{
		"scope": "private", "include_own_private": true,
	}); c != 403 {
		t.Fatalf("family-only token requesting private export expected 403, got %d (%+v)", c, res)
	}
	// Also test ExportFolder directly with AllowedVisibilities=['family']: must reject private scope!
	if _, err := export.ExportFolder(t.Context(), dataDir, sqlDB, "family", "sam", true, export.Options{
		Scope:               "private",
		IncludeOwnPrivate:   true,
		AllowedVisibilities: []string{"family"},
	}); err == nil {
		t.Fatalf("export.ExportFolder directly ignored AllowedVisibilities=[family] on private scope!")
	}
	_ = samPrivEntryID

	// --- Archive-restricted write token cannot create new archives (403) or access family archive (403) ---
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives", archLimTok, map[string]any{
		"slug": "another", "kind": "personal",
	}); c != 403 {
		t.Fatalf("archive-restricted token creating archive expected 403, got %d", c)
	}
	if c, _ := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries", archLimTok, nil); c != 403 {
		t.Fatalf("archive-restricted token reading unpermitted archive expected 403, got %d", c)
	}

	// Non-owner contributor (Alex) cannot PUT archive display-defaults or trigger family export (403).
	if c, _ := doJSON(t, client, "PUT", ts.URL+"/api/v1/archives/family/display-defaults", alexTok, map[string]any{}); c != 403 {
		t.Fatalf("contributor PUT display-defaults expected 403, got %d", c)
	}
	if c, _ := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/export/folder", alexTok, map[string]any{"scope": "family"}); c != 403 {
		t.Fatalf("contributor family export expected 403, got %d", c)
	}
}
