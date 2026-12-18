package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/ots"
)

func TestP2UploadAttachDBFailureRollsBackStagingFile(t *testing.T) {
	e := invP2UpSetup(t)
	jpg := invP2UpJPEG(t, 42)
	id := e.mustUpload("[P2-REG]", "family", e.r.tok, "rollback.jpg", jpg)
	stagingBefore := e.stagingFile(id)
	if stagingBefore == "" {
		t.Fatalf("expected staging file before attach")
	}
	treeBefore := e.archivesHash()

	if _, err := e.r.db.Exec(`CREATE TRIGGER trig_fail_entry_insert BEFORE INSERT ON entries BEGIN SELECT RAISE(ABORT, 'injected attach failure'); END`); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{
		"type": "photo", "visibility": "family",
		"times": map[string]any{"date_about": map[string]any{"date_sort": "2026-05-01"}},
		"media": []any{map[string]any{"upload_id": id, "role": "primary"}},
	})
	res := e.send("POST", "/api/v1/archives/family/entries", e.r.tok, map[string]string{"Content-Type": "application/json"}, b)
	_, _ = e.r.db.Exec(`DROP TRIGGER IF EXISTS trig_fail_entry_insert`)
	if res.code != 500 {
		t.Fatalf("expected 500 on injected DB failure, got %s", res)
	}

	if d := invPrivTreeDiff(treeBefore, e.archivesHash()); len(d) > 0 {
		t.Fatalf("archives/ mutated after attach DB failure: %v", d)
	}
	if _, err := os.Stat(stagingBefore); err != nil {
		t.Fatalf("staging file %s was lost on attach rollback: %v", stagingBefore, err)
	}
	if st, _, _, _ := e.uploadRow(id); st != "complete" {
		t.Fatalf("upload status after attach rollback = %q, want complete", st)
	}
}

func TestP2CleanupProtectsDraftUploadsAndRemovesStaleOrphans(t *testing.T) {
	e := invP2UpSetup(t)
	now := e.r.srv.now().UTC()

	keepDraft := e.mustUpload("[P2-CLEAN]", "family", e.r.tok, "drafted.jpg", invP2UpJPEG(t, 10))
	dropExp := e.mustUpload("[P2-CLEAN]", "family", e.r.tok, "expired.jpg", invP2UpJPEG(t, 11))

	// Reference keepDraft in an open draft.
	draftBody, _ := json.Marshal(map[string]any{
		"record_type": "entry",
		"upload_ids":  []string{keepDraft},
		"content":     map[string]any{"visibility": "family"},
	})
	if res := e.send("POST", "/api/v1/archives/family/drafts", e.r.tok, map[string]string{"Content-Type": "application/json"}, draftBody); res.code != 201 {
		t.Fatalf("create draft: %s", res)
	}

	// Mark both uploads expired in SQLite.
	past := now.Add(-1 * time.Hour).Format(time.RFC3339)
	if _, err := e.r.db.Exec(`UPDATE uploads SET expires_utc = ? WHERE id IN (?, ?)`, past, keepDraft, dropExp); err != nil {
		t.Fatal(err)
	}

	// Plant 2 orphan files without DB rows: one 25h old (delete), one 1h old (keep).
	stagingDir := filepath.Join(e.r.dataDir, "staging", "uploads")
	oldOrphan := filepath.Join(stagingDir, uuid.NewString())
	newOrphan := filepath.Join(stagingDir, uuid.NewString())
	if err := os.WriteFile(oldOrphan, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newOrphan, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(oldOrphan, now.Add(-25*time.Hour), now.Add(-25*time.Hour))
	_ = os.Chtimes(newOrphan, now.Add(-1*time.Hour), now.Add(-1*time.Hour))

	pastStr := now.Format(time.RFC3339)
	if _, err := e.r.db.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES (?, 'cleanup', '{}', 'queued', 0, 1, ?, ?)`,
		uuid.NewString(), pastStr, pastStr,
	); err != nil {
		t.Fatal(err)
	}
	if err := e.r.srv.RunJobsUntilIdle(context.Background()); err != nil {
		t.Fatalf("RunJobsUntilIdle: %v", err)
	}

	if e.stagingFile(keepDraft) == "" || e.r.count(`SELECT COUNT(*) FROM uploads WHERE id = ?`, keepDraft) != 1 {
		t.Fatalf("draft-referenced expired upload was wrongly cleaned up")
	}
	if e.stagingFile(dropExp) != "" || e.r.count(`SELECT COUNT(*) FROM uploads WHERE id = ?`, dropExp) != 0 {
		t.Fatalf("unreferenced expired upload was not cleaned up")
	}
	if _, err := os.Stat(oldOrphan); !os.IsNotExist(err) {
		t.Fatalf("25h orphan staging file was not deleted")
	}
	if _, err := os.Stat(newOrphan); err != nil {
		t.Fatalf("1h orphan staging file should be preserved: %v", err)
	}
}

func TestP2OTSStampAndUpgradeLiveEqualsRebuilt(t *testing.T) {
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/digest":
			b, _ := io.ReadAll(r.Body)
			var dig [32]byte
			copy(dig[:], b)
			raw := ots.BuildTestPendingProof(dig, srvURL)
			p, _ := ots.Parse(raw)
			_, _ = w.Write(p.Ops)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/timestamp/"):
			_, _ = w.Write(ots.BuildTestBitcoinAttestation(850123))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	r := invStoreNewRig(t)
	r.srv.cfg.OTSEnabled = true
	r.srv.cfg.OTSCalendars = []string{srvURL}
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	e := r.mustCreate(map[string]any{"visibility": "family", "title": "ots test entry"})
	if err := r.srv.RunJobsUntilIdle(context.Background()); err != nil {
		t.Fatalf("RunJobsUntilIdle stamp/upgrade: %v", err)
	}
	var status string
	var block int64
	if err := r.db.QueryRow(`SELECT ots_status, COALESCE(ots_btc_block, 0) FROM entries WHERE id = ?`, e).Scan(&status, &block); err != nil {
		t.Fatal(err)
	}
	if status != "verified" || block != 850123 {
		t.Fatalf("expected verified OTS block 850123, got status=%q block=%d", status, block)
	}
	if _, err := os.Stat(filepath.Join(r.entryDir(e), "entry.json.ots")); err != nil {
		t.Fatalf("missing entry.json.ots: %v", err)
	}
	if diff := r.assertLiveEqualsRebuilt("P2-OTS"); diff != 0 {
		t.Fatalf("live != rebuilt after OTS verify (%d rows)", diff)
	}
}

func TestP2WorldCaptureAndFTSSyncLiveEqualsRebuilt(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0"?><rss><channel><title>Wire</title><item><title>Historic Orbit</title><description>Capsule splashed down</description></item></channel></rss>`)
	}))
	defer feed.Close()

	r := invStoreNewRig(t)
	r.srv.AllowOutboundHostForTest("127.0.0.1")

	code, _ := r.do("PUT", "/world/adapters", map[string]any{
		"adapters": []any{
			map[string]any{"adapter": "citadelwire", "enabled": true, "config": map[string]any{"url": feed.URL}},
		},
	})
	if code != 200 {
		t.Fatalf("PUT /world/adapters -> %d", code)
	}
	_ = r.mustCreate(map[string]any{
		"visibility": "family",
		"title":      "Day Note",
		"times":      map[string]any{"date_about": map[string]any{"date_sort": "2026-05-01"}},
	})
	nowStr := r.srv.now().UTC().Format(time.RFC3339)
	if _, err := r.db.Exec(
		`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES (?, 'world_capture', 'world_capture:2026-05-01', '{"utc_date":"2026-05-01"}', 'queued', 0, 2, ?, ?)`,
		uuid.NewString(), nowStr, nowStr,
	); err != nil {
		t.Fatal(err)
	}
	if err := r.srv.RunJobsUntilIdle(context.Background()); err != nil {
		t.Fatalf("RunJobsUntilIdle world_capture: %v", err)
	}
	var hits int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM entries_fts WHERE entries_fts MATCH 'Capsule'`).Scan(&hits); err != nil || hits != 1 {
		t.Fatalf("expected FTS world_text match after world_capture, hits=%d err=%v", hits, err)
	}
	if diff := r.assertLiveEqualsRebuilt("P2-WORLD"); diff != 0 {
		t.Fatalf("live != rebuilt after world_capture (%d rows)", diff)
	}
}

func TestP2EmailVerificationAndSharedCap(t *testing.T) {
	e := invP2MailNewEnv(t)
	pw := e.user("bob", "bob-init@example.com", true, true)
	lr := e.login("bob", pw, "198.51.100.1", nil, false)
	if lr.code != 200 {
		t.Fatalf("login bob -> %d %s", lr.code, lr.raw)
	}
	var sessCookie *http.Cookie
	for _, c := range lr.cookies {
		if c.Name == "timestamp_session" {
			sessCookie = c
			break
		}
	}
	if sessCookie == nil {
		t.Fatalf("expected timestamp_session cookie on login, got %v (body=%s)", lr.cookies, lr.raw)
	}

	// 1st send: PATCH /me/profile stages pending_email & emails verify token -> confirm it.
	res := e.send(invAuthReq{
		method: "PATCH", path: "/api/v1/me/profile", cookie: sessCookie,
		header:   invAuthHdr("Origin", e.baseURL),
		jsonBody: map[string]any{"email": "BobNew@example.com", "current_password": pw},
	})
	if res.code != 200 {
		t.Fatalf("PATCH profile email change -> %d %v", res.code, res.raw)
	}
	msgs := e.mail.to("bobnew@example.com")
	if len(msgs) != 1 {
		t.Fatalf("expected 1 verify email, got %d", len(msgs))
	}
	vtok := invP2MailToken(msgs[0].body)
	vc := e.send(invAuthReq{
		method: "POST", path: "/api/v1/auth/email-verify/confirm",
		header:   invAuthHdr("Origin", e.baseURL),
		jsonBody: map[string]any{"token": vtok},
	})
	if vc.code != 200 {
		t.Fatalf("POST /auth/email-verify/confirm -> %d %v", vc.code, vc.raw)
	}

	// 2nd send: email channel verification to bobnew@example.com.
	chRes := e.send(invAuthReq{
		method: "POST", path: "/api/v1/me/notifications/channels", cookie: sessCookie,
		header:   invAuthHdr("Origin", e.baseURL),
		jsonBody: map[string]any{"kind": "email", "label": "e", "address": "BOBNEW@example.com"},
	})
	if chRes.code != 201 {
		t.Fatalf("POST email channel -> %d %v", chRes.code, chRes.raw)
	}
	e.settle()
	if len(e.mail.to("bobnew@example.com")) != 2 {
		t.Fatalf("expected 2 emails after channel verify, got %d", len(e.mail.to("bobnew@example.com")))
	}

	// 3rd send: password reset; 4th within same hour is capped; 5th after 1h succeeds.
	_ = e.reset("bobnew@example.com", "198.51.100.1")
	_ = e.reset("bobnew@example.com", "198.51.100.2")
	e.settle()
	if len(e.mail.to("bobnew@example.com")) != 3 {
		t.Fatalf("expected shared 3/hr send cap across verify/channel/reset, got %d", len(e.mail.to("bobnew@example.com")))
	}
	e.clock.add(61 * time.Minute)
	_ = e.reset("bobnew@example.com", "198.51.100.3")
	e.settle()
	if len(e.mail.to("bobnew@example.com")) != 4 {
		t.Fatalf("expected 4th email after 1h window, got %d", len(e.mail.to("bobnew@example.com")))
	}
}

func TestP2WorldRevisePromotesFromStagingAndCleanupRemoves14dStaging(t *testing.T) {
	var hits atomic.Int32
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0"?><rss><channel><title>Wire</title><item><title>StagedHeadline</title><description>Promoted cleanly</description></item></channel></rss>`)
	}))
	defer feed.Close()

	r := invStoreNewRig(t)
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	clk := invP2UseClock(r, time.Date(2026, 5, 10, 1, 0, 0, 0, time.UTC))

	code, res := r.do("PUT", "/world/adapters", map[string]any{"adapters": []any{
		map[string]any{"adapter": "citadelwire", "enabled": true, "config": map[string]any{"url": feed.URL}},
	}})
	r.mustOK("PUT /world/adapters", code, res, 200)

	// Capture yesterday (2026-05-09) when no entry exists -> staged only.
	if err := r.srv.RunSchedulerOnce(context.Background()); err != nil {
		t.Fatalf("RunSchedulerOnce: %v", err)
	}
	invP2Run(t, r, "capture staged day")
	// One fetch per finished day in the look-back window (P4-2), yesterday included.
	if hits.Load() != worldBackfillDays {
		t.Fatalf("expected %d feed hits (one per day looked back), got %d", worldBackfillDays, hits.Load())
	}
	stagePath := filepath.Join(r.dataDir, "staging", "world", "2026-05-09", r.archID+".json")
	if _, err := os.Stat(stagePath); err != nil {
		t.Fatalf("expected staged world file at %s: %v", stagePath, err)
	}

	// Create an entry on 2026-05-01, then revise its date_about onto 2026-05-09 -> promote without refetch.
	eid := invP2DatedEntry(r, "Moved Note", "2026-05-01")
	code, patchRes := r.do("PATCH", "/entries/"+eid, map[string]any{
		"expected_revision": 1,
		"times":             map[string]any{"date_about": map[string]any{"date_sort": "2026-05-09"}},
	})
	r.mustOK("PATCH entry date_about", code, patchRes, 200)
	invP2Run(t, r, "promote after revise")
	if hits.Load() != worldBackfillDays {
		t.Fatalf("promote triggered another fetch: hits=%d want %d", hits.Load(), worldBackfillDays)
	}
	if items := invP2WorldItems(t, r, "2026-05-09"); !invP2HasHeadline(items, "StagedHeadline") {
		t.Fatalf("expected StagedHeadline promoted on 2026-05-09, got %v", items)
	}
	if _, err := os.Stat(stagePath); !os.IsNotExist(err) {
		t.Fatalf("expected staged file removed after promote, got err=%v", err)
	}
	if diff := r.assertLiveEqualsRebuilt("P2-REV-PROMOTE"); diff != 0 {
		t.Fatalf("live != rebuilt after revise promote (%d rows)", diff)
	}

	// Stage two world files: 15 days old (removed) and 3 days old (kept).
	now := clk.now()
	oldFile := filepath.Join(r.dataDir, "staging", "world", "2026-04-20", r.archID+".json")
	freshFile := filepath.Join(r.dataDir, "staging", "world", "2026-05-07", r.archID+".json")
	for _, p := range []string{oldFile, freshFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(`{"utc_date":"2026-04-20","updated_utc":"2026-04-20T00:00:00Z","items":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chtimes(oldFile, now.Add(-15*24*time.Hour), now.Add(-15*24*time.Hour))
	_ = os.Chtimes(freshFile, now.Add(-3*24*time.Hour), now.Add(-3*24*time.Hour))

	nowStr := now.Format(time.RFC3339)
	if _, err := r.db.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES (?, 'cleanup', '{}', 'queued', 0, 1, ?, ?)`,
		uuid.NewString(), nowStr, nowStr,
	); err != nil {
		t.Fatal(err)
	}
	invP2Run(t, r, "cleanup staging world")
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected 15d staged world file to be deleted, err=%v", err)
	}
	if _, err := os.Stat(filepath.Dir(oldFile)); !os.IsNotExist(err) {
		t.Fatalf("expected empty old staged date dir to be pruned, err=%v", err)
	}
	if _, err := os.Stat(freshFile); err != nil {
		t.Fatalf("expected 3d staged world file to stay, err=%v", err)
	}
}

var _ = sha256.Size
