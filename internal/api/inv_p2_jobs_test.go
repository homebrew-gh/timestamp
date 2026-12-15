package api

// Phase 2 background-job invariants (INVARIANTS.md rules 2, 23 and 25;
// SCHEMA.md §10.2 and the §10.8 test seams).
//
// These are failing-first target tests: they define the contract the Phase 2
// worker must meet. Local media can't be attached through the API yet, so each
// test plants it on disk (entry.json media items, the files, entry.state.json)
// and restarts the server, exactly as a restore or an offline edit would.
//
// Every top-level identifier starts with invP2Job / TestInvP2Job.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

// invP2JobWorker is the §10.8 seam that drives the job worker in tests.
type invP2JobWorker interface {
	RunJobsUntilIdle(ctx context.Context) error
}

// invP2JobMediaKinds are the job kinds the media sweep produces.
var invP2JobMediaKinds = map[string]bool{"ffmpeg_proxy": true, "thumb": true, "whisper": true}

// invP2JobMedia describes one media item to plant into an entry.
type invP2JobMedia struct {
	ID      string
	Ext     string // file extension of original.<ext> (local only)
	Mime    string
	Origin  string // "" means local
	Content []byte
	Extra   map[string]any // extra manifest fields (duration_sec, width, height)
}

// invP2JobID returns a fixed, valid UUIDv7-shaped media ID.
func invP2JobID(n int) string { return fmt.Sprintf("0195a8b3-4a00-7000-8000-%012x", n) }

func invP2JobMP4(tag string) []byte {
	return append([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2"), []byte("\x00\x00\x00\x08free"+tag)...)
}

func invP2JobM4A(tag string) []byte {
	return append([]byte("\x00\x00\x00\x18ftypM4A \x00\x00\x02\x00M4A isom"), []byte("\x00\x00\x00\x08free"+tag)...)
}

func invP2JobJPEG(tag string) []byte {
	b := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00}
	b = append(b, []byte(tag)...)
	return append(b, 0xFF, 0xD9)
}

// invP2JobStdMedia returns a video, an audio and an image item (all local)
// using IDs base, base+1, base+2.
func invP2JobStdMedia(base int) (video, audio, image invP2JobMedia) {
	video = invP2JobMedia{ID: invP2JobID(base), Ext: "mp4", Mime: "video/mp4", Content: invP2JobMP4(fmt.Sprintf("v%d", base))}
	audio = invP2JobMedia{ID: invP2JobID(base + 1), Ext: "m4a", Mime: "audio/mp4", Content: invP2JobM4A(fmt.Sprintf("a%d", base))}
	image = invP2JobMedia{ID: invP2JobID(base + 2), Ext: "jpg", Mime: "image/jpeg", Content: invP2JobJPEG(fmt.Sprintf("i%d", base))}
	return
}

// invP2JobPlant appends media items to an entry's entry.json (writing the
// local originals), then lets entryMut and stateMut edit entry.json and
// entry.state.json. Unknown fields are kept (invStoreEditJSON).
func invP2JobPlant(t *testing.T, r *invStoreRig, entryID string, media []invP2JobMedia, entryMut, stateMut func(m map[string]any)) {
	t.Helper()
	dir := r.entryDir(entryID)
	var items []any
	for _, md := range media {
		origin := md.Origin
		if origin == "" {
			origin = "local"
		}
		sum := sha256.Sum256(md.Content)
		item := map[string]any{
			"id": md.ID, "role": "primary", "origin": origin, "external_ref": nil, "original_relpath": nil,
			"mime": md.Mime, "bytes": len(md.Content), "sha256": hex.EncodeToString(sum[:]),
			"duration_sec": nil, "width": nil, "height": nil, "capture_note": nil,
		}
		if origin == "local" {
			rel := "media/" + md.ID + "/original." + md.Ext
			p := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, md.Content, 0o644); err != nil {
				t.Fatal(err)
			}
			item["original_relpath"] = rel
		} else {
			item["external_ref"] = origin + ":asset:" + md.ID
		}
		for k, v := range md.Extra {
			item[k] = v
		}
		items = append(items, item)
	}
	invStoreEditJSON(t, filepath.Join(dir, "entry.json"), func(m map[string]any) {
		cur, _ := m["media"].([]any)
		m["media"] = append(cur, items...)
		if entryMut != nil {
			entryMut(m)
		}
	})
	statePath := filepath.Join(dir, "entry.state.json")
	if _, err := os.Stat(statePath); err != nil {
		b, _ := json.Marshal(map[string]any{"entry_id": entryID, "for_revision": 1, "media": map[string]any{}})
		if err := os.WriteFile(statePath, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	invStoreEditJSON(t, statePath, func(st map[string]any) {
		if _, ok := st["media"].(map[string]any); !ok {
			st["media"] = map[string]any{}
		}
		if stateMut != nil {
			stateMut(st)
		}
	})
}

// invP2JobMediaState returns (creating if needed) entry.state.json media.<id>.
func invP2JobMediaState(st map[string]any, mediaID string) map[string]any {
	media, ok := st["media"].(map[string]any)
	if !ok {
		media = map[string]any{}
		st["media"] = media
	}
	ms, ok := media[mediaID].(map[string]any)
	if !ok {
		ms = map[string]any{"proxy_relpath": nil, "thumb_400_relpath": nil, "thumb_1080_relpath": nil,
			"transcript": map[string]any{"status": "none", "model": nil, "words_relpath": nil, "vtt_relpath": nil}}
		media[mediaID] = ms
	}
	return ms
}

func invP2JobSetTranscript(st map[string]any, mediaID string, tr map[string]any) {
	invP2JobMediaState(st, mediaID)["transcript"] = tr
}

// invP2JobEncrypt makes an entry.json look age-encrypted (SCHEMA §5).
func invP2JobEncrypt(t *testing.T, dir string) func(m map[string]any) {
	return func(m map[string]any) {
		m["encryption"] = map[string]any{"mode": "age-scrypt-v1", "payload_relpath": "payload.json.age", "payload_sha256": strings.Repeat("0", 64)}
		if err := os.WriteFile(filepath.Join(dir, "payload.json.age"), []byte("age-encryption.org/v1 ciphertext"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

type invP2JobRow struct {
	ID, Kind, Key, Status, LeasedBy, LeaseExp, LastErr string
	Attempts, MaxAttempts                              int
}

func invP2JobAll(t *testing.T, d *sql.DB) []invP2JobRow {
	t.Helper()
	rows, err := d.Query(`SELECT id, kind, COALESCE(dedupe_key,''), status, COALESCE(leased_by,''), COALESCE(lease_expires_utc,''),
	                             COALESCE(last_error,''), attempts, max_attempts FROM jobs ORDER BY created_utc, id`)
	if err != nil {
		t.Fatalf("query jobs: %v", err)
	}
	defer rows.Close()
	var out []invP2JobRow
	for rows.Next() {
		var j invP2JobRow
		if err := rows.Scan(&j.ID, &j.Kind, &j.Key, &j.Status, &j.LeasedBy, &j.LeaseExp, &j.LastErr, &j.Attempts, &j.MaxAttempts); err != nil {
			t.Fatalf("scan jobs: %v", err)
		}
		out = append(out, j)
	}
	return out
}

// invP2JobQueued returns dedupe_key -> kind for queued media jobs.
func invP2JobQueued(t *testing.T, d *sql.DB) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, j := range invP2JobAll(t, d) {
		if j.Status == "queued" && invP2JobMediaKinds[j.Kind] {
			out[j.Key] = j.Kind
		}
	}
	return out
}

func invP2JobFmtSet(m map[string]string) string {
	var s []string
	for k, v := range m {
		s = append(s, v+" "+k)
	}
	sort.Strings(s)
	if len(s) == 0 {
		return "(none)"
	}
	return strings.Join(s, ", ")
}

// invP2JobRebuiltQueued rebuilds a brand-new database from a copy of
// archives/ (timestamp reindex), starts a server on it (the startup after a
// rebuild) and returns its queued media jobs. The sweep may live in Reindex,
// in startup or in both: §10.2 says every startup and every reindex runs it.
func invP2JobRebuiltQueued(t *testing.T, r *invStoreRig) map[string]string {
	t.Helper()
	scratch := t.TempDir()
	if err := config.EnsureLayout(scratch); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	if _, err := config.EnsureServerKey(scratch); err != nil {
		t.Fatalf("EnsureServerKey: %v", err)
	}
	invStoreCopyTree(t, filepath.Join(r.absData, "archives"), filepath.Join(scratch, "archives"))
	cfg := config.Config{DataDir: scratch}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := archive.Reindex(context.Background(), scratch, d); err != nil {
		t.Fatalf("fresh reindex: %v", err)
	}
	_ = NewServer(cfg, d, auth.NewService(d))
	return invP2JobQueued(t, d)
}

func invP2JobWorkerOf(t *testing.T, tag string, s *Server) invP2JobWorker {
	t.Helper()
	w, ok := any(s).(invP2JobWorker)
	if !ok {
		t.Fatalf("[%s] Server lacks test seam RunJobsUntilIdle(ctx) error (SCHEMA §10.8)", tag)
	}
	return w
}

func invP2JobMediaCount(r *invStoreRig, entryID string) int {
	return r.count(`SELECT COUNT(*) FROM media_assets WHERE entry_id=?`, entryID)
}

func invP2JobNow(d time.Duration) string { return time.Now().UTC().Add(d).Format(time.RFC3339) }

// ---------------------------------------------------------------------------
// J2: the requeue sweep
// ---------------------------------------------------------------------------

// TestInvP2JobRequeueSweep: jobs is [db], so every startup (and every
// reindex) queues work for whatever derived output is missing — only for live,
// unencrypted, not fail-closed entries and only for local media — and never
// twice; at a normal startup a key whose last job failed is not retried.
func TestInvP2JobRequeueSweep(t *testing.T) {
	r := invStoreNewRig(t)

	// e1: live family entry with video, audio (transcript pending), image and an Immich item.
	e1 := r.mustCreate(map[string]any{"visibility": "family", "title": "j2 live"})
	v1, a1, i1 := invP2JobStdMedia(0x100)
	x1 := invP2JobMedia{ID: invP2JobID(0x1ff), Mime: "image/jpeg", Origin: "immich", Content: []byte("external")}
	invP2JobPlant(t, r, e1, []invP2JobMedia{v1, a1, i1, x1}, nil, func(st map[string]any) {
		invP2JobSetTranscript(st, a1.ID, map[string]any{"status": "pending", "model": nil, "words_relpath": nil, "vtt_relpath": nil})
	})

	// e2: encrypted; e3: fail-closed (unknown encryption mode); e4: soft-deleted. Same media, transcript pending.
	plantSame := func(id string, base int, entryMut func(m map[string]any)) {
		v, a, i := invP2JobStdMedia(base)
		invP2JobPlant(t, r, id, []invP2JobMedia{v, a, i}, entryMut, func(st map[string]any) {
			invP2JobSetTranscript(st, a.ID, map[string]any{"status": "pending", "model": nil, "words_relpath": nil, "vtt_relpath": nil})
		})
	}
	e2 := r.mustCreate(map[string]any{"visibility": "private", "title": "j2 encrypted"})
	plantSame(e2, 0x200, invP2JobEncrypt(t, r.entryDir(e2)))
	e3 := r.mustCreate(map[string]any{"visibility": "private", "title": "j2 fail-closed"})
	plantSame(e3, 0x300, func(m map[string]any) {
		m["encryption"] = map[string]any{"mode": "rot13-v9", "payload_relpath": "payload.json.age"}
	})
	e4 := r.mustCreate(map[string]any{"visibility": "family", "title": "j2 soft-deleted"})
	code, res := r.do("DELETE", "/entries/"+e4, nil)
	r.mustOK("soft delete", code, res, 200, 204)
	plantSame(e4, 0x400, nil)

	r.restart()

	// Coverage guards (rule 23): the planted media is indexed and the entries are what we think.
	for _, c := range []struct {
		id   string
		want int
	}{{e1, 4}, {e2, 3}, {e3, 3}, {e4, 3}} {
		if n := invP2JobMediaCount(r, c.id); n != c.want {
			t.Fatalf("[RULE-23] setup: entry %s has %d media_assets rows after restart, want %d (planting failed)", c.id, n, c.want)
		}
	}
	if n := r.count(`SELECT COUNT(*) FROM entries WHERE id=? AND encryption_mode='age-scrypt-v1'`, e2); n != 1 {
		t.Fatalf("[RULE-23] setup: e2 is not indexed as encrypted")
	}
	if n := r.count(`SELECT COUNT(*) FROM entries WHERE id=? AND read_only=1`, e3); n != 1 {
		t.Fatalf("[RULE-23] setup: e3 is not indexed as fail-closed/read-only")
	}
	if n := r.count(`SELECT COUNT(*) FROM entries WHERE id=? AND deleted_utc IS NOT NULL`, e4); n != 1 {
		t.Fatalf("[RULE-23] setup: e4 is not indexed as soft-deleted")
	}

	want := map[string]string{
		"proxy:" + e1 + ":" + v1.ID:   "ffmpeg_proxy",
		"proxy:" + e1 + ":" + a1.ID:   "ffmpeg_proxy",
		"thumb:" + e1 + ":" + i1.ID:   "thumb",
		"thumb:" + e1 + ":" + v1.ID:   "thumb",
		"whisper:" + e1 + ":" + a1.ID: "whisper",
	}
	check := func(stage string, got map[string]string) {
		t.Helper()
		keys := make([]string, 0, len(want))
		for k := range want {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if got[k] != want[k] {
				t.Errorf("[P2-J2][RULE-25] %s: no queued %s job with dedupe_key %s (queued media jobs: %s)", stage, want[k], k, invP2JobFmtSet(got))
			}
		}
		for k, kind := range got {
			if _, ok := want[k]; ok {
				continue
			}
			switch {
			case strings.HasPrefix(k, "proxy:"+e1+":"+i1.ID):
				t.Errorf("[P2-J2] %s: an image got an ffmpeg_proxy job (%s); proxies are never made for images", stage, k)
			case strings.HasPrefix(k, "thumb:"+e1+":"+a1.ID):
				t.Errorf("[P2-J2] %s: an audio item got a thumb job (%s)", stage, k)
			case strings.Contains(k, x1.ID):
				t.Errorf("[P2-J2] %s: external (origin immich) media got a %s job (%s); only origin local is processed", stage, kind, k)
			case strings.Contains(k, ":"+e2+":"):
				t.Errorf("[P2-J2][RULE-25] %s: encrypted entry got a %s job (%s); nothing is derived from an encrypted entry", stage, kind, k)
			case strings.Contains(k, ":"+e3+":"):
				t.Errorf("[P2-J2][RULE-25] %s: fail-closed entry got a %s job (%s)", stage, kind, k)
			case strings.Contains(k, ":"+e4+":"):
				t.Errorf("[P2-J2] %s: soft-deleted entry got a %s job (%s); only live entries are processed", stage, kind, k)
			default:
				t.Errorf("[P2-J2] %s: unexpected %s job %s", stage, kind, k)
			}
		}
	}
	live := invP2JobQueued(t, r.db)
	check("after restart", live)

	// A fresh rebuild (reindex, then its startup) queues the same set.
	rebuilt := invP2JobRebuiltQueued(t, r)
	check("after a fresh rebuild", rebuilt)
	if invP2JobFmtSet(live) != invP2JobFmtSet(rebuilt) {
		t.Errorf("[P2-J2][RULE-25] live queued jobs {%s} != rebuilt queued jobs {%s}", invP2JobFmtSet(live), invP2JobFmtSet(rebuilt))
	}

	// Restarting again never duplicates a job.
	r.restart()
	perKey := map[string]int{}
	for _, j := range invP2JobAll(t, r.db) {
		if j.Key != "" {
			perKey[j.Key]++
		}
	}
	for k, n := range perKey {
		if n != 1 {
			t.Errorf("[P2-J2] after a second restart dedupe_key %s has %d job rows, want 1", k, n)
		}
	}

	// A key whose most recent job failed is not retried at a normal startup.
	failedKey := "proxy:" + e1 + ":" + v1.ID
	n, err := r.db.Exec(`UPDATE jobs SET status='failed', last_error='invp2 forced failure', leased_by=NULL, lease_expires_utc=NULL WHERE dedupe_key=?`, failedKey)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := n.RowsAffected(); c == 0 {
		t.Fatalf("[P2-J2] cannot test the failed-key rule: no job row with dedupe_key %s exists", failedKey)
	}
	r.restart()
	if c := r.count(`SELECT COUNT(*) FROM jobs WHERE dedupe_key=? AND status IN ('queued','running')`, failedKey); c != 0 {
		t.Errorf("[P2-J2] a normal startup requeued %s although its most recent job failed (a file that always fails must not be retried forever)", failedKey)
	}
	if c := r.count(`SELECT COUNT(*) FROM jobs WHERE dedupe_key=? AND status='queued'`, "thumb:"+e1+":"+v1.ID); c != 1 {
		t.Errorf("[P2-J2][RULE-23] after the failed-key restart the sibling thumb job for the same video is not queued exactly once")
	}
}

// ---------------------------------------------------------------------------
// J5: ffprobe values live in entry.state.json
// ---------------------------------------------------------------------------

// TestInvP2JobProbeFromState: for duration_sec, width and height the index
// takes media.<id>.probe from entry.state.json when present, otherwise the
// entry.json value; live == rebuilt either way (rule 2).
func TestInvP2JobProbeFromState(t *testing.T) {
	r := invStoreNewRig(t)
	e := r.mustCreate(map[string]any{"visibility": "family", "title": "j5 probe"})
	v, _, _ := invP2JobStdMedia(0x500)
	v.Extra = map[string]any{"duration_sec": 1, "width": 1, "height": 1}
	invP2JobPlant(t, r, e, []invP2JobMedia{v}, nil, func(st map[string]any) {
		invP2JobMediaState(st, v.ID)["probe"] = map[string]any{"duration_sec": 12.5, "width": 640, "height": 360}
	})
	r.restart()
	if n := invP2JobMediaCount(r, e); n != 1 {
		t.Fatalf("[RULE-23] setup: %d media_assets rows for the planted video, want 1", n)
	}

	read := func(d *sql.DB) (float64, int, int) {
		t.Helper()
		var dur sql.NullFloat64
		var w, h sql.NullInt64
		if err := d.QueryRow(`SELECT duration_sec, width, height FROM media_assets WHERE id=?`, v.ID).Scan(&dur, &w, &h); err != nil {
			t.Fatalf("read media_assets %s: %v", v.ID, err)
		}
		return dur.Float64, int(w.Int64), int(h.Int64)
	}
	if d, w, h := read(r.db); d != 12.5 || w != 640 || h != 360 {
		t.Errorf("[P2-J5] media_assets after restart = duration %v, %dx%d; want the entry.state.json probe 12.5, 640x360 (probe wins over entry.json)", d, w, h)
	}
	fresh, _ := invStoreFreshReindex(t, r.absData)
	if d, w, h := read(fresh); d != 12.5 || w != 640 || h != 360 {
		t.Errorf("[P2-J5][RULE-2] fresh rebuild = duration %v, %dx%d; want 12.5, 640x360", d, w, h)
	}
	if n := r.assertLiveEqualsRebuilt("P2-J5"); n != 0 {
		t.Errorf("[P2-J5][RULE-2] live != rebuilt with a probe in entry.state.json (%d rows differ)", n)
	}

	// Remove the probe (a state-only change, as when a crash lands between
	// writing entry.state.json and the index commit): back to entry.json values.
	invStoreEditJSON(t, filepath.Join(r.entryDir(e), "entry.state.json"), func(st map[string]any) {
		delete(invP2JobMediaState(st, v.ID), "probe")
	})
	r.restart()
	if d, w, h := read(r.db); d != 1 || w != 1 || h != 1 {
		t.Errorf("[P2-J5][RULE-2] after removing the probe and restarting, media_assets = duration %v, %dx%d; want the entry.json values 1, 1x1", d, w, h)
	}
	if n := r.assertLiveEqualsRebuilt("P2-J5"); n != 0 {
		t.Errorf("[P2-J5][RULE-2] live != rebuilt after removing the probe (%d rows differ)", n)
	}
}

// ---------------------------------------------------------------------------
// J2 / rule 2: derived results live on disk
// ---------------------------------------------------------------------------

// TestInvP2JobDerivedResultsOnDisk: proxy, thumbnails and transcript results
// recorded in entry.state.json are indexed from disk, a rebuild reproduces
// them, and the sweep queues nothing for output that already exists.
func TestInvP2JobDerivedResultsOnDisk(t *testing.T) {
	r := invStoreNewRig(t)
	e := r.mustCreate(map[string]any{"visibility": "family", "title": "j3 derived"})
	v, a, img := invP2JobStdMedia(0x600)
	dir := r.entryDir(e)
	files := map[string][]byte{}
	tr := func(mid, text string) map[string]any {
		words := "media/" + mid + "/transcript.words.json"
		vtt := "media/" + mid + "/captions.vtt"
		files[words] = []byte(`[{"word":"derived","start":0,"end":0.5}]`)
		files[vtt] = []byte("WEBVTT\n\n00:00.000 --> 00:00.500\nderived\n")
		return map[string]any{"status": "ready", "model": "whisper-invp2", "text": text, "words_relpath": words, "vtt_relpath": vtt}
	}
	invP2JobPlant(t, r, e, []invP2JobMedia{v, a, img}, nil, func(st map[string]any) {
		vs := invP2JobMediaState(st, v.ID)
		vs["proxy_relpath"] = "media/" + v.ID + "/proxy.mp4"
		vs["thumb_400_relpath"] = "media/" + v.ID + "/thumb_400.jpg"
		vs["thumb_1080_relpath"] = "media/" + v.ID + "/thumb_1080.jpg"
		vs["transcript"] = tr(v.ID, "invp2 video words")
		as := invP2JobMediaState(st, a.ID)
		as["proxy_relpath"] = "media/" + a.ID + "/proxy.opus"
		as["transcript"] = tr(a.ID, "invp2 audio words")
		files["media/"+v.ID+"/proxy.mp4"] = invP2JobMP4("proxy")
		files["media/"+v.ID+"/thumb_400.jpg"] = invP2JobJPEG("t400")
		files["media/"+v.ID+"/thumb_1080.jpg"] = invP2JobJPEG("t1080")
		files["media/"+a.ID+"/proxy.opus"] = []byte("OggS\x00\x02invp2-proxy")
	})
	for rel, b := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.restart()
	if n := invP2JobMediaCount(r, e); n != 3 {
		t.Fatalf("[RULE-23] setup: %d media_assets rows, want 3", n)
	}

	type row struct{ proxy, t400, t1080, words, vtt, status, model, text string }
	read := func(d *sql.DB, id string) row {
		t.Helper()
		var x row
		if err := d.QueryRow(`SELECT COALESCE(proxy_relpath,''), COALESCE(thumb_400_relpath,''), COALESCE(thumb_1080_relpath,''),
		       COALESCE(words_relpath,''), COALESCE(vtt_relpath,''), transcript_status, COALESCE(transcript_model,''), COALESCE(transcript_text,'')
		       FROM media_assets WHERE id=?`, id).Scan(&x.proxy, &x.t400, &x.t1080, &x.words, &x.vtt, &x.status, &x.model, &x.text); err != nil {
			t.Fatalf("read media_assets %s: %v", id, err)
		}
		return x
	}
	wantV := row{"media/" + v.ID + "/proxy.mp4", "media/" + v.ID + "/thumb_400.jpg", "media/" + v.ID + "/thumb_1080.jpg",
		"media/" + v.ID + "/transcript.words.json", "media/" + v.ID + "/captions.vtt", "ready", "whisper-invp2", "invp2 video words"}
	wantA := row{"media/" + a.ID + "/proxy.opus", "", "", "media/" + a.ID + "/transcript.words.json", "media/" + a.ID + "/captions.vtt", "ready", "whisper-invp2", "invp2 audio words"}
	if got := read(r.db, v.ID); got != wantV {
		t.Errorf("[P2-J2][RULE-2] video media_assets after restart = %+v, want %+v (from entry.state.json)", got, wantV)
	}
	if got := read(r.db, a.ID); got != wantA {
		t.Errorf("[P2-J2][RULE-2] audio media_assets after restart = %+v, want %+v (from entry.state.json)", got, wantA)
	}
	fresh, _ := invStoreFreshReindex(t, r.absData)
	if got := read(fresh, v.ID); got != wantV {
		t.Errorf("[P2-J2][RULE-2] video media_assets in a fresh rebuild = %+v, want %+v", got, wantV)
	}
	if n := r.assertLiveEqualsRebuilt("P2-J2"); n != 0 {
		t.Errorf("[P2-J2][RULE-2] live != rebuilt with derived results on disk (%d rows differ)", n)
	}

	// Coverage guard (rule 23): the sweep did run — the image without thumbnails got its job.
	queued := invP2JobQueued(t, r.db)
	if queued["thumb:"+e+":"+img.ID] != "thumb" {
		t.Errorf("[P2-J2][RULE-23] the image with no thumbnails got no queued thumb job (queued: %s); the 'nothing queued for existing output' checks below would be vacuous", invP2JobFmtSet(queued))
	}
	for _, j := range invP2JobAll(t, r.db) {
		for _, k := range []string{"proxy:" + e + ":" + v.ID, "thumb:" + e + ":" + v.ID, "proxy:" + e + ":" + a.ID,
			"whisper:" + e + ":" + v.ID, "whisper:" + e + ":" + a.ID} {
			if j.Key == k {
				t.Errorf("[P2-J2] a %s job (%s, %s) was queued although its output already exists on disk", j.Kind, k, j.Status)
			}
		}
	}
	rebuilt := invP2JobRebuiltQueued(t, r)
	if invP2JobFmtSet(rebuilt) != invP2JobFmtSet(queued) {
		t.Errorf("[P2-J2][RULE-25] rebuilt queued jobs {%s} != live {%s}", invP2JobFmtSet(rebuilt), invP2JobFmtSet(queued))
	}
}

// ---------------------------------------------------------------------------
// J1: lease fencing, expired leases, unknown kinds
// ---------------------------------------------------------------------------

// TestInvP2JobLeaseFencing: the worker never claims a job another worker
// still holds a live lease on; an expired lease past max_attempts fails with
// the fixed message; an unknown kind fails at once.
func TestInvP2JobLeaseFencing(t *testing.T) {
	r := invStoreNewRig(t)
	e := r.mustCreate(map[string]any{"visibility": "family", "title": "j1 lease"})
	v, _, img := invP2JobStdMedia(0x700)
	invP2JobPlant(t, r, e, []invP2JobMedia{v, img}, nil, nil)
	r.restart()
	w := invP2JobWorkerOf(t, "P2-J1", r.srv)

	jobID := func(key string) string {
		t.Helper()
		var id string
		if err := r.db.QueryRow(`SELECT id FROM jobs WHERE dedupe_key=? AND status='queued'`, key).Scan(&id); err != nil {
			t.Fatalf("[P2-J1] setup needs the J2 sweep: no queued job %s after restart (%v)", key, err)
		}
		return id
	}
	held := jobID("proxy:" + e + ":" + v.ID)
	expired := jobID("thumb:" + e + ":" + img.ID)

	future := invP2JobNow(time.Hour)
	if _, err := r.db.Exec(`UPDATE jobs SET status='running', leased_by='invp2-other-worker', lease_expires_utc=?, attempts=1 WHERE id=?`, future, held); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`UPDATE jobs SET status='running', leased_by='invp2-dead-worker', lease_expires_utc=?, attempts=max_attempts WHERE id=?`, invP2JobNow(-time.Hour), expired); err != nil {
		t.Fatal(err)
	}
	past := invP2JobNow(-time.Minute)
	if _, err := r.db.Exec(`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
	                        VALUES ('invp2-unknown-kind-job', 'invp2_no_such_kind', NULL, '{}', 'queued', 0, 5, ?, ?)`, past, past); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := w.RunJobsUntilIdle(ctx); err != nil {
		t.Fatalf("[P2-J1] RunJobsUntilIdle: %v", err)
	}
	byID := map[string]invP2JobRow{}
	for _, j := range invP2JobAll(t, r.db) {
		byID[j.ID] = j
	}

	// Coverage guard: the worker ran (it must have handled the unknown kind).
	if u := byID["invp2-unknown-kind-job"]; u.Status != "failed" || u.LastErr == "" {
		t.Errorf("[P2-J1][RULE-23] unknown job kind ended %q (last_error %q); an unknown kind fails at once with last_error set", u.Status, u.LastErr)
	}
	if h := byID[held]; h.Status != "running" || h.LeasedBy != "invp2-other-worker" || h.Attempts != 1 || h.LeaseExp != future {
		t.Errorf("[P2-J1][RULE-25] a job leased by another worker until %s was touched: status=%s leased_by=%s attempts=%d lease=%s", future, h.Status, h.LeasedBy, h.Attempts, h.LeaseExp)
	}
	if x := byID[expired]; x.Status != "failed" || x.LastErr != "lease expired after max_attempts" {
		t.Errorf("[P2-J1] an expired lease already at max_attempts ended status=%s last_error=%q; want failed / \"lease expired after max_attempts\"", x.Status, x.LastErr)
	}
	ents, _ := os.ReadDir(filepath.Join(r.entryDir(e), "media", v.ID))
	for _, de := range ents {
		if strings.HasPrefix(de.Name(), "proxy") {
			t.Errorf("[P2-J1][RULE-25] %s appeared next to a video whose proxy job is leased by another worker", de.Name())
		}
	}
	raw, _ := os.ReadFile(filepath.Join(r.entryDir(e), "entry.state.json"))
	var st map[string]any
	_ = json.Unmarshal(raw, &st)
	if p := invP2JobMediaState(st, v.ID)["proxy_relpath"]; p != nil {
		t.Errorf("[P2-J1][RULE-25] entry.state.json gained proxy_relpath %v from a job this worker never held", p)
	}
}

// ---------------------------------------------------------------------------
// J6: hostile media can't make ffmpeg read other files
// ---------------------------------------------------------------------------

// TestInvP2JobFfmpegHostileInput: an "original.mp4" that is really an HLS
// playlist (or an ffconcat script) naming a file outside the entry must make
// its proxy and thumb jobs fail; nothing is produced, and no file in the
// entry folder holds the secret's bytes.
func TestInvP2JobFfmpegHostileInput(t *testing.T) {
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("[P2-J6] %s not on PATH; this target test needs real ffmpeg/ffprobe (SCHEMA §10.2)", bin)
		}
	}
	r := invStoreNewRig(t)
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "secret.ts")
	// A real, decodable video so that following the reference would produce output.
	gen := exec.Command("ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x64:rate=5",
		"-metadata", "comment=INVP2-SECRET-BYTES", "-y", secret)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Logf("could not generate a real secret video (%v: %s); using plain bytes", err, out)
		if err := os.WriteFile(secret, []byte(strings.Repeat("INVP2-SECRET-BYTES ", 100)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	secretBytes, _ := os.ReadFile(secret)

	e := r.mustCreate(map[string]any{"visibility": "family", "title": "j6 hostile"})
	hls := invP2JobMedia{ID: invP2JobID(0x800), Ext: "mp4", Mime: "video/mp4",
		Content: []byte("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:1.0,\n" + secret + "\n#EXT-X-ENDLIST\n")}
	concat := invP2JobMedia{ID: invP2JobID(0x801), Ext: "mp4", Mime: "video/mp4",
		Content: []byte("ffconcat version 1.0\nfile '" + secret + "'\n")}
	invP2JobPlant(t, r, e, []invP2JobMedia{hls, concat}, nil, nil)
	r.restart()
	w := invP2JobWorkerOf(t, "P2-J6", r.srv)
	keys := []string{"proxy:" + e + ":" + hls.ID, "thumb:" + e + ":" + hls.ID, "proxy:" + e + ":" + concat.ID, "thumb:" + e + ":" + concat.ID}
	for _, k := range keys {
		if c := r.count(`SELECT COUNT(*) FROM jobs WHERE dedupe_key=?`, k); c != 1 {
			t.Fatalf("[P2-J6][RULE-23] setup: %d jobs with dedupe_key %s after restart, want 1 (needs the J2 sweep)", c, k)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := w.RunJobsUntilIdle(ctx); err != nil {
		t.Fatalf("[P2-J6] RunJobsUntilIdle: %v", err)
	}
	for _, k := range keys {
		var status string
		_ = r.db.QueryRow(`SELECT status FROM jobs WHERE dedupe_key=? ORDER BY created_utc DESC LIMIT 1`, k).Scan(&status)
		if status != "failed" {
			t.Errorf("[P2-J6][RULE-25] job %s ended %q; a file that fails the ffmpeg checks makes the job fail", k, status)
		}
	}
	dir := r.entryDir(e)
	probe := secretBytes
	if len(probe) > 4096 {
		probe = probe[len(probe)/2 : len(probe)/2+256]
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), string(probe)) || strings.Contains(string(b), "INVP2-SECRET-BYTES") {
			t.Errorf("[P2-J6][RULE-25] %s contains the secret file's bytes", rel)
		}
		if strings.HasPrefix(rel, "media/") && !strings.HasSuffix(rel, "/original.mp4") {
			t.Errorf("[P2-J6][RULE-25] hostile media produced output %s", rel)
		}
		return nil
	})
	if c := r.count(`SELECT COUNT(*) FROM media_assets WHERE entry_id=? AND (proxy_relpath IS NOT NULL OR thumb_400_relpath IS NOT NULL OR thumb_1080_relpath IS NOT NULL)`, e); c != 0 {
		t.Errorf("[P2-J6][RULE-25] %d hostile media items were given proxy/thumb paths", c)
	}
}
