package api

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/web"
)

func TestDefaultBuiltinThemesServedAndSelectable(t *testing.T) {
	wantIDs := []string{"plain", "nightglass", "festival", "chamber", "heirloom"}
	if !reflect.DeepEqual(web.BuiltinThemeIDs, wantIDs) {
		t.Fatalf("web.BuiltinThemeIDs = %v, want %v", web.BuiltinThemeIDs, wantIDs)
	}

	e := invP2UpSetup(t)
	const tag = "[default-themes]"
	plainModes := themeModes(t, invP3JSON(t, tag, "plain", e.get(e.r.tok, "/api/v1/archives/family/theme")))

	// Fallback with no preference or archive default remains plain.
	if m := invP3JSON(t, tag, "initial default", e.get(e.r.tok, "/api/v1/archives/family/theme")); m["id"] != "plain" || m["source"] != "builtin" {
		t.Fatalf("initial effective theme = %v, want builtin plain", m)
	}

	// Non-bundled themes remain 404 under /themes/builtin/.
	for _, id := range []string{"chronicle", "darkroom"} {
		res := e.get("", "/themes/builtin/"+id+"/index.html")
		if res.code != 404 {
			t.Errorf("GET /themes/builtin/%s/index.html -> %s, want 404", id, res)
		}
		if r := e.putJSON(e.r.tok, "/api/v1/archives/family/display-defaults", map[string]any{"theme": id}); r.code != 400 || !invPrivExactError(string(r.body), "unknown theme") {
			t.Errorf("display-defaults non-bundled %s -> %s, want 400 unknown theme", id, r)
		}
	}

	// GET /api/v1/me/themes keeps personal "themes" empty and lists "builtins".
	meRes := invP3JSON(t, tag, "me themes", e.get(e.r.tok, "/api/v1/me/themes"))
	personal, ok := meRes["themes"].([]any)
	if !ok || len(personal) != 0 {
		t.Fatalf("GET /api/v1/me/themes themes = %#v, want empty slice", meRes["themes"])
	}
	builtinsRaw, ok := meRes["builtins"].([]any)
	if !ok || len(builtinsRaw) != len(wantIDs) {
		t.Fatalf("GET /api/v1/me/themes builtins = %#v, want %d items", meRes["builtins"], len(wantIDs))
	}
	for i, want := range wantIDs {
		item, ok := builtinsRaw[i].(map[string]any)
		if !ok {
			t.Fatalf("builtins[%d] = %#v, want object", i, builtinsRaw[i])
		}
		wantURL := "/themes/builtin/" + want + "/index.html"
		if item["id"] != want || item["url"] != wantURL || item["name"] == "" || item["version"] == "" {
			t.Errorf("builtins[%d] = %v, want id=%s url=%s with name and version", i, item, want, wantURL)
		}
	}

	// Each newly bundled default theme is served under the sandbox and selectable
	// both as a personal preference and as an archive default.
	wantModes := map[string]string{
		"nightglass": "dark",
		"festival":   "light,dark",
		"chamber":    "light,dark",
		"heirloom":   "light,dark",
	}
	for _, id := range []string{"nightglass", "festival", "chamber", "heirloom"} {
		for _, file := range []string{"theme.json", "index.html", "style.css", "app.js"} {
			res := e.get("", "/themes/builtin/"+id+"/"+file)
			if res.code != 200 {
				t.Errorf("GET /themes/builtin/%s/%s -> %s, want 200", id, file, res)
				continue
			}
			invP3CheckSandbox(t, tag, id+"/"+file, res)
		}

		// Member selects via personal preference.
		if r := e.putJSON(e.alex, "/api/v1/archives/family/preferences", map[string]any{"theme": id}); r.code >= 300 {
			t.Fatalf("alex selects %s -> %s", id, r)
		}
		am := invP3JSON(t, tag, "alex "+id, e.get(e.alex, "/api/v1/archives/family/theme"))
		wantURL := "/themes/builtin/" + id + "/index.html"
		if am["id"] != id || am["source"] != "builtin" || am["url"] != wantURL {
			t.Errorf("alex effective %s = %v, want builtin at %s", id, am, wantURL)
		}
		modes := themeModes(t, am)
		if modeNames(modes) != wantModes[id] {
			t.Errorf("%s offers modes %q, want %q", id, modeNames(modes), wantModes[id])
		}
		for _, mode := range []string{"light", "dark"} {
			set := modes[mode]
			if set == nil {
				continue
			}
			if set["color.accent"] == plainModes[mode]["color.accent"] {
				t.Errorf("%s %s mode accent %v fell back to plain's accent", id, mode, set["color.accent"])
			}
			for _, pair := range [][2]string{
				{"color.text", "color.bg"},
				{"color.text", "color.surface"},
				{"color.muted", "color.bg"},
				{"color.muted", "color.surface"},
				{"color.on_accent", "color.accent"},
				{"color.danger", "color.surface"},
			} {
				fg, _ := set[pair[0]].(string)
				bg, _ := set[pair[1]].(string)
				if r := contrastRatio(fg, bg); r < 4.5 {
					t.Errorf("%s %s: %s %s on %s %s = %.2f:1, want >= 4.5", id, mode, pair[0], fg, pair[1], bg, r)
				}
			}
		}

		// Admin sets via archive display-defaults.
		if r := e.putJSON(e.r.tok, "/api/v1/archives/family/display-defaults", map[string]any{"theme": id}); r.code >= 300 {
			t.Fatalf("admin sets display-defaults %s -> %s", id, r)
		}
		sm := invP3JSON(t, tag, "admin "+id, e.get(e.r.tok, "/api/v1/archives/family/theme"))
		if sm["id"] != id || sm["source"] != "builtin" || sm["url"] != wantURL {
			t.Errorf("admin effective %s = %v, want builtin at %s", id, sm, wantURL)
		}
	}
}

func TestAllRepoThemesZipValidates(t *testing.T) {
	wantThemes := []string{"chamber", "chronicle", "darkroom", "festival", "heirloom", "nightglass"}
	themesRoot := filepath.Join("..", "..", "themes")
	for _, id := range wantThemes {
		themeDir := filepath.Join(themesRoot, id)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		fileCount := 0
		err := filepath.WalkDir(themeDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(themeDir, path)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			w, err := zw.Create(filepath.ToSlash(rel))
			if err != nil {
				return err
			}
			if _, err := w.Write(data); err != nil {
				return err
			}
			fileCount++
			return nil
		})
		if err != nil {
			t.Fatalf("zip theme %s: %v", id, err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip %s: %v", id, err)
		}
		if fileCount == 0 {
			t.Fatalf("theme %s had no files", id)
		}
		pkg, err := validateThemeZipPackage(id, buf.Bytes())
		if err != nil {
			t.Errorf("validateThemeZipPackage(%q): %v", id, err)
			continue
		}
		if pkg.manifest.ID != id || pkg.manifest.API != 1 || pkg.manifest.Name == "" || pkg.manifest.Version == "" {
			t.Errorf("theme %s invalid manifest: %+v", id, pkg.manifest)
		}
	}
}
