package api

import (
	"strings"
	"testing"
)

// TestP3CaptureExternalIDNeverReadsBack: an external_id that already exists
// answers a capture token 409 with no entry content, so the idempotent-create
// path cannot be used to read entries (SCHEMA §11.3, capture has no read).
func TestP3CaptureExternalIDNeverReadsBack(t *testing.T) {
	e := invP2UpSetup(t)
	e.r.mustCreate(map[string]any{"visibility": "private", "title": "SECRET-EXT-TITLE", "external_id": "ext-1"})
	capTok := e.mustCapture(e.r.tok, "Hermes", []string{"private"})
	for _, ext := range []string{"ext-1", "ext-2", "ext-2"} {
		res := e.postEntry(capTok, map[string]any{"visibility": "private", "title": "agent " + ext, "external_id": ext})
		if strings.Contains(string(res.body), "SECRET-EXT-TITLE") {
			t.Fatalf("capture create with existing external_id %s returned the entry: %s", ext, res)
		}
		if ext == "ext-1" && res.code != 409 {
			t.Errorf("capture create with sam's existing external_id -> %s, want 409", res)
		}
	}
	if n := e.r.count(`SELECT COUNT(*) FROM entries WHERE external_id = 'ext-2'`); n != 1 {
		t.Errorf("a retried capture with the same external_id made %d entries, want 1", n)
	}
	if n := e.r.count(`SELECT COUNT(*) FROM capture_filings`); n != 1 {
		t.Errorf("capture_filings has %d rows, want 1 (only the filing that created an entry counts)", n)
	}
}
