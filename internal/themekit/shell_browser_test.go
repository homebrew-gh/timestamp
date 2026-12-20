package themekit

// Browser tests for the shell and the kit, from building the Nightglass theme
// (docs/THEME_API_PROPOSALS.md findings 1, 2, 15, 17, 18, 19 and 20).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// writeTheme writes a small theme folder: files maps a path to its content.
func writeTheme(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// systemFont finds a real font file to bundle, so a load that fails can only
// be the server's fault, not a bad file.
func systemFont(t *testing.T) (ext string, data []byte) {
	t.Helper()
	var found string
	for _, root := range []string{"/usr/share/fonts", "/System/Library/Fonts", "/Library/Fonts", `C:\Windows\Fonts`} {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if found != "" || err != nil || d.IsDir() {
				return nil
			}
			if e := strings.ToLower(filepath.Ext(p)); e == ".ttf" || e == ".otf" || e == ".woff2" {
				found = p
			}
			return nil
		})
	}
	if found == "" {
		return "", nil
	}
	b, err := os.ReadFile(found)
	if err != nil {
		return "", nil
	}
	return strings.ToLower(filepath.Ext(found)), b
}

const callShell = `parent.postMessage({v: 1, id: 1, op: "session", args: {}}, "*");`

// Findings 1 and 2: a theme may load its script as an ES module and bundle
// its own font. Both are CORS fetches from the frame's opaque origin.
func TestThemeCheckLoadsModulesAndBundledFonts(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	chrome := findChrome(t)
	ext, font := systemFont(t)
	files := map[string]string{
		"theme.json": `{"id": "modfont", "name": "Modules and fonts", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><link rel="stylesheet" href="style.css"><p>hi</p><script type="module" src="app.js"></script>`,
		"lib.js":     `export function start() { ` + callShell + ` }`,
		"style.css":  `body { font-family: system-ui; }`,
	}
	if font == nil {
		t.Log("no font file on this machine: checking modules only")
		files["app.js"] = `import { start } from "./lib.js"; start();`
	} else {
		files["fonts/test"+ext] = string(font)
		files["style.css"] = `@font-face { font-family: "Bundled"; src: url(fonts/test` + ext + `); } body { font-family: "Bundled", system-ui; }`
		// Call the shell only once the font has loaded: a blocked font means
		// the theme never calls, which the check reports.
		files["app.js"] = `import { start } from "./lib.js";
document.fonts.load('16px "Bundled"').then((faces) => { if (faces.length > 0) start(); else console.error("bundled font did not load"); });`
	}
	dir := writeTheme(t, files)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	res, err := CheckTheme(ctx, dir, CheckOptions{Datasets: []string{"one"}, OutDir: t.TempDir(), Chrome: chrome})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("got %d results, want 1", len(res))
	}
	if res[0].ThemeCalls == 0 || len(res[0].Problems) > 0 {
		t.Errorf("module/font theme: calls=%d problems:\n%s", res[0].ThemeCalls, strings.Join(res[0].Problems, "\n"))
	}
}

// Finding 17: a blocked data: URL must not flood the report.
func TestThemeCheckCutsLongMessages(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	chrome := findChrome(t)
	long := strings.Repeat("A", 20000)
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "longmsg", "name": "Long messages", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><link rel="stylesheet" href="style.css"><p>hi</p><script src="app.js"></script>`,
		"style.css":  `@font-face { font-family: "Inline"; src: url(data:font/woff2;base64,` + long + `); } body { font-family: "Inline", system-ui; }`,
		"app.js":     callShell + ` document.fonts.load('16px "Inline"'); console.error("x".repeat(5000));`,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	res, err := CheckTheme(ctx, dir, CheckOptions{Datasets: []string{"one"}, OutDir: t.TempDir(), Chrome: chrome})
	if err != nil {
		t.Fatal(err)
	}
	ps := res[0].Problems
	if len(ps) < 2 {
		t.Fatalf("want the blocked font and the long console error reported, got %v", ps)
	}
	for _, p := range ps {
		if len(p) > maxProblemLen+80 { // room for the " (file:line)" suffix
			t.Errorf("problem is %d characters, want at most about %d: %.120s...", len(p), maxProblemLen, p)
		}
	}
}

// shellPage starts a kit instance with folder installed, opens the shell in
// Chrome at w×h and signs in. It returns the browser context and the
// console errors seen so far (read through the function).
func shellPage(t *testing.T, folder, dataset string, w, h int64, before func(in *Instance)) (context.Context, func() []string) {
	t.Helper()
	return shellPageWith(t, folder, dataset, w, h, before)
}

// shellPageWith is shellPage with extra browser options (fake camera and
// microphone, for the Record screen).
func shellPageWith(t *testing.T, folder, dataset string, w, h int64, before func(in *Instance), extra ...chromedp.ExecAllocatorOption) (context.Context, func() []string) {
	t.Helper()
	chrome := findChrome(t)
	in, err := Start(context.Background(), "127.0.0.1:0", dataset)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(in.Close)
	if folder != "" {
		if err := in.Install(folder); err != nil {
			t.Fatal(err)
		}
	}
	if before != nil {
		before(in)
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WindowSize(int(w), int(h)), chromedp.ExecPath(chrome))
	if os.Geteuid() == 0 {
		opts = append(opts, chromedp.NoSandbox)
	}
	opts = append(opts, extra...)
	actx, cancelA := chromedp.NewExecAllocator(context.Background(), opts...)
	t.Cleanup(cancelA)
	bctx, cancelB := chromedp.NewContext(actx)
	t.Cleanup(cancelB)
	bctx, cancelT := context.WithTimeout(bctx, 2*time.Minute)
	t.Cleanup(cancelT)

	var mu sync.Mutex
	var errs []string
	msgs := chromedp.Console(bctx)
	go func() {
		for m, err := range msgs {
			if err != nil {
				return
			}
			if m.Type == chromedp.ConsoleError || m.Type == chromedp.ConsoleException {
				mu.Lock()
				errs = append(errs, m.Text+" @ "+m.URL)
				mu.Unlock()
			}
		}
	}()
	if err := chromedp.Do(bctx,
		chromedp.EmulateViewport(w, h),
		chromedp.Navigate(in.URL+"/"),
		chromedp.WaitVisible(chromedp.ID("login-ident")),
		chromedp.SendKeys(chromedp.ID("login-ident"), DemoUser),
		chromedp.SendKeys(chromedp.ID("login-pass"), DemoPassword),
		chromedp.Click(chromedp.CSS(`#login-form button[type="submit"]`)),
		chromedp.WaitVisible(chromedp.ID("theme-frame")),
		chromedp.Sleep(1500*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	return bctx, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), errs...)
	}
}

func evalT[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	v, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr))
	if err != nil {
		t.Fatalf("%s: %v", expr, err)
	}
	return v
}

const visibleJS = `(function (id) { const el = document.getElementById(id); if (!el) return false; const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(el).visibility !== "hidden"; })`

// Finding 15: on a phone the top bar is one row, and its controls are behind
// a menu button. On a desktop the bar stays slim: primary controls stay inline
// and secondary controls open in a floating popover from the menu button.
func TestShellTopBarOnPhoneAndDesktop(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	controls := []string{"archive-select", "fallback-reader-link", "mode-select", "btn-shell-settings", "btn-agent-keys", "btn-logout"}
	menuControls := []string{"fallback-reader-link", "mode-select", "btn-shell-settings", "btn-agent-keys", "btn-logout"}

	t.Run("phone", func(t *testing.T) {
		ctx, _ := shellPage(t, plainTheme, "family", 360, 740, nil)
		if h := evalT[float64](t, ctx, `document.querySelector(".topbar").getBoundingClientRect().height`); h > 64 {
			t.Errorf("top bar is %.0f px tall at 360 px wide, want one row (at most 64 px)", h)
		}
		if fh := evalT[float64](t, ctx, `document.getElementById("theme-frame").getBoundingClientRect().height`); fh < 740-64 {
			t.Errorf("theme frame is %.0f px tall, want at least %d", fh, 740-64)
		}
		if !evalT[bool](t, ctx, visibleJS+`("btn-menu")`) {
			t.Fatal("no visible menu button on a phone")
		}
		for _, id := range controls {
			if evalT[bool](t, ctx, visibleJS+`("`+id+`")`) {
				t.Errorf("%s shows in the closed top bar on a phone", id)
			}
		}
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-menu")), chromedp.Sleep(200*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if got := evalT[string](t, ctx, `document.getElementById("btn-menu").getAttribute("aria-expanded")`); got != "true" {
			t.Errorf("menu button aria-expanded = %q after opening, want true", got)
		}
		for _, id := range controls {
			if !evalT[bool](t, ctx, visibleJS+`("`+id+`")`) {
				t.Errorf("%s is not reachable from the open menu", id)
			}
		}
		// The open menu lies over the theme; it doesn't shrink it.
		if fh := evalT[float64](t, ctx, `document.getElementById("theme-frame").getBoundingClientRect().height`); fh < 740-64 {
			t.Errorf("opening the menu shrank the theme frame to %.0f px", fh)
		}
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-menu")), chromedp.Sleep(200*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if evalT[bool](t, ctx, visibleJS+`("btn-logout")`) {
			t.Error("the menu didn't close on a second press")
		}
	})

	t.Run("desktop", func(t *testing.T) {
		ctx, _ := shellPage(t, plainTheme, "family", 1280, 800, nil)
		if h := evalT[float64](t, ctx, `document.querySelector(".topbar").getBoundingClientRect().height`); h > 52 {
			t.Errorf("desktop top bar is %.0f px tall, want a slim row (at most 52 px)", h)
		}
		for _, id := range []string{"archive-select", "btn-wall", "btn-menu"} {
			if !evalT[bool](t, ctx, visibleJS+`("`+id+`")`) {
				t.Errorf("%s is hidden on a desktop", id)
			}
		}
		for _, id := range menuControls {
			if evalT[bool](t, ctx, visibleJS+`("`+id+`")`) {
				t.Errorf("%s shows in the closed desktop top bar", id)
			}
		}
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-menu")), chromedp.Sleep(200*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		for _, id := range menuControls {
			if !evalT[bool](t, ctx, visibleJS+`("`+id+`")`) {
				t.Errorf("%s is not reachable from the open desktop menu", id)
			}
		}
		// Opening the popover floats over the theme without shrinking it.
		if fh := evalT[float64](t, ctx, `document.getElementById("theme-frame").getBoundingClientRect().height`); fh < 800-52 {
			t.Errorf("opening the desktop menu shrank the theme frame to %.0f px", fh)
		}
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-menu")), chromedp.Sleep(200*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if evalT[bool](t, ctx, visibleJS+`("btn-logout")`) {
			t.Error("the desktop menu didn't close on a second press")
		}
	})
}

// Finding 19: the mode menu shows what is on screen. A dark-only theme with a
// saved "light" setting (left from a palette that offered light) shows Dark,
// and the modes the theme doesn't offer can't be picked.
func TestShellModeMenuMatchesTheModeShown(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "darkonly", "name": "Dark only", "version": "1.0.0", "api": 1, "entry": "index.html", "tokens": {"mode": "dark", "color.bg": "#000000", "color.surface": "#111111", "color.text": "#ffffff", "color.muted": "#cccccc", "color.accent": "#ff00ff", "color.on_accent": "#000000", "color.danger": "#ff6666"}}`,
		"index.html": `<!doctype html><p>dark</p><script src="app.js"></script>`,
		"app.js":     callShell,
	})
	for _, pref := range []string{"light", "dark", "system"} {
		t.Run(pref, func(t *testing.T) {
			ctx, _ := shellPage(t, dir, "one", 1280, 800, func(in *Instance) {
				_, prefs, err := in.do("GET", "/api/v1/archives/family/preferences", nil)
				if err != nil {
					t.Fatal(err)
				}
				prefs["mode"] = pref
				if _, _, err := in.do("PUT", "/api/v1/archives/family/preferences", prefs); err != nil {
					t.Fatal(err)
				}
			})
			want := "dark"
			if pref == "system" {
				want = "system" // following the device is still an honest choice
			}
			if got := evalT[string](t, ctx, `document.getElementById("mode-select").value`); got != want {
				t.Errorf("saved %s, dark-only theme: menu shows %q, want %q", pref, got, want)
			}
			if !evalT[bool](t, ctx, `document.querySelector('#mode-select option[value="light"]').disabled`) {
				t.Error("Light can be picked for a dark-only theme")
			}
			if evalT[bool](t, ctx, `document.querySelector('#mode-select option[value="dark"]').disabled`) {
				t.Error("Dark is disabled for a dark-only theme")
			}
		})
	}
	t.Run("plain offers both", func(t *testing.T) {
		ctx, _ := shellPage(t, plainTheme, "one", 1280, 800, func(in *Instance) {
			_, prefs, _ := in.do("GET", "/api/v1/archives/family/preferences", nil)
			prefs["mode"] = "light"
			if _, _, err := in.do("PUT", "/api/v1/archives/family/preferences", prefs); err != nil {
				t.Fatal(err)
			}
		})
		if got := evalT[string](t, ctx, `document.getElementById("mode-select").value`); got != "light" {
			t.Errorf("plain with light saved: menu shows %q", got)
		}
		if evalT[bool](t, ctx, `[...document.querySelectorAll("#mode-select option")].some((o) => o.disabled)`) {
			t.Error("plain offers both modes, but an option is disabled")
		}
	})
}

// Finding 18: the shell names the dataset, so screenshots say which it is.
func TestKitArchiveTitleNamesTheDataset(t *testing.T) {
	seen := map[string]string{}
	for _, ds := range Datasets {
		in, err := Start(context.Background(), "127.0.0.1:0", ds)
		if err != nil {
			t.Fatal(err)
		}
		_, body, err := in.do("GET", "/api/v1/archives", nil)
		in.Close()
		if err != nil {
			t.Fatal(err)
		}
		list, _ := body["archives"].([]any)
		if len(list) != 1 {
			t.Fatalf("%s: %d archives, want 1", ds, len(list))
		}
		a := list[0].(map[string]any)
		title, _ := a["title"].(string)
		if a["slug"] != "family" {
			t.Errorf("%s: slug %v, want family (the guide's examples use it)", ds, a["slug"])
		}
		if !strings.Contains(title, ds) {
			t.Errorf("%s: archive title %q doesn't name the dataset", ds, title)
		}
		if other, dup := seen[title]; dup {
			t.Errorf("%s and %s share the title %q", ds, other, title)
		}
		seen[title] = ds
	}
	if len(seen) != len(Datasets) {
		t.Fatalf("checked %d datasets, want %d", len(seen), len(Datasets))
	}
}

// Finding 20: signing in leaves no 404 in the console (the favicon). The
// signed-out profile probe's 401 is a known, separate item.
func TestShellSignInLeavesNoStray404(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	ctx, errs := shellPage(t, plainTheme, "one", 1280, 800, nil)
	// Coverage guard: the console listener must actually be hearing errors.
	if _, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`console.error("probe-" + "seen"), true`)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	heard := false
	for _, e := range errs() {
		if strings.Contains(e, "probe-seen") {
			heard = true
			continue
		}
		if strings.Contains(e, "/api/v1/me/profile") && strings.Contains(e, "401") {
			continue
		}
		t.Errorf("console error after sign-in: %s", e)
	}
	if !heard {
		t.Fatal("the console listener heard nothing; the test can't see errors")
	}
}

// The wall (SCHEMA §11.2, "The wall"): the built-in wall passes the same
// check as any theme, on every dataset.
func TestWallPassesTheThemeCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	chrome := findChrome(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	res, err := CheckTheme(ctx, "../web/themes/wall", CheckOptions{OutDir: t.TempDir(), Chrome: chrome})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != len(Datasets) {
		t.Fatalf("checked %d datasets, want %d", len(res), len(Datasets))
	}
	for _, r := range res {
		if len(r.Problems) > 0 || r.ThemeCalls < 3 {
			t.Errorf("%s: calls=%d problems=%v", r.Dataset, r.ThemeCalls, r.Problems)
		}
	}
}

// The shell's Wall button switches the frame between the theme and its wall,
// saves the choice, and keeps it across a reload.
func TestShellWallButton(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	frameSrc := `document.getElementById("theme-frame").getAttribute("src") || ""`
	pressed := `document.getElementById("btn-wall").getAttribute("aria-pressed")`
	savedView := func(t *testing.T, in *Instance) any {
		_, prefs, err := in.do("GET", "/api/v1/archives/family/preferences", nil)
		if err != nil {
			t.Fatal(err)
		}
		return prefs["view"]
	}

	t.Run("built-in wall", func(t *testing.T) {
		var inst *Instance
		ctx, _ := shellPage(t, plainTheme, "family", 1280, 800, func(in *Instance) { inst = in })
		if src := evalT[string](t, ctx, frameSrc); !strings.Contains(src, "/themes/k/") {
			t.Fatalf("frame starts on %q, want the theme", src)
		}
		if !evalT[bool](t, ctx, visibleJS+`("btn-wall")`) || evalT[string](t, ctx, pressed) != "false" {
			t.Fatal("no Wall button, or it starts pressed")
		}
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-wall")), chromedp.Sleep(1500*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if src := evalT[string](t, ctx, frameSrc); src != "/themes/builtin/wall/index.html" {
			t.Errorf("after Wall, frame is %q", src)
		}
		if evalT[string](t, ctx, pressed) != "true" {
			t.Error("Wall button not pressed while the wall shows")
		}
		if v := savedView(t, inst); v != "wall" {
			t.Errorf("saved view = %v, want wall", v)
		}
		if calls := evalT[int](t, ctx, `window.__tsThemeCalls || 0`); calls < 3 {
			t.Errorf("the wall made %d theme calls, want it to load its feed", calls)
		}
		// A reload keeps the wall.
		if err := chromedp.Do(ctx, chromedp.Navigate(inst.URL+"/"), chromedp.WaitVisible(chromedp.ID("theme-frame")), chromedp.Sleep(time.Second)); err != nil {
			t.Fatal(err)
		}
		if src := evalT[string](t, ctx, frameSrc); src != "/themes/builtin/wall/index.html" {
			t.Errorf("after reload, frame is %q, want the wall", src)
		}
		// Pressing again goes back to the theme.
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-wall")), chromedp.Sleep(time.Second)); err != nil {
			t.Fatal(err)
		}
		if src := evalT[string](t, ctx, frameSrc); !strings.Contains(src, "/themes/k/") || evalT[string](t, ctx, pressed) != "false" {
			t.Errorf("after a second press, frame is %q, pressed %s", src, evalT[string](t, ctx, pressed))
		}
		if v := savedView(t, inst); v != "theme" {
			t.Errorf("saved view = %v, want theme", v)
		}
	})

	t.Run("theme's own wall", func(t *testing.T) {
		dir := writeTheme(t, map[string]string{
			"theme.json": `{"id": "ownwall", "name": "Own wall", "version": "1.0.0", "api": 1, "entry": "index.html", "wall": "feed.html"}`,
			"index.html": `<!doctype html><p>theme</p><script src="app.js"></script>`,
			"feed.html":  `<!doctype html><p>feed</p><script src="app.js"></script>`,
			"app.js":     callShell,
		})
		ctx, _ := shellPage(t, dir, "one", 1280, 800, nil)
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-wall")), chromedp.Sleep(time.Second)); err != nil {
			t.Fatal(err)
		}
		if src := evalT[string](t, ctx, frameSrc); !strings.HasPrefix(src, "/themes/k/") || !strings.HasSuffix(src, "/feed.html") {
			t.Errorf("own wall: frame is %q, want the theme's feed.html", src)
		}
	})

	t.Run("on a phone it is in the menu", func(t *testing.T) {
		ctx, _ := shellPage(t, plainTheme, "one", 360, 740, nil)
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-menu")), chromedp.Sleep(200*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if !evalT[bool](t, ctx, visibleJS+`("btn-wall")`) {
			t.Fatal("Wall button not reachable from the phone menu")
		}
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-wall")), chromedp.Sleep(time.Second)); err != nil {
			t.Fatal(err)
		}
		if src := evalT[string](t, ctx, frameSrc); src != "/themes/builtin/wall/index.html" {
			t.Errorf("phone: frame is %q after Wall", src)
		}
	})
}
