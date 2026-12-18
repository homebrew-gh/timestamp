package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/homebrew-gh/timestamp/internal/themekit"
)

// runTheme is `timestamp theme serve|check <folder>` (docs/THEME_API.md §9).
func runTheme(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: timestamp theme serve|check [flags] <theme folder | palette.json>")
		return 2
	}
	sub, rest := args[0], args[1:]
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch sub {
	case "serve":
		fs := flag.NewFlagSet("theme serve", flag.ExitOnError)
		listen := fs.String("listen", themekit.DefaultListen, "address to listen on (the default moves to the next free port when busy)")
		dataset := fs.String("data", "family", "demo data: "+strings.Join(themekit.Datasets, ", "))
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"listen": true, "data": true}))
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: timestamp theme serve [--listen addr] [--data dataset] <theme folder | palette.json>")
			return 2
		}
		if err := themekit.Serve(ctx, fs.Arg(0), *listen, *dataset, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "check":
		fs := flag.NewFlagSet("theme check", flag.ExitOnError)
		out := fs.String("out", "theme-check", "folder for screenshots")
		chrome := fs.String("chrome", "", "path to Chrome or Chromium (found automatically if empty)")
		only := fs.String("data", "", "comma-separated demo datasets to use (default all: "+strings.Join(themekit.Datasets, ", ")+")")
		settle := fs.Duration("settle", 3*time.Second, "how long to let the theme settle before the screenshots")
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"out": true, "chrome": true, "data": true, "settle": true}))
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: timestamp theme check [--out folder] [--chrome path] [--data a,b] [--settle 3s] <theme folder | palette.json>")
			return 2
		}
		folder := fs.Arg(0)
		problems, warnings := themekit.Validate(folder)
		for _, w := range warnings {
			fmt.Println("warning:", w)
		}
		if len(problems) > 0 {
			for _, p := range problems {
				fmt.Println("problem:", p)
			}
			fmt.Printf("FAIL: %d problem(s); fix them before the browser check.\n", len(problems))
			return 1
		}
		var datasets []string
		for _, d := range strings.Split(*only, ",") {
			if d = strings.TrimSpace(d); d != "" {
				datasets = append(datasets, d)
			}
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
		defer cancel()
		results, err := themekit.CheckTheme(cctx, folder, themekit.CheckOptions{Datasets: datasets, OutDir: *out, Chrome: *chrome, Settle: *settle})
		if err != nil {
			fmt.Fprintln(os.Stderr, "check failed to run:", err)
			fmt.Fprintln(os.Stderr, "(theme check needs Chrome or Chromium installed; pass --chrome if it isn't found)")
			return 1
		}
		failed := 0
		for _, r := range results {
			status := "ok"
			if len(r.Problems) > 0 {
				status = "FAIL"
				failed++
			}
			fmt.Printf("%-7s %-5s %d theme calls; screenshots: %s\n", r.Dataset, status, r.ThemeCalls, strings.Join(r.Screenshots, ", "))
			for _, p := range r.Problems {
				fmt.Println("        -", p)
			}
		}
		if failed > 0 {
			fmt.Printf("FAIL: %d of %d demo archives had problems.\n", failed, len(results))
			return 1
		}
		fmt.Println("PASS: the theme loaded cleanly against every demo archive. Look at the screenshots too.")
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: timestamp theme serve|check [flags] <theme folder | palette.json>")
	return 2
}
