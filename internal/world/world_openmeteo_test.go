package world

// PHASE2_E2E_CHECK.md E5; SCHEMA.md §10.9 "Weather is readable". Called directly
// with a plain client: the outbound policy (rule 26) keeps the server's own
// clients away from a loopback test server.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenMeteoSummaryIsReadableForCapturedDate(t *testing.T) {
	var gotQuery atomic.Value
	meteo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotQuery.Store(req.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"daily_units":{"temperature_2m_max":"°C","temperature_2m_min":"°C","precipitation_sum":"mm"},`+
			`"daily":{"time":["2026-04-30","2026-05-01","2026-05-02"],"temperature_2m_max":[20.1,12.3,25.6],`+
			`"temperature_2m_min":[9.9,4.5,14.2],"precipitation_sum":[3.3,0.8,0.0]}}`)
	}))
	defer meteo.Close()

	ad, ok := Registry()["openmeteo"]
	if !ok {
		t.Fatal("no openmeteo adapter registered")
	}
	cfg := map[string]any{"url": meteo.URL + "/v1/forecast?latitude=40&longitude=-75", "label": "Home"}
	items, err := ad.Capture(context.Background(), meteo.Client(), cfg, "2026-05-01")
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if len(items) != 1 || items[0].Summary == nil {
		t.Fatalf("[E5] want one weather item with a summary, got %+v", items)
	}
	summary := *items[0].Summary
	if strings.ContainsAny(summary, "{}[") || strings.Contains(summary, "temperature_2m") {
		t.Errorf("[E5] weather summary is the raw response: %q (SCHEMA §10.9: one readable line)", summary)
	}
	for _, want := range []string{"12.3", "4.5", "0.8"} {
		if !strings.Contains(summary, want) {
			t.Errorf("[E5] weather summary %q lacks %s from 2026-05-01's values", summary, want)
		}
	}
	for _, wrong := range []string{"20.1", "25.6"} {
		if strings.Contains(summary, wrong) {
			t.Errorf("[E5] weather summary %q uses another day's value %s", summary, wrong)
		}
	}
	q, _ := gotQuery.Load().(string)
	if !strings.Contains(q, "start_date=2026-05-01") || !strings.Contains(q, "end_date=2026-05-01") {
		t.Errorf("[E5] Open-Meteo request query %q doesn't ask for the captured date (start_date=end_date=2026-05-01)", q)
	}
}
