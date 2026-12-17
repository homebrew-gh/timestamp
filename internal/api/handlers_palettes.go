package api

// Palettes: colour-only themes (SCHEMA §11.2, "Palettes").

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/web"
)

const maxPaletteBytes = 16 * 1024

var errInvalidPalette = errors.New("invalid palette")

type paletteInfo struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Source string   `json:"source,omitempty"`
	Modes  []string `json:"modes"`
}

func paletteModes(tokens map[string]any) []string {
	_, modes := themeTokenSets(tokens)
	out := make([]string, 0, 2)
	for _, m := range []string{"light", "dark"} {
		if _, ok := modes[m]; ok {
			out = append(out, m)
		}
	}
	return out
}

func (s *Server) paletteDir(userID string) string {
	return filepath.Join(s.cfg.ThemesDir(), "palettes", userID)
}

// personalPalette reads one of the user's palettes, or reports false.
func (s *Server) personalPalette(userID, id string) (web.Palette, bool) {
	if !validThemeIDRe.MatchString(id) {
		return web.Palette{}, false
	}
	path, err := archive.SafeJoinInside(s.paletteDir(userID), id+".json")
	if err != nil {
		return web.Palette{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return web.Palette{}, false
	}
	var p web.Palette
	if json.Unmarshal(raw, &p) != nil || p.ID != id || p.Tokens == nil {
		return web.Palette{}, false
	}
	return p, true
}

// resolvePalette finds a palette the user may apply: a built-in or their own.
func (s *Server) resolvePalette(userID, id string) (web.Palette, string, bool) {
	if id == "" {
		return web.Palette{}, "", false
	}
	if p, ok := web.BuiltinPalette(id); ok {
		return p, "builtin", true
	}
	if p, ok := s.personalPalette(userID, id); ok {
		return p, "personal", true
	}
	return web.Palette{}, "", false
}

// layerPalette lays a palette over a theme's raw tokens: every colour comes
// from the palette; fonts, radius and space stay unless the palette sets them.
func layerPalette(theme, palette map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"font.body", "font.heading", "radius", "space"} {
		if v, ok := theme[k]; ok {
			out[k] = v
		}
	}
	for k, v := range palette {
		out[k] = v
	}
	return out
}

func (s *Server) handlePutMePalette(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	id := strings.TrimSpace(r.PathValue("id"))
	mt, _, err := mime.ParseMediaType(strings.TrimSpace(r.Header.Get("Content-Type")))
	if err != nil || mt != "application/json" || len(body) > maxPaletteBytes ||
		!validThemeIDRe.MatchString(id) || slices.Contains(web.BuiltinPaletteIDs, id) {
		s.writeError(w, errInvalidPalette)
		return
	}
	var pal struct {
		ID     string          `json:"id"`
		Name   string          `json:"name"`
		Tokens json.RawMessage `json:"tokens"`
	}
	var tokens map[string]any
	if json.Unmarshal(body, &pal) != nil || pal.ID != id || json.Unmarshal(pal.Tokens, &tokens) != nil || tokens == nil {
		s.writeError(w, errInvalidPalette)
		return
	}
	name := strings.TrimSpace(pal.Name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		s.writeError(w, errInvalidPalette)
		return
	}
	dir := s.paletteDir(p.UserID)
	path, err := archive.SafeJoinInside(dir, id+".json")
	if err != nil {
		s.writeError(w, errInvalidPalette)
		return
	}
	unlock := s.locker.Lock("palette:" + p.UserID + ":" + id)
	defer unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.writeError(w, err)
		return
	}
	tmp, err := os.CreateTemp(dir, ".palette-*")
	if err != nil {
		s.writeError(w, err)
		return
	}
	_, werr := tmp.Write(body)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		s.writeError(w, errors.Join(werr, cerr))
		return
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, paletteInfo{ID: id, Name: name, Modes: paletteModes(tokens)})
}

func (s *Server) handleListMePalettes(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	out := []paletteInfo{}
	for _, id := range web.BuiltinPaletteIDs {
		if b, ok := web.BuiltinPalette(id); ok {
			out = append(out, paletteInfo{ID: b.ID, Name: b.Name, Source: "builtin", Modes: paletteModes(b.Tokens)})
		}
	}
	entries, _ := os.ReadDir(s.paletteDir(p.UserID))
	var mine []paletteInfo
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		if pal, ok := s.personalPalette(p.UserID, id); ok {
			mine = append(mine, paletteInfo{ID: pal.ID, Name: pal.Name, Source: "personal", Modes: paletteModes(pal.Tokens)})
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].ID < mine[j].ID })
	s.writeJSON(w, http.StatusOK, map[string]any{"palettes": append(out, mine...)})
}

func (s *Server) handleDeleteMePalette(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !validThemeIDRe.MatchString(id) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	path, err := archive.SafeJoinInside(s.paletteDir(p.UserID), id+".json")
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	unlock := s.locker.Lock("palette:" + p.UserID + ":" + id)
	defer unlock()
	if err := os.Remove(path); err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
