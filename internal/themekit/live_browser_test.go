package themekit

// Live updates (SCHEMA §12.2, "The shell follows the feed"): the shell
// follows the sync feed and sends the theme one data-free `changed` event
// when something changes elsewhere, holds it while its action screen is
// open, and never doubles the event for the person's own actions.

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestShellLiveUpdates(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "live", "name": "Live", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><p>live</p><ol id="log"></ol><script src="app.js"></script>`,
		"app.js": `window.addEventListener("message", (ev) => {
  const m = ev.data;
  if (m && m.event === "changed") {
    const li = document.createElement("li");
    li.textContent = JSON.stringify(m);
    document.getElementById("log").appendChild(li);
  }
});
parent.postMessage({v: 1, id: "1", op: "session", args: {}}, "*");`,
	})
	var inst *Instance
	ctx, consoleErrs := shellPageWith(t, dir, "one", 1280, 800, func(in *Instance) { inst = in }, inProcessFrames...)

	count := func() int { return frameEval[int](t, ctx, `document.querySelectorAll("#log li").length`) }
	focus := func() {
		t.Helper()
		evalT[bool](t, ctx, `window.dispatchEvent(new Event("focus"))`)
		if err := chromedp.Do(ctx, chromedp.Sleep(1500*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	elsewhere := func(slug, title string) string {
		t.Helper()
		_, res, err := inst.do("POST", "/api/v1/archives/"+slug+"/entries", map[string]any{"type": "text", "visibility": "family", "title": title})
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res["id"].(string)
		return id
	}
	expect := func(want int, when string) {
		t.Helper()
		if got := count(); got != want {
			t.Fatalf("[§12.2 live] %s: the theme got %d changed events, want %d (%v)", when, got, want, frameEval[string](t, ctx, `document.getElementById("log").innerText`))
		}
	}

	focus()
	expect(0, "with nothing changed")

	// Another device adds an entry: one event, carrying only the archive.
	elsewhere("family", "From the phone")
	focus()
	expect(1, "after a change on another device")
	if got := frameEval[string](t, ctx, `document.querySelector("#log li").textContent`); got != `{"v":1,"event":"changed","archive":"family"}` {
		t.Errorf("[§12.2 live] the event was %s, want only {v, event, archive}", got)
	}
	focus()
	expect(1, "after a second look with nothing new")

	// A change in another archive isn't this page's.
	if _, _, err := inst.do("POST", "/api/v1/archives", map[string]any{"slug": "work", "title": "Work", "kind": "family"}); err != nil {
		t.Fatal(err)
	}
	elsewhere("work", "Elsewhere entirely")
	focus()
	expect(1, "after a change in another archive")

	// Without focus, the shell still looks every 20 seconds.
	elsewhere("family", "From the TV room")
	if err := chromedp.Do(ctx, chromedp.Sleep(23*time.Second)); err != nil {
		t.Fatal(err)
	}
	expect(2, "20 seconds after a change, with no focus")

	// Held while the action screen is open, then sent once when it closes.
	evalT[bool](t, ctx, `(document.getElementById("action-modal").showModal(), true)`)
	elsewhere("family", "While typing")
	elsewhere("family", "Also while typing")
	focus()
	expect(2, "with the action screen open")
	evalT[bool](t, ctx, `(document.getElementById("action-modal").close(), true)`)
	if err := chromedp.Do(ctx, chromedp.Sleep(time.Second)); err != nil {
		t.Fatal(err)
	}
	expect(3, "after the action screen closed")
	focus()
	expect(3, "after another look")

	// The person's own action: one event, and the feed doesn't add another.
	own := elsewhere("family", "To be deleted here")
	focus()
	expect(4, "after the entry to delete arrived")
	frameEval[bool](t, ctx, `(parent.postMessage({v: 1, id: "del", op: "action", args: {kind: "delete", entryId: `+jsString(own)+`}}, "*"), true)`)
	if err := chromedp.Do(ctx, chromedp.WaitVisible(chromedp.ID("action-submit")), chromedp.Click(chromedp.ID("action-submit")), chromedp.Sleep(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	expect(5, "after deleting in this tab")
	focus()
	expect(5, "after the feed saw the person's own delete")

	if errs := editorConsoleErrs(consoleErrs()); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}
