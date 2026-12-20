package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SystemTimezone is the machine's own time zone as an IANA name: TZ if it
// names a zone, else where /etc/localtime points under zoneinfo/, else UTC.
// serve uses it when --timezone and TIMESTAMP_TIMEZONE are unset
// (PHASE4_PROPOSALS.md P4-1).
func SystemTimezone() string {
	return systemTimezone(os.Getenv("TZ"), "/etc/localtime")
}

func systemTimezone(tz, localtime string) string {
	if name := strings.TrimPrefix(strings.TrimSpace(tz), ":"); CheckTimezone(name) == nil {
		return name
	}
	if target, err := filepath.EvalSymlinks(localtime); err == nil {
		target = filepath.ToSlash(target)
		if i := strings.LastIndex(target, "/zoneinfo/"); i >= 0 {
			name := target[i+len("/zoneinfo/"):]
			name = strings.TrimPrefix(name, "posix/")
			name = strings.TrimPrefix(name, "right/")
			if CheckTimezone(name) == nil {
				return name
			}
		}
	}
	return "UTC"
}

// CheckTimezone reports whether name is a loadable IANA zone name.
func CheckTimezone(name string) error {
	if name == "" || name == "Local" {
		return errors.New("no time zone named")
	}
	if _, err := time.LoadLocation(name); err != nil {
		return fmt.Errorf("unknown time zone %q", name)
	}
	return nil
}
