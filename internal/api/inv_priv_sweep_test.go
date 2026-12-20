package api

// INVARIANTS.md #8 "Hidden is the same as missing" — permanent sweep.
//
// For every caller who must not see a record, every route that takes an ID or
// a reference must answer exactly what it answers for an ID that never
// existed: same status, same body (after substituting the probe value and
// masking fresh UUIDs/timestamps). Violations are reported with t.Errorf so a
// single run lists all of them. TestInvPrivSweepCoversEveryRoute fails if
// server.go grows an archive-scoped ID-taking route this sweep doesn't drive.
//
// Round 4 widened the tables (PHASE1_ROUND4_REVIEW.md, "Sweeps"):
//   - callers: an admin session acting on another member's records, a member
//     of a second archive, and bob;
//   - targets: soft-deleted family entries, an entry narrowed after the caller
//     saw its ID and media IDs, a promoted entity's links created while it was
//     private, media IDs, and entries hidden only by fields on disk (rule 21);
//   - every response is scanned for the hidden records' IDs, import IDs and
//     text (rule 8: errors never echo another person's identifiers);
//   - a rule-23 guard proves every row of the tables was exercised.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

type invPrivCaller struct {
	name string
	tok  string
	// kind: "member" (contributor), "reader", "famtok" (owner's family-only
	// api token), "mcp" (owner's read+draft mcp token), "admin" (sam's own
	// session: server admin and archive owner), "outsider" (member of a
	// second archive only).
	kind string
	user string // the account the caller acts as
	slug string // archive the routes are sent to ("" = family)
}

func (c invPrivCaller) ownerToken() bool { return c.kind == "famtok" || c.kind == "mcp" }

type invPrivTarget struct {
	name   string
	kind   string // entry, entity, event, draft, link, media
	id     string
	ext    string
	marker string
	owner  string // username of the record's owner
	// ownerTokenSees: the owner's own family-only tokens may see (or act on)
	// it, so they are not probed (time-locked family, soft-deleted family).
	ownerTokenSees bool
	disk           string // rule 21: the disk field that alone hides it
	// agentHidden: hidden from agents only (SCHEMA §12.5, rule 32): every
	// key caller must find it missing; people's sessions see it as usual.
	agentHidden bool
}

func (tg invPrivTarget) fakeID() string {
	switch tg.kind {
	case "entity":
		return invPrivFakeEntityID
	case "event":
		return invPrivFakeEventID
	case "draft":
		return invPrivFakeDraftID
	case "link":
		return invPrivFakeLinkID
	case "media":
		return invPrivNewUUID() // never reused: a probe may create it
	}
	return invPrivFakeEntryID
}

// invPrivHiddenFrom: may c not see tg?
func invPrivHiddenFrom(c invPrivCaller, tg invPrivTarget) bool {
	if tg.agentHidden {
		return c.kind == "famtok" || c.kind == "mcp"
	}
	if c.user != tg.owner {
		return true
	}
	return c.ownerToken() && !tg.ownerTokenSees
}

type invPrivSweepFixture struct {
	archEntID string
	own       map[string]string // caller name -> an entry that caller owns or may edit
	session   map[string]string // username -> session token (cleanup of probe-created entries)
	worldItem string
	mu        sync.Mutex
	fresh     int
}

func (fx *invPrivSweepFixture) ownEntry(c invPrivCaller) string { return fx.own[c.name] }

func (fx *invPrivSweepFixture) freshExt() string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.fresh++
	return fmt.Sprintf("invpriv:fresh:%06d", fx.fresh)
}

// invPrivArchiveExtProbe: which caller probes a target's import ID in the
// archive-wide entity/event namespace. That namespace is shared by every
// member (SCHEMA §8: a matching archive-wide import ID returns the existing
// record), so each (archive, import ID) is claimed by exactly one prober;
// refusing callers (reader, mcp) are cheap and always included.
func invPrivArchiveExtProbe(c invPrivCaller, tg invPrivTarget) bool {
	switch {
	case c.kind == "reader" || c.kind == "mcp" || c.kind == "outsider":
		return true
	case c.kind == "famtok":
		return tg.owner == "sam"
	case c.name == "bob-contributor":
		return tg.owner == "alex"
	}
	return false
}

type invPrivRoute struct {
	name   string
	keys   []string // server.go patterns this route drives
	kinds  []string // target kinds it applies to
	useExt bool     // probe is the target's external_id rather than its ID
	// skip, when set, leaves out cells the spec lets this caller perform on
	// this target (they are covered by a dedicated test instead) or cells that
	// would pollute a namespace another caller probes.
	skip    func(c invPrivCaller, tg invPrivTarget) bool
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

// invPrivPhotoMedia is a remote (Immich) photo; client_ref is the client's own
// correlation value (SCHEMA §8, Security mechanisms, 4).
func invPrivPhotoMedia(clientID, sha string) map[string]any {
	return map[string]any{"id": clientID, "client_ref": "cref-" + clientID, "role": "primary", "origin": "immich", "external_ref": "immich:asset:" + sha[:8], "mime": "image/jpeg", "bytes": 1, "sha256": sha}
}

// invPrivSweepRoutes lists every ID/reference route the sweep drives, in an
// order that puts destructive calls last.
func invPrivSweepRoutes() []invPrivRoute {
	entry := []string{"entry"}
	entity := []string{"entity"}
	event := []string{"event"}
	draft := []string{"draft"}
	link := []string{"link"}
	media := []string{"media"}
	entryFind := invPrivFind("R1-#14", "R1-#15")
	refFind := invPrivFind("R2-B12", "R1-#15")
	createRef := func(field string, vis string, asList bool) func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
		return func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
			var v any = probe
			if asList {
				v = []string{probe}
			}
			return e.rawIn(c.slug, "POST", "/entries", c.tok, map[string]any{"visibility": vis, "title": "probe", field: v, "times": invPrivTimes()})
		}
	}
	patchOwnRef := func(field string, asList bool) func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
		return func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
			own := fx.ownEntry(c)
			var v any = probe
			if asList {
				v = []string{probe}
			}
			return e.rawIn(c.slug, "PATCH", "/entries/"+own, c.tok, map[string]any{"expected_revision": e.currentRev(own), field: v})
		}
	}
	doneRef := func(field string, asList bool) func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
		return func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, probe string) (int, string) {
			var v any = probe
			if asList {
				v = []string{probe}
			}
			code, body := e.rawIn(c.slug, "POST", "/drafts", c.tok, map[string]any{"record_type": "entry", "content": map[string]any{"visibility": "family", "title": "probe", field: v, "times": invPrivTimes()}})
			if code != 201 {
				return code, body
			}
			var d map[string]any
			_ = json.Unmarshal([]byte(body), &d)
			id, _ := d["id"].(string)
			return e.rawIn(c.slug, "POST", "/drafts/"+id+"/done", c.tok, nil)
		}
	}
	return []invPrivRoute{
		// ---- entry IDs ----
		{name: "GET entries/{id}", keys: []string{"GET " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "GET", "/entries/"+p, c.tok, nil)
			}},
		{name: "GET view/entries/{id}", keys: []string{"GET " + invPrivA + "/view/entries/{id}"}, kinds: entry, finding: invPrivFixed("RULE-8"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "GET", "/view/entries/"+p, c.tok, nil)
			}},
		{name: "GET entries/{id}/proof", keys: []string{"GET " + invPrivA + "/entries/{id}/proof"}, kinds: entry, finding: invPrivFixed("RULE-8"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "GET", "/entries/"+p+"/proof", c.tok, nil)
			}},
		{name: "GET entries/{id}/related", keys: []string{"GET " + invPrivA + "/entries/{id}/related"}, kinds: entry, finding: invPrivFixed("RULE-29"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "GET", "/entries/"+p+"/related", c.tok, nil)
			}},
		{name: "PATCH entries/{id} content", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "PATCH", "/entries/"+p, c.tok, map[string]any{"expected_revision": 1, "title": "x"})
			}},
		{name: "PATCH entries/{id} visibility", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "PATCH", "/entries/"+p, c.tok, map[string]any{"expected_revision": 1, "visibility": "family"})
			}},
		{name: "PATCH entries/{id} transcript", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "PATCH", "/entries/"+p, c.tok, map[string]any{"expected_revision": 1, "transcript_corrections": map[string]any{invPrivFakeEntityID: "y"}})
			}},
		{name: "POST entries/{id}/share", keys: []string{"POST " + invPrivA + "/entries/{id}/share"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entries/"+p+"/share", c.tok, map[string]any{"expected_revision": 1})
			}},
		{name: "POST entries/{id}/pins", keys: []string{"POST " + invPrivA + "/entries/{id}/pins"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entries/"+p+"/pins", c.tok, map[string]any{"world_item_id": fx.worldItem})
			}},
		{name: "DELETE entries/{id}/pins/{worldItemId}", keys: []string{"DELETE " + invPrivA + "/entries/{id}/pins/{worldItemId}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "DELETE", "/entries/"+p+"/pins/"+fx.worldItem, c.tok, nil)
			}},
		{name: "POST entries/{id}/restore", keys: []string{"POST " + invPrivA + "/entries/{id}/restore"}, kinds: entry, finding: invPrivFixed("R2-B13"),
			// Rule 22: an admin may restore soft-deleted family and public entries
			// (TestInvPrivR4AdminRestoreFamilyPublicOnly); every other caller and
			// every narrower target stays hidden. Whether the admin's own scoped
			// tokens carry that power is unspecified, so they aren't probed here.
			skip: func(c invPrivCaller, tg invPrivTarget) bool {
				return (c.kind == "admin" || c.ownerToken()) && c.user == "sam" && tg.owner != "sam" && strings.Contains(tg.name, "softdel_family")
			},
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entries/"+p+"/restore", c.tok, nil)
			}},
		{name: "POST drafts target_id", keys: []string{"POST " + invPrivA + "/drafts"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/drafts", c.tok, map[string]any{"record_type": "entry", "target_id": p, "content": map[string]any{"title": "x"}})
			}},
		{name: "POST entries links timestamp:entry ref", keys: []string{"POST " + invPrivA + "/entries"}, kinds: entry, finding: invPrivFixed("NEW"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entries", c.tok, map[string]any{"visibility": "family", "title": "probe", "times": invPrivTimes(),
					"links": []any{map[string]any{"ref": "timestamp:entry:" + p, "relation": "about"}}})
			}},
		{name: "POST entries external_id", keys: []string{"POST " + invPrivA + "/entries"}, kinds: entry, useExt: true, finding: invPrivFixed("R2-A4"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entries", c.tok, map[string]any{"visibility": "family", "title": "probe", "external_id": p, "times": invPrivTimes()})
			}},
		{name: "DELETE entries/{id}", keys: []string{"DELETE " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "DELETE", "/entries/"+p, c.tok, nil)
			}},
		{name: "DELETE entries/{id}?hard=true", keys: []string{"DELETE " + invPrivA + "/entries/{id}"}, kinds: entry, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "DELETE", "/entries/"+p+"?hard=true", c.tok, nil)
			}},

		// ---- media IDs (rule 8: media IDs are assigned by the server, no oracle) ----
		{name: "POST entries media id", keys: []string{"POST " + invPrivA + "/entries"}, kinds: media, finding: invPrivFixed("R4-P4"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entries", c.tok, map[string]any{"visibility": "family", "type": "photo", "title": "probe", "times": invPrivTimes(),
					"media": []any{invPrivPhotoMedia(p, strings.Repeat("d", 64))}})
			}},
		{name: "PATCH own entry transcript_corrections key", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: media, finding: invPrivFixed("R4-P4"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				own := fx.ownEntry(c)
				return e.rawIn(c.slug, "PATCH", "/entries/"+own, c.tok, map[string]any{"expected_revision": e.currentRev(own), "transcript_corrections": map[string]any{p: "probe"}})
			}},
		{name: "PUT media/{mediaId}/transcript", keys: []string{"PUT /api/v1/media/{mediaId}/transcript"}, kinds: media, finding: invPrivFixed("RULE-8"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawURL("PUT", e.url+"/api/v1/media/"+p+"/transcript", c.tok, map[string]any{"text": "probe", "source": "x"}, nil)
			}},

		// ---- entity references ----
		{name: "GET entries?entity=", keys: []string{"GET " + invPrivA + "/entries"}, kinds: entity, finding: invPrivFixed("NEW"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "GET", "/entries?entity="+p, c.tok, nil)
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
				return e.rawIn(c.slug, "POST", "/entity-links", c.tok, map[string]any{"from_entity_id": p, "to_entity_id": fx.archEntID, "relation": "knows"})
			}},
		{name: "POST entity-links to", keys: []string{"POST " + invPrivA + "/entity-links"}, kinds: entity, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entity-links", c.tok, map[string]any{"from_entity_id": fx.archEntID, "to_entity_id": p, "relation": "knows"})
			}},
		{name: "POST entities external_id archive-wide", keys: []string{"POST " + invPrivA + "/entities"}, kinds: entity, useExt: true, finding: invPrivFixed("R3-N10"),
			skip: func(c invPrivCaller, tg invPrivTarget) bool { return !invPrivArchiveExtProbe(c, tg) },
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entities", c.tok, map[string]any{"name": "probe", "visibility": "archive", "external_id": p})
			}},
		{name: "POST entities external_id private", keys: []string{"POST " + invPrivA + "/entities"}, kinds: entity, useExt: true, finding: invPrivFixed("RULE-10"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entities", c.tok, map[string]any{"name": "probe", "visibility": "private", "external_id": p})
			}},
		{name: "POST entities/{id}/make-archive-wide", keys: []string{"POST " + invPrivA + "/entities/{id}/make-archive-wide"}, kinds: entity, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entities/"+p+"/make-archive-wide", c.tok, nil)
			}},
		{name: "PATCH entities/{id} color", keys: []string{"PATCH " + invPrivA + "/entities/{id}"}, kinds: entity, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "PATCH", "/entities/"+p, c.tok, map[string]any{"color": "#0e7490"})
			}},
		{name: "POST entities/{id}/claim", keys: []string{"POST " + invPrivA + "/entities/{id}/claim"}, kinds: entity, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entities/"+p+"/claim", c.tok, nil)
			}},
		{name: "DELETE entities/{id}/claim", keys: []string{"DELETE " + invPrivA + "/entities/{id}/claim"}, kinds: entity, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "DELETE", "/entities/"+p+"/claim", c.tok, nil)
			}},

		// ---- links and edits on people and events (SCHEMA §12.4, rule 31) ----
		{name: "POST entities/{id}/links", keys: []string{"POST " + invPrivA + "/entities/{id}/links"}, kinds: entity, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entities/"+p+"/links", c.tok, map[string]any{"ref": "cypherlog:project:1"})
			}},
		{name: "DELETE entities/{id}/links", keys: []string{"DELETE " + invPrivA + "/entities/{id}/links"}, kinds: entity, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "DELETE", "/entities/"+p+"/links?ref=cypherlog%3Aproject%3A1", c.tok, nil)
			}},
		{name: "POST entities/{id}/links to timestamp:entity ref", keys: []string{"POST " + invPrivA + "/entities/{id}/links"}, kinds: entity, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entities/"+fx.archEntID+"/links", c.tok, map[string]any{"ref": "timestamp:entity:" + p})
			}},
		{name: "POST entities/{id}/links to timestamp:entry ref", keys: []string{"POST " + invPrivA + "/entities/{id}/links"}, kinds: entry, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entities/"+fx.archEntID+"/links", c.tok, map[string]any{"ref": "timestamp:entry:" + p})
			}},
		{name: "POST drafts entity edit target_id", keys: []string{"POST " + invPrivA + "/drafts"}, kinds: entity, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/drafts", c.tok, map[string]any{"record_type": "entity", "target_id": p, "content": map[string]any{"notes": "x"}})
			}},
		{name: "POST drafts link from entity", keys: []string{"POST " + invPrivA + "/drafts"}, kinds: entity, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/drafts", c.tok, map[string]any{"record_type": "link", "content": map[string]any{"from_ref": "timestamp:entity:" + p, "to_ref": "cypherlog:project:1"}})
			}},
		{name: "POST drafts link from entry", keys: []string{"POST " + invPrivA + "/drafts"}, kinds: entry, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/drafts", c.tok, map[string]any{"record_type": "link", "content": map[string]any{"from_ref": "timestamp:entry:" + p, "to_ref": "cypherlog:project:1"}})
			}},
		{name: "POST drafts link to entry", keys: []string{"POST " + invPrivA + "/drafts"}, kinds: entry, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/drafts", c.tok, map[string]any{"record_type": "link", "content": map[string]any{"from_ref": "timestamp:entity:" + fx.archEntID, "to_ref": "timestamp:entry:" + p}})
			}},
		{name: "PATCH shared-events/{id}", keys: []string{"PATCH " + invPrivA + "/shared-events/{id}"}, kinds: event, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "PATCH", "/shared-events/"+p, c.tok, map[string]any{"summary": "probe"})
			}},
		{name: "POST shared-events/{id}/links", keys: []string{"POST " + invPrivA + "/shared-events/{id}/links"}, kinds: event, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/shared-events/"+p+"/links", c.tok, map[string]any{"ref": "cypherlog:project:1"})
			}},
		{name: "DELETE shared-events/{id}/links", keys: []string{"DELETE " + invPrivA + "/shared-events/{id}/links"}, kinds: event, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "DELETE", "/shared-events/"+p+"/links?ref=cypherlog%3Aproject%3A1", c.tok, nil)
			}},
		{name: "POST drafts shared_event edit target_id", keys: []string{"POST " + invPrivA + "/drafts"}, kinds: event, finding: invPrivFixed("RULE-31"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/drafts", c.tok, map[string]any{"record_type": "shared_event", "target_id": p, "content": map[string]any{"summary": "x"}})
			}},

		// ---- entity links (rule 11: promotion moves only the record promoted) ----
		{name: "POST entity-links/{id}/make-archive-wide", keys: []string{"POST " + invPrivA + "/entity-links/{id}/make-archive-wide"}, kinds: link, finding: invPrivFixed("R4-P3"),
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/entity-links/"+p+"/make-archive-wide", c.tok, nil)
			}},

		// ---- shared event references ----
		{name: "POST entries shared_event_id family", keys: []string{"POST " + invPrivA + "/entries"}, kinds: event, finding: refFind, run: createRef("shared_event_id", "family", false)},
		{name: "POST entries shared_event_id private", keys: []string{"POST " + invPrivA + "/entries"}, kinds: event, finding: refFind, run: createRef("shared_event_id", "private", false)},
		{name: "PATCH own entry shared_event_id", keys: []string{"PATCH " + invPrivA + "/entries/{id}"}, kinds: event, finding: refFind, run: patchOwnRef("shared_event_id", false)},
		{name: "POST drafts/{id}/done content shared_event_id", keys: []string{"POST " + invPrivA + "/drafts/{id}/done"}, kinds: event,
			finding: invPrivFind("R2-B12", "R1-#13"), run: doneRef("shared_event_id", false)},
		{name: "POST shared-events external_id", keys: []string{"POST " + invPrivA + "/shared-events"}, kinds: event, useExt: true, finding: invPrivFixed("R3-N10"),
			skip: func(c invPrivCaller, tg invPrivTarget) bool { return !invPrivArchiveExtProbe(c, tg) },
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/shared-events", c.tok, map[string]any{"title": "probe", "date_sort": "2001-02-03", "visibility": "archive", "external_id": p})
			}},
		{name: "POST shared-events/{id}/make-archive-wide", keys: []string{"POST " + invPrivA + "/shared-events/{id}/make-archive-wide"}, kinds: event, finding: refFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/shared-events/"+p+"/make-archive-wide", c.tok, nil)
			}},

		// ---- draft IDs ----
		{name: "PUT drafts/{id}", keys: []string{"PUT " + invPrivA + "/drafts/{id}"}, kinds: draft, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "PUT", "/drafts/"+p, c.tok, map[string]any{"content": map[string]any{"title": "y", "visibility": "family"}})
			}},
		{name: "POST drafts/{id}/done", keys: []string{"POST " + invPrivA + "/drafts/{id}/done"}, kinds: draft, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "POST", "/drafts/"+p+"/done", c.tok, nil)
			}},
		{name: "DELETE drafts/{id}", keys: []string{"DELETE " + invPrivA + "/drafts/{id}"}, kinds: draft, finding: entryFind,
			run: func(e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, p string) (int, string) {
				return e.rawIn(c.slug, "DELETE", "/drafts/"+p, c.tok, nil)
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
	"GET " + invPrivA + "/view/entries",
	"GET " + invPrivA + "/view/entries/{id}",
	"GET " + invPrivA + "/view/days",
	"GET " + invPrivA + "/view/days/{date}",
	"GET " + invPrivA + "/view/calendar/{year}",
	"GET " + invPrivA + "/view/people",
	"GET " + invPrivA + "/view/summary",
	"GET " + invPrivA + "/changes", // SCHEMA §12.2
}

// invPrivSpecRoutesPending: routes SCHEMA §8 specifies that the sweep already
// drives but server.go does not register yet. Each fails with its finding until
// it is built; then it must be deleted from this map.
var invPrivSpecRoutesPending = map[string]string{}

// invPrivExcludedRoutes: routes that carry no private archive records. Each
// needs a reason; account/credential routes are guarded by the auth suites.
var invPrivExcludedRoutes = map[string]string{
	"GET /api/v1/health":                               "no data",
	"GET /api/v1/cards/{ref}":                          "not archive-scoped; hidden==missing in TestInvP4CardsHiddenEqualsMissing (rule 31)",
	"POST /api/v1/cards":                               "not archive-scoped; hidden==missing in TestInvP4CardsHiddenEqualsMissing (rule 31)",
	"GET /api/v1/links":                                "not archive-scoped; hidden==missing in TestInvP4CardsHiddenEqualsMissing and TestInvP4LinksNeverNameHidden (rule 31)",
	"GET /api/v1/archives/{slug}/view/capabilities":    "archive-level flags and limits, no records (SCHEMA §11.5)",
	"POST /api/v1/auth/nostr/challenge":                "sign-in (auth suite)",
	"POST /api/v1/auth/nostr/verify":                   "sign-in (auth suite)",
	"POST /api/v1/auth/login":                          "sign-in (auth suite)",
	"POST /api/v1/auth/password-reset":                 "password recovery (auth suite)",
	"POST /api/v1/auth/password-reset/confirm":         "password recovery (auth suite)",
	"POST /api/v1/auth/email-verify/confirm":           "email verification (auth suite)",
	"POST /api/v1/auth/logout":                         "session (auth suite)",
	"POST /api/v1/invitations/accept":                  "sign-up (auth suite)",
	"GET /api/v1/me/profile":                           "caller's own account (auth suite)",
	"PATCH /api/v1/me/profile":                         "caller's own account (auth suite)",
	"GET /api/v1/me/notifications/channels":            "caller's own notifications (auth suite)",
	"POST /api/v1/me/notifications/channels":           "caller's own notifications (auth suite)",
	"PUT /api/v1/me/notifications/channels/{id}":       "caller's own notifications (auth suite)",
	"DELETE /api/v1/me/notifications/channels/{id}":    "caller's own notifications (auth suite)",
	"POST /api/v1/me/notifications/channels/{id}/test": "caller's own notifications (auth suite)",
	"GET /api/v1/me/nostr-keys":                        "caller's own credentials (auth suite)",
	"POST /api/v1/me/nostr-keys":                       "caller's own credentials (auth suite)",
	"DELETE /api/v1/me/nostr-keys/{pubkey}":            "caller's own credentials (auth suite)",
	"GET /api/v1/me/devices":                           "caller's own trusted devices (auth suite)",
	"DELETE /api/v1/me/devices":                        "caller's own trusted devices (auth suite)",
	"DELETE /api/v1/me/devices/{id}":                   "caller's own trusted devices (auth suite)",
	"GET /api/v1/auth/tokens":                          "caller's own tokens (auth suite)",
	"POST /api/v1/auth/tokens":                         "caller's own tokens (auth suite)",
	"PATCH /api/v1/auth/tokens/{id}":                   "caller's own tokens (auth suite; hidden == missing in inv_p3_token_edit_test.go)",
	"DELETE /api/v1/auth/tokens/{id}":                  "caller's own tokens (auth suite)",
	"POST /api/v1/admin/users/{id}/reset-password":     "admin account op (auth suite)",
	"POST /api/v1/admin/users/{id}/nostr-keys":         "admin account op (auth suite)",
	"GET /api/v1/admin/credentials":                    "admin credentials (auth suite)",
	"POST /api/v1/admin/credentials":                   "admin credentials (auth suite)",
	"PUT /api/v1/admin/credentials/{id}":               "admin credentials (auth suite)",
	"DELETE /api/v1/admin/credentials/{id}":            "admin credentials (auth suite)",
	"GET /api/v1/archives":                             "membership list, no record content",
	"POST /api/v1/archives":                            "creates an archive, no record refs",
	"GET " + invPrivA + "/preferences":                 "caller's own preferences",
	"PUT " + invPrivA + "/preferences":                 "caller's own preferences",
	"GET " + invPrivA + "/display-defaults":            "archive display settings",
	"PUT " + invPrivA + "/display-defaults":            "archive display settings",
	"GET " + invPrivA + "/world/adapters":              "archive world adapter config",
	"PUT " + invPrivA + "/world/adapters":              "archive owner world adapter config",
	"GET " + invPrivA + "/invitations":                 "archive admin (auth suite)",
	"POST " + invPrivA + "/invitations":                "archive admin (auth suite)",
	"DELETE " + invPrivA + "/invitations/{id}":         "archive admin (auth suite)",
	"POST " + invPrivA + "/uploads":                    "uploader-only staging (auth suite & TestInvP2Up)",
	"HEAD " + invPrivA + "/uploads/{uploadId}":         "uploader-only staging (auth suite & TestInvP2Up)",
	"PATCH " + invPrivA + "/uploads/{uploadId}":        "uploader-only staging (auth suite & TestInvP2Up)",
	"DELETE " + invPrivA + "/uploads/{uploadId}":       "uploader-only staging (auth suite & TestInvP2Up)",
	"GET /api/v1/media/{mediaId}/original":             "media streaming hidden==missing parity (TestInvP2MediaHiddenEqualsMissing)",
	"GET /api/v1/media/{mediaId}/proxy":                "media streaming hidden==missing parity (TestInvP2MediaHiddenEqualsMissing)",
	"GET /api/v1/media/{mediaId}/thumb":                "media streaming hidden==missing parity (TestInvP2MediaHiddenEqualsMissing)",
	"GET /api/v1/media/{mediaId}/words.json":           "media streaming hidden==missing parity (TestInvP2MediaHiddenEqualsMissing)",
	"GET /api/v1/media/{mediaId}/captions.vtt":         "media streaming hidden==missing parity (TestInvP2MediaHiddenEqualsMissing)",
	"GET /{$}":                        "public root shell HTML (§11.2)",
	"GET /shell/{path...}":            "public static shell assets (§11.2)",
	"GET /themes/{path...}":           "sandboxed static/capability-keyed theme assets (§11.2)",
	"GET " + invPrivA + "/theme":      "caller/archive display theme selection, no private record refs (§11.2)",
	"GET /api/v1/me/themes":           "caller's own personal themes (TestInvP3PersonalThemes)",
	"PUT /api/v1/me/themes/{id}":      "caller's own personal themes (TestInvP3PersonalThemes)",
	"DELETE /api/v1/me/themes/{id}":   "caller's own personal themes (TestInvP3PersonalThemes)",
	"GET /api/v1/me/palettes":         "built-in and caller's own palettes (TestPalettesUploadRules)",
	"PUT /api/v1/me/palettes/{id}":    "caller's own palettes (TestPalettesUploadRules)",
	"DELETE /api/v1/me/palettes/{id}": "caller's own palettes (TestPalettesUploadRules)",
	"GET /read/{slug}/":               "fallback reader list hidden==missing parity (TestInvP3FallbackReader)",
	"GET /read/{slug}/{entryId}":      "fallback reader detail hidden==missing parity (TestInvP3FallbackReader)",
}

// invPrivOptionalExclusions may be absent from server.go (SCHEMA §8 routes the
// auth suites own and that are not built yet); their absence is not an error.
var invPrivOptionalExclusions = map[string]bool{
	"GET /api/v1/me/devices":         true,
	"DELETE /api/v1/me/devices":      true,
	"DELETE /api/v1/me/devices/{id}": true,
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
		if registered[k] {
			continue
		}
		if f, pending := invPrivSpecRoutesPending[k]; pending {
			t.Errorf("[%s] SCHEMA §8 route %q is specified (and driven by the privacy sweep) but server.go does not register it", f, k)
			continue
		}
		t.Errorf("[R1-#15] privacy sweep claims to drive %q but server.go no longer registers it; update the sweep", k)
	}
	for k := range invPrivSpecRoutesPending {
		if registered[k] {
			// Built: it must now be driven like any other route, and the pending note removed.
			t.Logf("route %q is now registered; delete it from invPrivSpecRoutesPending", k)
		}
	}
	for k := range invPrivExcludedRoutes {
		if !registered[k] && !invPrivOptionalExclusions[k] {
			t.Errorf("[R1-#15] exclusion %q no longer matches a registered route; remove it", k)
		}
	}
}

// invPrivSweepFindingFor picks the finding a violation is reported under.
func invPrivSweepFindingFor(rt invPrivRoute, c invPrivCaller, tg invPrivTarget) string {
	switch {
	case tg.kind == "media":
		return "R4-P4"
	case tg.kind == "link":
		return "R4-P3"
	case tg.disk == "unlock":
		return "R4-S4"
	case tg.disk == "visibility":
		return "R4-S5"
	case tg.disk != "":
		return "RULE-21"
	case c.kind == "admin" && rt.name == "POST entries/{id}/restore":
		return "R4-P6"
	case strings.Contains(tg.name, "softdel_family") && strings.Contains(rt.name, "hard=true"):
		return "R4-P5"
	case tg.name == "narrowed_seen" && rt.useExt:
		return "R4-S6a"
	case c.kind == "admin" || c.kind == "outsider" || strings.Contains(tg.name, "softdel_family") || tg.name == "narrowed_seen":
		return "RULE-8"
	}
	return rt.finding(c)
}

// invPrivSweepWorld builds the sweep's world: callers, hidden targets and the
// visible scaffolding they act through.
func invPrivSweepWorld(t *testing.T) (*invPrivEnv, *invPrivSweepFixture, []invPrivCaller, []invPrivTarget) {
	e := invPrivSetup(t)
	e.newArchive(invPrivOtherSlug)
	carol := e.inviteTo(invPrivOtherSlug, "carol", "contributor")
	fx := &invPrivSweepFixture{worldItem: "invpriv-wi-sweep", own: map[string]string{}}
	fx.session = map[string]string{"sam": e.sam, "alex": e.alex, "bob": e.bob, "rita": e.rita, "carol": carol}
	e.world(fx.worldItem, "2001-02-03", "Sweep day headline")
	sha := func(c string) string { return strings.Repeat(c, 64) }

	// Visible scaffolding.
	ae := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Archive Person", "visibility": "archive"})
	fx.archEntID = ae["id"].(string)
	samFam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "sam family"})
	alexFam := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "alex family"})
	bobFam := e.mustEntry(e.bob, map[string]any{"visibility": "family", "title": "bob family"})
	code, ce := e.jsIn(invPrivOtherSlug, "POST", "/entries", carol, map[string]any{"visibility": "family", "title": "carol family", "times": invPrivTimes()})
	if code != 201 {
		t.Fatalf("setup: carol entry in %s -> %d %v", invPrivOtherSlug, code, ce)
	}
	carolFam := ce["id"].(string)

	// ---- Hidden targets owned by sam ----
	pe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": invPrivSecret + "-entity", "visibility": "private", "external_id": "invpriv:ent:secret"})
	pev := e.mustOK(201, "POST", "/shared-events", e.sam, map[string]any{"title": invPrivSecret + "-event", "date_sort": "2001-02-03", "visibility": "private", "external_id": "invpriv:ev:secret"})
	privEnt, privEv := pe["id"].(string), pev["id"].(string)
	priv := e.mustEntry(e.sam, map[string]any{"visibility": "private", "type": "photo", "title": invPrivSecret + "-private", "external_id": "invpriv:ext:private",
		"entity_ids": []string{privEnt}, "shared_event_id": privEv, "media": []any{invPrivPhotoMedia(invPrivNewUUID(), sha("1"))}})
	ad := e.mustEntry(e.sam, map[string]any{"visibility": "after_death", "title": invPrivSecret + "-after_death", "external_id": "invpriv:ext:after_death"})
	locked := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": invPrivSecret + "-future_unlock", "external_id": "invpriv:ext:future_unlock",
		"unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}})
	soft := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": invPrivSecret + "-softdel_private", "external_id": "invpriv:ext:softdel"})
	e.mustOK(204, "DELETE", "/entries/"+soft, e.sam, nil)
	softFam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": invPrivSecret + "-softdel_family", "external_id": "invpriv:ext:softfam"})
	e.mustOK(204, "DELETE", "/entries/"+softFam, e.sam, nil)
	// Narrowed after alex saw it: alex learns its ID and media IDs, then sam narrows.
	narrowed := e.mustEntry(e.sam, map[string]any{"visibility": "family", "type": "photo", "title": invPrivSecret + "-narrowed_seen", "external_id": "invpriv:ext:narrowed",
		"media": []any{invPrivPhotoMedia(invPrivNewUUID(), sha("2"))}})
	if code, g := e.js("GET", "/entries/"+narrowed, e.alex, nil); code != 200 {
		t.Fatalf("setup: alex reads sam's family entry before narrowing -> %d %v", code, g)
	}
	e.mustOK(200, "PATCH", "/entries/"+narrowed, e.sam, map[string]any{"expected_revision": 1, "visibility": "private"})
	// A person sam made archive-wide after linking them privately (rule 11).
	pe2 := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Promoted Person", "visibility": "private"})
	ln := e.mustOK(201, "POST", "/entity-links", e.sam, map[string]any{"from_entity_id": pe2["id"], "to_entity_id": fx.archEntID,
		"relation": "affair_with", "notes": invPrivSecret + "-promoted_link"})
	e.mustOK(200, "POST", "/entities/"+pe2["id"].(string)+"/make-archive-wide", e.sam, nil)
	// sam pins the sweep world item on his private entry so pin routes have state to protect.
	e.mustOK(201, "POST", "/entries/"+priv+"/pins", e.sam, map[string]any{"world_item_id": fx.worldItem})
	dr := e.mustOK(201, "POST", "/drafts", e.sam, map[string]any{"record_type": "entry", "content": map[string]any{
		"visibility": "private", "title": invPrivSecret + "-draft", "entity_ids": []string{privEnt}, "times": invPrivTimes()}})

	// ---- Hidden targets owned by alex (probed by sam's admin session among others) ----
	ape := e.mustOK(201, "POST", "/entities", e.alex, map[string]any{"name": "ALEXHIDDEN-entity", "visibility": "private", "external_id": "alex:ent:secret"})
	apev := e.mustOK(201, "POST", "/shared-events", e.alex, map[string]any{"title": "ALEXHIDDEN-event", "date_sort": "2001-02-03", "visibility": "private", "external_id": "alex:ev:secret"})
	aPriv := e.mustEntry(e.alex, map[string]any{"visibility": "private", "type": "photo", "title": "ALEXHIDDEN-private", "external_id": "alex:therapy-notes-2024",
		"media": []any{invPrivPhotoMedia(invPrivNewUUID(), sha("3"))}})
	aAD := e.mustEntry(e.alex, map[string]any{"visibility": "after_death", "title": "ALEXHIDDEN-after_death", "external_id": "alex:ext:after_death"})
	aLocked := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "ALEXHIDDEN-future_unlock", "external_id": "alex:ext:future_unlock",
		"unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}})
	aSoftFam := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "ALEXHIDDEN-softdel_family", "external_id": "alex:ext:softfam"})
	e.mustOK(204, "DELETE", "/entries/"+aSoftFam, e.alex, nil)
	adr := e.mustOK(201, "POST", "/drafts", e.alex, map[string]any{"record_type": "entry", "content": map[string]any{
		"visibility": "private", "title": "ALEXHIDDEN-draft", "times": invPrivTimes()}})

	// Entries hidden from agents (SCHEMA §12.5): sam's own, alex's, and alex's
	// with an unreadable value written on disk (fails closed).
	ahSam := e.mustEntry(e.sam, map[string]any{"visibility": "family", "type": "photo", "title": "AGENTHIDDEN-sam", "external_id": "invpriv:ext:agent_hidden",
		"hidden_from_agents": true, "media": []any{invPrivPhotoMedia(invPrivNewUUID(), sha("4"))}})
	ahAlex := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "AGENTHIDDEN-alex", "external_id": "alex:ext:agent_hidden", "hidden_from_agents": true})
	ahDisk := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "AGENTHIDDEN-diskalex", "external_id": "alex:ext:disk_agent_hidden"})
	e.editManifest(ahDisk, func(m map[string]any) { m["hidden_from_agents"] = "yes" })

	// Entries hidden only by a field on disk (rule 21): family entries alex wrote,
	// then edited on disk, then picked up by a restart.
	disk := invPrivDiskOddCases()
	diskIDs := map[string]string{}
	for _, dc := range disk {
		id := e.mustEntry(e.alex, dc.body("ALEXHIDDEN-"+dc.name, "alex:ext:"+dc.name, "2001-02-03"))
		e.editManifest(id, dc.edit)
		diskIDs[dc.name] = id
	}
	e.restart()

	fx.own = map[string]string{
		"alex-contributor": alexFam, "bob-contributor": bobFam, "carol-other-archive": carolFam,
		"sam-admin-session": samFam, "sam-family-token": samFam, "sam-mcp-read-draft": samFam, "rita-reader": samFam,
	}

	targets := []invPrivTarget{
		{name: "private", kind: "entry", id: priv, ext: "invpriv:ext:private", marker: invPrivSecret + "-private", owner: "sam"},
		{name: "after_death", kind: "entry", id: ad, ext: "invpriv:ext:after_death", marker: invPrivSecret + "-after_death", owner: "sam"},
		{name: "future_unlock", kind: "entry", id: locked, ext: "invpriv:ext:future_unlock", marker: invPrivSecret + "-future_unlock", owner: "sam", ownerTokenSees: true},
		{name: "softdel_private", kind: "entry", id: soft, ext: "invpriv:ext:softdel", marker: invPrivSecret + "-softdel_private", owner: "sam"},
		{name: "softdel_family", kind: "entry", id: softFam, ext: "invpriv:ext:softfam", marker: invPrivSecret + "-softdel_family", owner: "sam", ownerTokenSees: true},
		{name: "narrowed_seen", kind: "entry", id: narrowed, ext: "invpriv:ext:narrowed", marker: invPrivSecret + "-narrowed_seen", owner: "sam"},
		{name: "private_entity", kind: "entity", id: privEnt, ext: "invpriv:ent:secret", marker: invPrivSecret + "-entity", owner: "sam"},
		{name: "private_event", kind: "event", id: privEv, ext: "invpriv:ev:secret", marker: invPrivSecret + "-event", owner: "sam"},
		{name: "private_draft", kind: "draft", id: dr["id"].(string), marker: invPrivSecret + "-draft", owner: "sam"},
		{name: "promoted_entity_link", kind: "link", id: ln["id"].(string), marker: invPrivSecret + "-promoted_link", owner: "sam"},
		{name: "media_private", kind: "media", id: e.mediaIDs(priv)[0], owner: "sam"},
		{name: "media_narrowed_seen", kind: "media", id: e.mediaIDs(narrowed)[0], owner: "sam"},

		{name: "alex_private", kind: "entry", id: aPriv, ext: "alex:therapy-notes-2024", marker: "ALEXHIDDEN-private", owner: "alex"},
		{name: "alex_after_death", kind: "entry", id: aAD, ext: "alex:ext:after_death", marker: "ALEXHIDDEN-after_death", owner: "alex"},
		{name: "alex_future_unlock", kind: "entry", id: aLocked, ext: "alex:ext:future_unlock", marker: "ALEXHIDDEN-future_unlock", owner: "alex", ownerTokenSees: true},
		{name: "alex_softdel_family", kind: "entry", id: aSoftFam, ext: "alex:ext:softfam", marker: "ALEXHIDDEN-softdel_family", owner: "alex", ownerTokenSees: true},
		{name: "alex_private_entity", kind: "entity", id: ape["id"].(string), ext: "alex:ent:secret", marker: "ALEXHIDDEN-entity", owner: "alex"},
		{name: "alex_private_event", kind: "event", id: apev["id"].(string), ext: "alex:ev:secret", marker: "ALEXHIDDEN-event", owner: "alex"},
		{name: "alex_private_draft", kind: "draft", id: adr["id"].(string), marker: "ALEXHIDDEN-draft", owner: "alex"},
		{name: "alex_media_private", kind: "media", id: e.mediaIDs(aPriv)[0], owner: "alex"},
	}
	targets = append(targets,
		invPrivTarget{name: "agent_hidden", kind: "entry", id: ahSam, ext: "invpriv:ext:agent_hidden", marker: "AGENTHIDDEN-sam", owner: "sam", agentHidden: true},
		invPrivTarget{name: "media_agent_hidden", kind: "media", id: e.mediaIDs(ahSam)[0], owner: "sam", agentHidden: true},
		invPrivTarget{name: "alex_agent_hidden", kind: "entry", id: ahAlex, ext: "alex:ext:agent_hidden", marker: "AGENTHIDDEN-alex", owner: "alex", agentHidden: true},
		invPrivTarget{name: "alex_agent_hidden_disk", kind: "entry", id: ahDisk, ext: "alex:ext:disk_agent_hidden", marker: "AGENTHIDDEN-diskalex", owner: "alex", agentHidden: true, disk: "hidden_from_agents"},
	)
	for _, dc := range disk {
		targets = append(targets, invPrivTarget{name: "alex_disk_" + dc.name, kind: "entry", id: diskIDs[dc.name], ext: "alex:ext:" + dc.name,
			marker: "ALEXHIDDEN-" + dc.name, owner: "alex", disk: dc.field})
	}
	callers := []invPrivCaller{
		{name: "alex-contributor", tok: e.alex, kind: "member", user: "alex"},
		{name: "bob-contributor", tok: e.bob, kind: "member", user: "bob"},
		{name: "rita-reader", tok: e.rita, kind: "reader", user: "rita"},
		{name: "carol-other-archive", tok: carol, kind: "outsider", user: "carol", slug: invPrivOtherSlug},
		{name: "sam-admin-session", tok: e.sam, kind: "admin", user: "sam"},
		{name: "sam-family-token", tok: e.samFamilyToken(), kind: "famtok", user: "sam"},
		{name: "sam-mcp-read-draft", tok: e.samMCPToken(), kind: "mcp", user: "sam"},
	}
	return e, fx, callers, targets
}

// invPrivDiskOddCase: an access-relevant field the server can't understand,
// written straight to entry.json (SCHEMA §6, "Fail closed on access").
type invPrivDiskOddCase struct {
	name        string
	field       string // unlock, visibility, encryption, schema_version
	keepsUnlock bool   // created as a time capsule whose unlock is then garbled
	edit        func(m map[string]any)
}

// body is the API create body of the entry before its disk edit: a family
// entry (a time capsule for the unlock cases) with title and import ID.
func (dc invPrivDiskOddCase) body(title, ext, date string) map[string]any {
	b := map[string]any{"visibility": "family", "title": title, "times": invPrivDateAbout(map[string]any{"date_sort": date})}
	if ext != "" {
		b["external_id"] = ext
	}
	if dc.keepsUnlock {
		b["unlock"] = map[string]any{"at_utc": "2099-01-01T00:00:00Z"}
	}
	return b
}

func invPrivDiskOddCases() []invPrivDiskOddCase {
	return []invPrivDiskOddCase{
		{name: "unlock_unparseable", field: "unlock", keepsUnlock: true, edit: func(m map[string]any) {
			m["unlock"] = map[string]any{"at_utc": "01/01/2099 00:00"}
		}},
		{name: "unlock_leading_space", field: "unlock", keepsUnlock: true, edit: func(m map[string]any) {
			m["unlock"] = map[string]any{"at_utc": " 2099-01-01T00:00:00Z"}
		}},
		{name: "visibility_unknown", field: "visibility", edit: func(m map[string]any) {
			m["visibility"] = "household"
		}},
		{name: "encryption_unknown", field: "encryption", edit: func(m map[string]any) {
			m["encryption"] = map[string]any{"mode": "quantum-v9", "payload_relpath": "payload.json.age", "payload_sha256": strings.Repeat("0", 64)}
		}},
		{name: "schema_v2", field: "schema_version", edit: func(m map[string]any) {
			m["schema_version"] = 2
			m["unlock"] = map[string]any{"at_utc": nil, "at_local": "2099-01-01T00:00", "timezone": "Europe/London"}
		}},
	}
}

// Floors for the rule-23 guard: the sweep's tables may grow, never shrink.
const (
	invPrivSweepMinCallers = 7
	invPrivSweepMinTargets = 25
)

// TestInvPrivHiddenEqualsMissingSweep drives callers × hidden targets × routes.
func TestInvPrivHiddenEqualsMissingSweep(t *testing.T) {
	e, fx, callers, targets := invPrivSweepWorld(t)

	// Snapshot of every hidden entry before the sweep, compared afterwards.
	type entrySnap struct {
		vis     string
		rev     int
		deleted bool
	}
	snap := func(id string) (entrySnap, bool) {
		var s entrySnap
		var del *string
		if err := e.db.QueryRow(`SELECT visibility, current_revision, deleted_utc FROM entries WHERE id = ?`, id).Scan(&s.vis, &s.rev, &del); err != nil {
			return s, false
		}
		s.deleted = del != nil
		return s, true
	}
	before := map[string]entrySnap{}
	for _, tg := range targets {
		if tg.kind == "entry" {
			if s, ok := snap(tg.id); ok {
				before[tg.id] = s
			}
		}
	}
	var drafts []invPrivTarget
	draftBefore := map[string]string{}
	for _, tg := range targets {
		if tg.kind == "draft" {
			drafts = append(drafts, tg)
			var s string
			_ = e.db.QueryRow(`SELECT content_json FROM drafts WHERE id = ?`, tg.id).Scan(&s)
			draftBefore[tg.id] = s
		}
	}

	// Everything a caller must never be told: IDs, import IDs and text of every record hidden from it.
	secretsFor := func(c invPrivCaller) []string {
		var out []string
		for _, tg := range targets {
			if !invPrivHiddenFrom(c, tg) {
				continue
			}
			out = append(out, tg.id)
			if tg.ext != "" {
				out = append(out, tg.ext)
			}
			if tg.marker != "" {
				out = append(out, tg.marker)
			}
		}
		return out
	}

	// Export containment: no hidden record reaches an export made by these callers.
	// (Run before the route cells, which fill the archive with probe entries.)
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
				code, res := se.jsIn(c.slug, "POST", "/export/folder", c.tok, body)
				if code != 200 {
					continue
				}
				dir, _ := res["export_dir"].(string)
				// Content markers anywhere, and no folder/file named after a hidden record.
				// (Hidden IDs may legitimately appear inside probe entries the sweep itself
				// created with that ID as a link ref, so contents are scanned for markers only.)
				root := filepath.Join(e.dataDir, filepath.FromSlash(dir))
				for _, tg := range targets {
					if !invPrivHiddenFrom(c, tg) {
						continue
					}
					var leaks []string
					if tg.marker != "" {
						leaks = invPrivScanDir(root, []string{tg.marker})
					}
					if tg.kind == "entry" {
						_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
							if err == nil && strings.Contains(d.Name(), tg.id) {
								rel, _ := filepath.Rel(root, p)
								leaks = append(leaks, rel+": named after it")
							}
							return nil
						})
					}
					if len(leaks) > 0 {
						t.Errorf("[%s] export %v by %s contains hidden %s: %v", invPrivTargetFinding(tg, f), body, c.name, tg.name, leaks)
					}
				}
			}
		})
	}

	routes := invPrivSweepRoutes()
	cov := newInvPrivCoverage()
	want := 0
	var routeNames, callerNames, targetNames []string
	for _, rt := range routes {
		routeNames = append(routeNames, rt.name)
	}
	for _, tg := range targets {
		targetNames = append(targetNames, tg.name)
	}
	// Callers run in parallel groups; callers acting as the same account share
	// one group so their import-ID namespaces never race.
	groups := map[string][]invPrivCaller{}
	var groupOrder []string
	for _, c := range callers {
		callerNames = append(callerNames, c.name)
		if _, ok := groups[c.user]; !ok {
			groupOrder = append(groupOrder, c.user)
		}
		groups[c.user] = append(groups[c.user], c)
		for _, tg := range targets {
			if !invPrivHiddenFrom(c, tg) {
				continue
			}
			for _, rt := range routes {
				if invPrivContains(rt.kinds, tg.kind) && !(rt.useExt && tg.ext == "") && (rt.skip == nil || !rt.skip(c, tg)) {
					want++
				}
			}
		}
	}
	t.Run("cells", func(t *testing.T) {
		for _, user := range groupOrder {
			group := groups[user]
			t.Run("as-"+user, func(t *testing.T) {
				t.Parallel()
				for _, c := range group {
					invPrivSweepCaller(t, e, fx, c, targets, routes, secretsFor(c), cov)
				}
			})
		}
	})
	for _, c := range callers {
		if (c.kind == "member" || c.kind == "admin" || c.kind == "famtok" || c.kind == "outsider") && !cov.wrote[c.name] && !invPrivSubtestFiltered() {
			t.Errorf("[RULE-23] %s never got a 2xx for a never-used probe; its write cells only ever hit refusals and prove nothing", c.name)
		}
	}
	cov.check(t, "hidden==missing sweep", want, callerNames, targetNames, routeNames)
	if len(callers) < invPrivSweepMinCallers || len(targets) < invPrivSweepMinTargets {
		t.Errorf("[RULE-23] hidden==missing sweep table shrank: %d callers (floor %d), %d targets (floor %d)", len(callers), invPrivSweepMinCallers, len(targets), invPrivSweepMinTargets)
	}

	// Nothing hidden may have been changed by any of the above.
	for _, tg := range targets {
		switch tg.kind {
		case "entity":
			var vis string
			_ = e.db.QueryRow(`SELECT visibility FROM entities WHERE id = ?`, tg.id).Scan(&vis)
			if vis != "private" {
				t.Errorf("[R2-B12] after sweep %s has visibility %q (promoted by a caller who cannot see it)", tg.name, vis)
			}
		case "event":
			var vis string
			_ = e.db.QueryRow(`SELECT visibility FROM shared_events WHERE id = ?`, tg.id).Scan(&vis)
			if vis != "private" {
				t.Errorf("[R2-B12] after sweep %s has visibility %q", tg.name, vis)
			}
		case "link":
			if _, b := e.raw("GET", "/entity-links", e.alex, nil); strings.Contains(b, tg.id) {
				t.Errorf("[R4-P3] after sweep %s is visible to alex (promoted by a caller who cannot see it)", tg.name)
			}
		case "entry":
			b, ok := before[tg.id]
			if !ok {
				continue
			}
			a, ok := snap(tg.id)
			if !ok {
				t.Errorf("[R1-#14] after sweep hidden %s entry is gone from the DB", tg.name)
				continue
			}
			if a != b {
				t.Errorf("[R1-#14] after sweep hidden %s entry changed: %+v -> %+v", tg.name, b, a)
			}
			if b.deleted {
				if st := e.readFile(filepath.Join(e.entryDir(tg.id), "entry.state.json")); !strings.Contains(st, "deleted_utc\": \"") && !strings.Contains(st, "deleted_utc\":\"") {
					t.Errorf("[R2-B13] after sweep soft-deleted %s entry was restored on disk", tg.name)
				}
			}
			var n int
			_ = e.db.QueryRow(`SELECT COUNT(*) FROM entries WHERE shared_from_entry_id = ?`, tg.id).Scan(&n)
			if n != 0 {
				t.Errorf("[R1-#14] after sweep hidden %s entry has %d shared copies", tg.name, n)
			}
		}
	}
	var pins int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM entry_world_pins WHERE entry_id = ?`, targets[0].id).Scan(&pins)
	if pins != 1 {
		t.Errorf("[R1-#15] after sweep sam's private entry has %d pins, want 1", pins)
	}
	for _, d := range drafts {
		var s string
		_ = e.db.QueryRow(`SELECT content_json FROM drafts WHERE id = ?`, d.id).Scan(&s)
		if s != draftBefore[d.id] {
			t.Errorf("[R1-#14] after sweep %s changed or vanished: %q", d.name, invPrivTrunc(s))
		}
	}
}

// invPrivSweepCaller drives one caller over every hidden target and route.
func invPrivSweepCaller(t *testing.T, e *invPrivEnv, fx *invPrivSweepFixture, c invPrivCaller, targets []invPrivTarget, routes []invPrivRoute, secrets []string, cov *invPrivCoverage) {
	for _, tg := range targets {
		if !invPrivHiddenFrom(c, tg) {
			continue
		}
		for _, rt := range routes {
			if !invPrivContains(rt.kinds, tg.kind) || (rt.useExt && tg.ext == "") || (rt.skip != nil && rt.skip(c, tg)) {
				continue
			}
			tg, rt := tg, rt
			t.Run(c.name+"/"+tg.name+"/"+rt.name, func(t *testing.T) {
				se := *e
				se.t = t
				real, fake := tg.id, tg.fakeID()
				if rt.useExt {
					real, fake = tg.ext, fx.freshExt()
				}
				c1, b1 := rt.run(&se, fx, c, real)
				c2, b2 := rt.run(&se, fx, c, fake)
				cov.hit(c.name, tg.name, rt.name, c2 >= 200 && c2 < 300, c1, c2)
				if rt.useExt && tg.kind == "entry" && c1 == 201 {
					// The probe created an entry of the caller's own under the hidden
					// record's import ID (correct for another owner's ID). Remove it so a
					// later caller acting as the same account starts from a clean namespace.
					var created map[string]any
					if json.Unmarshal([]byte(b1), &created) == nil {
						if id, _ := created["id"].(string); id != "" && id != tg.id {
							se.rawIn(c.slug, "DELETE", "/entries/"+id+"?hard=true", fx.session[c.user], nil)
						}
					}
				}
				n1, n2 := invPrivNormalize(b1, real), invPrivNormalize(b2, fake)
				f := invPrivSweepFindingFor(rt, c, tg)

				// Rule 10: the owner's own narrower token gets a content-free 409 for
				// an import ID its owner already uses on a live entry it can't see.
				ownNarrower := rt.useExt && tg.kind == "entry" && c.kind == "famtok" && c.user == tg.owner && !strings.HasPrefix(tg.name, "softdel")
				switch {
				case ownNarrower:
					if c1 != 409 || !invPrivExactError(b1, invPrivConflictError) {
						ff := "RULE-10"
						if tg.name == "narrowed_seen" {
							ff = "R4-S6a"
						}
						t.Errorf("[%s] %s reusing its owner's import ID of the hidden %s entry answered %d %s ; want exactly 409 {\"error\":\"conflict\"} (SCHEMA §8, Security mechanisms, 4)",
							ff, c.name, tg.name, c1, invPrivTrunc(b1))
					}
				case c1 != c2 || n1 != n2:
					t.Errorf("[%s] %s probing hidden %s via %s: hidden answered %d %s ; missing answered %d %s",
						f, c.name, tg.name, rt.name, c1, invPrivTrunc(n1), c2, invPrivTrunc(n2))
				}
				// Rule 8: no answer (error or not) carries another hidden record's
				// identifiers, import IDs or text. The probe itself is the caller's
				// own input, and its echo is already compared with the missing case.
				for _, s := range secrets {
					if s == real || s == "" {
						continue
					}
					if strings.Contains(b1, s) {
						what := "response"
						if c1 >= 400 {
							what = "error"
						}
						t.Errorf("[%s] %s via %s on hidden %s: the %s (%d) echoes hidden identifier/text %q: %s", f, c.name, rt.name, tg.name, what, c1, s, invPrivTrunc(b1))
					}
				}
			})
		}
	}
}

// invPrivTargetFinding labels a leak of tg's content outside the route sweep.
func invPrivTargetFinding(tg invPrivTarget, fallback string) string {
	switch {
	case tg.kind == "link":
		return "R4-P3"
	case tg.disk == "unlock":
		return "R4-S4"
	case tg.disk == "visibility":
		return "R4-S5"
	case tg.disk != "":
		return "RULE-21"
	case strings.Contains(tg.name, "softdel_family") || tg.name == "narrowed_seen":
		return "RULE-8"
	}
	return fallback
}
