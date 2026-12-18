package api

// SCHEMA §11.8: rich text from the writing editor. A rich body is stored and
// sealed exactly as sent when it is TimeStamp rich text v1, refused (with
// nothing written) otherwise, searched and summarised as plain text, shown
// as HTML only when valid, and rebuilt identically by reindex (rule 2).

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/richtext"
)

const rtBody = `<h2>RTHEAD</h2><p>Plain RTWORD and <strong>RTBOLD</strong> &amp; <em>it</em> <u>u</u> <s>s</s> <span data-size="large">big</span></p><ul><li>one</li><li>two</li></ul><blockquote><p>quote</p></blockquote><hr><p><a href="https://example.com/?a=1&amp;b=2">link</a></p>`

func rtManifest(t *testing.T, e *invP3Env, id string) (map[string]any, []byte) {
	t.Helper()
	raw := invP2UpRead(t, filepath.Join(e.r.entryDir(id), "entry.json"))
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("entry.json: %v", err)
	}
	return m, raw
}

func rtIndexFormat(e *invP3Env, id string) string {
	var f string
	_ = e.r.db.QueryRow(`SELECT COALESCE(body_format, '<null>') FROM entries WHERE id = ?`, id).Scan(&f)
	return f
}

func rtSearch(e *invP3Env, q string) []string {
	e.t.Helper()
	code, m := e.r.do("GET", "/entries?q="+url.QueryEscape(q), nil)
	if code != 200 {
		e.t.Fatalf("search %q -> %d %v", q, code, m)
	}
	var ids []string
	for _, it := range invPrivList(m, "entries") {
		ids = append(ids, it.(map[string]any)["id"].(string))
	}
	return ids
}

func rtContains(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func TestRichTextStoredSealedAndRead(t *testing.T) {
	e := invP3Setup(t, false)
	const tag = "[§11.8]"
	id := viewEntry(e, e.r.tok, "2001-02-03", "family", "Rich", map[string]any{"body": rtBody, "body_format": "html"})

	m, raw := rtManifest(t, e, id)
	if m["body"] != rtBody || m["body_format"] != "html" {
		t.Fatalf("%s entry.json body/body_format = %q / %v, want the exact body and \"html\"", tag, m["body"], m["body_format"])
	}
	if !bytes.Contains(raw, []byte(`"body_format": "html"`)) {
		t.Errorf("%s entry.json lacks \"body_format\": \"html\"", tag)
	}
	if f := rtIndexFormat(e, id); f != "html" {
		t.Errorf("%s entries.body_format = %q, want html", tag, f)
	}

	// The API returns the stored body and its format.
	code, got := e.r.do("GET", "/entries/"+id, nil)
	if code != 200 {
		t.Fatalf("GET entry -> %d", code)
	}
	ent, _ := got["entry"].(map[string]any)
	if ent == nil {
		ent = got
	}
	if ent["body"] != rtBody || ent["body_format"] != "html" {
		t.Errorf("%s GET entry body/body_format = %v / %v", tag, ent["body"], ent["body_format"])
	}
	code, list := e.r.do("GET", "/entries", nil)
	found := false
	for _, it := range invPrivList(list, "entries") {
		row := it.(map[string]any)
		if row["id"] == id {
			found = true
			if row["body_format"] != "html" {
				t.Errorf("%s GET entries row body_format = %v, want html", tag, row["body_format"])
			}
		}
	}
	if code != 200 || !found {
		t.Fatalf("%s GET entries -> %d, entry found %v", tag, code, found)
	}

	// The view: text and excerpt are plain text; body_html is the stored body.
	code, vb := viewGet(e, e.r.tok, "/view/entries/"+id)
	if code != 200 {
		t.Fatalf("view entry -> %d %s", code, vb)
	}
	viewSchema(t, "Entry", vb)
	var v map[string]any
	_ = json.Unmarshal(vb, &v)
	plain := richtext.PlainText(rtBody)
	if v["text"] != plain {
		t.Errorf("%s view text = %q, want the plain text %q", tag, v["text"], plain)
	}
	if v["body_html"] != rtBody {
		t.Errorf("%s view body_html = %v, want the stored body", tag, v["body_html"])
	}
	if ex, _ := v["excerpt"].(string); strings.Contains(ex, "<") || !strings.Contains(ex, "RTWORD") {
		t.Errorf("%s view excerpt %q holds markup or misses the text", tag, ex)
	}
	lm := viewMust(e, e.r.tok, "/view/entries")
	for _, it := range invPrivList(lm, "entries") {
		row := it.(map[string]any)
		if row["id"] == id {
			if ex, _ := row["excerpt"].(string); strings.Contains(ex, "<") {
				t.Errorf("%s summary excerpt %q holds markup", tag, ex)
			}
		}
	}

	// Search finds words, never markup.
	if !rtContains(rtSearch(e, "RTBOLD"), id) {
		t.Errorf("%s searching a bold word does not find the entry", tag)
	}
	for _, q := range []string{"strong", "blockquote", "href", "span"} {
		if rtContains(rtSearch(e, q), id) {
			t.Errorf("%s searching %q finds the entry: markup is indexed", tag, q)
		}
	}

	// The fallback reader shows the formatting.
	one := e.get(e.alex, "/read/family/"+id)
	if one.code != 200 || !bytes.Contains(one.body, []byte("<strong>RTBOLD</strong>")) || !bytes.Contains(one.body, []byte("<h2>RTHEAD</h2>")) {
		t.Errorf("%s reader does not show the rich body as HTML: %s", tag, invPrivTrunc(string(one.body)))
	}

	if n := e.r.assertLiveEqualsRebuilt(id); n != 0 {
		t.Errorf("%s[RULE-2] live != rebuilt with a rich entry (%d diffs)", tag, n)
	}
}

func TestRichTextRefusedWritesNothing(t *testing.T) {
	e := invP3Setup(t, false)
	const tag = "[§11.8]"
	entriesBefore := e.r.count(`SELECT COUNT(*) FROM entries`)
	bad := map[string]map[string]any{
		"script":         {"body": `<p>x</p><script>alert(1)</script>`, "body_format": "html"},
		"onclick":        {"body": `<p onclick="x()">x</p>`, "body_format": "html"},
		"javascript url": {"body": `<p><a href="javascript:alert(1)">x</a></p>`, "body_format": "html"},
		"img":            {"body": `<p><img src=x onerror=alert(1)></p>`, "body_format": "html"},
		"plain text":     {"body": `just words`, "body_format": "html"},
		"unknown format": {"body": `# heading`, "body_format": "markdown"},
		"plain format":   {"body": `x`, "body_format": "plain"},
		"format number":  {"body": `x`, "body_format": 1},
	}
	if len(bad) < 8 {
		t.Fatal("coverage: too few refused cases")
	}
	for name, extra := range bad {
		body := map[string]any{"type": "text", "visibility": "family", "title": "BAD " + name}
		for k, v := range extra {
			body[k] = v
		}
		b, _ := json.Marshal(invStoreEntry(body))
		res := e.send("POST", "/api/v1/archives/family/entries", e.r.tok, map[string]string{"Content-Type": "application/json"}, b)
		if res.code != 400 {
			t.Errorf("%s create with %s -> %s, want 400", tag, name, res)
		} else if name != "format number" && !bytes.Contains(res.body, []byte(`"invalid rich text"`)) {
			t.Errorf("%s create with %s -> %s, want {\"error\":\"invalid rich text\"}", tag, name, res.body)
		}
	}
	if n := e.r.count(`SELECT COUNT(*) FROM entries`); n != entriesBefore {
		t.Errorf("%s refused creates left %d new index rows", tag, n-entriesBefore)
	}
	walk := 0
	_ = filepath.Walk(e.r.archDir(), func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Name() == "entry.json" {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte("BAD ")) {
				walk++
			}
		}
		return nil
	})
	if walk != 0 {
		t.Errorf("%s refused creates left %d entry.json files on disk", tag, walk)
	}

	// A refused PATCH leaves the entry exactly as it was.
	id := viewEntry(e, e.r.tok, "2001-02-03", "family", "Good", map[string]any{"body": `<p>ok</p>`, "body_format": "html"})
	_, before := rtManifest(t, e, id)
	for name, patch := range map[string]map[string]any{
		"script body":       {"body": `<script>x</script>`},
		"plain into html":   {"body": `plain < words`},
		"bad format":        {"body_format": "rtf"},
		"html with bad one": {"body": `<P>x</P>`, "body_format": "html"},
	} {
		patch["expected_revision"] = 1
		code, res := e.r.do("PATCH", "/entries/"+id, patch)
		if code != 400 {
			t.Errorf("%s PATCH %s -> %d %v, want 400", tag, name, code, res)
		}
	}
	if _, after := rtManifest(t, e, id); !bytes.Equal(before, after) {
		t.Errorf("%s a refused PATCH changed entry.json", tag)
	}
}

func TestRichTextPatchKeepsOrClearsFormat(t *testing.T) {
	e := invP3Setup(t, false)
	const tag = "[§11.8]"
	id := viewEntry(e, e.r.tok, "2001-02-03", "family", "Fmt", map[string]any{"body": `<p>first</p>`, "body_format": "html"})

	// Body only: the format stays html and the new body is checked as html.
	code, res := e.r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 1, "body": `<p><em>second</em></p>`})
	if code != 200 {
		t.Fatalf("%s PATCH body only -> %d %v", tag, code, res)
	}
	if m, _ := rtManifest(t, e, id); m["body_format"] != "html" || m["body"] != `<p><em>second</em></p>` {
		t.Errorf("%s after a body-only PATCH body_format = %v body = %v", tag, m["body_format"], m["body"])
	}

	// body_format null: back to plain text, and the key leaves entry.json.
	code, res = e.r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 2, "body": "plain <b>not bold</b>", "body_format": nil})
	if code != 200 {
		t.Fatalf("%s PATCH to plain -> %d %v", tag, code, res)
	}
	m, raw := rtManifest(t, e, id)
	if _, has := m["body_format"]; has || bytes.Contains(raw, []byte("body_format")) {
		t.Errorf("%s entry.json still carries body_format after switching to plain", tag)
	}
	if f := rtIndexFormat(e, id); f != "<null>" {
		t.Errorf("%s entries.body_format = %q after switching to plain, want NULL", tag, f)
	}
	v := viewMust(e, e.r.tok, "/view/entries/"+id)
	if v["body_html"] != nil || v["text"] != "plain <b>not bold</b>" {
		t.Errorf("%s plain entry view: body_html %v text %v", tag, v["body_html"], v["text"])
	}
	one := e.get(e.r.tok, "/read/family/"+id)
	if bytes.Contains(one.body, []byte("<b>not bold</b>")) || !bytes.Contains(one.body, []byte("&lt;b&gt;not bold&lt;/b&gt;")) {
		t.Errorf("%s reader does not escape a plain body that looks like HTML", tag)
	}

	// And back to html.
	code, res = e.r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 3, "body": `<p>third</p>`, "body_format": "html"})
	if code != 200 {
		t.Fatalf("%s PATCH to html -> %d %v", tag, code, res)
	}
	if m, _ := rtManifest(t, e, id); m["body_format"] != "html" {
		t.Errorf("%s PATCH to html: body_format = %v", tag, m["body_format"])
	}
	if n := e.r.assertLiveEqualsRebuilt(id); n != 0 {
		t.Errorf("%s[RULE-2] live != rebuilt after format changes (%d diffs)", tag, n)
	}

	// Plain entries never get the key at all.
	pid := viewEntry(e, e.r.tok, "2001-02-04", "family", "Plain", map[string]any{"body": "hello"})
	if _, raw := rtManifest(t, e, pid); bytes.Contains(raw, []byte("body_format")) {
		t.Errorf("%s a plain entry.json was written with body_format", tag)
	}
}

func TestRichTextSharedCopyKeepsFormat(t *testing.T) {
	e := invP3Setup(t, false)
	const tag = "[§11.8][§2 Sharing]"
	id := viewEntry(e, e.r.tok, "2001-02-03", "private", "Share", map[string]any{"body": `<p><strong>shared</strong></p>`, "body_format": "html"})
	code, res := e.r.do("POST", "/entries/"+id+"/share", map[string]any{"expected_revision": 1, "visibility": "family"})
	if code != 201 && code != 200 {
		t.Fatalf("%s share -> %d %v", tag, code, res)
	}
	sid, _ := res["id"].(string)
	m, _ := rtManifest(t, e, sid)
	if m["body_format"] != "html" || m["body"] != `<p><strong>shared</strong></p>` {
		t.Errorf("%s shared copy body_format = %v body = %v", tag, m["body_format"], m["body"])
	}
	if f := rtIndexFormat(e, sid); f != "html" {
		t.Errorf("%s shared copy entries.body_format = %q", tag, f)
	}
}

// A rich body edited by hand on disk into something invalid, or a format
// TimeStamp doesn't know, is read as plain text everywhere: never as HTML.
func TestRichTextHandEditedDiskIsPlain(t *testing.T) {
	e := invP3Setup(t, false)
	const tag = "[§11.8][RULE-4]"
	bad := viewEntry(e, e.r.tok, "2001-02-03", "family", "HandBad", map[string]any{"body": `<p>ok</p>`, "body_format": "html"})
	odd := viewEntry(e, e.r.tok, "2001-02-04", "family", "HandOdd", map[string]any{"body": `<p>ok</p>`, "body_format": "html"})
	edit := func(id, body string, format any) {
		p := filepath.Join(e.r.entryDir(id), "entry.json")
		var m map[string]any
		_ = json.Unmarshal(invP2UpRead(t, p), &m)
		m["body"] = body
		m["body_format"] = format
		b, _ := json.MarshalIndent(m, "", "  ")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const evil = `<p onclick="steal()">HANDWORD<script>alert(1)</script></p>`
	edit(bad, evil, "html")
	edit(odd, `<p>ODDWORD</p>`, "markdown")
	e.r.restart()

	for id, word := range map[string]string{bad: "HANDWORD", odd: "ODDWORD"} {
		v := viewMust(e, e.r.tok, "/view/entries/"+id)
		if v["body_html"] != nil {
			t.Errorf("%s view body_html = %v for a hand-edited body, want null", tag, v["body_html"])
		}
		if txt, _ := v["text"].(string); !strings.Contains(txt, word) {
			t.Errorf("%s view text %q lost the hand-edited body", tag, txt)
		}
		one := e.get(e.r.tok, "/read/family/"+id)
		if one.code != 200 || bytes.Contains(bytes.ToLower(one.body), []byte("<script")) || bytes.Contains(one.body, []byte(`onclick="steal`)) || bytes.Contains(one.body, []byte("<p>ODDWORD")) {
			t.Errorf("%s reader renders a hand-edited body as HTML: %s", tag, invPrivTrunc(string(one.body)))
		}
	}
	if f := rtIndexFormat(e, odd); f != "<null>" {
		t.Errorf("%s an unknown body_format indexed as %q, want NULL", tag, f)
	}
	// The unknown value is kept byte-for-byte on the next write (rule 4).
	code, res := e.r.do("PATCH", "/entries/"+odd, map[string]any{"expected_revision": 1, "title": "HandOdd 2"})
	if code != 200 {
		t.Fatalf("%s PATCH title of an odd-format entry -> %d %v", tag, code, res)
	}
	if m, _ := rtManifest(t, e, odd); m["body_format"] != "markdown" {
		t.Errorf("%s an unknown body_format was not kept on rewrite: %v", tag, m["body_format"])
	}
}
