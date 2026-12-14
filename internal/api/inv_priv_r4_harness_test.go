package api

// Round-4 fixtures for the privacy invariant suites (INVARIANTS.md rules 8-11,
// 21-23): restarts, hand-edited files on disk, a second archive, server-assigned
// media IDs and the content-free error bodies SCHEMA §8 (Security mechanisms, 4)
// and §6 (Reading files the server doesn't fully understand) prescribe.

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

const (
	invPrivFakeLinkID = "0195a8b2-7c4e-7f10-9a3b-1c8d4e5f6a73"
	// invPrivConflictError is the only body an import-ID conflict may carry
	// (SCHEMA §8, Security mechanisms, 4).
	invPrivConflictError = "conflict"
	// invPrivReadOnlyError is the body every API write to a read-only entry gets
	// (SCHEMA §6, case 2).
	invPrivReadOnlyError = "read-only: written by a newer or unknown format"
	invPrivOtherSlug     = "otherarch"
)

// invPrivExactError reports whether body is exactly {"error": msg} and nothing else.
func invPrivExactError(body, msg string) bool {
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		return false
	}
	return len(m) == 1 && m["error"] == msg
}

// newArchive creates archive slug owned by sam.
func (e *invPrivEnv) newArchive(slug string) {
	e.t.Helper()
	code, res := doJSON(e.t, e.c, "POST", e.url+"/api/v1/archives", e.sam, map[string]any{"slug": slug, "title": slug, "kind": "family"})
	if code != 201 {
		e.t.Fatalf("setup: create archive %s -> %d %v", slug, code, res)
	}
}

// manifestOnDisk returns the entry's current entry.json as a generic map.
func (e *invPrivEnv) manifestOnDisk(id string) map[string]any {
	e.t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(e.readFile(filepath.Join(e.entryDir(id), "entry.json"))), &m); err != nil {
		e.t.Fatalf("manifestOnDisk(%s): %v", id, err)
	}
	return m
}

// mediaIDs returns the entry's media IDs as stored on disk, in manifest order.
// SCHEMA §8 (Security mechanisms, 4): the server assigns them, so tests must
// read them back rather than reuse what the client sent.
func (e *invPrivEnv) mediaIDs(id string) []string {
	e.t.Helper()
	var out []string
	for _, it := range invPrivList(e.manifestOnDisk(id), "media") {
		if mm, ok := it.(map[string]any); ok {
			if s, _ := mm["id"].(string); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// mediaBySHA maps each media item's sha256 to its (server-assigned) ID.
func (e *invPrivEnv) mediaBySHA(id string) map[string]string {
	e.t.Helper()
	out := map[string]string{}
	for _, it := range invPrivList(e.manifestOnDisk(id), "media") {
		if mm, ok := it.(map[string]any); ok {
			sha, _ := mm["sha256"].(string)
			mid, _ := mm["id"].(string)
			out[sha] = mid
		}
	}
	return out
}

// editManifest rewrites entry.json on disk only (as a hand edit or a newer
// writer would), keeping every other field byte-for-byte in meaning.
func (e *invPrivEnv) editManifest(id string, fn func(m map[string]any)) {
	e.t.Helper()
	p := filepath.Join(e.entryDir(id), "entry.json")
	m := e.manifestOnDisk(id)
	fn(m)
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		e.t.Fatalf("editManifest(%s): %v", id, err)
	}
}

// cloneOnDisk writes a brand-new entry folder (new ID, no media) into the
// family bucket of archive "family", built from srcID's manifest and then fn.
// The database knows nothing about it until a restart or reindex.
func (e *invPrivEnv) cloneOnDisk(srcID string, fn func(m map[string]any)) string {
	e.t.Helper()
	m := e.manifestOnDisk(srcID)
	id := invPrivNewUUID()
	m["id"] = id
	m["media"] = []any{}
	m["external_id"] = nil
	m["transcript_corrections"] = nil
	fn(m)
	date, _ := invPrivMapGet(m, "times", "date_about", "date_sort").(string)
	if len(date) < 10 {
		e.t.Fatalf("cloneOnDisk: bad date %q", date)
	}
	dir := filepath.Join(e.dataDir, "archives", "family", "family", date[:4], date+"_"+id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		e.t.Fatalf("cloneOnDisk mkdir: %v", err)
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "entry.json"), b, 0o644); err != nil {
		e.t.Fatalf("cloneOnDisk write: %v", err)
	}
	return id
}

// restart runs the startup reconcile exactly as NewServer does on boot.
func (e *invPrivEnv) restart() []string {
	e.t.Helper()
	rep, err := archive.ReconcileStartup(context.Background(), e.dataDir, e.db, e.srv.locker)
	if err != nil {
		return []string{"reconcile error: " + err.Error()}
	}
	if rep == nil {
		return nil
	}
	return rep.Warnings
}

// reindex rebuilds every disk-derived table from disk (`timestamp reindex`).
func (e *invPrivEnv) reindex() []string {
	e.t.Helper()
	rep, err := archive.Reindex(context.Background(), e.dataDir, e.db)
	if err != nil {
		return []string{"reindex error: " + err.Error()}
	}
	if rep == nil {
		return nil
	}
	return rep.Warnings
}

// invPrivSubtestFiltered reports whether -run selects individual subtests, in
// which case the rule-23 coverage guards can't hold and are skipped.
func invPrivSubtestFiltered() bool {
	f := flag.Lookup("test.run")
	return f != nil && strings.Contains(f.Value.String(), "/")
}

// invPrivCoverage counts executed (caller × target × route) cells for the
// rule-23 guard: a sweep must prove it exercised every row of its tables.
type invPrivCoverage struct {
	mu      sync.Mutex
	cells   int
	callers map[string]int
	targets map[string]int
	routes  map[string]int
	authOK  map[string]bool // caller produced at least one non-401 answer
	wrote   map[string]bool // caller's "missing" probe succeeded (2xx) at least once
}

func newInvPrivCoverage() *invPrivCoverage {
	return &invPrivCoverage{callers: map[string]int{}, targets: map[string]int{}, routes: map[string]int{}, authOK: map[string]bool{}, wrote: map[string]bool{}}
}

func (cv *invPrivCoverage) hit(caller, target, route string, wrote bool, codes ...int) {
	cv.mu.Lock()
	defer cv.mu.Unlock()
	if wrote {
		cv.wrote[caller] = true
	}
	cv.cells++
	cv.callers[caller]++
	cv.targets[target]++
	cv.routes[route]++
	for _, c := range codes {
		if c != 401 {
			cv.authOK[caller] = true
		}
	}
}

// check fails with [RULE-23] if fewer cells, callers, targets or routes ran
// than the tables list.
func (cv *invPrivCoverage) check(t *testing.T, sweep string, wantCells int, callers, targets, routes []string) {
	t.Helper()
	if invPrivSubtestFiltered() {
		t.Logf("[RULE-23] %s coverage guard skipped: -run selects subtests", sweep)
		return
	}
	missing := func(kind string, want []string, got map[string]int) {
		var miss []string
		for _, w := range want {
			if got[w] == 0 {
				miss = append(miss, w)
			}
		}
		sort.Strings(miss)
		if len(miss) > 0 {
			t.Errorf("[RULE-23] %s exercised no cell for %s %v; the sweep covered less than its table lists", sweep, kind, miss)
		}
	}
	if cv.cells < wantCells {
		t.Errorf("[RULE-23] %s executed %d cells, its tables list %d", sweep, cv.cells, wantCells)
	}
	missing("caller", callers, cv.callers)
	missing("target", targets, cv.targets)
	missing("route", routes, cv.routes)
	for _, c := range callers {
		if !cv.authOK[c] {
			t.Errorf("[RULE-23] %s: every answer to caller %s was 401; the caller never authenticated, so its cells prove nothing", sweep, c)
		}
	}
}
