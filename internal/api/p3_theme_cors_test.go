package api

// Theme files reach a frame with an opaque origin (SCHEMA §11.2, "The
// sandbox"). Module scripts and @font-face fetches are CORS requests, so
// every /themes/ response carries Access-Control-Allow-Origin: * and never
// Allow-Credentials. Nothing outside /themes/ gets the header.
// (docs/THEME_API_PROPOSALS.md findings 1 and 2.)

import (
	"os"
	"path/filepath"
	"testing"
)

func checkThemeCORS(t *testing.T, what string, res invP2UpResp) {
	t.Helper()
	if got := res.hdr.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("%s -> %d: Access-Control-Allow-Origin = %q, want *", what, res.code, got)
	}
	if got := res.hdr.Get("Access-Control-Allow-Credentials"); got != "" {
		t.Errorf("%s: Access-Control-Allow-Credentials = %q, want none", what, got)
	}
	invP3CheckSandbox(t, "[cors]", what, res)
}

func TestThemeFilesAllowOpaqueOriginFetches(t *testing.T) {
	e := invP2UpSetup(t)

	files := invP3ThemeFiles("corsy", nil)
	files["mod.js"] = "export const x = 1;"
	files["fonts/f.woff2"] = "wOF2-not-really"
	up := e.uploadTheme(e.r.tok, "corsy", invP3Zip(t, files))
	if up.code != 200 {
		t.Fatalf("upload: %s", up)
	}
	url, _ := invP3JSON(t, "[cors]", "upload", up)["url"].(string)
	base := url[:len(url)-len("index.html")]

	archDir := filepath.Join(e.r.srv.cfg.ThemesDir(), "archive", e.r.archID, "famtheme")
	if err := os.MkdirAll(archDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archDir, "app.js"), []byte("export {}"), 0o644); err != nil {
		t.Fatal(err)
	}

	type probe struct {
		method, path string
		code         int
	}
	probes := []probe{
		{"GET", "/themes/builtin/plain/index.html", 200},
		{"GET", "/themes/builtin/plain/theme.json", 200},
		{"HEAD", "/themes/builtin/plain/index.html", 200},
		{"GET", "/themes/builtin/plain/missing.js", 404},
		{"GET", "/themes/builtin/nope/index.html", 404},
		{"GET", base + "index.html", 200},
		{"GET", base + "mod.js", 200},
		{"GET", base + "fonts/f.woff2", 200},
		{"GET", base + "missing.woff2", 404},
		{"GET", "/themes/k/not-a-key/index.html", 404},
		{"GET", "/themes/archive/" + e.r.archID + "/famtheme/app.js", 200},
		{"GET", "/themes/builtin/plain/%2e%2e/%2e%2e/x.js", 404},
		{"POST", "/themes/builtin/plain/index.html", 404},
		{"GET", "/themes/builtin/plain/run.sh", 404},
	}
	checked := 0
	for _, p := range probes {
		res := e.send(p.method, p.path, "", map[string]string{"Origin": "null"}, nil)
		what := p.method + " " + p.path
		if res.code != p.code {
			t.Errorf("%s -> %s, want %d", what, res, p.code)
		}
		checkThemeCORS(t, what, res)
		checked++
	}
	if checked != len(probes) || checked < 14 {
		t.Fatalf("checked %d responses, want all %d", checked, len(probes))
	}

	// Scoped to /themes/: the shell, its assets and the API don't get it.
	for _, path := range []string{"/", "/shell/shell.js", "/api/v1/archives"} {
		res := e.send("GET", path, e.r.tok, map[string]string{"Origin": "null"}, nil)
		if got := res.hdr.Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("GET %s: Access-Control-Allow-Origin = %q, want none outside /themes/", path, got)
		}
	}
}
