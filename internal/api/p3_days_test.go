package api

// Group by day (SCHEMA §11.11): the per-person setting on GET .../theme, the
// theme.json flag, and GET .../view/days, which groups exactly what
// view/entries lists by date_sort. Privacy sweeps for the route are in
// inv_priv_readpath_test.go.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func daysWorld(t *testing.T, e *invP3Env, id, date, headline string) {
	t.Helper()
	db, arch := e.r.db, e.r.archID
	if _, err := db.Exec(`INSERT OR IGNORE INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?,?,?,?)`, arch, date, "world/"+date[:4]+"/"+date+".json", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("seed world_day: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO world_items (id, archive_id, utc_date, adapter, topic, headline, source_name) VALUES (?,?,?,?,?,?,?)`, id, arch, date, "test", "news", headline, "src"); err != nil {
		t.Fatalf("seed world_item: %v", err)
	}
}

func daysGet(t *testing.T, e *invP3Env, tok, q string) map[string]any {
	t.Helper()
	code, body := viewGet(e, tok, "/view/days"+q)
	if code != 200 {
		t.Fatalf("[§11.11] view/days%s -> %d %s", q, code, body)
	}
	viewSchema(t, "ops/days/result", body)
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	return m
}

type daysGroup struct {
	date    string
	count   int
	entries []string
	world   []string
}

func daysGroups(m map[string]any) []daysGroup {
	var out []daysGroup
	for _, d := range invPrivList(m, "days") {
		dm := d.(map[string]any)
		g := daysGroup{date: dm["date"].(string), count: int(dm["count"].(float64))}
		for _, it := range invPrivList(dm, "entries") {
			g.entries = append(g.entries, it.(map[string]any)["id"].(string))
		}
		for _, it := range invPrivList(dm, "world") {
			g.world = append(g.world, it.(map[string]any)["id"].(string))
		}
		out = append(out, g)
	}
	return out
}

func daysDates(gs []daysGroup) string {
	var ds []string
	for _, g := range gs {
		ds = append(ds, fmt.Sprintf("%s:%d", g.date, g.count))
	}
	return strings.Join(ds, " ")
}

// daysAll pages through view/days with limit=1 and returns every group.
func daysAll(t *testing.T, e *invP3Env, tok, q string) []daysGroup {
	t.Helper()
	sep := "?"
	if q != "" {
		sep = q + "&"
	}
	var out []daysGroup
	cursor := ""
	for i := 0; i < 100; i++ {
		page := sep + "limit=1"
		if cursor != "" {
			page += "&cursor=" + cursor
		}
		m := daysGet(t, e, tok, page)
		gs := daysGroups(m)
		if len(gs) > 1 {
			t.Fatalf("[§11.11] limit=1 gave %d days", len(gs))
		}
		out = append(out, gs...)
		next, _ := m["next_cursor"].(string)
		if next == "" {
			return out
		}
		cursor = next
	}
	t.Fatalf("[§11.11] paging did not end")
	return nil
}

func TestViewDaysGroupsWhatViewEntriesLists(t *testing.T) {
	e := invP3Setup(t, false)
	sam := e.r.tok
	arthur := viewEntity(e, sam, "Arthur", "archive")
	// 1969-07-20: three of sam's family entries, one private, one of alex's
	// private ones. 1969-07-21: only alex's private entry. 1970-01-01: one
	// family entry with a photo. 0950-06-01: a very old one.
	// Photos (made first, so they are past the preview): sam's family one
	// and alex's private one, both with thumbnails.
	famPhoto := viewEntry(e, sam, "1969-07-20", "family", "wedding photo", map[string]any{"type": "photo", "media": []any{invPrivPhotoMedia(invPrivNewUUID(), strings.Repeat("d", 64))}})
	alexPhoto := viewEntry(e, e.alex, "1969-07-20", "private", "alex photo", map[string]any{"type": "photo", "media": []any{invPrivPhotoMedia(invPrivNewUUID(), strings.Repeat("e", 64))}})
	thumbOf := func(entryID string) string {
		t.Helper()
		var mid string
		if err := e.r.db.QueryRow(`SELECT id FROM media_assets WHERE entry_id = ?`, entryID).Scan(&mid); err != nil {
			t.Fatalf("media of %s: %v", entryID, err)
		}
		if _, err := e.r.db.Exec(`UPDATE media_assets SET thumb_400_relpath = 'thumb.webp' WHERE id = ?`, mid); err != nil {
			t.Fatal(err)
		}
		return mid
	}
	famPhotoMedia, alexPhotoMedia := thumbOf(famPhoto), thumbOf(alexPhoto)
	w1 := viewEntry(e, sam, "1969-07-20", "family", "wedding one", map[string]any{"entity_ids": []string{arthur}})
	w2 := viewEntry(e, sam, "1969-07-20", "family", "wedding two quokka", nil)
	w3 := viewEntry(e, sam, "1969-07-20", "family", "wedding three", nil)
	w4 := viewEntry(e, sam, "1969-07-20", "private", "wedding private", nil)
	alexPriv := viewEntry(e, e.alex, "1969-07-20", "private", "ALEX-HIDDEN", nil)
	alexOnly := viewEntry(e, e.alex, "1969-07-21", "private", "ALEX-ONLY-DAY", nil)
	photo := viewEntry(e, sam, "1970-01-01", "family", "a photo", map[string]any{"type": "photo", "media": []any{invPrivPhotoMedia(invPrivNewUUID(), strings.Repeat("c", 64))}})
	old := viewEntry(e, sam, "0950-06-01", "family", "old", nil)
	daysWorld(t, e, "days-wi-0720", "1969-07-20", "Eagle has landed")
	daysWorld(t, e, "days-wi-0721", "1969-07-21", "ALEX-ONLY-WORLD")
	_ = alexOnly

	// Sam: newest day first, counts of what he can see, preview of 3.
	all := daysGroups(daysGet(t, e, sam, ""))
	if got := daysDates(all); got != "1970-01-01:1 1969-07-20:5 0950-06-01:1" {
		t.Fatalf("[§11.11] sam's days = %s", got)
	}
	wedding := all[1]
	listed := viewIDs(viewMust(e, sam, "/view/entries?from=1969-07-20&to=1969-07-20"))
	if len(listed) != 5 || strings.Join(wedding.entries, ",") != strings.Join(listed[:3], ",") {
		t.Errorf("[§11.11] wedding preview %v, want the first 3 of %v", wedding.entries, listed)
	}
	if strings.Join(wedding.world, ",") != "days-wi-0720" || len(all[0].world) != 0 {
		t.Errorf("[§11.11] world: wedding %v, 1970 %v", wedding.world, all[0].world)
	}
	if !strings.Contains(strings.Join(listed, ","), w1) || !strings.Contains(strings.Join(listed, ","), w2) || !strings.Contains(strings.Join(listed, ","), w3) || !strings.Contains(strings.Join(listed, ","), w4) {
		t.Errorf("[§11.11] test setup: wedding entries %v", listed)
	}
	if all[0].entries[0] != photo || all[2].entries[0] != old {
		t.Errorf("[§11.11] single-entry days: %v %v", all[0].entries, all[2].entries)
	}

	// Alex: sam's private entry is neither shown nor counted; alex's own are.
	ax := daysGroups(daysGet(t, e, e.alex, "?preview=50"))
	if got := daysDates(ax); got != "1970-01-01:1 1969-07-21:1 1969-07-20:6 0950-06-01:1" {
		t.Errorf("[§11.11] alex's days = %s", got)
	}
	// Rita (reader) can't see either private entry: the 07-21 day, its world
	// and its count are not there at all.
	code, body := viewGet(e, e.rita, "/view/days?preview=50")
	if code != 200 {
		t.Fatalf("rita view/days -> %d", code)
	}
	for _, hidden := range []string{alexPriv, alexOnly, w4, "ALEX-ONLY-WORLD", "days-wi-0721", `"1969-07-21"`, "ALEX-HIDDEN"} {
		if strings.Contains(string(body), hidden) {
			t.Errorf("[§11.11] rita's view/days reveals %s: %s", hidden, invPrivTrunc(string(body)))
		}
	}
	var rm map[string]any
	_ = json.Unmarshal(body, &rm)
	if got := daysDates(daysGroups(rm)); got != "1970-01-01:1 1969-07-20:4 0950-06-01:1" {
		t.Errorf("[§11.11] rita's days = %s", got)
	}

	// Photos come from the whole day, not just the preview, and only visible ones.
	photosOf := func(tok string) string {
		t.Helper()
		var ids []string
		for _, d := range invPrivList(daysGet(t, e, tok, "?preview=1"), "days") {
			dm := d.(map[string]any)
			for _, ph := range invPrivList(dm, "photos") {
				pm := ph.(map[string]any)
				ids = append(ids, dm["date"].(string)+"/"+pm["entry_id"].(string)+"/"+pm["media_id"].(string))
			}
		}
		return strings.Join(ids, ",")
	}
	famWant := "1969-07-20/" + famPhoto + "/" + famPhotoMedia
	alexWant := "1969-07-20/" + alexPhoto + "/" + alexPhotoMedia
	if got := photosOf(sam); got != famWant {
		t.Errorf("[§11.11] sam's photos = %s, want %s", got, famWant)
	}
	if got := photosOf(e.alex); got != alexWant+","+famWant {
		t.Errorf("[§11.11] alex's photos = %s, want %s", got, alexWant+","+famWant)
	}
	if got := photosOf(e.rita); got != famWant {
		t.Errorf("[§11.11] rita's photos = %s, want only %s", got, famWant)
	}
	if code, body := viewGet(e, e.rita, "/view/days?preview=0"); code != 200 || strings.Contains(string(body), alexPhotoMedia) {
		t.Errorf("[§11.11] rita's days reveal alex's private photo")
	}

	// Every filter: each day's count is what view/entries lists for that day
	// with the same filters, and the days are exactly the days view/entries covers.
	filters := []string{"", "?scope=mine", "?scope=family", "?q=quokka", "?q=wedding", "?people=" + arthur, "?types=photo",
		"?owners=alex", "?owners=sam", "?from=1969-01-01&to=1969-12-31", "?order=oldest", "?types=text&scope=family"}
	checked := 0
	for _, tok := range []string{sam, e.alex, e.rita} {
		for _, q := range filters {
			gs := daysAll(t, e, tok, q)
			sep := "?"
			if q != "" {
				sep = q + "&"
			}
			entries := viewMust(e, tok, "/view/entries"+sep+"limit=200")
			perDay := map[string]int{}
			var order []string
			for _, it := range invPrivList(entries, "entries") {
				d := it.(map[string]any)["date"].(map[string]any)["sort"].(string)
				if perDay[d] == 0 {
					order = append(order, d)
				}
				perDay[d]++
			}
			var got []string
			for _, g := range gs {
				got = append(got, g.date)
				if g.count != perDay[g.date] {
					t.Errorf("[§11.11] view/days%s %s count %d, view/entries lists %d", q, g.date, g.count, perDay[g.date])
				}
				dq, _ := url.ParseQuery(strings.TrimPrefix(q, "?"))
				dq.Set("from", g.date)
				dq.Set("to", g.date)
				dayList := viewIDs(viewMust(e, tok, "/view/entries?"+dq.Encode()))
				n := min(3, len(dayList))
				if strings.Join(g.entries, ",") != strings.Join(dayList[:n], ",") {
					t.Errorf("[§11.11] view/days%s %s preview %v, want %v", q, g.date, g.entries, dayList[:n])
				}
				checked++
			}
			if strings.Join(got, ",") != strings.Join(order, ",") {
				t.Errorf("[§11.11] view/days%s days %v, view/entries covers %v", q, got, order)
			}
		}
	}
	if checked < 40 {
		t.Fatalf("[§11.11] only %d day groups checked; the fixture is too thin", checked)
	}

	// preview=0 lists days with counts and no entries; order=oldest reverses.
	z := daysGroups(daysGet(t, e, sam, "?preview=0&order=oldest"))
	if got := daysDates(z); got != "0950-06-01:1 1969-07-20:5 1970-01-01:1" {
		t.Errorf("[§11.11] oldest = %s", got)
	}
	for _, g := range z {
		if len(g.entries) != 0 {
			t.Errorf("[§11.11] preview=0 gave entries on %s", g.date)
		}
	}
	// A cursor continues in the order it was made with.
	m := daysGet(t, e, sam, "?limit=2")
	if len(daysGroups(m)) != 2 || m["next_cursor"] == nil {
		t.Fatalf("[§11.11] limit=2 page: %v", m)
	}
	rest := daysGroups(daysGet(t, e, sam, "?cursor="+m["next_cursor"].(string)))
	if daysDates(rest) != "0950-06-01:1" {
		t.Errorf("[§11.11] page 2 = %s", daysDates(rest))
	}
	if last := daysGet(t, e, sam, "?limit=50"); last["next_cursor"] != nil {
		t.Errorf("[§11.11] last page next_cursor = %v, want null", last["next_cursor"])
	}

	// Bad arguments.
	entryCursor, _ := viewMust(e, sam, "/view/entries?limit=1")["next_cursor"].(string)
	if entryCursor == "" {
		t.Fatal("test setup: no entries cursor")
	}
	bad := map[string]string{
		"scope=everyone": "invalid filter", "types=painting": "invalid filter", "from=1969-13-01": "invalid filter",
		"order=sideways": "invalid filter", "people=" + strings.Repeat("x,", 51): "invalid filter",
		"limit=0": "invalid limit", "limit=51": "invalid limit", "limit=x": "invalid limit",
		"preview=-1": "invalid limit", "preview=51": "invalid limit", "preview=two": "invalid limit",
		"cursor=" + entryCursor: "invalid cursor", "cursor=!!!": "invalid cursor",
		"cursor=" + base64.RawURLEncoding.EncodeToString([]byte("day|1969-13-40")): "invalid cursor",
		"cursor=" + base64.RawURLEncoding.EncodeToString([]byte("1969-07-20")):     "invalid cursor",
	}
	for q, want := range bad {
		code, body := viewGet(e, sam, "/view/days?"+q)
		if code != 400 || !strings.Contains(string(body), want) {
			t.Errorf("[§11.11] view/days?%s -> %d %s, want 400 %s", q, code, body, want)
		}
	}
	if code, _ := viewGet(e, e.carol, "/view/days"); code != 404 {
		t.Errorf("[§11.11] view/days for a non-member -> %d, want 404", code)
	}
}

func TestThemeGroupByDaySetting(t *testing.T) {
	e := invP2UpSetup(t)
	theme := func(tok string) map[string]any {
		t.Helper()
		return invP3JSON(t, "[days]", "theme", e.get(tok, "/api/v1/archives/family/theme"))
	}
	pages := func(m map[string]any) string {
		t.Helper()
		p, ok := m["group_by_day_pages"].(map[string]any)
		if !ok {
			t.Fatalf("[§11.11] theme answer has no group_by_day_pages: %v", m)
		}
		return fmt.Sprintf("theme=%v wall=%v", p["theme"], p["wall"])
	}

	// Off by default; plain doesn't honour it, the built-in wall does.
	m := theme(e.r.tok)
	if m["group_by_day"] != false {
		t.Errorf("[§11.11] group_by_day with no setting = %v, want false", m["group_by_day"])
	}
	if got := pages(m); got != "theme=false wall=true" {
		t.Errorf("[§11.11] plain pages = %s", got)
	}
	for _, c := range []struct {
		set  any
		want bool
	}{{true, true}, {false, false}, {"true", false}, {1, false}, {nil, false}, {true, true}} {
		setPrefs(t, e, e.r.tok, map[string]any{"group_by_day": c.set})
		if got := theme(e.r.tok)["group_by_day"]; got != c.want {
			t.Errorf("[§11.11] setting %v -> %v, want %v", c.set, got, c.want)
		}
	}
	// Each person's own, and the other keys stay.
	if got := theme(e.alex)["group_by_day"]; got != false {
		t.Errorf("[§11.11] alex sees sam's setting: %v", got)
	}
	setPrefs(t, e, e.r.tok, map[string]any{"view": "wall", "mode": "dark"})
	m = theme(e.r.tok)
	if m["group_by_day"] != true || m["view"] != "wall" || m["mode_pref"] != "dark" {
		t.Errorf("[§11.11] after other keys: group_by_day %v view %v mode %v", m["group_by_day"], m["view"], m["mode_pref"])
	}

	// The built-in wall chosen as the theme honours it on both pages.
	setPrefs(t, e, e.r.tok, map[string]any{"theme": "wall"})
	if got := pages(theme(e.r.tok)); got != "theme=true wall=true" {
		t.Errorf("[§11.11] built-in wall as theme: %s", got)
	}

	// A personal theme: the flag covers its page and its own wall.
	upload := func(id, flag string, ownWall bool) {
		t.Helper()
		files := invP3ThemeFiles(id, nil)
		extra := ""
		if flag != "" {
			extra += `,"group_by_day":` + flag
		}
		if ownWall {
			extra += `,"wall":"wall.html"`
			files["wall.html"] = "<p>wall</p>"
		}
		files["theme.json"] = strings.Replace(files["theme.json"], `"entry":"index.html"`, `"entry":"index.html"`+extra, 1)
		if res := e.uploadTheme(e.r.tok, id, invP3Zip(t, files)); res.code != 200 {
			t.Fatalf("upload %s: %s", id, res)
		}
		setPrefs(t, e, e.r.tok, map[string]any{"theme": id})
	}
	for _, c := range []struct {
		flag    string
		ownWall bool
		want    string
	}{
		{"true", true, "theme=true wall=true"},
		{"true", false, "theme=true wall=true"},
		{"false", true, "theme=false wall=false"},
		{"", true, "theme=false wall=false"},
		{"", false, "theme=false wall=true"},
		{"false", false, "theme=false wall=true"},
	} {
		upload("daysy", c.flag, c.ownWall)
		if got := pages(theme(e.r.tok)); got != c.want {
			t.Errorf("[§11.11] flag %q own wall %v: %s, want %s", c.flag, c.ownWall, got, c.want)
		}
	}

	// A family theme reads its theme.json from disk.
	for _, c := range []struct{ man, want string }{
		{`{"id":"club","name":"Club","version":"1","api":1,"entry":"index.html","group_by_day":true}`, "theme=true wall=true"},
		{`{"id":"club","name":"Club","version":"1","api":1,"entry":"index.html","wall":"index.html","group_by_day":true}`, "theme=true wall=true"},
		{`{"id":"club","name":"Club","version":"1","api":1,"entry":"index.html","wall":"index.html"}`, "theme=false wall=false"},
		{`{"id":"club","name":"Club","version":"1","api":1,"entry":"index.html","group_by_day":"yes"}`, "theme=false wall=true"},
	} {
		dir := filepath.Join(e.r.srv.cfg.ThemesDir(), "archive", e.r.archID, "club")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"theme.json": c.man, "index.html": "<p>club</p>"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		setPrefs(t, e, e.r.tok, map[string]any{"theme": "club"})
		m := theme(e.r.tok)
		if m["id"] != "club" {
			t.Fatalf("family theme not chosen: %v", m["id"])
		}
		if got := pages(m); got != c.want {
			t.Errorf("[§11.11] family theme %s: %s, want %s", c.man, got, c.want)
		}
	}

	// Upload validation: only true or false.
	for _, bad := range []string{`"true"`, `1`, `"yes"`, `{}`, `[]`} {
		files := invP3ThemeFiles("baddays", nil)
		files["theme.json"] = strings.Replace(files["theme.json"], `"entry":"index.html"`, `"entry":"index.html","group_by_day":`+bad, 1)
		res := e.uploadTheme(e.r.tok, "baddays", invP3Zip(t, files))
		if res.code != 400 || !strings.Contains(string(res.body), "invalid theme") {
			t.Errorf("[§11.11] group_by_day %s -> %s, want 400 invalid theme", bad, res)
		}
	}
}
