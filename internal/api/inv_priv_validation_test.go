package api

// INVARIANTS.md #3 and #7 as they apply to entry-flow input: legitimate fuzzy
// dates are accepted; malformed dates, precisions, ranges, unlock times,
// timestamps, timezones and traversal attempts are refused with 400 before a
// single byte reaches disk (archive tree hashed before/after).

import (
	"testing"
)

func TestInvPrivValidFuzzyDatesAccepted(t *testing.T) {
	e := invPrivSetup(t)
	da := invPrivDateAbout
	for _, c := range []struct {
		name string
		body map[string]any
	}{
		{"season", map[string]any{"times": da(map[string]any{"date_sort": "1987-07-15", "date_start": "1987-06-01", "date_end": "1987-08-31", "precision": "season", "display_label": "Summer 1987"})}},
		{"approx", map[string]any{"times": da(map[string]any{"date_sort": "1962-07-01", "date_start": "1960-01-01", "date_end": "1964-12-31", "precision": "approx", "display_label": "about 1962"})}},
		{"year", map[string]any{"times": da(map[string]any{"date_sort": "1962-07-01", "date_start": "1962-01-01", "date_end": "1962-12-31", "precision": "year"})}},
		{"year-only (date_sort alone)", map[string]any{"times": da(map[string]any{"date_sort": "1962-07-01", "precision": "year"})}},
		{"month", map[string]any{"times": da(map[string]any{"date_sort": "1990-05-15", "date_start": "1990-05-01", "date_end": "1990-05-31", "precision": "month"})}},
		{"range", map[string]any{"times": da(map[string]any{"date_sort": "1990-05-06", "date_start": "1990-05-03", "date_end": "1990-05-09", "precision": "range"})}},
		{"pre-1000 year", map[string]any{"times": da(map[string]any{"date_sort": "0850-01-01"})}},
		{"named timezone", map[string]any{"times": map[string]any{"recorded_timezone": "America/New_York", "date_about": map[string]any{"date_sort": "2001-01-01", "timezone": "Europe/London"}}}},
		{"unlock with offset", map[string]any{"unlock": map[string]any{"at_utc": "2030-01-01T00:00:00+02:00"}}},
	} {
		c.body["visibility"] = "private"
		if _, ok := c.body["times"]; !ok {
			c.body["times"] = invPrivTimes()
		}
		if code, res := e.js("POST", "/entries", e.sam, c.body); code != 201 {
			t.Errorf("[R2-C1] valid entry date %s rejected: %d %v", c.name, code, res["error"])
		}
	}
	for _, c := range []struct {
		name  string
		birth map[string]any
	}{
		{"unknown (all null)", map[string]any{"date_sort": nil, "date_start": nil, "date_end": nil, "precision": nil}},
		{"unknown (empty)", map[string]any{}},
		{"before", map[string]any{"date_sort": "1901-12-31", "date_end": "1901-12-31", "precision": "before"}},
		{"after", map[string]any{"date_sort": "1850-01-01", "date_start": "1850-01-01", "precision": "after"}},
		{"approx", map[string]any{"date_sort": "1890-07-01", "date_start": "1888-01-01", "date_end": "1892-12-31", "precision": "approx", "display_label": "about 1890"}},
		{"season", map[string]any{"date_sort": "1890-07-15", "date_start": "1890-06-01", "date_end": "1890-08-31", "precision": "season"}},
		{"year", map[string]any{"date_sort": "1890-07-01", "date_start": "1890-01-01", "date_end": "1890-12-31", "precision": "year"}},
	} {
		if code, res := e.js("POST", "/entities", e.sam, map[string]any{"name": "Ancestor " + c.name, "birth": c.birth}); code != 201 {
			t.Errorf("[R2-C1] valid entity birth %s rejected: %d %v", c.name, code, res["error"])
		}
	}
	for _, prec := range []string{"exact", "month", "season", "year", "range", "approx"} {
		body := map[string]any{"title": "ev " + prec, "date_sort": "1987-07-15", "date_start": "1987-06-01", "date_end": "1987-08-31", "date_precision": prec}
		if prec == "exact" {
			body["date_start"], body["date_end"] = "1987-07-15", "1987-07-15"
		}
		if code, res := e.js("POST", "/shared-events", e.sam, body); code != 201 {
			t.Errorf("[R2-C1] valid shared-event precision %s rejected: %d %v", prec, code, res["error"])
		}
	}
	a := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Grandpa", "visibility": "archive"})
	b := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Grandma", "visibility": "archive"})
	if code, res := e.js("POST", "/entity-links", e.sam, map[string]any{"from_entity_id": a["id"], "to_entity_id": b["id"], "relation": "spouse_of", "start_date": "1950"}); code != 201 {
		t.Errorf("[R2-C1] entity link with free-text start_date 1950 rejected: %d %v", code, res["error"])
	}
	// A PATCH that changes times without recorded_utc must keep recorded_utc.
	id := e.mustEntry(e.sam, map[string]any{"visibility": "private", "times": map[string]any{"recorded_utc": "2001-01-01T10:00:00Z", "date_about": map[string]any{"date_sort": "2001-01-01"}}})
	code, res := e.js("PATCH", "/entries/"+id, e.sam, map[string]any{"expected_revision": 1, "times": map[string]any{"date_about": map[string]any{"date_sort": "1999-07-15", "date_start": "1999-06-01", "date_end": "1999-08-31", "precision": "season"}}})
	if code != 200 || invPrivMapGet(res, "times", "recorded_utc") != "2001-01-01T10:00:00Z" {
		t.Errorf("[R2-C1] PATCH times without recorded_utc -> %d recorded_utc=%v, want 200 and unchanged", code, invPrivMapGet(res, "times", "recorded_utc"))
	}
}

func TestInvPrivInvalidInputRejectedWithoutDiskChanges(t *testing.T) {
	e := invPrivSetup(t)
	da := invPrivDateAbout
	// A second archive alex is not a member of, for the cross-archive traversal probe.
	if code, res := doJSON(t, e.c, "POST", e.url+"/api/v1/archives", e.sam, map[string]any{"slug": "samnotes", "title": "Sam notes", "kind": "personal"}); code != 201 {
		t.Fatalf("setup: create samnotes archive -> %d %v", code, res)
	}
	own := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "target of bad PATCHes"})
	draftTarget := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "target of bad Done"})
	var entryCount0 int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM entries`).Scan(&entryCount0)

	expect400 := func(finding, what, method, path, tok string, body any) {
		t.Helper()
		before := e.treeHash()
		code, b := e.raw(method, path, tok, body)
		if code != 400 {
			t.Errorf("[%s] %s -> %d %s, want 400", finding, what, code, invPrivTrunc(b))
		}
		if d := invPrivTreeDiff(before, e.treeHash()); len(d) > 0 {
			t.Errorf("[%s] %s changed files on disk: %v", finding, what, d)
		}
	}

	type bad struct {
		finding, name string
		body          map[string]any
	}
	entryBad := []bad{
		{"R1-#8", "precision fortnight", map[string]any{"times": da(map[string]any{"date_sort": "2001-02-03", "precision": "fortnight"})}},
		{"R2-C1", "precision circa", map[string]any{"times": da(map[string]any{"date_sort": "2001-02-03", "precision": "circa"})}},
		{"R2-C1", "start after end", map[string]any{"times": da(map[string]any{"date_sort": "2001-02-03", "date_start": "2001-03-01", "date_end": "2001-01-01", "precision": "range"})}},
		{"R2-C1", "sort outside range", map[string]any{"times": da(map[string]any{"date_sort": "2001-05-01", "date_start": "2001-01-01", "date_end": "2001-02-01", "precision": "range"})}},
		{"R1-#3", "impossible date 2001-02-30", map[string]any{"times": da(map[string]any{"date_sort": "2001-02-30"})}},
		{"R1-#3", "traversal date_sort", map[string]any{"times": da(map[string]any{"date_sort": "../../../../escaped"})}},
		{"R1-#3", "cross-archive traversal date_sort", map[string]any{"times": da(map[string]any{"date_sort": "x/../../../samnotes/family/2001/2001-01-01"})}},
		{"R1-#3", "traversal date_start", map[string]any{"times": da(map[string]any{"date_sort": "2001-02-03", "date_start": "../../x", "precision": "range"})}},
		{"R1-ShouldFix", "unlock 'soon'", map[string]any{"unlock": map[string]any{"at_utc": "soon"}}},
		{"R1-ShouldFix", "unlock 01/01/2099", map[string]any{"unlock": map[string]any{"at_utc": "01/01/2099"}}},
		{"R2-C1", "recorded_utc garbage", map[string]any{"times": map[string]any{"recorded_utc": "yesterday-ish", "date_about": map[string]any{"date_sort": "2001-01-01"}}}},
		{"R2-C1", "recorded_timezone garbage", map[string]any{"times": map[string]any{"recorded_timezone": "Not/AZone", "date_about": map[string]any{"date_sort": "2001-01-01"}}}},
		{"R2-C1", "date_about.timezone garbage", map[string]any{"times": da(map[string]any{"date_sort": "2001-01-01", "timezone": "Mars/Olympus"})}},
		{"R3-Lower", "visibility everyone", map[string]any{"visibility": "everyone"}},
		{"R1-#8", "type hologram", map[string]any{"type": "hologram"}},
		{"R1-#8", "provenance bogus", map[string]any{"provenance": "telepathy"}},
		{"R1-#8", "link ref without app:type:id", map[string]any{"links": []any{map[string]any{"ref": "nocolon", "relation": "about"}}}},
		{"R1-#3", "local media relpath traversal", map[string]any{"type": "photo", "media": []any{map[string]any{"id": invPrivNewUUID(), "role": "primary", "origin": "local", "original_relpath": "../../../../etc/passwd"}}}},
	}
	for _, c := range entryBad {
		body := map[string]any{"visibility": "private", "title": "bad"}
		for k, v := range c.body {
			body[k] = v
		}
		if _, ok := body["times"]; !ok {
			body["times"] = invPrivTimes()
		}
		expect400(c.finding, "POST /entries "+c.name, "POST", "/entries", e.alex, body)
	}

	patchBad := []bad{
		{"R1-#8", "precision fortnight", map[string]any{"times": map[string]any{"date_about": map[string]any{"date_sort": "2001-02-03", "date_start": "2001-02-03", "date_end": "2001-02-03", "precision": "fortnight"}}}},
		{"R2-C1", "start after end", map[string]any{"times": map[string]any{"date_about": map[string]any{"date_start": "2001-03-01", "date_end": "2001-01-01", "precision": "range"}}}},
		{"R2-C1", "sort outside range", map[string]any{"times": map[string]any{"date_about": map[string]any{"date_sort": "2009-01-01", "date_start": "2001-01-01", "date_end": "2001-02-01", "precision": "range"}}}},
		{"R1-#3", "impossible date", map[string]any{"times": map[string]any{"date_about": map[string]any{"date_sort": "2001-02-30"}}}},
		{"R1-#3", "traversal date", map[string]any{"times": map[string]any{"date_about": map[string]any{"date_sort": "../../../../escaped"}}}},
		{"R2-C1", "recorded_utc garbage", map[string]any{"times": map[string]any{"recorded_utc": "nope"}}},
		{"R2-C1", "recorded_timezone garbage", map[string]any{"times": map[string]any{"recorded_timezone": "Not/AZone"}}},
		{"R1-ShouldFix", "unlock garbage", map[string]any{"unlock": map[string]any{"at_utc": "soon"}}},
		{"R3-Lower", "visibility everyone", map[string]any{"visibility": "everyone"}},
		{"R1-#8", "type hologram", map[string]any{"type": "hologram"}},
	}
	for _, c := range patchBad {
		body := map[string]any{"expected_revision": 1}
		for k, v := range c.body {
			body[k] = v
		}
		expect400(c.finding, "PATCH /entries/{id} "+c.name, "PATCH", "/entries/"+own, e.sam, body)
		if rev := e.currentRev(own); rev != 1 {
			t.Errorf("[R1-#8] PATCH %s advanced the entry to revision %d", c.name, rev)
		}
	}
	// Done goes through the same validation as PATCH (no revision on disk on refusal).
	for _, c := range patchBad[:5] {
		d := e.mustOK(201, "POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "target_id": draftTarget, "content": c.body})
		expect400("R1-#13", "draft Done "+c.name, "POST", "/drafts/"+d["id"].(string)+"/done", e.sam, nil)
		e.raw("DELETE", "/drafts/"+d["id"].(string), e.sam, nil)
	}
	if rev := e.currentRev(draftTarget); rev != 1 {
		t.Errorf("[R1-#13] refused Done drafts advanced the entry to revision %d", rev)
	}
	// New-entry Done with bad content is refused before disk too.
	d := e.mustOK(201, "POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "content": map[string]any{"visibility": "private", "times": da(map[string]any{"date_sort": "../../../../escaped"})}})
	expect400("R1-#3", "new-entry draft Done traversal date", "POST", "/drafts/"+d["id"].(string)+"/done", e.sam, nil)

	eventBad := []bad{
		{"R3-Lower", "start after end", map[string]any{"date_sort": "2001-02-10", "date_start": "2001-03-01", "date_end": "2001-01-01", "date_precision": "range"}},
		{"R3-Lower", "sort outside range", map[string]any{"date_sort": "2009-02-10", "date_start": "2001-01-01", "date_end": "2001-03-01", "date_precision": "range"}},
		{"R2-B4", "precision circa", map[string]any{"date_sort": "2001-02-10", "date_precision": "circa"}},
		{"R2-C1", "precision before", map[string]any{"date_sort": "2001-02-10", "date_precision": "before"}},
		{"R1-#3", "impossible date", map[string]any{"date_sort": "2001-02-30"}},
		{"R1-#3", "traversal date", map[string]any{"date_sort": "../../../../escaped"}},
	}
	for _, c := range eventBad {
		body := map[string]any{"title": "bad event", "visibility": "private"}
		for k, v := range c.body {
			body[k] = v
		}
		expect400(c.finding, "POST /shared-events "+c.name, "POST", "/shared-events", e.alex, body)
	}

	entityBad := []bad{
		{"R2-C1", "birth precision circa", map[string]any{"birth": map[string]any{"date_sort": "1901-01-01", "date_start": "1901-01-01", "date_end": "1901-01-01", "precision": "circa"}}},
		{"R1-#3", "birth impossible date", map[string]any{"birth": map[string]any{"date_sort": "1901-13-40", "date_start": "1901-13-40", "date_end": "1901-13-40", "precision": "exact"}}},
		{"R3-Lower", "birth sort outside range", map[string]any{"birth": map[string]any{"date_sort": "1950-01-01", "date_start": "1901-01-01", "date_end": "1901-12-31", "precision": "range"}}},
		{"R3-Lower", "birth start after end", map[string]any{"birth": map[string]any{"date_sort": "1901-06-01", "date_start": "1901-12-31", "date_end": "1901-01-01", "precision": "range"}}},
		{"R2-C1", "birth 'before' with a start", map[string]any{"birth": map[string]any{"date_sort": "1901-12-31", "date_start": "1900-01-01", "date_end": "1901-12-31", "precision": "before"}}},
		{"R1-#3", "birth traversal date", map[string]any{"birth": map[string]any{"date_sort": "../../x", "date_start": "../../x", "date_end": "../../x", "precision": "exact"}}},
		{"R1-#8", "kind alien", map[string]any{"kind": "alien"}},
		{"R1-#8", "bad nostr pubkey", map[string]any{"nostr_pubkey": "zzz"}},
	}
	for _, c := range entityBad {
		body := map[string]any{"name": "bad entity", "visibility": "private"}
		for k, v := range c.body {
			body[k] = v
		}
		expect400(c.finding, "POST /entities "+c.name, "POST", "/entities", e.alex, body)
	}

	var entryCount1 int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM entries`).Scan(&entryCount1)
	if entryCount1 != entryCount0 {
		t.Errorf("[R1-#8] refused requests left %d new entry rows in the database", entryCount1-entryCount0)
	}
}
