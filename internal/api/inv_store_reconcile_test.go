package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

// invStoreBase is the content every crash case starts from.
type invStoreBase struct {
	grandpa, grandma string // archive-wide entities
	secret           string // sam's private entity
	evPub, evPriv    string // shared events
	fam, priv        string // entries
	worldItem        string
	extra            string // per-case scratch (e.g. a shared copy's ID)
}

func invStoreSetupBase(t *testing.T, r *invStoreRig) invStoreBase {
	t.Helper()
	var b invStoreBase
	b.worldItem = "0195a8b3-3333-7000-8000-0000000000f1"
	arch := r.archDir()
	_ = os.MkdirAll(filepath.Join(arch, "world", "1990"), 0o755)
	_ = os.WriteFile(filepath.Join(arch, "world", "1990", "1990-05-06.json"), []byte(fmt.Sprintf(`{"utc_date":"1990-05-06","updated_utc":"2026-01-01T00:00:00Z","items":[{"id":%q,"item_time":null,"adapter":"wikipedia_otd","edition":null,"topic":"world","headline":"H","summary":null,"ai_generated":false,"source_name":"W","source_url":null,"archive_url":null,"provenance":null}]}`, b.worldItem)), 0o644)
	if _, err := archive.Reindex(context.Background(), r.dataDir, r.db); err != nil {
		t.Fatal(err)
	}
	ent := func(name, vis string) string {
		code, res := r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": vis, "name": name})
		r.mustOK("entity "+name, code, res, 201)
		return res["id"].(string)
	}
	b.grandpa, b.grandma, b.secret = ent("Grandpa", "archive"), ent("Grandma", "archive"), ent("Secret", "private")
	ev := func(title, vis string) string {
		code, res := r.do("POST", "/shared-events", map[string]any{"visibility": vis, "title": title, "date_sort": "1990-05-06"})
		r.mustOK("event "+title, code, res, 201)
		return res["id"].(string)
	}
	b.evPub, b.evPriv = ev("Pub", "archive"), ev("Priv", "private")
	b.fam = r.mustCreate(map[string]any{"visibility": "family", "title": "fam", "entity_ids": []string{b.grandpa}, "shared_event_id": b.evPub,
		"media": []any{invStoreMedia("0195a8b3-1111-7000-8000-0000000000f1", "immich:asset:f1")}})
	b.priv = r.mustCreate(map[string]any{"visibility": "private", "title": "priv", "entity_ids": []string{b.secret}, "shared_event_id": b.evPriv})
	return b
}

// invStoreReadManifest loads an entry's current manifest for a simulated crash.
func invStoreReadManifest(t *testing.T, dir string) archive.EntryManifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "entry.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m archive.EntryManifest
	if err := archive.DecodeJSONUseNumber(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func invStoreTreeHash(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, rel := range invStoreListFiles(root) {
		b, _ := os.ReadFile(filepath.Join(root, rel))
		s := sha256.Sum256(b)
		out[rel] = hex.EncodeToString(s[:])
	}
	return out
}

// invStoreAssertStill restarts once more and requires that nothing changes:
// no DB rows (change_seq included), no files, no re-sync (INVARIANTS.md §1.5).
func (r *invStoreRig) assertStill(id string) {
	r.t.Helper()
	snap := invStoreSnapshot(r.t, r.db, true)
	seq := r.meta("change_seq")
	files := invStoreTreeHash(r.t, filepath.Join(r.absData, "archives"))
	rep := r.reconcile()
	if rep.EntriesSynced != 0 || rep.FoldersMoved != 0 || rep.TempFilesCleaned != 0 {
		r.t.Errorf("[%s] second restart was not a no-op: synced=%d moved=%d cleaned=%d warnings=%v", id, rep.EntriesSynced, rep.FoldersMoved, rep.TempFilesCleaned, rep.Warnings)
	}
	invStoreDiff(r.t, id, "RESTART-1", "RESTART-2", snap, invStoreSnapshot(r.t, r.db, true))
	if s := r.meta("change_seq"); s != seq {
		r.t.Errorf("[%s] change_seq moved on a no-op restart: %s -> %s", id, seq, s)
	}
	after := invStoreTreeHash(r.t, filepath.Join(r.absData, "archives"))
	var changed []string
	for k, v := range files {
		if after[k] != v {
			changed = append(changed, k)
		}
	}
	for k := range after {
		if _, ok := files[k]; !ok {
			changed = append(changed, k)
		}
	}
	sort.Strings(changed)
	if len(changed) > 0 {
		r.t.Errorf("[%s] second restart rewrote files on disk: %v", id, changed)
	}
}

// TestInvStoreReconcileConvergesEntries: for each crash point in an entry
// write (disk done, DB not), the next start must bring the DB exactly in line
// with disk (live == rebuilt, every table) and a second start must change
// nothing (R1-#11, R2-B6, R2-C4, R3-N7, R3-N8).
func TestInvStoreReconcileConvergesEntries(t *testing.T) {
	type crash struct {
		id    string
		do    func(t *testing.T, r *invStoreRig, b *invStoreBase)
		after func(t *testing.T, r *invStoreRig, b *invStoreBase)
	}
	cases := map[string]crash{
		// PATCH: entry.json renamed, DB commit lost. Changes columns the old reconcile ignored.
		"revise-mentions-type-location-links": {id: "R2-B6", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			dir := r.entryDir(b.fam)
			m := invStoreReadManifest(t, dir)
			m.EntityIDs = []string{b.grandma}
			m.Type = "photo"
			lat, lon := 10.0, 20.0
			m.Location.Lat, m.Location.Lon = &lat, &lon
			m.Links = []archive.RecordLink{{Ref: "cypherlog:project:7", Relation: "about"}}
			m.Tags = []string{"crash"}
			if _, err := archive.ReviseEntry(dir, m, 1); err != nil {
				t.Fatal(err)
			}
		}},
		// PATCH narrowing: crash after the rename, before the folder move.
		"narrow-before-move": {id: "R1-#11", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			dir := r.entryDir(b.fam)
			m := invStoreReadManifest(t, dir)
			m.Visibility = "private"
			if _, err := archive.ReviseEntry(dir, m, 1); err != nil {
				t.Fatal(err)
			}
		}, after: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			if rel := r.relOf(b.fam); !strings.HasPrefix(rel, "private/sam/") {
				t.Errorf("[R1-#11] narrowed entry still in %s after restart", rel)
			}
			if n := r.count(`SELECT count(*) FROM entry_removals WHERE entry_id=? AND reason='narrowed'`, b.fam); n != 1 {
				t.Errorf("[R1-#11] restart after a narrowing crash recorded %d 'narrowed' removals for sync clients, want 1", n)
			}
		}},
		// PATCH narrowing: crash after the move, before the DB commit.
		"narrow-after-move": {id: "R1-#11", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			dir := r.entryDir(b.fam)
			m := invStoreReadManifest(t, dir)
			m.Visibility = "private"
			if _, err := archive.ReviseEntry(dir, m, 1); err != nil {
				t.Fatal(err)
			}
			if _, err := archive.MoveEntryForVisibility(r.archDir(), dir, "private", "sam"); err != nil {
				t.Fatal(err)
			}
		}},
		// POST: folder written, DB insert lost.
		"create-disk-only": {id: "R1-#11", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			title := "disk only"
			m := archive.EntryManifest{ArchiveID: r.archID, Type: "text", Provenance: "typed", OwnerUsername: "sam", Visibility: "family",
				Revision: archive.RevisionInfo{CreatedUTC: "2026-01-01T00:00:00Z", CreatedByUsername: "sam"},
				Times:    archive.TimesInfo{RecordedUTC: "2026-01-01T00:00:00Z", RecordedTimezone: "UTC", DateAbout: archive.DateAbout{DateSort: "1990-05-06", DateStart: "1990-05-06", DateEnd: "1990-05-06", Precision: "exact", Timezone: "UTC"}},
				Title:    &title, EntityIDs: []string{b.grandpa}}
			if _, _, err := archive.WriteNewEntry(r.archDir(), m, archive.EntryState{}); err != nil {
				t.Fatal(err)
			}
		}},
		// Soft delete / restore / pin: entry.state.json written, DB update lost.
		"soft-delete-state-only": {id: "R2-B6", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			ts := "2026-02-02T00:00:00Z"
			if err := archive.UpdateEntryStateAtomic(nil, r.entryDir(b.fam), b.fam, func(st *archive.EntryState) error { st.DeletedUTC = &ts; return nil }); err != nil {
				t.Fatal(err)
			}
		}},
		"restore-state-only": {id: "R2-B6", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			code, res := r.do("DELETE", "/entries/"+b.fam, nil)
			r.mustOK("soft delete", code, res, 204)
			if err := archive.UpdateEntryStateAtomic(nil, r.entryDir(b.fam), b.fam, func(st *archive.EntryState) error { st.DeletedUTC = nil; return nil }); err != nil {
				t.Fatal(err)
			}
		}},
		"pin-state-only": {id: "R2-B6", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			if err := archive.UpdateEntryStateAtomic(nil, r.entryDir(b.fam), b.fam, func(st *archive.EntryState) error {
				st.WorldPins = append(st.WorldPins, archive.WorldPin{WorldItemID: b.worldItem, UTCDate: "1990-05-06", PinnedByUsername: "sam", PinnedUTC: "2026-02-02T00:00:00Z"})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}},
		"unpin-state-only": {id: "R2-B6", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			code, res := r.do("POST", "/entries/"+b.fam+"/pins", map[string]any{"world_item_id": b.worldItem})
			r.mustOK("pin", code, res, 201)
			if err := archive.UpdateEntryStateAtomic(nil, r.entryDir(b.fam), b.fam, func(st *archive.EntryState) error { st.WorldPins = nil; return nil }); err != nil {
				t.Fatal(err)
			}
		}},
		// Hard delete: renamed to .trash-<id>, DB delete lost -> rename back.
		"hard-delete-uncommitted": {id: "R2-C4", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			dir := r.entryDir(b.fam)
			if err := os.Rename(dir, filepath.Join(filepath.Dir(dir), ".trash-"+b.fam)); err != nil {
				t.Fatal(err)
			}
		}, after: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			if code, _ := r.do("GET", "/entries/"+b.fam, nil); code != 200 {
				t.Errorf("[R2-C4] uncommitted hard delete: GET after restart -> %d, want 200", code)
			}
		}},
		// Hard delete: DB committed, process died before removing .trash-<id>.
		"hard-delete-committed-trash-left": {id: "R2-C4", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			dir := r.entryDir(b.fam)
			trash := filepath.Join(filepath.Dir(dir), ".trash-"+b.fam)
			invStoreCopyTree(t, dir, trash)
			code, res := r.do("DELETE", "/entries/"+b.fam+"?hard=true", nil)
			r.mustOK("hard delete", code, res, 204)
		}, after: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			if n := r.count(`SELECT count(*) FROM entries WHERE id=?`, b.fam); n != 0 {
				t.Errorf("[R2-C4] committed hard delete came back after restart")
			}
		}},
		// R3-N7: share, hard-delete the source, crash mid-PATCH on the copy.
		"orphan-shared-from-crash-patch": {id: "R3-N7", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			code, res := r.do("POST", "/entries/"+b.priv+"/share", map[string]any{"expected_revision": 1})
			r.mustOK("share", code, res, 201)
			cp := res["id"].(string)
			code, res = r.do("DELETE", "/entries/"+b.priv+"?hard=true", nil)
			r.mustOK("hard delete source", code, res, 204)
			dir := r.entryDir(cp)
			m := invStoreReadManifest(t, dir)
			ti := "edited before crash"
			m.Title = &ti
			if _, err := archive.ReviseEntry(dir, m, 1); err != nil {
				t.Fatal(err)
			}
			b.extra = cp
		}, after: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			cp := b.extra
			var rev int
			_ = r.db.QueryRow(`SELECT current_revision FROM entries WHERE id=?`, cp).Scan(&rev)
			if rev != 2 {
				t.Errorf("[R3-N7] shared copy stuck at DB revision %d after restart (disk is at 2)", rev)
			}
			if code, res := r.do("PATCH", "/entries/"+cp, map[string]any{"expected_revision": 2, "title": "next"}); code != 200 {
				t.Errorf("[R3-N7] PATCH on the repaired copy -> %d %v", code, res)
			}
		}},
		// R3-N7/N8: an entry on disk mentions an entity that only reached disk.
		"mention-disk-only-entity": {id: "R3-N8", do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			ent := archive.EntityManifest{ID: "0195a8b3-2222-7000-8000-0000000000e1", Kind: "person", Visibility: "archive", Name: "Disk Only", CreatedUTC: "2026-01-01T00:00:00Z"}
			if err := archive.AddEntityOnDisk(nil, r.archDir(), ent); err != nil {
				t.Fatal(err)
			}
			dir := r.entryDir(b.fam)
			m := invStoreReadManifest(t, dir)
			m.EntityIDs = []string{b.grandpa, ent.ID}
			if _, err := archive.ReviseEntry(dir, m, 1); err != nil {
				t.Fatal(err)
			}
		}, after: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			if n := r.count(`SELECT count(*) FROM entry_entities WHERE entry_id=? AND entity_id='0195a8b3-2222-7000-8000-0000000000e1'`, b.fam); n != 1 {
				t.Errorf("[R3-N8] mention of the disk-only entity missing after restart")
			}
		}},
	}
	names := make([]string, 0, len(cases))
	for k := range cases {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		c := cases[name]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := invStoreNewRig(t)
			b := invStoreSetupBase(t, r)
			c.do(t, r, &b)
			r.restart()
			r.assertLiveEqualsRebuilt(c.id)
			if c.after != nil {
				c.after(t, r, &b)
			}
			r.assertStill("R3-L-churn")
		})
	}
}

// TestInvStoreReconcileConvergesCatalog: a crash between an entities.json /
// shared-event disk write and its DB commit must be repaired at startup, for
// archive-wide and private files alike (R3-N8, R2-C8).
func TestInvStoreReconcileConvergesCatalog(t *testing.T) {
	sam := "sam"
	cases := map[string]struct {
		do    func(t *testing.T, r *invStoreRig, b *invStoreBase)
		after func(t *testing.T, r *invStoreRig, b *invStoreBase)
	}{
		"entity-archive-disk-only": {do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			_ = archive.AddEntityOnDisk(nil, r.archDir(), archive.EntityManifest{ID: "0195a8b3-2222-7000-8000-0000000000d1", Kind: "person", Visibility: "archive", Name: "Disk A", CreatedByUsername: &sam, CreatedUTC: "2026-01-01T00:00:00Z"})
		}, after: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			code, res := r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "entity_ids": []string{"0195a8b3-2222-7000-8000-0000000000d1"}}))
			if code != 201 {
				t.Errorf("[R3-N8] new entries cannot mention an entity that reached disk before the crash: %d %v", code, res)
			}
		}},
		"entity-private-disk-only": {do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			_ = archive.AddEntityOnDisk(nil, r.archDir(), archive.EntityManifest{ID: "0195a8b3-2222-7000-8000-0000000000d2", Kind: "person", Visibility: "private", OwnerUsername: &sam, Name: "Disk P", CreatedByUsername: &sam, CreatedUTC: "2026-01-01T00:00:00Z"})
		}},
		"shared-event-disk-only": {do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			_ = archive.AddSharedEventOnDisk(nil, r.archDir(), archive.SharedEventManifest{ID: "0195a8b3-2222-7000-8000-0000000000d3", Visibility: "archive", Title: "Disk ev", DateSort: "1990-05-06", DateStart: "1990-05-06", DateEnd: "1990-05-06", DatePrecision: "exact", CreatedByUsername: &sam})
		}},
		"entity-link-disk-only": {do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			_ = archive.AddEntityLinkOnDisk(nil, r.archDir(), "", archive.EntityLinkManifest{ID: "0195a8b3-2222-7000-8000-0000000000d4", FromEntityID: b.grandpa, ToEntityID: b.grandma, Relation: "spouse_of"})
		}},
		"promote-entity-disk-only": {do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			if err := archive.PromoteEntityOnDisk(nil, r.archDir(), "sam", b.secret); err != nil {
				t.Fatal(err)
			}
		}, after: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			if code, res := r.do("POST", "/entities/"+b.secret+"/make-archive-wide", nil); code != 200 {
				t.Errorf("[R3-N8] retrying make-archive-wide after a promote crash -> %d %v (stuck forever)", code, res)
			}
		}},
		"promote-event-disk-only": {do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			if err := archive.PromoteSharedEventOnDisk(nil, r.archDir(), "sam", b.evPriv); err != nil {
				t.Fatal(err)
			}
		}, after: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			if code, res := r.do("POST", "/shared-events/"+b.evPriv+"/make-archive-wide", nil); code != 200 {
				t.Errorf("[R3-N8] retrying shared-event make-archive-wide after a promote crash -> %d %v", code, res)
			}
		}},
		// Crash between the two promote file writes: item in both files.
		"promote-entity-half-written": {do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			privP := filepath.Join(r.archDir(), "private", "sam", "entities.json")
			before, _ := os.ReadFile(privP)
			if err := archive.PromoteEntityOnDisk(nil, r.archDir(), "sam", b.secret); err != nil {
				t.Fatal(err)
			}
			_ = os.WriteFile(privP, before, 0o644)
		}},
		"same-as-disk-only": {do: func(t *testing.T, r *invStoreRig, b *invStoreBase) {
			invStoreEditJSON(t, filepath.Join(r.archDir(), "entities.json"), func(m map[string]any) {
				m["entity_same_as"] = []any{map[string]any{"entity_id": b.grandpa, "same_as_entity_id": b.grandma}}
			})
		}},
	}
	names := make([]string, 0, len(cases))
	for k := range cases {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		c := cases[name]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := invStoreNewRig(t)
			b := invStoreSetupBase(t, r)
			c.do(t, r, &b)
			r.restart()
			r.assertLiveEqualsRebuilt("R3-N8")
			if c.after != nil {
				c.after(t, r, &b)
			}
			r.assertStill("R3-L-churn")
		})
	}
}

// TestInvStoreReconcileNoChurnOnDuplicateArrays: duplicate array items must be
// refused on write, and if an importer wrote them anyway, restarts must not
// re-index and bump change_seq forever (round-3 lower item "Reconcile churn").
func TestInvStoreReconcileNoChurnOnDuplicateArrays(t *testing.T) {
	r := invStoreNewRig(t)
	b := invStoreSetupBase(t, r)
	code, res := r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "dups", "entity_ids": []string{b.grandpa, b.grandpa}}))
	if code != 400 {
		t.Errorf("[R3-L-churn] POST with entity_ids [X,X] -> %d %v, want 400", code, res["error"])
	}
	code, res = r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "dup links",
		"links": []any{map[string]any{"ref": "cypherlog:p:1", "relation": "about"}, map[string]any{"ref": "cypherlog:p:1", "relation": "about"}}}))
	if code != 400 {
		t.Errorf("[R3-L-churn] POST with duplicate links -> %d %v, want 400", code, res["error"])
	}
	code, res = r.do("PATCH", "/entries/"+b.fam, map[string]any{"expected_revision": 1, "entity_ids": []string{b.grandma, b.grandma}})
	if code != 400 {
		t.Errorf("[R3-L-churn] PATCH with entity_ids [X,X] -> %d %v, want 400", code, res["error"])
	}

	// An importer (or an older build) wrote duplicates directly to disk.
	for _, id := range []string{b.fam, b.priv} {
		dir := r.entryDir(id)
		invStoreEditJSON(t, filepath.Join(dir, "entry.json"), func(m map[string]any) {
			ids, _ := m["entity_ids"].([]any)
			if len(ids) > 0 {
				m["entity_ids"] = append(ids, ids[0])
			}
			m["links"] = []any{map[string]any{"ref": "cypherlog:p:9", "relation": "about"}, map[string]any{"ref": "cypherlog:p:9", "relation": "about"}}
		})
	}
	r.restart()
	r.assertLiveEqualsRebuilt("R2-B6")
	r.assertStill("R3-L-churn")
}
