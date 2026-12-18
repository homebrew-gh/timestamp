package themekit

// Group by day (SCHEMA §11.11): the shell's Days button, the setting it
// saves, the view event, and the built-in wall's day cards.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// frameEval evaluates expr inside the theme frame. The page must run with
// site isolation off (inProcessFrames) so the frame shares its process.
func frameEval[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	var out T
	t2 := true
	err := chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		tree, err := chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
		if err != nil {
			return err
		}
		if tree.FrameTree == nil || len(tree.FrameTree.ChildFrames) == 0 {
			return fmt.Errorf("no theme frame")
		}
		world, err := chromedp.Call(ctx, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{FrameID: tree.FrameTree.ChildFrames[0].Frame.ID})
		if err != nil {
			return err
		}
		res, err := chromedp.Call(ctx, runtime.Evaluate, runtime.EvaluateParams{Expression: expr, ContextID: world.ExecutionContextID, ReturnByValue: &t2, AwaitPromise: &t2})
		if err != nil {
			return err
		}
		if res.ExceptionDetails != nil {
			return fmt.Errorf("%s", res.ExceptionDetails.Text)
		}
		return json.Unmarshal([]byte(res.Result.Value), &out)
	}))
	if err != nil {
		t.Fatalf("in the frame, %s: %v", expr, err)
	}
	return out
}

var inProcessFrames = []chromedp.ExecAllocatorOption{
	chromedp.Flag("disable-site-isolation-trials", true),
	chromedp.Flag("disable-features", "Translate,BlinkGenPropertyTrees,IsolateOrigins,site-per-process"),
}

func TestShellDaysButtonAndWallDayCards(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	daysBtn := `document.getElementById("btn-days")`
	pressed := daysBtn + `.getAttribute("aria-pressed")`
	ops := func(t *testing.T, ctx context.Context, op string) int {
		return evalT[int](t, ctx, `(window.__tsThemeOps || {})["`+op+`"] || 0`)
	}
	saved := func(t *testing.T, in *Instance) any {
		_, prefs, err := in.do("GET", "/api/v1/archives/family/preferences", nil)
		if err != nil {
			t.Fatal(err)
		}
		return prefs["group_by_day"]
	}
	click := func(t *testing.T, ctx context.Context, id string) {
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(id)), chromedp.Sleep(1500*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}

	var inst *Instance
	ctx, errs := shellPageWith(t, plainTheme, "family", 1280, 800, func(in *Instance) {
		inst = in
		// A busy day near the top of the feed: five posts, the weather and
		// four headlines.
		for i := 1; i <= 5; i++ {
			if _, err := in.entry(map[string]any{"title": fmt.Sprintf("Busy day post %d", i), "body": "BUSY-DAY", "times": day("2026-12-10")}); err != nil {
				t.Fatal(err)
			}
		}
		if err := in.world("2026-12-10", "weather", "Snow", "Light snow all day.", "Demo Weather", ""); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 4; i++ {
			if err := in.world("2026-12-10", "news", fmt.Sprintf("Headline %d", i), "", "Demo Wire", ""); err != nil {
				t.Fatal(err)
			}
		}
	}, inProcessFrames...)

	// Plain doesn't honour it: no button while plain shows.
	if evalT[bool](t, ctx, visibleJS+`("btn-days")`) {
		t.Fatal("[§11.11] Days button shows over plain, which hasn't opted in")
	}
	click(t, ctx, "btn-wall")
	if !evalT[bool](t, ctx, visibleJS+`("btn-days")`) || evalT[string](t, ctx, pressed) != "false" {
		t.Fatal("[§11.11] on the built-in wall the Days button should show, unpressed")
	}
	if ops(t, ctx, "days") != 0 || ops(t, ctx, "timeline") == 0 {
		t.Fatalf("[§11.11] wall with the setting off: days %d, timeline %d", ops(t, ctx, "days"), ops(t, ctx, "timeline"))
	}
	if n := frameEval[int](t, ctx, `document.querySelectorAll(".post[data-entry-id]").length`); n < 5 {
		t.Fatalf("[§11.11] wall shows %d posts before grouping", n)
	}

	// On: saved, pressed, and the wall redraws as day cards.
	click(t, ctx, "btn-days")
	if evalT[string](t, ctx, pressed) != "true" || saved(t, inst) != true {
		t.Fatalf("[§11.11] after Days: pressed %s, saved %v", evalT[string](t, ctx, pressed), saved(t, inst))
	}
	if ops(t, ctx, "days") == 0 {
		t.Fatal("[§11.11] the wall didn't ask for days after the view event")
	}
	type card struct {
		Date, Count, More               string
		Rows, Posts, Headlines, Weather int
	}
	cards := frameEval[[]card](t, ctx, `[...document.querySelectorAll(".day-card")].map((c) => ({
		Date: c.dataset.date, Count: c.querySelector(".day-head .muted").textContent,
		More: (c.querySelector(".day-more") || {}).textContent || "",
		Rows: c.querySelectorAll(".day-row").length, Posts: c.querySelectorAll(".day-body > .post").length,
		Headlines: c.querySelectorAll(".day-headlines li").length, Weather: c.querySelectorAll(".day-weather").length }))`)
	var busy *card
	for i := range cards {
		if cards[i].Date == "2026-12-10" {
			busy = &cards[i]
		}
	}
	if len(cards) < 5 || busy == nil || cards[0].Date != "2026-12-10" {
		t.Fatalf("[§11.11] day cards: %+v", cards)
	}
	if busy.Count != "5 posts" || busy.Rows != 3 || busy.More != "+2 more" || busy.Headlines != 4 || busy.Weather != 1 || busy.Posts != 0 {
		t.Errorf("[§11.11] the busy day's card: %+v", *busy)
	}
	// "+2 more" opens the whole day in place.
	frameEval[bool](t, ctx, `(document.querySelector('.day-card[data-date="2026-12-10"] .day-more').click(), true)`)
	time.Sleep(1500 * time.Millisecond)
	if n := frameEval[int](t, ctx, `document.querySelectorAll('.day-card[data-date="2026-12-10"] .day-body > .post').length`); n != 5 {
		t.Errorf("[§11.11] the opened day shows %d posts, want 5", n)
	}

	// A reload keeps it.
	if err := chromedp.Do(ctx, chromedp.Navigate(inst.URL+"/"), chromedp.WaitVisible(chromedp.ID("theme-frame")), chromedp.Sleep(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if evalT[string](t, ctx, pressed) != "true" || frameEval[int](t, ctx, `document.querySelectorAll(".day-card").length`) < 5 {
		t.Errorf("[§11.11] after reload: pressed %s", evalT[string](t, ctx, pressed))
	}

	// Off again: posts, saved off.
	click(t, ctx, "btn-days")
	if evalT[string](t, ctx, pressed) != "false" || saved(t, inst) != false {
		t.Errorf("[§11.11] after a second press: pressed %s saved %v", evalT[string](t, ctx, pressed), saved(t, inst))
	}
	if n := frameEval[int](t, ctx, `document.querySelectorAll(".day-card").length`); n != 0 {
		t.Errorf("[§11.11] %d day cards left after turning it off", n)
	}
	for _, e := range errs() {
		if strings.Contains(e, "/api/v1/me/profile") && strings.Contains(e, "401") {
			continue
		}
		t.Errorf("console error: %s", e)
	}
}

// A theme that opts in sees the setting in session and gets the view event.
func TestShellDaysReachAThemeThatOptsIn(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "daysy", "name": "Days", "version": "1.0.0", "api": 1, "entry": "index.html", "group_by_day": true}`,
		"index.html": `<!doctype html><p>days</p><script src="app.js"></script>`,
		"app.js": `const seen = [];
let n = 1;
function call(op, args) { parent.postMessage({v: 1, id: String(n++), op, args: args || {}}, "*"); }
window.addEventListener("message", (ev) => {
  const m = ev.data;
  if (m && m.event === "view") { seen.push("event:" + m.group_by_day); call("prefs.set", {value: {seen}}); }
  if (m && m.ok && m.result && m.result.theme) { seen.push("session:" + m.result.theme.group_by_day); call("prefs.set", {value: {seen}}); }
});
call("session");`,
	})
	var inst *Instance
	ctx, _ := shellPage(t, dir, "one", 1280, 800, func(in *Instance) { inst = in })
	if !evalT[bool](t, ctx, visibleJS+`("btn-days")`) {
		t.Fatal("[§11.11] no Days button over a theme that opted in")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-days")), chromedp.Sleep(time.Second)); err != nil {
		t.Fatal(err)
	}
	_, prefs, err := inst.do("GET", "/api/v1/archives/family/preferences", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(prefs["themes"])
	if !strings.Contains(string(b), `"seen":["session:false","event:true"]`) {
		t.Errorf("[§11.11] the theme saw %s, want session:false then event:true", b)
	}
	// Switching to the wall keeps the button (the built-in wall honours it).
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-wall")), chromedp.Sleep(time.Second)); err != nil {
		t.Fatal(err)
	}
	if !evalT[bool](t, ctx, visibleJS+`("btn-days")`) {
		t.Error("[§11.11] Days button gone on the built-in wall")
	}
}
