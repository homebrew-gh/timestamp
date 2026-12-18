package api

// PHASE4_PROPOSALS.md P4-2 (Sam approved, 18 Dec 2026): the scheduler fills in
// the weather and news for days it missed while the server was off, looking
// back 14 days. Each day is still captured once, after it has ended.

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func p4CaptureKeys(r *invStoreRig) map[string]bool {
	rows, err := r.db.Query(`SELECT dedupe_key FROM jobs WHERE kind = 'world_capture'`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		if out[k] {
			r.t.Errorf("dedupe_key %s queued twice", k)
		}
		out[k] = true
	}
	return out
}

func TestP4SchedulerFillsInMissedDays(t *testing.T) {
	r := invStoreNewRig(t)
	clk := invP2UseClock(r, time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)) // 01:00 on the 18th in New York
	r.srv.cfg.Timezone = p4NY
	h := invP2Scheduler(t, r)

	// The 10th was captured before the server went down.
	if _, err := r.db.Exec(`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		VALUES ('old-10', 'world_capture', 'world_capture:2026-12-10', '{"utc_date":"2026-12-10"}', 'done', 1, 5, '2026-12-11T05:00:00Z', '2026-12-11T05:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := h.RunSchedulerOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	keys := p4CaptureKeys(r)
	// Yesterday (the 17th) and the 13 days before it: the 4th to the 17th.
	for d := 4; d <= 17; d++ {
		if k := fmt.Sprintf("world_capture:2026-12-%02d", d); !keys[k] {
			t.Errorf("[P4-2] missed day %s not queued", k)
		}
	}
	for _, k := range []string{"world_capture:2026-12-03", "world_capture:2026-12-18"} {
		if keys[k] {
			t.Errorf("[P4-2] %s queued: outside the 14 finished days", k)
		}
	}
	if len(keys) != 14 {
		t.Errorf("[P4-2] %d capture jobs, want 14 (the 4th..17th, the 10th already there)", len(keys))
	}

	// Further passes on the same day add nothing; the next day adds only itself.
	if err := h.RunSchedulerOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := len(p4CaptureKeys(r)); n != 14 {
		t.Errorf("[P4-2] a second pass changed the jobs to %d, want 14", n)
	}
	clk.set(time.Date(2026, 12, 19, 5, 30, 0, 0, time.UTC)) // 00:30 on the 19th in New York
	if err := h.RunSchedulerOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	keys = p4CaptureKeys(r)
	if !keys["world_capture:2026-12-18"] || len(keys) != 15 {
		t.Errorf("[P4-2] after the 18th ended: 18th queued %v, %d jobs; want true and 15", keys["world_capture:2026-12-18"], len(keys))
	}
}

// A backfilled day attaches like any other: the entry written on a day the
// server was off gets that day's weather and news when the server is back.
func TestP4MissedDayAttachesToItsEntry(t *testing.T) {
	var hits atomic.Int32
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0"?><rss><channel><title>Wire</title>`+
			`<item><title>News of the 12th</title><pubDate>Sat, 12 Dec 2026 18:00:00 GMT</pubDate></item>`+
			`<item><title>News of the 17th</title><pubDate>Thu, 17 Dec 2026 18:00:00 GMT</pubDate></item>`+
			`</channel></rss>`)
	}))
	defer feed.Close()

	r := invStoreNewRig(t)
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	invP2UseClock(r, time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC))
	r.srv.cfg.Timezone = p4NY
	h := invP2Scheduler(t, r)
	code, res := r.do("PUT", "/world/adapters", map[string]any{"adapters": []any{
		map[string]any{"adapter": "citadelwire", "enabled": true, "config": map[string]any{"url": feed.URL}},
	}})
	r.mustOK("PUT /world/adapters", code, res, 200)
	invP2DatedEntry(r, "Written while the server was off", "2026-12-12")
	invP2Pass(t, r, h, "back after a week off")

	if items := invP2WorldItems(t, r, "2026-12-12"); !invP2HasHeadline(items, "News of the 12th") || invP2HasHeadline(items, "News of the 17th") {
		t.Errorf("[P4-2] the 12th after the server came back: %v; want only that day's news", items)
	}
	if _, err := os.Stat(filepath.Join(r.archDir(), "world", "2026", "2026-12-12.json")); err != nil {
		t.Errorf("[P4-2] the missed day is not on disk: %v", err)
	}
	if hits.Load() < 14 {
		t.Errorf("[P4-2] the feed was fetched %d times, want once per missed day (14)", hits.Load())
	}
	if diff := r.assertLiveEqualsRebuilt("P4-2"); diff != 0 {
		t.Errorf("live != rebuilt after filling in missed days (%d rows)", diff)
	}
}
