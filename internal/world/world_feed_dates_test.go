package world

// SCHEMA.md §10.9 "Feeds keep only the captured day" (PHASE3_PROPOSALS.md E9).
// A feed lists many days at once (Citadel Wire's daily feed carries about two
// weeks). Capturing one UTC day must keep only items published that day, or
// every day's world context would repeat the whole feed.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const feedDatesRSS = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>CITADEL WIRE — Daily Wire</title>
<item><title>DAILY WIRE · 2026-12-15 — Day fifteen</title><link>https://example.test/15</link>
<description>Summary fifteen</description><category>DAILY WIRE</category><pubDate>Tue, 15 Dec 2026 21:30:13 GMT</pubDate></item>
<item><title>DAILY WIRE · 2026-12-14 — Day fourteen</title><link>https://example.test/14</link>
<description>Summary fourteen</description><category>DAILY WIRE</category><pubDate>Mon, 14 Dec 2026 21:30:09 GMT</pubDate></item>
<item><title>Late item, local offset</title><link>https://example.test/late</link>
<pubDate>Mon, 14 Dec 2026 20:00:00 -0500</pubDate></item>
<item><title>Undated item</title><link>https://example.test/nodate</link></item>
</channel></rss>`

const feedDatesAtom = `<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom"><title>Atom source</title>
<entry><title>Atom day fifteen</title><updated>2026-12-15T08:00:00Z</updated><link href="https://example.test/a15"/></entry>
<entry><title>Atom day fourteen</title><updated>2026-12-14T08:00:00Z</updated><link href="https://example.test/a14"/></entry>
</feed>`

func feedServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func headlines(items []string) string { return strings.Join(items, " | ") }

func TestFeedsKeepOnlyTheCapturedDay(t *testing.T) {
	cases := []struct {
		adapter, body, date string
		want                []string
	}{
		// 20:00 -0500 on the 14th is 01:00 UTC on the 15th.
		{"citadelwire", feedDatesRSS, "2026-12-15", []string{"DAILY WIRE · 2026-12-15 — Day fifteen", "Late item, local offset", "Undated item"}},
		{"citadelwire", feedDatesRSS, "2026-12-14", []string{"DAILY WIRE · 2026-12-14 — Day fourteen", "Undated item"}},
		{"rss", feedDatesRSS, "2026-12-15", []string{"DAILY WIRE · 2026-12-15 — Day fifteen", "Late item, local offset", "Undated item"}},
		{"rss", feedDatesRSS, "2026-12-10", []string{"Undated item"}},
		{"rss", feedDatesAtom, "2026-12-14", []string{"Atom day fourteen"}},
	}
	for _, c := range cases {
		srv := feedServer(t, c.body)
		ad, ok := Registry()[c.adapter]
		if !ok {
			t.Fatalf("no %s adapter registered", c.adapter)
		}
		items, err := ad.Capture(context.Background(), srv.Client(), map[string]any{"url": srv.URL}, c.date)
		if err != nil {
			t.Fatalf("%s %s: Capture: %v", c.adapter, c.date, err)
		}
		var got []string
		for _, it := range items {
			got = append(got, it.Headline)
			if it.Headline == "Undated item" {
				if it.ItemTime != nil {
					t.Errorf("[E9] %s %s: undated item got item_time %q, want none", c.adapter, c.date, *it.ItemTime)
				}
			} else if it.ItemTime == nil || !strings.HasPrefix(*it.ItemTime, c.date) {
				t.Errorf("[E9] %s %s: %q item_time = %v, want the item's own UTC time on %s", c.adapter, c.date, it.Headline, it.ItemTime, c.date)
			}
			if it.Adapter != c.adapter {
				t.Errorf("[E9] %s %s: %q labeled adapter %q, want %q", c.adapter, c.date, it.Headline, it.Adapter, c.adapter)
			}
		}
		if headlines(got) != headlines(c.want) {
			t.Errorf("[E9] %s capture of %s kept [%s], want [%s] (items published that UTC day, plus undated ones)",
				c.adapter, c.date, headlines(got), headlines(c.want))
		}
	}
}

func TestCitadelWireDailyEdition(t *testing.T) {
	srv := feedServer(t, feedDatesRSS)
	items, err := Registry()["citadelwire"].Capture(context.Background(), srv.Client(), map[string]any{"url": srv.URL}, "2026-12-14")
	if err != nil || len(items) != 2 {
		t.Fatalf("capture: %v %+v", err, items)
	}
	it := items[0]
	if it.Edition == nil || *it.Edition != "daily" {
		t.Errorf("[E9] Citadel Wire edition = %v, want \"daily\" (from the item's DAILY WIRE category)", it.Edition)
	}
	if it.Summary == nil || *it.Summary != "Summary fourteen" || it.SourceURL == nil || *it.SourceURL != "https://example.test/14" {
		t.Errorf("[E9] Citadel Wire item lost its summary or link: %+v", it)
	}
}
