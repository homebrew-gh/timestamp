package api

// The wall (SCHEMA §11.2, "The wall"): a built-in feed theme, a theme's own
// wall, and the view setting, all carried on GET .../theme.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wallOf(t *testing.T, m map[string]any) (url, source string) {
	t.Helper()
	w, ok := m["wall"].(map[string]any)
	if !ok {
		t.Fatalf("theme answer has no wall object: %v", m)
	}
	url, _ = w["url"].(string)
	source, _ = w["source"].(string)
	return url, source
}

func setPrefs(t *testing.T, e *invP2UpEnv, tok string, kv map[string]any) {
	t.Helper()
	prefs := invP3JSON(t, "[wall]", "prefs", e.get(tok, "/api/v1/archives/family/preferences"))
	for k, v := range kv {
		prefs[k] = v
	}
	if res := e.putJSON(tok, "/api/v1/archives/family/preferences", prefs); res.code != 200 {
		t.Fatalf("put prefs %v: %s", kv, res)
	}
}

func TestWallBuiltinIsServedAndIsTheDefault(t *testing.T) {
	e := invP2UpSetup(t)
	tj := e.get("", "/themes/builtin/wall/theme.json")
	if tj.code != 200 {
		t.Fatalf("GET /themes/builtin/wall/theme.json -> %s", tj)
	}
	invP3CheckSandbox(t, "[wall]", "wall theme.json", tj)
	man := invP3JSON(t, "[wall]", "wall theme.json", tj)
	if man["id"] != "wall" || man["api"] != float64(1) || man["entry"] != "index.html" {
		t.Errorf("wall theme.json = %v", man)
	}
	for _, f := range []string{"index.html", "app.js", "style.css"} {
		res := e.get("", "/themes/builtin/wall/"+f)
		if res.code != 200 {
			t.Errorf("wall %s -> %s", f, res)
		}
		invP3CheckSandbox(t, "[wall]", "wall "+f, res)
	}

	m := invP3JSON(t, "[wall]", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme"))
	url, src := wallOf(t, m)
	if url != "/themes/builtin/wall/index.html" || src != "builtin" {
		t.Errorf("plain's wall = %q %q, want the built-in wall", url, src)
	}
	if m["view"] != "theme" {
		t.Errorf("view with no setting = %v, want theme", m["view"])
	}

	for _, c := range []struct {
		set  any
		want string
	}{{"wall", "wall"}, {"theme", "theme"}, {"nonsense", "theme"}, {7, "theme"}, {"wall", "wall"}} {
		setPrefs(t, e, e.r.tok, map[string]any{"view": c.set})
		m := invP3JSON(t, "[wall]", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme"))
		if m["view"] != c.want {
			t.Errorf("view setting %v -> %v, want %s", c.set, m["view"], c.want)
		}
	}
	// The view is each person's own.
	m = invP3JSON(t, "[wall]", "theme", e.get(e.alex, "/api/v1/archives/family/theme"))
	if m["view"] != "theme" {
		t.Errorf("alex sees view %v from sam's setting", m["view"])
	}
}

func TestWallWearsTheThemesTokens(t *testing.T) {
	e := invP2UpSetup(t)
	tokens := map[string]any{"mode": "dark", "color.bg": "#000000", "color.surface": "#111111", "color.text": "#ffffff", "color.muted": "#cccccc", "color.accent": "#ff00ff", "color.on_accent": "#000000", "color.danger": "#ff6666"}
	if res := e.uploadTheme(e.r.tok, "neon", invP3Zip(t, invP3ThemeFiles("neon", tokens))); res.code != 200 {
		t.Fatalf("upload: %s", res)
	}
	setPrefs(t, e, e.r.tok, map[string]any{"theme": "neon", "view": "wall"})
	m := invP3JSON(t, "[wall]", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme"))
	if m["id"] != "neon" || m["view"] != "wall" {
		t.Fatalf("theme answer id %v view %v, want neon and wall", m["id"], m["view"])
	}
	if url, src := wallOf(t, m); url != "/themes/builtin/wall/index.html" || src != "builtin" {
		t.Errorf("neon has no wall of its own, got %q %q", url, src)
	}
	if tk := invP3Tokens(m); tk["color.bg"] != "#000000" || tk["mode"] != "dark" {
		t.Errorf("the wall's tokens are not neon's: %v", tk)
	}
	// A palette applies to the wall too.
	setPrefs(t, e, e.r.tok, map[string]any{"palette": "sepia"})
	m = invP3JSON(t, "[wall]", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme"))
	if m["palette"] == nil || invP3Tokens(m)["color.bg"] == "#000000" {
		t.Errorf("palette not applied with the wall showing: palette %v tokens %v", m["palette"], invP3Tokens(m))
	}
}

func TestWallFromTheTheme(t *testing.T) {
	e := invP2UpSetup(t)
	files := invP3ThemeFiles("walled", nil)
	files["theme.json"] = strings.Replace(files["theme.json"], `"entry":"index.html"`, `"entry":"index.html","wall":"feed/wall.html"`, 1)
	if !strings.Contains(files["theme.json"], `"wall"`) {
		t.Fatalf("test setup: wall not in %s", files["theme.json"])
	}
	files["feed/wall.html"] = "<!doctype html><p>OWN-WALL</p>"
	up := e.uploadTheme(e.r.tok, "walled", invP3Zip(t, files))
	if up.code != 200 {
		t.Fatalf("upload: %s", up)
	}
	themeURL, _ := invP3JSON(t, "[wall]", "upload", up)["url"].(string)
	setPrefs(t, e, e.r.tok, map[string]any{"theme": "walled"})
	m := invP3JSON(t, "[wall]", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme"))
	url, src := wallOf(t, m)
	wantURL := strings.TrimSuffix(themeURL, "index.html") + "feed/wall.html"
	if url != wantURL || src != "theme" {
		t.Fatalf("walled's wall = %q %q, want %q theme", url, src, wantURL)
	}
	page := e.get("", url)
	if page.code != 200 || !strings.Contains(string(page.body), "OWN-WALL") {
		t.Errorf("GET own wall -> %s", page)
	}
	invP3CheckSandbox(t, "[wall]", "own wall", page)

	// Re-uploading without a wall goes back to the built-in one.
	if res := e.uploadTheme(e.r.tok, "walled", invP3Zip(t, invP3ThemeFiles("walled", nil))); res.code != 200 {
		t.Fatalf("re-upload: %s", res)
	}
	m = invP3JSON(t, "[wall]", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme"))
	if url, src := wallOf(t, m); src != "builtin" || url != "/themes/builtin/wall/index.html" {
		t.Errorf("after re-upload without a wall: %q %q", url, src)
	}
}

func TestWallFromAnArchiveTheme(t *testing.T) {
	e := invP2UpSetup(t)
	dir := filepath.Join(e.r.srv.cfg.ThemesDir(), "archive", e.r.archID, "club")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "theme.json"), []byte(`{"id":"club","name":"Club","version":"1","api":1,"entry":"index.html","wall":"wall.html"}`), 0o644)
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<p>club</p>"), 0o644)
	os.WriteFile(filepath.Join(dir, "wall.html"), []byte("<p>club wall</p>"), 0o644)
	setPrefs(t, e, e.r.tok, map[string]any{"theme": "club"})
	m := invP3JSON(t, "[wall]", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme"))
	if m["id"] != "club" {
		t.Fatalf("archive theme not chosen: %v", m)
	}
	url, src := wallOf(t, m)
	if url != "/themes/archive/"+e.r.archID+"/club/wall.html" || src != "theme" {
		t.Errorf("club's wall = %q %q", url, src)
	}
	// A wall naming a missing file falls back to the built-in wall.
	os.Remove(filepath.Join(dir, "wall.html"))
	m = invP3JSON(t, "[wall]", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme"))
	if _, src := wallOf(t, m); src != "builtin" {
		t.Errorf("missing wall file: source %q, want builtin", src)
	}
}

func TestWallUploadValidation(t *testing.T) {
	e := invP2UpSetup(t)
	bad := map[string]string{
		"not a string":   `7`,
		"missing file":   `"nope.html"`,
		"not html":       `"style.css"`,
		"outside":        `"../x.html"`,
		"absolute":       `"/index.html"`,
		"empty":          `""`,
		"object":         `{"url":"index.html"}`,
		"traversal-ish":  `"img/../../index.html"`,
		"backslash path": `"img\\x.html"`,
	}
	checked := 0
	for name, wall := range bad {
		files := invP3ThemeFiles("badwall", nil)
		files["theme.json"] = strings.Replace(files["theme.json"], `"entry":"index.html"`, `"entry":"index.html","wall":`+wall, 1)
		res := e.uploadTheme(e.r.tok, "badwall", invP3Zip(t, files))
		if res.code != 400 || !strings.Contains(string(res.body), "invalid theme") {
			t.Errorf("wall %s (%s) -> %s, want 400 invalid theme", name, wall, res)
		}
		checked++
	}
	if checked != len(bad) {
		t.Fatalf("checked %d of %d", checked, len(bad))
	}
	if list := invP3JSON(t, "[wall]", "list", e.get(e.r.tok, "/api/v1/me/themes")); len(list["themes"].([]any)) != 0 {
		t.Errorf("a rejected upload left a theme: %v", list)
	}
	// The same file as the entry is allowed.
	files := invP3ThemeFiles("samewall", nil)
	files["theme.json"] = strings.Replace(files["theme.json"], `"entry":"index.html"`, `"entry":"index.html","wall":"index.html"`, 1)
	if res := e.uploadTheme(e.r.tok, "samewall", invP3Zip(t, files)); res.code != 200 {
		t.Errorf("wall = entry -> %s, want 200", res)
	}
}
