package themekit

// Findings 23, 25 and 26 from building the Chamber theme
// (docs/THEME_API_PROPOSALS.md).

import (
	"bytes"
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// Finding 26: a busy port gives an error that says what to do, and the
// default port moves on to the next free one.
func TestKitBusyPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := ln.Addr().String()

	if _, err := Start(context.Background(), busy, "empty"); err == nil {
		t.Fatal("Start on a busy port succeeded")
	} else if !strings.Contains(err.Error(), "--listen") || !strings.Contains(err.Error(), busy) {
		t.Errorf("busy-port error doesn't say what to do: %v", err)
	}

	// The default address: Serve takes the next free port and says which.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out syncBuffer
	done := make(chan error, 1)
	go func() { done <- serveOn(ctx, plainTheme, busy, true, "empty", &out) }()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(out.String(), "running at") {
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve on a busy default port: %v (output %q)", err, out.String())
	}
	text := out.String()
	if !strings.Contains(text, "in use") || strings.Contains(text, "running at http://"+busy) || !strings.Contains(text, "running at http://127.0.0.1:") {
		t.Errorf("serve output doesn't show it moved to a free port:\n%s", text)
	}
}

// syncBuffer is a bytes.Buffer safe to read while another goroutine writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Finding 25: theme check takes one more screenshot with reduced motion, and
// the emulation really reaches the theme frame.
func TestThemeCheckReducedMotionPass(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	chrome := findChrome(t)
	// The theme reports seeing reduced motion by calling a made-up op, which
	// the check then lists as misuse: proof the frame saw the setting.
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "calm", "name": "Calm", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><p>calm</p><script src="app.js"></script>`,
		"app.js": callShell + `
const q = matchMedia("(prefers-reduced-motion: reduce)");
const seen = () => parent.postMessage({v: 1, id: 2, op: "reduced-motion-seen", args: {}}, "*");
if (q.matches) seen(); else q.addEventListener("change", (e) => { if (e.matches) seen(); });`,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	res, err := CheckTheme(ctx, dir, CheckOptions{Datasets: []string{"one"}, OutDir: t.TempDir(), Chrome: chrome, Settle: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	shots := strings.Join(res[0].Screenshots, " ")
	if !strings.Contains(shots, "reduced-motion") {
		t.Errorf("no reduced-motion screenshot: %s", shots)
	}
	if !strings.Contains(strings.Join(res[0].Problems, "\n"), "reduced-motion-seen") {
		t.Errorf("the theme frame never saw prefers-reduced-motion: reduce; problems: %v", res[0].Problems)
	}
}

// Finding 23: action prefill.date may be a FuzzyDate. The new-entry screen
// shows its label, and saving keeps the fuzzy date, not a made-up day.
func TestActionPrefillFuzzyDate(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "fuzzy", "name": "Fuzzy", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><p>fuzzy</p><script src="app.js"></script>`,
		"app.js": `parent.postMessage({v: 1, id: 1, op: "action", args: {kind: "new", prefill: {title: "Summers at the lake",
  date: {sort: "1975-07-01", start: "1970-06-01", end: "1979-08-31", precision: "range", label: "Summers in the 70s"}}}}, "*");`,
	})
	var inst *Instance
	ctx, _ := shellPage(t, dir, "empty", 1280, 800, func(in *Instance) { inst = in })
	if err := chromedp.Do(ctx, chromedp.WaitVisible(chromedp.ID("action-modal"))); err != nil {
		t.Fatal(err)
	}
	shown := evalT[string](t, ctx, `[...document.querySelectorAll("#action-fields input")].map((i) => i.value).join("|")`)
	if !strings.Contains(shown, "Summers in the 70s") {
		t.Errorf("new-entry fields %q don't show the fuzzy date's label", shown)
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("action-submit")), chromedp.Sleep(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, body, err := inst.do("GET", "/api/v1/archives/family/view/entries?limit=10", nil)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := body["entries"].([]any)
	if len(list) != 1 {
		t.Fatalf("want the one new entry, got %d: %v", len(list), body)
	}
	d, _ := list[0].(map[string]any)["date"].(map[string]any)
	if d["precision"] != "range" || d["start"] != "1970-06-01" || d["end"] != "1979-08-31" || d["label"] != "Summers in the 70s" {
		t.Errorf("saved date = %v, want the fuzzy range with its label", d)
	}

	// An exact YYYY-MM-DD still works, and a malformed FuzzyDate is misuse.
	t.Run("bad fuzzy date is invalid_args", func(t *testing.T) {
		bad := writeTheme(t, map[string]string{
			"theme.json": `{"id": "badfuzzy", "name": "Bad", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
			"index.html": `<!doctype html><script src="app.js"></script>`,
			"app.js":     callShell + `parent.postMessage({v: 1, id: 2, op: "action", args: {kind: "new", prefill: {date: {sort: "1975-07-01", start: "1980-01-01", end: "1970-01-01", precision: "range"}}}}, "*");`,
		})
		cctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		res, err := CheckTheme(cctx, bad, CheckOptions{Datasets: []string{"empty"}, OutDir: t.TempDir(), Chrome: findChrome(t)})
		if err != nil {
			t.Fatal(err)
		}
		if all := strings.Join(res[0].Problems, "\n"); !strings.Contains(all, "action -> invalid_args") {
			t.Errorf("start after end wasn't reported as misuse: %s", all)
		}
	})
}

// SCHEMA §11.6: the shell forwards the summary op and timeline's owners
// argument, and lists summary in capabilities. The theme signals what it
// saw by calling made-up ops, which the check lists as misuse.
func TestShellForwardsSummaryAndOwners(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	chrome := findChrome(t)
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "counts", "name": "Counts", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><p>counts</p><script src="app.js"></script>`,
		"app.js": `
let n = 1; const pending = new Map();
function call(op, args) { return new Promise((res, rej) => { const id = String(n++); pending.set(id, {res, rej}); parent.postMessage({v: 1, id, op, args: args || {}}, "*"); }); }
addEventListener("message", (ev) => { const m = ev.data; if (!m || m.event) return; const p = pending.get(String(m.id)); if (!p) return; pending.delete(String(m.id)); m.ok ? p.res(m.result) : p.rej(m.error); });
const say = (s) => parent.postMessage({v: 1, id: "x" + s, op: "signal-" + s, args: {}}, "*");
(async () => {
  const caps = await call("capabilities");
  if (caps.ops.includes("summary")) say("caps-has-summary");
  const all = await call("summary", {});
  const mine = await call("timeline", {owners: ["demo"], limit: 200});
  const nobody = await call("timeline", {owners: ["no-such-user"]});
  const none = await call("summary", {owners: ["no-such-user"]});
  if (all.total > 0 && Array.isArray(all.years) && mine.entries.length === all.total) say("owners-demo-matches-total");
  if (nobody.entries.length === 0 && none.total === 0) say("unknown-owner-matches-nothing");
  await call("timeline", {owners: "demo"}).catch(() => {});
  await call("summary", {cursor: "x"}).catch(() => {});
})().catch((e) => say("failed-" + (e && e.code)));`,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	res, err := CheckTheme(ctx, dir, CheckOptions{Datasets: []string{"family"}, OutDir: t.TempDir(), Chrome: chrome})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(res[0].Problems, "\n")
	for _, want := range []string{"signal-caps-has-summary", "signal-owners-demo-matches-total", "signal-unknown-owner-matches-nothing",
		"timeline -> invalid_args: owners must be an array", "summary -> invalid_args"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q; problems:\n%s", want, all)
		}
	}
	if strings.Contains(all, "signal-failed") {
		t.Errorf("a call failed:\n%s", all)
	}
}
