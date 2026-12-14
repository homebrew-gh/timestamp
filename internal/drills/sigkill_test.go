//go:build drills

package drills

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestDrillSIGKILLLoop builds the real binary, runs it from a temp working
// directory with the default relative ./data, and SIGKILLs it under write load
// TIMESTAMP_DRILL_KILLS times (default 200). After every restart (startup
// reconcile) the live DB must equal a brand-new DB rebuilt from the plain
// files, across every [disk]-derived table (INVARIANTS.md §1.1, §4.20;
// R2-B6, R3-N7, R3-N8, R2-A1).
func TestDrillSIGKILLLoop(t *testing.T) {
	kills := envInt("TIMESTAMP_DRILL_KILLS", 200)
	bin := buildBinary(t, repoRoot(t), t.TempDir())
	work := t.TempDir()
	if code, out := runCLI(t, bin, work, "bootstrap", "--username", "sam", "--password", samPassword); code != 0 {
		t.Fatalf("bootstrap with default ./data: %d %s", code, out)
	}
	srv := newServer(t, bin, work)
	srv.start()
	defer srv.kill()
	base := srv.base()
	tok := login(t, base, "sam", samPassword)
	A := "/api/v1/archives/family"
	dataDir := filepath.Join(work, "data")

	var mu sync.Mutex
	var ids, ents, evs []string
	pick := func(l *[]string) string {
		mu.Lock()
		defer mu.Unlock()
		if len(*l) == 0 {
			return ""
		}
		return (*l)[rand.Intn(len(*l))]
	}
	add := func(l *[]string, v string) {
		mu.Lock()
		*l = append(*l, v)
		mu.Unlock()
	}
	codes := map[string]map[int]int{}
	rec := func(op string, c int) {
		mu.Lock()
		if codes[op] == nil {
			codes[op] = map[int]int{}
		}
		codes[op][c]++
		mu.Unlock()
	}
	// distinctEnts returns up to two different archive-wide entity IDs. The
	// API rightly rejects duplicate IDs in one entry (covered separately by
	// TestInvStoreReconcileNoChurnOnDuplicateArrays), so the load here must
	// send valid requests or the drill would exercise nothing.
	distinctEnts := func() []string {
		a := pick(&ents)
		for i := 0; i < 8; i++ {
			if b := pick(&ents); b != a {
				return []string{a, b}
			}
		}
		return []string{a}
	}
	op := func() {
		n := rand.Intn(13)
		mu.Lock()
		nEnts, nIDs := len(ents), len(ids)
		mu.Unlock()
		switch {
		case n == 0 || nEnts < 2:
			vis := []string{"archive", "private"}[rand.Intn(2)]
			c, r := call(base, tok, "POST", A+"/entities", map[string]any{"kind": "person", "visibility": vis, "name": fmt.Sprintf("P%d", rand.Int()),
				"links": []any{map[string]any{"ref": fmt.Sprintf("cypherlog:person:%d", rand.Intn(9)), "relation": "about"}}})
			rec("entity", c)
			if id, _ := r["id"].(string); c == 201 && vis == "archive" && id != "" {
				add(&ents, id)
			}
		case n == 1:
			c, r := call(base, tok, "POST", A+"/shared-events", map[string]any{"visibility": "archive", "title": "ev", "date_sort": "1990-05-06"})
			rec("event", c)
			if id, _ := r["id"].(string); c == 201 && id != "" {
				add(&evs, id)
			}
		case n <= 4 || nIDs < 3:
			mid, _ := uuid.NewV7()
			body := entryBody([]string{"family", "private"}[rand.Intn(2)], "e", fmt.Sprintf("19%02d-05-06", 50+rand.Intn(40)), map[string]any{
				"type":       []string{"text", "photo"}[rand.Intn(2)],
				"body":       strings.Repeat("z", 20000),
				"location":   map[string]any{"label": "L", "lat": rand.Float64() * 90, "lon": rand.Float64() * 90},
				"entity_ids": distinctEnts(),
				"links":      []any{map[string]any{"ref": fmt.Sprintf("cypherlog:project:%d", rand.Intn(99)), "relation": "about"}},
				"media":      []any{media(mid.String(), "immich:asset:"+mid.String())},
			})
			if ev := pick(&evs); ev != "" && rand.Intn(2) == 0 {
				body["shared_event_id"] = ev
			}
			c, r := call(base, tok, "POST", A+"/entries", body)
			rec("create", c)
			if id, _ := r["id"].(string); c == 201 && id != "" {
				add(&ids, id)
			}
		default:
			id := pick(&ids)
			c, r := call(base, tok, "GET", A+"/entries/"+id, nil)
			if c != 200 {
				if c == 404 && rand.Intn(2) == 0 {
					c, _ = call(base, tok, "POST", A+"/entries/"+id+"/restore", nil)
					rec("restore", c)
				}
				return
			}
			e, _ := r["entry"].(map[string]any)
			if e == nil {
				return
			}
			revm, _ := e["revision"].(map[string]any)
			rev := revm["version"]
			switch n {
			case 5:
				c, _ = call(base, tok, "DELETE", A+"/entries/"+id+"?hard=true", nil)
				rec("hard", c)
			case 6:
				c, _ = call(base, tok, "DELETE", A+"/entries/"+id, nil)
				rec("soft", c)
			case 7:
				c, _ = call(base, tok, "POST", A+"/entries/"+id+"/share", map[string]any{"expected_revision": rev})
				rec("share", c)
			default:
				body := map[string]any{"expected_revision": rev, "title": fmt.Sprintf("t%d", rand.Int()),
					"type":       []string{"text", "photo", "video"}[rand.Intn(3)],
					"entity_ids": distinctEnts(),
					"location":   map[string]any{"lat": rand.Float64() * 50, "lon": rand.Float64() * 50},
					"links": []any{map[string]any{"ref": fmt.Sprintf("cypherlog:project:%d", rand.Intn(99)), "relation": "about"},
						map[string]any{"ref": "tailwatcher:trip:1", "relation": "about"}}}
				if n == 8 && e["visibility"] == "family" {
					body["visibility"] = "private"
				}
				c, _ = call(base, tok, "PATCH", A+"/entries/"+id, body)
				rec("patch", c)
			}
		}
	}

	started := time.Now()
	badRestarts := 0
	byTable := map[string]int{}
	printed := 0
	for k := 0; k < kills; k++ {
		stop := make(chan struct{})
		var wg sync.WaitGroup
		for w := 0; w < 2; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						op()
					}
				}
			}()
		}
		time.Sleep(time.Duration(30+rand.Intn(250)) * time.Millisecond)
		srv.kill()
		close(stop)
		wg.Wait()
		srv.start() // startup reconcile runs here

		diffs, warns := liveVsRebuilt(t, dataDir)
		if len(diffs) > 0 {
			badRestarts++
			seen := map[string]bool{}
			for _, d := range diffs {
				if !seen[d.table] {
					byTable[d.table]++
					seen[d.table] = true
				}
			}
			if printed < 5 {
				printed++
				reportDiffs(t, fmt.Sprintf("kill %d/%d", k+1, kills), diffs, 8)
				if len(warns) > 0 {
					t.Logf("kill %d rebuild warnings: %v", k+1, warns)
				}
			}
		}
		if q := quarantined(dataDir); len(q) > 0 && k == kills-1 {
			t.Errorf("[R3-N1] %d files quarantined during the SIGKILL loop: %v", len(q), q)
		}
		// Every 25 kills: a clean restart with no writes must change nothing.
		if (k+1)%25 == 0 {
			live := openRO(t, filepath.Join(dataDir, "timestamp.db"))
			before := snapshot(t, live, true)
			live.Close()
			srv.stop()
			srv.start()
			live = openRO(t, filepath.Join(dataDir, "timestamp.db"))
			after := snapshot(t, live, true)
			live.Close()
			if d := diffSnapshots(before, after); len(d) > 0 {
				t.Errorf("[R3-L-churn] kill %d: a no-op restart changed %d rows (first: %s %s)", k+1, len(d), d[0].table, d[0].row)
			}
		}
	}
	srv.stop()
	if badRestarts > 0 {
		var tables, ids []string
		seenID := map[string]bool{}
		for tbl, n := range byTable {
			tables = append(tables, fmt.Sprintf("%s:%d", tbl, n))
			if id := findingFor(tbl); !seenID[id] {
				seenID[id] = true
				ids = append(ids, id)
			}
		}
		sort.Strings(tables)
		sort.Strings(ids)
		t.Errorf("[%s] %d of %d restarts left the live DB different from a rebuild from disk (restarts affected per table: %s)", strings.Join(ids, "]["), badRestarts, kills, strings.Join(tables, " "))
	}
	for opName, m := range codes {
		if m[500] > 0 {
			id := "NEW"
			if opName == "patch" || opName == "share" || opName == "restore" {
				id = "R3-N7"
			}
			t.Errorf("[%s] %d HTTP 500 responses from %s during the drill (codes %v)", id, m[500], opName, m)
		}
	}
	// Coverage guard: a crash drill whose writes are all refused proves
	// nothing. Require real successful entry writes, not just requests.
	ok := func(op string, want ...int) int {
		n := 0
		for _, c := range want {
			n += codes[op][c]
		}
		return n
	}
	if got := ok("create", 201); got < kills {
		t.Errorf("[DRILL-COVERAGE] only %d successful entry creates over %d kills (codes %v): the drill is not exercising entry writes", got, kills, codes["create"])
	}
	if got := ok("patch", 200); got < kills/4 {
		t.Errorf("[DRILL-COVERAGE] only %d successful entry edits over %d kills (codes %v)", got, kills, codes["patch"])
	}
	if got := ok("share", 200, 201); got == 0 {
		t.Errorf("[DRILL-COVERAGE] no successful shares during the drill (codes %v)", codes["share"])
	}
	t.Logf("SIGKILL drill: %d kills in %s, entries=%d entities=%d events=%d, codes=%v", kills, time.Since(started).Round(time.Second), len(ids), len(ents), len(evs), codes)
}
