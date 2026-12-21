package web

import (
	"embed"
	"encoding/json"
	"io/fs"
	"maps"

	"github.com/homebrew-gh/timestamp/themes"
)

//go:embed all:shell
var embeddedShell embed.FS

//go:embed all:themes
var embeddedThemes embed.FS

// ShellFS returns the embedded filesystem for the root shell (index.html, shell.css, shell.js).
func ShellFS() fs.FS {
	sub, _ := fs.Sub(embeddedShell, "shell")
	return sub
}

// BuiltinThemeManifest describes an embedded built-in theme's theme.json.
type BuiltinThemeManifest struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Version string         `json:"version"`
	API     int            `json:"api"`
	Entry   string         `json:"entry"`
	Tokens  map[string]any `json:"tokens"`
	// GroupByDay: the theme's pages honour the group-by-day setting (SCHEMA §11.11).
	GroupByDay bool `json:"group_by_day"`
}

// BuiltinThemeIDs lists the selectable built-in themes in display order.
// The built-in "wall" theme stays served separately as the shared wall view.
var BuiltinThemeIDs = []string{"plain", "nightglass", "festival", "chamber", "heirloom"}

// BuiltinThemeFS returns the embedded filesystem for a built-in theme ID.
func BuiltinThemeFS(id string) (fs.FS, bool) {
	switch id {
	case "plain", "wall":
		sub, err := fs.Sub(embeddedThemes, "themes/"+id)
		if err != nil {
			return nil, false
		}
		return sub, true
	case "nightglass", "festival", "chamber", "heirloom":
		sub, err := fs.Sub(themes.DefaultFS, id)
		if err != nil {
			return nil, false
		}
		return sub, true
	default:
		return nil, false
	}
}

// BuiltinThemeManifestFor returns the parsed manifest for a built-in theme ID.
func BuiltinThemeManifestFor(id string) (BuiltinThemeManifest, bool) {
	tfs, ok := BuiltinThemeFS(id)
	if !ok {
		return BuiltinThemeManifest{}, false
	}
	raw, err := fs.ReadFile(tfs, "theme.json")
	if err != nil {
		return BuiltinThemeManifest{}, false
	}
	var man BuiltinThemeManifest
	if err := json.Unmarshal(raw, &man); err != nil {
		return BuiltinThemeManifest{}, false
	}
	return man, true
}

// PlainDefaultTokens returns a fresh map of the built-in plain theme's validated
// default tokens for light mode (its base set, without the nested dark set).
func PlainDefaultTokens() map[string]any {
	if man, ok := BuiltinThemeManifestFor("plain"); ok && man.Tokens != nil {
		out := maps.Clone(man.Tokens)
		delete(out, "dark")
		delete(out, "light")
		return out
	}
	return map[string]any{
		"mode":            "light",
		"color.bg":        "#ffffff",
		"color.surface":   "#f5f5f5",
		"color.text":      "#1a1a1a",
		"color.muted":     "#555555",
		"color.accent":    "#1d4ed8",
		"color.on_accent": "#ffffff",
		"color.danger":    "#b91c1c",
		"font.body":       "system-ui, -apple-system, sans-serif",
		"font.heading":    "system-ui, -apple-system, sans-serif",
		"radius":          float64(6),
		"space":           float64(8),
	}
}

// PlainDarkTokens returns plain's dark set: the light defaults with plain's
// dark colours over them (SCHEMA §11.2, "Light and dark").
func PlainDarkTokens() map[string]any {
	out := PlainDefaultTokens()
	out["mode"] = "dark"
	dark := map[string]any{
		"color.bg":        "#121417",
		"color.surface":   "#1c1f24",
		"color.text":      "#e8e8e8",
		"color.muted":     "#a0a4ab",
		"color.accent":    "#7aa2f7",
		"color.on_accent": "#0b0d10",
		"color.danger":    "#ff8a80",
	}
	if man, ok := BuiltinThemeManifestFor("plain"); ok {
		if d, ok := man.Tokens["dark"].(map[string]any); ok {
			dark = d
		}
	}
	for k, v := range dark {
		out[k] = v
	}
	return out
}

//go:embed palettes/*.json
var embeddedPalettes embed.FS

// Palette is a colour-only theme (SCHEMA §11.2, "Palettes").
type Palette struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Tokens map[string]any `json:"tokens"`
}

// BuiltinPaletteIDs lists the built-in palettes in display order.
var BuiltinPaletteIDs = []string{"high-contrast", "sepia"}

// BuiltinPalette returns a built-in palette by id.
func BuiltinPalette(id string) (Palette, bool) {
	for _, b := range BuiltinPaletteIDs {
		if b != id {
			continue
		}
		raw, err := fs.ReadFile(embeddedPalettes, "palettes/"+id+".json")
		if err != nil {
			return Palette{}, false
		}
		var p Palette
		if json.Unmarshal(raw, &p) != nil || p.ID != id {
			return Palette{}, false
		}
		return p, true
	}
	return Palette{}, false
}
