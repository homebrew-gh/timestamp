package themekit

// PHASE4_PROPOSALS.md P4-1: the shell's New Entry screen dates an entry in the
// person's own day and says which zone that day is in, whatever the server's.

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestNewEntryCarriesTheBrowsersZone(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	const zone = "Pacific/Kiritimati" // UTC+14: its day is not UTC's for most of the day
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "dater", "name": "Dater", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><p>dater</p><script src="app.js"></script>`,
		"app.js":     `parent.postMessage({v: 1, id: 1, op: "action", args: {kind: "new", prefill: {title: "Late night"}}}, "*");`,
	})
	var inst *Instance
	ctx, _ := shellPageWith(t, dir, "empty", 1280, 800, func(in *Instance) { inst = in }, chromedp.Env("TZ="+zone))
	if got := evalT[string](t, ctx, `Intl.DateTimeFormat().resolvedOptions().timeZone`); got != zone {
		t.Fatalf("browser runs in %q, want %q: the fixture didn't take", got, zone)
	}
	if err := chromedp.Do(ctx, chromedp.WaitVisible(chromedp.ID("action-submit")), chromedp.Click(chromedp.ID("action-submit")), chromedp.Sleep(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, list, err := inst.do("GET", "/api/v1/archives/family/entries", nil)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := list["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("want one new entry, got %v", list)
	}
	id := entries[0].(map[string]any)["id"].(string)
	_, e, err := inst.do("GET", "/api/v1/archives/family/entries/"+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := e["entry"].(map[string]any)
	times, _ := entry["times"].(map[string]any)
	about, _ := times["date_about"].(map[string]any)
	if times["recorded_timezone"] != zone || about["timezone"] != zone {
		t.Errorf("[P4-1] entry from a browser in %s: recorded_timezone %v, date_about.timezone %v; want %s for both", zone, times["recorded_timezone"], about["timezone"], zone)
	}
	if today := time.Now().In(loc).Format("2006-01-02"); about["date_sort"] != today {
		t.Errorf("[P4-1] entry dated %v, want today in %s (%s)", about["date_sort"], zone, today)
	}
}
