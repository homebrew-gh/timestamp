package api

// Shared rig for the storage/durability invariant suites (INVARIANTS.md §1).
//
// Every top-level identifier in the inv_store_* files starts with invStore /
// TestInvStore so these suites can live next to other agents' tests in this
// package without collisions.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

const invStoreSamPassword = "sam-secret-pass-123"

type invStoreRig struct {
	t       *testing.T
	dataDir string // as passed to config (may be relative)
	absData string
	db      *sql.DB
	srv     *Server
	ts      *httptest.Server
	tok     string // sam's session token
	samID   string
	archID  string
}

// invStoreNewRig creates a fresh data dir with admin "sam" and archive "family".
func invStoreNewRig(t *testing.T) *invStoreRig {
	t.Helper()
	return invStoreNewRigAt(t, t.TempDir())
}

// invStoreNewRigAt is invStoreNewRig with an explicit (possibly relative) data dir.
func invStoreNewRigAt(t *testing.T, dataDir string) *invStoreRig {
	t.Helper()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	if _, err := config.EnsureServerKey(dataDir); err != nil {
		t.Fatalf("EnsureServerKey: %v", err)
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dataDir}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	r := &invStoreRig{t: t, dataDir: dataDir, absData: abs, db: sqlDB}
	t.Cleanup(func() {
		if r.ts != nil {
			r.ts.Close()
		}
		_ = r.db.Close()
	})
	r.startServer()
	sess, err := r.srv.auth.BootstrapAdmin(context.Background(), "sam", "Sam", "sam@example.com", invStoreSamPassword, "")
	if err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	r.tok = sess.Token
	r.samID = sess.User.ID
	id, err := r.srv.createArchiveRecord(context.Background(), "family", "Family", "family", true, sess.User.ID, sess.User.Username)
	if err != nil {
		t.Fatalf("createArchiveRecord: %v", err)
	}
	r.archID = id
	return r
}

// startServer builds a new Server on the rig DB. NewServer runs the startup
// reconcile, so this is the in-process equivalent of a process restart.
func (r *invStoreRig) startServer() {
	r.t.Helper()
	if r.ts != nil {
		r.ts.Close()
	}
	r.srv = NewServer(config.Config{DataDir: r.dataDir}, r.db, auth.NewService(r.db))
	r.srv.SetRateLimits(100000, 100000)
	r.ts = httptest.NewServer(r.srv)
	r.srv.SetPublicURL(r.ts.URL)
}

// restart simulates a process restart (startup reconcile) and returns its warnings.
func (r *invStoreRig) restart() []string {
	r.startServer()
	return r.srv.StartupWarnings
}

// reconcile runs the startup reconcile directly and returns its report.
func (r *invStoreRig) reconcile() *archive.ReconcileReport {
	r.t.Helper()
	rep, err := archive.ReconcileStartup(context.Background(), r.dataDir, r.db, archive.NewEntryLocker())
	if err != nil {
		r.t.Fatalf("ReconcileStartup: %v", err)
	}
	return rep
}

func (r *invStoreRig) archDir() string { return filepath.Join(r.absData, "archives", "family") }

// do calls /api/v1/archives/family<path> as sam.
func (r *invStoreRig) do(method, path string, body any) (int, map[string]any) {
	r.t.Helper()
	return invStoreHTTP(r.t, r.ts.Client(), method, r.ts.URL+"/api/v1/archives/family"+path, r.tok, body)
}

// doAs calls /api/v1/archives/family<path> with the given bearer token.
func (r *invStoreRig) doAs(tok, method, path string, body any) (int, map[string]any) {
	r.t.Helper()
	return invStoreHTTP(r.t, r.ts.Client(), method, r.ts.URL+"/api/v1/archives/family"+path, tok, body)
}

// doRoot calls an absolute API path such as /api/v1/invitations/accept.
func (r *invStoreRig) doRoot(tok, method, path string, body any) (int, map[string]any) {
	r.t.Helper()
	return invStoreHTTP(r.t, r.ts.Client(), method, r.ts.URL+path, tok, body)
}

func invStoreHTTP(t *testing.T, client *http.Client, method, url, bearer string, body any) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return resp.StatusCode, out
}

// mustCreate POSTs an entry and fails the test unless it returns 201.
func (r *invStoreRig) mustCreate(body map[string]any) string {
	r.t.Helper()
	code, res := r.do("POST", "/entries", invStoreEntry(body))
	if code != 201 {
		r.t.Fatalf("setup: create entry %v -> %d %v", body["title"], code, res)
	}
	return res["id"].(string)
}

// mustOK fails the test unless code is in want.
func (r *invStoreRig) mustOK(what string, code int, res map[string]any, want ...int) {
	r.t.Helper()
	for _, w := range want {
		if code == w {
			return
		}
	}
	r.t.Fatalf("setup: %s -> %d %v (want %v)", what, code, res, want)
}

// inviteMember invites and accepts a new contributor; returns their session token.
func (r *invStoreRig) inviteMember(username string) (int, string) {
	r.t.Helper()
	code, inv := r.do("POST", "/invitations", map[string]any{"role": "contributor", "email": username + "@example.com"})
	r.mustOK("create invitation", code, inv, 201)
	code, acc := r.doRoot("", "POST", "/api/v1/invitations/accept", map[string]any{
		"token": inv["token"], "username": username, "display_name": username, "password": username + "-secret-pass-123",
	})
	if code != 201 {
		return code, ""
	}
	sess, _ := acc["session"].(map[string]any)
	tok, _ := sess["token"].(string)
	return code, tok
}

func (r *invStoreRig) relOf(id string) string {
	r.t.Helper()
	var rel string
	if err := r.db.QueryRow(`SELECT manifest_relpath FROM entries WHERE id=?`, id).Scan(&rel); err != nil {
		r.t.Fatalf("relOf %s: %v", id, err)
	}
	return rel
}

func (r *invStoreRig) entryDir(id string) string {
	return filepath.Dir(filepath.Join(r.archDir(), filepath.FromSlash(r.relOf(id))))
}

func (r *invStoreRig) count(q string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.db.QueryRow(q, args...).Scan(&n); err != nil {
		r.t.Fatalf("count %q: %v", q, err)
	}
	return n
}

func (r *invStoreRig) meta(key string) string {
	var v string
	_ = r.db.QueryRow(`SELECT value FROM server_meta WHERE key=?`, key).Scan(&v)
	return v
}

// invStoreEntry fills in a valid default date for an entry body.
func invStoreEntry(body map[string]any) map[string]any {
	base := map[string]any{"type": "text", "times": map[string]any{"date_about": map[string]any{"date_sort": "1990-05-06"}}}
	for k, v := range body {
		base[k] = v
	}
	return base
}

func invStoreMedia(id, ref string) map[string]any {
	return map[string]any{"id": id, "role": "primary", "origin": "immich", "external_ref": ref, "mime": "image/jpeg", "bytes": 10, "sha256": strings.Repeat("a", 64)}
}

// invStoreEditJSON rewrites a JSON file (UseNumber) through f, keeping unknown fields.
func invStoreEditJSON(t *testing.T, path string, f func(m map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := archive.DecodeJSONUseNumber(raw, &m); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	f(m)
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------------------
// Whole-database snapshots: live == rebuilt (INVARIANTS.md §1.2)
// ---------------------------------------------------------------------------

// invStoreDBOnlyTables are the [db] tables in SCHEMA.md: they live only in
// SQLite and its backups, so a rebuild from archives/ cannot reproduce them.
// EVERY other table (including any table added in a later phase) is compared,
// so a new [disk] table that the rebuild forgets fails the suite by default.
// A genuinely [db]-only new table must be added here with its SCHEMA.md tag.
var invStoreDBOnlyTables = map[string]bool{
	"users": true, "user_nostr_keys": true, "auth_challenges": true, "invitations": true,
	"auth_tokens": true, "device_pairings": true, "entry_removals": true, "drafts": true,
	"record_backlinks": true, "world_staging": true, "jobs": true, "credentials": true,
	"notification_channels": true, "server_meta": true, "user_preferences": true,
	"archive_preferences": true, "goose_db_version": true,
	"uploads":         true, // SCHEMA §10.3, migration 0005
	"user_themes":     true, // SCHEMA §11.2, migration 0006
	"capture_filings": true, // SCHEMA §11.3, migration 0007
}

// invStoreVolatileCols are the only columns allowed to differ between the live
// DB and a rebuild: random surrogate keys and the sync cursor.
var invStoreVolatileCols = map[string]map[string]bool{
	"entries":         {"change_seq": true},
	"entry_revisions": {"id": true},
	"record_links":    {"id": true},
}

// invStoreSnapshot dumps every [disk] table as sorted "col=val|..." rows, with
// user IDs replaced by "user:<username>" (placeholder users get new IDs on rebuild).
// keepVolatile=true keeps change_seq etc. (used for "restart changes nothing").
func invStoreSnapshot(t *testing.T, d *sql.DB, keepVolatile bool) map[string][]string {
	t.Helper()
	users := map[string]string{}
	if rows, err := d.Query(`SELECT id, username FROM users`); err == nil {
		for rows.Next() {
			var id, un string
			_ = rows.Scan(&id, &un)
			users[id] = un
		}
		rows.Close()
	}
	var tables []string
	rows, err := d.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		if invStoreDBOnlyTables[n] || (strings.HasPrefix(n, "entries_fts_")) {
			continue
		}
		tables = append(tables, n)
	}
	rows.Close()

	out := map[string][]string{}
	for _, tbl := range tables {
		trows, err := d.Query("SELECT * FROM " + tbl)
		if err != nil {
			t.Fatalf("select %s: %v", tbl, err)
		}
		cols, _ := trows.Columns()
		list := []string{}
		for trows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := trows.Scan(ptrs...); err != nil {
				t.Fatalf("scan %s: %v", tbl, err)
			}
			parts := make([]string, 0, len(cols))
			for i, c := range cols {
				if !keepVolatile && invStoreVolatileCols[tbl][c] {
					continue
				}
				var v string
				switch x := vals[i].(type) {
				case nil:
					v = "NULL"
				case []byte:
					v = string(x)
				default:
					v = fmt.Sprintf("%v", x)
				}
				if un, ok := users[v]; ok {
					v = "user:" + un
				}
				parts = append(parts, c+"="+v)
			}
			list = append(list, strings.Join(parts, " | "))
		}
		trows.Close()
		sort.Strings(list)
		out[tbl] = list
	}
	return out
}

// invStoreDiff reports every row that differs between two snapshots via
// t.Errorf (so one run lists every violation) and returns the count.
func invStoreDiff(t *testing.T, id, labelA, labelB string, a, b map[string][]string) int {
	t.Helper()
	tables := map[string]bool{}
	for k := range a {
		tables[k] = true
	}
	for k := range b {
		tables[k] = true
	}
	names := make([]string, 0, len(tables))
	for k := range tables {
		names = append(names, k)
	}
	sort.Strings(names)
	n := 0
	for _, tbl := range names {
		ca := map[string]int{}
		for _, r := range a[tbl] {
			ca[r]++
		}
		cb := map[string]int{}
		for _, r := range b[tbl] {
			cb[r]++
		}
		var onlyA, onlyB []string
		for r, c := range ca {
			for i := cb[r]; i < c; i++ {
				onlyA = append(onlyA, r)
			}
		}
		for r, c := range cb {
			for i := ca[r]; i < c; i++ {
				onlyB = append(onlyB, r)
			}
		}
		sort.Strings(onlyA)
		sort.Strings(onlyB)
		for _, r := range onlyA {
			t.Errorf("[%s] %s-only row in %s: %s", id, labelA, tbl, r)
			n++
		}
		for _, r := range onlyB {
			t.Errorf("[%s] %s-only row in %s: %s", id, labelB, tbl, r)
			n++
		}
	}
	return n
}

// invStoreFreshReindex copies archives/ into a scratch data dir (so reindex side
// effects never touch the live tree), rebuilds a brand-new DB from it and returns
// that DB. Paths are archive-relative, so the comparison is exact.
func invStoreFreshReindex(t *testing.T, dataDir string) (*sql.DB, *archive.ReindexReport) {
	t.Helper()
	scratch := t.TempDir()
	invStoreCopyTree(t, filepath.Join(dataDir, "archives"), filepath.Join(scratch, "archives"))
	d, err := db.Open(filepath.Join(scratch, "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	rep, err := archive.Reindex(context.Background(), scratch, d)
	if err != nil {
		t.Fatalf("fresh reindex of a copy of archives/ failed: %v", err)
	}
	return d, rep
}

// invStoreAssertLiveEqualsRebuilt is the core durability check.
func (r *invStoreRig) assertLiveEqualsRebuilt(id string) int {
	r.t.Helper()
	live := invStoreSnapshot(r.t, r.db, false)
	fresh, rep := invStoreFreshReindex(r.t, r.absData)
	n := invStoreDiff(r.t, id, "LIVE", "REBUILT", live, invStoreSnapshot(r.t, fresh, false))
	counts := make([]string, 0, len(live))
	for tbl, rows := range live {
		counts = append(counts, fmt.Sprintf("%s=%d", tbl, len(rows)))
	}
	sort.Strings(counts)
	r.t.Logf("live rows compared: %s", strings.Join(counts, " "))
	if n > 0 {
		r.t.Logf("rebuild warnings: %v", rep.Warnings)
	}
	return n
}

func invStoreCopyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
}

// invStoreListFiles returns every regular file under root (relative, sorted).
func invStoreListFiles(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// Real binary (built once per test run)
// ---------------------------------------------------------------------------

// invStoreBinary builds ./cmd/timestamp into the test's temp dir (the Go build
// cache makes repeat builds cheap) and returns the binary path.
func invStoreBinary(t *testing.T) string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	repo := filepath.Clean(filepath.Join(filepath.Dir(here), "..", ".."))
	bin := filepath.Join(t.TempDir(), "timestamp")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/timestamp")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build timestamp binary: %v\n%s", err, out)
	}
	return bin
}
