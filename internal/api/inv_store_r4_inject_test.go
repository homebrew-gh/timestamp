package api

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
)

// invStoreR4Op is one API write path driven under failure injection.
type invStoreR4Op struct {
	name string
	// tables the write must reach in SQLite: injecting a failure into any of
	// them must make the request fail.
	must []string
	// alwaysRefused ops are invalid requests (e.g. widening via PATCH): they
	// must fail with no trigger at all and still leave disk untouched.
	alwaysRefused bool
	do            func(r *invStoreRig, b invStoreR4Base, alexTok string) (int, map[string]any)
}

var invStoreR4InjectTables = []string{"entries", "entry_revisions", "entities", "shared_events", "entity_links", "entry_world_pins", "world_adapters", "record_links"}

func invStoreR4Ops() []invStoreR4Op {
	ent := []string{"entries", "entry_revisions"}
	return []invStoreR4Op{
		{name: "create-family", must: ent, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "family", "title": "new", "entity_ids": []string{b.grandpa}, "shared_event_id": b.evPub,
				"media": []any{invStoreMedia("0195a8b3-1111-7000-8000-0000000004b1", "immich:asset:4b1")}}))
		}},
		{name: "create-private", must: ent, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entries", invStoreEntry(map[string]any{"visibility": "private", "title": "new private", "entity_ids": []string{b.secret}, "shared_event_id": b.evPriv}))
		}},
		{name: "patch-content", must: ent, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("PATCH", "/entries/"+b.fam, map[string]any{"expected_revision": 1, "title": "edited", "entity_ids": []string{b.grandma}, "tags": []string{"x"}})
		}},
		{name: "patch-narrow-family-to-private", must: ent, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("PATCH", "/entries/"+b.fam, map[string]any{"expected_revision": 1, "visibility": "private"})
		}},
		{name: "patch-narrow-after-death-to-private", must: ent, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("PATCH", "/entries/"+b.leg, map[string]any{"expected_revision": 1, "visibility": "private"})
		}},
		{name: "patch-widen-refused", alwaysRefused: true, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("PATCH", "/entries/"+b.priv, map[string]any{"expected_revision": 1, "visibility": "family"})
		}},
		{name: "draft-done-create", must: ent, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/drafts/"+b.draftCreate+"/done", nil)
		}},
		{name: "draft-done-revise", must: ent, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/drafts/"+b.draftRevise+"/done", nil)
		}},
		{name: "share", must: ent, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entries/"+b.priv+"/share", map[string]any{"expected_revision": 1})
		}},
		{name: "re-share", must: ent, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entries/"+b.src+"/share", map[string]any{"expected_revision": 2})
		}},
		{name: "soft-delete", must: []string{"entries"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("DELETE", "/entries/"+b.fam, nil)
		}},
		{name: "hard-delete", must: []string{"entries"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("DELETE", "/entries/"+b.fam+"?hard=true", nil)
		}},
		{name: "restore", must: []string{"entries"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entries/"+b.del+"/restore", nil)
		}},
		{name: "pin-add", must: []string{"entry_world_pins"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entries/"+b.fam+"/pins", map[string]any{"world_item_id": b.worldItem2})
		}},
		{name: "pin-remove", must: []string{"entry_world_pins"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("DELETE", "/entries/"+b.pinned+"/pins/"+b.worldItem1, nil)
		}},
		{name: "transcript-correction", must: ent, do: func(r *invStoreRig, b invStoreR4Base, alexTok string) (int, map[string]any) {
			return r.doAs(alexTok, "PATCH", "/entries/"+b.local, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{b.localMedia: "corrected by alex"}})
		}},
		{name: "entity-create-archive", must: []string{"entities"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "New Person", "external_id": "gedcom:@I9@"})
		}},
		{name: "entity-create-private", must: []string{"entities"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entities", map[string]any{"kind": "place", "visibility": "private", "name": "Hideout"})
		}},
		{name: "entity-promote", must: []string{"entities"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entities/"+b.secret+"/make-archive-wide", nil)
		}},
		{name: "entity-colour", must: []string{"entities"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("PATCH", "/entities/"+b.grandpa, map[string]any{"color": "#0E7490"})
		}},
		{name: "entity-claim", must: []string{"entities"}, do: func(r *invStoreRig, b invStoreR4Base, alexTok string) (int, map[string]any) {
			return r.doAs(alexTok, "POST", "/entities/"+b.grandpa+"/claim", nil)
		}},
		{name: "entity-unclaim", must: []string{"entities"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("DELETE", "/entities/"+b.grandma+"/claim", nil)
		}},
		{name: "entity-link", must: []string{"entity_links"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entity-links", map[string]any{"from_entity_id": b.grandpa, "to_entity_id": b.grandma, "relation": "spouse_of"})
		}},
		{name: "entity-link-promote", must: []string{"entity_links"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entity-links/"+b.privLink+"/make-archive-wide", nil)
		}},
		{name: "shared-event-create", must: []string{"shared_events"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/shared-events", map[string]any{"visibility": "archive", "title": "Reunion", "date_sort": "1991-01-01"})
		}},
		{name: "shared-event-promote", must: []string{"shared_events"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/shared-events/"+b.evPriv+"/make-archive-wide", nil)
		}},
		// SCHEMA §12.4: links on people and events, and edits to them.
		{name: "entity-edit", must: []string{"entities"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("PATCH", "/entities/"+b.grandpa, map[string]any{"name": "Grandpa Arthur", "notes": "Worked at the mill"})
		}},
		{name: "shared-event-edit", must: []string{"shared_events"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("PATCH", "/shared-events/"+b.evPub, map[string]any{"title": "Renamed", "summary": "s"})
		}},
		{name: "entity-ref-link-add", must: []string{"record_links"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/entities/"+b.grandpa+"/links", map[string]any{"ref": "cypherlog:project:9", "relation": "about"})
		}},
		{name: "entity-ref-link-remove", must: []string{"record_links"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("DELETE", "/entities/"+b.grandpa+"/links?ref=cypherlog%3Aproject%3A1", nil)
		}},
		{name: "event-ref-link-add", must: []string{"record_links"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("POST", "/shared-events/"+b.evPub+"/links", map[string]any{"ref": "timestamp:entity:" + b.grandpa, "relation": "about"})
		}},
		{name: "event-ref-link-remove", must: []string{"record_links"}, do: func(r *invStoreRig, b invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("DELETE", "/shared-events/"+b.evPub+"/links?ref=fiatlife%3Abudget%3A1", nil)
		}},
		{name: "world-adapters-put", must: []string{"world_adapters"}, do: func(r *invStoreRig, _ invStoreR4Base, _ string) (int, map[string]any) {
			return r.do("PUT", "/world/adapters", map[string]any{"adapters": []any{
				map[string]any{"adapter": "rss", "enabled": true, "config": map[string]any{"url": "https://example.com/feed.xml"}},
			}})
		}},
	}
}

// invStoreR4BuildTemplate builds the failure-injection template archive and
// checks that it is itself consistent and rich enough (rule 23).
func invStoreR4BuildTemplate(t *testing.T) (*invStoreR4Template, invStoreR4Base) {
	t.Helper()
	r := invStoreNewRig(t)
	b, alexTok := invStoreR4SetupBase(t, r)
	// Sam's "this is me" link (SCHEMA §11.6), so the unclaim op has one to remove.
	if code, res := r.do("POST", "/entities/"+b.grandma+"/claim", nil); code != 200 {
		t.Fatalf("template: claim grandma -> %d %v", code, res)
	}
	// Links on a person and an event (SCHEMA §12.4), so the remove ops have one each.
	if code, res := r.do("POST", "/entities/"+b.grandpa+"/links", map[string]any{"ref": "cypherlog:project:1"}); code != 201 {
		t.Fatalf("template: link grandpa -> %d %v", code, res)
	}
	if code, res := r.do("POST", "/shared-events/"+b.evPub+"/links", map[string]any{"ref": "fiatlife:budget:1"}); code != 201 {
		t.Fatalf("template: link event -> %d %v", code, res)
	}
	if n := r.assertLiveEqualsRebuilt("RULE-2"); n > 0 {
		t.Fatalf("[RULE-2] the failure-injection template is not live == rebuilt before any injection (%d rows)", n)
	}
	invStoreR4MinRows(t, r, "failure-injection template", map[string]int{
		"entries": 8, "entry_revisions": 9, "entities": 3, "shared_events": 2, "entry_world_pins": 1, "media_assets": 3, "entry_entities": 3, "record_links": 2,
	})
	return invStoreR4Capture(t, r, alexTok), b
}

// TestInvStoreFailureInjectionDiskUnchanged is the failure-injection mode
// (INVARIANTS.md §1.3 and §4.23): for every API write path, and one table at
// a time, a SQLite trigger makes the database step fail. The request must
// fail, the whole archives/ tree must be byte-identical to before (moves,
// media links, state files and half-built shared copies included), and after
// the trigger is dropped the live DB must equal a rebuild from disk, both
// before and after a restart. With no trigger, every op must succeed, which
// proves the matrix exercises real writes (rule 23).
func TestInvStoreFailureInjectionDiskUnchanged(t *testing.T) {
	tm, base := invStoreR4BuildTemplate(t)
	ops := invStoreR4Ops()
	var mu sync.Mutex
	ran, injectedFailures := 0, 0
	t.Cleanup(func() {
		mustPairs := 0
		for _, op := range ops {
			mustPairs += len(op.must)
		}
		if t.Failed() {
			return
		}
		if ran < len(ops)*(len(invStoreR4InjectTables)+1) || injectedFailures < mustPairs {
			t.Errorf("[RULE-23] failure-injection matrix ran %d cases with %d injected failures; want %d cases and at least %d failures",
				ran, injectedFailures, len(ops)*(len(invStoreR4InjectTables)+1), mustPairs)
		}
	})
	for _, op := range ops {
		for _, table := range append([]string{"none"}, invStoreR4InjectTables...) {
			op, table := op, table
			t.Run(op.name+"/"+table, func(t *testing.T) {
				t.Parallel()
				r := tm.clone(t)
				arch := filepath.Join(r.absData, "archives")
				must := false
				for _, m := range op.must {
					must = must || m == table
				}
				before := invStoreR4TreeSig(t, arch)
				var drop func()
				if table != "none" {
					drop = invStoreR4Inject(t, r, table)
				}
				code, res := op.do(r, base, tm.alexTok)
				if drop != nil {
					drop()
				}
				ok := code >= 200 && code < 300
				mu.Lock()
				ran++
				if must && !ok {
					injectedFailures++
				}
				mu.Unlock()
				switch {
				case table == "none" && op.alwaysRefused:
					if ok {
						t.Errorf("[RULE-11] %s was accepted (%d %v); widening must go through share", op.name, code, res)
					}
				case table == "none":
					if !ok {
						t.Errorf("[RULE-23] %s failed with no injected failure (%d %v): the matrix would exercise nothing", op.name, code, res)
					}
				case must && ok:
					t.Errorf("[RULE-23] %s succeeded (%d) although every write to %s failed: the write never reached %s, or a DB error was swallowed", op.name, code, table, table)
				}
				if !ok {
					if d := invStoreR4TreeDiff(before, invStoreR4TreeSig(t, arch)); len(d) > 0 {
						t.Errorf("[RULE-3] %s failed (%d %v) with the DB step failing on %s, but archives/ changed: %s",
							op.name, code, res["error"], table, strings.Join(d, ", "))
					}
				}
				if !ok || table == "none" {
					if n := r.assertLiveEqualsRebuilt("RULE-3"); n > 0 {
						t.Logf("[RULE-3] %s/%s: %d rows differ between the live DB and disk right after the failed write (before any restart)", op.name, table, n)
					}
					r.restart()
					if n := r.assertLiveEqualsRebuilt("RULE-2"); n > 0 {
						t.Logf("[RULE-2] %s/%s: %d rows differ after dropping the trigger and restarting", op.name, table, n)
					}
				}
			})
		}
	}
}

// TestInvStoreFailureInjectionCoversEveryWritePath: the op table above must
// name every write route in the API (a new writer must be added to the
// failure-injection matrix). Write routes are discovered from the route
// table so a new one fails here by default (rule 23).
func TestInvStoreFailureInjectionCoversEveryWritePath(t *testing.T) {
	covered := map[string]bool{ // "METHOD pattern" of write routes the matrix drives
		"POST /api/v1/archives/{slug}/entries":                              true,
		"PATCH /api/v1/archives/{slug}/entries/{id}":                        true,
		"DELETE /api/v1/archives/{slug}/entries/{id}":                       true,
		"POST /api/v1/archives/{slug}/entries/{id}/restore":                 true,
		"POST /api/v1/archives/{slug}/entries/{id}/share":                   true,
		"POST /api/v1/archives/{slug}/drafts/{id}/done":                     true,
		"POST /api/v1/archives/{slug}/entries/{id}/pins":                    true,
		"DELETE /api/v1/archives/{slug}/entries/{id}/pins/{worldItemId}":    true,
		"POST /api/v1/archives/{slug}/entities":                             true,
		"POST /api/v1/archives/{slug}/entities/{id}/make-archive-wide":      true,
		"PATCH /api/v1/archives/{slug}/entities/{id}":                       true,
		"POST /api/v1/archives/{slug}/entities/{id}/claim":                  true,
		"DELETE /api/v1/archives/{slug}/entities/{id}/claim":                true,
		"POST /api/v1/archives/{slug}/entity-links":                         true,
		"POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide":  true,
		"POST /api/v1/archives/{slug}/shared-events":                        true,
		"POST /api/v1/archives/{slug}/shared-events/{id}/make-archive-wide": true,
		"PUT /api/v1/archives/{slug}/world/adapters":                        true,
		"PATCH /api/v1/archives/{slug}/shared-events/{id}":                  true,
		"POST /api/v1/archives/{slug}/entities/{id}/links":                  true,
		"DELETE /api/v1/archives/{slug}/entities/{id}/links":                true,
		"POST /api/v1/archives/{slug}/shared-events/{id}/links":             true,
		"DELETE /api/v1/archives/{slug}/shared-events/{id}/links":           true,
	}
	// Write routes that never touch archives/ (DB-only state, auth, exports
	// into exports/), so a DB failure cannot leave disk half-written. A route
	// that does write archives/ must not be listed here.
	dbOnly := map[string]bool{
		"POST /api/v1/archives":                             true, // creates a new archive folder (covered by TestInvStorePathTraversalRefused)
		"PUT /api/v1/archives/{slug}/preferences":           true,
		"PUT /api/v1/archives/{slug}/display-defaults":      true,
		"POST /api/v1/archives/{slug}/export/folder":        true,
		"POST /api/v1/archives/{slug}/invitations":          true,
		"DELETE /api/v1/archives/{slug}/invitations/{id}":   true,
		"POST /api/v1/archives/{slug}/drafts":               true,
		"PUT /api/v1/archives/{slug}/drafts/{id}":           true,
		"DELETE /api/v1/archives/{slug}/drafts/{id}":        true,
		"POST /api/v1/archives/{slug}/uploads":              true, // writes staging/uploads/, never archives/
		"PATCH /api/v1/archives/{slug}/uploads/{uploadId}":  true, // writes staging/uploads/, never archives/
		"DELETE /api/v1/archives/{slug}/uploads/{uploadId}": true, // deletes staging/uploads/ or DB row, never entry media in archives/
	}
	src := invStoreR4ReadServerRoutes(t)
	var missing []string
	for _, rt := range src {
		parts := strings.SplitN(rt, " ", 2)
		if len(parts) != 2 || parts[0] == "GET" || parts[0] == "HEAD" {
			continue
		}
		if !strings.HasPrefix(parts[1], "/api/v1/archives") {
			continue // account/auth routes: covered by the auth suite
		}
		if !covered[rt] && !dbOnly[rt] {
			missing = append(missing, rt)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("[RULE-23] archive write routes not in the failure-injection matrix (add them to invStoreR4Ops): %v", missing)
	}
	if n := len(invStoreR4Ops()); n < len(covered) {
		t.Errorf("[RULE-23] failure-injection matrix has %d ops for %d covered write routes", n, len(covered))
	}
}

// invStoreR4ReadServerRoutes returns every "METHOD /path" registered with
// HandleFunc in the api package's non-test sources.
func invStoreR4ReadServerRoutes(t *testing.T) []string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(here), "*.go"))
	re := regexp.MustCompile(`HandleFunc\("([A-Z]+ /api/[^"]+)"`)
	seen := map[string]bool{}
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
	}
	if len(out) < 20 {
		t.Fatalf("[RULE-23] found only %d routes in the api sources; the route scan is broken", len(out))
	}
	sort.Strings(out)
	return out
}
