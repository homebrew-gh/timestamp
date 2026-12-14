package api

// INVARIANTS.md #10 "No lookup crosses owners" — external_id idempotency and
// uniqueness on entries, entities and shared events must not detect, read or
// squat someone else's private record: reusing another owner's private
// external_id must give exactly the result a never-used one gives.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestInvPrivExternalIDNoCrossOwnerLeakOrOracle(t *testing.T) {
	e := invPrivSetup(t)
	famTok := e.samFamilyToken()
	fresh := 0
	freshExt := func() string { fresh++; return fmt.Sprintf("invpriv:fresh:%06d", fresh) }

	// --- Entries ---
	samExts := map[string]string{}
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
	type entryCaller struct {
		name, tok string
		skip      map[string]bool
	}
	entryCallers := []entryCaller{
		{"alex-contributor", e.alex, nil},
		{"bob-contributor", e.bob, nil},
		{"rita-reader", e.rita, nil},
		{"sam-family-token", famTok, map[string]bool{"future_unlock": true}}, // sam's own token may see his own capsule
	}
	create := func(e *invPrivEnv, tok, ext string) (int, string) {
		return e.raw("POST", "/entries", tok, map[string]any{"visibility": "family", "title": "probe", "external_id": ext, "times": invPrivTimes()})
	}
	viaDone := func(e *invPrivEnv, tok, ext string) (int, string) {
		code, body := e.raw("POST", "/drafts", tok, map[string]any{"record_type": "entry", "content": map[string]any{"visibility": "family", "title": "probe", "external_id": ext, "times": invPrivTimes()}})
		if code != 201 {
			return code, body
		}
		var d map[string]any
		_ = json.Unmarshal([]byte(body), &d)
		return e.raw("POST", "/drafts/"+d["id"].(string)+"/done", tok, nil)
	}
	for _, c := range entryCallers {
		for _, kind := range []string{"private", "after_death", "future_unlock"} {
			if c.skip[kind] {
				continue
			}
			for _, path := range []struct {
				name string
				fn   func(e *invPrivEnv, tok, ext string) (int, string)
			}{{"POST entries", create}, {"draft Done", viaDone}} {
				c, kind, path := c, kind, path
				t.Run(c.name+"/"+kind+"/"+path.name, func(t *testing.T) {
					se := *e
					se.t = t
					realExt, fake := samExts[kind+":ext"], freshExt()
					c1, b1 := path.fn(&se, c.tok, realExt)
					c2, b2 := path.fn(&se, c.tok, fake)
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
	for _, kind := range []string{"private", "after_death", "future_unlock"} {
		var title string
		var rev int
		_ = e.db.QueryRow(`SELECT COALESCE(title,''), current_revision FROM entries WHERE id = ?`, samExts[kind]).Scan(&title, &rev)
		if !strings.Contains(title, invPrivSecret) || rev != 1 {
			t.Errorf("[R2-A4] sam's %s entry was modified through another caller's external_id (title=%q rev=%d)", kind, title, rev)
		}
	}

	// --- Entities ---
	e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"name": invPrivSecret + "-therapist", "visibility": "private", "external_id": "contacts:dr-smith"})
	entityCallers := []struct{ name, tok string }{{"alex-contributor", e.alex}, {"rita-reader", e.rita}, {"sam-family-token", famTok}}
	for _, c := range entityCallers {
		for _, vis := range []string{"archive", "private"} {
			c, vis := c, vis
			t.Run("entity/"+c.name+"/"+vis, func(t *testing.T) {
				se := *e
				se.t = t
				fake := freshExt()
				c1, b1 := se.raw("POST", "/entities", c.tok, map[string]any{"name": "probe", "visibility": vis, "external_id": "contacts:dr-smith"})
				c2, b2 := se.raw("POST", "/entities", c.tok, map[string]any{"name": "probe", "visibility": vis, "external_id": fake})
				n1, n2 := invPrivNormalize(b1, "contacts:dr-smith"), invPrivNormalize(b2, fake)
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

	// --- Shared events ---
	e.mustOK(201, "POST", "/shared-events", e.sam, map[string]any{"title": invPrivSecret + "-event", "date_sort": "2001-02-03", "visibility": "private", "external_id": "calendar:secret"})
	for _, c := range entityCallers {
		c := c
		t.Run("shared-event/"+c.name, func(t *testing.T) {
			se := *e
			se.t = t
			fake := freshExt()
			c1, b1 := se.raw("POST", "/shared-events", c.tok, map[string]any{"title": "probe", "date_sort": "2001-02-03", "visibility": "archive", "external_id": "calendar:secret"})
			c2, b2 := se.raw("POST", "/shared-events", c.tok, map[string]any{"title": "probe", "date_sort": "2001-02-03", "visibility": "archive", "external_id": fake})
			n1, n2 := invPrivNormalize(b1, "calendar:secret"), invPrivNormalize(b2, fake)
			if c1 != c2 || n1 != n2 || strings.Contains(b1, invPrivSecret) {
				t.Errorf("[R3-N10] %s creating a shared event with sam's private event external_id answered %d %s ; with a fresh one %d %s",
					c.name, c1, invPrivTrunc(n1), c2, invPrivTrunc(n2))
			}
		})
	}
}
