package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

// TestInvStoreLiveEqualsRebuiltRichScenario is the key durability test
// (INVARIANTS.md §1.2): after a rich sequence of API operations, every [disk]
// table in the live DB must equal a DB rebuilt from archives/ alone, row for
// row. Any future writer that skips the shared indexer (or writes something to
// SQLite that disk does not carry) fails here. Tables are discovered from
// sqlite_master, so a new [disk] table is covered automatically.
func TestInvStoreLiveEqualsRebuiltRichScenario(t *testing.T) {
	r := invStoreNewRig(t)
	ctx := context.Background()
	arch := r.archDir()

	// --- Disk-only inputs the API cannot create in Phase 1: an importer-written
	// same-as pair and a saved "world that day" snapshot. Picked up by a reindex
	// of the live DB (what `timestamp reindex` does), then everything else is API.
	s1 := archive.EntityManifest{ID: "0195a8b3-5a5a-7000-8000-000000000001", Kind: "person", Visibility: "archive", Name: "Imported Granny", CreatedUTC: "2026-01-01T00:00:00Z"}
	s2 := archive.EntityManifest{ID: "0195a8b3-5a5a-7000-8000-000000000002", Kind: "person", Visibility: "archive", Name: "Granny (GEDCOM)", CreatedUTC: "2026-01-01T00:00:00Z",
		Links: []archive.RecordLink{{Ref: "cypherlog:person:77", Relation: "about"}}}
	for _, e := range []archive.EntityManifest{s1, s2} {
		if err := archive.AddEntityOnDisk(nil, arch, e); err != nil {
			t.Fatal(err)
		}
	}
	invStoreEditJSON(t, filepath.Join(arch, "entities.json"), func(m map[string]any) {
		m["entity_same_as"] = []any{map[string]any{"entity_id": s1.ID, "same_as_entity_id": s2.ID}}
	})
	worldItem1, worldItem2 := "0195a8b3-3333-7000-8000-000000000001", "0195a8b3-3333-7000-8000-000000000002"
	if err := os.MkdirAll(filepath.Join(arch, "world", "1990"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(arch, "world", "1990", "1990-05-06.json"), []byte(fmt.Sprintf(`{
  "utc_date": "1990-05-06", "updated_utc": "2026-01-01T00:00:00Z",
  "items": [
    {"id": %q, "item_time": null, "adapter": "wikipedia_otd", "edition": null, "topic": "world", "headline": "Something happened", "summary": "A summary", "ai_generated": false, "source_name": "Wikipedia", "source_url": null, "archive_url": null, "provenance": {"k": "v"}},
    {"id": %q, "item_time": "12:00", "adapter": "wikipedia_otd", "edition": "en", "topic": "science", "headline": "Another thing", "summary": null, "ai_generated": true, "source_name": "Wikipedia", "source_url": "https://example.org", "archive_url": null, "provenance": null}
  ]}`, worldItem1, worldItem2)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Reindex(ctx, r.dataDir, r.db); err != nil {
		t.Fatalf("setup: reindex live DB: %v", err)
	}

	// --- A second member.
	code, alexTok := r.inviteMember("alex")
	if code != 201 {
		t.Fatalf("setup: invite alex -> %d", code)
	}

	// --- Entities: archive-wide, private, promoted; links; shared events.
	ent := func(body map[string]any) string {
		code, res := r.do("POST", "/entities", body)
		r.mustOK("create entity "+fmt.Sprint(body["name"]), code, res, 201)
		return res["id"].(string)
	}
	grandpa := ent(map[string]any{"kind": "person", "visibility": "archive", "name": "Grandpa", "short_name": "Gramps", "notes": "WW2",
		"external_id": "gedcom:@I1@", "extensions": map[string]any{"org.example": map[string]any{"n": 1}},
		"birth": map[string]any{"date_sort": "1920-07-01", "date_start": "1920-01-01", "date_end": "1920-12-31", "precision": "year", "display_label": "1920"}})
	grandma := ent(map[string]any{"kind": "person", "visibility": "archive", "name": "Grandma"})
	place := ent(map[string]any{"kind": "place", "visibility": "archive", "name": "Leeds"})
	secret := ent(map[string]any{"kind": "person", "visibility": "private", "name": "Secret"})
	toPromote := ent(map[string]any{"kind": "person", "visibility": "private", "name": "Later Public"})
	_ = place

	for _, l := range []map[string]any{
		{"from_entity_id": grandpa, "to_entity_id": grandma, "relation": "spouse_of", "start_date": "1945", "notes": "married"},
		{"from_entity_id": grandpa, "to_entity_id": secret, "relation": "parent_of"},
		{"from_entity_id": grandma, "to_entity_id": toPromote, "relation": "parent_of"},
	} {
		code, res := r.do("POST", "/entity-links", l)
		r.mustOK("create entity link", code, res, 201)
	}
	code, res := r.do("POST", "/entity-links", map[string]any{"from_entity_id": secret, "to_entity_id": grandma, "relation": "related"})
	r.mustOK("create private entity link", code, res, 201)
	privLink := invStoreR4ID(res)
	code, res = r.do("POST", "/entities/"+toPromote+"/make-archive-wide", nil)
	r.mustOK("promote entity", code, res, 200)

	evPub := func() string {
		code, res := r.do("POST", "/shared-events", map[string]any{"visibility": "archive", "title": "Wedding", "date_sort": "1945-06-01", "summary": "Big day"})
		r.mustOK("create event", code, res, 201)
		return res["id"].(string)
	}()
	evPriv := func() string {
		code, res := r.do("POST", "/shared-events", map[string]any{"visibility": "private", "title": "Private ev", "date_sort": "1990-05-06"})
		r.mustOK("create private event", code, res, 201)
		return res["id"].(string)
	}()
	evProm := func() string {
		code, res := r.do("POST", "/shared-events", map[string]any{"visibility": "private", "title": "Promoted ev", "date_sort": "1960-01-01", "date_start": "1959-01-01", "date_end": "1961-12-31", "date_precision": "approx"})
		r.mustOK("create event to promote", code, res, 201)
		return res["id"].(string)
	}()
	code, res = r.do("POST", "/shared-events/"+evProm+"/make-archive-wide", nil)
	r.mustOK("promote event", code, res, 200)

	// --- Entries.
	mc := 0
	med := func() map[string]any {
		mc++
		return invStoreMedia(fmt.Sprintf("0195a8b3-1111-7000-8000-%012d", mc), fmt.Sprintf("immich:asset:%d", mc))
	}
	rich := func(vis, title string, extra map[string]any) string {
		b := map[string]any{"visibility": vis, "title": title, "body": "body of " + title, "caption": "cap", "type": "photo",
			"location":   map[string]any{"label": "London", "lat": 51.5, "lon": -0.12},
			"tags":       []string{"t1", "t2"},
			"sources":    []any{map[string]any{"citation": "Family bible", "url": "https://example.org/b"}},
			"entity_ids": []string{grandpa},
			"links":      []any{map[string]any{"ref": "cypherlog:project:1", "relation": "about"}},
			"media":      []any{med()},
			"extensions": map[string]any{"org.example": map[string]any{"big": 9007199254740993}},
		}
		for k, v := range extra {
			b[k] = v
		}
		return r.mustCreate(b)
	}
	famPhoto := rich("family", "fam photo", map[string]any{"shared_event_id": evPub, "external_id": "import:1",
		"times": map[string]any{"recorded_timezone": "Europe/London", "date_about": map[string]any{"date_sort": "1990-05-06", "date_start": "1990-05-01", "date_end": "1990-05-31", "precision": "month", "timezone": "Europe/London", "display_label": "May 1990"}}})
	privMix := rich("private", "private mix", map[string]any{"shared_event_id": evPriv, "entity_ids": []string{grandpa, secret}, "author_entity_id": grandpa,
		"links": []any{map[string]any{"ref": "cypherlog:project:2", "relation": "about"}, map[string]any{"ref": "tailwatcher:trip:9", "relation": "related"}}})
	toNarrow := rich("family", "to narrow", nil)
	toSoft := rich("private", "to soft delete", nil)
	toHard := rich("family", "to hard delete", nil)
	toRestore := rich("family", "to restore", nil)
	legacyE := rich("after_death", "for after I'm gone", map[string]any{"media": []any{}})
	timeLocked := rich("family", "time capsule", map[string]any{"unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}, "media": []any{}})
	// Media IDs are server-assigned (SCHEMA §8 Security mechanisms 4): read
	// the ID back from the response instead of trusting the one we sent.
	code, res = r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "local media", "type": "audio",
		"media": []any{map[string]any{"id": "0195a8b3-1111-7000-8000-00000000aaaa", "role": "primary", "origin": "local", "original_relpath": "media/0195a8b3-1111-7000-8000-00000000aaaa/original.m4a", "mime": "audio/mp4", "bytes": 1234, "sha256": strings.Repeat("b", 64), "duration_sec": 12.5}}}))
	r.mustOK("create local media", code, res, 201)
	localMedia, localMediaID := invStoreR4ID(res), invStoreR4MediaID(res)
	shareThenOrphan := rich("private", "share then hard-delete source", map[string]any{"media": []any{}})
	_ = timeLocked
	_ = legacyE

	// Revise: change mentions, location, type, links, tags.
	code, res = r.do("PATCH", "/entries/"+famPhoto, map[string]any{"expected_revision": 1, "entity_ids": []string{grandma, toPromote},
		"location": map[string]any{"label": "Paris", "lat": 48.85, "lon": 2.35}, "type": "text", "tags": []string{"edited"},
		"links": []any{map[string]any{"ref": "cypherlog:project:3", "relation": "about"}}})
	r.mustOK("patch famPhoto", code, res, 200)

	// Share, revise the original, re-share (revises the copy), share+orphan.
	code, res = r.do("POST", "/entries/"+privMix+"/share", map[string]any{"expected_revision": 1})
	r.mustOK("share privMix", code, res, 201)
	sharedCopy := res["id"].(string)
	code, res = r.do("PATCH", "/entries/"+privMix, map[string]any{"expected_revision": 1, "title": "private mix v2"})
	r.mustOK("patch privMix", code, res, 200)
	code, res = r.do("POST", "/entries/"+privMix+"/share", map[string]any{"expected_revision": 2})
	r.mustOK("re-share privMix", code, res, 200)
	code, res = r.do("POST", "/entries/"+shareThenOrphan+"/share", map[string]any{"expected_revision": 1})
	r.mustOK("share then orphan", code, res, 201)
	code, res = r.do("DELETE", "/entries/"+shareThenOrphan+"?hard=true", nil)
	r.mustOK("hard delete shared source", code, res, 204)

	// Narrow, soft delete, hard delete, delete+restore.
	code, res = r.do("PATCH", "/entries/"+toNarrow, map[string]any{"expected_revision": 1, "visibility": "private"})
	r.mustOK("narrow", code, res, 200)
	code, res = r.do("DELETE", "/entries/"+toSoft, nil)
	r.mustOK("soft delete", code, res, 204)
	code, res = r.do("DELETE", "/entries/"+toHard+"?hard=true", nil)
	r.mustOK("hard delete", code, res, 204)
	code, res = r.do("DELETE", "/entries/"+toRestore, nil)
	r.mustOK("soft delete for restore", code, res, 204)
	code, res = r.do("POST", "/entries/"+toRestore+"/restore", nil)
	r.mustOK("restore", code, res, 200)

	// Drafts: Done-create and Done-revise. Plus an open draft (db-only).
	code, dr := r.do("POST", "/drafts", map[string]any{"record_type": "entry", "content": invStoreEntry(map[string]any{"visibility": "family", "title": "from draft", "entity_ids": []string{grandpa}, "media": []any{med()}})})
	r.mustOK("create draft", code, dr, 201)
	code, res = r.do("POST", "/drafts/"+dr["id"].(string)+"/done", nil)
	r.mustOK("draft done (create)", code, res, 200)
	code, dr2 := r.do("POST", "/drafts", map[string]any{"record_type": "entry", "target_id": famPhoto, "base_revision": 2,
		"content": map[string]any{"title": "fam photo via draft", "entity_ids": []string{grandpa, grandma}}})
	r.mustOK("create edit draft", code, dr2, 201)
	code, res = r.do("POST", "/drafts/"+dr2["id"].(string)+"/done", nil)
	r.mustOK("draft done (revise)", code, res, 200)
	code, res = r.do("POST", "/drafts", map[string]any{"record_type": "entry", "content": invStoreEntry(map[string]any{"visibility": "private", "title": "WIP"})})
	r.mustOK("open draft", code, res, 201)

	// Pins on the world day (owner and another member), one removed.
	code, res = r.do("POST", "/entries/"+famPhoto+"/pins", map[string]any{"world_item_id": worldItem1})
	r.mustOK("pin 1", code, res, 201)
	code, res = r.do("POST", "/entries/"+famPhoto+"/pins", map[string]any{"world_item_id": worldItem2})
	r.mustOK("pin 2", code, res, 201)
	code, res = r.doAs(alexTok, "POST", "/entries/"+sharedCopy+"/pins", map[string]any{"world_item_id": worldItem1})
	r.mustOK("alex pin", code, res, 201)
	code, res = r.do("DELETE", "/entries/"+famPhoto+"/pins/"+worldItem2, nil)
	r.mustOK("unpin", code, res, 204)

	// Alex: own private + family entries, and a transcript correction on Sam's copy.
	code, res = r.doAs(alexTok, "POST", "/entries", invStoreEntry(map[string]any{"visibility": "private", "title": "alex private", "entity_ids": []string{grandpa}}))
	r.mustOK("alex private", code, res, 201)
	code, res = r.doAs(alexTok, "POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "alex family", "media": []any{med()}, "links": []any{map[string]any{"ref": "cypherlog:x:1", "relation": "about"}}}))
	r.mustOK("alex family", code, res, 201)
	alexFam := res["id"].(string)
	code, res = r.doAs(alexTok, "PATCH", "/entries/"+alexFam, map[string]any{"expected_revision": 1, "body": "edited by alex"})
	r.mustOK("alex patch", code, res, 200)
	code, got := r.do("GET", "/entries/"+localMedia, nil)
	r.mustOK("get local media", code, got, 200)
	code, res = r.doAs(alexTok, "PATCH", "/entries/"+localMedia, map[string]any{"expected_revision": 1,
		"transcript_corrections": map[string]any{localMediaID: "corrected by alex"}})
	r.mustOK("alex transcript correction", code, res, 200)

	// Promote the private entity link once both ends are archive-wide
	// (SCHEMA §8: POST .../entity-links/{id}/make-archive-wide).
	code, res = r.do("POST", "/entities/"+secret+"/make-archive-wide", nil)
	r.mustOK("promote secret", code, res, 200)
	if code, res := r.do("POST", "/entity-links/"+privLink+"/make-archive-wide", nil); code != 200 {
		t.Errorf("[RULE-2] promoting a private entity link -> %d %v, want 200", code, res)
	}

	// Read-only entries (SCHEMA §6 case 2): written by hand as if by a newer
	// build, then picked up by a restart. They must be indexed and survive a
	// rebuild exactly like everything else.
	ro1 := r.mustCreate(map[string]any{"visibility": "family", "title": "newer type", "entity_ids": []string{grandpa}})
	ro2 := r.mustCreate(map[string]any{"visibility": "private", "title": "schema v2", "entity_ids": []string{secret}})
	invStoreEditJSON(t, filepath.Join(r.archDir(), filepath.FromSlash(r.relOf(ro1))), func(m map[string]any) { m["type"] = "letter" })
	invStoreEditJSON(t, filepath.Join(r.archDir(), filepath.FromSlash(r.relOf(ro2))), func(m map[string]any) {
		m["schema_version"] = 2
		m["v2_field"] = map[string]any{"kept": true}
	})
	r.restart()
	if n := r.count(`SELECT count(*) FROM entries WHERE id IN (?,?)`, ro1, ro2); n != 2 {
		t.Errorf("[R4-S1] only %d of 2 read-only entries are indexed after restart", n)
	}

	// [RULE-23] the scenario must actually exercise every table it claims to.
	invStoreR4MinRows(t, r, "live == rebuilt rich scenario", map[string]int{
		"entries": 15, "entry_revisions": 22, "entities": 7, "entity_links": 4, "entity_same_as": 1, "shared_events": 3,
		"entry_entities": 10, "entry_world_pins": 2, "media_assets": 8, "archive_members": 2, "world_items": 2,
	})

	// --- The check: live DB vs rebuilt-from-disk DB, every [disk] table.
	n := r.assertLiveEqualsRebuilt("R2-C7")
	t.Logf("live vs rebuilt: %d differing rows across all [disk] tables", n)

	// --- And a restart on a clean tree must change nothing at all.
	before := invStoreSnapshot(t, r.db, true)
	seqBefore := r.meta("change_seq")
	rep := r.reconcile()
	if rep.EntriesSynced != 0 || rep.FoldersMoved != 0 {
		t.Errorf("[R3-L-churn] startup reconcile on a clean tree re-synced %d entries and moved %d folders (want 0, 0); warnings=%v", rep.EntriesSynced, rep.FoldersMoved, rep.Warnings)
	}
	invStoreDiff(t, "R3-L-churn", "BEFORE-RESTART", "AFTER-RESTART", before, invStoreSnapshot(t, r.db, true))
	if after := r.meta("change_seq"); after != seqBefore {
		t.Errorf("[R3-L-churn] change_seq moved across a no-op restart: %s -> %s", seqBefore, after)
	}
}
