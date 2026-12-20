package api

// Phase 2 end-to-end findings E1–E5 (PHASE2_E2E_CHECK.md); SCHEMA.md §10.9.
// INVARIANTS rule 25 (background work is never lost) and rule 2 (live == rebuilt).
//
// The unit tests already call the world and OTS job handlers directly; these tests
// drive the server the way a running one works: the scheduler queues the work, the
// worker runs it, and the results are read back through the API and from disk.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/ots"
)

// invP2SchedulerHook is the §10.8 seam for one scheduler pass at the server clock.
type invP2SchedulerHook interface {
	RunSchedulerOnce(ctx context.Context) error
}

func invP2Scheduler(t *testing.T, r *invStoreRig) invP2SchedulerHook {
	t.Helper()
	h, ok := any(r.srv).(invP2SchedulerHook)
	if !ok {
		t.Fatalf("[E1] *Server has no RunSchedulerOnce(ctx context.Context) error seam (SCHEMA §10.8, §10.9): nothing queues world_capture on a running server")
	}
	return h
}

// invP2Clock is a settable clock shared by the server and its worker.
type invP2Clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *invP2Clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *invP2Clock) set(t time.Time) { c.mu.Lock(); c.t = t.UTC(); c.mu.Unlock() }
func (c *invP2Clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func invP2UseClock(r *invStoreRig, start time.Time) *invP2Clock {
	c := &invP2Clock{t: start.UTC()}
	r.srv.now = c.now
	r.srv.worker.SetNowForTest(c.now)
	return c
}

func invP2Run(t *testing.T, r *invStoreRig, what string) {
	t.Helper()
	if err := r.srv.RunJobsUntilIdle(context.Background()); err != nil {
		t.Fatalf("RunJobsUntilIdle (%s): %v", what, err)
	}
}

func invP2Pass(t *testing.T, r *invStoreRig, h invP2SchedulerHook, what string) {
	t.Helper()
	if err := h.RunSchedulerOnce(context.Background()); err != nil {
		t.Fatalf("[E1] RunSchedulerOnce (%s): %v", what, err)
	}
	invP2Run(t, r, what)
}

// invP2WorldItems returns the items GET /world/{date} shows the caller.
func invP2WorldItems(t *testing.T, r *invStoreRig, date string) []map[string]any {
	t.Helper()
	code, res := r.do("GET", "/world/"+date, nil)
	if code != 200 {
		t.Fatalf("GET /world/%s -> %d %v", date, code, res)
	}
	raw, _ := res["items"].([]any)
	var out []map[string]any
	for _, it := range raw {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func invP2HasHeadline(items []map[string]any, want string) bool {
	for _, it := range items {
		if h, _ := it["headline"].(string); strings.Contains(h, want) {
			return true
		}
	}
	return false
}

func invP2DatedEntry(r *invStoreRig, title, date string) string {
	return r.mustCreate(map[string]any{
		"visibility": "family",
		"title":      title,
		"times":      map[string]any{"date_about": map[string]any{"date_sort": date}},
	})
}

// TestInvP2WorldSchedulerQueuesYesterdayOnce: E1. Each scheduler pass queues
// world_capture for yesterday's UTC date, once per date whatever the job's status,
// and never for today.
func TestInvP2WorldSchedulerQueuesYesterdayOnce(t *testing.T) {
	r := invStoreNewRig(t)
	clk := invP2UseClock(r, time.Date(2026, 5, 2, 0, 30, 0, 0, time.UTC))
	h := invP2Scheduler(t, r)
	ctx := context.Background()
	count := func(key string) int {
		return r.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'world_capture' AND dedupe_key = ?`, key)
	}

	if err := h.RunSchedulerOnce(ctx); err != nil {
		t.Fatalf("[E1] RunSchedulerOnce: %v", err)
	}
	if n := count("world_capture:2026-05-01"); n != 1 {
		t.Fatalf("[E1][RULE-25] after one pass on 2026-05-02: %d world_capture:2026-05-01 jobs, want 1 (SCHEMA §10.9)", n)
	}
	var payload string
	_ = r.db.QueryRow(`SELECT payload_json FROM jobs WHERE dedupe_key = 'world_capture:2026-05-01'`).Scan(&payload)
	var p map[string]any
	if err := json.Unmarshal([]byte(payload), &p); err != nil || p["utc_date"] != "2026-05-01" {
		t.Errorf("[E1] world_capture payload = %q, want {\"utc_date\":\"2026-05-01\"}", payload)
	}
	if n := count("world_capture:2026-05-02"); n != 0 {
		t.Errorf("[E1] a pass on 2026-05-02 queued a capture for today (%d jobs); only a date that has ended is captured", n)
	}

	if err := h.RunSchedulerOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`UPDATE jobs SET status = 'done' WHERE dedupe_key = 'world_capture:2026-05-01'`); err != nil {
		t.Fatal(err)
	}
	if err := h.RunSchedulerOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count("world_capture:2026-05-01"); n != 1 {
		t.Errorf("[E1] after three passes (one after the job finished): %d jobs for 2026-05-01, want exactly 1 (once per date, any status)", n)
	}

	clk.set(time.Date(2026, 5, 3, 0, 0, 5, 0, time.UTC))
	if err := h.RunSchedulerOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count("world_capture:2026-05-02"); n != 1 {
		t.Errorf("[E1][RULE-25] after the date rolled over: %d world_capture:2026-05-02 jobs, want 1", n)
	}
	// P4-2 (Sam, 18 Dec 2026): each pass also fills in missed days, looking back
	// worldBackfillDays finished days, so two days of passes give that window plus one.
	if n := r.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'world_capture'`); n != worldBackfillDays+1 {
		t.Errorf("[E1] %d world_capture jobs after passes on two days, want %d (the look-back window plus the new day)", n, worldBackfillDays+1)
	}
}

// TestInvP2WorldCaptureAttachesToEntryDays: E1. On a running server a day with an
// entry gets its world context; a day without one gets nothing under archives/ until
// an entry lands on it, and then it comes from staging without fetching again.
func TestInvP2WorldCaptureAttachesToEntryDays(t *testing.T) {
	var hits atomic.Int32
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0"?><rss><channel><title>Wire</title><item><title>Historic Orbit</title><description>Capsule splashed down</description></item></channel></rss>`)
	}))
	defer feed.Close()

	r := invStoreNewRig(t)
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	clk := invP2UseClock(r, time.Date(2026, 5, 2, 0, 30, 0, 0, time.UTC))
	h := invP2Scheduler(t, r)

	code, res := r.do("PUT", "/world/adapters", map[string]any{"adapters": []any{
		// citadelwire uses the admin client, which AllowOutboundHostForTest opens to
		// the loopback test feed; user-entered feeds (rss) can never reach it (rule 26).
		map[string]any{"adapter": "citadelwire", "enabled": true, "config": map[string]any{"url": feed.URL}},
	}})
	r.mustOK("PUT /world/adapters", code, res, 200)
	invP2DatedEntry(r, "May day", "2026-05-01")

	// A day with an entry: captured after it ends and attached.
	invP2Pass(t, r, h, "capture 2026-05-01")
	if items := invP2WorldItems(t, r, "2026-05-01"); !invP2HasHeadline(items, "Historic Orbit") {
		t.Errorf("[E1][RULE-25] GET /world/2026-05-01 after the nightly pass = %v; want the captured headline (the roadmap's \"attaches automatically\")", items)
	}
	if _, err := os.Stat(filepath.Join(r.archDir(), "world", "2026", "2026-05-01.json")); err != nil {
		t.Errorf("[E1][RULE-2] world day 2026-05-01 not on disk: %v", err)
	}
	if hits.Load() == 0 {
		t.Fatalf("[E1] the feed was never fetched: nothing ran the capture")
	}

	// A day with no entry: captured, but nothing under archives/.
	clk.set(time.Date(2026, 5, 3, 0, 30, 0, 0, time.UTC))
	before := hits.Load()
	invP2Pass(t, r, h, "capture 2026-05-02")
	if hits.Load() == before {
		t.Fatalf("[E1] the capture for 2026-05-02 never fetched the feed")
	}
	if _, err := os.Stat(filepath.Join(r.archDir(), "world", "2026", "2026-05-02.json")); err == nil {
		t.Errorf("[E1] world day 2026-05-02 was written under archives/ though no entry is on that date (SCHEMA §10.9: staging only)")
	}
	if items := invP2WorldItems(t, r, "2026-05-02"); len(items) != 0 {
		t.Errorf("[E1] GET /world/2026-05-02 shows %d items before any entry lands on that date", len(items))
	}

	// An entry lands on that date later: promoted from staging, no second fetch.
	afterCapture := hits.Load()
	invP2DatedEntry(r, "Back-filled", "2026-05-02")
	invP2Run(t, r, "promote 2026-05-02")
	if items := invP2WorldItems(t, r, "2026-05-02"); !invP2HasHeadline(items, "Historic Orbit") {
		t.Errorf("[E1][RULE-25] GET /world/2026-05-02 after an entry landed on it = %v; want the staged headline (promote on entry)", items)
	}
	if hits.Load() != afterCapture {
		t.Errorf("[E1] promoting 2026-05-02 fetched the feed again (%d -> %d); promote copies from staging", afterCapture, hits.Load())
	}
	if diff := r.assertLiveEqualsRebuilt("E1-WORLD"); diff != 0 {
		t.Errorf("[E1][RULE-2] live != rebuilt after capture and promote (%d rows)", diff)
	}
}

// invP2Calendar is a fake OpenTimestamps calendar. It answers /digest with a pending
// attestation naming itself, and /timestamp/ with a Bitcoin attestation once anchored.
type invP2Calendar struct {
	srv      *httptest.Server
	anchored atomic.Bool
	digests  atomic.Int32
}

func invP2NewCalendar(t *testing.T) *invP2Calendar {
	t.Helper()
	c := &invP2Calendar{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/digest":
			c.digests.Add(1)
			b, _ := io.ReadAll(r.Body)
			var dig [32]byte
			copy(dig[:], b)
			p, err := ots.Parse(ots.BuildTestPendingProof(dig, c.srv.URL))
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(p.Ops)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/timestamp/"):
			if !c.anchored.Load() {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, "Pending confirmation in Bitcoin blockchain")
				return
			}
			_, _ = w.Write(ots.BuildTestBitcoinAttestation(850123))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func invP2EntryOTS(t *testing.T, r *invStoreRig, id string) (status string, block int64) {
	t.Helper()
	if err := r.db.QueryRow(`SELECT ots_status, COALESCE(ots_btc_block, 0) FROM entries WHERE id = ?`, id).Scan(&status, &block); err != nil {
		t.Fatal(err)
	}
	return status, block
}

func invP2ProofInfo(t *testing.T, r *invStoreRig, id string) ots.AttestationInfo {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.entryDir(id), "entry.json.ots"))
	if err != nil {
		t.Fatalf("read entry.json.ots: %v", err)
	}
	p, err := ots.Parse(raw)
	if err != nil {
		t.Fatalf("parse entry.json.ots: %v", err)
	}
	info, err := p.Inspect()
	if err != nil {
		t.Fatalf("inspect entry.json.ots: %v", err)
	}
	return info
}

// TestInvP2OTSNoCalendarsNeverSilentlyDone: E2. Sealing on with no calendars never
// reports a stamp as done while the entry stays unsealed.
func TestInvP2OTSNoCalendarsNeverSilentlyDone(t *testing.T) {
	r := invStoreNewRig(t)
	r.srv.cfg.OTSEnabled = true
	r.srv.cfg.OTSCalendars = nil
	id := r.mustCreate(map[string]any{"visibility": "family", "title": "no calendars"})
	invP2Run(t, r, "ots_stamp without calendars")

	var status, lastErr string
	if err := r.db.QueryRow(`SELECT status, COALESCE(last_error, '') FROM jobs WHERE kind = 'ots_stamp' ORDER BY created_utc DESC LIMIT 1`).Scan(&status, &lastErr); err != nil {
		t.Fatalf("[E2] no ots_stamp job was queued with sealing on: %v", err)
	}
	if st, _ := invP2EntryOTS(t, r, id); st == "none" && status == "done" {
		t.Errorf("[E2] ots_stamp finished as done but the entry is still unsealed (ots_status none): sealing silently did nothing")
	}
	if status != "failed" || !strings.Contains(lastErr, "no OTS calendars configured") {
		t.Errorf("[E2] ots_stamp with no calendars: status %q, last_error %q; want failed with \"no OTS calendars configured\" (SCHEMA §10.9)", status, lastErr)
	}
}

// TestInvP2OTSStampsAtEveryCalendar: E3. The digest goes to every calendar and every
// answer is merged into one proof; a calendar that is down doesn't stop the stamp,
// and the upgrade asks every pending calendar.
func TestInvP2OTSStampsAtEveryCalendar(t *testing.T) {
	a, b := invP2NewCalendar(t), invP2NewCalendar(t)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer down.Close()

	r := invStoreNewRig(t)
	clk := invP2UseClock(r, time.Now().UTC())
	r.srv.cfg.OTSEnabled = true
	r.srv.cfg.OTSCalendars = []string{b.srv.URL, down.URL, a.srv.URL}
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	id := r.mustCreate(map[string]any{"visibility": "family", "title": "every calendar"})
	invP2Run(t, r, "stamp")

	if a.digests.Load() == 0 || b.digests.Load() == 0 {
		t.Errorf("[E3] digest submitted to calendar A %d times and B %d times; want both (SCHEMA §10.9)", a.digests.Load(), b.digests.Load())
	}
	info := invP2ProofInfo(t, r, id)
	has := map[string]bool{}
	for _, u := range info.PendingCalendar {
		has[strings.TrimRight(u, "/")] = true
	}
	if !has[a.srv.URL] || !has[b.srv.URL] {
		t.Errorf("[E3] proof's pending calendars = %v; want both %s and %s merged into one proof", info.PendingCalendar, a.srv.URL, b.srv.URL)
	}
	if st, _ := invP2EntryOTS(t, r, id); st != "pending" {
		t.Errorf("[E3] after stamping with one calendar down: ots_status %q, want pending", st)
	}

	// Only A anchors; B keeps saying "not yet". The upgrade must still find A's.
	a.anchored.Store(true)
	for i := 0; i < 4; i++ {
		clk.add(time.Hour)
		invP2Run(t, r, "upgrade")
	}
	if st, block := invP2EntryOTS(t, r, id); st != "verified" || block != 850123 {
		t.Errorf("[E3] after calendar A anchored: ots_status %q block %d; want verified at 850123 (upgrade asks every pending calendar)", st, block)
	}
	if diff := r.assertLiveEqualsRebuilt("E3-OTS"); diff != 0 {
		t.Errorf("[E3][RULE-2] live != rebuilt after a multi-calendar stamp and upgrade (%d rows)", diff)
	}
}

// TestInvP2OTSUpgradeWaitsForBitcoin: E4. "Not yet anchored" is not a failure: the
// upgrade keeps checking hourly and gives up only after 7 days pending.
func TestInvP2OTSUpgradeWaitsForBitcoin(t *testing.T) {
	cal := invP2NewCalendar(t)
	r := invStoreNewRig(t)
	start := time.Now().UTC().Truncate(time.Second)
	clk := invP2UseClock(r, start)
	r.srv.cfg.OTSEnabled = true
	r.srv.cfg.OTSCalendars = []string{cal.srv.URL}
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	id := r.mustCreate(map[string]any{"visibility": "family", "title": "slow bitcoin"})
	invP2Run(t, r, "stamp")
	if st, _ := invP2EntryOTS(t, r, id); st != "pending" {
		t.Fatalf("[E4] setup: ots_status %q after stamping, want pending", st)
	}

	upgradeState := func() (string, string) {
		var st, le string
		_ = r.db.QueryRow(`SELECT status, COALESCE(last_error, '') FROM jobs WHERE kind = 'ots_upgrade' ORDER BY created_utc DESC LIMIT 1`).Scan(&st, &le)
		return st, le
	}
	passes := 0
	for clk.now().Sub(start) < 7*24*time.Hour-2*time.Hour {
		clk.add(time.Hour)
		invP2Run(t, r, "upgrade, not yet anchored")
		passes++
		if st, le := upgradeState(); st == "failed" {
			t.Fatalf("[E4][RULE-25] ots_upgrade failed after %v pending (%d hourly passes, last_error %q); waiting for Bitcoin is not a failure before 7 days (SCHEMA §10.9)", clk.now().Sub(start), passes, le)
		}
		if st, _ := invP2EntryOTS(t, r, id); st != "pending" {
			t.Fatalf("[E4] ots_status %q while the calendar still says not yet", st)
		}
	}
	if passes < 100 {
		t.Fatalf("[RULE-23] only %d hourly passes ran", passes)
	}

	for clk.now().Sub(start) < 7*24*time.Hour+3*time.Hour {
		clk.add(time.Hour)
		invP2Run(t, r, "upgrade past 7 days")
	}
	if st, le := upgradeState(); st != "failed" || !strings.Contains(le, "not anchored after 7 days") {
		t.Errorf("[E4] after 7 days pending: ots_upgrade status %q last_error %q; want failed with \"not anchored after 7 days\"", st, le)
	}
}

// TestInvP2OTSReferenceClientReadsProof: E3/roadmap. A proof the server wrote, pending
// at two calendars and then anchored, is read by the reference client's `ots info`.
// Runs when TIMESTAMP_OTS_CLI names the reference `ots` executable.
func TestInvP2OTSReferenceClientReadsProof(t *testing.T) {
	cli := os.Getenv("TIMESTAMP_OTS_CLI")
	if cli == "" {
		t.Skip("set TIMESTAMP_OTS_CLI to the reference OpenTimestamps `ots` client to run this check (SCHEMA §10.9)")
	}
	a, b := invP2NewCalendar(t), invP2NewCalendar(t)
	r := invStoreNewRig(t)
	clk := invP2UseClock(r, time.Now().UTC())
	r.srv.cfg.OTSEnabled = true
	r.srv.cfg.OTSCalendars = []string{a.srv.URL, b.srv.URL}
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	id := r.mustCreate(map[string]any{"visibility": "family", "title": "reference client"})
	invP2Run(t, r, "stamp")

	info := func(stage string) string {
		t.Helper()
		dir := t.TempDir()
		for _, name := range []string{"entry.json", "entry.json.ots"} {
			b, err := os.ReadFile(filepath.Join(r.entryDir(id), name))
			if err != nil {
				t.Fatalf("%s: read %s: %v", stage, name, err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		out, err := exec.Command(cli, "info", filepath.Join(dir, "entry.json.ots")).CombinedOutput()
		if err != nil {
			t.Fatalf("[E3] %s: reference `ots info` rejected the server's proof: %v\n%s", stage, err, out)
		}
		return string(out)
	}
	pending := info("pending")
	if !strings.Contains(pending, "PendingAttestation") {
		t.Errorf("[E3] reference client sees no pending attestation:\n%s", pending)
	}

	a.anchored.Store(true)
	for i := 0; i < 4; i++ {
		clk.add(time.Hour)
		invP2Run(t, r, "upgrade")
	}
	anchored := info("anchored")
	if !strings.Contains(anchored, "BitcoinBlockHeaderAttestation(850123)") {
		t.Errorf("[E3] reference client doesn't see the Bitcoin attestation after upgrade:\n%s", anchored)
	}
}

// TestInvP2OTSRevisionReSealsCleanly verifies that revising a stamped or
// unstamped entry archives any prior entry.json.ots into revisions/, removes
// the stale root proof, resets ots_status to "none" so a fresh ots_stamp runs
// for the new manifest SHA, rejects mismatched proofs in ots_upgrade, and
// restores entry.json.ots on DB failure rollback.
func TestInvP2OTSRevisionReSealsCleanly(t *testing.T) {
	cal := invP2NewCalendar(t)
	r := invStoreNewRig(t)
	clk := invP2UseClock(r, time.Now().UTC().Truncate(time.Second))
	r.srv.cfg.OTSEnabled = true
	r.srv.cfg.OTSCalendars = []string{cal.srv.URL}
	r.srv.AllowOutboundHostForTest("127.0.0.1")

	// 1. Stamp and verify v1.
	id := r.mustCreate(map[string]any{"visibility": "family", "title": "v1"})
	invP2Run(t, r, "stamp v1")
	cal.anchored.Store(true)
	clk.add(time.Hour)
	invP2Run(t, r, "upgrade v1")
	if st, block := invP2EntryOTS(t, r, id); st != "verified" || block != 850123 {
		t.Fatalf("setup: v1 ots_status=%q block=%d, want verified 850123", st, block)
	}
	var v1SHA string
	if err := r.db.QueryRow(`SELECT manifest_sha256 FROM entries WHERE id = ?`, id).Scan(&v1SHA); err != nil {
		t.Fatal(err)
	}
	v1ProofBytes, err := os.ReadFile(filepath.Join(r.entryDir(id), "entry.json.ots"))
	if err != nil {
		t.Fatal(err)
	}

	// 2. DB-failure rollback of a revision must restore v1's entry.json.ots byte-for-byte.
	r.db.Exec(`CREATE TEMP TRIGGER fail_rev_idx BEFORE UPDATE ON entries BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	code, _ := r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 1, "title": "rolled back"})
	if code < 400 {
		t.Fatalf("setup: expected injected DB failure, got %d", code)
	}
	r.db.Exec(`DROP TRIGGER fail_rev_idx`)
	afterRollbackOTS, err := os.ReadFile(filepath.Join(r.entryDir(id), "entry.json.ots"))
	if err != nil || !bytes.Equal(afterRollbackOTS, v1ProofBytes) {
		t.Fatalf("[RULE-3] failed revision did not restore entry.json.ots byte-for-byte (err=%v)", err)
	}

	// 3. Revise v1 -> v2.
	code, res := r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 1, "title": "v2"})
	r.mustOK("revise to v2", code, res, 200)

	var v2SHA string
	if err := r.db.QueryRow(`SELECT manifest_sha256 FROM entries WHERE id = ?`, id).Scan(&v2SHA); err != nil {
		t.Fatal(err)
	}
	if v2SHA == v1SHA {
		t.Fatal("setup: v2 SHA equals v1 SHA")
	}
	if _, err := os.Stat(filepath.Join(r.entryDir(id), "entry.json.ots")); !os.IsNotExist(err) {
		t.Errorf("stale root entry.json.ots remained after revision (err=%v)", err)
	}
	revEnts, err := os.ReadDir(filepath.Join(r.entryDir(id), "revisions"))
	if err != nil {
		t.Fatal(err)
	}
	hasV1RevOTS := false
	for _, de := range revEnts {
		if strings.HasPrefix(de.Name(), "v1_") && strings.HasSuffix(de.Name(), ".json.ots") {
			hasV1RevOTS = true
		}
	}
	if !hasV1RevOTS {
		t.Errorf("revisions/ missing archived v1_*.json.ots")
	}
	if st, block := invP2EntryOTS(t, r, id); st != "none" || block != 0 {
		t.Errorf("after revision: ots_status=%q block=%d, want none 0", st, block)
	}
	var v2RevProof sql.NullString
	if err := r.db.QueryRow(`SELECT ots_proof_relpath FROM entry_revisions WHERE entry_id = ? AND version = 2`, id).Scan(&v2RevProof); err != nil {
		t.Fatal(err)
	}
	if v2RevProof.Valid {
		t.Errorf("v2 entry_revisions.ots_proof_relpath = %q, want NULL before v2 is stamped", v2RevProof.String)
	}

	// 4. Stamp and upgrade v2: resulting proof digest MUST match v2SHA, not v1SHA.
	invP2Run(t, r, "stamp v2")
	clk.add(time.Hour)
	invP2Run(t, r, "upgrade v2")
	if st, block := invP2EntryOTS(t, r, id); st != "verified" || block != 850123 {
		t.Errorf("v2 after stamp+upgrade: ots_status=%q block=%d, want verified 850123", st, block)
	}
	v2Raw, err := os.ReadFile(filepath.Join(r.entryDir(id), "entry.json.ots"))
	if err != nil {
		t.Fatalf("read v2 entry.json.ots: %v", err)
	}
	v2Parsed, err := ots.Parse(v2Raw)
	if err != nil {
		t.Fatalf("parse v2 entry.json.ots: %v", err)
	}
	if gotDig := fmt.Sprintf("%x", v2Parsed.Digest); gotDig != v2SHA {
		t.Errorf("v2 entry.json.ots digest = %s, want v2 manifest sha %s (v1 was %s)", gotDig, v2SHA, v1SHA)
	}

	// 5. Revising an unstamped entry resets cleanly to "none" and stamps v2 without ENOENT.
	cal.anchored.Store(false)
	id2 := r.mustCreate(map[string]any{"visibility": "family", "title": "unstamped v1"})
	code, res = r.do("PATCH", "/entries/"+id2, map[string]any{"expected_revision": 1, "title": "unstamped v2"})
	r.mustOK("revise unstamped entry", code, res, 200)
	if st, _ := invP2EntryOTS(t, r, id2); st != "none" {
		t.Errorf("unstamped revised entry ots_status = %q, want none", st)
	}
	invP2Run(t, r, "stamp unstamped v2")
	if st, _ := invP2EntryOTS(t, r, id2); st != "pending" {
		t.Errorf("unstamped v2 after stamp: ots_status = %q, want pending", st)
	}

	// 6. Digest mismatch protection in ots_upgrade: plant v1 proof onto a pending entry with a different SHA.
	id3 := r.mustCreate(map[string]any{"visibility": "family", "title": "mismatch"})
	invP2Run(t, r, "stamp id3")
	if err := os.WriteFile(filepath.Join(r.entryDir(id3), "entry.json.ots"), v1ProofBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`DELETE FROM jobs WHERE kind = 'ots_upgrade' AND dedupe_key LIKE ?`, "ots_upgrade:"+id3+"%"); err != nil {
		t.Fatal(err)
	}
	nowStr := clk.now().Format(time.RFC3339)
	if _, err := r.db.Exec(
		`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES (?, 'ots_upgrade', ?, ?, 'queued', 0, 5, ?, ?)`,
		"mismatch-upgrade-job", "ots_upgrade:"+id3+":mismatch", fmt.Sprintf(`{"entry_id":%q}`, id3), nowStr, nowStr,
	); err != nil {
		t.Fatal(err)
	}
	invP2Run(t, r, "upgrade mismatched proof")
	var jobStatus, jobErr string
	if err := r.db.QueryRow(`SELECT status, COALESCE(last_error, '') FROM jobs WHERE id = 'mismatch-upgrade-job'`).Scan(&jobStatus, &jobErr); err != nil {
		t.Fatal(err)
	}
	if jobStatus != "failed" || !strings.Contains(jobErr, "digest") {
		t.Errorf("mismatched proof ots_upgrade: status=%q err=%q, want failed mentioning digest", jobStatus, jobErr)
	}
	if st, _ := invP2EntryOTS(t, r, id3); st != "pending" {
		t.Errorf("mismatched proof wrongly changed ots_status to %q, want pending", st)
	}
}

// TestInvP2WorldNonAdminCannotSetCitadelWireURL verifies that a non-admin
// archive owner cannot configure a custom URL on an admin-client adapter
// (citadelwire), preventing SSRF into OUTBOUND_ALLOWED_HOSTS.
func TestInvP2WorldNonAdminCannotSetCitadelWireURL(t *testing.T) {
	r := invStoreNewRig(t)
	_, alex := r.inviteMember("alex")
	if alex == "" {
		t.Fatal("setup: invite alex failed")
	}
	code, res := r.doRoot(alex, "POST", "/api/v1/archives", map[string]any{
		"slug": "alexarch", "title": "Alex Archive", "kind": "personal",
	})
	r.mustOK("alex creates archive", code, res, 201)

	// Non-admin archive owner trying to set custom citadelwire URL -> 403.
	code, res = r.doRoot(alex, "PUT", "/api/v1/archives/alexarch/world/adapters", map[string]any{
		"adapters": []any{map[string]any{
			"adapter": "citadelwire", "enabled": true, "config": map[string]any{"url": "http://127.0.0.1:12345/feed"},
		}},
	})
	if code != 403 {
		t.Errorf("[RULE-26][§10.4] non-admin archive owner set custom citadelwire URL -> %d %v, want 403", code, res)
	}
	// Non-admin enabling citadelwire with no custom URL still succeeds.
	code, res = r.doRoot(alex, "PUT", "/api/v1/archives/alexarch/world/adapters", map[string]any{
		"adapters": []any{map[string]any{
			"adapter": "citadelwire", "enabled": true, "config": map[string]any{},
		}},
	})
	r.mustOK("non-admin enables citadelwire without custom url", code, res, 200)
	// Server admin CAN set custom citadelwire URL.
	code, res = r.doRoot(r.tok, "PUT", "/api/v1/archives/family/world/adapters", map[string]any{
		"adapters": []any{map[string]any{
			"adapter": "citadelwire", "enabled": true, "config": map[string]any{"url": "http://127.0.0.1:12345/feed"},
		}},
	})
	r.mustOK("admin sets custom citadelwire url", code, res, 200)
}
