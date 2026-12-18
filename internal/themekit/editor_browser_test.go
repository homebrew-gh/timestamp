package themekit

// Browser tests for the writing editor (SCHEMA §11.8) and the Record
// screen's video mode (§11.7), in the real shell.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/homebrew-gh/timestamp/internal/richtext"
)

// What a browser's editing produces (and what people paste) must always
// serialise to rich text v1 the server accepts, or to plain text.
var editorInputs = map[string]string{
	"plain line":          `<p>Hello there</p>`,
	"two lines":           `<p>one</p><p>two</p>`,
	"chrome divs":         `first<div>second</div><div><br></div><div>fourth</div>`,
	"bold b":              `<p>a <b>bold</b> word</p>`,
	"all inline":          `<p><b>b</b><i>i</i><u>u</u><strike>s</strike><del>d</del><em>e</em><strong>s</strong></p>`,
	"font sizes":          `<p><font size="1">a</font><font size="2">b</font><font size="3">c</font><font size="4">d</font><font size="5">e</font><font size="7">f</font></p>`,
	"headings":            `<h1>One</h1><h2>Two</h2><h3>Three</h3><h4>Four</h4><h6>Six</h6>`,
	"lists":               `<ul><li>a</li><li>b<ul><li>c</li></ul></li></ul><ol><li>x</li></ol>`,
	"list in list direct": `<ul><li>a</li><ul><li>nested direct</li></ul></ul>`,
	"text after sublist":  `<ul><li>a<ul><li>b</li></ul>tail</li></ul>`,
	"two sublists":        `<ol><li>a<ul><li>b</li></ul><ol><li>c</li></ol></li></ol>`,
	"stray li":            `<li>orphan</li>`,
	"text in ul":          `<ul>loose<li>x</li></ul>`,
	"quote":               `<blockquote>quoted text</blockquote><blockquote><p>p</p><h2>h</h2><ul><li>l</li></ul><blockquote>inner</blockquote></blockquote>`,
	"hr":                  `<p>a</p><hr><p>b</p>`,
	"hr in p":             `<p>a<hr>b</p>`,
	"links":               `<p><a href="https://example.com/a b?x=1&y=2">ok</a> <a href="javascript:alert(1)">bad</a> <a href="/rel">rel</a> <a href="mailto:a@b.c">m</a></p>`,
	"link in link":        `<p><a href="https://a.com">x<a href="https://b.com">y</a></a></p>`,
	"dangerous":           `<p onclick="x()">t<img src=x onerror="alert(1)"><script>alert(2)</script><style>p{}</style><iframe src="https://e.com"></iframe>end</p>`,
	"styles and spans":    `<p><span style="font-weight:bold">s</span><span class="x" data-size="huge">h</span><span data-size="large">L</span></p>`,
	"entities":            `<p>Fish &amp; chips &lt;3 "q" it's &gt; &nbsp;nb</p>`,
	"pasted structure":    `<div><div><p>deep</p><table><tr><td>cell</td></tr></table></div></div><section><h2>sec</h2></section>`,
	"block in inline":     `<p><strong>a<div>b</div>c</strong></p>`,
	"empty formatting":    `<p><b></b><i> </i>x</p>`,
	"deep nesting":        `<p>` + strings.Repeat("<b><i>", 25) + `deep` + strings.Repeat("</i></b>", 25) + `</p>`,
	"inline at top":       `loose <b>text</b><p>then para</p>more`,
	"empty":               ``,
	"just br":             `<br>`,
}

type serialized struct {
	Body       string  `json:"body"`
	BodyFormat *string `json:"body_format"`
}

func TestEditorSerializerWritesRichTextV1(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	ctx, consoleErrs := shellPage(t, "", "empty", 1280, 800, nil)
	in, _ := json.Marshal(editorInputs)
	raw := evalT[string](t, ctx, `(() => {
		const cases = `+string(in)+`;
		const out = {};
		for (const [name, html] of Object.entries(cases)) {
			const d = new DOMParser().parseFromString("<!doctype html><body>" + html, "text/html").body;
			out[name] = window.TimeStampEditor.serialize(d);
		}
		return JSON.stringify(out);
	})()`)
	var got map[string]serialized
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(editorInputs) {
		t.Fatalf("serialised %d of %d cases", len(got), len(editorInputs))
	}
	rich := 0
	for name, s := range got {
		if s.BodyFormat != nil {
			if *s.BodyFormat != "html" {
				t.Errorf("%s: body_format %q", name, *s.BodyFormat)
				continue
			}
			rich++
			if err := richtext.Validate(s.Body); err != nil {
				t.Errorf("%s: serialised body is not rich text v1: %v\n%s", name, err, s.Body)
			}
		}
		for _, bad := range []string{"onclick", "onerror", "<script", "<style", "<img", "<iframe", "javascript:", "alert(2)", "class=", "style="} {
			if strings.Contains(strings.ToLower(s.Body), bad) {
				t.Errorf("%s: %q survived into the body: %s", name, bad, s.Body)
			}
		}
	}
	if rich < 15 {
		t.Errorf("coverage: only %d cases came out rich", rich)
	}
	want := map[string]serialized{
		"plain line":         {Body: "Hello there"},
		"two lines":          {Body: "one\ntwo"},
		"chrome divs":        {Body: "first\nsecond\n\nfourth"},
		"bold b":             {Body: `<p>a <strong>bold</strong> word</p>`, BodyFormat: ptr("html")},
		"font sizes":         {Body: `<p><span data-size="small">a</span><span data-size="small">b</span>c<span data-size="large">d</span><span data-size="x-large">e</span><span data-size="x-large">f</span></p>`, BodyFormat: ptr("html")},
		"headings":           {Body: `<h2>One</h2><h2>Two</h2><h3>Three</h3><h3>Four</h3><h3>Six</h3>`, BodyFormat: ptr("html")},
		"links":              {Body: `<p><a href="https://example.com/a%20b?x=1&amp;y=2">ok</a> bad rel <a href="mailto:a@b.c">m</a></p>`, BodyFormat: ptr("html")},
		"entities":           {Body: "Fish & chips <3 \"q\" it's >  nb"},
		"text after sublist": {Body: `<ul><li>atail<ul><li>b</li></ul></li></ul>`, BodyFormat: ptr("html")},
		"empty":              {Body: ""},
	}
	for name, w := range want {
		g := got[name]
		if g.Body != w.Body || (g.BodyFormat == nil) != (w.BodyFormat == nil) {
			t.Errorf("%s: got %q (format %v), want %q (format %v)", name, g.Body, fmtOf(g.BodyFormat), w.Body, fmtOf(w.BodyFormat))
		}
	}

	// Round trip: a stored body loads into the editor and saves unchanged.
	bodies := []string{
		`<h2>T</h2><p>a <strong>b</strong> <em>c</em> <u>d</u> <s>e</s> <span data-size="large">f</span></p><ul><li>x<ol><li>y</li></ol></li></ul><blockquote><p>q</p></blockquote><hr><p><a href="https://example.com/">l</a><br>next</p>`,
		`<p>Fish &amp; <em>chips</em> &lt;3 &gt;</p><p><br></p><p>after a gap</p>`,
	}
	for _, b := range bodies {
		if err := richtext.Validate(b); err != nil {
			t.Fatalf("round-trip fixture invalid: %v", err)
		}
	}
	bj, _ := json.Marshal(bodies)
	raw = evalT[string](t, ctx, `(() => JSON.stringify(`+string(bj)+`.map((b) => { const d = document.createElement("div"); window.TimeStampEditor.load(d, b, "html"); return window.TimeStampEditor.serialize(d); })))()`)
	var rt []serialized
	_ = json.Unmarshal([]byte(raw), &rt)
	for i, b := range bodies {
		if i >= len(rt) || rt[i].Body != b {
			t.Errorf("round trip changed the body:\n in  %s\n out %v", b, rt)
		}
	}
	// Paragraphs with no formatting at all save as plain text (§11.8).
	onlyParas := evalT[string](t, ctx, `(() => { const d = document.createElement("div"); window.TimeStampEditor.load(d, "<p>Fish &amp; chips</p><p><br></p><p>gap</p>", "html"); return JSON.stringify(window.TimeStampEditor.serialize(d)); })()`)
	if onlyParas != `{"body":"Fish & chips\n\ngap","body_format":null}` {
		t.Errorf("unformatted paragraphs saved as %s, want plain text", onlyParas)
	}
	// Plain text round-trips too, blank lines included.
	plain := evalT[string](t, ctx, `(() => { const d = document.createElement("div"); window.TimeStampEditor.load(d, "a\n\nb <c> & d", null); return JSON.stringify(window.TimeStampEditor.serialize(d)); })()`)
	if plain != `{"body":"a\n\nb <c> & d","body_format":null}` {
		t.Errorf("plain round trip = %s", plain)
	}

	// Loading never brings in anything executable, even from a body that
	// isn't valid rich text (a hand-edited file).
	loaded := evalT[string](t, ctx, `(() => { window.__pwned = 0; const d = document.createElement("div"); document.body.appendChild(d);
		window.TimeStampEditor.load(d, '<p onclick="window.__pwned=1">x<img src=x onerror="window.__pwned=2"><script>window.__pwned=3</script><a href="javascript:window.__pwned=4">j</a></p>', "html");
		const h = d.innerHTML; d.remove(); return h; })()`)
	if strings.Contains(loaded, "onclick") || strings.Contains(loaded, "<img") || strings.Contains(loaded, "<script") || strings.Contains(loaded, "javascript:") {
		t.Errorf("load copied unsafe content into the editor: %s", loaded)
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(300*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if n := evalT[int](t, ctx, `window.__pwned`); n != 0 {
		t.Errorf("a stored body ran script while loading (%d)", n)
	}
	if errs := editorConsoleErrs(consoleErrs()); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}

func ptr(s string) *string { return &s }

func fmtOf(p *string) string {
	if p == nil {
		return "null"
	}
	return *p
}

// The New Entry screen saves what the toolbar made as rich text, and plain
// typing as plain text.
func TestNewEntryEditorSavesFormatting(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "writer", "name": "Writer", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><p>writer</p><script src="app.js"></script>`,
		"app.js":     `parent.postMessage({v: 1, id: 1, op: "action", args: {kind: "new", prefill: {title: "Formatted"}}}, "*");`,
	})
	var inst *Instance
	ctx, consoleErrs := shellPage(t, dir, "empty", 1280, 800, func(in *Instance) { inst = in })
	if err := chromedp.Do(ctx, chromedp.WaitVisible(chromedp.CSS(`#action-modal .rich-area`))); err != nil {
		t.Fatal(err)
	}
	// Type a line, select one word, press Bold, then pick Large from the size menu.
	ok := evalT[bool](t, ctx, `(() => {
		const area = document.querySelector("#action-modal .rich-area");
		area.focus();
		area.innerHTML = "<p>make this bold and big</p>";
		const text = area.querySelector("p").firstChild;
		const sel = getSelection();
		const r = document.createRange();
		r.setStart(text, 10); r.setEnd(text, 14); // "bold"
		sel.removeAllRanges(); sel.addRange(r);
		const bold = document.querySelector('#action-modal .rich-toolbar button[aria-label^="Bold"]');
		if (!bold) return false;
		bold.click();
		const r2 = document.createRange();
		r2.setStart(area.querySelector("p").lastChild, 5); r2.setEnd(area.querySelector("p").lastChild, 8); // "big"
		sel.removeAllRanges(); sel.addRange(r2);
		const size = document.querySelector('#action-modal .rich-toolbar select[aria-label="Text size"]');
		size.dispatchEvent(new MouseEvent("mousedown"));
		size.value = "4";
		size.dispatchEvent(new Event("change"));
		return true;
	})()`)
	if !ok {
		t.Fatal("no Bold button in the editor toolbar")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("action-submit")), chromedp.Sleep(1500*time.Millisecond)); err != nil {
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
	e := entries[0].(map[string]any)
	body, _ := e["body"].(string)
	if e["body_format"] != "html" || body != `<p>make this <strong>bold</strong> and <span data-size="large">big</span></p>` {
		t.Errorf("saved body %q (format %v), want bold and large", body, e["body_format"])
	}
	if e["type"] != "text" {
		t.Errorf("a typed entry saved as type %v", e["type"])
	}
	if errs := editorConsoleErrs(consoleErrs()); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}

// The Record screen records video from the camera and saves a video entry.
func TestRecordScreenRecordsVideo(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "recorder", "name": "Recorder", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><p>recorder</p><script src="app.js"></script>`,
		"app.js":     `parent.postMessage({v: 1, id: 1, op: "action", args: {kind: "record", prefill: {title: "A video"}}}, "*");`,
	})
	var inst *Instance
	ctx, consoleErrs := shellPageWith(t, dir, "empty", 1280, 800, func(in *Instance) { inst = in },
		chromedp.Flag("use-fake-device-for-media-stream", true),
		chromedp.Flag("use-fake-ui-for-media-stream", true),
		chromedp.Flag("autoplay-policy", "no-user-gesture-required"),
	)
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`#action-modal input[name="record-kind"][value="video"]`)),
		chromedp.Click(chromedp.CSS(`#action-modal input[name="record-kind"][value="video"]`)),
	); err != nil {
		t.Fatal(err)
	}
	startLabel := evalT[string](t, ctx, `[...document.querySelectorAll("#action-fields button")].map((b) => b.textContent).join("|")`)
	if !strings.Contains(startLabel, "Start Video Recording") {
		t.Fatalf("record buttons %q: no Start Video Recording after choosing Video", startLabel)
	}
	click := `[...document.querySelectorAll("#action-fields > button")].find((b) => /Recording/.test(b.textContent)).click()`
	_ = evalT[bool](t, ctx, click+"; true")
	if err := chromedp.Do(ctx, chromedp.Sleep(2500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if !evalT[bool](t, ctx, `(() => { const v = document.querySelector("#action-fields video.record-video:not(.hidden)"); return !!v && !!v.srcObject; })()`) {
		t.Error("no live camera preview while recording")
	}
	_ = evalT[bool](t, ctx, click+"; true")
	if err := chromedp.Do(ctx, chromedp.Sleep(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	status := evalT[string](t, ctx, `document.querySelector("#action-fields [aria-live]").textContent`)
	if !strings.Contains(status, "Recorded") {
		t.Fatalf("after stopping, status = %q", status)
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("action-submit")), chromedp.Sleep(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if !evalT[bool](t, ctx, `!document.getElementById("action-modal").open`) {
		t.Fatalf("the record screen stayed open: %s", evalT[string](t, ctx, `document.getElementById("action-error").textContent`))
	}
	_, list, err := inst.do("GET", "/api/v1/archives/family/entries", nil)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := list["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("want one new entry, got %v", list)
	}
	e := entries[0].(map[string]any)
	if e["type"] != "video" || e["provenance"] != "recorded" {
		t.Errorf("recorded entry type %v provenance %v, want video/recorded", e["type"], e["provenance"])
	}
	_, detail, err := inst.do("GET", "/api/v1/archives/family/entries/"+e["id"].(string), nil)
	if err != nil {
		t.Fatal(err)
	}
	ent, _ := detail["entry"].(map[string]any)
	if ent == nil {
		ent = detail
	}
	media, _ := ent["media"].([]any)
	if len(media) != 1 || !strings.HasPrefix(media[0].(map[string]any)["mime"].(string), "video/") {
		t.Errorf("recorded entry media = %v, want one video file", media)
	}
	if !evalT[bool](t, ctx, `(() => { const v = document.querySelector("#action-fields video.record-video"); return !v || !v.srcObject; })()`) {
		t.Error("the camera is still attached after saving")
	}
	if errs := editorConsoleErrs(consoleErrs()); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}

// editorConsoleErrs drops the shell's own signed-out profile probe, which
// answers 401 before sign-in on every page.
func editorConsoleErrs(errs []string) []string {
	var out []string
	for _, e := range errs {
		if strings.Contains(e, "401") && strings.Contains(e, "/api/v1/me/profile") {
			continue
		}
		out = append(out, e)
	}
	return out
}
