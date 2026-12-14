package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

// [R5-C1] Concurrent catalog writes never lose acknowledged records (rules 1, 2, 3;
// SCHEMA §8, Security mechanisms, 4).
//
// Round 5 snapshotted the whole entities.json outside the archive lock and, when
// the database step failed (the import-ID unique index losing a race), wrote that
// stale snapshot back over the file: entities other requests had already been
// told were created (201/200) disappeared from disk, and the next restart
// dropped them from the database too. The trigger is ordinary: two members
// importing the same family tree at once, or one importer retrying in parallel.
//
// Required here:
//   - every request is answered 200 or 201 (a duplicate import ID converges on the
//     existing archive-wide entity; it is never a 409 or 500 just because two
//     requests raced);
//   - every ID acknowledged to any caller is on disk and in the database, now and
//     after a restart and a fresh rebuild;
//   - each import ID ends up as exactly one entity;
//   - records that existed before the burst all survive.
//
// The same rollback pattern exists for shared events, entity links and
// promotions; the fix must cover every catalog write, not only this route.
func TestInvStoreConcurrentCatalogWritesKeepAcknowledged(t *testing.T) {
	cases := []struct {
		name    string
		callers func(e *invPrivEnv) []string
	}{
		{"two-members-same-import", func(e *invPrivEnv) []string { return []string{e.sam, e.alex} }},
		{"one-importer-parallel-retry", func(e *invPrivEnv) []string { return []string{e.sam, e.sam} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := invPrivSetup(t)
			var before []string
			for i := 0; i < 5; i++ {
				res := e.mustOK(201, "POST", "/entities", e.bob, map[string]any{"kind": "person", "visibility": "archive", "name": fmt.Sprintf("Existing%d", i)})
				before = append(before, res["id"].(string))
			}

			const imports = 30
			type ack struct {
				code int
				id   string
				ext  string
			}
			var (
				mu   sync.Mutex
				acks []ack
				wg   sync.WaitGroup
			)
			for i := 0; i < imports; i++ {
				for _, tok := range tc.callers(e) {
					wg.Add(1)
					go func(i int, tok string) {
						defer wg.Done()
						ext := fmt.Sprintf("gedcom:@I%d@", i)
						code, body := e.raw("POST", "/entities", tok, map[string]any{"kind": "person", "visibility": "archive", "name": fmt.Sprintf("Person %d", i), "external_id": ext})
						var res map[string]any
						_ = json.Unmarshal([]byte(body), &res)
						id, _ := res["id"].(string)
						mu.Lock()
						acks = append(acks, ack{code, id, ext})
						mu.Unlock()
					}(i, tok)
				}
			}
			wg.Wait()

			codes := map[int]int{}
			acked := map[string]string{} // id -> import ID
			idsPerExt := map[string]map[string]bool{}
			for _, a := range acks {
				codes[a.code]++
				if a.code != 200 && a.code != 201 {
					continue
				}
				if a.id == "" {
					t.Errorf("[R5-C1] %d answer carried no id", a.code)
					continue
				}
				acked[a.id] = a.ext
				if idsPerExt[a.ext] == nil {
					idsPerExt[a.ext] = map[string]bool{}
				}
				idsPerExt[a.ext][a.id] = true
			}
			if n := codes[200] + codes[201]; n != len(acks) {
				t.Errorf("[R5-C1] %d of %d concurrent creates were not answered 200/201 (codes %v); a raced duplicate import ID must converge with 200 (SCHEMA §8, 4)", len(acks)-n, len(acks), codes)
			}
			for ext, ids := range idsPerExt {
				if len(ids) != 1 {
					t.Errorf("[R5-C1] import ID %s was acknowledged as %d different entities; it must converge on one", ext, len(ids))
				}
			}

			check := func(stage string, dbIDs map[string]bool) {
				t.Helper()
				disk := invStoreR5DiskEntityIDs(t, filepath.Join(e.dataDir, "archives", "family", "entities.json"))
				var lostDisk, lostDB []string
				for id := range acked {
					if !disk[id] {
						lostDisk = append(lostDisk, id)
					}
					if !dbIDs[id] {
						lostDB = append(lostDB, id)
					}
				}
				for _, id := range before {
					if !disk[id] {
						lostDisk = append(lostDisk, "existing:"+id)
					}
					if !dbIDs[id] {
						lostDB = append(lostDB, "existing:"+id)
					}
				}
				sort.Strings(lostDisk)
				sort.Strings(lostDB)
				if len(lostDisk) > 0 || len(lostDB) > 0 {
					t.Errorf("[R5-C1] %s: acknowledged entities lost: %d missing from entities.json, %d missing from the database (codes %v; first missing: %v %v)",
						stage, len(lostDisk), len(lostDB), codes, invStoreR5First(lostDisk), invStoreR5First(lostDB))
				}
				for id := range dbIDs {
					if !disk[id] {
						t.Errorf("[R5-C1] %s: database entity %s is not in entities.json (live != disk)", stage, id)
					}
				}
			}

			check("immediately", invStoreR5DBEntityIDs(t, e))
			if _, err := archive.ReconcileStartup(context.Background(), e.dataDir, e.db, e.srv.locker); err != nil {
				t.Fatalf("restart reconcile: %v", err)
			}
			check("after restart", invStoreR5DBEntityIDs(t, e))
			fresh, _ := invStoreFreshReindex(t, e.dataDir)
			freshIDs := map[string]bool{}
			rows, err := fresh.Query(`SELECT id FROM entities`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id string
				_ = rows.Scan(&id)
				freshIDs[id] = true
			}
			rows.Close()
			check("after fresh rebuild", freshIDs)

			// [RULE-23] the burst really ran and really raced.
			if len(acks) != imports*2 {
				t.Fatalf("[RULE-23] expected %d requests, recorded %d", imports*2, len(acks))
			}
			if len(acked) < imports/2 {
				t.Errorf("[RULE-23] only %d distinct entities acknowledged out of %d imports; the burst did not exercise creation", len(acked), imports)
			}
		})
	}
}

func invStoreR5DBEntityIDs(t *testing.T, e *invPrivEnv) map[string]bool {
	t.Helper()
	rows, err := e.db.Query(`SELECT id FROM entities WHERE archive_id = ?`, e.archID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		out[id] = true
	}
	return out
}

func invStoreR5DiskEntityIDs(t *testing.T, path string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var ef struct {
		Entities []struct {
			ID string `json:"id"`
		} `json:"entities"`
	}
	if err := json.Unmarshal(raw, &ef); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	out := map[string]bool{}
	for _, x := range ef.Entities {
		out[x.ID] = true
	}
	return out
}

func invStoreR5First(s []string) []string {
	if len(s) > 3 {
		return s[:3]
	}
	return s
}
