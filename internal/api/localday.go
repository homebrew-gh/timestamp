package api

import (
	"strings"
	"time"
)

// location is the server's home time zone (config.Config.Timezone, set by
// serve --timezone; PHASE4_PROPOSALS.md P4-1). Unset or unknown, it is UTC.
// It is always a zone loaded by name, never time.Local, so its String() is
// an IANA name that can be written into entry.json and sent to Open-Meteo.
func (s *Server) location() *time.Location {
	name := strings.TrimSpace(s.cfg.Timezone)
	if name == "" || name == "Local" {
		return time.UTC
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}
