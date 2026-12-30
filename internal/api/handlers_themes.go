package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/web"
)

const (
	themeSandboxCSP      = "sandbox allow-scripts; default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; media-src 'self' blob:; font-src 'self'; connect-src 'none'; form-action 'none'; frame-ancestors 'self'; base-uri 'none'"
	maxThemeZipBodyBytes = 52 << 20 // 52 MiB wire cap for 50 MiB uncompressed theme limit
	maxThemeTotalBytes   = 50 << 20
	maxThemeFileCount    = 2000
)

var (
	errInvalidTheme = errors.New("invalid theme")
	errUnknownTheme = errors.New("unknown theme")
	validThemeIDRe  = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
)

var allowedThemeMIMEs = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "application/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".json":  "application/json; charset=utf-8",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".webp":  "image/webp",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
	".woff":  "font/woff",
	".ttf":   "font/ttf",
	".otf":   "font/otf",
	".mp3":   "audio/mpeg",
	".ogg":   "audio/ogg",
	".wav":   "audio/wav",
	".opus":  "audio/opus",
}

type themePackageManifest struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Version string         `json:"version"`
	API     int            `json:"api"`
	Entry   string         `json:"entry"`
	Tokens  map[string]any `json:"tokens"`
	Wall    any            `json:"wall"` // optional: the theme's own wall page (SCHEMA §11.2, "The wall")
	// GroupByDay is optional: true when the theme's pages honour the
	// group-by-day setting (SCHEMA §11.11). Only a JSON boolean is valid.
	GroupByDay any `json:"group_by_day"`
}

// themeGroupByDay reports whether a manifest's group_by_day value is valid
// (absent, null or a boolean) and whether it is true.
func themeGroupByDay(v any) (on bool, ok bool) {
	switch b := v.(type) {
	case nil:
		return false, true
	case bool:
		return b, true
	}
	return false, false
}

// themeGroupByDayOnDisk reads an installed theme's theme.json and reports
// whether it declares "group_by_day": true. Anything unreadable is false.
func themeGroupByDayOnDisk(themeDir string) bool {
	raw, err := os.ReadFile(filepath.Join(themeDir, "theme.json"))
	if err != nil {
		return false
	}
	var man themePackageManifest
	if json.Unmarshal(raw, &man) != nil {
		return false
	}
	on, _ := themeGroupByDay(man.GroupByDay)
	return on
}

const builtinWallURL = "/themes/builtin/wall/index.html"

// themeWallRel checks a manifest's wall value: nil means none; otherwise it
// must be a relative path to an .html file inside the package. It returns
// the cleaned path, or ok false when the value is not acceptable.
func themeWallRel(v any) (rel string, ok bool) {
	if v == nil {
		return "", true
	}
	sv, isStr := v.(string)
	if !isStr {
		return "", false
	}
	sv = strings.TrimSpace(sv)
	if sv == "" || strings.HasPrefix(sv, "/") || strings.Contains(sv, "..") || strings.ContainsAny(sv, "\\\x00") {
		return "", false
	}
	joined, err := archive.SafeJoinInside("/__pkg__", filepath.FromSlash(sv))
	if err != nil {
		return "", false
	}
	rel = strings.TrimPrefix(filepath.ToSlash(joined), "/__pkg__/")
	if rel == "" || strings.ToLower(filepath.Ext(rel)) != ".html" {
		return "", false
	}
	return rel, true
}

// themeWallOnDisk reads the installed theme folder's theme.json and returns
// its wall file, if it names one that exists there.
func themeWallOnDisk(themeDir string) string {
	raw, err := os.ReadFile(filepath.Join(themeDir, "theme.json"))
	if err != nil {
		return ""
	}
	var man themePackageManifest
	if json.Unmarshal(raw, &man) != nil {
		return ""
	}
	rel, ok := themeWallRel(man.Wall)
	if !ok || rel == "" {
		return ""
	}
	abs, err := archive.SafeJoinInside(themeDir, filepath.FromSlash(rel))
	if err != nil {
		return ""
	}
	if fi, err := os.Stat(abs); err != nil || fi.IsDir() {
		return ""
	}
	return rel
}

func (s *Server) handleShellRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.serveShellFile(w, r, "index.html")
}

func (s *Server) handleShellAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/shell/")
	if rel == "" || strings.Contains(rel, "..") || strings.ContainsRune(rel, '\\') {
		http.NotFound(w, r)
		return
	}
	s.serveShellFile(w, r, rel)
}

func (s *Server) serveShellFile(w http.ResponseWriter, _ *http.Request, rel string) {
	cleanRel, err := archive.SafeJoinInside("/__shell__", filepath.FromSlash(rel))
	if err != nil {
		http.NotFound(w, &http.Request{})
		return
	}
	fsRel := strings.TrimPrefix(filepath.ToSlash(cleanRel), "/__shell__/")
	data, err := fs.ReadFile(web.ShellFS(), fsRel)
	if err != nil {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	ext := strings.ToLower(filepath.Ext(fsRel))
	ct := allowedThemeMIMEs[ext]
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; media-src 'self' blob:; frame-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'self'; base-uri 'none'")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func setThemeSandboxHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", themeSandboxCSP)
	// The theme frame's origin is opaque ("null"), and module scripts and
	// fonts are fetched in CORS mode, so they need this to load (SCHEMA
	// §11.2, "The sandbox"). No credentials are ever allowed.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-cache")
}

func writeThemeNotFound(w http.ResponseWriter) {
	setThemeSandboxHeaders(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"not found"}`))
}

func hasRawTraversal(r *http.Request) bool {
	for _, cand := range []string{r.URL.Path, r.URL.RawPath, r.RequestURI} {
		low := strings.ToLower(cand)
		if strings.Contains(cand, "..") || strings.Contains(low, "%2e") || strings.Contains(low, "%5c") || strings.ContainsRune(cand, '\\') || strings.ContainsRune(cand, '\x00') {
			return true
		}
		if idx := strings.Index(low, "/themes/"); idx >= 0 {
			rest := low[idx+len("/themes/"):]
			if strings.Contains(rest, "%2f") {
				return true
			}
		}
	}
	return false
}

func (s *Server) handleThemes(w http.ResponseWriter, r *http.Request) {
	setThemeSandboxHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeThemeNotFound(w)
		return
	}
	if hasRawTraversal(r) {
		writeThemeNotFound(w)
		return
	}
	path := r.URL.Path
	if r.URL.RawPath != "" {
		if dec, err := url.PathUnescape(r.URL.RawPath); err == nil {
			if strings.Contains(dec, "..") || strings.ContainsRune(dec, '\\') {
				writeThemeNotFound(w)
				return
			}
		}
	}
	rest := strings.TrimPrefix(path, "/themes/")
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		writeThemeNotFound(w)
		return
	}
	kind, keyOrID, fileRel := parts[0], parts[1], parts[2]

	joined, err := archive.SafeJoinInside("/__theme__", filepath.FromSlash(fileRel))
	if err != nil {
		writeThemeNotFound(w)
		return
	}
	cleanRel := strings.TrimPrefix(filepath.ToSlash(joined), "/__theme__/")
	ext := strings.ToLower(filepath.Ext(cleanRel))
	ct := allowedThemeMIMEs[ext]
	if ct == "" {
		writeThemeNotFound(w)
		return
	}

	switch kind {
	case "builtin":
		if !validThemeIDRe.MatchString(keyOrID) {
			writeThemeNotFound(w)
			return
		}
		tfs, ok := web.BuiltinThemeFS(keyOrID)
		if !ok {
			writeThemeNotFound(w)
			return
		}
		data, err := fs.ReadFile(tfs, cleanRel)
		if err != nil {
			writeThemeNotFound(w)
			return
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	case "archive":
		sub := strings.SplitN(fileRel, "/", 2)
		if len(sub) != 2 || keyOrID == "" || !validThemeIDRe.MatchString(sub[0]) || sub[1] == "" {
			writeThemeNotFound(w)
			return
		}
		subJoined, sErr := archive.SafeJoinInside("/__theme__", filepath.FromSlash(sub[1]))
		if sErr != nil {
			writeThemeNotFound(w)
			return
		}
		subClean := strings.TrimPrefix(filepath.ToSlash(subJoined), "/__theme__/")
		subExt := strings.ToLower(filepath.Ext(subClean))
		subCT := allowedThemeMIMEs[subExt]
		if subCT == "" {
			writeThemeNotFound(w)
			return
		}
		themeDir := filepath.Join(s.cfg.ThemesDir(), "archive", keyOrID, sub[0])
		absFile, jErr := archive.SafeJoinInside(themeDir, filepath.FromSlash(subClean))
		if jErr != nil {
			writeThemeNotFound(w)
			return
		}
		fi, sErr := os.Stat(absFile)
		if sErr != nil || fi.IsDir() {
			writeThemeNotFound(w)
			return
		}
		data, rErr := os.ReadFile(absFile)
		if rErr != nil {
			writeThemeNotFound(w)
			return
		}
		w.Header().Set("Content-Type", subCT)
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	case "k":
		var userID, themeID string
		err := s.db.QueryRowContext(r.Context(),
			`SELECT user_id, theme_id FROM user_themes WHERE serve_key = ?`,
			keyOrID,
		).Scan(&userID, &themeID)
		if err != nil {
			writeThemeNotFound(w)
			return
		}
		if !validThemeIDRe.MatchString(themeID) {
			writeThemeNotFound(w)
			return
		}
		themeDir := filepath.Join(s.cfg.ThemesDir(), "user", userID, themeID)
		absFile, err := archive.SafeJoinInside(themeDir, filepath.FromSlash(cleanRel))
		if err != nil {
			writeThemeNotFound(w)
			return
		}
		fi, err := os.Stat(absFile)
		if err != nil || fi.IsDir() {
			writeThemeNotFound(w)
			return
		}
		data, err := os.ReadFile(absFile)
		if err != nil {
			writeThemeNotFound(w)
			return
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	default:
		writeThemeNotFound(w)
	}
}

func (s *Server) withThemeScope(next authedHandler) http.HandlerFunc {
	return s.withAnyScope([]string{"theme"}, next)
}

func (s *Server) withThemeUploadScope(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.isCookieAuthRequest(r) && isMutatingMethod(r.Method) {
			if err := s.verifyUploadCookieCSRF(r); err != nil {
				s.writeError(w, err)
				return
			}
		}
		body, err := readBodyBytesLimit(r, maxThemeZipBodyBytes)
		if err != nil {
			s.writeError(w, err)
			return
		}
		p, err := s.auth.AuthenticateRequestURLs(r.Context(), r, s.ExpectedRequestURLs(r), body)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if !p.HasScope("theme") {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		next(w, r, p, body)
	}
}

type validatedThemeZip struct {
	manifest themePackageManifest
	files    map[string][]byte
}

func validateThemeZipPackage(themeID string, zipBytes []byte) (*validatedThemeZip, error) {
	if !validThemeIDRe.MatchString(themeID) || len(zipBytes) == 0 {
		return nil, errInvalidTheme
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, errInvalidTheme
	}
	if len(zr.File) == 0 || len(zr.File) > maxThemeFileCount {
		return nil, errInvalidTheme
	}

	files := make(map[string][]byte, len(zr.File))
	var totalBytes int64
	for _, zf := range zr.File {
		if zf.Mode()&os.ModeSymlink != 0 {
			return nil, errInvalidTheme
		}
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			continue
		}
		rawName := strings.ReplaceAll(zf.Name, "\\", "/")
		if strings.HasPrefix(rawName, "/") || strings.Contains(rawName, "..") || strings.ContainsRune(rawName, '\x00') {
			return nil, errInvalidTheme
		}
		joined, jErr := archive.SafeJoinInside("/__pkg__", filepath.FromSlash(rawName))
		if jErr != nil {
			return nil, errInvalidTheme
		}
		cleanRel := strings.TrimPrefix(filepath.ToSlash(joined), "/__pkg__/")
		if cleanRel == "" || cleanRel == "." || strings.HasPrefix(cleanRel, "/") {
			return nil, errInvalidTheme
		}
		ext := strings.ToLower(filepath.Ext(cleanRel))
		if allowedThemeMIMEs[ext] == "" {
			return nil, errInvalidTheme
		}

		if zf.UncompressedSize64 > maxThemeTotalBytes {
			return nil, errInvalidTheme
		}
		rc, oErr := zf.Open()
		if oErr != nil {
			return nil, errInvalidTheme
		}
		rem := maxThemeTotalBytes - totalBytes
		data, rErr := io.ReadAll(io.LimitReader(rc, rem+1))
		_ = rc.Close()
		if rErr != nil {
			return nil, errInvalidTheme
		}
		totalBytes += int64(len(data))
		if totalBytes > maxThemeTotalBytes {
			return nil, errInvalidTheme
		}
		files[cleanRel] = data
	}

	tjRaw, ok := files["theme.json"]
	if !ok {
		return nil, errInvalidTheme
	}
	var man themePackageManifest
	if err := json.Unmarshal(tjRaw, &man); err != nil {
		return nil, errInvalidTheme
	}
	if man.ID != themeID || man.API != 1 || strings.TrimSpace(man.Name) == "" || strings.TrimSpace(man.Version) == "" {
		return nil, errInvalidTheme
	}
	entryJoined, err := archive.SafeJoinInside("/__pkg__", filepath.FromSlash(strings.TrimSpace(man.Entry)))
	if err != nil {
		return nil, errInvalidTheme
	}
	entryRel := strings.TrimPrefix(filepath.ToSlash(entryJoined), "/__pkg__/")
	if entryRel == "" || files[entryRel] == nil || strings.ToLower(filepath.Ext(entryRel)) != ".html" {
		return nil, errInvalidTheme
	}
	man.Entry = entryRel
	wallRel, ok := themeWallRel(man.Wall)
	if !ok || (wallRel != "" && files[wallRel] == nil) {
		return nil, errInvalidTheme
	}
	if _, ok := themeGroupByDay(man.GroupByDay); !ok {
		return nil, errInvalidTheme
	}
	return &validatedThemeZip{manifest: man, files: files}, nil
}

func (s *Server) handlePutMeTheme(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	mt, _, err := mime.ParseMediaType(strings.TrimSpace(r.Header.Get("Content-Type")))
	if err != nil || mt != "application/zip" {
		s.writeError(w, errInvalidTheme)
		return
	}
	themeID := strings.TrimSpace(r.PathValue("id"))
	pkg, err := validateThemeZipPackage(themeID, body)
	if err != nil {
		s.writeError(w, err)
		return
	}

	var keyRaw [32]byte
	if _, err := rand.Read(keyRaw[:]); err != nil {
		s.writeError(w, err)
		return
	}
	serveKey := base64.RawURLEncoding.EncodeToString(keyRaw[:])

	unlock := s.locker.Lock("theme:" + p.UserID + ":" + themeID)
	defer unlock()

	if err := os.MkdirAll(s.cfg.StagingThemesDir(), 0o755); err != nil {
		s.writeError(w, err)
		return
	}
	stageDir, err := os.MkdirTemp(s.cfg.StagingThemesDir(), "up-*")
	if err != nil {
		s.writeError(w, err)
		return
	}
	removeStage := true
	defer func() {
		if removeStage {
			_ = os.RemoveAll(stageDir)
		}
	}()
	for rel, content := range pkg.files {
		destAbs, jErr := archive.SafeJoinInside(stageDir, filepath.FromSlash(rel))
		if jErr != nil {
			s.writeError(w, errInvalidTheme)
			return
		}
		if err := os.MkdirAll(filepath.Dir(destAbs), 0o755); err != nil {
			s.writeError(w, err)
			return
		}
		if err := archive.WriteFileAtomic(destAbs, content, 0o644); err != nil {
			s.writeError(w, err)
			return
		}
	}

	userThemesRoot := filepath.Join(s.cfg.ThemesDir(), "user", p.UserID)
	if err := os.MkdirAll(userThemesRoot, 0o755); err != nil {
		s.writeError(w, err)
		return
	}
	destDir := filepath.Join(userThemesRoot, themeID)
	var backupDir string
	if _, stErr := os.Stat(destDir); stErr == nil {
		backupDir = filepath.Join(s.cfg.StagingThemesDir(), "prev-"+themeID+"-"+serveKey[:8])
		_ = os.RemoveAll(backupDir)
		if err := os.Rename(destDir, backupDir); err != nil {
			s.writeError(w, err)
			return
		}
	}
	rollbackSwap := func() {
		_ = os.RemoveAll(destDir)
		if backupDir != "" {
			_ = os.Rename(backupDir, destDir)
		}
	}
	if err := os.Rename(stageDir, destDir); err != nil {
		rollbackSwap()
		s.writeError(w, err)
		return
	}
	removeStage = false

	sanitizedTokens := storedThemeTokens(pkg.manifest.Tokens)
	tokensBytes, _ := json.Marshal(sanitizedTokens)
	nowStr := s.now().UTC().Format(time.RFC3339)

	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO user_themes (user_id, theme_id, name, version, entry, serve_key, tokens_json, updated_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, theme_id) DO UPDATE SET
			name = excluded.name,
			version = excluded.version,
			entry = excluded.entry,
			serve_key = excluded.serve_key,
			tokens_json = excluded.tokens_json,
			updated_utc = excluded.updated_utc`,
		p.UserID, themeID, pkg.manifest.Name, pkg.manifest.Version, pkg.manifest.Entry, serveKey, string(tokensBytes), nowStr,
	); err != nil {
		rollbackSwap()
		s.writeError(w, err)
		return
	}
	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		"id":      themeID,
		"name":    pkg.manifest.Name,
		"version": pkg.manifest.Version,
		"url":     "/themes/k/" + serveKey + "/" + pkg.manifest.Entry,
	})
}

func (s *Server) handleListMeThemes(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	rows, err := s.db.QueryContext(r.Context(),
		`SELECT theme_id, name, version, entry, serve_key, updated_utc
		   FROM user_themes
		  WHERE user_id = ?
		  ORDER BY theme_id ASC`,
		p.UserID,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	type themeRow struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Version    string `json:"version"`
		URL        string `json:"url"`
		UpdatedUTC string `json:"updated_utc"`
	}
	out := []themeRow{}
	for rows.Next() {
		var tr themeRow
		var entry, key string
		if rows.Scan(&tr.ID, &tr.Name, &tr.Version, &entry, &key, &tr.UpdatedUTC) == nil {
			tr.URL = "/themes/k/" + key + "/" + entry
			out = append(out, tr)
		}
	}
	type builtinRow struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Version string `json:"version"`
		URL     string `json:"url"`
	}
	builtins := make([]builtinRow, 0, len(web.BuiltinThemeIDs))
	for _, id := range web.BuiltinThemeIDs {
		if man, ok := web.BuiltinThemeManifestFor(id); ok {
			builtins = append(builtins, builtinRow{
				ID:      man.ID,
				Name:    man.Name,
				Version: man.Version,
				URL:     "/themes/builtin/" + man.ID + "/" + man.Entry,
			})
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"themes": out, "builtins": builtins})
}

func (s *Server) handleDeleteMeTheme(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	themeID := strings.TrimSpace(r.PathValue("id"))
	if !validThemeIDRe.MatchString(themeID) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	unlock := s.locker.Lock("theme:" + p.UserID + ":" + themeID)
	defer unlock()

	res, err := s.db.ExecContext(r.Context(), `DELETE FROM user_themes WHERE user_id = ? AND theme_id = ?`, p.UserID, themeID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	themeDir, jErr := archive.SafeJoinInside(filepath.Join(s.cfg.ThemesDir(), "user", p.UserID), themeID)
	if jErr == nil {
		_ = os.RemoveAll(themeDir)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) isValidArchiveDefaultTheme(ctx context.Context, archiveID, themeID string) bool {
	if _, ok := web.BuiltinThemeManifestFor(themeID); ok {
		return true
	}
	if !validThemeIDRe.MatchString(themeID) {
		return false
	}
	archThemeDir, err := archive.SafeJoinInside(filepath.Join(s.cfg.ThemesDir(), "archive", archiveID), themeID)
	if err != nil {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(archThemeDir, "theme.json"))
	if err != nil {
		return false
	}
	var man themePackageManifest
	return json.Unmarshal(raw, &man) == nil && man.ID == themeID && man.API == 1
}

func (s *Server) handleGetArchiveTheme(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}

	extractThemePref := func(raw string) string {
		if strings.TrimSpace(raw) == "" {
			return ""
		}
		var m map[string]any
		if json.Unmarshal([]byte(raw), &m) != nil {
			return ""
		}
		v, _ := m["theme"].(string)
		return strings.TrimSpace(v)
	}

	var userPrefsRaw, archPrefsRaw string
	_ = s.db.QueryRowContext(r.Context(),
		`SELECT prefs_json FROM user_preferences WHERE user_id = ? AND archive_id = ?`,
		p.UserID, acc.ArchiveID,
	).Scan(&userPrefsRaw)
	_ = s.db.QueryRowContext(r.Context(),
		`SELECT prefs_json FROM archive_preferences WHERE archive_id = ?`,
		acc.ArchiveID,
	).Scan(&archPrefsRaw)

	view := "theme"
	if strings.TrimSpace(userPrefsRaw) != "" {
		var m map[string]any
		if json.Unmarshal([]byte(userPrefsRaw), &m) == nil {
			if v, _ := m["view"].(string); v == "wall" {
				view = "wall"
			}
		}
	}
	groupByDay := false // SCHEMA §11.11: only true turns it on
	if strings.TrimSpace(userPrefsRaw) != "" {
		var m map[string]any
		if json.Unmarshal([]byte(userPrefsRaw), &m) == nil {
			groupByDay, _ = m["group_by_day"].(bool)
		}
	}
	modePref := "system"
	if strings.TrimSpace(userPrefsRaw) != "" {
		var m map[string]any
		if json.Unmarshal([]byte(userPrefsRaw), &m) == nil {
			if v, _ := m["mode"].(string); v == "light" || v == "dark" {
				modePref = v
			}
		}
	}
	// withTokens adds the checked base set, the set for each mode offered,
	// and the person's mode setting (SCHEMA §11.2, "Choosing a theme").
	var palette web.Palette
	paletteSource := ""
	if strings.TrimSpace(userPrefsRaw) != "" {
		var m map[string]any
		if json.Unmarshal([]byte(userPrefsRaw), &m) == nil {
			if id, _ := m["palette"].(string); id != "" {
				palette, paletteSource, _ = s.resolvePalette(p.UserID, strings.TrimSpace(id))
			}
		}
	}
	withTokens := func(res map[string]any, raw map[string]any) map[string]any {
		res["palette"] = nil
		if paletteSource != "" {
			raw = layerPalette(raw, palette.Tokens)
			res["palette"] = map[string]any{"id": palette.ID, "name": palette.Name, "source": paletteSource}
		}
		base, modes := themeTokenSets(raw)
		res["tokens"] = base
		res["modes"] = modes
		res["mode_pref"] = modePref
		res["view"] = view
		if _, ok := res["wall"]; !ok {
			res["wall"] = map[string]any{"url": builtinWallURL, "source": "builtin"}
		}
		// Which pages honour group by day (SCHEMA §11.11): the theme's when
		// it says so, and the wall's: always the built-in one, else the theme's.
		themeGBD, _ := res["group_by_day_pages"].(bool)
		wallGBD := themeGBD
		if wm, _ := res["wall"].(map[string]any); wm["source"] == "builtin" {
			wallGBD = true
		}
		res["group_by_day"] = groupByDay
		res["group_by_day_pages"] = map[string]any{"theme": themeGBD, "wall": wallGBD}
		return res
	}
	// ownWall is the wall entry for a theme that names its own wall file.
	ownWall := func(res map[string]any, base, rel string) map[string]any {
		if rel != "" {
			res["wall"] = map[string]any{"url": base + rel, "source": "theme"}
		}
		return res
	}

	resolvePersonal := func(id string) (map[string]any, bool) {
		if !validThemeIDRe.MatchString(id) {
			return nil, false
		}
		var entry, key, tokensRaw string
		if err := s.db.QueryRowContext(r.Context(),
			`SELECT entry, serve_key, tokens_json FROM user_themes WHERE user_id = ? AND theme_id = ?`,
			p.UserID, id,
		).Scan(&entry, &key, &tokensRaw); err != nil {
			return nil, false
		}
		var tk map[string]any
		_ = json.Unmarshal([]byte(tokensRaw), &tk)
		wall := ""
		gbd := false
		if dir, err := archive.SafeJoinInside(filepath.Join(s.cfg.ThemesDir(), "user", p.UserID), id); err == nil {
			wall = themeWallOnDisk(dir)
			gbd = themeGroupByDayOnDisk(dir)
		}
		return withTokens(ownWall(map[string]any{
			"id":                 id,
			"source":             "personal",
			"url":                "/themes/k/" + key + "/" + entry,
			"group_by_day_pages": gbd,
		}, "/themes/k/"+key+"/", wall), tk), true
	}

	resolveFamily := func(id string) (map[string]any, bool) {
		if !validThemeIDRe.MatchString(id) {
			return nil, false
		}
		archThemeDir, err := archive.SafeJoinInside(filepath.Join(s.cfg.ThemesDir(), "archive", acc.ArchiveID), id)
		if err != nil {
			return nil, false
		}
		raw, err := os.ReadFile(filepath.Join(archThemeDir, "theme.json"))
		if err != nil {
			return nil, false
		}
		var man themePackageManifest
		if json.Unmarshal(raw, &man) != nil || man.ID != id || man.API != 1 || man.Entry == "" {
			return nil, false
		}
		gbd, _ := themeGroupByDay(man.GroupByDay)
		return withTokens(ownWall(map[string]any{
			"id":                 id,
			"source":             "family",
			"url":                "/themes/archive/" + acc.ArchiveID + "/" + id + "/" + man.Entry,
			"group_by_day_pages": gbd,
		}, "/themes/archive/"+acc.ArchiveID+"/"+id+"/", themeWallOnDisk(archThemeDir)), man.Tokens), true
	}

	resolveBuiltin := func(id string) (map[string]any, bool) {
		man, ok := web.BuiltinThemeManifestFor(id)
		if !ok {
			return nil, false
		}
		return withTokens(map[string]any{
			"id":                 man.ID,
			"source":             "builtin",
			"url":                "/themes/builtin/" + man.ID + "/" + man.Entry,
			"group_by_day_pages": man.GroupByDay,
		}, man.Tokens), true
	}

	// 1. Caller's personal choice (personal -> family -> builtin)
	if prefID := extractThemePref(userPrefsRaw); prefID != "" {
		if res, ok := resolvePersonal(prefID); ok {
			s.writeJSON(w, http.StatusOK, res)
			return
		}
		if res, ok := resolveFamily(prefID); ok {
			s.writeJSON(w, http.StatusOK, res)
			return
		}
		if res, ok := resolveBuiltin(prefID); ok {
			s.writeJSON(w, http.StatusOK, res)
			return
		}
	}

	// 2. Archive admin default (family -> builtin)
	if archID := extractThemePref(archPrefsRaw); archID != "" {
		if res, ok := resolveFamily(archID); ok {
			s.writeJSON(w, http.StatusOK, res)
			return
		}
		if res, ok := resolveBuiltin(archID); ok {
			s.writeJSON(w, http.StatusOK, res)
			return
		}
	}

	// 3. Built-in plain fallback
	plainRes, _ := resolveBuiltin("plain")
	s.writeJSON(w, http.StatusOK, plainRes)
}

// themeColorKeys are the tokens that differ between light and dark.
var themeColorKeys = []string{"color.bg", "color.surface", "color.text", "color.muted", "color.accent", "color.on_accent", "color.danger"}

func otherThemeMode(m string) string {
	if m == "dark" {
		return "light"
	}
	return "dark"
}

func plainTokensFor(mode string) map[string]any {
	if mode == "dark" {
		return web.PlainDarkTokens()
	}
	return web.PlainDefaultTokens()
}

// sanitizeThemeTokens returns the theme's checked base set (SCHEMA §11.2).
func sanitizeThemeTokens(raw map[string]any) map[string]any {
	base, _ := themeTokenSets(raw)
	return base
}

// themeTokenSets returns the checked base set and a checked full set for
// each mode the theme offers (SCHEMA §11.2, "Light and dark"). The other
// mode's set takes only colours from the nested object; fonts, radius and
// space are shared, and any colour left out or failing the contrast guard
// comes from plain's set for that mode.
func themeTokenSets(raw map[string]any) (base map[string]any, modes map[string]map[string]any) {
	mode := "light"
	if m, ok := raw["mode"].(string); ok && m == "dark" {
		mode = "dark"
	}
	base = sanitizeTokensOver(raw, plainTokensFor(mode))
	base["mode"] = mode
	modes = map[string]map[string]any{mode: base}
	other := otherThemeMode(mode)
	if nested, ok := raw[other].(map[string]any); ok {
		merged := map[string]any{}
		for _, k := range []string{"font.body", "font.heading", "radius", "space"} {
			if v, ok := base[k]; ok {
				merged[k] = v
			}
		}
		for _, k := range themeColorKeys {
			if v, ok := nested[k]; ok {
				merged[k] = v
			}
		}
		set := sanitizeTokensOver(merged, plainTokensFor(other))
		set["mode"] = other
		modes[other] = set
	}
	return base, modes
}

// storedThemeTokens is what user_themes.tokens_json keeps: the checked base
// set plus the checked colours of the other mode, if the theme has one.
func storedThemeTokens(raw map[string]any) map[string]any {
	base, modes := themeTokenSets(raw)
	out := maps.Clone(base)
	other := otherThemeMode(base["mode"].(string))
	if set, ok := modes[other]; ok {
		colours := map[string]any{}
		for _, k := range themeColorKeys {
			colours[k] = set[k]
		}
		out[other] = colours
	}
	return out
}

// sanitizeTokensOver merges raw tokens over def and enforces a >= 4.5:1
// WCAG contrast ratio on (text, bg), (text, surface), (muted, bg), (muted,
// surface), (on_accent, accent) and (danger, surface), falling back both colors of any failing pair to def.
func sanitizeTokensOver(raw map[string]any, def map[string]any) map[string]any {
	out := make(map[string]any, len(def))
	for k, v := range def {
		out[k] = v
	}
	if raw == nil {
		return out
	}

	for _, ck := range themeColorKeys {
		if sv, ok := raw[ck].(string); ok {
			trimmed := strings.TrimSpace(sv)
			if _, valid := parseCSSColor(trimmed); valid {
				out[ck] = trimmed
			}
		}
	}
	for _, fk := range []string{"font.body", "font.heading"} {
		if sv, ok := raw[fk].(string); ok && strings.TrimSpace(sv) != "" {
			out[fk] = strings.TrimSpace(sv)
		}
	}
	if rv, ok := numericToken(raw["radius"]); ok && rv >= 0 && rv <= 24 {
		out["radius"] = rv
	}
	if sv, ok := numericToken(raw["space"]); ok && sv >= 4 && sv <= 16 {
		out["space"] = sv
	}

	pairs := [][2]string{
		{"color.text", "color.bg"},
		{"color.text", "color.surface"},
		{"color.muted", "color.bg"},
		{"color.muted", "color.surface"},
		{"color.on_accent", "color.accent"},
		{"color.danger", "color.surface"},
	}
	for pass := 0; pass < 2; pass++ {
		changed := false
		for _, pair := range pairs {
			fg, _ := out[pair[0]].(string)
			bg, _ := out[pair[1]].(string)
			if contrastRatio(fg, bg) < 4.5 {
				out[pair[0]] = def[pair[0]]
				out[pair[1]] = def[pair[1]]
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return out
}

func numericToken(v any) (float64, bool) {
	switch tv := v.(type) {
	case float64:
		return tv, !math.IsNaN(tv) && !math.IsInf(tv, 0)
	case int:
		return float64(tv), true
	case json.Number:
		f, err := tv.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func contrastRatio(fgStr, bgStr string) float64 {
	fg, ok1 := parseCSSColor(fgStr)
	bg, ok2 := parseCSSColor(bgStr)
	if !ok1 || !ok2 {
		return 0
	}
	l1 := relLuminance(fg)
	l2 := relLuminance(bg)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func relLuminance(rgb [3]float64) float64 {
	lin := func(c float64) float64 {
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(rgb[0]) + 0.7152*lin(rgb[1]) + 0.0722*lin(rgb[2])
}

func parseCSSColor(s string) ([3]float64, bool) {
	var rgb [3]float64
	s = strings.TrimSpace(strings.ToLower(s))
	if strings.HasPrefix(s, "#") {
		h := s[1:]
		switch len(h) {
		case 3:
			for i := 0; i < 3; i++ {
				v, err := strconv.ParseUint(h[i:i+1]+h[i:i+1], 16, 8)
				if err != nil {
					return rgb, false
				}
				rgb[i] = float64(v) / 255.0
			}
			return rgb, true
		case 6:
			for i := 0; i < 3; i++ {
				v, err := strconv.ParseUint(h[i*2:i*2+2], 16, 8)
				if err != nil {
					return rgb, false
				}
				rgb[i] = float64(v) / 255.0
			}
			return rgb, true
		default:
			return rgb, false
		}
	}
	if strings.HasPrefix(s, "rgb(") && strings.HasSuffix(s, ")") {
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(s, "rgb("), ")"), ",")
		if len(parts) != 3 {
			return rgb, false
		}
		for i := 0; i < 3; i++ {
			n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
			if err != nil || n < 0 || n > 255 {
				return rgb, false
			}
			rgb[i] = float64(n) / 255.0
		}
		return rgb, true
	}
	return rgb, false
}
