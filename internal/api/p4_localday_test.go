package api

// PHASE4_PROPOSALS.md P4-1: entries and the day's weather and news follow the
// person's local day, not the UTC day. The server has one home time zone
// (config.Config.Timezone; serve --timezone). Unset, it is UTC, so every older
// test keeps its meaning.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const p4NY = "America/New_York"

// p4Times reads times from an entry's entry.json on disk.
func p4Times(t *testing.T, r *invStoreRig, id string) (recTZ string, about map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.entryDir(id), "entry.json"))
	if err != nil {
		t.Fatalf("read entry.json: %v", err)
	}
	var m struct {
		Times struct {
			RecordedTimezone string         `json:"recorded_timezone"`
			DateAbout        map[string]any `json:"date_about"`
		} `json:"times"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m.Times.RecordedTimezone, m.Times.DateAbout
}

func p4Create(t *testing.T, r *invStoreRig, times map[string]any) string {
	t.Helper()
	body := map[string]any{"type": "text", "visibility": "family", "title": "Evening note"}
	if times != nil {
		body["times"] = times
	}
	code, res := r.do("POST", "/entries", body)
	if code != 201 {
		t.Fatalf("create entry with times %v -> %d %v", times, code, res)
	}
	return res["id"].(string)
}

// An entry that names no time zone takes the server's, not "UTC"; one that
// names its own keeps it. With no server zone set, the old UTC default holds.
func TestP4EntryWithoutZoneTakesServerZone(t *testing.T) {
	r := invStoreNewRig(t)
	day := map[string]any{"date_about": map[string]any{"date_sort": "2026-12-17"}}

	id := p4Create(t, r, day)
	if rec, about := p4Times(t, r, id); rec != "UTC" || about["timezone"] != "UTC" {
		t.Errorf("no server zone: recorded_timezone %q, date_about.timezone %v; want UTC for both", rec, about["timezone"])
	}

	r.srv.cfg.Timezone = p4NY
	id = p4Create(t, r, map[string]any{"date_about": map[string]any{"date_sort": "2026-12-17"}})
	if rec, about := p4Times(t, r, id); rec != p4NY || about["timezone"] != p4NY {
		t.Errorf("[P4-1] server in New York, entry with no zone: recorded_timezone %q, date_about.timezone %v; want %s for both", rec, about["timezone"], p4NY)
	}

	id = p4Create(t, r, map[string]any{"recorded_timezone": "Europe/Paris", "date_about": map[string]any{"date_sort": "2026-12-17"}})
	if rec, about := p4Times(t, r, id); rec != "Europe/Paris" || about["timezone"] != "Europe/Paris" {
		t.Errorf("[P4-1] entry naming Europe/Paris: recorded_timezone %q, date_about.timezone %v; want the entry's own zone", rec, about["timezone"])
	}
	id = p4Create(t, r, map[string]any{"date_about": map[string]any{"date_sort": "2026-12-17", "timezone": "Asia/Tokyo"}})
	if rec, about := p4Times(t, r, id); rec != p4NY || about["timezone"] != "Asia/Tokyo" {
		t.Errorf("[P4-1] date_about.timezone Asia/Tokyo only: recorded_timezone %q (want %s), date_about.timezone %v (want Asia/Tokyo)", rec, p4NY, about["timezone"])
	}
}

// An entry sent with no date is dated today in its own zone: 23:30 on 17 Dec
// in New York is 04:30 UTC on the 18th, and the entry belongs to the 17th.
// A date that is sent is never changed. Draft Done goes the same way.
func TestP4EntryWithoutDateIsTodayInItsZone(t *testing.T) {
	r := invStoreNewRig(t)
	invP2UseClock(r, time.Date(2026, 12, 18, 4, 30, 0, 0, time.UTC))
	r.srv.cfg.Timezone = p4NY

	check := func(what, id, wantDay, wantTZ string) {
		t.Helper()
		_, about := p4Times(t, r, id)
		for _, k := range []string{"date_sort", "date_start", "date_end"} {
			if about[k] != wantDay {
				t.Errorf("[P4-1] %s: date_about.%s = %v, want %s", what, k, about[k], wantDay)
			}
		}
		if about["precision"] != "exact" || about["timezone"] != wantTZ {
			t.Errorf("[P4-1] %s: precision %v, timezone %v; want exact, %s", what, about["precision"], about["timezone"], wantTZ)
		}
	}

	check("no times at all", p4Create(t, r, nil), "2026-12-17", p4NY)
	check("times with no date", p4Create(t, r, map[string]any{"date_about": map[string]any{}}), "2026-12-17", p4NY)
	check("entry in Tokyo, no date", p4Create(t, r, map[string]any{"recorded_timezone": "Asia/Tokyo"}), "2026-12-18", "Asia/Tokyo")
	check("date sent", p4Create(t, r, map[string]any{"date_about": map[string]any{"date_sort": "1969-07-20"}}), "1969-07-20", p4NY)

	// With no server zone the same moment is the 18th (UTC).
	r.srv.cfg.Timezone = ""
	check("no server zone, no date", p4Create(t, r, nil), "2026-12-18", "UTC")
	r.srv.cfg.Timezone = p4NY

	// Draft Done (the approval path) dates a new entry the same way.
	code, d := r.do("POST", "/drafts", map[string]any{"record_type": "entry", "content": map[string]any{"type": "text", "visibility": "family", "title": "From a draft"}})
	r.mustOK("create draft", code, d, 201)
	code, done := r.do("POST", "/drafts/"+d["id"].(string)+"/done", nil)
	r.mustOK("draft done", code, done, 200)
	check("draft done, no date", done["id"].(string), "2026-12-17", p4NY)

	// Coverage guard: the fixture really straddles midnight.
	if loc, _ := time.LoadLocation(p4NY); r.srv.now().In(loc).Format("2006-01-02") == r.srv.now().UTC().Format("2006-01-02") {
		t.Fatal("fixture clock is the same day in UTC and New York; the test would pass vacuously")
	}
}

// The scheduler captures yesterday in the server's zone. At 03:00 UTC on
// 18 Dec it is still 17 Dec in New York, so the newest finished day is the 16th.
func TestP4SchedulerCapturesTheLocalYesterday(t *testing.T) {
	r := invStoreNewRig(t)
	clk := invP2UseClock(r, time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC))
	r.srv.cfg.Timezone = p4NY
	h := invP2Scheduler(t, r)
	count := func(key string) int {
		return r.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'world_capture' AND dedupe_key = ?`, key)
	}
	if err := h.RunSchedulerOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if count("world_capture:2026-12-16") != 1 || count("world_capture:2026-12-17") != 0 {
		t.Errorf("[P4-1] pass at 22:00 on 17 Dec New York time: 16th queued %d, 17th queued %d; want 1 and 0 (the 17th hasn't ended there)",
			count("world_capture:2026-12-16"), count("world_capture:2026-12-17"))
	}
	clk.set(time.Date(2026, 12, 18, 5, 1, 0, 0, time.UTC)) // 00:01 on 18 Dec in New York
	if err := h.RunSchedulerOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if count("world_capture:2026-12-17") != 1 {
		t.Errorf("[P4-1] pass just after midnight New York time on the 18th: 17th queued %d times, want 1", count("world_capture:2026-12-17"))
	}
	// With the look-back (P4-2): the 3rd..16th, then the 17th.
	if n := r.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'world_capture'`); n != worldBackfillDays+1 {
		t.Errorf("[P4-1] %d world_capture jobs, want %d", n, worldBackfillDays+1)
	}
}

// The captured day's headlines are the local day's: a 9 PM New York headline
// (02:00 UTC next day) belongs to the evening it was published. The world day
// file records the zone it was taken in.
func TestP4CaptureKeepsTheLocalDaysHeadlines(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0"?><rss><channel><title>Wire</title>`+
			`<item><title>Morning on the 17th</title><pubDate>Thu, 17 Dec 2026 14:00:00 GMT</pubDate></item>`+
			`<item><title>Evening on the 17th</title><pubDate>Fri, 18 Dec 2026 02:00:00 GMT</pubDate></item>`+
			`<item><title>Morning on the 18th</title><pubDate>Fri, 18 Dec 2026 15:00:00 GMT</pubDate></item>`+
			`<item><title>Late on the 16th</title><pubDate>Thu, 17 Dec 2026 03:30:00 GMT</pubDate></item>`+
			`</channel></rss>`)
	}))
	defer feed.Close()

	r := invStoreNewRig(t)
	r.srv.AllowOutboundHostForTest("127.0.0.1")
	invP2UseClock(r, time.Date(2026, 12, 18, 5, 30, 0, 0, time.UTC))
	r.srv.cfg.Timezone = p4NY
	h := invP2Scheduler(t, r)
	code, res := r.do("PUT", "/world/adapters", map[string]any{"adapters": []any{
		map[string]any{"adapter": "citadelwire", "enabled": true, "config": map[string]any{"url": feed.URL}},
	}})
	r.mustOK("PUT /world/adapters", code, res, 200)
	invP2DatedEntry(r, "Evening note", "2026-12-17")
	invP2Pass(t, r, h, "capture New York's 17 Dec")

	items := invP2WorldItems(t, r, "2026-12-17")
	for _, want := range []string{"Morning on the 17th", "Evening on the 17th"} {
		if !invP2HasHeadline(items, want) {
			t.Errorf("[P4-1] New York's 17 Dec lacks %q: %v", want, items)
		}
	}
	for _, wrong := range []string{"Morning on the 18th", "Late on the 16th"} {
		if invP2HasHeadline(items, wrong) {
			t.Errorf("[P4-1] New York's 17 Dec holds %q, which is another local day", wrong)
		}
	}
	raw, err := os.ReadFile(filepath.Join(r.archDir(), "world", "2026", "2026-12-17.json"))
	if err != nil {
		t.Fatalf("world day not on disk: %v", err)
	}
	var day map[string]any
	_ = json.Unmarshal(raw, &day)
	if day["timezone"] != p4NY || day["utc_date"] != "2026-12-17" {
		t.Errorf("[P4-1] world day file names utc_date %v, timezone %v; want 2026-12-17 and %s", day["utc_date"], day["timezone"], p4NY)
	}
	if diff := r.assertLiveEqualsRebuilt("P4-1 world"); diff != 0 {
		t.Errorf("live != rebuilt after a local-day capture (%d rows)", diff)
	}
}
