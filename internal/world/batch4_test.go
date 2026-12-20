package world

import (
	"testing"
)

func TestParseFeedTimeFixedNamedZones(t *testing.T) {
	t1, ok := parseFeedTime("Mon, 18 May 2026 20:00:00 EST")
	if !ok {
		t.Fatalf("failed to parse EST time")
	}
	if got := t1.Format("2006-01-02T15:04:05Z"); got != "2026-05-19T01:00:00Z" {
		t.Fatalf("EST parsed as %s, want 2026-05-19T01:00:00Z", got)
	}
	t2, ok := parseFeedTime("Mon, 18 May 2026 18:00:00 PST")
	if !ok {
		t.Fatalf("failed to parse PST time")
	}
	if got := t2.Format("2006-01-02T15:04:05Z"); got != "2026-05-19T02:00:00Z" {
		t.Fatalf("PST parsed as %s, want 2026-05-19T02:00:00Z", got)
	}
}
