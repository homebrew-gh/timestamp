package api

// Phase 4 target tests: the sync feed (SCHEMA §12.2, PHASE4_PROPOSALS.md P4-4,
// approved by Sam 18 Dec 2026). A synced copy always equals what the person
// could list right now, paging never skips or repeats, and nothing in an
// answer, its cursor or its shape reveals an entry, or that something
// changed, that the caller couldn't see (rule 10).

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"
)

// p4Sync is a sync client: it keeps a copy of one archive for one caller.
type p4Sync struct {
	e      *invPrivEnv
	name   string
	tok    string
	slug   string
	cursor string
	copy   map[string]string // id -> title ("" when none)
	bodies []string          // every raw answer, for leak checks
}

func (e *invPrivEnv) p4Client(name, tok string) *p4Sync {
	return &p4Sync{e: e, name: name, tok: tok, copy: map[string]string{}}
}

func p4ChangesPath(cursor string, limit int) string {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", fmt.Sprint(limit))
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	p := "/changes"
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	return p
}

type p4Item struct {
	kind    string // "changed" or "removed"
	id      string
	pos     int
	deleted bool
	title   string
}

// page fetches one page and checks its shape; it returns the items in pos
// order and whether more is left.
func (c *p4Sync) page(t *testing.T, limit int) ([]p4Item, bool) {
	t.Helper()
	code, body := c.e.rawIn(c.slug, "GET", p4ChangesPath(c.cursor, limit), c.tok, nil)
	if code != 200 {
		t.Fatalf("[§12.2] %s GET /changes -> %d %s", c.name, code, invPrivTrunc(body))
	}
	c.bodies = append(c.bodies, body)
	if strings.Contains(body, "change_seq") {
		t.Errorf("[§12.2][P4-4] %s: the feed sends change_seq, the server-wide counter: %s", c.name, invPrivTrunc(body))
	}
	var res struct {
		Changed    []map[string]any `json:"changed"`
		Removed    []map[string]any `json:"removed"`
		NextCursor *string          `json:"next_cursor"`
		More       *bool            `json:"more"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil || res.Changed == nil || res.Removed == nil || res.NextCursor == nil || res.More == nil {
		t.Fatalf("[§12.2] %s: answer is not {changed, removed, next_cursor, more}: %s", c.name, invPrivTrunc(body))
	}
	var items []p4Item
	for _, kind := range []string{"changed", "removed"} {
		list := res.Changed
		if kind == "removed" {
			list = res.Removed
		}
		for _, m := range list {
			it := p4Item{kind: kind}
			it.id, _ = m["id"].(string)
			if ref, _ := m["ref"].(string); ref != "timestamp:entry:"+it.id || it.id == "" {
				t.Errorf("[§12.2] %s %s item has ref %q for id %q", c.name, kind, m["ref"], it.id)
			}
			pf, ok := m["pos"].(float64)
			if !ok {
				t.Errorf("[§12.2] %s %s item %s has no pos", c.name, kind, it.id)
			}
			it.pos = int(pf)
			if kind == "changed" {
				d, ok := m["deleted"].(bool)
				if !ok {
					t.Errorf("[§12.2] %s changed item %s lacks a deleted flag", c.name, it.id)
				}
				it.deleted = d
				if d {
					for k := range m {
						if k != "ref" && k != "id" && k != "pos" && k != "deleted" {
							t.Errorf("[§12.2] %s: a deleted marker for %s carries %q; it must be only {ref, id, pos, deleted}", c.name, it.id, k)
						}
					}
				} else {
					if _, ok := m["date"]; !ok {
						t.Errorf("[§12.2] %s changed item %s is not an EntrySummary (no date)", c.name, it.id)
					}
					it.title, _ = m["title"].(string)
				}
			} else if len(m) != 3 {
				t.Errorf("[§12.2] %s removed item %v must be exactly {ref, id, pos}", c.name, m)
			}
			items = append(items, it)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].pos < items[j].pos })
	for i, it := range items {
		if it.pos != i+1 {
			t.Fatalf("[§12.2] %s: pos values are not 1..%d in one merged page: %v", c.name, len(items), items)
		}
	}
	if limit > 0 && len(items) > limit {
		t.Errorf("[§12.2] %s: %d items on a page with limit %d", c.name, len(items), limit)
	}
	if *res.More && len(items) == 0 {
		t.Errorf("[§12.2] %s: more is true on an empty page", c.name)
	}
	c.cursor = *res.NextCursor
	return items, *res.More
}

// run pages until more is false, applies everything, and (no writes happen
// meanwhile) checks that no entry comes twice.
func (c *p4Sync) run(t *testing.T, limit int) []p4Item {
	t.Helper()
	var all []p4Item
	seen := map[string]bool{}
	for pages := 0; ; pages++ {
		if pages > 500 {
			t.Fatalf("%s: feed never ends", c.name)
		}
		items, more := c.page(t, limit)
		for _, it := range items {
			if seen[it.id] {
				t.Errorf("[§12.2][done-when 5] %s: entry %s came twice in one quiet sync (limit %d)", c.name, it.id, limit)
			}
			seen[it.id] = true
			switch {
			case it.kind == "removed" || it.deleted:
				delete(c.copy, it.id)
			default:
				c.copy[it.id] = it.title
			}
		}
		all = append(all, items...)
		if !more {
			return all
		}
	}
}

// listing is what the caller can list right now (GET .../view/entries).
func (c *p4Sync) listing(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	cur := ""
	for {
		p := "/view/entries?limit=200"
		if cur != "" {
			p += "&cursor=" + url.QueryEscape(cur)
		}
		code, res := c.e.jsIn(c.slug, "GET", p, c.tok, nil)
		if code != 200 {
			t.Fatalf("%s list -> %d %v", c.name, code, res)
		}
		for _, x := range invPrivList(res, "entries") {
			m := x.(map[string]any)
			title, _ := m["title"].(string)
			out[m["id"].(string)] = title
		}
		next, _ := res["next_cursor"].(string)
		if next == "" {
			return out
		}
		cur = next
	}
}

func (c *p4Sync) mustMatchListing(t *testing.T, when string) {
	t.Helper()
	want := c.listing(t)
	if len(want) == 0 {
		t.Fatalf("%s %s: the listing is empty; the check would pass vacuously", c.name, when)
	}
	for id, title := range want {
		got, ok := c.copy[id]
		if !ok {
			t.Errorf("[§12.2][done-when 5] %s %s: synced copy lacks %s (%q) that the list shows", c.name, when, id, title)
		} else if got != title {
			t.Errorf("[§12.2] %s %s: synced copy has %s as %q, the list as %q", c.name, when, id, got, title)
		}
	}
	for id, title := range c.copy {
		if _, ok := want[id]; !ok {
			t.Errorf("[§12.2][done-when 5] %s %s: synced copy keeps %s (%q) that the list no longer shows", c.name, when, id, title)
		}
	}
}

// TestInvP4SyncCopyMatchesTheList: ROADMAP Phase 4 done-when 5. Every
// caller's synced copy equals their listing after a mixed stream of
// changes and removals, paged at many sizes.
func TestInvP4SyncCopyMatchesTheList(t *testing.T) {
	e := invPrivSetup(t)
	e.world("p4-wi-1", "2001-02-03", "Pinned headline")
	famTok := e.samFamilyToken()
	mcpTok := e.samMCPToken()
	clients := []*p4Sync{
		e.p4Client("sam", e.sam), e.p4Client("alex", e.alex), e.p4Client("rita", e.rita),
		e.p4Client("sam-family-token", famTok), e.p4Client("sam-mcp-token", mcpTok),
	}
	round := 0
	syncAll := func(when string) {
		t.Helper()
		round++
		for i, c := range clients {
			c.run(t, []int{1, 2, 3, 500, 7}[(round+i)%5])
			c.mustMatchListing(t, when)
		}
	}

	f1 := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "F1 picnic"})
	p1 := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "P1 diary"})
	f3 := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "F3 doomed"})
	a1 := e.mustEntry(e.alex, map[string]any{"visibility": "family", "title": "A1 alex family"})
	e.mustEntry(e.alex, map[string]any{"visibility": "private", "title": "AP alex private"})
	syncAll("after the first entries (full listing)")

	e.mustOK(200, "PATCH", "/entries/"+f1, e.sam, map[string]any{"expected_revision": 1, "title": "F1 picnic, revised"})
	e.mustOK(201, "POST", "/entries/"+f1+"/pins", e.alex, map[string]any{"world_item_id": "p4-wi-1"})
	syncAll("after a revision and a pin")

	e.mustOK(200, "PATCH", "/entries/"+f1, e.sam, map[string]any{"expected_revision": 2, "visibility": "private"})
	c1 := e.mustOK(201, "POST", "/entries/"+p1+"/share", e.sam, map[string]any{"expected_revision": 1})["id"].(string)
	syncAll("after narrowing F1 and sharing P1")

	// Done-when 5: narrowing a shared entry back to private removes it from the other person's copy.
	e.mustOK(200, "PATCH", "/entries/"+c1, e.sam, map[string]any{"expected_revision": 1, "visibility": "private"})
	e.mustOK(204, "DELETE", "/entries/"+a1, e.alex, nil)
	syncAll("after narrowing the shared copy and a soft delete")
	if _, ok := clients[1].copy[c1]; ok {
		t.Errorf("[done-when 5] alex's synced copy still holds the shared entry after it was narrowed back to private")
	}

	e.mustOK(200, "POST", "/entries/"+a1+"/restore", e.sam, nil)
	f2 := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "F2 capsule later"})
	syncAll("after a restore and a new entry")

	e.mustOK(200, "PATCH", "/entries/"+f2, e.sam, map[string]any{"expected_revision": 1, "unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}})
	e.mustOK(204, "DELETE", "/entries/"+f3+"?hard=true", e.sam, nil)
	e.mustOK(204, "DELETE", "/entries/"+p1+"?hard=true", e.sam, nil)
	syncAll("after a new time lock and hard deletes")
	for _, c := range clients[1:3] { // sam's own keys still see his own time-locked entry
		if _, ok := c.copy[f2]; ok {
			t.Errorf("[§12.2][P4-4 3b] %s keeps F2 after it was time-locked", c.name)
		}
	}

	// A fresh client's full listing agrees with the long-running ones.
	for _, c := range clients {
		fresh := e.p4Client(c.name+"-fresh", c.tok)
		fresh.run(t, 1)
		fresh.mustMatchListing(t, "on a fresh full listing")
	}
}

// TestInvP4ChangesRevealNothingHidden: what others do out of the caller's
// sight leaves the caller's feed exactly as it would be if nothing happened.
func TestInvP4ChangesRevealNothingHidden(t *testing.T) {
	e := invPrivSetup(t)
	famTok := e.samFamilyToken()
	alex := e.p4Client("alex", e.alex)
	tokc := e.p4Client("sam-family-token", famTok)
	bob := e.p4Client("bob", e.bob)
	vis := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "visible"})
	_ = vis
	doomed := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "deleted before dave joined"})
	for _, c := range []*p4Sync{alex, tokc, bob} {
		c.run(t, 2)
	}

	var hidden []string
	locked := map[string]any{"at_utc": "2099-01-01T00:00:00Z"}
	p := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "HIDDEN private"})
	e.mustOK(200, "PATCH", "/entries/"+p, e.sam, map[string]any{"expected_revision": 1, "title": "HIDDEN private 2"})
	e.mustOK(204, "DELETE", "/entries/"+p+"?hard=true", e.sam, nil)
	hidden = append(hidden, p)
	l1 := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "HIDDEN capsule narrowed", "unlock": locked})
	e.mustOK(200, "PATCH", "/entries/"+l1, e.sam, map[string]any{"expected_revision": 1, "visibility": "private"})
	l2 := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "HIDDEN capsule hard-deleted", "unlock": locked})
	e.mustOK(204, "DELETE", "/entries/"+l2+"?hard=true", e.sam, nil)
	l3 := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "HIDDEN capsule soft-deleted", "unlock": locked})
	e.mustOK(204, "DELETE", "/entries/"+l3, e.sam, nil)
	tokenHidden := append([]string{}, hidden...)
	tokenHidden = append(tokenHidden, l1) // sam's own token may see his own capsules, but not once private
	hidden = append(hidden, l1, l2, l3)

	for _, c := range []*p4Sync{alex, bob} {
		items, more := c.page(t, 500)
		if len(items) != 0 || more {
			t.Errorf("[§12.2][rule 10] %s's feed after only hidden activity holds %v (more %v); want an empty page", c.name, items, more)
		}
	}
	tokc.run(t, 500)

	// The family-only token never hears of sam's private entries, even their removal.
	sp := e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "HIDDEN sam private for token"})
	e.mustOK(204, "DELETE", "/entries/"+sp+"?hard=true", e.sam, nil)
	hidden = append(hidden, sp)
	tokenHidden = append(tokenHidden, sp)
	if items, _ := tokc.page(t, 500); len(items) != 0 {
		t.Errorf("[§12.2][§9-1] a family-only key's feed shows %v after a private entry came and went", items)
	}

	// A soft delete of a visible entry reaches alex only as a marker.
	e.mustOK(204, "DELETE", "/entries/"+doomed, e.sam, nil)
	items, _ := alex.page(t, 500)
	if len(items) != 1 || items[0].id != doomed || !items[0].deleted {
		t.Errorf("[§12.2] alex after a visible soft delete: %v; want one deleted marker", items)
	}
	e.mustOK(204, "DELETE", "/entries/"+doomed+"?hard=true", e.sam, nil)

	// Dave joins after the deletion: his full listing never names it (the floor).
	dave := e.p4Client("dave", e.invite("dave", "contributor"))
	dave.run(t, 1)
	if strings.Contains(strings.Join(dave.bodies, "\n"), doomed) {
		t.Errorf("[§12.2][P4-4 3c] dave's first full listing names an entry deleted before he joined")
	}
	// Bob, who saw it, hears of the removal.
	bobItems := bob.run(t, 500)
	found := false
	for _, it := range bobItems {
		if it.id == doomed && (it.kind == "removed" || it.deleted) {
			found = true
		}
	}
	if !found {
		t.Errorf("[§12.2] bob saw %s but was never told it was deleted: %v", doomed, bobItems)
	}

	for _, c := range []*p4Sync{alex, tokc, bob, dave} {
		all := strings.Join(c.bodies, "\n")
		hid := hidden
		if c == tokc {
			hid = tokenHidden
		} else if strings.Contains(all, "HIDDEN") {
			t.Errorf("[§12.2][rule 10] %s's feed carries hidden text", c.name)
		}
		for _, id := range hid {
			if strings.Contains(all, id) {
				t.Errorf("[§12.2][rule 10] %s's feed names hidden entry %s", c.name, id)
			}
		}
	}
}

// TestInvP4ChangesCursors: opaque cursors, and every way one goes stale.
func TestInvP4ChangesCursors(t *testing.T) {
	e := invPrivSetup(t)
	e.newArchive(invPrivOtherSlug)
	e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "one"})
	alex := e.p4Client("alex", e.alex)
	alex.run(t, 500)
	cur := alex.cursor

	// Opaque: same length whatever the counter, different every time, never readable.
	for i := 0; i < 30; i++ {
		e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "busy"})
	}
	alex.page(t, 500)
	if len(alex.cursor) != len(cur) || alex.cursor == cur {
		t.Errorf("[§12.2][P4-4 1] cursors %q then %q: want the same length and a fresh value after hidden activity", cur, alex.cursor)
	}
	raw, err := base64.RawURLEncoding.DecodeString(cur)
	if err != nil {
		t.Fatalf("[§12.2] cursor is not base64url without padding: %v", err)
	}
	var epoch string
	_ = e.db.QueryRow(`SELECT value FROM server_meta WHERE key = 'sync_epoch'`).Scan(&epoch)
	if epoch == "" || strings.Contains(string(raw), epoch) || strings.Contains(cur, epoch) {
		t.Errorf("[§12.2][P4-4 1] the cursor carries the sync epoch in the clear (or no epoch was found)")
	}
	if len(raw) != 61 {
		t.Errorf("[§12.2] cursor is %d bytes; a sealed cursor is nonce + sealed fields + tag, 61 bytes", len(raw))
	}
	if code, _ := e.raw("GET", p4ChangesPath(cur, 0), e.alex, nil); code != 200 {
		t.Errorf("[§12.2] an older cursor of alex's own -> %d, want 200", code)
	}

	resync := func(what, slug, tok, cursor string) {
		t.Helper()
		code, body := e.rawIn(slug, "GET", p4ChangesPath(cursor, 0), tok, nil)
		if code != 410 || !invPrivExactError(body, "resync") {
			t.Errorf("[§12.2] %s -> %d %s, want 410 {\"error\":\"resync\"}", what, code, invPrivTrunc(body))
		}
	}
	resync("alex's cursor used by bob", "", e.bob, cur)
	resync("alex's cursor used by sam", "", e.sam, cur)
	_, samRes := e.js("GET", "/changes", e.sam, nil)
	samCur := samRes["next_cursor"].(string)
	resync("sam's family cursor on another archive", invPrivOtherSlug, e.sam, samCur)
	// Flip a character in the middle (the last one carries padding bits only).
	b := []byte(cur)
	mid := len(b) / 2
	if b[mid] == 'A' {
		b[mid] = 'B'
	} else {
		b[mid] = 'A'
	}
	resync("a tampered cursor", "", e.alex, string(b))

	// A key whose access is edited starts over (§11.9).
	code, res := doJSON(t, e.c, "POST", e.url+"/api/v1/auth/tokens", e.sam, map[string]any{"kind": "mcp", "label": "p4", "allowed_visibilities": []string{"family"}, "scopes": []string{"read"}})
	if code != 201 {
		t.Fatalf("mint: %d %v", code, res)
	}
	key, keyID := res["token"].(string), res["id"].(string)
	kc := e.p4Client("key", key)
	kc.run(t, 500)
	if code, res := doJSON(t, e.c, "PATCH", e.url+"/api/v1/auth/tokens/"+keyID, e.sam, map[string]any{"allowed_visibilities": []string{"family", "private"}}); code != 200 {
		t.Fatalf("edit key: %d %v", code, res)
	}
	resync("a key's cursor after its visibilities were edited", "", key, kc.cursor)

	// Malformed cursors and limits.
	for _, bad := range []string{"abc", "!!!!", strings.Repeat("A", 500), cur + "AA"} {
		code, body := e.raw("GET", "/changes?cursor="+url.QueryEscape(bad), e.alex, nil)
		if code != 400 || !invPrivExactError(body, "invalid cursor") {
			t.Errorf("[§12.2] cursor %q -> %d %s, want 400 invalid cursor", bad, code, invPrivTrunc(body))
		}
	}
	for _, lim := range []string{"0", "1001", "x", "1.5", "-1", ""} {
		q := "/changes?limit=" + lim
		code, body := e.raw("GET", q, e.alex, nil)
		if lim == "" {
			if code != 200 {
				t.Errorf("[§12.2] empty limit -> %d, want the default", code)
			}
			continue
		}
		if code != 400 || !invPrivExactError(body, "invalid limit") {
			t.Errorf("[§12.2] limit %q -> %d %s, want 400 invalid limit", lim, code, invPrivTrunc(body))
		}
	}

	// Access: a key without read is refused; an archive the caller isn't in looks missing.
	capKey := e.mint(map[string]any{"kind": "api", "label": "cap", "scopes": []string{"capture"}, "archive_ids": []string{e.archID}, "allowed_visibilities": []string{"family"}})
	if code, _ := e.raw("GET", "/changes", capKey, nil); code != 403 {
		t.Errorf("[§12.2] a capture-only key -> %d, want 403", code)
	}
	c1, b1 := e.rawIn(invPrivOtherSlug, "GET", "/changes", e.alex, nil)
	c2, b2 := e.rawIn("no-such-archive", "GET", "/changes", e.alex, nil)
	if c1 != c2 || b1 != b2 {
		t.Errorf("[rule 8] /changes on an archive alex isn't in -> %d %s; a missing archive -> %d %s", c1, b1, c2, b2)
	}

	// Pruned removals, a restored older database, and a rebuilt index all mean resync.
	if _, err := e.db.Exec(`UPDATE server_meta SET value = '999999' WHERE key = 'removals_pruned_seq'`); err != nil {
		t.Fatal(err)
	}
	resync("a cursor older than pruned removals", "", e.alex, alex.cursor)
	_, _ = e.db.Exec(`UPDATE server_meta SET value = '0' WHERE key = 'removals_pruned_seq'`)
	var seq int64
	_ = e.db.QueryRow(`SELECT CAST(value AS INTEGER) FROM server_meta WHERE key = 'change_seq'`).Scan(&seq)
	_, _ = e.db.Exec(`UPDATE server_meta SET value = ? WHERE key = 'change_seq'`, fmt.Sprint(seq-5))
	resync("a cursor past the counter (an older database copy restored)", "", e.alex, alex.cursor)
	_, _ = e.db.Exec(`UPDATE server_meta SET value = ? WHERE key = 'change_seq'`, fmt.Sprint(seq))
	if w := e.reindex(); len(w) > 0 && strings.HasPrefix(w[0], "reindex error") {
		t.Fatal(w)
	}
	resync("a cursor from before a reindex", "", e.alex, alex.cursor)
}

// TestInvP4ChangesUnlocking: a time-locked entry reaches others when it
// unlocks (a scheduler pass), never before; a deleted one never does.
func TestInvP4ChangesUnlocking(t *testing.T) {
	e := invPrivSetup(t)
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	now := t0
	e.srv.now = func() time.Time { return now }
	unlockAt := t0.Add(time.Hour).Format(time.RFC3339)
	e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "plain"})
	capsule := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "capsule", "unlock": map[string]any{"at_utc": unlockAt}})
	gone := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "gone capsule", "unlock": map[string]any{"at_utc": unlockAt}})
	e.mustOK(204, "DELETE", "/entries/"+gone, e.sam, nil)
	if err := e.srv.RunSchedulerOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	alex := e.p4Client("alex", e.alex)
	alex.run(t, 1)
	if _, ok := alex.copy[capsule]; ok {
		t.Fatalf("[§12.2] alex received the capsule before it unlocked")
	}
	now = t0.Add(2 * time.Hour)
	if items, _ := alex.page(t, 500); len(items) != 0 {
		t.Errorf("[§12.2] before a scheduler pass alex's feed holds %v", items)
	}
	if err := e.srv.RunSchedulerOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	alex.run(t, 500)
	if _, ok := alex.copy[capsule]; !ok {
		t.Errorf("[§12.2][P4-4 2] after unlocking and a scheduler pass alex's copy lacks the capsule")
	}
	alex.mustMatchListing(t, "after unlocking")
	if strings.Contains(strings.Join(alex.bodies, "\n"), gone) {
		t.Errorf("[§12.2] alex's feed names a capsule soft-deleted while still locked")
	}
	if items, _ := alex.page(t, 500); len(items) != 0 {
		t.Errorf("[§12.2] a second pass re-announces: %v", items)
	}
	if err := e.srv.RunSchedulerOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if items, _ := alex.page(t, 500); len(items) != 0 {
		t.Errorf("[§12.2] a later scheduler pass announces the capsule again: %v", items)
	}
}

// TestInvP4ChangesStartNow: `start=now` (SCHEMA §12.2, Starting from now)
// answers an empty page whose cursor follows on exactly like the end of a
// full listing: later changes arrive, earlier ones don't, hidden ones never.
func TestInvP4ChangesStartNow(t *testing.T) {
	e := invPrivSetup(t)
	before := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "before"})
	e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "HIDDEN before"})

	code, body := e.raw("GET", "/changes?start=now", e.alex, nil)
	if code != 200 {
		t.Fatalf("[§12.2] start=now -> %d %s", code, invPrivTrunc(body))
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if ch, _ := res["changed"].([]any); ch == nil || len(ch) != 0 {
		t.Errorf("[§12.2] start=now changed = %v, want []", res["changed"])
	}
	if rm, _ := res["removed"].([]any); rm == nil || len(rm) != 0 {
		t.Errorf("[§12.2] start=now removed = %v, want []", res["removed"])
	}
	if res["more"] != false || len(res) != 4 {
		t.Errorf("[§12.2] start=now answer %s, want exactly {changed, removed, next_cursor, more:false}", invPrivTrunc(body))
	}
	cur, _ := res["next_cursor"].(string)
	if raw, err := base64.RawURLEncoding.DecodeString(cur); err != nil || len(raw) != 61 {
		t.Fatalf("[§12.2] start=now cursor %q is not a sealed cursor", cur)
	}

	// The same as where a full listing ends: both clients see the same later items.
	full := e.p4Client("alex full", e.alex)
	full.run(t, 1)
	now := e.p4Client("alex now", e.alex)
	now.cursor = cur
	after := e.mustEntry(e.sam, map[string]any{"visibility": "family", "title": "after"})
	e.mustEntry(e.sam, map[string]any{"visibility": "private", "title": "HIDDEN after"})
	e.mustOK(204, "DELETE", "/entries/"+before+"?hard=true", e.sam, nil)
	got := now.run(t, 500)
	want := full.run(t, 500)
	describe := func(items []p4Item) string {
		var s []string
		for _, it := range items {
			s = append(s, fmt.Sprintf("%s:%s:%d", it.kind, it.id, it.pos))
		}
		return strings.Join(s, " ")
	}
	if describe(got) != describe(want) {
		t.Errorf("[§12.2] after start=now got %s; after a full listing %s", describe(got), describe(want))
	}
	if len(got) != 2 || got[0].id != after || got[1].kind != "removed" || got[1].id != before {
		t.Errorf("[§12.2] after start=now got %s, want the new entry then the removal of the old one", describe(got))
	}
	for _, b := range now.bodies {
		if strings.Contains(b, "HIDDEN") {
			t.Errorf("[rule 10] a start=now client saw a hidden entry: %s", invPrivTrunc(b))
		}
	}

	// Bad starts.
	for _, q := range []string{"start=later", "start=NOW", "start=", "start=now&cursor=" + url.QueryEscape(cur)} {
		code, body := e.raw("GET", "/changes?"+q, e.alex, nil)
		if code != 400 || !invPrivExactError(body, "invalid start") {
			t.Errorf("[§12.2] %s -> %d %s, want 400 invalid start", q, code, invPrivTrunc(body))
		}
	}
	if code, body := e.raw("GET", "/changes?start=now&limit=0", e.alex, nil); code != 400 || !invPrivExactError(body, "invalid limit") {
		t.Errorf("[§12.2] start=now&limit=0 -> %d %s, want 400 invalid limit", code, invPrivTrunc(body))
	}
}
