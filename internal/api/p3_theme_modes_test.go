package api

// Light and dark (SCHEMA §11.2, "Light and dark" and "Choosing a theme").

import (
	"strings"
	"testing"
)

func themeModes(t *testing.T, m map[string]any) map[string]map[string]any {
	t.Helper()
	raw, _ := m["modes"].(map[string]any)
	out := map[string]map[string]any{}
	for k, v := range raw {
		set, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("modes.%s is %T, want an object", k, v)
		}
		out[k] = set
	}
	return out
}

func modeNames(modes map[string]map[string]any) string {
	var n []string
	for _, k := range []string{"light", "dark"} {
		if modes[k] != nil {
			n = append(n, k)
		}
	}
	return strings.Join(n, ",")
}

func TestThemeModesPlainOffersBothAndPrefDefaultsToSystem(t *testing.T) {
	e := invP2UpSetup(t)
	m := invP3JSON(t, "plain", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme"))
	modes := themeModes(t, m)
	if modeNames(modes) != "light,dark" {
		t.Fatalf("plain offers modes %q, want light,dark: %v", modeNames(modes), m)
	}
	if m["mode_pref"] != "system" {
		t.Errorf("mode_pref with no setting = %v, want system", m["mode_pref"])
	}
	light, dark := modes["light"], modes["dark"]
	if light["mode"] != "light" || dark["mode"] != "dark" {
		t.Errorf("mode fields: light set %v, dark set %v", light["mode"], dark["mode"])
	}
	if light["color.bg"] == dark["color.bg"] || light["color.text"] == dark["color.text"] {
		t.Errorf("plain's dark set reuses light colours: light %v / %v, dark %v / %v", light["color.bg"], light["color.text"], dark["color.bg"], dark["color.text"])
	}
	for _, set := range []map[string]any{light, dark} {
		for _, pair := range [][2]string{{"color.text", "color.bg"}, {"color.text", "color.surface"}, {"color.muted", "color.bg"}, {"color.muted", "color.surface"}, {"color.on_accent", "color.accent"}, {"color.danger", "color.surface"}} {
			fg, _ := set[pair[0]].(string)
			bg, _ := set[pair[1]].(string)
			if r := contrastRatio(fg, bg); r < 4.5 {
				t.Errorf("plain %s set: %s %s on %s %s is %.2f:1, want >= 4.5", set["mode"], pair[0], fg, pair[1], bg, r)
			}
		}
		if set["font.body"] == nil || set["radius"] == nil {
			t.Errorf("plain %s set lacks shared tokens: %v", set["mode"], set)
		}
	}
	if tk := invP3Tokens(m); tk["color.bg"] != light["color.bg"] {
		t.Errorf("tokens (the base set) bg %v, want the light set's %v", tk["color.bg"], light["color.bg"])
	}
}

func TestThemeModesFromThePackage(t *testing.T) {
	e := invP2UpSetup(t)
	plain := themeModes(t, invP3JSON(t, "plain", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme")))

	choose := func(id string, tokens map[string]any) map[string]any {
		t.Helper()
		if up := e.uploadTheme(e.alex, id, invP3Zip(t, invP3ThemeFiles(id, tokens))); up.code != 200 {
			t.Fatalf("upload %s -> %s", id, up)
		}
		if r := e.putJSON(e.alex, "/api/v1/archives/family/preferences", map[string]any{"theme": id}); r.code >= 300 {
			t.Fatalf("choose %s -> %s", id, r)
		}
		return invP3JSON(t, id, "theme", e.get(e.alex, "/api/v1/archives/family/theme"))
	}

	// A light theme with a dark set: one dark pair fails, one dark colour is left out.
	m := choose("both", map[string]any{
		"color.bg": "#fdf6e3", "color.text": "#073642", "font.body": "Georgia, serif", "radius": 10,
		"dark": map[string]any{
			"color.bg": "#002b36", "color.surface": "#073642", "color.text": "#eee8d5",
			"color.accent": "#777777", "color.on_accent": "#888888", // fails 4.5:1
			"font.body": "Comic Sans MS", // not a colour: ignored, fonts are shared
		},
	})
	modes := themeModes(t, m)
	if modeNames(modes) != "light,dark" {
		t.Fatalf("modes %q, want light,dark: %v", modeNames(modes), m)
	}
	d := modes["dark"]
	if d["mode"] != "dark" || d["color.bg"] != "#002b36" || d["color.text"] != "#eee8d5" {
		t.Errorf("dark set lost the theme's colours: %v", d)
	}
	if d["color.accent"] != plain["dark"]["color.accent"] || d["color.on_accent"] != plain["dark"]["color.on_accent"] {
		t.Errorf("failing dark pair: accent %v on_accent %v, want plain's dark %v / %v", d["color.accent"], d["color.on_accent"], plain["dark"]["color.accent"], plain["dark"]["color.on_accent"])
	}
	if d["color.danger"] != plain["dark"]["color.danger"] || d["color.muted"] != plain["dark"]["color.muted"] {
		t.Errorf("colours left out of the dark set: danger %v muted %v, want plain's dark %v / %v", d["color.danger"], d["color.muted"], plain["dark"]["color.danger"], plain["dark"]["color.muted"])
	}
	if d["font.body"] != "Georgia, serif" || d["radius"] != float64(10) {
		t.Errorf("dark set font/radius %v / %v, want the shared Georgia, serif / 10", d["font.body"], d["radius"])
	}
	if l := modes["light"]; l["color.bg"] != "#fdf6e3" || l["mode"] != "light" {
		t.Errorf("light set %v, want the top-level colours", l)
	}

	// A light-only theme offers only light.
	if m := choose("lightonly", map[string]any{"color.bg": "#ffffff"}); modeNames(themeModes(t, m)) != "light" {
		t.Errorf("light-only theme offers %q, want light", modeNames(themeModes(t, m)))
	}

	// A dark theme with a light set; a "dark" object in a dark theme is ignored.
	m = choose("darkbase", map[string]any{
		"mode": "dark", "color.bg": "#111111", "color.surface": "#1b1b1b", "color.text": "#eeeeee", "color.muted": "#aaaaaa",
		"color.accent": "#8ab4f8", "color.on_accent": "#111111", "color.danger": "#ff8a80",
		"light": map[string]any{"color.bg": "#fafafa"},
		"dark":  map[string]any{"color.bg": "#ff0000"},
	})
	modes = themeModes(t, m)
	if modeNames(modes) != "light,dark" || modes["dark"]["color.bg"] != "#111111" || modes["light"]["color.bg"] != "#fafafa" {
		t.Errorf("dark-base theme modes: %v", modes)
	}
	if modes["light"]["color.text"] != plain["light"]["color.text"] {
		t.Errorf("light set of a dark theme took text %v, want plain's light %v (never the other mode's)", modes["light"]["color.text"], plain["light"]["color.text"])
	}
}

func TestThemeModePref(t *testing.T) {
	e := invP2UpSetup(t)
	for _, c := range []struct {
		set  any
		want string
	}{{"dark", "dark"}, {"light", "light"}, {"system", "system"}, {"sepia", "system"}, {42, "system"}} {
		if r := e.putJSON(e.alex, "/api/v1/archives/family/preferences", map[string]any{"mode": c.set}); r.code >= 300 {
			t.Fatalf("set mode %v -> %s", c.set, r)
		}
		m := invP3JSON(t, "pref", "theme", e.get(e.alex, "/api/v1/archives/family/theme"))
		if m["mode_pref"] != c.want {
			t.Errorf("mode %v: mode_pref %v, want %s", c.set, m["mode_pref"], c.want)
		}
	}
	// One person's setting is theirs alone.
	if m := invP3JSON(t, "pref", "theme", e.get(e.r.tok, "/api/v1/archives/family/theme")); m["mode_pref"] != "system" {
		t.Errorf("sam's mode_pref %v after alex set one, want system", m["mode_pref"])
	}
}
