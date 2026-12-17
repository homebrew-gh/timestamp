package themekit

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"time"
)

// Serve runs a kit instance with the theme installed until ctx ends. It
// re-installs the theme whenever a file in the folder changes, so the person
// (or their agent) only has to reload the browser.
func Serve(ctx context.Context, folder, listen, dataset string, out io.Writer) error {
	if problems, warnings := CheckPackage(folder); len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(out, "problem:", p)
		}
		return fmt.Errorf("the theme folder has %d problem(s)", len(problems))
	} else {
		for _, w := range warnings {
			fmt.Fprintln(out, "warning:", w)
		}
	}
	in, err := Start(ctx, listen, dataset)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := in.InstallTheme(folder); err != nil {
		return err
	}
	fmt.Fprintf(out, "Theme kit running at %s with the %q demo data.\nSign in as %s / %s. Nothing here is real or kept.\nEdit the theme files and reload the browser; press Ctrl+C to stop.\n",
		in.URL, dataset, DemoUser, DemoPassword)
	last := folderHash(folder)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			h := folderHash(folder)
			if h == last {
				continue
			}
			last = h
			if problems, _ := CheckPackage(folder); len(problems) > 0 {
				fmt.Fprintf(out, "%s not reloaded: %s\n", time.Now().Format("15:04:05"), problems[0])
				continue
			}
			if err := in.InstallTheme(folder); err != nil {
				fmt.Fprintf(out, "%s not reloaded: %v\n", time.Now().Format("15:04:05"), err)
				continue
			}
			fmt.Fprintf(out, "%s theme reloaded; refresh the browser\n", time.Now().Format("15:04:05"))
		}
	}
}

func folderHash(folder string) string {
	h := sha256.New()
	_ = filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			fmt.Fprintf(h, "%s|%d|%d\n", path, info.Size(), info.ModTime().UnixNano())
		}
		return nil
	})
	return fmt.Sprintf("%x", h.Sum(nil))
}
