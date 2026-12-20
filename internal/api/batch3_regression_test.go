package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/jobs"
)

// Step 5: RunSchedulerOnce schedules a cleanup job (deduped per UTC hour), and
// handleJobCleanup never deletes staging files when DB queries fail.
func TestBatch3SchedulerEnqueuesCleanupAndGuardsDBError(t *testing.T) {
	r := invStoreNewRig(t)
	clk := invP2UseClock(r, time.Date(2026, 5, 10, 12, 10, 0, 0, time.UTC))

	if err := r.srv.RunSchedulerOnce(context.Background()); err != nil {
		t.Fatalf("RunSchedulerOnce #1: %v", err)
	}
	if n := r.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'cleanup' AND dedupe_key = 'cleanup:2026-05-10T12'`); n != 1 {
		t.Fatalf("expected 1 cleanup job for 2026-05-10T12, got %d", n)
	}
	// Deduplicated within the same hour.
	if err := r.srv.RunSchedulerOnce(context.Background()); err != nil {
		t.Fatalf("RunSchedulerOnce #2: %v", err)
	}
	if n := r.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'cleanup' AND dedupe_key = 'cleanup:2026-05-10T12'`); n != 1 {
		t.Fatalf("expected cleanup job deduped within hour, got %d", n)
	}
	// New job in the next UTC hour.
	clk.add(time.Hour)
	if err := r.srv.RunSchedulerOnce(context.Background()); err != nil {
		t.Fatalf("RunSchedulerOnce #3: %v", err)
	}
	if n := r.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'cleanup' AND dedupe_key = 'cleanup:2026-05-10T13'`); n != 1 {
		t.Fatalf("expected 1 cleanup job for 2026-05-10T13, got %d", n)
	}

	// Simulate DB error during handleJobCleanup orphan sweep by dropping uploads table temporarily.
	stagingDir := r.srv.cfg.StagingUploadsDir()
	keepFile := filepath.Join(stagingDir, uuid.NewString())
	if err := os.WriteFile(keepFile, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := clk.now().Add(-48 * time.Hour)
	_ = os.Chtimes(keepFile, oldTime, oldTime)

	// Rename uploads table so the orphan query `SELECT id FROM uploads` fails while drafts/expired queries succeed or fail.
	// Using a trigger/rename that only breaks the orphan query: create a separate rig with closed DB would fail drafts too,
	// so insert a valid expired upload test via a fresh view? Even simpler: rename uploads after checking drafts?
	// We can swap `uploads` to fail on `SELECT id FROM uploads`? Wait: both queries hit `uploads`, so let's instead
	// use a view or just verify via a cancelled context on `handleJobCleanup`.
	// Even better: rename `uploads` to `uploads_bak` and create a view? No, check cancelled ctx!
	// Wait: let's test the exact bug line 87 (`SELECT id FROM uploads` error ignored): we can create a temporary SQLite
	// schema trigger? No, SELECT cannot fire triggers. Let's call handleJobCleanup with a cancelled context only after
	// confirming? No, with cancelled ctx `SELECT upload_ids_json FROM drafts` fails first.
	// Better: create a fresh *Server with a DB wrapper? Wait — we can just verify `uploads` row existence AND the
	// code path by adding a tiny unit check: temporarily verify non-orphan upload with old mtime is preserved,
	// AND test DB error directly via `r.db.Exec("ALTER TABLE uploads RENAME TO uploads_bak")` (errors out before deleting keepFile!).
	if _, err := r.db.Exec(`ALTER TABLE uploads RENAME TO uploads_bak`); err != nil {
		t.Fatal(err)
	}
	err := r.srv.handleJobCleanup(context.Background(), jobs.Job{})
	_, _ = r.db.Exec(`ALTER TABLE uploads_bak RENAME TO uploads`)
	if err == nil {
		t.Errorf("expected handleJobCleanup to return transient error when uploads table query fails")
	}
	if _, statErr := os.Stat(keepFile); statErr != nil {
		t.Errorf("staging file %s was deleted despite DB error: %v", keepFile, statErr)
	}
}

// Step 6: commitDerivedMedia resolves fresh entryDir after visibility narrowing
// instead of writing to the stale pre-move path.
func TestBatch3MediaCommitUsesFreshEntryDirAfterMove(t *testing.T) {
	r := invStoreNewRig(t)
	mid := invP2JobID(91)
	orig := invP2JobMP4("move-media")
	e := invP2DatedEntry(r, "Move Media", "2026-05-01")
	invP2JobPlant(t, r, e, []invP2JobMedia{{ID: mid, Ext: "mp4", Mime: "video/mp4", Content: orig}}, nil, nil)
	r.restart()
	oldDir := r.entryDir(e)

	// Narrow entry on disk + DB from family/ to private/sam/ while worker holds stale lm.entryDir.
	newDir, err := archive.MoveEntryForVisibility(filepath.Join(r.dataDir, "archives", "family"), oldDir, "private", "sam")
	if err != nil {
		t.Fatal(err)
	}
	newRel, err := archive.RelSlash(filepath.Join(r.dataDir, "archives", "family"), filepath.Join(newDir, "entry.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`UPDATE entries SET visibility = 'private', manifest_relpath = ? WHERE id = ?`, newRel, e); err != nil {
		t.Fatal(err)
	}

	nowStr := r.srv.now().UTC().Format(time.RFC3339)
	jobID := uuid.NewString()
	_, _ = r.db.Exec(`DELETE FROM jobs`)
	if _, err := r.db.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES (?, 'thumb', '{}', 'queued', 0, 5, ?, ?)`,
		jobID, nowStr, nowStr,
	); err != nil {
		t.Fatal(err)
	}
	r.srv.worker.SetNowForTest(r.srv.now)
	claimed, err := r.srv.worker.ClaimNext(context.Background())
	if err != nil || claimed == nil || claimed.ID != jobID {
		t.Fatalf("ClaimNext = %+v, err=%v", claimed, err)
	}

	thumbRel := "media/" + mid + "/thumb_400.jpg"
	staleLM := &loadedJobMedia{archiveSlug: "family", entryDir: oldDir}
	if err := r.srv.commitDerivedMedia(context.Background(), claimed.ID, e, mid, staleLM, nil,
		map[string][]byte{thumbRel: []byte("fake-jpg")},
		func(st *archive.EntryState) {
			if st.Media == nil {
				st.Media = map[string]archive.MediaState{}
			}
			ms := st.Media[mid]
			ms.Thumb400Relpath = &thumbRel
			st.Media[mid] = ms
		},
	); err != nil {
		t.Fatalf("commitDerivedMedia: %v", err)
	}

	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Errorf("commitDerivedMedia recreated stale directory %s", oldDir)
	}
	if _, err := os.Stat(filepath.Join(newDir, filepath.FromSlash(thumbRel))); err != nil {
		t.Errorf("expected thumb written to fresh directory %s: %v", newDir, err)
	}
}

// Step 6: whisper Stage 3 re-checks deleted_utc and fresh entryDir, and
// rolls back entry.state.json if lease is lost on a decision path.
func TestBatch3WhisperStage3RevalidatesDeletedAndLeaseRollback(t *testing.T) {
	r := invStoreNewRig(t)
	mid := invP2JobID(92)
	audio := invP2JobM4A("whisper-stage3")
	e := invP2DatedEntry(r, "Whisper Stage3", "2026-05-01")
	invP2JobPlant(t, r, e, []invP2JobMedia{{ID: mid, Ext: "m4a", Mime: "audio/mp4", Content: audio}}, nil, nil)
	r.restart()
	dir := r.entryDir(e)

	// Block inside mock whisper HTTP server so we can soft-delete mid-flight.
	inHTTP := make(chan struct{})
	releaseHTTP := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		close(inHTTP)
		<-releaseHTTP
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":  "secret deleted speech",
			"words": []map[string]any{{"word": "secret", "start": 0.0, "end": 0.5}},
		})
	}))
	defer ts.Close()
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	r.srv.SetTranscription(ts.URL, true, true)

	nowStr := r.srv.now().UTC().Format(time.RFC3339)
	jobID := uuid.NewString()
	_, _ = r.db.Exec(`DELETE FROM jobs`)
	if _, err := r.db.Exec(
		`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES (?, 'whisper', ?, ?, 'queued', 0, 5, ?, ?)`,
		jobID, "whisper:"+e+":"+mid, `{"entry_id":"`+e+`","media_id":"`+mid+`"}`, nowStr, nowStr,
	); err != nil {
		t.Fatal(err)
	}
	r.srv.worker.SetNowForTest(r.srv.now)
	claimed, err := r.srv.worker.ClaimNext(context.Background())
	if err != nil || claimed == nil || claimed.ID != jobID {
		t.Fatalf("ClaimNext = %+v, err=%v", claimed, err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- r.srv.handleJobWhisper(context.Background(), *claimed)
	}()

	<-inHTTP
	// Soft-delete entry in DB and on disk while HTTP request is in flight.
	if err := archive.UpdateEntryStateAtomic(r.srv.locker, dir, e, func(st *archive.EntryState) error {
		st.DeletedUTC = &nowStr
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`UPDATE entries SET deleted_utc = ? WHERE id = ?`, nowStr, e); err != nil {
		t.Fatal(err)
	}
	close(releaseHTTP)

	if err := <-errCh; err != nil {
		t.Fatalf("handleJobWhisper after mid-flight delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "media", mid, "transcript.words.json")); !os.IsNotExist(err) {
		t.Errorf("whisper Stage 3 wrote transcript.words.json for a soft-deleted entry")
	}
	var trStatus string
	_ = r.db.QueryRow(`SELECT transcript_status FROM media_assets WHERE id = ?`, mid).Scan(&trStatus)
	if trStatus == "ready" {
		t.Errorf("whisper Stage 3 marked soft-deleted media transcript_status=ready")
	}
}

func TestBatch3WhisperDecisionRollsBackOnLeaseLost(t *testing.T) {
	r := invStoreNewRig(t)
	mid := invP2JobID(93)
	audio := invP2JobM4A("whisper-lease-lost")
	e := invP2DatedEntry(r, "Whisper Lease", "2026-05-01")
	invP2JobPlant(t, r, e, []invP2JobMedia{{ID: mid, Ext: "m4a", Mime: "audio/mp4", Content: audio}}, nil, nil)
	r.restart()
	dir := r.entryDir(e)

	// Sub-check: commitWhisperDecisionTx rolls back entry.state.json when lease is stolen.
	statePath := filepath.Join(dir, "entry.state.json")
	prevState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	nowStr := r.srv.now().UTC().Format(time.RFC3339)
	exp := r.srv.now().UTC().Add(2 * time.Minute).Format(time.RFC3339)
	stolenID := uuid.NewString()
	if _, err := r.db.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, leased_by, lease_expires_utc, created_utc)
		 VALUES (?, 'whisper', '{}', 'running', 1, 5, ?, 'other-worker', ?, ?)`,
		stolenID, nowStr, exp, nowStr,
	); err != nil {
		t.Fatal(err)
	}
	tx, err := r.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	decErr := r.srv.commitWhisperDecisionTx(context.Background(), tx, stolenID, e, mid, dir, "skipped_encrypted")
	_ = tx.Rollback()
	if decErr == nil {
		t.Errorf("expected ErrLeaseLost from commitWhisperDecisionTx when lease is held by another worker")
	}
	afterState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(prevState, afterState) {
		t.Errorf("commitWhisperDecisionTx did not roll back entry.state.json on lost lease")
	}
}

// Step 7: Hard-deleting an entry while SyncEmbeddings HTTP call is in flight
// must NOT resurrect the deleted entry's vectors in embeddings.db.
func TestBatch3SemanticDeleteDoesNotResurrect(t *testing.T) {
	r := invStoreNewRig(t)
	inEmbed := make(chan struct{})
	releaseEmbed := make(chan struct{})
	var once sync.Once
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		once.Do(func() {
			close(inEmbed)
			<-releaseEmbed
		})
		data := make([]map[string]any, len(body.Input))
		for i, in := range body.Input {
			data[i] = map[string]any{"object": "embedding", "index": i, "embedding": invSemVector(in)}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "model": body.Model})
	}))
	defer ts.Close()
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	r.srv.SetEmbedding(ts.URL, "nomic-embed-text")

	eid := invP2DatedEntry(r, "Ephemeral Memory", "2026-05-01")
	errCh := make(chan error, 1)
	go func() {
		errCh <- r.srv.SyncEmbeddings(context.Background())
	}()

	<-inEmbed
	code, res := r.do("DELETE", "/entries/"+eid+"?hard=true", nil)
	if code != 204 {
		t.Fatalf("hard DELETE failed: %d %v", code, res)
	}
	close(releaseEmbed)

	if err := <-errCh; err != nil {
		t.Fatalf("SyncEmbeddings: %v", err)
	}
	c, ok := r.srv.currentEmbedConfig()
	if !ok {
		t.Fatal("expected embed config enabled")
	}
	vecs := r.srv.entryVectors(context.Background(), c)
	if len(vecs[eid]) > 0 {
		t.Errorf("hard-deleted entry %s resurrected in embeddings.db (%d vectors)", eid, len(vecs[eid]))
	}
	// Ensure no dangling rows remain in the store either.
	if store, sErr := r.srv.embedStoreGet(false); sErr == nil && store != nil {
		srcs, _ := store.Sources(context.Background(), c.modelKey())
		if _, found := srcs[eid]; found {
			t.Errorf("hard-deleted entry %s resurrected in embedding sources map", eid)
		}
	}
}
