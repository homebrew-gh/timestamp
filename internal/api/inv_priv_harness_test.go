package api

// Shared fixtures for the permanent privacy invariant suites (INVARIANTS.md §2,
// invariants 8-11). Every identifier here is prefixed invPriv so these files
// can live next to the auth and storage invariant suites without collisions.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

// Never-created IDs with the same shape as real UUIDv7 IDs, so "hidden" and
// "missing" responses can be compared byte for byte after substitution.
const (
	invPrivFakeEntryID  = "0195a8b2-7c4e-7f10-9a3b-1c8d4e5f6a7b"
	invPrivFakeEntityID = "0195a8b2-7c4e-7f10-9a3b-1c8d4e5f6a70"
	invPrivFakeEventID  = "0195a8b2-7c4e-7f10-9a3b-1c8d4e5f6a71"
	invPrivFakeDraftID  = "0195a8b2-7c4e-7f10-9a3b-1c8d4e5f6a72"
	invPrivSecret       = "INVPRIVSECRET" // marker embedded in every hidden record's text
)

type invPrivEnv struct {
	t       *testing.T
	dataDir string
	url     string
	c       *http.Client
	db      *sql.DB
	srv     *Server
	cfg     config.Config
	archID  string
	sam     string // admin + archive owner session
	alex    string // contributor session
	bob     string // second contributor session
	rita    string // reader session
}

// invPrivSetup boots a server with archive "family": sam (admin/owner),
// alex and bob (contributors) and rita (reader).
func invPrivSetup(t *testing.T) *invPrivEnv {
	t.Helper()
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	if _, err := config.EnsureServerKey(dataDir); err != nil {
		t.Fatalf("EnsureServerKey: %v", err)
	}
	cfg := config.Config{DataDir: dataDir}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	authSvc := auth.NewService(sqlDB)
	srv := NewServer(cfg, sqlDB, authSvc)
	srv.SetRateLimits(1_000_000, 1_000_000)
	ts := httptest.NewServer(srv)
	srv.SetPublicURL(ts.URL)
	t.Cleanup(func() {
		ts.Close()
		_ = sqlDB.Close()
	})
	sess, err := authSvc.BootstrapAdmin(context.Background(), "sam", "Sam", "sam@example.com", "sam-secret-pass", "")
	if err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	archID, err := srv.createArchiveRecord(context.Background(), "family", "Family", "family", true, sess.User.ID, sess.User.Username)
	if err != nil {
		t.Fatalf("createArchiveRecord: %v", err)
	}
	e := &invPrivEnv{t: t, dataDir: srv.cfg.DataDir, url: ts.URL, c: ts.Client(), db: sqlDB, srv: srv, cfg: srv.cfg, archID: archID, sam: sess.Token}
	e.alex = e.invite("alex", "contributor")
	e.bob = e.invite("bob", "contributor")
	e.rita = e.invite("rita", "reader")
	return e
}

func (e *invPrivEnv) invite(name, role string) string {
	return e.inviteTo("family", name, role)
}

// inviteTo invites a brand-new account into archive slug (sam must own it)
// and returns its session token.
func (e *invPrivEnv) inviteTo(slug, name, role string) string {
	e.t.Helper()
	code, inv := doJSON(e.t, e.c, "POST", e.url+"/api/v1/archives/"+slug+"/invitations", e.sam, map[string]any{"role": role, "email": name + "@example.com"})
	if code != 201 {
		e.t.Fatalf("setup: invite %s -> %d %v", name, code, inv)
	}
	code, acc := doJSON(e.t, e.c, "POST", e.url+"/api/v1/invitations/accept", "", map[string]any{
		"token": inv["token"], "username": name, "display_name": name, "password": name + "-secret-pass",
	})
	if code != 201 {
		e.t.Fatalf("setup: accept %s -> %d %v", name, code, acc)
	}
	return acc["session"].(map[string]any)["token"].(string)
}

// raw issues a request against /api/v1/archives/family<path> and returns the
// status and exact body.
func (e *invPrivEnv) raw(method, path, tok string, body any) (int, string) {
	return e.rawURL(method, e.url+"/api/v1/archives/family"+path, tok, body, nil)
}

// rawIn is raw against archive slug ("" means family).
func (e *invPrivEnv) rawIn(slug, method, path, tok string, body any) (int, string) {
	if slug == "" {
		slug = "family"
	}
	return e.rawURL(method, e.url+"/api/v1/archives/"+slug+path, tok, body, nil)
}

// jsIn is js against archive slug.
func (e *invPrivEnv) jsIn(slug, method, path, tok string, body any) (int, map[string]any) {
	e.t.Helper()
	code, s := e.rawIn(slug, method, path, tok, body)
	out := map[string]any{}
	if strings.TrimSpace(s) != "" {
		_ = json.Unmarshal([]byte(s), &out)
	}
	return code, out
}

func (e *invPrivEnv) rawURL(method, fullURL, tok string, body any, hdr map[string]string) (int, string) {
	e.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, fullURL, rdr)
	if err != nil {
		e.t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := e.c.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, fullURL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// js is raw plus JSON decoding into a map (empty map on non-JSON bodies).
func (e *invPrivEnv) js(method, path, tok string, body any) (int, map[string]any) {
	e.t.Helper()
	code, s := e.raw(method, path, tok, body)
	out := map[string]any{}
	if strings.TrimSpace(s) != "" {
		_ = json.Unmarshal([]byte(s), &out)
	}
	return code, out
}

func (e *invPrivEnv) mustEntry(tok string, body map[string]any) string {
	e.t.Helper()
	if _, ok := body["times"]; !ok {
		body["times"] = map[string]any{"date_about": map[string]any{"date_sort": "2001-02-03"}}
	}
	code, res := e.js("POST", "/entries", tok, body)
	if code != 201 {
		e.t.Fatalf("setup: create entry -> %d %v", code, res)
	}
	return res["id"].(string)
}

func (e *invPrivEnv) mustOK(want int, method, path, tok string, body any) map[string]any {
	e.t.Helper()
	code, res := e.js(method, path, tok, body)
	if code != want {
		e.t.Fatalf("setup: %s %s -> %d (want %d) %v", method, path, code, want, res)
	}
	return res
}

// mint creates a scoped token from sam's session.
func (e *invPrivEnv) mint(body map[string]any) string {
	e.t.Helper()
	code, res := doJSON(e.t, e.c, "POST", e.url+"/api/v1/auth/tokens", e.sam, body)
	if code != 201 {
		e.t.Fatalf("setup: mint token -> %d %v", code, res)
	}
	return res["token"].(string)
}

// samFamilyToken: sam's api token limited to family/public, read+write+draft.
func (e *invPrivEnv) samFamilyToken() string {
	return e.mint(map[string]any{"kind": "api", "label": "invpriv-family", "allowed_visibilities": []string{"family", "public"}, "scopes": []string{"read", "write", "draft"}})
}

// samMCPToken: sam's mcp token with read+draft (default family/public visibilities).
func (e *invPrivEnv) samMCPToken() string {
	return e.mint(map[string]any{"kind": "mcp", "label": "invpriv-mcp", "scopes": []string{"read", "draft"}})
}

// world seeds one world item on date directly in SQLite.
func (e *invPrivEnv) world(id, date, headline string) {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT OR IGNORE INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?,?,?,?)`, e.archID, date, "world/"+date[:4]+"/"+date+".json", "2026-01-01T00:00:00Z"); err != nil {
		e.t.Fatalf("seed world_day: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO world_items (id, archive_id, utc_date, adapter, topic, headline, source_name) VALUES (?,?,?,?,?,?,?)`, id, e.archID, date, "test", "news", headline, "src"); err != nil {
		e.t.Fatalf("seed world_item: %v", err)
	}
}

func (e *invPrivEnv) entryDir(id string) string {
	e.t.Helper()
	var rel, slug string
	if err := e.db.QueryRow(`SELECT e.manifest_relpath, a.slug FROM entries e JOIN archives a ON a.id = e.archive_id WHERE e.id = ?`, id).Scan(&rel, &slug); err != nil {
		e.t.Fatalf("manifest_relpath(%s): %v", id, err)
	}
	return filepath.Dir(filepath.Join(e.dataDir, "archives", slug, filepath.FromSlash(rel)))
}

func (e *invPrivEnv) readFile(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func (e *invPrivEnv) currentRev(id string) int {
	var n int
	_ = e.db.QueryRow(`SELECT current_revision FROM entries WHERE id = ?`, id).Scan(&n)
	return n
}

// treeHash hashes every file under data/archives (and flags anything that
// escaped the data dir via traversal).
func (e *invPrivEnv) treeHash() map[string]string {
	out := map[string]string{}
	root := filepath.Join(e.dataDir, "archives")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		sum := sha256.Sum256(b)
		rel, _ := filepath.Rel(root, p)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(e.dataDir), "*escaped*")); len(m) > 0 {
		out["<outside-data-dir>"] = strings.Join(m, ",")
	}
	return out
}

func invPrivTreeDiff(before, after map[string]string) []string {
	var diff []string
	for k, v := range after {
		if bv, ok := before[k]; !ok {
			diff = append(diff, "+"+k)
		} else if bv != v {
			diff = append(diff, "~"+k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			diff = append(diff, "-"+k)
		}
	}
	sort.Strings(diff)
	return diff
}

// setEncrypted rewrites an entry's manifest as if it were age-encrypted.
func (e *invPrivEnv) setEncrypted(id string) {
	e.t.Helper()
	dir := e.entryDir(id)
	p := filepath.Join(dir, "entry.json")
	var m map[string]any
	if err := json.Unmarshal([]byte(e.readFile(p)), &m); err != nil {
		e.t.Fatalf("setEncrypted: %v", err)
	}
	m["encryption"] = map[string]any{"mode": "age-scrypt-v1", "payload_relpath": "payload.json.age", "payload_sha256": strings.Repeat("0", 64)}
	m["title"] = nil
	m["body"] = nil
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		e.t.Fatalf("setEncrypted write: %v", err)
	}
	_ = os.WriteFile(filepath.Join(dir, "payload.json.age"), []byte("age-encryption.org/v1 ciphertext"), 0o644)
	sum := sha256.Sum256(b)
	if _, err := e.db.Exec(`UPDATE entries SET encryption_mode='age-scrypt-v1', encrypted_payload_relpath='payload.json.age', manifest_sha256=?, title=NULL, body=NULL WHERE id=?`, hex.EncodeToString(sum[:]), id); err != nil {
		e.t.Fatalf("setEncrypted db: %v", err)
	}
}

var (
	invPrivUUIDRe = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	invPrivTSRe   = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	invPrivHexRe  = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
)

// invPrivNormalize replaces the probe values with <PROBE>, then masks values
// that legitimately differ between two otherwise identical requests (fresh
// UUIDs, timestamps, hashes).
func invPrivNormalize(body string, probes ...string) string {
	for _, p := range probes {
		if p != "" {
			body = strings.ReplaceAll(body, p, "<PROBE>")
		}
	}
	body = invPrivUUIDRe.ReplaceAllString(body, "<UUID>")
	body = invPrivTSRe.ReplaceAllString(body, "<TS>")
	body = invPrivHexRe.ReplaceAllString(body, "<HEX>")
	return strings.TrimSpace(body)
}

func invPrivTrunc(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 240 {
		return s[:240] + "…"
	}
	return s
}

func invPrivNewUUID() string { return uuid.NewString() }

func invPrivDateAbout(m map[string]any) map[string]any { return map[string]any{"date_about": m} }

func invPrivMapGet(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func invPrivList(m map[string]any, key string) []any {
	if a, ok := m[key].([]any); ok {
		return a
	}
	return nil
}

func invPrivContains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// invPrivScanDir reports "relpath: marker" for every file under dir that
// contains one of markers.
func invPrivScanDir(dir string, markers []string) []string {
	var hits []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, m := range markers {
			if m != "" && bytes.Contains(b, []byte(m)) {
				rel, _ := filepath.Rel(dir, p)
				hits = append(hits, rel+": "+m)
			}
		}
		return nil
	})
	return hits
}
