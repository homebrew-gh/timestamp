package config

// PHASE4_PROPOSALS.md P4-1: serve's default home zone is the machine's own,
// as an IANA name that can be written into entry.json.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSystemTimezone(t *testing.T) {
	dir := t.TempDir()
	zoneinfo := filepath.Join(dir, "usr", "share", "zoneinfo", "America")
	if err := os.MkdirAll(zoneinfo, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(zoneinfo, "Chicago")
	if err := os.WriteFile(target, []byte("TZif"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "localtime")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, tz, localtime, want string
	}{
		{"TZ wins", "Asia/Tokyo", link, "Asia/Tokyo"},
		{"TZ with colon", ":Europe/Paris", link, "Europe/Paris"},
		{"bad TZ falls to localtime", "Not/AZone", link, "America/Chicago"},
		{"no TZ uses localtime", "", link, "America/Chicago"},
		{"nothing readable is UTC", "", filepath.Join(dir, "missing"), "UTC"},
		{"localtime not under zoneinfo is UTC", "", target + "x", "UTC"},
	}
	for _, c := range cases {
		if got := systemTimezone(c.tz, c.localtime); got != c.want {
			t.Errorf("%s: systemTimezone(%q, %q) = %q, want %q", c.name, c.tz, c.localtime, got, c.want)
		}
	}
}

func TestCheckTimezone(t *testing.T) {
	for _, ok := range []string{"UTC", "America/New_York"} {
		if err := CheckTimezone(ok); err != nil {
			t.Errorf("CheckTimezone(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "Local", "Mars/Olympus", "../etc/passwd"} {
		if err := CheckTimezone(bad); err == nil {
			t.Errorf("CheckTimezone(%q) = nil, want an error", bad)
		}
	}
}
