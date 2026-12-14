package api

// Shared helpers for the permanent auth/identity invariant suites
// (inv_auth_*_test.go). See INVARIANTS.md section 3 and the review files
// PHASE1_REVIEW.md (R1), PHASE1_REREVIEW.md (R2), PHASE1_ROUND3_REVIEW.md (R3).
//
// Every failure message in these suites starts with the finding ID it guards,
// e.g. "[R3-N5] ...".

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/nbd-wtf/go-nostr"
)

const (
	invAuthAdminUser  = "sam"
	invAuthAdminPass  = "sam-admin-password-1"
	invAuthAdminEmail = "sam@example.com"
)

// invAuthRig is one isolated server: temp data dir, SQLite, auth service, HTTP
// listener, bootstrapped admin "sam" (password + Nostr key A + verified email)
// and a "family" archive.
type invAuthRig struct {
	ts      *httptest.Server
	c       *http.Client
	svc     *auth.Service
	srv     *Server
	db      *sql.DB
	admin   string // sam's bootstrap session token (signed_in_with key A)
	adminID string
	archID  string // family archive id
	skA     string // sam's Nostr key A (secret)
	pkA     string
	baseURL string // the configured public URL (what NIP-98 u must match)
}

// invAuthNewRig builds a rig. pre hooks run on the Server before it starts serving
// (use them for clocks and limits so no handler goroutine races the change).
func invAuthNewRig(t *testing.T, mut func(*config.Config), pre ...func(*Server)) *invAuthRig {
	t.Helper()
	dataDir := t.TempDir()
	if err := config.EnsureLayout(dataDir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	if _, err := config.EnsureServerKey(dataDir); err != nil {
		t.Fatalf("EnsureServerKey: %v", err)
	}
	cfg := config.Config{DataDir: dataDir}
	if mut != nil {
		mut(&cfg)
	}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	svc := auth.NewService(sqlDB)
	srv := NewServer(cfg, sqlDB, svc)
	for _, f := range pre {
		f(srv)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(func() {
		ts.Close()
		_ = sqlDB.Close()
	})
	if strings.TrimSpace(cfg.PublicURL) == "" {
		srv.SetPublicURL(ts.URL)
	}
	skA := nostr.GeneratePrivateKey()
	pkA, _ := nostr.GetPublicKey(skA)
	sess, err := svc.BootstrapAdmin(context.Background(), invAuthAdminUser, "Sam", invAuthAdminEmail, invAuthAdminPass, pkA)
	if err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	aid, err := srv.createArchiveRecord(context.Background(), "family", "Family", "family", true, sess.User.ID, sess.User.Username)
	if err != nil {
		t.Fatalf("createArchiveRecord: %v", err)
	}
	return &invAuthRig{
		ts: ts, c: ts.Client(), svc: svc, srv: srv, db: sqlDB,
		admin: sess.Token, adminID: sess.User.ID, archID: aid,
		skA: skA, pkA: pkA, baseURL: strings.TrimRight(srv.cfg.PublicURL, "/"),
	}
}

// u returns the absolute URL that a NIP-98 event must carry for path.
func (r *invAuthRig) u(path string) string { return r.baseURL + path }

// invAuthResp is a decoded HTTP response.
type invAuthResp struct {
	code    int
	body    map[string]any
	raw     string
	header  http.Header
	cookies []*http.Cookie
}

func (x invAuthResp) errText() string {
	if e, ok := x.body["error"].(string); ok {
		return e
	}
	if len(x.raw) > 160 {
		return x.raw[:160]
	}
	return x.raw
}

// invAuthReq describes one raw HTTP request. Zero values mean "absent".
type invAuthReq struct {
	method      string
	path        string // joined to the listener URL
	body        []byte
	jsonBody    any // marshalled when body is nil
	contentType string
	noCT        bool // send no Content-Type even with a body
	bearer      string
	nostrAuth   string // value after "Nostr "
	cookie      *http.Cookie
	host        string
	header      http.Header // added with Add, so repeated values become separate header lines
}

func invAuthSend(t *testing.T, r *invAuthRig, q invAuthReq) invAuthResp {
	t.Helper()
	body := q.body
	if body == nil && q.jsonBody != nil {
		b, err := json.Marshal(q.jsonBody)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		body = b
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(q.method, r.ts.URL+q.path, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if !q.noCT {
		if q.contentType != "" {
			req.Header.Set("Content-Type", q.contentType)
		} else if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	switch {
	case q.bearer != "":
		req.Header.Set("Authorization", "Bearer "+q.bearer)
	case q.nostrAuth != "":
		req.Header.Set("Authorization", "Nostr "+q.nostrAuth)
	}
	if q.cookie != nil {
		req.AddCookie(q.cookie)
	}
	for k, vs := range q.header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if q.host != "" {
		req.Host = q.host
	}
	resp, err := r.c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", q.method, q.path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return invAuthResp{code: resp.StatusCode, body: out, raw: strings.TrimSpace(string(raw)), header: resp.Header, cookies: resp.Cookies()}
}

// invAuthHdr builds an http.Header from alternating key/value pairs; a key may repeat.
func invAuthHdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Add(kv[i], kv[i+1])
	}
	return h
}

// invAuthNip98Opts tweaks a NIP-98 event away from the honest default.
type invAuthNip98Opts struct {
	createdAt time.Time // zero = now
	kind      int       // zero = 27235
	method    string    // overrides the method tag
	payload   string    // "" = sha256(body) when body non-empty; "-" = omit tag; otherwise literal
	challenge string
}

// invAuthNip98Event signs a NIP-98 (kind 27235) event for u.
func invAuthNip98Event(t *testing.T, sk, method, u string, body []byte, o invAuthNip98Opts) *nostr.Event {
	t.Helper()
	pk, _ := nostr.GetPublicKey(sk)
	m := method
	if o.method != "" {
		m = o.method
	}
	tags := nostr.Tags{{"u", u}, {"method", m}}
	switch {
	case o.payload == "-":
	case o.payload != "":
		tags = append(tags, nostr.Tag{"payload", o.payload})
	case len(body) > 0:
		sum := sha256.Sum256(body)
		tags = append(tags, nostr.Tag{"payload", hex.EncodeToString(sum[:])})
	}
	if o.challenge != "" {
		tags = append(tags, nostr.Tag{"challenge", o.challenge})
	}
	// A random nonce keeps two otherwise-identical events in the same second distinct,
	// so only deliberate replays share an event id.
	tags = append(tags, nostr.Tag{"nonce", hex.EncodeToString([]byte(nostr.GeneratePrivateKey()[:16]))})
	created := o.createdAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	kind := o.kind
	if kind == 0 {
		kind = 27235
	}
	ev := &nostr.Event{PubKey: pk, CreatedAt: nostr.Timestamp(created.Unix()), Kind: kind, Tags: tags}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign: %v", err)
	}
	return ev
}

// invAuthNip98Header returns the base64 value for "Authorization: Nostr <...>".
func invAuthNip98Header(t *testing.T, sk, method, u string, body []byte, o invAuthNip98Opts) string {
	t.Helper()
	b, _ := json.Marshal(invAuthNip98Event(t, sk, method, u, body, o))
	return base64.StdEncoding.EncodeToString(b)
}

// invAuthChallenge fetches a fresh sign_in challenge anonymously.
func invAuthChallenge(t *testing.T, r *invAuthRig) string {
	t.Helper()
	res := invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/auth/nostr/challenge", jsonBody: map[string]any{"purpose": "sign_in"}})
	ch, _ := res.body["challenge"].(string)
	if res.code != 200 || ch == "" {
		t.Fatalf("sign_in challenge: %d %s", res.code, res.raw)
	}
	return ch
}

// invAuthNostrSignIn signs in with sk through /auth/nostr/verify and returns the response.
func invAuthNostrSignIn(t *testing.T, r *invAuthRig, sk string) invAuthResp {
	t.Helper()
	ev := signEventForURL(t, sk, r.u("/api/v1/auth/nostr/verify"), "POST", invAuthChallenge(t, r))
	return invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/auth/nostr/verify", jsonBody: ev})
}

// invAuthSessionToken extracts session.token from a verify/accept response.
func invAuthSessionToken(body map[string]any) string {
	if s, ok := body["session"].(map[string]any); ok {
		if tok, ok := s["token"].(string); ok {
			return tok
		}
	}
	return ""
}

// invAuthLogin performs a password login; extra headers optional.
func invAuthLogin(t *testing.T, r *invAuthRig, ident, pw string, hdr http.Header) invAuthResp {
	t.Helper()
	return invAuthSend(t, r, invAuthReq{method: "POST", path: "/api/v1/auth/login", jsonBody: map[string]any{"identifier": ident, "password": pw}, header: hdr})
}

// invAuthMint mints a scoped token as caller (a session token) and returns the raw token.
func invAuthMint(t *testing.T, r *invAuthRig, caller string, body map[string]any) string {
	t.Helper()
	code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/auth/tokens", caller, body)
	tok, _ := res["token"].(string)
	if code != 201 || tok == "" {
		t.Fatalf("mint %v: %d %v", body, code, res)
	}
	return tok
}

// invAuthStatus returns the HTTP status of GET /api/v1/archives for tok (200 = token alive).
func invAuthStatus(t *testing.T, r *invAuthRig, tok string) int {
	t.Helper()
	code, _ := doJSON(t, r.c, "GET", r.ts.URL+"/api/v1/archives", tok, nil)
	return code
}

// invAuthNostrOnlyMember creates a Nostr-only family member via an npub invite and
// returns the member's secret key and session token.
func invAuthNostrOnlyMember(t *testing.T, r *invAuthRig, username string) (string, string) {
	t.Helper()
	sk := nostr.GeneratePrivateKey()
	pk, _ := nostr.GetPublicKey(sk)
	if code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/archives/family/invitations", r.admin, map[string]any{"npub": pk, "role": "contributor"}); code != 201 {
		t.Fatalf("npub invite %s: %d %v", username, code, res)
	}
	vr := invAuthNostrSignIn(t, r, sk)
	ticket, _ := vr.body["signup_ticket"].(string)
	if ticket == "" {
		t.Fatalf("verify for %s gave no signup ticket: %d %s", username, vr.code, vr.raw)
	}
	code, acc := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/invitations/accept", "", map[string]any{"signup_ticket": ticket, "username": username})
	tok := invAuthSessionToken(acc)
	if code != 201 || tok == "" {
		t.Fatalf("npub accept %s: %d %v", username, code, acc)
	}
	return sk, tok
}

// invAuthEmailMember creates a password member through an anonymous email-invite
// accept and returns the session token. Per SCHEMA §8 (R4-A10) the email is NOT
// verified by this; sign in by username.
func invAuthEmailMember(t *testing.T, r *invAuthRig, slug, username, email, password string) string {
	t.Helper()
	code, inv := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/archives/"+slug+"/invitations", r.admin, map[string]any{"email": email, "role": "contributor"})
	itok, _ := inv["token"].(string)
	if code != 201 || itok == "" {
		t.Fatalf("email invite %s: %d %v", email, code, inv)
	}
	code, acc := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/invitations/accept", "", map[string]any{"token": itok, "username": username, "password": password})
	tok := invAuthSessionToken(acc)
	if code != 201 || tok == "" {
		t.Fatalf("email accept %s: %d %v", username, code, acc)
	}
	return tok
}

// invAuthEmailInvite creates an email invitation into slug and returns its raw token.
func invAuthEmailInvite(t *testing.T, r *invAuthRig, slug, email string) string {
	t.Helper()
	code, inv := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/archives/"+slug+"/invitations", r.admin, map[string]any{"email": email, "role": "reader"})
	itok, _ := inv["token"].(string)
	if code != 201 || itok == "" {
		t.Fatalf("email invite %s/%s: %d %v", slug, email, code, inv)
	}
	return itok
}

// invAuthCreateArchive creates an archive owned by sam and returns its id.
func invAuthCreateArchive(t *testing.T, r *invAuthRig, slug string) string {
	t.Helper()
	code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/archives", r.admin, map[string]any{"slug": slug, "title": slug, "kind": "family"})
	id, _ := res["id"].(string)
	if code != 201 || id == "" {
		t.Fatalf("create archive %s: %d %v", slug, code, res)
	}
	return id
}

// invAuthAttachKeyDirect attaches pk to userID straight in SQL (fixture only: it
// simulates a key the user legitimately added earlier).
func invAuthAttachKeyDirect(t *testing.T, r *invAuthRig, userID, pk string) {
	t.Helper()
	if _, err := r.db.Exec(`INSERT INTO user_nostr_keys (pubkey, user_id, label, added_utc) VALUES (?, ?, 'fixture key', ?)`,
		pk, userID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("attach key: %v", err)
	}
}

func invAuthUserID(t *testing.T, r *invAuthRig, username string) string {
	t.Helper()
	var id string
	if err := r.db.QueryRow(`SELECT id FROM users WHERE username = ?`, username).Scan(&id); err != nil {
		t.Fatalf("user %s: %v", username, err)
	}
	return id
}

func invAuthKeyAttached(t *testing.T, r *invAuthRig, pk string) (owner string, ok bool) {
	t.Helper()
	err := r.db.QueryRow(`SELECT user_id FROM user_nostr_keys WHERE pubkey = ?`, pk).Scan(&owner)
	return owner, err == nil
}

func invAuthCount(t *testing.T, r *invAuthRig, q string, args ...any) int {
	t.Helper()
	var n int
	if err := r.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", q, err)
	}
	return n
}

// invAuthClock is a race-safe settable clock for Service.WithClock / Server.now.
type invAuthClock struct{ ns atomic.Int64 }

func invAuthNewClock(t0 time.Time) *invAuthClock {
	c := &invAuthClock{}
	c.ns.Store(t0.UnixNano())
	return c
}
func (c *invAuthClock) now() time.Time      { return time.Unix(0, c.ns.Load()).UTC() }
func (c *invAuthClock) set(t time.Time)     { c.ns.Store(t.UnixNano()) }
func (c *invAuthClock) add(d time.Duration) { c.ns.Add(int64(d)) }
