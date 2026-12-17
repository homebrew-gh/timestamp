package api

// Palettes: colour-only themes (SCHEMA §11.2, "Palettes").

import (
	"encoding/json"
	"strings"
	"testing"
)

func (e *invP2UpEnv) putPalette(tok, id string, body any) invP2UpResp {
	e.t.Helper()
	var b []byte
	if s, ok := body.(string); ok {
		b = []byte(s)
	} else {
		b, _ = json.Marshal(body)
	}
	return e.send("PUT", "/api/v1/me/palettes/"+id, tok, map[string]string{"Content-Type": "application/json"}, b)
}

func paletteList(t *testing.T, e *invP2UpEnv, tok string) map[string]map[string]any {
	t.Helper()
	r := e.get(tok, "/api/v1/me/palettes")
	if r.code != 200 {
		t.Fatalf("list palettes -> %s", r)
	}
	var body struct {
		Palettes []map[string]any `json:"palettes"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatalf("list palettes body: %s", r)
	}
	out := map[string]map[string]any{}
	for _, p := range body.Palettes {
		out[p["id"].(string)] = p
	}
	return out
}

func modesOf(v any) string {
	var n []string
	for _, m := range v.([]any) {
		n = append(n, m.(string))
	}
	return strings.Join(n, ",")
}

func TestPalettesBuiltinsAreListed(t *testing.T) {
	e := invP2UpSetup(t)
	l := paletteList(t, e, e.alex)
	for _, id := range []string{"high-contrast", "sepia"} {
		p := l[id]
		if p == nil || p["source"] != "builtin" || modesOf(p["modes"]) != "light,dark" || p["name"] == "" {
			t.Errorf("built-in %s: %v, want source builtin, modes light,dark and a name", id, p)
		}
	}
}

func TestPalettesUploadRules(t *testing.T) {
	e := invP2UpSetup(t)
	good := map[string]any{"id": "warm", "name": "Warm", "tokens": map[string]any{"color.bg": "#fff8f0", "color.text": "#2b1d0e"}}
	r := e.putPalette(e.alex, "warm", good)
	if r.code != 200 {
		t.Fatalf("valid palette -> %s, want 200", r)
	}
	m := invP3JSON(t, "upload", "answer", r)
	if m["id"] != "warm" || m["name"] != "Warm" || modesOf(m["modes"]) != "light" {
		t.Errorf("answer %v, want id warm, name Warm, modes [light]", m)
	}
	big := map[string]any{"id": "big", "name": "Big", "tokens": map[string]any{"font.body": strings.Repeat("x", 17*1024)}}
	for _, c := range []struct {
		what string
		id   string
		body any
		ct   string
	}{
		{"id differs from the path", "other", good, ""},
		{"a built-in's id", "sepia", map[string]any{"id": "sepia", "name": "Mine", "tokens": map[string]any{}}, ""},
		{"bad id", "Bad_Id", map[string]any{"id": "Bad_Id", "name": "x", "tokens": map[string]any{}}, ""},
		{"no name", "noname", map[string]any{"id": "noname", "tokens": map[string]any{}}, ""},
		{"long name", "longname", map[string]any{"id": "longname", "name": strings.Repeat("n", 81), "tokens": map[string]any{}}, ""},
		{"tokens not an object", "tk", map[string]any{"id": "tk", "name": "x", "tokens": "red"}, ""},
		{"not JSON", "nj", "{nope", ""},
		{"over 16 KiB", "big", big, ""},
		{"wrong content type", "ct", map[string]any{"id": "ct", "name": "x", "tokens": map[string]any{}}, "text/plain"},
	} {
		var res invP2UpResp
		if c.ct != "" {
			b, _ := json.Marshal(c.body)
			res = e.send("PUT", "/api/v1/me/palettes/"+c.id, e.alex, map[string]string{"Content-Type": c.ct}, b)
		} else {
			res = e.putPalette(e.alex, c.id, c.body)
		}
		if res.code != 400 || !strings.Contains(string(res.body), `"invalid palette"`) {
			t.Errorf("%s -> %s, want 400 invalid palette", c.what, res)
		}
	}
	l := paletteList(t, e, e.alex)
	if l["warm"] == nil || l["warm"]["source"] != "personal" {
		t.Errorf("alex's list lacks warm: %v", l)
	}
	for _, id := range []string{"other", "big", "ct", "tk", "noname"} {
		if l[id] != nil {
			t.Errorf("rejected palette %s was stored", id)
		}
	}
	if paletteList(t, e, e.r.tok)["warm"] != nil {
		t.Error("sam's list shows alex's palette")
	}
	// Removal: own only; built-ins and others' are 404.
	if r := e.send("DELETE", "/api/v1/me/palettes/sepia", e.alex, nil, nil); r.code != 404 {
		t.Errorf("delete built-in -> %s, want 404", r)
	}
	if r := e.send("DELETE", "/api/v1/me/palettes/warm", e.r.tok, nil, nil); r.code != 404 {
		t.Errorf("sam deletes alex's palette -> %s, want 404", r)
	}
	if r := e.send("DELETE", "/api/v1/me/palettes/warm", e.alex, nil, nil); r.code != 204 {
		t.Errorf("alex deletes warm -> %s, want 204", r)
	}
	if paletteList(t, e, e.alex)["warm"] != nil {
		t.Error("warm still listed after delete")
	}
}

func TestPalettesLayerOverTheTheme(t *testing.T) {
	e := invP2UpSetup(t)
	theme := map[string]any{"color.bg": "#fdf6e3", "color.text": "#073642", "font.body": "Georgia, serif", "radius": 10,
		"dark": map[string]any{"color.bg": "#002b36", "color.text": "#eee8d5", "color.surface": "#073642"}}
	if up := e.uploadTheme(e.alex, "book", invP3Zip(t, invP3ThemeFiles("book", theme))); up.code != 200 {
		t.Fatalf("upload theme -> %s", up)
	}
	setPrefs := func(tok string, prefs map[string]any) {
		t.Helper()
		if r := e.putJSON(tok, "/api/v1/archives/family/preferences", prefs); r.code >= 300 {
			t.Fatalf("prefs %v -> %s", prefs, r)
		}
	}
	effective := func(tok string) map[string]any {
		t.Helper()
		return invP3JSON(t, "layer", "theme", e.get(tok, "/api/v1/archives/family/theme"))
	}

	// No palette: the theme's own colours, palette null.
	setPrefs(e.alex, map[string]any{"theme": "book"})
	m := effective(e.alex)
	if v, ok := m["palette"]; !ok || v != nil {
		t.Errorf("no palette chosen: palette = %v (present %v), want null", v, ok)
	}

	// A light-only personal palette that sets one font.
	pal := map[string]any{"id": "mint", "name": "Mint", "tokens": map[string]any{"color.bg": "#f0fff4", "color.text": "#0b3d1e", "font.heading": "Fraunces"}}
	if r := e.putPalette(e.alex, "mint", pal); r.code != 200 {
		t.Fatalf("upload mint -> %s", r)
	}
	setPrefs(e.alex, map[string]any{"theme": "book", "palette": "mint"})
	m = effective(e.alex)
	pm, _ := m["palette"].(map[string]any)
	if pm == nil || pm["id"] != "mint" || pm["name"] != "Mint" || pm["source"] != "personal" {
		t.Errorf("palette = %v, want mint personal", m["palette"])
	}
	modes := themeModes(t, m)
	if modeNames(modes) != "light" {
		t.Errorf("modes %q, want only the palette's light (the theme's dark colours are replaced)", modeNames(modes))
	}
	l := modes["light"]
	if l["color.bg"] != "#f0fff4" || l["color.text"] != "#0b3d1e" {
		t.Errorf("palette colours not applied: %v", l)
	}
	plainLight := plainLightSet(t, e)
	if l["color.surface"] != plainLight["color.surface"] {
		t.Errorf("surface %v, want plain's %v (the theme's colours are all replaced)", l["color.surface"], plainLight["color.surface"])
	}
	if l["font.body"] != "Georgia, serif" || l["radius"] != float64(10) || l["font.heading"] != "Fraunces" {
		t.Errorf("fonts/radius: body %v radius %v heading %v, want the theme's Georgia, serif and 10 with the palette's Fraunces", l["font.body"], l["radius"], l["font.heading"])
	}
	if tk := invP3Tokens(m); tk["color.bg"] != "#f0fff4" {
		t.Errorf("tokens bg %v, want the palette's", tk["color.bg"])
	}

	// A built-in palette: both modes, contrast guard holds.
	setPrefs(e.alex, map[string]any{"theme": "book", "palette": "high-contrast"})
	m = effective(e.alex)
	if pm, _ := m["palette"].(map[string]any); pm == nil || pm["source"] != "builtin" {
		t.Errorf("palette = %v, want high-contrast builtin", m["palette"])
	}
	modes = themeModes(t, m)
	if modeNames(modes) != "light,dark" {
		t.Errorf("high-contrast modes %q, want light,dark", modeNames(modes))
	}
	for _, set := range modes {
		if r := contrastRatio(set["color.text"].(string), set["color.bg"].(string)); r < 7 {
			t.Errorf("high-contrast %s text on bg is %.1f:1, want at least 7:1", set["mode"], r)
		}
	}

	// Muted text is guarded too: #333333 on a dark background is replaced.
	dim := map[string]any{"id": "dim", "name": "Dim", "tokens": map[string]any{"mode": "dark", "color.bg": "#0b1d26", "color.surface": "#12303f", "color.text": "#d8eef7", "color.muted": "#333333"}}
	if r := e.putPalette(e.alex, "dim", dim); r.code != 200 {
		t.Fatalf("upload dim -> %s", r)
	}
	setPrefs(e.alex, map[string]any{"theme": "book", "palette": "dim"})
	if d := themeModes(t, effective(e.alex))["dark"]; d["color.muted"] == "#333333" {
		t.Errorf("muted #333333 on #0b1d26 fails 4.5:1 but was kept: %v", d)
	}

	// Someone else naming alex's palette gets the theme's own colours.
	setPrefs(e.r.tok, map[string]any{"palette": "mint"})
	if m := effective(e.r.tok); m["palette"] != nil {
		t.Errorf("sam named alex's palette and got %v; a personal palette applies only for its owner", m["palette"])
	}
	// An unknown palette, and a deleted one, fall back too.
	setPrefs(e.alex, map[string]any{"theme": "book", "palette": "mint"})
	e.send("DELETE", "/api/v1/me/palettes/mint", e.alex, nil, nil)
	m = effective(e.alex)
	if m["palette"] != nil || modeNames(themeModes(t, m)) != "light,dark" {
		t.Errorf("after deleting mint: palette %v modes %q, want null and the theme's light,dark", m["palette"], modeNames(themeModes(t, m)))
	}
}

// plainLightSet is plain's light set as the server reports it.
func plainLightSet(t *testing.T, e *invP2UpEnv) map[string]any {
	t.Helper()
	return themeModes(t, invP3JSON(t, "plain", "theme", e.get(e.rita, "/api/v1/archives/family/theme")))["light"]
}
