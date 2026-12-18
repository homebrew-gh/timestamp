package world

// PHASE4_PROPOSALS.md P4-1: a captured day is a day in the server's time zone,
// carried on the context (WithLocation). With none, it is a UTC day, as before.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

const localDayRSS = `<?xml version="1.0"?><rss><channel><title>Wire</title>
<item><title>Morning 17</title><pubDate>Thu, 17 Dec 2026 14:00:00 GMT</pubDate></item>
<item><title>Evening 17</title><pubDate>Fri, 18 Dec 2026 02:00:00 GMT</pubDate></item>
<item><title>Morning 18</title><pubDate>Fri, 18 Dec 2026 15:00:00 GMT</pubDate></item>
</channel></rss>`

func TestFeedsKeepTheLocalDay(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		ctx  context.Context
		day  string
		want []string
	}{
		{"New York 17th", WithLocation(context.Background(), ny), "2026-12-17", []string{"Morning 17", "Evening 17"}},
		{"New York 18th", WithLocation(context.Background(), ny), "2026-12-18", []string{"Morning 18"}},
		{"UTC 17th (no zone)", context.Background(), "2026-12-17", []string{"Morning 17"}},
		{"UTC 18th (no zone)", context.Background(), "2026-12-18", []string{"Evening 17", "Morning 18"}},
	}
	for _, adapter := range []string{"rss", "citadelwire"} {
		for _, c := range cases {
			srv := feedServer(t, localDayRSS)
			res := RunAdapterIsolated(c.ctx, Registry()[adapter], srv.Client(), map[string]any{"url": srv.URL}, c.day, 0)
			if res.Err != nil {
				t.Fatalf("%s %s: %v", adapter, c.name, res.Err)
			}
			var got []string
			for _, it := range res.Items {
				got = append(got, it.Headline)
				if it.ItemTime == nil {
					t.Errorf("%s %s: %q lost its item_time", adapter, c.name, it.Headline)
				} else if ts, err := time.Parse(time.RFC3339, *it.ItemTime); err != nil || ts.Location() != time.UTC {
					t.Errorf("[P4-1] %s %s: item_time %q is not a UTC timestamp", adapter, c.name, *it.ItemTime)
				}
			}
			if headlines(got) != headlines(c.want) {
				t.Errorf("[P4-1] %s %s: got %v, want %v", adapter, c.name, got, c.want)
			}
		}
	}
}

func TestOpenMeteoAsksForTheLocalDay(t *testing.T) {
	var gotQuery atomic.Value
	meteo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotQuery.Store(req.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"daily_units":{"temperature_2m_max":"°C","temperature_2m_min":"°C","precipitation_sum":"mm"},`+
			`"daily":{"time":["2026-12-17"],"temperature_2m_max":[5.1],"temperature_2m_min":[-1.2],"precipitation_sum":[0.0]}}`)
	}))
	defer meteo.Close()
	ny, _ := time.LoadLocation("America/New_York")
	ad := Registry()["openmeteo"]

	zoneOf := func(ctx context.Context, rawURL string) string {
		t.Helper()
		res := RunAdapterIsolated(ctx, ad, meteo.Client(), map[string]any{"url": rawURL}, "2026-12-17", 0)
		if res.Err != nil || len(res.Items) != 1 {
			t.Fatalf("Capture %s: %v %v", rawURL, res.Err, res.Items)
		}
		q, _ := url.ParseQuery(gotQuery.Load().(string))
		if q.Get("start_date") != "2026-12-17" || q.Get("end_date") != "2026-12-17" {
			t.Errorf("asked for %s..%s, want 2026-12-17", q.Get("start_date"), q.Get("end_date"))
		}
		return q.Get("timezone")
	}
	base := meteo.URL + "/v1/forecast?latitude=40.7&longitude=-74"
	if z := zoneOf(WithLocation(context.Background(), ny), base); z != "America/New_York" {
		t.Errorf("[P4-1] server in New York: Open-Meteo asked with timezone %q, want America/New_York", z)
	}
	if z := zoneOf(context.Background(), base); z != "UTC" {
		t.Errorf("no server zone: Open-Meteo asked with timezone %q, want UTC", z)
	}
	if z := zoneOf(WithLocation(context.Background(), ny), base+"&timezone=Europe%2FParis"); z != "Europe/Paris" {
		t.Errorf("[P4-1] a custom URL's own timezone was replaced: got %q, want Europe/Paris", z)
	}
}
