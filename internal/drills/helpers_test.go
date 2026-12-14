//go:build drills

package drills

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/db"
	_ "modernc.org/sqlite"
)

const samPassword = "sam-secret-pass-123"

func repoRoot(t *testing.T) string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(here), "..", ".."))
}

// buildBinary builds ./cmd/timestamp from srcDir into outDir.
func buildBinary(t *testing.T, srcDir, outDir string) string {
	t.Helper()
	bin := filepath.Join(outDir, "timestamp")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/timestamp")
	cmd.Dir = srcDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build in %s: %v\n%s", srcDir, err, out)
	}
	return bin
}

// runCLI runs a timestamp subcommand in dir and returns exit code and output.
func runCLI(t *testing.T, bin, dir string, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	}
	if err != nil {
		return -1, string(out) + err.Error()
	}
	return 0, string(out)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// server is one running `timestamp serve` process.
type server struct {
	t    *testing.T
	bin  string
	dir  string
	args []string
	addr string
	cmd  *exec.Cmd
	log  string
}

func newServer(t *testing.T, bin, dir string, extraArgs ...string) *server {
	return &server{t: t, bin: bin, dir: dir, args: extraArgs, addr: freeAddr(t), log: filepath.Join(dir, "serve.log")}
}

func (s *server) base() string { return "http://" + s.addr }

func (s *server) start() {
	s.t.Helper()
	args := append([]string{"serve", "--listen", s.addr}, s.args...)
	s.cmd = exec.Command(s.bin, args...)
	s.cmd.Dir = s.dir
	f, err := os.OpenFile(s.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		s.t.Fatal(err)
	}
	s.cmd.Stdout, s.cmd.Stderr = f, f
	if err := s.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	_ = f.Close()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if code, _ := call(s.base(), "", "GET", "/api/v1/health", nil); code == 200 {
			return
		}
		if s.cmd.ProcessState != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, _ := os.ReadFile(s.log)
	s.t.Fatalf("server did not come up; log:\n%s", tail(string(b), 3000))
}

func (s *server) kill() {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = s.cmd.Process.Signal(syscall.SIGKILL)
	_ = s.cmd.Wait()
	s.cmd = nil
}

func (s *server) stop() {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _ = s.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = s.cmd.Process.Kill()
		<-done
	}
	s.cmd = nil
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

var httpClient = &http.Client{Timeout: 5 * time.Second}

// call performs one JSON request; code -1 means a transport error.
func call(base, tok, method, path string, body any) (int, map[string]any) {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+path, rdr)
	if err != nil {
		return -1, nil
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return -1, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func login(t *testing.T, base, user, pass string) string {
	t.Helper()
	code, res := call(base, "", "POST", "/api/v1/auth/login", map[string]any{"username": user, "password": pass})
	if code != 200 {
		t.Fatalf("login %s -> %d %v", user, code, res)
	}
	if s, ok := res["session"].(map[string]any); ok {
		if tok, _ := s["token"].(string); tok != "" {
			return tok
		}
	}
	if tok, _ := res["token"].(string); tok != "" {
		return tok
	}
	t.Fatalf("login %s: no token in %v", user, res)
	return ""
}

// ---------------------------------------------------------------------------
// live == rebuilt (same rules as internal/api/inv_store_rig_test.go)
// ---------------------------------------------------------------------------

var dbOnlyTables = map[string]bool{
	"users": true, "user_nostr_keys": true, "auth_challenges": true, "invitations": true,
	"auth_tokens": true, "device_pairings": true, "entry_removals": true, "drafts": true,
	"record_backlinks": true, "world_staging": true, "jobs": true, "credentials": true,
	"notification_channels": true, "server_meta": true, "user_preferences": true,
	"archive_preferences": true, "goose_db_version": true,
}

var volatileCols = map[string]map[string]bool{
	"entries":         {"change_seq": true},
	"entry_revisions": {"id": true},
	"record_links":    {"id": true},
}

func openRO(t *testing.T, path string) *sql.DB {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func snapshot(t *testing.T, d *sql.DB, keepVolatile bool) map[string][]string {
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
		if !dbOnlyTables[n] && !strings.HasPrefix(n, "entries_fts_") {
			tables = append(tables, n)
		}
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
			_ = trows.Scan(ptrs...)
			parts := make([]string, 0, len(cols))
			for i, c := range cols {
				if !keepVolatile && volatileCols[tbl][c] {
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
				if c == "body" && len(v) > 60 {
					v = v[:60] + "…"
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

type rowDiff struct {
	side, table, row string
}

func diffSnapshots(a, b map[string][]string) []rowDiff {
	tables := map[string]bool{}
	for k := range a {
		tables[k] = true
	}
	for k := range b {
		tables[k] = true
	}
	var out []rowDiff
	for tbl := range tables {
		ca, cb := map[string]int{}, map[string]int{}
		for _, r := range a[tbl] {
			ca[r]++
		}
		for _, r := range b[tbl] {
			cb[r]++
		}
		for r, c := range ca {
			for i := cb[r]; i < c; i++ {
				out = append(out, rowDiff{"A", tbl, r})
			}
		}
		for r, c := range cb {
			for i := ca[r]; i < c; i++ {
				out = append(out, rowDiff{"B", tbl, r})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].table != out[j].table {
			return out[i].table < out[j].table
		}
		return out[i].row < out[j].row
	})
	return out
}

// findingFor maps a differing table to the finding that guards it.
func findingFor(table string) string {
	switch table {
	case "entities", "entity_links", "entity_same_as", "shared_events":
		return "R3-N8"
	case "archive_members", "archives":
		return "R3-N2"
	default:
		return "R2-B6"
	}
}

func copyTree(t *testing.T, src, dst string) {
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
		t.Fatalf("copy %s: %v", src, err)
	}
}

// liveVsRebuilt diffs the live DB at dataDir/timestamp.db against a brand-new
// DB rebuilt from a copy of dataDir/archives. The live DB is opened read-only.
func liveVsRebuilt(t *testing.T, dataDir string) ([]rowDiff, []string) {
	t.Helper()
	live := openRO(t, filepath.Join(dataDir, "timestamp.db"))
	defer live.Close()
	scratch, err := os.MkdirTemp("", "drill-rebuild-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(scratch)
	copyTree(t, filepath.Join(dataDir, "archives"), filepath.Join(scratch, "archives"))
	fresh, err := db.Open(filepath.Join(scratch, "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	rep, err := archive.Reindex(context.Background(), scratch, fresh)
	if err != nil {
		return []rowDiff{{"B", "<reindex>", "rebuild failed: " + err.Error()}}, nil
	}
	return diffSnapshots(snapshot(t, live, false), snapshot(t, fresh, false)), rep.Warnings
}

// reportDiffs prints every differing row with its finding ID via t.Errorf.
func reportDiffs(t *testing.T, label string, diffs []rowDiff, limit int) {
	t.Helper()
	for i, d := range diffs {
		if limit > 0 && i >= limit {
			t.Errorf("[%s] %s: … %d more differing rows", findingFor(d.table), label, len(diffs)-limit)
			return
		}
		side := "LIVE-only"
		if d.side == "B" {
			side = "REBUILT-only"
		}
		t.Errorf("[%s] %s: %s row in %s: %s", findingFor(d.table), label, side, d.table, d.row)
	}
}

func fileTree(t *testing.T, root string) []string {
	t.Helper()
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

func quarantined(dataDir string) []string {
	var out []string
	_ = filepath.WalkDir(filepath.Join(dataDir, "quarantine"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, filepath.Base(p))
		}
		return nil
	})
	return out
}

func metaValue(t *testing.T, dbPath, key string) string {
	t.Helper()
	d := openRO(t, dbPath)
	defer d.Close()
	var v string
	_ = d.QueryRow(`SELECT value FROM server_meta WHERE key=?`, key).Scan(&v)
	return v
}

func entryBody(vis, title, date string, extra map[string]any) map[string]any {
	b := map[string]any{"type": "text", "visibility": vis, "title": title, "times": map[string]any{"date_about": map[string]any{"date_sort": date}}}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func media(id, ref string) map[string]any {
	return map[string]any{"id": id, "role": "primary", "origin": "immich", "external_ref": ref, "mime": "image/jpeg", "bytes": 10, "sha256": strings.Repeat("a", 64)}
}

func envInt(name string, def int) int {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			return n
		}
	}
	return def
}

func mustCode(t *testing.T, what string, code int, res map[string]any, want ...int) {
	t.Helper()
	for _, w := range want {
		if code == w {
			return
		}
	}
	t.Fatalf("setup: %s -> %d %v (want %v)", what, code, res, want)
}

// drillMinRows fails with [DRILL-COVERAGE] unless every table in the DB at
// dbPath has at least the given number of rows: proof that the drill really
// exercised what it claims to (INVARIANTS.md §4.23).
func drillMinRows(t *testing.T, dbPath, label string, min map[string]int) {
	t.Helper()
	d := openRO(t, dbPath)
	defer d.Close()
	names := make([]string, 0, len(min))
	for k := range min {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, tbl := range names {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM ` + tbl).Scan(&n); err != nil {
			t.Errorf("[DRILL-COVERAGE] %s: count %s: %v", label, tbl, err)
			continue
		}
		if n < min[tbl] {
			t.Errorf("[DRILL-COVERAGE] %s exercised too little: %s has %d rows, want at least %d", label, tbl, n, min[tbl])
		}
	}
}
