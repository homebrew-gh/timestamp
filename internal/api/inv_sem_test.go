package api

// Search by meaning (SCHEMA §11.10, INVARIANTS rule 29). A fake embeddings
// service stands in for nomic-embed-text: words from a small table of
// concepts ("farm", "barn", "hay" ...) share one dimension, so "farm" is near
// "barn" in meaning although no word matches (other words add only a little
// noise, so entries about one concept score close together). Every text the server sends is
// recorded, so a test can prove what never left the server.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

const invSemTag = "[RULE-29]"

type invSemSeams interface {
	SetEmbedding(rawURL, model string)
	SyncEmbeddings(ctx context.Context) error
}

var invSemConcepts = map[string]int{
	"farm": 0, "farms": 0, "farming": 0, "barn": 0, "hay": 0, "tractor": 0, "cows": 0, "harvest": 0,
	"dentist": 1, "teeth": 1, "tooth": 1, "cavity": 1,
	"beach": 2, "ocean": 2, "waves": 2, "sand": 2, "sea": 2,
}

const invSemDim = 64

// invSemVector is the fake model: concept words count 1 in their concept's
// dimension, every other word 0.05 in a hashed dimension.
func invSemVector(text string) []float64 {
	v := make([]float64, invSemDim)
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:!?\"'")
		if c, ok := invSemConcepts[w]; ok {
			v[c]++
			continue
		}
		h := fnv.New32a()
		_, _ = h.Write([]byte(w))
		v[3+int(h.Sum32()%(invSemDim-3))] += 0.05
	}
	return v
}

type invSemFake struct {
	mu     sync.Mutex
	ts     *httptest.Server
	inputs []string
	models []string
	fail   bool
}

func invSemNewFake(t *testing.T) *invSemFake {
	t.Helper()
	f := &invSemFake{}
	f.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/embeddings" {
			http.Error(w, "not found", 404)
			return
		}
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &req); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		f.mu.Lock()
		f.inputs = append(f.inputs, req.Input...)
		f.models = append(f.models, req.Model)
		fail := f.fail
		f.mu.Unlock()
		if fail {
			http.Error(w, "secret upstream detail", 500)
			return
		}
		data := []map[string]any{}
		for i, in := range req.Input {
			data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": invSemVector(in)})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "model": req.Model})
	}))
	t.Cleanup(f.ts.Close)
	return f
}

func (f *invSemFake) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.inputs...)
}

func (f *invSemFake) reset() {
	f.mu.Lock()
	f.inputs = nil
	f.mu.Unlock()
}

func (f *invSemFake) setFail(b bool) {
	f.mu.Lock()
	f.fail = b
	f.mu.Unlock()
}

type invSemEnv struct {
	*invP2UpEnv
	fake  *invSemFake
	seams invSemSeams
}

// invSemSetup boots the upload rig (sam owns family; alex contributor, rita
// reader, carol outsider) with search by meaning pointed at the fake.
func invSemSetup(t *testing.T, withService bool) *invSemEnv {
	t.Helper()
	e := &invSemEnv{invP2UpEnv: invP2UpSetup(t)}
	seams, ok := any(e.r.srv).(invSemSeams)
	if !ok {
		t.Fatalf("%s Server lacks test seams SetEmbedding(url, model) and SyncEmbeddings(ctx) (SCHEMA §11.10)", invSemTag)
	}
	e.seams = seams
	if withService {
		e.fake = invSemNewFake(t)
		e.r.srv.AllowOutboundHostForTest("127.0.0.1")
		seams.SetEmbedding(e.fake.ts.URL, "nomic-embed-text")
	}
	return e
}

func (e *invSemEnv) sync() {
	e.t.Helper()
	if err := e.seams.SyncEmbeddings(context.Background()); err != nil {
		e.t.Fatalf("%s SyncEmbeddings: %v", invSemTag, err)
	}
}

func (e *invSemEnv) create(tok, vis, title, body string) string {
	e.t.Helper()
	code, res := e.r.doAs(tok, "POST", "/entries", invStoreEntry(map[string]any{"visibility": vis, "title": title, "body": body}))
	if code != 201 {
		e.t.Fatalf("setup: create %q -> %d %v", title, code, res)
	}
	return res["id"].(string)
}

type invSemResult struct {
	code   int
	ids    []string
	search map[string]any
	next   string
	raw    map[string]any
}

func (e *invSemEnv) search(tok, query string) invSemResult {
	e.t.Helper()
	code, res := e.r.doAs(tok, "GET", "/entries?"+query, nil)
	out := invSemResult{code: code, raw: res}
	list, _ := res["entries"].([]any)
	for _, it := range list {
		m, _ := it.(map[string]any)
		id, _ := m["id"].(string)
		out.ids = append(out.ids, id)
	}
	out.search, _ = res["search"].(map[string]any)
	out.next, _ = res["next_cursor"].(string)
	return out
}

func invSemQ(params ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(params); i += 2 {
		v.Set(params[i], params[i+1])
	}
	return v.Encode()
}

func (e *invSemEnv) cacheDB() *sql.DB {
	e.t.Helper()
	p := filepath.Join(e.r.absData, "index", "embeddings.db")
	if _, err := os.Stat(p); err != nil {
		e.t.Fatalf("%s vector cache %s: %v", invSemTag, p, err)
	}
	d, err := sql.Open("sqlite", p)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = d.Close() })
	return d
}

func invSemCount(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("cache query %q: %v", q, err)
	}
	return n
}

// TestInvSemFindsByMeaning: "farm" finds the barn entry by meaning although
// no word matches; the unrelated entry stays out; full-text alone can't find
// it; and ranked results page with their own cursor.
func TestInvSemFindsByMeaning(t *testing.T) {
	e := invSemSetup(t, true)
	barn := e.create(e.r.tok, "family", "Saturday", "Helping Grandpa in the barn with the hay all afternoon")
	dentist := e.create(e.r.tok, "family", "Checkup", "Dentist appointment, no cavity this time")
	e.sync()
	if len(e.fake.sent()) == 0 {
		t.Fatalf("%s the sync sent nothing to the embedding service", invSemTag)
	}
	for _, s := range e.fake.sent() {
		if !strings.HasPrefix(s, "search_document: ") {
			t.Errorf("%s passage sent without the nomic document prefix: %q", invSemTag, s)
		}
	}

	res := e.search(e.r.tok, invSemQ("q", "farm", "match", "meaning"))
	if res.code != 200 || len(res.ids) == 0 || res.ids[0] != barn {
		t.Fatalf("%s q=farm match=meaning -> %d %v, want the barn entry first", invSemTag, res.code, res.ids)
	}
	if slices.Contains(res.ids, dentist) {
		t.Errorf("%s q=farm match=meaning returned the unrelated dentist entry (below the floor)", invSemTag)
	}
	if res.search["match"] != "meaning" || res.search["meaning"] != "on" {
		t.Errorf("%s search = %v, want match=meaning meaning=on", invSemTag, res.search)
	}

	def := e.search(e.r.tok, invSemQ("q", "farm"))
	if def.code != 200 || !slices.Contains(def.ids, barn) || def.search["match"] != "both" {
		t.Errorf("%s default q=farm -> %d %v search=%v, want the barn entry with match=both", invSemTag, def.code, def.ids, def.search)
	}
	words := e.search(e.r.tok, invSemQ("q", "farm", "match", "words"))
	if words.code != 200 || slices.Contains(words.ids, barn) {
		t.Errorf("%s q=farm match=words -> %d %v, want no barn entry (no word matches)", invSemTag, words.code, words.ids)
	}
	if words.search["match"] != "words" {
		t.Errorf("%s match=words search = %v", invSemTag, words.search)
	}

	// An exact word still ranks first in the blend.
	exact := e.search(e.r.tok, invSemQ("q", "dentist"))
	if len(exact.ids) == 0 || exact.ids[0] != dentist {
		t.Errorf("%s q=dentist -> %v, want the dentist entry first", invSemTag, exact.ids)
	}

	// Ranked paging: three farm entries, limit 2.
	e.create(e.r.tok, "family", "Tractor", "The old tractor finally started")
	e.create(e.r.tok, "family", "Harvest", "Harvest supper with the cows lowing")
	e.sync()
	p1 := e.search(e.r.tok, invSemQ("q", "farm", "match", "meaning", "limit", "2"))
	if p1.code != 200 || len(p1.ids) != 2 || p1.next == "" {
		t.Fatalf("%s ranked page 1 -> %d %v next=%q, want 2 entries and a cursor", invSemTag, p1.code, p1.ids, p1.next)
	}
	p2 := e.search(e.r.tok, invSemQ("q", "farm", "match", "meaning", "limit", "2", "cursor", p1.next))
	if p2.code != 200 || len(p2.ids) != 1 || slices.Contains(p1.ids, p2.ids[0]) {
		t.Fatalf("%s ranked page 2 -> %d %v, want the one remaining entry", invSemTag, p2.code, p2.ids)
	}
	if p2.next != "" {
		t.Errorf("%s last ranked page has next_cursor %q", invSemTag, p2.next)
	}
	// A ranked cursor on a date list (and the reverse) is refused.
	if r := e.search(e.r.tok, invSemQ("q", "farm", "match", "words", "cursor", p1.next)); r.code != 400 {
		t.Errorf("%s ranked cursor on a date list -> %d, want 400", invSemTag, r.code)
	}
	dp := e.search(e.r.tok, invSemQ("limit", "1"))
	if dp.next == "" {
		t.Fatalf("setup: date list gave no cursor")
	}
	if r := e.search(e.r.tok, invSemQ("q", "farm", "match", "meaning", "cursor", dp.next)); r.code != 400 {
		t.Errorf("%s date cursor on a ranked list -> %d, want 400", invSemTag, r.code)
	}
	// sort=date orders the same ranked set by date.
	byDate := e.search(e.r.tok, invSemQ("q", "farm", "match", "meaning", "sort", "date"))
	if len(byDate.ids) != 3 {
		t.Errorf("%s sort=date -> %v, want the 3 farm entries", invSemTag, byDate.ids)
	}
	for _, bad := range []string{invSemQ("q", "farm", "match", "vibes"), invSemQ("q", "farm", "sort", "random")} {
		if r := e.search(e.r.tok, bad); r.code != 400 {
			t.Errorf("%s %s -> %d, want 400", invSemTag, bad, r.code)
		}
	}
}

// TestInvSemSearchNeverRanksHidden: someone else's private entry, however
// close in meaning, never shows up for anyone who can't list it, through any
// match mode, sort or agent key.
func TestInvSemSearchNeverRanksHidden(t *testing.T) {
	e := invSemSetup(t, true)
	private := e.create(e.r.tok, "private", "Sam alone", "Thinking about selling the farm and the barn")
	family := e.create(e.alex, "family", "Hay day", "We stacked hay in the barn")
	e.sync()

	// The owner finds their own private entry.
	if res := e.search(e.r.tok, invSemQ("q", "farm", "match", "meaning")); !slices.Contains(res.ids, private) {
		t.Fatalf("%s the owner can't find their own private entry by meaning: %v (guard: the feature must work)", invSemTag, res.ids)
	}
	checked := 0
	for _, who := range []struct{ name, tok string }{{"alex", e.alex}, {"rita", e.rita}} {
		for _, q := range []string{
			invSemQ("q", "farm", "match", "meaning"),
			invSemQ("q", "farm", "match", "both"),
			invSemQ("q", "farm", "match", "meaning", "sort", "date"),
			invSemQ("q", "selling the farm", "match", "both", "scope", "all"),
			invSemQ("q", "farm", "match", "meaning", "scope", "mine"),
		} {
			res := e.search(who.tok, q)
			if res.code != 200 {
				t.Fatalf("%s %s %s -> %d", invSemTag, who.name, q, res.code)
			}
			if slices.Contains(res.ids, private) {
				t.Errorf("%s %s found sam's private entry with %s", invSemTag, who.name, q)
			}
			checked++
		}
	}
	if res := e.search(e.rita, invSemQ("q", "farm", "match", "meaning")); !slices.Contains(res.ids, family) {
		t.Errorf("%s rita can't find the family barn entry: %v (guard)", invSemTag, res.ids)
	}
	// Carol is not in the family archive at all.
	if res := e.search(e.carol, invSemQ("q", "farm", "match", "meaning")); res.code == 200 && len(res.ids) > 0 {
		t.Errorf("%s carol, an outsider, got family results: %v", invSemTag, res.ids)
	}
	// Sam's own agent key limited to family never sees his private entry.
	_, key := e.mintKey(e.r.tok, map[string]any{"kind": "api", "label": "agent", "scopes": []string{"read"},
		"archive_ids": []string{e.r.archID}, "allowed_visibilities": []string{"family"}})
	res := e.search(key, invSemQ("q", "farm", "match", "meaning"))
	if res.code != 200 || slices.Contains(res.ids, private) || !slices.Contains(res.ids, family) {
		t.Errorf("%s family-only key -> %d %v, want the family entry and never the private one", invSemTag, res.code, res.ids)
	}
	if checked < 10 {
		t.Fatalf("%s sweep checked only %d searches", invSemTag, checked)
	}
}

// TestInvSemRelatedHiddenEqualsMissing: related entries answer for a hidden
// entry exactly as for a missing one, and never name a hidden entry.
func TestInvSemRelatedHiddenEqualsMissing(t *testing.T) {
	e := invSemSetup(t, true)
	private := e.create(e.r.tok, "private", "Sam alone", "Thinking about selling the farm and the barn")
	fam1 := e.create(e.alex, "family", "Hay day", "We stacked hay in the barn")
	fam2 := e.create(e.alex, "family", "Tractor", "The tractor on the farm finally started")
	beach := e.create(e.alex, "family", "Beach", "Waves and sand at the ocean")
	e.sync()

	code, res := e.r.doAs(e.r.tok, "GET", "/entries/"+fam1+"/related", nil)
	ids := invSemIDs(res)
	if code != 200 || !slices.Contains(ids, fam2) || !slices.Contains(ids, private) {
		t.Fatalf("%s sam related(fam1) -> %d %v, want the tractor and his own private entry (guard)", invSemTag, code, ids)
	}
	if slices.Contains(ids, fam1) || slices.Contains(ids, beach) {
		t.Errorf("%s related(fam1) lists itself or the unrelated beach entry: %v", invSemTag, ids)
	}
	code, res = e.r.doAs(e.rita, "GET", "/entries/"+fam1+"/related", nil)
	if ids := invSemIDs(res); code != 200 || slices.Contains(ids, private) || !slices.Contains(ids, fam2) {
		t.Errorf("%s rita related(fam1) -> %d %v, want the tractor and never sam's private entry", invSemTag, code, ids)
	}

	hiddenCode, hiddenBody := invSemRaw(t, e, e.rita, "/entries/"+private+"/related")
	missingCode, missingBody := invSemRaw(t, e, e.rita, "/entries/01900000-0000-7000-8000-000000000000/related")
	if hiddenCode != 404 || hiddenCode != missingCode || hiddenBody != missingBody {
		t.Errorf("%s related on a hidden entry -> %d %q, on a missing one -> %d %q; want identical 404s", invSemTag, hiddenCode, hiddenBody, missingCode, missingBody)
	}
	for _, bad := range []string{"0", "51", "x"} {
		if c, _ := e.r.doAs(e.r.tok, "GET", "/entries/"+fam1+"/related?limit="+bad, nil); c != 400 {
			t.Errorf("%s related limit=%s -> %d, want 400", invSemTag, bad, c)
		}
	}
}

func invSemIDs(res map[string]any) []string {
	var ids []string
	list, _ := res["entries"].([]any)
	for _, it := range list {
		m, _ := it.(map[string]any)
		if id, _ := m["id"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func invSemRaw(t *testing.T, e *invSemEnv, tok, path string) (int, string) {
	t.Helper()
	res := e.send("GET", "/api/v1/archives/family"+path, tok, nil, nil)
	return res.code, string(res.body)
}

// TestInvSemOnlyEligibleTextIsSent: deleted, encrypted, fail-closed and draft
// text never reaches the embedding service.
func TestInvSemOnlyEligibleTextIsSent(t *testing.T) {
	e := invSemSetup(t, true)
	e.create(e.r.tok, "family", "Visible", "marker-visible-zz")
	del := e.create(e.r.tok, "family", "Deleted", "marker-deleted-zz")
	if code, res := e.r.do("DELETE", "/entries/"+del, nil); code >= 300 {
		t.Fatalf("setup: delete -> %d %v", code, res)
	}
	enc := e.create(e.r.tok, "private", "Encrypted", "marker-encrypted-zz")
	encDir := e.r.entryDir(enc)
	invStoreEditJSON(t, filepath.Join(encDir, "entry.json"), func(m map[string]any) {
		invP2JobEncrypt(t, encDir)(m)
		delete(m, "body")
		delete(m, "title")
	})
	ro := e.create(e.r.tok, "family", "Newer", "marker-readonly-zz")
	invStoreEditJSON(t, filepath.Join(e.r.entryDir(ro), "entry.json"), func(m map[string]any) { m["schema_version"] = 2 })
	e.r.restart()
	e.seams = any(e.r.srv).(invSemSeams)
	e.r.srv.AllowOutboundHostForTest("127.0.0.1")
	e.seams.SetEmbedding(e.fake.ts.URL, "nomic-embed-text")
	if n := e.r.count(`SELECT COUNT(*) FROM entries WHERE id=? AND read_only=1`, ro); n != 1 {
		t.Fatalf("[SETUP, not the feature] the schema v2 entry is not read-only after restart")
	}
	if code, res := e.r.do("POST", "/drafts", map[string]any{"record_type": "entry", "content": invStoreEntry(map[string]any{"visibility": "private", "title": "WIP", "body": "marker-draft-zz"})}); code != 201 {
		t.Fatalf("setup: draft -> %d %v", code, res)
	}
	e.sync()
	all := strings.Join(e.fake.sent(), "\n")
	if !strings.Contains(all, "marker-visible-zz") {
		t.Fatalf("%s guard: the eligible entry was never sent (sent %d texts)", invSemTag, len(e.fake.sent()))
	}
	for _, m := range []string{"marker-deleted-zz", "marker-encrypted-zz", "marker-readonly-zz", "marker-draft-zz"} {
		if strings.Contains(all, m) {
			t.Errorf("%s %s reached the embedding service", invSemTag, m)
		}
	}
	// Deleting after the first sync forgets it on the next one.
	later := e.create(e.r.tok, "family", "Later", "marker-later-zz")
	e.sync()
	cache := e.cacheDB()
	if n := invSemCount(t, cache, `SELECT COUNT(*) FROM entry_passages WHERE entry_id=?`, later); n == 0 {
		t.Fatalf("%s guard: no passages recorded for a synced entry", invSemTag)
	}
	if code, _ := e.r.do("DELETE", "/entries/"+later, nil); code >= 300 {
		t.Fatalf("setup: delete later")
	}
	e.sync()
	if n := invSemCount(t, cache, `SELECT COUNT(*) FROM entry_passages WHERE entry_id=?`, later); n != 0 {
		t.Errorf("%s a soft-deleted entry still has %d passages after a sync", invSemTag, n)
	}
}

// TestInvSemCacheOutsideRebuild: the cache sits in /data/index, outside the
// database and archives/. A reindex leaves it alone, so nothing is embedded
// again, and search keeps working.
func TestInvSemCacheOutsideRebuild(t *testing.T) {
	e := invSemSetup(t, true)
	barn := e.create(e.r.tok, "family", "Saturday", "Helping Grandpa in the barn with the hay")
	e.sync()
	first := len(e.fake.sent())
	if first == 0 {
		t.Fatalf("%s guard: nothing was embedded", invSemTag)
	}
	var tables []string
	rows, err := e.r.db.Query(`SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	_ = rows.Close()
	for _, n := range tables {
		if strings.Contains(n, "vector") || strings.Contains(n, "passage") || strings.Contains(n, "embed") {
			t.Errorf("%s main database has table %q: vectors belong in the cache only", invSemTag, n)
		}
	}
	_ = filepath.WalkDir(filepath.Join(e.r.absData, "archives"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(strings.ToLower(d.Name()), "embed") {
			t.Errorf("%s embedding file inside archives/: %s", invSemTag, p)
		}
		return nil
	})
	if _, err := archive.Reindex(context.Background(), e.r.dataDir, e.r.db); err != nil {
		t.Fatalf("reindex: %v", err)
	}
	e.fake.reset()
	e.sync()
	if n := len(e.fake.sent()); n != 0 {
		t.Errorf("%s after reindex the sync embedded %d texts again; the cache should have them", invSemTag, n)
	}
	if res := e.search(e.r.tok, invSemQ("q", "farm", "match", "meaning")); len(res.ids) == 0 || res.ids[0] != barn {
		t.Errorf("%s after reindex q=farm -> %v, want the barn entry", invSemTag, res.ids)
	}
	// Changed text is embedded again; unchanged text is not.
	e.fake.reset()
	if code, res := e.r.do("PATCH", "/entries/"+barn, map[string]any{"body": "Helping Grandpa in the barn with the hay and the cows", "expected_revision": 1}); code != 200 {
		t.Fatalf("setup: revise -> %d %v", code, res)
	}
	e.sync()
	if n := len(e.fake.sent()); n != 1 {
		t.Errorf("%s a revision sent %d texts %q, want exactly its 1 new passage", invSemTag, n, e.fake.sent())
	}
}

// TestInvSemHardDeleteForgetsVectors: a hard delete removes the entry's
// passages and the vectors only it used, in the same request.
func TestInvSemHardDeleteForgetsVectors(t *testing.T) {
	e := invSemSetup(t, true)
	keep := e.create(e.r.tok, "family", "Keep", "The beach and the waves")
	gone := e.create(e.r.tok, "private", "Gone", "A secret about the old barn")
	e.sync()
	cache := e.cacheDB()
	text := "Gone\nA secret about the old barn"
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(text), " ")))
	hash := hex.EncodeToString(sum[:])
	if n := invSemCount(t, cache, `SELECT COUNT(*) FROM vectors WHERE text_sha256=?`, hash); n != 1 {
		t.Fatalf("%s guard: the entry's passage vector (sha %s) is not in the cache", invSemTag, hash[:12])
	}
	if code, res := e.r.do("DELETE", "/entries/"+gone+"?hard=true", nil); code >= 300 {
		t.Fatalf("setup: hard delete -> %d %v", code, res)
	}
	if n := invSemCount(t, cache, `SELECT COUNT(*) FROM vectors WHERE text_sha256=?`, hash); n != 0 {
		t.Errorf("%s hard delete left the entry's vector in the cache", invSemTag)
	}
	if n := invSemCount(t, cache, `SELECT COUNT(*) FROM entry_passages WHERE entry_id=?`, gone); n != 0 {
		t.Errorf("%s hard delete left %d passages", invSemTag, n)
	}
	if n := invSemCount(t, cache, `SELECT COUNT(*) FROM entry_passages WHERE entry_id=?`, keep); n == 0 {
		t.Errorf("%s hard delete also removed another entry's passages", invSemTag)
	}
}

// TestInvSemFallsBackToWords: no service, a failing service, or a host not on
// the allowlist all answer with words, never an error or an echo.
func TestInvSemFallsBackToWords(t *testing.T) {
	e := invSemSetup(t, false)
	barn := e.create(e.r.tok, "family", "Saturday", "Grandpa in the barn")
	if err := e.seams.SyncEmbeddings(context.Background()); err != nil {
		t.Errorf("%s SyncEmbeddings with nothing configured -> %v, want nil", invSemTag, err)
	}
	for _, q := range []string{invSemQ("q", "barn"), invSemQ("q", "barn", "match", "meaning"), invSemQ("q", "barn", "match", "both")} {
		res := e.search(e.r.tok, q)
		if res.code != 200 || !slices.Contains(res.ids, barn) {
			t.Errorf("%s no service, %s -> %d %v, want the word match", invSemTag, q, res.code, res.ids)
		}
		if res.search["match"] != "words" || res.search["meaning"] != "off" {
			t.Errorf("%s no service, %s search = %v, want words/off", invSemTag, q, res.search)
		}
	}
	// Without q, the list has no search block and is unchanged.
	if res := e.search(e.r.tok, ""); res.code != 200 || res.search != nil {
		t.Errorf("%s plain list -> %d search=%v, want no search block", invSemTag, res.code, res.search)
	}

	// Host not on the allowlist: off, and nothing is sent.
	fake := invSemNewFake(t)
	e.seams.SetEmbedding(fake.ts.URL, "nomic-embed-text")
	_ = e.seams.SyncEmbeddings(context.Background())
	if res := e.search(e.r.tok, invSemQ("q", "barn")); res.search["meaning"] != "off" || len(fake.sent()) != 0 {
		t.Errorf("%s endpoint not on the allowlist: search=%v, %d texts sent; want off and none", invSemTag, res.search, len(fake.sent()))
	}

	// Allowed but failing: sync reports an error, search still answers words.
	e.r.srv.AllowOutboundHostForTest("127.0.0.1")
	e.seams.SetEmbedding(fake.ts.URL, "nomic-embed-text")
	fake.setFail(true)
	_ = e.seams.SyncEmbeddings(context.Background())
	res := e.search(e.r.tok, invSemQ("q", "barn", "match", "both"))
	if res.code != 200 || !slices.Contains(res.ids, barn) || res.search["meaning"] != "off" {
		t.Errorf("%s failing service -> %d %v search=%v, want the word match with meaning off", invSemTag, res.code, res.ids, res.search)
	}
	if b, _ := json.Marshal(res.raw); strings.Contains(string(b), "upstream detail") {
		t.Errorf("%s the service's error text was echoed", invSemTag)
	}
	if len(fake.sent()) == 0 {
		t.Errorf("%s guard: the allowed endpoint was never tried", invSemTag)
	}
}

// TestInvSemStemming: full-text search stems, with or without a model.
func TestInvSemStemming(t *testing.T) {
	e := invSemSetup(t, false)
	a := e.create(e.r.tok, "family", "Farming", "We went farming")
	b := e.create(e.r.tok, "family", "Farms", "Two farms down the road")
	c := e.create(e.r.tok, "family", "Other", "Nothing to see")
	res := e.search(e.r.tok, invSemQ("q", "farm"))
	if !slices.Contains(res.ids, a) || !slices.Contains(res.ids, b) || slices.Contains(res.ids, c) {
		t.Errorf("%s q=farm -> %v, want farming and farms entries only", invSemTag, res.ids)
	}
}
