package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSystemTimezoneStripsPosixAndRight(t *testing.T) {
	dir := t.TempDir()
	for _, prefix := range []string{"posix", "right"} {
		target := filepath.Join(dir, "zoneinfo", prefix, "America", "New_York")
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "localtime-"+prefix)
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if got := systemTimezone("", link); got != "America/New_York" {
			t.Errorf("prefix %s: got %q, want America/New_York", prefix, got)
		}
	}
}
