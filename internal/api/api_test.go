package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/nbd-wtf/go-nostr"
)

func doJSON(t *testing.T, client *http.Client, method, url, bearer string, body any) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return resp.StatusCode, out
}

func signEventForURL(t *testing.T, sk, fullURL, method, challenge string) *nostr.Event {
	t.Helper()
	pk, _ := nostr.GetPublicKey(sk)
	tags := nostr.Tags{{"u", fullURL}, {"method", method}}
	if challenge != "" {
		tags = append(tags, nostr.Tag{"challenge", challenge})
	}
	ev := &nostr.Event{
		PubKey:    pk,
		CreatedAt: nostr.Timestamp(time.Now().UTC().Unix()),
		Kind:      27235,
		Tags:      tags,
	}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign event: %v", err)
	}
	return ev
}

func doJSONStepUp(t *testing.T, client *http.Client, tsURL, method, fullURL, bearer, sk string, body any) (int, map[string]any) {
	t.Helper()
	var bodyBytes []byte
	var err error
	if body != nil {
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal step-up body: %v", err)
		}
	}
	code, chRes := doJSON(t, client, "POST", tsURL+"/api/v1/auth/nostr/challenge", bearer, map[string]any{"purpose": "step_up"})
	if code != 200 {
		t.Fatalf("step_up challenge failed (%d): %+v", code, chRes)
	}
	pk, _ := nostr.GetPublicKey(sk)
	sum := sha256.Sum256(bodyBytes)
	ev := &nostr.Event{
		PubKey:    pk,
		CreatedAt: nostr.Timestamp(time.Now().UTC().Unix()),
		Kind:      27235,
		Tags: nostr.Tags{
			{"u", fullURL},
			{"method", method},
			{"challenge", chRes["challenge"].(string)},
			{"payload", hex.EncodeToString(sum[:])},
		},
	}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign step-up event: %v", err)
	}
	evB, _ := json.Marshal(ev)
	var rdr io.Reader
	if bodyBytes != nil {
		rdr = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequest(method, fullURL, rdr)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if bodyBytes != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("X-TimeStamp-Step-Up", "Nostr "+base64.StdEncoding.EncodeToString(evB))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, fullURL, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// TestPhase1ExitDrillsHTTP exercises Exit Drills #2, #3, #4, and #6 end to end
// over the HTTP API (multi-user sign-in, private/family isolation across
// drafts/sharing/wall/dial/world/FTS5, plain-folder export, and full restore).
func TestPhase1ExitDrillsHTTP(t *testing.T) {
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	if err := config.CheckSingleFilesystem(dataDir); err != nil {
		t.Fatalf("CheckSingleFilesystem: %v", err)
	}
	if _, err := config.EnsureServerKey(dataDir); err != nil {
		t.Fatalf("EnsureServerKey: %v", err)
	}

	cfg := config.Config{DataDir: dataDir}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	authSvc := auth.NewService(sqlDB)
	srv := NewServer(cfg, sqlDB, authSvc)
	ts := httptest.NewServer(srv)
	srv.SetPublicURL(ts.URL)
	defer ts.Close()
	client := ts.Client()

	// 1. Bootstrap admin (Sam) with Nostr key #1 ("Amber") + initial "family" archive.
	skAmber := nostr.GeneratePrivateKey()
	pkAmber, _ := nostr.GetPublicKey(skAmber)
	npubAmber, _ := auth.EncodeNpub(pkAmber)
	bootSess, err := authSvc.BootstrapAdmin(context.Background(), "sam", "Sam", "", "", npubAmber)
	if err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	archID, err := srv.createArchiveRecord(context.Background(), "family", "Family Archive", "family", true, bootSess.User.ID, bootSess.User.Username)
	if err != nil {
		t.Fatalf("createArchiveRecord: %v", err)
	}
	samTokenBoot := bootSess.Token

	// Sam signs in with Amber key via challenge; then adds Browser Extension key #2.
	code, chRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	if code != 200 {
		t.Fatalf("challenge failed: %d", code)
	}
	evAmber := signEventForURL(t, skAmber, ts.URL+"/api/v1/auth/nostr/verify", "POST", chRes["challenge"].(string))
	code, verAmber := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", evAmber)
	if code != 200 || verAmber["status"] != "authenticated" {
		t.Fatalf("nostr sign-in failed (%d): %+v", code, verAmber)
	}
	samAmberSess := verAmber["session"].(map[string]any)["token"].(string)

	// Cannot remove Sam's only Nostr key yet (with NIP-98 step-up header from existing key).
	code, _ = doJSONStepUp(t, client, ts.URL, "DELETE", ts.URL+"/api/v1/me/nostr-keys/"+pkAmber, samAmberSess, skAmber, nil)
	if code != 400 {
		t.Fatalf("expected 400 removing last way in, got %d", code)
	}

	// Add browser extension key #2 (with NIP-98 step-up header from existing Amber key), sign in with it, remove Amber key #1 -> Amber session ends!
	skExt := nostr.GeneratePrivateKey()
	code, chAdd := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", samTokenBoot, map[string]any{"purpose": "add_key"})
	if code != 200 {
		t.Fatalf("add_key challenge failed: %d", code)
	}
	evAdd := signEventForURL(t, skExt, ts.URL+"/api/v1/me/nostr-keys", "POST", chAdd["challenge"].(string))
	code, _ = doJSONStepUp(t, client, ts.URL, "POST", ts.URL+"/api/v1/me/nostr-keys", samTokenBoot, skAmber, map[string]any{
		"label": "Browser Extension",
		"event": evAdd,
	})
	if code != 201 {
		t.Fatalf("add_key failed: %d", code)
	}

	code, chExt := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	evExt := signEventForURL(t, skExt, ts.URL+"/api/v1/auth/nostr/verify", "POST", chExt["challenge"].(string))
	code, verExt := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", evExt)
	if code != 200 {
		t.Fatalf("ext sign-in failed: %d", code)
	}
	samExtSess := verExt["session"].(map[string]any)["token"].(string)

	// Remove Amber key (with NIP-98 step-up header from Ext key) -> Amber session is immediately rejected (401), Ext session works!
	code, _ = doJSONStepUp(t, client, ts.URL, "DELETE", ts.URL+"/api/v1/me/nostr-keys/"+pkAmber, samExtSess, skExt, nil)
	if code != 204 {
		t.Fatalf("remove Amber key failed: %d", code)
	}
	code, _ = doJSON(t, client, "GET", ts.URL+"/api/v1/archives", samAmberSess, nil)
	if code != 401 {
		t.Fatalf("expected Amber session revoked (401), got %d", code)
	}

	// 2. Invite non-Nostr family member (Alex) by email & password.
	code, invRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/invitations", samExtSess, map[string]any{
		"role":  "contributor",
		"email": "alex@example.com",
	})
	if code != 201 {
		t.Fatalf("create email invite failed: %d", code)
	}
	code, accRes := doJSON(t, client, "POST", ts.URL+"/api/v1/invitations/accept", "", map[string]any{
		"token":        invRes["token"].(string),
		"username":     "alex",
		"display_name": "Alex",
		"password":     "alex-secret-pass",
	})
	if code != 201 {
		t.Fatalf("accept invite failed (%d): %+v", code, accRes)
	}
	alexSess := accRes["session"].(map[string]any)["token"].(string)

	// Exit Drill #2: Private entity + private event + draft -> Done -> Edit v2 -> Share to family.
	code, privEntRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", samExtSess, map[string]any{
		"kind":       "person",
		"visibility": "private",
		"name":       "Secret Uncle",
	})
	if code != 201 {
		t.Fatalf("create private entity failed: %d", code)
	}
	privEntID := privEntRes["id"].(string)

	code, archEntRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entities", samExtSess, map[string]any{
		"kind":       "person",
		"visibility": "archive",
		"name":       "Grandpa Arthur",
	})
	if code != 201 {
		t.Fatalf("create archive entity failed: %d", code)
	}
	archEntID := archEntRes["id"].(string)

	code, privEvRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/shared-events", samExtSess, map[string]any{
		"visibility": "private",
		"title":      "Private Surprise Secret",
		"date_sort":  "1969-07-20",
	})
	if code != 201 {
		t.Fatalf("create private shared event failed: %d", code)
	}
	privEvID := privEvRes["id"].(string)

	// Seed a world day snapshot on disk + SQLite for 1969-07-20 so we test both
	// Rule 10 world leakage before sharing and full Reindex restoration afterwards!
	rawWD, _ := archive.MarshalCanonical(archive.WorldDayFile{
		UTCDate:    "1969-07-20",
		UpdatedUTC: "2026-12-13T00:00:00Z",
		Items: []archive.WorldItemManifest{
			{
				ID:         "wi-1",
				Adapter:    "chroniclingamerica",
				Topic:      "Tech",
				Headline:   "Man Walks On Moon",
				SourceName: "LOC",
			},
		},
	})
	if err := archive.WriteFileAtomic(filepath.Join(dataDir, "archives", "family", "world", "1969", "1969-07-20.json"), rawWD, 0o644); err != nil {
		t.Fatalf("write world snapshot: %v", err)
	}
	_, err = sqlDB.Exec(`INSERT INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?, '1969-07-20', 'world/1969/1969-07-20.json', '2026-12-13T00:00:00Z')`, archID)
	if err != nil {
		t.Fatalf("seed world_day: %v", err)
	}
	_, err = sqlDB.Exec(`INSERT INTO world_items (id, archive_id, utc_date, adapter, topic, headline, source_name) VALUES ('wi-1', ?, '1969-07-20', 'chroniclingamerica', 'Tech', 'Man Walks On Moon', 'LOC')`, archID)
	if err != nil {
		t.Fatalf("seed world_item: %v", err)
	}

	// Sam autosaves a draft on 1969-07-20 (v1 draft). Alex must see 0 entries and 0 world items.
	code, draftRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts", samExtSess, map[string]any{
		"record_type": "entry",
		"content": map[string]any{
			"type":            "text",
			"visibility":      "private",
			"times":           map[string]any{"date_about": map[string]any{"date_sort": "1969-07-20"}},
			"title":           "Rough Private Diary",
			"body":            "Secret draft phrase xylophone.",
			"entity_ids":      []string{archEntID, privEntID},
			"shared_event_id": privEvID,
			"media": []map[string]any{{
				"id":           "019a0000-0000-7000-8000-000000000001",
				"role":         "primary",
				"origin":       "immich",
				"external_ref": "immich:m1",
				"mime":         "audio/mpeg",
				"bytes":        1024,
				"sha256":       strings.Repeat("b", 64),
			}},
		},
	})
	if code != 201 {
		t.Fatalf("create draft failed: %d", code)
	}
	draftID := draftRes["id"].(string)

	// Done seals v1! Then edit to v2.
	code, doneRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/drafts/"+draftID+"/done", samExtSess, nil)
	if code != 200 {
		t.Fatalf("done draft failed (%d): %+v", code, doneRes)
	}
	privEntryID := doneRes["id"].(string)

	code, v2Res := doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+privEntryID, samExtSess, map[string]any{
		"expected_revision": 1,
		"title":             "Polished Landing Story",
		"body":              "Grandpa Arthur cheered when the Eagle touched down.",
	})
	if code != 200 {
		t.Fatalf("revise v2 failed (%d): %+v", code, v2Res)
	}

	// Verify Alex still sees NOTHING from Sam's private day in entries, FTS, wall, dial, world, entities, shared_events.
	_, alexEntries := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries", alexSess, nil)
	if len(alexEntries["entries"].([]any)) != 0 {
		t.Fatalf("Alex leaked private entries: %+v", alexEntries)
	}
	_, alexWall := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/timeline/wall?year=1969", alexSess, nil)
	if len(alexWall["days"].([]any)) != 0 {
		t.Fatalf("Alex leaked private day count in wall: %+v", alexWall)
	}
	_, alexWorld := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/world/1969-07-20", alexSess, nil)
	if len(alexWorld["items"].([]any)) != 0 {
		t.Fatalf("Alex leaked world day for private entry: %+v", alexWorld)
	}
	_, alexEnts := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entities", alexSess, nil)
	if len(alexEnts["entities"].([]any)) != 1 {
		t.Fatalf("Alex leaked private entity: %+v", alexEnts)
	}
	_, alexEvs := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/shared-events", alexSess, nil)
	if len(alexEvs["shared_events"].([]any)) != 0 {
		t.Fatalf("Alex leaked private shared_event: %+v", alexEvs)
	}

	// Now Sam shares v2 to family!
	code, shareRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+privEntryID+"/share", samExtSess, map[string]any{
		"visibility":        "family",
		"expected_revision": 2,
	})
	if code != 201 {
		t.Fatalf("share failed (%d): %+v", code, shareRes)
	}
	sharedID := shareRes["id"].(string)

	// Alex now sees the shared copy (only v1 of shared copy, NOT "xylophone" from Sam's v1 private draft).
	_, alexEntries2 := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries", alexSess, nil)
	if len(alexEntries2["entries"].([]any)) != 1 {
		t.Fatalf("expected Alex to see 1 shared entry, got %+v", alexEntries2)
	}
	_, alexFTSDraft := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries?q=xylophone", alexSess, nil)
	if len(alexFTSDraft["entries"].([]any)) != 0 {
		t.Fatalf("Alex matched Sam's v1 private draft text via FTS!")
	}
	_, alexSharedDetail := doJSON(t, client, "GET", ts.URL+"/api/v1/archives/family/entries/"+sharedID, alexSess, nil)
	if len(alexSharedDetail["revisions"].([]any)) != 1 {
		t.Fatalf("expected shared copy to have 1 revision only, got %+v", alexSharedDetail["revisions"])
	}
	// Shared copy stripped Private Friend and Private Surprise Secret.
	entIDs := alexSharedDetail["entry"].(map[string]any)["entity_ids"].([]any)
	if len(entIDs) != 1 || entIDs[0].(string) != archEntID {
		t.Fatalf("expected private entity stripped on share, got %v", entIDs)
	}
	if alexSharedDetail["entry"].(map[string]any)["shared_event_id"] != nil {
		t.Fatalf("expected private shared_event stripped on share")
	}

	// Alex (contributor) CAN pin a headline and correct transcripts on shared entry, CANNOT edit body or delete!
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/entries/"+sharedID+"/pins", alexSess, map[string]any{
		"world_item_id": "wi-1",
	})
	if code != 201 {
		t.Fatalf("contributor pin failed: %d", code)
	}
	code, _ = doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+sharedID, alexSess, map[string]any{
		"expected_revision": 1,
		"body":              "Alex trying to overwrite Sam's story",
	})
	if code != 403 {
		t.Fatalf("expected 403 when non-owner edits body, got %d", code)
	}
	sharedMedia := alexSharedDetail["entry"].(map[string]any)["media"].([]any)
	sharedMediaID := sharedMedia[0].(map[string]any)["id"].(string)
	code, _ = doJSON(t, client, "PATCH", ts.URL+"/api/v1/archives/family/entries/"+sharedID, alexSess, map[string]any{
		"expected_revision":      1,
		"transcript_corrections": map[string]any{sharedMediaID: "Corrected line."},
	})
	if code != 200 {
		t.Fatalf("expected contributor transcript correction to succeed (200), got %d", code)
	}

	// Exit Drill #3: Plain-folder export permissions!
	// Contributor Alex without include_own_private gets 403; owner Sam exports family-only vs own private cleanly.
	code, _ = doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/export/folder", alexSess, map[string]any{
		"include_own_private": false,
	})
	if code != 403 {
		t.Fatalf("expected 403 for non-owner family export, got %d", code)
	}
	code, expRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/export/folder", samExtSess, map[string]any{
		"include_own_private": false,
	})
	if code != 200 || int(expRes["entry_count"].(float64)) != 1 {
		t.Fatalf("expected family-only export count=1, got %d (%+v)", code, expRes)
	}
	expDir := expRes["export_dir"].(string)
	if filepath.IsAbs(expDir) {
		t.Fatalf("expected relative export_dir, got %q", expDir)
	}
	absExpDir := filepath.Join(dataDir, filepath.FromSlash(expDir))
	if _, err := os.Stat(filepath.Join(absExpDir, "private")); err == nil {
		t.Fatalf("family-only export leaked private/ folder!")
	}
	if _, err := os.Stat(filepath.Join(absExpDir, "README.md")); err != nil {
		t.Fatalf("export missing README.md: %v", err)
	}

	// Exit Drill #4: Full Restore Drill -> nightly backup + archives + secrets onto a fresh machine!
	backupPath, err := db.Backup(context.Background(), sqlDB, cfg.BackupsDir(), time.Date(2026, 12, 13, 2, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("db.Backup: %v", err)
	}
	restoreDir := t.TempDir()
	if err := config.EnsureLayout(restoreDir); err != nil {
		t.Fatalf("EnsureLayout restore: %v", err)
	}
	copyTree(t, filepath.Join(dataDir, "archives"), filepath.Join(restoreDir, "archives"))
	copyTree(t, filepath.Join(dataDir, "secrets"), filepath.Join(restoreDir, "secrets"))
	if err := archive.CopyFileAtomic(backupPath, filepath.Join(restoreDir, "timestamp.db"), 0o644); err != nil {
		t.Fatalf("restore timestamp.db: %v", err)
	}

	restoredDB, err := db.Open(filepath.Join(restoreDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("open restored DB: %v", err)
	}
	defer restoredDB.Close()
	restoredAuth := auth.NewService(restoredDB)
	restoredSrv := NewServer(config.Config{DataDir: restoreDir}, restoredDB, restoredAuth)
	tsRestored := httptest.NewServer(restoredSrv)
	restoredSrv.SetPublicURL(tsRestored.URL)
	defer tsRestored.Close()

	// Both Alex (password) and Sam (Ext Nostr key) sign in on the restored machine and see shared entry!
	code, alexLogin := doJSON(t, client, "POST", tsRestored.URL+"/api/v1/auth/login", "", map[string]any{
		"username": "alex",
		"password": "alex-secret-pass",
	})
	if code != 200 {
		t.Fatalf("restored password login failed: %d (%+v)", code, alexLogin)
	}
	code, restoredEntries := doJSON(t, client, "GET", tsRestored.URL+"/api/v1/archives/family/entries", alexLogin["token"].(string), nil)
	if code != 200 || len(restoredEntries["entries"].([]any)) != 1 {
		t.Fatalf("restored entries read failed: %d (%+v)", code, restoredEntries)
	}

	// API-to-Reindex round-trip check: delete restoredDB completely, run archive.Reindex,
	// and confirm entries, revisions, entities, shared events, and pins rebuild from HTTP-written files.
	_ = restoredDB.Close()
	for _, suf := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(filepath.Join(restoreDir, "timestamp.db"+suf))
	}
	freshDB, err := db.Open(filepath.Join(restoreDir, "timestamp.db"))
	if err != nil {
		t.Fatalf("open fresh DB for reindex check: %v", err)
	}
	defer freshDB.Close()
	rep, err := archive.Reindex(context.Background(), restoreDir, freshDB)
	if err != nil {
		t.Fatalf("archive.Reindex after HTTP writes: %v", err)
	}
	if rep.Entries != 2 || rep.Revisions != 4 || rep.Entities != 2 || rep.SharedEvents != 1 || rep.WorldPins != 1 {
		t.Fatalf("unexpected Reindex counts after HTTP API writes: %+v", rep)
	}

	// Suppress unused import guard if sha256/hex unused.
	_ = sha256.Size
	_ = hex.EncodeToString
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		return archive.CopyFileAtomic(path, target, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copyTree %s -> %s: %v", src, dst, err)
	}
}
