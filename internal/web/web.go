package web

import (
	"embed"
	"encoding/json"
	"io/fs"
	"maps"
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
}

// BuiltinThemeFS returns the embedded filesystem for a built-in theme ID.
func BuiltinThemeFS(id string) (fs.FS, bool) {
	switch id {
	case "plain":
		sub, err := fs.Sub(embeddedThemes, "themes/plain")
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

// PlainDefaultTokens returns a fresh map of the built-in plain theme's validated default tokens.
func PlainDefaultTokens() map[string]any {
	if man, ok := BuiltinThemeManifestFor("plain"); ok && man.Tokens != nil {
		return maps.Clone(man.Tokens)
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
