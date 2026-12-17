package themekit

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/homebrew-gh/timestamp/internal/api"
	"github.com/homebrew-gh/timestamp/internal/web"
)

// IsPalette reports whether path names a palette file (SCHEMA §11.2,
// "Palettes") rather than a theme folder.
func IsPalette(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && strings.HasSuffix(strings.ToLower(path), ".json")
}

// Validate checks a theme folder or a palette file.
func Validate(path string) (problems, warnings []string) {
	if IsPalette(path) {
		return CheckPalette(path)
	}
	return CheckPackage(path)
}

// Install installs a theme folder, or a palette file over the built-in plain
// theme, for the demo person.
func (in *Instance) Install(path string) error {
	if IsPalette(path) {
		return in.InstallPalette(path)
	}
	return in.InstallTheme(path)
}

type paletteFile struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Tokens any    `json:"tokens"`
}

// CheckPalette checks a palette file against the rules of SCHEMA §11.2.
func CheckPalette(path string) (problems, warnings []string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return []string{err.Error()}, nil
	}
	if len(raw) > 16*1024 {
		problems = append(problems, fmt.Sprintf("%d bytes; a palette may be at most 16 KiB", len(raw)))
	}
	var p paletteFile
	if err := json.Unmarshal(raw, &p); err != nil {
		return append(problems, "not valid JSON: "+err.Error()), nil
	}
	_, _, _, idRe := api.ThemeLimits()
	if !idRe.MatchString(p.ID) {
		problems = append(problems, fmt.Sprintf("id %q must be 1–40 characters of a-z, 0-9 and -", p.ID))
	}
	if slices.Contains(web.BuiltinPaletteIDs, p.ID) {
		problems = append(problems, fmt.Sprintf("id %q is a built-in palette's", p.ID))
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(p.Name)); n == 0 || n > 80 {
		problems = append(problems, "name must be 1–80 characters")
	}
	tokens, ok := p.Tokens.(map[string]any)
	if !ok {
		return append(problems, "tokens must be an object"), nil
	}
	return problems, tokenWarnings(tokens)
}

// InstallPalette uploads a palette file as the demo person's and chooses it.
func (in *Instance) InstallPalette(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var p map[string]any
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	id, _ := p["id"].(string)
	code, body, err := in.do("PUT", "/api/v1/me/palettes/"+id, p)
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("the server refused the palette: %d %v", code, body)
	}
	_, prefs, err := in.do("GET", "/api/v1/archives/family/preferences", nil)
	if err != nil {
		return err
	}
	prefs["palette"] = id
	_, _, err = in.do("PUT", "/api/v1/archives/family/preferences", prefs)
	return err
}
