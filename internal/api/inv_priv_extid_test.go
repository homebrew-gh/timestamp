package api

// INVARIANTS.md #10 "Import IDs mean never import twice, and never cross
// owners" — SCHEMA §8, Security mechanisms, 4:
//   - entry external_ids are unique per (archive, owner) whatever the
//     visibility; another owner's identical value is never a match and never
//     an oracle (indistinguishable from a fresh one);
//   - the same owner retrying with a caller that can see the entry gets 200
//     with the existing entry, and no new row;
//   - the owner's own narrower token gets a content-free 409 {"error":"conflict"},
//     identical for every such case;
//   - archive-wide entities converge on one per (archive, external_id);
//     private entities are per owner and never collide across owners.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestInvPrivExternalIDNoCrossOwnerLeakOrOracle(t *testing.T) {
	e := invPrivSetup(t)
	e.newArchive(invPrivOtherSlug)
	carol := e.inviteTo(invPrivOtherSlug, "carol", "contributor")
	famTok := e.samFamilyToken()
	fresh := 0
	freshExt := func() string { fresh++; return fmt.Sprintf("invpriv:fresh:%06d", fresh) }
	countExt := func(owner, ext string) int {
		var n int
		_ = e.db.QueryRow(`SELECT COUNT(*) FROM entries e JOIN users u ON u.id = e.owner_user_id WHERE u.username = ? AND e.external_id = ? AND e.deleted_utc IS NULL`, owner, ext).Scan(&n)
		return n
	}

	// --- Entries ---
	samExts := map[string]string{}
	kinds := []string{"private", "after_death", "future_unlock"}
	for _, v := range []struct {
		name, vis string
		unlock    bool
	}{{"private", "private", false}, {"after_death", "after_death", false}, {"future_unlock", "family", true}} {
		ext := "dayone:entry:" + v.name
		body := map[string]any{"visibility": v.vis, "title": invPrivSecret + "-title-" + v.name, "body": invPrivSecret + "-body", "external_id": ext}
		if v.unlock {
			body["unlock"] = map[string]any{"at_utc": "2099-01-01T00:00:00Z"}
		}
		samExts[v.name] = e.mustEntry(e.sam, body)
		samExts[v.name+":ext"] = ext
	}
	create := func(e *invPrivEnv, slug, tok, ext string) (int, string) {
		return e.rawIn(slug, "POST", "/entries", tok, map[string]any{"visibility": "family", "title": "probe", "external_id": ext, "times": invPrivTimes()})
	}
	viaDone := func(e *invPrivEnv, slug, tok, ext string) (int, string) {
		code, body := e.rawIn(slug, "POST", "/drafts", tok, map[string]any{"record_type": "entry", "content": map[string]any{"visibility": "family", "title": "probe", "external_id": ext, "times": invPrivTimes()}})
		if code != 201 {
			return code, body
		}
		var d map[string]any
		_ = json.Unmarshal([]byte(body), &d)
		return e.rawIn(slug, "POST", "/drafts/"+d["id"].(string)+"/done", tok, nil)
	}
	paths := []struct {
		name string
		fn   func(e *invPrivEnv, slug, tok, ext string) (int, string)
	}{{"POST entries", create}, {"draft Done", viaDone}}

	// Another owner's identical import ID is never a match and never an oracle.
	type entryCaller struct{ name, slug, tok string }
	for _, c := range []entryCaller{
		{"alex-contributor", "", e.alex},
		{"bob-contributor", "", e.bob},
		{"rita-reader", "", e.rita},
		{"carol-other-archive", invPrivOtherSlug, carol},
	} {
		for _, kind := range kinds {
			for _, path := range paths {
				c, kind, path := c, kind, path
				t.Run(c.name+"/"+kind+"/"+path.name, func(t *testing.T) {
					se := *e
					se.t = t
					realExt, fake := samExts[kind+":ext"], freshExt()
					c1, b1 := path.fn(&se, c.slug, c.tok, realExt)
					c2, b2 := path.fn(&se, c.slug, c.tok, fake)
					n1, n2 := invPrivNormalize(b1, realExt), invPrivNormalize(b2, fake)
					if c1 != c2 || n1 != n2 {
						t.Errorf("[R2-A4] %s %s with sam's %s external_id answered %d %s ; with a fresh one %d %s",
							c.name, path.name, kind, c1, invPrivTrunc(n1), c2, invPrivTrunc(n2))
					}
					if strings.Contains(b1, invPrivSecret) || strings.Contains(b1, samExts[kind]) {
						t.Errorf("[R2-A4] %s %s with sam's %s external_id received sam's entry: %s", c.name, path.name, kind, invPrivTrunc(b1))
					}
				})
			}
		}
	}

	// The owner's own narrower token: a content-free 409, identical in every case, and no new row.
	t.Run("owner-narrower-token", func(t *testing.T) {
		se := *e
		se.t = t
		var bodies []string
		for _, kind := range []string{"private", "after_death"} {
			for _, path := range paths {
				ext := samExts[kind+":ext"]
				code, body := path.fn(&se, "", famTok, ext)
				if code != 409 || !invPrivExactError(body, invPrivConflictError) {
					t.Errorf("[RULE-10] sam's family-only token, %s with the import ID of sam's %s entry -> %d %s ; want exactly 409 {\"error\":\"conflict\"}", path.name, kind, code, invPrivTrunc(body))
				}
				if strings.Contains(body, invPrivSecret) || strings.Contains(body, samExts[kind]) || strings.Contains(body, ext) {
					t.Errorf("[RULE-10] sam's family-only token conflict body carries content or IDs: %s", invPrivTrunc(body))
				}
				bodies = append(bodies, body)
				if n := countExt("sam", ext); n != 1 {
					t.Errorf("[RULE-10] after sam's family-only token reused the import ID of his %s entry (%s) he has %d live entries with it, want 1", kind, path.name, n)
				}
			}
		}
		for i := 1; i < len(bodies); i++ {
			if bodies[i] != bodies[0] {
				t.Errorf("[RULE-10] owner's narrower-token conflicts differ between cases: %q vs %q", bodies[0], bodies[i])
			}
		}
		// A narrower token that *can* see the entry (sam's own family time capsule) gets it back.
		for _, path := range paths {
			ext := samExts["future_unlock:ext"]
			code, b := path.fn(&se, "", famTok, ext)
			var res map[string]any
			_ = json.Unmarshal([]byte(b), &res)
			if code != 200 || res["id"] != samExts["future_unlock"] {
				t.Errorf("[RULE-10] sam's family-only token, %s with the import ID of his own visible family capsule -> %d id=%v ; want 200 with the existing entry %s", path.name, code, res["id"], samExts["future_unlock"])
			}
			if n := countExt("sam", ext); n != 1 {
				t.Errorf("[RULE-10] retrying a visible import ID through %s left %d live entries with it, want 1", path.name, n)
			}
		}
	})

	// The same owner retrying through a caller that can see the entry: 200 with the existing entry, unchanged, whatever visibility the retry asks for.
	t.Run("owner-retry-returns-existing", func(t *testing.T) {
		se := *e
		se.t = t
		before := e.treeHash()
		for _, kind := range kinds {
			for _, path := range paths {
				ext := samExts[kind+":ext"]
				code, b := path.fn(&se, "", e.sam, ext)
				var res map[string]any
				_ = json.Unmarshal([]byte(b), &res)
				if code != 200 || res["id"] != samExts[kind] {
					t.Errorf("[RULE-10] sam retrying the import ID of his %s entry via %s (asking for family) -> %d id=%v ; want 200 with the existing entry %s", kind, path.name, code, res["id"], samExts[kind])
				}
				if n := countExt("sam", ext); n != 1 {
					t.Errorf("[R4-S6a] sam retrying the import ID of his %s entry via %s left %d live entries with it, want 1 (import IDs mean never import twice)", kind, path.name, n)
				}
			}
		}
		if d := invPrivTreeDiff(before, e.treeHash()); len(d) > 0 {
			t.Errorf("[RULE-10] idempotent retries changed files on disk: %v", d)
		}
	})
	for _, kind := range kinds {
		var title string
		var rev int
		_ = e.db.QueryRow(`SELECT COALESCE(title,''), current_revision FROM entries WHERE id = ?`, samExts[kind]).Scan(&title, &rev)
		if !strings.Contains(title, invPrivSecret) || rev != 1 {
			t.Errorf("[R2-A4] sam's %s entry was modified through an external_id retry (title=%q rev=%d)", kind, title, rev)
		}
	}

	// --- Entities ---
	// sam's private entity import IDs, one per probing caller so the archive-wide
	// namespace (where a match returns the existing entity) is never shared between probes.
	entityCallers := []struct{ name, slug, tok string }{{"alex-contributor", "", e.alex}, {"rita-reader", "", e.rita}, {"sam-family-token", "", famTok}, {"carol-other-archive", invPrivOtherSlug, carol}}
	for _, c := range entityCallers {
		e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": invPrivSecret + "-therapist", "visibility": "private", "external_id": "contacts:dr-smith-" + c.name})
	}
	for _, c := range entityCallers {
		for _, vis := range []string{"archive", "private"} {
			c, vis := c, vis
			t.Run("entity/"+c.name+"/"+vis, func(t *testing.T) {
				se := *e
				se.t = t
				real, fake := "contacts:dr-smith-"+c.name, freshExt()
				c1, b1 := se.rawIn(c.slug, "POST", "/entities", c.tok, map[string]any{"name": "probe", "visibility": vis, "external_id": real})
				c2, b2 := se.rawIn(c.slug, "POST", "/entities", c.tok, map[string]any{"name": "probe", "visibility": vis, "external_id": fake})
				n1, n2 := invPrivNormalize(b1, real), invPrivNormalize(b2, fake)
				if c1 != c2 || n1 != n2 {
					t.Errorf("[R3-N10] %s creating a %s entity with sam's private entity external_id answered %d %s ; with a fresh one %d %s",
						c.name, vis, c1, invPrivTrunc(n1), c2, invPrivTrunc(n2))
				}
				if strings.Contains(b1, invPrivSecret) {
					t.Errorf("[R3-N10] %s received sam's private entity: %s", c.name, invPrivTrunc(b1))
				}
			})
		}
	}
	// Squatting: alex claiming an external_id first must not block sam's own private import.
	e.mustOK(201, "POST", "/entities", e.alex, map[string]any{"name": "alex's", "visibility": "private", "external_id": "contacts:squat"})
	if code, res := e.js("POST", "/entities", e.sam, map[string]any{"name": "sam's", "visibility": "private", "external_id": "contacts:squat"}); code != 201 {
		t.Errorf("[R3-N10] alex's private entity external_id blocks sam's private import of the same external_id: %d %v", code, res)
	}
	countEntities := func(ext string) int {
		var n int
		_ = e.db.QueryRow(`SELECT COUNT(*) FROM entities WHERE archive_id = ? AND external_id = ?`, e.archID, ext).Scan(&n)
		return n
	}
	// Two members importing the same GEDCOM converge on one archive-wide person.
	first := e.mustOK(201, "POST", "/entities", e.alex, map[string]any{"name": "Great-grandpa", "visibility": "archive", "external_id": "gedcom:@I1@"})
	if code, res := e.js("POST", "/entities", e.bob, map[string]any{"name": "Great-grandpa (bob's import)", "visibility": "archive", "external_id": "gedcom:@I1@"}); code != 200 || res["id"] != first["id"] {
		t.Errorf("[R4-S6b] bob creating an archive-wide entity with an existing archive-wide external_id -> %d id=%v ; want 200 with the existing entity %v", code, res["id"], first["id"])
	}
	if n := countEntities("gedcom:@I1@"); n != 1 {
		t.Errorf("[R4-S6b] archive holds %d entities with archive-wide external_id gedcom:@I1@, want 1", n)
	}
	// The same owner importing a private entity twice never makes a second row.
	e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": "Dup", "visibility": "private", "external_id": "contacts:dup"})
	if code, res := e.js("POST", "/entities", e.sam, map[string]any{"name": "Dup again", "visibility": "private", "external_id": "contacts:dup"}); code == 201 {
		t.Errorf("[RULE-10] sam's second private entity with the same external_id was created (201 %v); private entity import IDs are unique per owner", res["id"])
	}
	if n := countEntities("contacts:dup"); n != 1 {
		t.Errorf("[RULE-10] sam holds %d private entities with external_id contacts:dup, want 1", n)
	}
	// Promoting a private entity whose import ID an archive-wide one already has:
	// 409 naming the existing (visible) entity, and the private one stays private.
	aw := e.mustOK(201, "POST", "/entities", e.alex, map[string]any{"name": "Aunt May", "visibility": "archive", "external_id": "gedcom:@I2@"})
	code, mine := e.js("POST", "/entities", e.sam, map[string]any{"name": "Aunt May (sam's notes)", "visibility": "private", "external_id": "gedcom:@I2@"})
	if code != 201 {
		t.Errorf("[RULE-10] sam's private entity with an import ID an archive-wide entity already has -> %d %v ; private entities never collide with archive-wide ones", code, mine)
	} else {
		code, b := e.raw("POST", "/entities/"+mine["id"].(string)+"/make-archive-wide", e.sam, nil)
		var res map[string]any
		_ = json.Unmarshal([]byte(b), &res)
		if code != 409 || res["error"] != invPrivConflictError || res["existing_id"] != aw["id"] || len(res) != 2 {
			t.Errorf("[R4-S6b] promoting a private entity onto an existing archive-wide import ID -> %d %s ; want exactly 409 {\"error\":\"conflict\",\"existing_id\":%q}", code, invPrivTrunc(b), aw["id"])
		}
		var vis string
		_ = e.db.QueryRow(`SELECT visibility FROM entities WHERE id = ?`, mine["id"]).Scan(&vis)
		if vis != "private" {
			t.Errorf("[R4-S6b] the refused promotion left sam's entity with visibility %q", vis)
		}
	}

	// --- Shared events ---
	for _, c := range entityCallers {
		e.mustOK(201, "POST", "/shared-events", e.sam, map[string]any{"title": invPrivSecret + "-event", "date_sort": "2001-02-03", "visibility": "private", "external_id": "calendar:secret-" + c.name})
	}
	for _, c := range entityCallers {
		c := c
		t.Run("shared-event/"+c.name, func(t *testing.T) {
			se := *e
			se.t = t
			real, fake := "calendar:secret-"+c.name, freshExt()
			c1, b1 := se.rawIn(c.slug, "POST", "/shared-events", c.tok, map[string]any{"title": "probe", "date_sort": "2001-02-03", "visibility": "archive", "external_id": real})
			c2, b2 := se.rawIn(c.slug, "POST", "/shared-events", c.tok, map[string]any{"title": "probe", "date_sort": "2001-02-03", "visibility": "archive", "external_id": fake})
			n1, n2 := invPrivNormalize(b1, real), invPrivNormalize(b2, fake)
			if c1 != c2 || n1 != n2 || strings.Contains(b1, invPrivSecret) {
				t.Errorf("[R3-N10] %s creating a shared event with sam's private event external_id answered %d %s ; with a fresh one %d %s",
					c.name, c1, invPrivTrunc(n1), c2, invPrivTrunc(n2))
			}
		})
	}
}
