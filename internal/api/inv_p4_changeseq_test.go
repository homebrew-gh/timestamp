package api

// SCHEMA §12.2 "Change numbers": every write that changes what a client shows
// for an entry takes a fresh change number, so the sync feed delivers it.
// The static guard keeps future write paths in the sweep.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func p4Seq(t *testing.T, r *invStoreRig, id string) int64 {
	t.Helper()
	var n int64
	if err := r.db.QueryRow(`SELECT change_seq FROM entries WHERE id = ?`, id).Scan(&n); err != nil {
		t.Fatalf("change_seq of %s: %v", id, err)
	}
	return n
}

// TestInvP4EntryWritesTakeChangeNumbers drives each non-revision write that
// §4 lists and checks the entry's number moved and the feed shows it.
func TestInvP4EntryWritesTakeChangeNumbers(t *testing.T) {
	t.Run("pins", func(t *testing.T) {
		r := invStoreNewRig(t)
		id := r.mustCreate(map[string]any{"visibility": "family", "title": "pinned"})
		if _, err := r.db.Exec(`INSERT INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?, '1990-05-06', 'world/1990/1990-05-06.json', '2026-01-01T00:00:00Z')`, r.archID); err != nil {
			t.Fatal(err)
		}
		if _, err := r.db.Exec(`INSERT INTO world_items (id, archive_id, utc_date, adapter, topic, headline, source_name) VALUES ('p4wi', ?, '1990-05-06', 'test', 'news', 'h', 's')`, r.archID); err != nil {
			t.Fatal(err)
		}
		before := p4Seq(t, r, id)
		code, res := r.do("POST", "/entries/"+id+"/pins", map[string]any{"world_item_id": "p4wi"})
		r.mustOK("pin", code, res, 201)
		mid := p4Seq(t, r, id)
		if mid <= before {
			t.Errorf("[§12.2] adding a pin left change_seq at %d (was %d)", mid, before)
		}
		code, res = r.do("DELETE", "/entries/"+id+"/pins/p4wi", nil)
		r.mustOK("unpin", code, res, 204)
		if after := p4Seq(t, r, id); after <= mid {
			t.Errorf("[§12.2] removing a pin left change_seq at %d (was %d)", after, mid)
		}
	})

	t.Run("sealing", func(t *testing.T) {
		cal := invP2NewCalendar(t)
		r := invStoreNewRig(t)
		clk := invP2UseClock(r, time.Now().UTC())
		r.srv.cfg.OTSEnabled = true
		r.srv.cfg.OTSCalendars = []string{cal.srv.URL}
		r.srv.AllowOutboundHostForTest("127.0.0.1")
		id := r.mustCreate(map[string]any{"visibility": "family", "title": "sealed"})
		before := p4Seq(t, r, id)
		invP2Run(t, r, "stamp")
		mid := p4Seq(t, r, id)
		if st, _ := invP2EntryOTS(t, r, id); st != "pending" {
			t.Fatalf("setup: stamp left ots_status %q", st)
		}
		if mid <= before {
			t.Errorf("[§12.2] sealing left change_seq at %d (was %d)", mid, before)
		}
		cal.anchored.Store(true)
		clk.add(2 * time.Hour)
		invP2Run(t, r, "upgrade")
		if st, _ := invP2EntryOTS(t, r, id); st != "verified" {
			t.Fatalf("setup: upgrade left ots_status %q", st)
		}
		if after := p4Seq(t, r, id); after <= mid {
			t.Errorf("[§12.2] the seal upgrade left change_seq at %d (was %d)", after, mid)
		}
		if diff := r.assertLiveEqualsRebuilt("P4-seal"); diff != 0 {
			t.Errorf("[RULE-2] live != rebuilt after sealing (%d rows)", diff)
		}
	})

	t.Run("transcripts", func(t *testing.T) {
		e := invP3Setup(t, true)
		entryID, mediaID := e.audioEntry("[P4]", e.r.tok, "family", "P4-SEQ-AUDIO", nil)
		before := p4Seq(t, e.r, entryID)
		e.sea.runIdle(t, "P4")
		if st, _, _ := e.indexRow(mediaID); st != "ready" {
			t.Fatalf("setup: transcript status %q", st)
		}
		mid := p4Seq(t, e.r, entryID)
		if mid <= before {
			t.Errorf("[§12.2] a transcript becoming ready left change_seq at %d (was %d)", mid, before)
		}
		res := e.putTranscript(e.r.tok, mediaID, map[string]any{"text": "corrected words", "source": "openclaw"})
		if res.code != 200 {
			t.Fatalf("setup: PUT transcript -> %s", res)
		}
		if after := p4Seq(t, e.r, entryID); after <= mid {
			t.Errorf("[§12.2] a supplied transcript left change_seq at %d (was %d)", after, mid)
		}
	})
}

// Statements that change what a client shows for an entry without going
// through the entry indexer.
var p4EntryWriteRe = regexp.MustCompile(`(?is)(UPDATE\s+media_assets|INSERT[^` + "`" + `]*entry_world_pins|DELETE\s+FROM\s+entry_world_pins|UPDATE\s+entries\s+SET\s+(ots_status|visibility))`)

// TestInvP4EveryEntryWriteTakesANumber: any function in internal/api or
// internal/archive (outside reindex, which numbers everything itself) whose
// SQL changes a displayed entry field must also take a change number.
func TestInvP4EveryEntryWriteTakesANumber(t *testing.T) {
	checked := 0
	for _, dir := range []string{".", "../archive"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") || strings.HasSuffix(f, "reindex.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			fs := token.NewFileSet()
			af, err := parser.ParseFile(fs, f, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range af.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				body := string(src[fs.Position(fn.Body.Pos()).Offset:fs.Position(fn.Body.End()).Offset])
				if !p4EntryWriteRe.MatchString(body) {
					continue
				}
				checked++
				if !strings.Contains(body, "BumpEntryChangeTx(") && !strings.Contains(body, "NextChangeSeq(") && !strings.Contains(body, "execEntryChange(") {
					t.Errorf("[§12.2] %s %s changes a displayed entry field but takes no change number (call archive.BumpEntryChangeTx)", f, fn.Name.Name)
				}
			}
		}
	}
	if checked < 6 {
		t.Fatalf("the guard matched only %d functions; its pattern is stale", checked)
	}
}
