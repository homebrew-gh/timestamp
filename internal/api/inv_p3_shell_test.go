package api

// Phase 3 target tests: the shell, sandboxed themes, theme choice and the
// fallback reader (SCHEMA §11.2). A theme is display-only: its files are
// served under a CSP sandbox with no network, a personal theme is reachable
// only through its owner's unguessable URL, and the fallback reader treats a
// hidden entry exactly like a missing one (rule 8).

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const invP3SandboxCSP = "sandbox allow-scripts; default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; media-src 'self' blob:; font-src 'self'; connect-src 'none'; form-action 'none'; frame-ancestors 'self'; base-uri 'none'"

func (e *invP2UpEnv) get(tok, path string) invP2UpResp {
	e.t.Helper()
	return e.send("GET", path, tok, nil, nil)
}

func (e *invP2UpEnv) putJSON(tok, path string, body any) invP2UpResp {
	e.t.Helper()
	b, _ := json.Marshal(body)
	return e.send("PUT", path, tok, map[string]string{"Content-Type": "application/json"}, b)
}

func invP3Zip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip %s: %v", name, err)
		}
		_, _ = w.Write([]byte(content))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func invP3ThemeFiles(id string, tokens map[string]any) map[string]string {
	tj, _ := json.Marshal(map[string]any{"id": id, "name": "Theme " + id, "version": "1.0.0", "api": 1, "entry": "index.html", "tokens": tokens})
	return map[string]string{
		"theme.json":  string(tj),
		"index.html":  "<!doctype html><title>" + id + "</title><script src=\"app.js\"></script><p>THEME-MARK-" + id + "</p>",
		"app.js":      "parent.postMessage({v:1,id:1,op:'session'},'*');",
		"style.css":   "body{margin:0}",
		"img/dot.svg": "<svg xmlns=\"http://www.w3.org/2000/svg\"/>",
	}
}

func (e *invP2UpEnv) uploadTheme(tok, id string, zipBytes []byte) invP2UpResp {
	e.t.Helper()
	return e.send("PUT", "/api/v1/me/themes/"+id, tok, map[string]string{"Content-Type": "application/zip"}, zipBytes)
}

func invP3CheckSandbox(t *testing.T, tag, what string, res invP2UpResp) {
	t.Helper()
	if got := res.hdr.Get("Content-Security-Policy"); got != invP3SandboxCSP {
		t.Errorf("%s %s: Content-Security-Policy = %q, want exactly the §11.2 sandbox policy", tag, what, got)
	}
	if got := res.hdr.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("%s %s: X-Content-Type-Options = %q, want nosniff", tag, what, got)
	}
}

func invP3JSON(t *testing.T, tag, what string, res invP2UpResp) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(res.body, &m); err != nil {
		t.Fatalf("%s %s: body is not a JSON object: %s", tag, what, res)
	}
	return m
}

func invP3Tokens(m map[string]any) map[string]any {
	tk, _ := m["tokens"].(map[string]any)
	if tk == nil {
		return map[string]any{}
	}
	return tk
}

// TestInvP3ShellAndBuiltinThemeServed: the shell is at /, the built-in plain
// theme is served under the sandbox CSP, and no path escapes the theme.
func TestInvP3ShellAndBuiltinThemeServed(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P3-M1][§11.2]"
	shell := e.get("", "/")
	if shell.code != 200 || !strings.HasPrefix(shell.hdr.Get("Content-Type"), "text/html") {
		t.Errorf("%s GET / -> %s (%q), want 200 text/html: the shell is served by the binary", tag, shell, shell.hdr.Get("Content-Type"))
	}
	tj := e.get("", "/themes/builtin/plain/theme.json")
	if tj.code != 200 {
		t.Fatalf("%s GET /themes/builtin/plain/theme.json -> %s, want 200", tag, tj)
	}
	invP3CheckSandbox(t, tag, "plain theme.json", tj)
	man := invP3JSON(t, tag, "plain theme.json", tj)
	if man["id"] != "plain" || man["api"] != float64(1) {
		t.Errorf("%s plain theme.json = %v, want id plain and api 1", tag, man)
	}
	entry, _ := man["entry"].(string)
	page := e.get("", "/themes/builtin/plain/"+entry)
	if page.code != 200 || !strings.HasPrefix(page.hdr.Get("Content-Type"), "text/html") {
		t.Errorf("%s GET plain entry %q -> %s, want 200 text/html", tag, entry, page)
	}
	invP3CheckSandbox(t, tag, "plain entry page", page)

	for _, p := range []string{
		"/themes/builtin/plain/../../api/v1/archives",
		"/themes/builtin/plain/%2e%2e/%2e%2e/server.key",
		"/themes/builtin/plain/..%2f..%2fserver.key",
		"/themes/builtin/plain/..%5c..%5cserver.key",
		"/themes/builtin/nosuchtheme/theme.json",
		"/themes/k/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA/index.html",
	} {
		res := e.get(e.r.tok, p)
		if res.code != 404 {
			t.Errorf("%s GET %s -> %s, want 404", tag, p, res)
		}
		if res.code != 200 {
			invP3CheckSandbox(t, tag, "404 for "+p, res)
		}
		if bytes.Contains(res.body, []byte("archive_id")) || bytes.Contains(res.body, []byte("PRIVATE KEY")) {
			t.Errorf("%s GET %s leaked data outside the theme folder", tag, p)
		}
	}
}

// TestInvP3ThemeChoice: the effective theme is the person's choice, then the
// admin's default, then plain; only the owner sets the default, and only to
// a theme that exists.
func TestInvP3ThemeChoice(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P3-M1][§11.2]"
	res := e.get(e.r.tok, "/api/v1/archives/family/theme")
	if res.code != 200 {
		t.Fatalf("%s GET /api/v1/archives/family/theme -> %s, want 200", tag, res)
	}
	m := invP3JSON(t, tag, "effective theme", res)
	if m["id"] != "plain" || m["source"] != "builtin" || !strings.HasPrefix(m["url"].(string), "/themes/builtin/plain/") {
		t.Errorf("%s effective theme with nothing chosen = %v, want builtin plain", tag, m)
	}
	if len(invP3Tokens(m)) == 0 {
		t.Errorf("%s effective theme carries no tokens", tag)
	}

	if r := e.putJSON(e.alex, "/api/v1/archives/family/display-defaults", map[string]any{"theme": "plain"}); r.code != 403 {
		t.Errorf("%s contributor sets the family default -> %s, want 403", tag, r)
	}
	if r := e.putJSON(e.r.tok, "/api/v1/archives/family/display-defaults", map[string]any{"theme": "nosuchtheme"}); r.code != 400 || !invPrivExactError(string(r.body), "unknown theme") {
		t.Errorf("%s owner sets an unknown default -> %s, want 400 {\"error\":\"unknown theme\"}", tag, r)
	}
	if r := e.putJSON(e.r.tok, "/api/v1/archives/family/display-defaults", map[string]any{"theme": "plain"}); r.code != 200 && r.code != 204 {
		t.Errorf("%s owner sets the default to plain -> %s, want 200 or 204", tag, r)
	}

	// A personal choice that names nothing loadable falls back.
	if r := e.putJSON(e.alex, "/api/v1/archives/family/preferences", map[string]any{"theme": "gone-theme"}); r.code >= 300 {
		t.Fatalf("%s setup: alex PUT preferences -> %s", tag, r)
	}
	if m := invP3JSON(t, tag, "alex effective", e.get(e.alex, "/api/v1/archives/family/theme")); m["id"] != "plain" {
		t.Errorf("%s alex chose a theme that does not exist; effective theme %v, want the archive default", tag, m["id"])
	}
}

// TestInvP3PersonalThemes: a person or their theme-scoped agent uploads a
// theme; it is checked before anything is written, served only at its
// owner's key under the sandbox, chosen per person, and its colours pass the
// contrast guard.
func TestInvP3PersonalThemes(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P3-M7b][§11.2]"
	plainTokens := invP3Tokens(invP3JSON(t, tag, "plain", e.get(e.r.tok, "/api/v1/archives/family/theme")))
	if plainTokens["color.text"] == nil || plainTokens["color.bg"] == nil {
		t.Fatalf("%s plain's tokens lack color.text/color.bg: %v", tag, plainTokens)
	}

	tokens := map[string]any{"color.text": "#777777", "color.bg": "#888888", "color.accent": "#0044aa", "color.on_accent": "#ffffff"}
	up := e.uploadTheme(e.alex, "alex-book", invP3Zip(t, invP3ThemeFiles("alex-book", tokens)))
	if up.code != 200 {
		t.Fatalf("%s alex uploads a valid theme -> %s, want 200", tag, up)
	}
	m := invP3JSON(t, tag, "upload", up)
	url, _ := m["url"].(string)
	if !strings.HasPrefix(url, "/themes/k/") || len(strings.Split(url, "/")[3]) < 43 {
		t.Fatalf("%s upload url %q, want /themes/k/{32-byte base64url key}/index.html", tag, url)
	}
	page := e.get("", url)
	if page.code != 200 || !bytes.Contains(page.body, []byte("THEME-MARK-alex-book")) {
		t.Errorf("%s GET %s with no session -> %s, want the theme page (a sandboxed frame sends no cookies)", tag, url, page)
	}
	invP3CheckSandbox(t, tag, "personal theme page", page)
	base := strings.TrimSuffix(url, "index.html")
	if svg := e.get("", base+"img/dot.svg"); svg.code != 200 || svg.hdr.Get("Content-Type") != "image/svg+xml" {
		t.Errorf("%s theme svg -> %s %q, want 200 image/svg+xml", tag, svg, svg.hdr.Get("Content-Type"))
	} else {
		invP3CheckSandbox(t, tag, "personal theme svg", svg)
	}

	// Only alex lists it.
	if l := e.get(e.alex, "/api/v1/me/themes"); l.code != 200 || !bytes.Contains(l.body, []byte(url)) {
		t.Errorf("%s alex's theme list -> %s, want it to include %s", tag, l, url)
	}
	if l := e.get(e.r.tok, "/api/v1/me/themes"); l.code != 200 || bytes.Contains(l.body, []byte("alex-book")) {
		t.Errorf("%s sam's theme list -> %s, want 200 without alex's theme", tag, l)
	}

	// Per-person choice, with the contrast guard applied.
	if r := e.putJSON(e.alex, "/api/v1/archives/family/preferences", map[string]any{"theme": "alex-book"}); r.code >= 300 {
		t.Fatalf("%s setup: alex chooses alex-book -> %s", tag, r)
	}
	am := invP3JSON(t, tag, "alex effective", e.get(e.alex, "/api/v1/archives/family/theme"))
	if am["id"] != "alex-book" || am["source"] != "personal" || am["url"] != url {
		t.Errorf("%s alex's effective theme = %v, want personal alex-book at %s", tag, am, url)
	}
	at := invP3Tokens(am)
	if at["color.text"] != plainTokens["color.text"] || at["color.bg"] != plainTokens["color.bg"] {
		t.Errorf("%s #777777 on #888888 fails 4.5:1 but was kept: text %v bg %v (want plain's %v on %v)", tag, at["color.text"], at["color.bg"], plainTokens["color.text"], plainTokens["color.bg"])
	}
	if at["color.accent"] != "#0044aa" || at["color.on_accent"] != "#ffffff" {
		t.Errorf("%s a passing pair was replaced: accent %v on_accent %v", tag, at["color.accent"], at["color.on_accent"])
	}
	if sm := invP3JSON(t, tag, "sam effective", e.get(e.r.tok, "/api/v1/archives/family/theme")); sm["id"] != "plain" {
		t.Errorf("%s sam's effective theme changed to %v when alex chose a personal theme", tag, sm["id"])
	}
	if r := e.putJSON(e.r.tok, "/api/v1/archives/family/preferences", map[string]any{"theme": "alex-book"}); r.code < 300 {
		if sm := invP3JSON(t, tag, "sam effective", e.get(e.r.tok, "/api/v1/archives/family/theme")); sm["id"] != "plain" {
			t.Errorf("%s sam named alex's personal theme and got %v; a personal theme loads only for its owner", tag, sm["id"])
		}
	}

	// Re-upload replaces the key; the old URL is gone.
	up2 := e.uploadTheme(e.alex, "alex-book", invP3Zip(t, invP3ThemeFiles("alex-book", tokens)))
	url2, _ := invP3JSON(t, tag, "re-upload", up2)["url"].(string)
	if up2.code != 200 || url2 == url {
		t.Errorf("%s re-upload -> %s url %q, want 200 and a new key", tag, up2, url2)
	}
	if old := e.get("", url); old.code != 404 {
		t.Errorf("%s the replaced theme's old URL -> %s, want 404", tag, old)
	}

	// Invalid packages: 400 {"error":"invalid theme"}, nothing written.
	userDir := filepath.Join(e.r.absData, "themes", "user")
	before := invStoreListFiles(userDir)
	good := func() map[string]string { return invP3ThemeFiles("bad-one", nil) }
	cases := map[string]map[string]string{}
	f := good()
	delete(f, "theme.json")
	cases["no theme.json"] = f
	f = good()
	f["tool.exe"] = "MZ"
	cases["disallowed extension"] = f
	f = good()
	f["../escape.js"] = "x"
	cases["path escapes"] = f
	f = good()
	delete(f, "index.html")
	cases["entry missing"] = f
	tjWrongID, _ := json.Marshal(map[string]any{"id": "other-id", "name": "x", "version": "1", "api": 1, "entry": "index.html"})
	f = good()
	f["theme.json"] = string(tjWrongID)
	cases["id mismatch"] = f
	tjAPI2, _ := json.Marshal(map[string]any{"id": "bad-one", "name": "x", "version": "1", "api": 2, "entry": "index.html"})
	f = good()
	f["theme.json"] = string(tjAPI2)
	cases["api 2"] = f
	for name, files := range cases {
		r := e.uploadTheme(e.alex, "bad-one", invP3Zip(t, files))
		if r.code != 400 || !invPrivExactError(string(r.body), "invalid theme") {
			t.Errorf("%s %s -> %s, want 400 {\"error\":\"invalid theme\"}", tag, name, r)
		}
	}
	if r := e.uploadTheme(e.alex, "bad-one", []byte("not a zip")); r.code != 400 {
		t.Errorf("%s a body that is not a zip -> %s, want 400", tag, r)
	}
	if after := invStoreListFiles(userDir); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Errorf("%s rejected uploads changed files under themes/user", tag)
	}
	if _, err := os.Stat(filepath.Join(e.r.absData, "themes", "user")); err != nil {
		t.Errorf("%s themes/user does not exist after a valid upload: %v", tag, err)
	}

	// Tokens: write is not enough; the theme scope is.
	mint := func(scopes []string) string {
		code, res := invStoreHTTP(t, e.r.ts.Client(), "POST", e.r.ts.URL+"/api/v1/auth/tokens", e.alex, map[string]any{
			"kind": "api", "label": "theme agent", "scopes": scopes, "allowed_visibilities": []string{"private", "family"},
		})
		tok, _ := res["token"].(string)
		if code != 201 || tok == "" {
			t.Fatalf("%s setup: mint token %v -> %d %v", tag, scopes, code, res)
		}
		return tok
	}
	if r := e.uploadTheme(mint([]string{"read", "write"}), "agent-made", invP3Zip(t, invP3ThemeFiles("agent-made", nil))); r.code != 403 {
		t.Errorf("%s a read+write token uploads a theme -> %s, want 403 (theme is never implied by write)", tag, r)
	}
	themeTok := mint([]string{"theme"})
	if r := e.uploadTheme(themeTok, "agent-made", invP3Zip(t, invP3ThemeFiles("agent-made", nil))); r.code != 200 {
		t.Errorf("%s a theme-scoped token uploads a theme -> %s, want 200", tag, r)
	}
	if r := e.get(themeTok, "/api/v1/archives/family/entries"); r.code != 403 {
		t.Errorf("%s a theme-only token lists entries -> %s, want 403", tag, r)
	}
	if r := e.send("DELETE", "/api/v1/me/themes/agent-made", e.alex, nil, nil); r.code != 204 && r.code != 200 {
		t.Errorf("%s alex deletes a theme -> %s, want 204", tag, r)
	}
}

// TestInvP3FallbackReader: the reader is plain HTML with no script, shows
// only what the person can see, and a hidden entry's page is byte-identical
// to a missing entry's.
func TestInvP3FallbackReader(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P3-M5][§11.2]"
	famID := e.r.mustCreate(map[string]any{"visibility": "family", "title": "READER-FAMILY-TITLE", "body": "READER-FAMILY-BODY"})
	privID := e.r.mustCreate(map[string]any{"visibility": "private", "title": "READER-PRIVATE-TITLE", "body": "READER-PRIVATE-BODY"})

	list := e.get(e.alex, "/read/family/")
	if list.code != 200 || !strings.HasPrefix(list.hdr.Get("Content-Type"), "text/html") {
		t.Fatalf("%s GET /read/family/ as alex -> %s, want 200 text/html", tag, list)
	}
	if !bytes.Contains(list.body, []byte("READER-FAMILY-TITLE")) {
		t.Errorf("%s the reader list does not show the family entry", tag)
	}
	if bytes.Contains(list.body, []byte("READER-PRIVATE")) || bytes.Contains(list.body, []byte(privID)) {
		t.Errorf("%s[RULE-8] the reader list shows sam's private entry to alex", tag)
	}
	one := e.get(e.alex, "/read/family/"+famID)
	if one.code != 200 || !bytes.Contains(one.body, []byte("READER-FAMILY-BODY")) {
		t.Errorf("%s GET /read/family/{family entry} -> %s, want 200 with its body", tag, one)
	}
	for what, res := range map[string]invP2UpResp{"list": list, "entry": one} {
		if bytes.Contains(bytes.ToLower(res.body), []byte("<script")) {
			t.Errorf("%s reader %s page contains <script; it must work with no JavaScript", tag, what)
		}
		if csp := res.hdr.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "script-src") {
			t.Errorf("%s reader %s CSP = %q, want the §11.2 reader policy (default-src 'none', no script source)", tag, what, csp)
		}
	}

	missing := e.get(e.alex, "/read/family/0195a8b3-7a00-7000-8000-00000000dead")
	hidden := e.get(e.alex, "/read/family/"+privID)
	if missing.code != 404 {
		t.Errorf("%s reader page for a missing entry -> %s, want 404", tag, missing)
	}
	if same, why := invP2UpSame(hidden, missing); !same {
		t.Errorf("%s[RULE-8] reader page for sam's private entry differs from a missing one (%s)", tag, why)
	}
	if own := e.get(e.r.tok, "/read/family/"+privID); own.code != 200 || !bytes.Contains(own.body, []byte("READER-PRIVATE-BODY")) {
		t.Errorf("%s sam reads his own private entry -> %s, want 200", tag, own)
	}
	if out := e.get(e.carol, "/read/family/"); out.code == 200 && bytes.Contains(out.body, []byte("READER-FAMILY")) {
		t.Errorf("%s[RULE-8] carol, who is not a member, sees family entries in the reader", tag)
	}

	noFollow := *e.r.ts.Client()
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	anon := invP2UpSend(t, &noFollow, "GET", e.r.ts.URL+"/read/family/"+famID, "", nil, nil)
	if anon.code != 303 || anon.hdr.Get("Location") != "/" {
		t.Errorf("%s reader with no sign-in -> %s Location %q, want 303 to /", tag, anon, anon.hdr.Get("Location"))
	}
	if bytes.Contains(anon.body, []byte("READER-FAMILY")) {
		t.Errorf("%s the reader showed an entry with no sign-in", tag)
	}
}
