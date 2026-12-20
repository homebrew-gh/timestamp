package themekit

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/homebrew-gh/timestamp/internal/api"
)

// CheckPackage checks a theme folder against the package rules of SCHEMA
// §11.2 and returns problems (the theme can't be installed) and warnings.
func CheckPackage(folder string) (problems, warnings []string) {
	maxFiles, maxBytes, exts, idRe := api.ThemeLimits()
	allowed := map[string]bool{}
	for _, e := range exts {
		allowed[e] = true
	}
	man, err := readManifest(folder)
	if err != nil {
		return []string{err.Error()}, nil
	}
	if !idRe.MatchString(man.ID) {
		problems = append(problems, fmt.Sprintf("theme.json id %q must be 1-40 characters of a-z, 0-9 and -", man.ID))
	}
	if man.API != 1 {
		problems = append(problems, fmt.Sprintf("theme.json api is %d; this server speaks api 1", man.API))
	}
	if strings.TrimSpace(man.Name) == "" {
		problems = append(problems, "theme.json needs a name")
	}
	if strings.TrimSpace(man.Version) == "" {
		problems = append(problems, "theme.json needs a version")
	}
	if !strings.HasSuffix(strings.ToLower(man.Entry), ".html") {
		problems = append(problems, fmt.Sprintf("theme.json entry %q must be an .html file", man.Entry))
	} else if _, err := os.Stat(filepath.Join(folder, filepath.FromSlash(man.Entry))); err != nil {
		problems = append(problems, fmt.Sprintf("theme.json entry %q does not exist in the folder", man.Entry))
	}
	if man.Wall != nil {
		wStr, ok := man.Wall.(string)
		wStr = strings.TrimSpace(wStr)
		if !ok || wStr == "" || strings.HasPrefix(wStr, "/") || strings.Contains(wStr, "..") || strings.ContainsAny(wStr, "\\\x00") || !strings.HasSuffix(strings.ToLower(wStr), ".html") {
			problems = append(problems, fmt.Sprintf("theme.json wall %v must be a relative .html path inside the folder", man.Wall))
		} else if _, err := os.Stat(filepath.Join(folder, filepath.FromSlash(wStr))); err != nil {
			problems = append(problems, fmt.Sprintf("theme.json wall %q does not exist in the folder", wStr))
		}
	}
	if man.GroupByDay != nil {
		if _, ok := man.GroupByDay.(bool); !ok {
			problems = append(problems, fmt.Sprintf("theme.json group_by_day %v must be a boolean (true or false)", man.GroupByDay))
		}
	}
	var count int
	var total int64
	_ = filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			problems = append(problems, err.Error())
			return nil
		}
		rel, _ := filepath.Rel(folder, path)
		if strings.HasPrefix(d.Name(), ".") && rel != "." {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			problems = append(problems, rel+": links aren't allowed in a theme")
			return nil
		}
		if d.IsDir() {
			return nil
		}
		count++
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		if ext := strings.ToLower(filepath.Ext(rel)); !allowed[ext] {
			problems = append(problems, fmt.Sprintf("%s: %q files aren't allowed (allowed: %s)", rel, ext, strings.Join(exts, " ")))
		}
		return nil
	})
	if count > maxFiles {
		problems = append(problems, fmt.Sprintf("%d files; the limit is %d", count, maxFiles))
	}
	if total > maxBytes {
		problems = append(problems, fmt.Sprintf("%d bytes; the limit is %d", total, maxBytes))
	}
	warnings = append(warnings, tokenWarnings(man.Tokens)...)
	return problems, warnings
}

// tokenWarnings names each token the server won't use as given.
func tokenWarnings(tokens map[string]any) (warnings []string) {
	clean, modes := api.ThemeTokenSets(tokens)
	other := "dark"
	if clean["mode"] == "dark" {
		other = "light"
	}
	for k, v := range tokens {
		if k == "light" || k == "dark" {
			if k != other {
				warnings = append(warnings, fmt.Sprintf("token %s is ignored: the top-level colours already are the %s set", k, k))
				continue
			}
			nested, _ := v.(map[string]any)
			if nested == nil {
				warnings = append(warnings, fmt.Sprintf("token %s should be an object of colour tokens", k))
				continue
			}
			for nk, nv := range nested {
				if cv, ok := modes[other][nk]; !ok || !strings.HasPrefix(nk, "color.") || fmt.Sprint(cv) != fmt.Sprint(nv) {
					warnings = append(warnings, fmt.Sprintf("%s token %s = %v was not accepted (only colours, valid, at 4.5:1 contrast); the built-in screens use %v", k, nk, nv, modes[other][nk]))
				}
			}
			continue
		}
		if cv, ok := clean[k]; !ok || fmt.Sprint(cv) != fmt.Sprint(v) {
			warnings = append(warnings, fmt.Sprintf("token %s = %v was not accepted (invalid, out of range, or below 4.5:1 contrast); the built-in screens use %v", k, v, clean[k]))
		}
	}
	return warnings
}

// Result is what one dataset run found.
type Result struct {
	Dataset     string
	Screenshots []string
	ThemeCalls  int
	Problems    []string
}

// CheckOptions control a browser check.
type CheckOptions struct {
	Datasets []string      // default: all
	OutDir   string        // screenshots go here
	Chrome   string        // path to Chrome or Chromium; empty means find it
	Settle   time.Duration // wait after loading, and before the reduced-motion screenshot; default 3s
}

// CheckTheme installs the theme in a fresh kit instance per dataset, loads it
// in headless Chrome at desktop and phone sizes, and reports script errors,
// blocked requests, theme API misuse and themes that never call the shell.
func CheckTheme(ctx context.Context, folder string, opt CheckOptions) ([]Result, error) {
	if len(opt.Datasets) == 0 {
		opt.Datasets = Datasets
	}
	if opt.Settle == 0 {
		opt.Settle = 3 * time.Second
	}
	if err := os.MkdirAll(opt.OutDir, 0o755); err != nil {
		return nil, err
	}
	allocOpts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WindowSize(1280, 800),
		// Keep the sandboxed theme frame in the page's own process, so its
		// script errors reach the page's console and the check sees them.
		chromedp.Flag("disable-site-isolation-trials", true),
		chromedp.Flag("disable-features", "Translate,BlinkGenPropertyTrees,IsolateOrigins,site-per-process"),
	)
	if os.Geteuid() == 0 {
		allocOpts = append(allocOpts, chromedp.NoSandbox)
	}
	if opt.Chrome != "" {
		allocOpts = append(allocOpts, chromedp.ExecPath(opt.Chrome))
	}
	actx, cancelAlloc := chromedp.NewExecAllocator(ctx, allocOpts...)
	defer cancelAlloc()

	var results []Result
	for _, ds := range opt.Datasets {
		res, err := checkOne(actx, folder, ds, opt)
		if err != nil {
			return results, fmt.Errorf("%s: %w", ds, err)
		}
		results = append(results, res)
	}
	return results, nil
}

func checkOne(actx context.Context, folder, dataset string, opt CheckOptions) (Result, error) {
	res := Result{Dataset: dataset}
	in, err := Start(actx, "127.0.0.1:0", dataset)
	if err != nil {
		return res, err
	}
	defer in.Close()
	if err := in.Install(folder); err != nil {
		return res, err
	}

	bctx, cancel := chromedp.NewContext(actx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 2*time.Minute)
	defer cancelT()

	var mu sync.Mutex
	armed := false // the shell's 401 before sign-in isn't the theme's; arm just before signing in
	add := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		if !armed {
			return
		}
		for _, p := range res.Problems {
			if p == s {
				return
			}
		}
		res.Problems = append(res.Problems, s)
	}
	// Console subscribes when it returns, so nothing printed after this is missed.
	msgs := chromedp.Console(bctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for m, err := range msgs {
			if err != nil {
				return
			}
			text := clip(firstLine(m.Text))
			// Shell noise, not the theme's: no favicon, and the signed-out
			// profile check before sign-in (also caught by armed).
			if strings.HasSuffix(m.URL, "/favicon.ico") || (strings.HasSuffix(m.URL, "/api/v1/me/profile") && strings.Contains(text, "401")) {
				continue
			}
			switch {
			case strings.HasPrefix(text, "[theme-api] misuse"):
				add(strings.TrimPrefix(text, "[theme-api] "))
			case m.Type == chromedp.ConsoleException:
				add("script error: " + text + where(m.URL, m.Line))
			case m.Type == chromedp.ConsoleError, strings.Contains(text, "Refused to"), strings.Contains(text, "Content Security Policy"):
				add("browser: " + text + where(m.URL, m.Line))
			}
		}
	}()

	shot := func(name string) error {
		buf, err := chromedp.Run(bctx, chromedp.FullScreenshot(90))
		if err != nil {
			return err
		}
		path := filepath.Join(opt.OutDir, dataset+"-"+name+".jpg")
		res.Screenshots = append(res.Screenshots, path)
		return os.WriteFile(path, buf, 0o644)
	}
	steps := []struct {
		what string
		act  chromedp.Action[chromedp.Void]
	}{
		{"opening the shell", chromedp.Navigate(in.URL + "/")},
		{"waiting for the sign-in form", chromedp.WaitVisible(chromedp.ID("login-ident"))},
		{"signing in", chromedp.SendKeys(chromedp.ID("login-ident"), DemoUser)},
		{"signing in", chromedp.SendKeys(chromedp.ID("login-pass"), DemoPassword)},
		{"", chromedp.Func(func(context.Context, *chromedp.Target) error {
			mu.Lock()
			armed = true
			mu.Unlock()
			return nil
		})},
		{"signing in", chromedp.Click(chromedp.CSS(`#login-form button[type="submit"]`))},
		{"waiting for the theme frame", chromedp.WaitVisible(chromedp.ID("theme-frame"))},
		{"letting the theme settle", chromedp.Sleep(opt.Settle)},
	}
	for _, st := range steps {
		if err = chromedp.Do(bctx, st.act); err != nil {
			err = fmt.Errorf("%s: %w", st.what, err)
			if msg, e := chromedp.Run(bctx, chromedp.Evaluate[string](`(document.getElementById("login-error")||{}).textContent||""`)); e == nil && strings.TrimSpace(msg) != "" {
				err = fmt.Errorf("%w (sign-in said: %s)", err, strings.TrimSpace(msg))
			}
			break
		}
	}
	if err == nil {
		err = shot("desktop")
	}
	if err == nil {
		err = chromedp.Do(bctx, chromedp.EmulateViewport(360, 740), chromedp.Sleep(time.Second))
	}
	if err == nil {
		err = shot("phone")
	}
	if err == nil {
		// The device switches to dark: the shell sends the tokens event
		// (SCHEMA §11.2, "Light and dark"), and a theme that follows it
		// turns dark here.
		err = chromedp.Do(bctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			_, err := cdp.Call(ctx, t, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}},
			})
			return err
		}), chromedp.Sleep(time.Second))
	}
	if err == nil {
		err = shot("phone-dark")
	}
	if err == nil {
		// One more pass at desktop size with reduced motion asked for, so a
		// theme that moves by itself can be seen at rest (finding 25).
		// Themes should honour prefers-reduced-motion anyway.
		err = chromedp.Do(bctx, chromedp.EmulateViewport(1280, 800), chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			_, err := cdp.Call(ctx, t, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}},
			})
			return err
		}), chromedp.Sleep(opt.Settle))
	}
	if err == nil {
		err = shot("desktop-reduced-motion")
	}
	if err == nil {
		res.ThemeCalls, err = chromedp.Run(bctx, chromedp.Evaluate[int](`window.__tsThemeCalls || 0`))
	}
	cancelT()
	<-done
	if err != nil {
		return res, err
	}
	if res.ThemeCalls == 0 {
		add("the theme never called the shell: check that it posts {v: 1, id, op, args} messages to parent")
	}
	return res, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func where(url string, line int64) string {
	if url == "" {
		return ""
	}
	// Theme files are served at /themes/k/<key>/<file>; name just the file.
	if i := strings.Index(url, "/themes/k/"); i >= 0 {
		rest := url[i+len("/themes/k/"):]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			url = rest[j+1:]
		}
	}
	return fmt.Sprintf(" (%s:%d)", url, line+1)
}

// maxProblemLen caps one reported problem, so a blocked data: URL doesn't
// print its whole payload (docs/THEME_API_PROPOSALS.md finding 17).
const maxProblemLen = 200

// clip cuts s to maxProblemLen characters, on a rune boundary.
func clip(s string) string {
	if len(s) <= maxProblemLen {
		return s
	}
	cut := maxProblemLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("... (%d more characters)", len(s)-cut)
}
