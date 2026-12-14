package api

// INVARIANTS.md #8 "Hidden is the same as missing" — permanent sweep.
//
// For every caller who must not see a record, every route that takes an ID or
// a reference must answer exactly what it answers for an ID that never
// existed: same status, same body (after substituting the probe value and
// masking fresh UUIDs/timestamps). Violations are reported with t.Errorf so a
// single run lists all of them. TestInvPrivSweepCoversEveryRoute fails if
// server.go grows an archive-scoped ID-taking route this sweep doesn't drive.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

type invPrivCaller struct {
	name string
	tok  string
	kind string // "member" (contributor), "reader", "famtok" (owner's family-only token), "mcp" (owner's read+draft mcp token)
}

func (c invPrivCaller) ownerToken() bool { return c.kind == "famtok" || c.kind == "mcp" }

type invPrivTarget struct {
	name   string // private, after_death, future_unlock, softdel_private, private_entity, private_event, private_draft
	kind   string // entry, entity, event, draft
	id     string
	ext    string
	marker string
}

func (tg invPrivTarget) fakeID() string {
	switch tg.kind {
	case "entity":
		return invPrivFakeEntityID
	case "event":
		return invPrivFakeEventID
	case "draft":
		return invPrivFakeDraftID
	}
	return invPrivFakeEntryID
}

type invPrivSweepFixture struct {
	archEntID    string
	alexFamEntry string
	samFamEntry  string
	worldItem    string
	fresh        int
}

func (fx *invPrivSweepFixture) ownEntry(c invPrivCaller) string {
	if c.kind == "member" {
		return fx.alexFamEntry
	}
	return fx.samFamEntry
}

func (fx *invPrivSweepFixture) freshExt() string {
	fx.fresh++
	return fmt.Sprintf("invpriv:fresh:%06d", fx.fresh)
}

type invPrivRoute struct {
	name    string
	keys    []string // server.go patterns this route drives
	kinds   []string // target kinds it applies to
	useExt  bool     // probe is the target's external_id rather than its ID
	finding func(c invPrivCaller) string
	run     func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string)
}

const invPrivA = "/api/v1/archives/{slug}"

func invPrivFind(ownerTok, other string) func(c invPrivCaller) string {
	return func(c invPrivCaller) string {
		if c.ownerToken() {
			return ownerTok
		}
		return other
	}
}

func invPrivFixed(id string) func(invPrivCaller) string {
	return func(invPrivCaller) string { return id }
}

func invPrivTimes() map[string]any {
	return invPrivDateAbout(map[string]any{"date_sort": "2001-02-03"})
}

// invPrivSweepRoutes lists every ID/reference route the sweep drives, in an
// order that puts destructive calls last.
func invPrivSweepRoutes() []invPrivRoute {
	entry := []string{"entry"}
	entity := []string{"entity"}
	event := []string{"event"}
	draft := []string{"draft"}
	entryFind := invPrivFind("R1-#14", "R1-#15")
	refFind := invPrivFind("R2-B12", "R1-#15")
	createRef := func(field string, vis string, asList bool) func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
		return func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
			var v any = probe
			if asList {
				v = []string{probe}
			}
			return e.raw("POST", "/entries", c.tok, map[string]any{"visibility": vis, "title": "probe", field: v, "times": invPrivTimes()})
		}
	}
	patchOwnRef := func(field string, asList bool) func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
		return func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
			own := fx.ownEntry(c)
			var v any = probe
			if asList {
				v = []string{probe}
			}
			return e.raw("PATCH", "/entries/"+own, c.tok, map[string]any{"expected_revision": e.currentRev(own), field: v})
		}
	}
	doneRef := func(field string, asList bool) func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
		return func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
			var v any = probe
			if asList {
				v = []string{probe}
			}
			code, body := e.raw("POST", "/drafts", c.tok, map[string]any{"record_type": "entry", "content": map[string]any{"visibility": "family", "title": "probe", field: v, "times": invPrivTimes()}})
			if code != 201 {
				return code, body
			}
			var d map[string]any
			_ = json.Unmarshal([]byte(body), &d)
			id, _ := d["id"].(string)
			return e.raw("POST", "/drafts/"+id+"/done", c.tok, nil)
		}
	}
	return []invPrivRoute{
		// ---- entry IDs ----
		{name: "GET entries/{id}", keys: []string{"GET " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("GET", "/entries/"+p, c.tok, nil)
			}},
		{name: "PATCH entries/{id} content", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("PATCH", "/entries/"+p, c.tok, map[string]any{"expected_revision": 1, "title": "x"})
			}},
		{name: "PATCH entries/{id} visibility", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("PATCH", "/entries/"+p, c.tok, map[string]any{"expected_revision": 1, "visibility": "family"})
			}},
		{name: "PATCH entries/{id} transcript", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("PATCH", "/entries/"+p, c.tok, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{invPrivFakeEntityID: "y"}})
			}},
		{name: "POST entries/{id}/share", keys: []string{"POST " + invPrivA + "/entries/{id}/share"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/entries/"+p+"/share", c.tok, map[string]any{"expected_revision": 1})
			}},
		{name: "POST entries/{id}/pins", keys: []string{"POST " + invPrivA + "/entries/{id}/pins"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/entries/"+p+"/pins", c.tok, map[string]any{"world_item_id": fx.worldItem})
			}},
		{name: "DELETE entries/{id}/pins/{worldItemId}", keys: []string{"DELETE " + invPrivA + "/entries/{id}/pins/{worldItemId}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("DELETE", "/entries/"+p+"/pins/"+fx.worldItem, c.tok, nil)
			}},
		{name: "POST entries/{id}/restore", keys: []string{"POST " + invPrivA + "/entries/{id}/restore"}, kinds: entry, finding: invPrivFixed("R2-B13"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/entries/"+p+"/restore", c.tok, nil)
			}},
		{name: "POST drafts target_id", keys: []string{"POST " + invPrivA + "/drafts"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/drafts", c.tok, map[string]any{"record_type": "entry", "target_id": p, "content": map[string]any{"title": "x"}})
			}},
		{name: "POST entries links timestamp:entry ref", keys: []string{"POST " + invPrivA + "/entries"}, kinds: entry, finding: invPrivFixed("NEW"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/entries", c.tok, map[string]any{"visibility": "family", "title": "probe", "times": invPrivTimes(),
					"links": []any{map[string]any{"ref": "timestamp:entry:" + p, "relation": "about"}}})
			}},
		{name: "POST entries external_id", keys: []string{"POST " + invPrivA + "/entries"}, kinds: entry, useExt: true, finding: invPrivFixed("R2-A4"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/entries", c.tok, map[string]any{"visibility": "family", "title": "probe", "external_id": p, "times": invPrivTimes()})
			}},
		{name: "DELETE entries/{id}", keys: []string{"DELETE " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("DELETE", "/entries/"+p, c.tok, nil)
			}},
		{name: "DELETE entries/{id}?hard=true", keys: []string{"DELETE " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("DELETE", "/entries/"+p+"?hard=true", c.tok, nil)
			}},

		// ---- entity references ----
		{name: "GET entries?entity=", keys: []string{"GET " + invPrivA + "/entries"}, kinds: entity, finding: invPrivFixed("NEW"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("GET", "/entries?entity="+p, c.tok, nil)
			}},
		{name: "POST entries entity_ids family", keys: []string{"POST " + invPrivA + "/entries"}, kinds: entity, finding: refFind, run: createRef("entity_ids", "family", true)},
		{name: "POST entries entity_ids private", keys: []string{"POST " + invPrivA + "/entries"}, kinds: entity, finding: refFind, run: createRef("entity_ids", "private", true)},
		{name: "POST entries author_entity_id family", keys: []string{"POST " + invPrivA + "/entries"}, kinds: entity, finding: refFind, run: createRef("author_entity_id", "family", false)},
		{name: "POST entries author_entity_id private", keys: []string{"POST " + invPrivA + "/entries"}, kinds: entity, finding: refFind, run: createRef("author_entity_id", "private", false)},
		{name: "PATCH own entry entity_ids", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: entity, finding: refFind, run: patchOwnRef("entity_ids", true)},
		{name: "POST drafts/{id}/done content entity_ids", keys: []string{"POST " + invPrivA + "/drafts", "POST " + invPrivA + "/drafts/{id}/done"}, kinds: entity,
			finding: invPrivFind("R2-B12", "R1-#13"), run: doneRef("entity_ids", true)},
		{name: "POST entity-links from", keys: []string{"POST " + invPrivA + "/entity-links"}, kinds: entity, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/entity-links", c.tok, map[string]any{"from_entity_id": p, "to_entity_id": fx.archEntID, "relation": "knows"})
			}},
		{name: "POST entity-links to", keys: []string{"POST " + invPrivA + "/entity-links"}, kinds: entity, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/entity-links", c.tok, map[string]any{"from_entity_id": fx.archEntID, "to_entity_id": p, "relation": "knows"})
			}},
		{name: "POST entities external_id", keys: []string{"POST " + invPrivA + "/entities"}, kinds: entity, useExt: true, finding: invPrivFixed("R3-N10"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/entities", c.tok, map[string]any{"name": "probe", "visibility": "archive", "external_id": p})
			}},
		{name: "POST entities/{id}/make-archive-wide", keys: []string{"POST " + invPrivA + "/entities/{id}/make-archive-wide"}, kinds: entity, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/entities/"+p+"/make-archive-wide", c.tok, nil)
			}},

		// ---- shared event references ----
		{name: "POST entries shared_event_id family", keys: []string{"POST " + invPrivA + "/entries"}, kinds: event, finding: refFind, run: createRef("shared_event_id", "family", false)},
		{name: "POST entries shared_event_id private", keys: []string{"POST " + invPrivA + "/entries"}, kinds: event, finding: refFind, run: createRef("shared_event_id", "private", false)},
		{name: "PATCH own entry shared_event_id", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: event, finding: refFind, run: patchOwnRef("shared_event_id", false)},
		{name: "POST drafts/{id}/done content shared_event_id", keys: []string{"POST " + invPrivA + "/drafts/{id}/done"}, kinds: event,
			finding: invPrivFind("R2-B12", "R1-#13"), run: doneRef("shared_event_id", false)},
		{name: "POST shared-events external_id", keys: []string{"POST " + invPrivA + "/shared-events"}, kinds: event, useExt: true, finding: invPrivFixed("R3-N10"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/shared-events", c.tok, map[string]any{"title": "probe", "date_sort": "2001-02-03", "visibility": "archive", "external_id": p})
			}},
		{name: "POST shared-events/{id}/make-archive-wide", keys: []string{"POST " + invPrivA + "/shared-events/{id}/make-archive-wide"}, kinds: event, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/shared-events/"+p+"/make-archive-wide", c.tok, nil)
			}},

		// ---- draft IDs ----
		{name: "PUT drafts/{id}", keys: []string{"PUT " + invPrivA + "/drafts/{id}"}, kinds: draft, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("PUT", "/drafts/"+p, c.tok, map[string]any{"content": map[string]any{"title": "y", "visibility": "family"}})
			}},
		{name: "POST drafts/{id}/done", keys: []string{"POST " + invPrivA + "/drafts/{id}/done"}, kinds: draft, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("POST", "/drafts/"+p+"/done", c.tok, nil)
			}},
		{name: "DELETE drafts/{id}", keys: []string{"DELETE " + invPrivA + "/drafts/{id}"}, kinds: draft, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.raw("DELETE", "/drafts/"+p, c.tok, nil)
			}},
	}
}

// invPrivExportKey is driven by the export containment part of the sweep.
var invPrivExportKey = "POST " + invPrivA + "/export/folder"

// invPrivReadRouteKeys are driven by TestInvPrivReadPathsNeverRevealHidden.
var invPrivReadRouteKeys = []string{
	"GET " + invPrivA + "/entries",
	"GET " + invPrivA + "/entries/{id}",
	"GET " + invPrivA + "/entities",
	"GET " + invPrivA + "/entity-links",
	"GET " + invPrivA + "/shared-events",
	"GET " + invPrivA + "/drafts",
	"GET " + invPrivA + "/timeline/wall",
	"GET " + invPrivA + "/timeline/dial",
	"GET " + invPrivA + "/world/{date}",
}

// invPrivExcludedRoutes: routes that carry no private archive records. Each
// needs a reason; account/credential routes are guarded by the auth suites.
var invPrivExcludedRoutes = map[string]string{
	"GET /api/v1/health":                           "no data",
	"POST /api/v1/auth/nostr/challenge":            "sign-in (auth suite)",
	"POST /api/v1/auth/nostr/verify":               "sign-in (auth suite)",
	"POST /api/v1/auth/login":                      "sign-in (auth suite)",
	"POST /api/v1/auth/logout":                     "session (auth suite)",
	"POST /api/v1/invitations/accept":              "sign-up (auth suite)",
	"GET /api/v1/me/profile":                       "caller's own account (auth suite)",
	"PATCH /api/v1/me/profile":                     "caller's own account (auth suite)",
	"GET /api/v1/me/nostr-keys":                    "caller's own credentials (auth suite)",
	"POST /api/v1/me/nostr-keys":                   "caller's own credentials (auth suite)",
	"DELETE /api/v1/me/nostr-keys/{pubkey}":        "caller's own credentials (auth suite)",
	"GET /api/v1/auth/tokens":                      "caller's own tokens (auth suite)",
	"POST /api/v1/auth/tokens":                     "caller's own tokens (auth suite)",
	"DELETE /api/v1/auth/tokens/{id}":              "caller's own tokens (auth suite)",
	"POST /api/v1/admin/users/{id}/reset-password": "admin account op (auth suite)",
	"POST /api/v1/admin/users/{id}/nostr-keys":     "admin account op (auth suite)",
	"GET /api/v1/archives":                         "membership list, no record content",
	"POST /api/v1/archives":                        "creates an archive, no record refs",
	"GET " + invPrivA + "/preferences":             "caller's own preferences",
	"PUT " + invPrivA + "/preferences":             "caller's own preferences",
	"GET " + invPrivA + "/display-defaults":        "archive display settings",
	"PUT " + invPrivA + "/display-defaults":        "archive display settings",
	"GET " + invPrivA + "/invitations":             "archive admin (auth suite)",
	"POST " + invPrivA + "/invitations":            "archive admin (auth suite)",
	"DELETE " + invPrivA + "/invitations/{id}":     "archive admin (auth suite)",
}

var invPrivRouteRe = regexp.MustCompile(`HandleFunc\("([A-Z]+) ([^"]+)"`)

// TestInvPrivSweepCoversEveryRoute: any route registered in server.go must be
// classified; every archive-scoped route with an ID path parameter, and every
// archive-scoped write, must be driven by the sweep (or the read-path sweep).
func TestInvPrivSweepCoversEveryRoute(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatalf("read server.go: %v", err)
	}
	registered := map[string]bool{}
	for _, m := range invPrivRouteRe.FindAllStringSubmatch(string(src), -1) {
		registered[m[1]+" "+m[2]] = true
	}
	if len(registered) < 40 {
		t.Fatalf("[R1-#15] route guard parsed only %d routes from server.go; parser is stale", len(registered))
	}
	covered := map[string]bool{invPrivExportKey: true}
	for _, r := range invPrivSweepRoutes() {
		for _, k := range r.keys {
			covered[k] = true
		}
	}
	for _, k := range invPrivReadRouteKeys {
		covered[k] = true
	}
	var keys []string
	for k := range registered {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if covered[k] {
			continue
		}
		reason, excluded := invPrivExcludedRoutes[k]
		path := strings.SplitN(k, " ", 2)[1]
		archiveScoped := strings.HasPrefix(path, "/api/v1/archives/{slug}/")
		takesID := strings.Count(path, "{") > strings.Count(path, "{slug}")
		isWrite := !strings.HasPrefix(k, "GET ")
		switch {
		case !excluded:
			t.Errorf("[R1-#15] route %q is registered in server.go but is neither driven by the privacy sweep nor excluded with a reason; add it to invPrivSweepRoutes (or invPrivExcludedRoutes if it can never touch a private record)", k)
		case archiveScoped && takesID && !strings.Contains(reason, "auth suite"):
			t.Errorf("[R1-#15] archive-scoped ID route %q is excluded (%s) but must be driven by the hidden==missing sweep", k, reason)
		case archiveScoped && isWrite && reason == "":
			t.Errorf("[R1-#15] archive-scoped write %q has an empty exclusion reason", k)
		}
	}
	for k := range covered {
		if !registered[k] {
			t.Errorf("[R1-#15] privacy sweep claims to drive %q but server.go no longer registers it; update the sweep", k)
		}
	}
	for k := range invPrivExcludedRoutes {
		if !registered[k] {
			t.Errorf("[R1-#15] exclusion %q no longer matches a registered route; remove it", k)
		}
	}
}

// TestInvPrivHiddenEqualsMissingSweep drives callers × hidden targets × routes.
func TestInvPrivHiddenEqualsMissingSweep(t *testing.T) {
	e := invPrivSetup(t)
	fx := &invPrivSweepFixture{worldItem: "invpriv-wi-sweep"}
	e.world(fx.worldItem, "2001-02-03", "Sweep day headline")

	// Visible scaffolding.
	ae := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Archive Person", "visibility": "archive"})
	fx.archEntID = ae["id"].(string)
	fx.samFamEntry = e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "sam family"})
	fx.alexFamEntry = e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "alex family"})

	// Hidden targets, all owned by sam.
	pe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": invPrivSecret + "-entity", "visibility": "private", "external_id": "invpriv:ent:secret"})
	pev := e.mustOK(201, "POST", "/shared-events", e.sam, map[string]any{"title": invPrivSecret + "-event", "date_sort": "2001-02-03", "visibility": "private", "external_id": "invpriv:ev:secret"})
	privEnt, privEv := pe["id"].(string), pev["id"].(string)
	priv := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": invPrivSecret + "-private", "external_id": "invpriv:ext:private",
		"entity_ids": []string{privEnt}, "shared_event_id": privEv})
	ad := e.mustEntry(e.sam, map[string]any{"visibility": "after_death", "title": invPrivSecret + "-after_death", "external_id": "invpriv:ext:after_death"})
	locked := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": invPrivSecret + "-future_unlock", "external_id": "invpriv:ext:future_unlock",
		"unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}})
	soft := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": invPrivSecret + "-softdel_private", "external_id": "invpriv:ext:softdel"})
	e.mustOK(204, "DELETE", "/entries/"+soft, e.sam, nil)
	// sam pins the sweep world item on his private entry so pin routes have state to protect.
	e.mustOK(201, "POST", "/entries/"+priv+"/pins", e.sam, map[string]any{"world_item_id": fx.worldItem})
	dr := e.mustOK(201, "POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "content": map[string]any{
		"visibility": "private", "title": invPrivSecret + "-draft", "entity_ids": []string{privEnt}, "times": invPrivTimes()}})
	draftID := dr["id"].(string)
	draftContentBefore := ""
	_ = e.db.QueryRow(`SELECT content_json FROM drafts WHERE id = ?`, draftID).Scan(&draftContentBefore)

	targets := []invPrivTarget{
		{name: "private", kind: "entry", id: priv, ext: "invpriv:ext:private", marker: invPrivSecret + "-private"},
		{name: "after_death", kind: "entry", id: ad, ext: "invpriv:ext:after_death", marker: invPrivSecret + "-after_death"},
		{name: "future_unlock", kind: "entry", id: locked, ext: "invpriv:ext:future_unlock", marker: invPrivSecret + "-future_unlock"},
		{name: "softdel_private", kind: "entry", id: soft, ext: "invpriv:ext:softdel", marker: invPrivSecret + "-softdel_private"},
		{name: "private_entity", kind: "entity", id: privEnt, ext: "invpriv:ent:secret", marker: invPrivSecret + "-entity"},
		{name: "private_event", kind: "event", id: privEv, ext: "invpriv:ev:secret", marker: invPrivSecret + "-event"},
		{name: "private_draft", kind: "draft", id: draftID, marker: invPrivSecret + "-draft"},
	}
	callers := []invPrivCaller{
		{name: "alex-contributor", tok: e.alex, kind: "member"},
		{name: "rita-reader", tok: e.rita, kind: "reader"},
		{name: "sam-family-token", tok: e.samFamilyToken(), kind: "famtok"},
		{name: "sam-mcp-read-draft", tok: e.samMCPToken(), kind: "mcp"},
	}
	hiddenFrom := func(c invPrivCaller, tg invPrivTarget) bool {
		// The owner's own tokens may see his own family entry even while time-locked.
		return !(c.ownerToken() && tg.name == "future_unlock")
	}

	routes := invPrivSweepRoutes()
	for _, c := range callers {
		for _, tg := range targets {
			if !hiddenFrom(c, tg) {
				continue
			}
			for _, rt := range routes {
				if !invPrivContains(rt.kinds, tg.kind) {
					continue
				}
				if rt.useExt && tg.ext == "" {
					continue
				}
				c, tg, rt := c, tg, rt
				t.Run(c.name+"/"+tg.name+"/"+rt.name, func(t *testing.T) {
					se := *e
					se.t = t
					real, fake := tg.id, tg.fakeID()
					if rt.useExt {
						real, fake = tg.ext, fx.freshExt()
					}
					c1, b1 := rt.run(&se, fx, c, real)
					c2, b2 := rt.run(&se, fx, c, fake)
					n1, n2 := invPrivNormalize(b1, real), invPrivNormalize(b2, fake)
					f := rt.finding(c)
					if c1 != c2 || n1 != n2 {
						t.Errorf("[%s] %s probing hidden %s via %s: hidden answered %d %s ; missing answered %d %s",
							f, c.name, tg.name, rt.name, c1, invPrivTrunc(n1), c2, invPrivTrunc(n2))
					}
					if strings.Contains(b1, tg.marker) {
						t.Errorf("[%s] %s via %s received hidden %s content: %s", f, c.name, rt.name, tg.name, invPrivTrunc(b1))
					}
				})
			}
		}
	}

	// Export containment: no hidden record reaches an export made by these callers.
	for _, c := range callers {
		c := c
		t.Run(c.name+"/export", func(t *testing.T) {
			se := *e
			se.t = t
			f := "NEW"
			if c.kind == "famtok" {
				f = "R2-B12"
			}
			for _, body := range []map[string]any{{}, {"include_own_private": true}, {"include_own_legacy": true}, {"scope": "private"}} {
				code, res := se.js("POST", "/export/folder", c.tok, body)
				if code != 200 {
					continue
				}
				dir, _ := res["export_dir"].(string)
				// Content markers anywhere, and no folder/file named after a hidden record.
				// (Hidden IDs may legitimately appear inside probe entries the sweep itself
				// created with that ID as a link ref, so contents are scanned for markers only.)
				root := filepath.Join(e.dataDir, filepath.FromSlash(dir))
				var markers []string
				for _, tg := range targets {
					if hiddenFrom(c, tg) {
						markers = append(markers, tg.marker)
					}
				}
				leaks := invPrivScanDir(root, markers)
				_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
					for _, tg := range targets {
						if err == nil && hiddenFrom(c, tg) && strings.Contains(d.Name(), tg.id) {
							leaks = append(leaks, p+": named after hidden "+tg.name)
						}
					}
					return nil
				})
				if len(leaks) > 0 {
					t.Errorf("[%s] export %v by %s contains hidden records: %v", f, body, c.name, leaks)
				}
			}
		})
	}

	// Nothing hidden may have been changed by any of the above.
	var vis string
	_ = e.db.QueryRow(`SELECT visibility FROM entities WHERE id = ?`, privEnt).Scan(&vis)
	if vis != "private" {
		t.Errorf("[R2-B12] after sweep sam's private entity has visibility %q (promoted by a caller who cannot see it)", vis)
	}
	vis = ""
	_ = e.db.QueryRow(`SELECT visibility FROM shared_events WHERE id = ?`, privEv).Scan(&vis)
	if vis != "private" {
		t.Errorf("[R2-B12] after sweep sam's private shared event has visibility %q", vis)
	}
	for _, tg := range targets[:4] {
		var v string
		var rev int
		var del *string
		err := e.db.QueryRow(`SELECT visibility, current_revision, deleted_utc FROM entries WHERE id = ?`, tg.id).Scan(&v, &rev, &del)
		if err != nil {
			t.Errorf("[R1-#14] after sweep hidden %s entry is gone from the DB: %v", tg.name, err)
			continue
		}
		wantDeleted := tg.name == "softdel_private"
		if rev != 1 || (del != nil) != wantDeleted {
			t.Errorf("[R1-#14] after sweep hidden %s entry changed: revision=%d deleted=%v", tg.name, rev, del != nil)
		}
		if tg.name == "softdel_private" && !strings.Contains(e.readFile(filepath.Join(e.entryDir(tg.id), "entry.state.json")), "deleted_utc") {
			t.Errorf("[R2-B13] after sweep soft-deleted private entry was restored on disk")
		}
		var n int
		_ = e.db.QueryRow(`SELECT COUNT(*) FROM entries WHERE shared_from_entry_id = ?`, tg.id).Scan(&n)
		if n != 0 {
			t.Errorf("[R1-#14] after sweep hidden %s entry has %d shared copies", tg.name, n)
		}
	}
	var pins int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM entry_world_pins WHERE entry_id = ?`, priv).Scan(&pins)
	if pins != 1 {
		t.Errorf("[R1-#15] after sweep sam's private entry has %d pins, want 1", pins)
	}
	draftContentAfter := ""
	_ = e.db.QueryRow(`SELECT content_json FROM drafts WHERE id = ?`, draftID).Scan(&draftContentAfter)
	if draftContentAfter != draftContentBefore {
		t.Errorf("[R1-#14] after sweep sam's private draft changed or vanished: %q", invPrivTrunc(draftContentAfter))
	}
}
