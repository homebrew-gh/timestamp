package api

// Exported for the theme kit (internal/themekit, `timestamp theme serve` and
// `timestamp theme check`), which runs a real server on demo data so a theme
// is checked against the same code it will meet in production.

import (
	"context"
	"regexp"
	"sort"
)

// CreateArchive creates an archive owned by ownerUserID.
func (s *Server) CreateArchive(ctx context.Context, slug, title, kind string, worldEnabled bool, ownerUserID, ownerUsername string) (string, error) {
	return s.createArchiveRecord(ctx, slug, title, kind, worldEnabled, ownerUserID, ownerUsername)
}

// ThemeLimits are the theme package limits of SCHEMA §11.2.
func ThemeLimits() (maxFiles int, maxBytes int64, extensions []string, idPattern *regexp.Regexp) {
	for ext := range allowedThemeMIMEs {
		extensions = append(extensions, ext)
	}
	sort.Strings(extensions)
	return maxThemeFileCount, maxThemeTotalBytes, extensions, validThemeIDRe
}

// ThemeTokenSets applies the token rules and contrast guard of SCHEMA
// §11.2: the checked base set and a full set per mode the theme offers.
func ThemeTokenSets(raw map[string]any) (map[string]any, map[string]map[string]any) {
	return themeTokenSets(raw)
}
