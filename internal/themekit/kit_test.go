package themekit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const plainTheme = "../web/themes/plain"

func findChrome(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("TIMESTAMP_TEST_CHROME"); p != "" {
		return p
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	t.Skip("no Chrome or Chromium on PATH; set TIMESTAMP_TEST_CHROME to run the browser check")
	return ""
}

func TestPlainThemePassesThePackageCheck(t *testing.T) {
	problems, _ := CheckPackage(plainTheme)
	if len(problems) > 0 {
		t.Fatalf("plain theme package problems: %v", problems)
	}
}

func TestPackageCheckRejectsABadManifest(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "theme.json"), []byte(`{"id":"Bad Id!","api":2}`), 0o644)
	os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<!doctype html>`), 0o644)
	os.WriteFile(filepath.Join(dir, "run.sh"), []byte(`echo`), 0o644)
	problems, _ := CheckPackage(dir)
	if len(problems) == 0 {
		t.Fatal("a bad id, api 2 and a .sh file passed the package check")
	}
}

func TestKitDatasetsStartAndServeTheViewRoutes(t *testing.T) {
	for _, ds := range Datasets {
		t.Run(ds, func(t *testing.T) {
			in, err := Start(context.Background(), "127.0.0.1:0", ds)
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			code, body, err := in.do("GET", "/api/v1/archives/family/view/entries?limit=200", nil)
			if err != nil || code != 200 {
				t.Fatalf("view entries: %d %v %v", code, body, err)
			}
			n := len(body["entries"].([]any))
			if ds == "empty" && n != 0 {
				t.Fatalf("empty dataset has %d entries", n)
			}
			if ds != "empty" && n == 0 {
				t.Fatalf("%s dataset has no entries", ds)
			}
		})
	}
}

// The plain theme is the reference: it must load cleanly on every dataset,
// and a broken copy of it must be caught.
func TestThemeCheckInChrome(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	chrome := findChrome(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	t.Run("plain passes", func(t *testing.T) {
		res, err := CheckTheme(ctx, plainTheme, CheckOptions{Datasets: []string{"family", "odd"}, OutDir: t.TempDir(), Chrome: chrome})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res {
			if len(r.Problems) > 0 || r.ThemeCalls == 0 {
				t.Errorf("%s: calls=%d problems=%v", r.Dataset, r.ThemeCalls, r.Problems)
			}
		}
	})

	t.Run("broken copy fails", func(t *testing.T) {
		dir := t.TempDir()
		for _, f := range []string{"theme.json", "index.html", "style.css", "app.js"} {
			b, err := os.ReadFile(filepath.Join(plainTheme, f))
			if err != nil {
				t.Fatal(err)
			}
			if f == "theme.json" {
				b = []byte(strings.Replace(string(b), `"id": "plain"`, `"id": "broken"`, 1))
			}
			if f == "app.js" {
				b = append(b, []byte(`
;window.parent.postMessage({v:1,id:9001,op:"explode",args:{}},"*");
fetch("https://example.com/x").catch(function(){});
setTimeout(function(){ notDefinedAnywhere(); }, 200);
`)...)
			}
			os.WriteFile(filepath.Join(dir, f), b, 0o644)
		}
		res, err := CheckTheme(ctx, dir, CheckOptions{Datasets: []string{"one"}, OutDir: t.TempDir(), Chrome: chrome})
		if err != nil {
			t.Fatal(err)
		}
		all := strings.Join(res[0].Problems, "\n")
		for _, want := range []string{"unknown_op", "Content Security Policy", "notDefinedAnywhere"} {
			if !strings.Contains(all, want) {
				t.Errorf("check missed %q; got:\n%s", want, all)
			}
		}
	})
}

func TestPaletteCheck(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"id":"sepia","name":"","tokens":"red"}`), 0o644)
	if problems, _ := Validate(bad); len(problems) < 3 {
		t.Errorf("a built-in id, no name and non-object tokens gave only %v", problems)
	}
	ok := filepath.Join(dir, "ok.json")
	os.WriteFile(ok, []byte(`{"id":"ocean","name":"Ocean","tokens":{"color.bg":"#ffffff","dark":{"color.bg":"#0b1d26","color.muted":"#333333"}}}`), 0o644)
	problems, warnings := Validate(ok)
	if len(problems) > 0 {
		t.Fatalf("valid palette: %v", problems)
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "color.muted") {
		t.Errorf("unreadable dark muted colour gave no warning: %v", warnings)
	}
}
