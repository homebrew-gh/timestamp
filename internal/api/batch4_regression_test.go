package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Step 1: entity=/people= filters and entity card counts must enforce entity visibility
// and e.encryption_mode = 'none'.
func TestBatch4EntityFiltersAndCardCountsRespectVisibilityAndEncryption(t *testing.T) {
	r := invStoreNewRig(t)

	// Create a private entity owned by sam and an archive-wide entity.
	code, privEnt := r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "Sam Private Person"})
	r.mustOK("create private entity", code, privEnt, 201)
	privEntID := privEnt["id"].(string)

	code, archEnt := r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "Grandma"})
	r.mustOK("create archive entity", code, archEnt, 201)
	archEntID := archEnt["id"].(string)

	// Create a family entry referencing sam's private entity (plant row directly to simulate legacy/stale state).
	famEntry := invP2DatedEntry(r, "Family Note", "2026-05-01")
	if _, err := r.db.Exec(`INSERT INTO entry_entities (entry_id, entity_id) VALUES (?, ?)`, famEntry, privEntID); err != nil {
		t.Fatal(err)
	}
	// Create an encrypted family entry referencing the archive entity.
	encEntry := invP2DatedEntry(r, "Encrypted Note", "2026-05-02")
	if _, err := r.db.Exec(`UPDATE entries SET encryption_mode = 'age-scrypt-v1' WHERE id = ?`, encEntry); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`INSERT INTO entry_entities (entry_id, entity_id) VALUES (?, ?)`, encEntry, archEntID); err != nil {
		t.Fatal(err)
	}

	// Add alex as a contributor who cannot see sam's private entity.
	_, alexTok := r.inviteMember("alex")

	// Alex filtering by sam's private entity ID must get 0 results across /entries, /view/entries, and search.
	for _, path := range []string{
		"/entries?entity=" + privEntID,
		"/view/entries?people=" + privEntID,
		"/entries?q=Family&entity=" + privEntID,
	} {
		code, body := r.doAs(alexTok, "GET", path, nil)
		if code != 200 {
			t.Fatalf("GET %s -> %d %v", path, code, body)
		}
		items, _ := body["entries"].([]any)
		if len(items) == 0 {
			items, _ = body["items"].([]any)
		}
		if len(items) != 0 {
			t.Errorf("GET %s leaked %d entries for another user's private entity", path, len(items))
		}
	}

	// Filtering by archive entity must exclude encrypted entries even for the owner.
	for _, path := range []string{
		"/entries?entity=" + archEntID,
		"/view/entries?people=" + archEntID,
		"/entries?q=Encrypted&entity=" + archEntID,
	} {
		code, body := r.doAs(r.tok, "GET", path, nil)
		if code != 200 {
			t.Fatalf("GET %s -> %d %v", path, code, body)
		}
		items, _ := body["entries"].([]any)
		if len(items) == 0 {
			items, _ = body["items"].([]any)
		}
		if len(items) != 0 {
			t.Errorf("GET %s included %d encrypted entry/entries", path, len(items))
		}
	}

	// Entity card figure "Entries" must exclude encrypted entries.
	ref := fmt.Sprintf("timestamp:entity:%s", archEntID)
	code, card := r.doRoot(r.tok, "GET", "/api/v1/cards/"+ref, nil)
	if code != 200 {
		t.Fatalf("GET card %s -> %d %v", ref, code, card)
	}
	figs, _ := card["figures"].([]any)
	if len(figs) != 1 || figs[0].(map[string]any)["value"] != "0" {
		t.Errorf("entity card counted encrypted entry: figures=%+v, want Entries=0", figs)
	}

	// Smoke race check: concurrent SetTranscription and GET /view/capabilities.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if i%2 == 0 {
				r.srv.SetTranscription("http://127.0.0.1:9999", true, false)
			} else {
				r.srv.SetTranscription("", false, false)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_, _ = r.doAs(r.tok, "GET", "/view/capabilities", nil)
		}
	}()
	wg.Wait()
}

// Step 4: buildCaptionsVTT resets cueEnd when opening a new cue; notification PUT
// re-validates config and clears verified_utc when kind changes; createArchiveRecord
// rolls back newly created disk dir on DB failure.
func TestBatch4VTTCueEndNotificationPUTAndArchiveRollback(t *testing.T) {
	// 1. buildCaptionsVTT cueEnd reset when second cue has shorter/earlier end time.
	words := []suppliedTranscriptWord{
		{Word: "one", Start: 0, End: 10},
		{Word: "two", Start: 8, End: 9},
	}
	vtt := buildCaptionsVTT("one two", words, nil)
	if !strings.Contains(vtt, "00:00:08.000 --> 00:00:09.000\ntwo") {
		t.Errorf("buildCaptionsVTT failed to reset cueEnd on new cue:\n%s", vtt)
	}

	// 2. Notification PUT kind change clears verified_utc and rejects incompatible config.
	r := invStoreNewRig(t)
	code, created := r.doRoot(r.tok, "POST", "/api/v1/me/notifications/channels", map[string]any{
		"kind":   "webhook",
		"label":  "hook",
		"events": []string{"legacy_request"},
		"config": map[string]any{"url": "https://example.com/hook"},
	})
	if code != http.StatusCreated {
		t.Fatalf("create webhook channel: %d %v", code, created)
	}
	chID := created["id"].(string)
	verAt := r.srv.now().UTC().Format(time.RFC3339)
	if _, err := r.db.Exec(`UPDATE notification_channels SET verified_utc = ? WHERE id = ?`, verAt, chID); err != nil {
		t.Fatal(err)
	}
	// Changing kind from webhook to email without supplying email config must fail 400.
	badCode, badRes := r.doRoot(r.tok, "PUT", "/api/v1/me/notifications/channels/"+chID, map[string]any{
		"kind": "email",
	})
	if badCode != http.StatusBadRequest {
		t.Errorf("PUT kind webhook->email with webhook config -> %d %v, want 400", badCode, badRes)
	}
	// Changing config URL must clear verified_utc.
	okCode, okRes := r.doRoot(r.tok, "PUT", "/api/v1/me/notifications/channels/"+chID, map[string]any{
		"config": map[string]any{"url": "https://example.com/hook2"},
	})
	if okCode != http.StatusOK {
		t.Fatalf("PUT webhook url -> %d %v", okCode, okRes)
	}
	if okRes["verified_utc"] != nil {
		t.Errorf("expected verified_utc cleared after config change, got %v", okRes["verified_utc"])
	}

	// 3. createArchiveRecord rolls back newly created disk directory when DB insert fails.
	badSlug := "rollback-test-" + uuid.NewString()[:8]
	badOwner := "nonexistent-user-id"
	if _, err := r.srv.createArchiveRecord(context.Background(), badSlug, "Rollback", "family", true, badOwner, "ghost"); err == nil {
		t.Fatalf("expected createArchiveRecord to fail on invalid owner FK")
	}
	archDir := filepath.Join(r.dataDir, "archives", badSlug)
	if _, err := os.Stat(archDir); !os.IsNotExist(err) {
		t.Errorf("createArchiveRecord left orphan disk dir %s after DB failure", archDir)
	}
}
