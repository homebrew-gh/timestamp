package api

// Phase 2 outbound-request invariants (INVARIANTS.md rules 23 and 26;
// SCHEMA.md §10.4 and the §10.8 test seams).
//
// Failing-first target tests. Nothing here leaves the machine: every server
// is an httptest server on loopback, and the only non-loopback addresses
// appear as netip values handed to OutboundIPAllowed.
//
// Every top-level identifier starts with invP2Out / TestInvP2Out.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type invP2OutPolicy interface {
	OutboundIPAllowed(addr netip.Addr) bool
}

type invP2OutClients interface {
	OutboundClient(userSupplied bool) *http.Client
}

type invP2OutAllow interface {
	AllowOutboundHostForTest(hostOrCIDR string)
}

type invP2OutMailer interface {
	SetMailer(send func(to, subject, body string) error)
}

type invP2OutWorker interface {
	RunJobsUntilIdle(ctx context.Context) error
}

// invP2OutBlockedRanges is the §10.4 list, verbatim.
var invP2OutBlockedRanges = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
	"224.0.0.0/4", "240.0.0.0/4", "::/128", "::1/128", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/32",
	"2001:db8::/32", "2002::/16", "fc00::/7", "fe80::/10", "ff00::/8",
}

// invP2OutRecorder is a loopback HTTP server that counts what reaches it.
type invP2OutRecorder struct {
	ts   *httptest.Server
	mu   sync.Mutex
	reqs []*http.Request
}

func invP2OutNewRecorder(t *testing.T, h http.HandlerFunc) *invP2OutRecorder {
	t.Helper()
	rec := &invP2OutRecorder{}
	rec.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, r.Clone(context.Background()))
		rec.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		_, _ = io.WriteString(w, "invp2-ok")
	}))
	t.Cleanup(rec.ts.Close)
	return rec
}

func (rec *invP2OutRecorder) count() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.reqs)
}

func (rec *invP2OutRecorder) port() string {
	u, _ := url.Parse(rec.ts.URL)
	return u.Port()
}

func invP2OutSeam[T any](t *testing.T, tag, name string, s *Server) T {
	t.Helper()
	v, ok := any(s).(T)
	if !ok {
		t.Fatalf("[%s] Server lacks test seam %s (SCHEMA §10.8)", tag, name)
	}
	return v
}

func invP2OutGet(c *http.Client, raw string, hdr map[string]string) (int, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if err != nil {
		return 0, "", err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

// ---------------------------------------------------------------------------
// O2: the address rule
// ---------------------------------------------------------------------------

// TestInvP2OutIPAllowedTable: OutboundIPAllowed refuses an example from every
// §10.4 range (IPv4-mapped IPv6 unmapped first) and allows public addresses.
func TestInvP2OutIPAllowedTable(t *testing.T) {
	r := invStoreNewRig(t)
	pol := invP2OutSeam[invP2OutPolicy](t, "P2-O2", "OutboundIPAllowed(netip.Addr) bool", r.srv)

	blocked := []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0",
		"192.0.0.1", "192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "224.0.0.1", "240.0.0.1",
		"255.255.255.255", "::1", "::", "fe80::1", "fc00::1", "fd12::1", "ff02::1", "64:ff9b::a00:1",
		"64:ff9b:1::1", "2001::1", "2001:db8::1", "2002:a00:1::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"::ffff:169.254.169.254", "172.31.255.255", "198.19.255.255", "100.127.255.255",
	}
	allowed := []string{"1.1.1.1", "8.8.8.8", "93.184.216.34", "2606:4700:4700::1111", "::ffff:8.8.8.8"}

	// Coverage guard (rule 23): every listed range has at least one blocked case.
	for _, cidr := range invP2OutBlockedRanges {
		p := netip.MustParsePrefix(cidr)
		hit := false
		for _, s := range blocked {
			a := netip.MustParseAddr(s)
			if p.Contains(a) || (a.Is4In6() && p.Contains(a.Unmap())) {
				hit = true
				break
			}
		}
		if !hit {
			t.Fatalf("[RULE-23] test table has no blocked example inside %s", cidr)
		}
	}

	nTrue := 0
	for _, s := range blocked {
		if pol.OutboundIPAllowed(netip.MustParseAddr(s)) {
			t.Errorf("[P2-O2][RULE-26] OutboundIPAllowed(%s) = true; it is in a blocked range (SCHEMA §10.4)", s)
		}
	}
	for _, s := range allowed {
		if pol.OutboundIPAllowed(netip.MustParseAddr(s)) {
			nTrue++
		} else {
			t.Errorf("[P2-O2] OutboundIPAllowed(%s) = false; a public global-unicast address must be allowed", s)
		}
	}
	if nTrue == 0 {
		t.Errorf("[P2-O2][RULE-23] OutboundIPAllowed never returned true; a policy that blocks everything proves nothing")
	}
}

// ---------------------------------------------------------------------------
// O1: no proxy from the environment
// ---------------------------------------------------------------------------

// TestInvP2OutNoEnvProxy: both outbound clients use an *http.Transport with
// Proxy == nil even when HTTP_PROXY / HTTPS_PROXY are set before startup.
func TestInvP2OutNoEnvProxy(t *testing.T) {
	proxy := invP2OutNewRecorder(t, nil)
	t.Setenv("HTTP_PROXY", proxy.ts.URL)
	t.Setenv("HTTPS_PROXY", proxy.ts.URL)
	t.Setenv("http_proxy", proxy.ts.URL)
	t.Setenv("https_proxy", proxy.ts.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	r := invStoreNewRig(t)
	cl := invP2OutSeam[invP2OutClients](t, "P2-O1", "OutboundClient(userSupplied bool) *http.Client", r.srv)
	for _, user := range []bool{true, false} {
		c := cl.OutboundClient(user)
		if c == nil {
			t.Errorf("[P2-O1] OutboundClient(%v) returned nil", user)
			continue
		}
		tr, ok := c.Transport.(*http.Transport)
		if !ok {
			t.Errorf("[P2-O1][RULE-26] OutboundClient(%v).Transport is %T, want *http.Transport (nil means DefaultTransport, which reads HTTP_PROXY)", user, c.Transport)
			continue
		}
		if tr.Proxy != nil {
			t.Errorf("[P2-O1][RULE-26] OutboundClient(%v).Transport.Proxy is set; it must be nil so the environment can't divert requests", user)
		}
		if tr.DialContext == nil && tr.Dial == nil {
			t.Errorf("[P2-O1][RULE-26] OutboundClient(%v).Transport has no custom dialer; the address check must run at connect time (net.Dialer.Control)", user)
		}
	}
	if n := proxy.count(); n != 0 {
		t.Errorf("[P2-O1][RULE-26] the environment proxy received %d requests", n)
	}
}

// ---------------------------------------------------------------------------
// O2: user-supplied URLs never reach loopback
// ---------------------------------------------------------------------------

// TestInvP2OutUserClientBlocksLoopback: the client used for URLs people enter
// can't reach a loopback server by IP or by name, not even after the admin
// allowlist names that host.
func TestInvP2OutUserClientBlocksLoopback(t *testing.T) {
	r := invStoreNewRig(t)
	cl := invP2OutSeam[invP2OutClients](t, "P2-O2", "OutboundClient(userSupplied bool) *http.Client", r.srv)
	allow := invP2OutSeam[invP2OutAllow](t, "P2-O2", "AllowOutboundHostForTest(hostOrCIDR string)", r.srv)
	rec := invP2OutNewRecorder(t, nil)
	targets := []string{rec.ts.URL + "/x", "http://localhost:" + rec.port() + "/x"}

	try := func(stage string) {
		t.Helper()
		for _, u := range targets {
			before := rec.count()
			code, _, err := invP2OutGet(cl.OutboundClient(true), u, nil)
			if err == nil {
				t.Errorf("[P2-O2][RULE-26] %s: user-supplied client fetched %s (status %d); loopback must be refused at connect time", stage, u, code)
			}
			if n := rec.count() - before; n != 0 {
				t.Errorf("[P2-O2][RULE-26] %s: loopback server received %d requests from the user-supplied client for %s", stage, n, u)
			}
		}
	}
	try("default policy")
	allow.AllowOutboundHostForTest("127.0.0.1")
	allow.AllowOutboundHostForTest("localhost")
	allow.AllowOutboundHostForTest("::1")
	try("after the admin allowlist names loopback")

	// Coverage guard (rule 23): the same server is reachable by the admin client once allowed,
	// so the refusals above are the policy, not a dead server.
	code, body, err := invP2OutGet(cl.OutboundClient(false), rec.ts.URL+"/x", nil)
	if err != nil || code != 200 || body != "invp2-ok" {
		t.Errorf("[P2-O2][RULE-23] admin client with 127.0.0.1 allowed could not fetch the loopback server (%d %q %v)", code, body, err)
	}
}

// ---------------------------------------------------------------------------
// O2: admin integrations reach only the hosts the admin lists
// ---------------------------------------------------------------------------

// TestInvP2OutAdminClientAllowlist: the admin client refuses loopback until
// the host is listed, then reaches it on any port; a different loopback IP
// that is not listed stays refused.
func TestInvP2OutAdminClientAllowlist(t *testing.T) {
	r := invStoreNewRig(t)
	cl := invP2OutSeam[invP2OutClients](t, "P2-O2", "OutboundClient(userSupplied bool) *http.Client", r.srv)
	allow := invP2OutSeam[invP2OutAllow](t, "P2-O2", "AllowOutboundHostForTest(hostOrCIDR string)", r.srv)
	recA := invP2OutNewRecorder(t, nil)
	recB := invP2OutNewRecorder(t, nil)

	if code, _, err := invP2OutGet(cl.OutboundClient(false), recA.ts.URL+"/x", nil); err == nil {
		t.Errorf("[P2-O2][RULE-26] admin client fetched loopback (status %d) before any host was allowed; nothing local is reachable by default", code)
	}
	if n := recA.count(); n != 0 {
		t.Errorf("[P2-O2][RULE-26] loopback server received %d requests before it was allowed", n)
	}

	allow.AllowOutboundHostForTest("127.0.0.1")
	for _, rec := range []*invP2OutRecorder{recA, recB} {
		code, body, err := invP2OutGet(cl.OutboundClient(false), rec.ts.URL+"/x", nil)
		if err != nil || code != 200 || body != "invp2-ok" {
			t.Errorf("[P2-O2] admin client with 127.0.0.1 allowed failed to fetch %s: %d %q %v", rec.ts.URL, code, body, err)
		}
	}
	if recA.count() == 0 || recB.count() == 0 {
		t.Errorf("[P2-O2][RULE-23] coverage: the allowed loopback servers received %d and %d requests, want ≥1 each", recA.count(), recB.count())
	}

	// 127.0.0.2 is loopback but not listed.
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Logf("cannot listen on 127.0.0.2 (%v); skipping the unlisted-loopback-IP case", err)
		return
	}
	other := &invP2OutRecorder{}
	other.ts = &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other.mu.Lock()
		other.reqs = append(other.reqs, r)
		other.mu.Unlock()
	})}}
	other.ts.Start()
	defer other.ts.Close()
	if code, _, err := invP2OutGet(cl.OutboundClient(false), other.ts.URL+"/x", nil); err == nil {
		t.Errorf("[P2-O2][RULE-26] admin client reached unlisted 127.0.0.2 (status %d); only the exact hosts the admin lists are allowed", code)
	}
	if n := other.count(); n != 0 {
		t.Errorf("[P2-O2][RULE-26] unlisted 127.0.0.2 received %d requests", n)
	}
}

// ---------------------------------------------------------------------------
// O2: redirects
// ---------------------------------------------------------------------------

// TestInvP2OutRedirects: at most 5 redirects; each hop is checked like the
// first; Authorization and Cookie are dropped when the port changes.
func TestInvP2OutRedirects(t *testing.T) {
	r := invStoreNewRig(t)
	cl := invP2OutSeam[invP2OutClients](t, "P2-O2", "OutboundClient(userSupplied bool) *http.Client", r.srv)
	allow := invP2OutSeam[invP2OutAllow](t, "P2-O2", "AllowOutboundHostForTest(hostOrCIDR string)", r.srv)
	allow.AllowOutboundHostForTest("127.0.0.1")

	// /hop?n=N redirects N more times on the same server, then answers "invp2-ok".
	chain := invP2OutNewRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n > 0 {
			http.Redirect(w, r, fmt.Sprintf("/hop?n=%d", n-1), http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "invp2-ok")
	})
	code, body, err := invP2OutGet(cl.OutboundClient(false), chain.ts.URL+"/hop?n=5", nil)
	if err != nil || code != 200 || body != "invp2-ok" {
		t.Errorf("[P2-O2][RULE-23] 5 redirects must be followed: got %d %q %v", code, body, err)
	}
	if code, _, err := invP2OutGet(cl.OutboundClient(false), chain.ts.URL+"/hop?n=6", nil); err == nil && code == 200 {
		t.Errorf("[P2-O2] 6 redirects were followed; at most 5 are allowed (SCHEMA §10.4)")
	}

	// Same host, different port: credential headers dropped.
	dest := invP2OutNewRecorder(t, nil)
	src := invP2OutNewRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.ts.URL+"/landed", http.StatusFound)
	})
	code, _, err = invP2OutGet(cl.OutboundClient(false), src.ts.URL+"/start", map[string]string{
		"Authorization": "Bearer invp2-secret-token", "Cookie": "session=invp2-secret-cookie",
	})
	if err != nil || code != 200 {
		t.Errorf("[P2-O2] redirect to another allowed port failed: %d %v", code, err)
	}
	if dest.count() == 0 {
		t.Fatalf("[P2-O2][RULE-23] the redirect target received no request; can't check header stripping")
	}
	dest.mu.Lock()
	got := dest.reqs[0]
	dest.mu.Unlock()
	if v := got.Header.Get("Authorization"); v != "" {
		t.Errorf("[P2-O2][RULE-26] Authorization %q was forwarded across a port change on redirect", v)
	}
	if v := got.Header.Get("Cookie"); v != "" {
		t.Errorf("[P2-O2][RULE-26] Cookie %q was forwarded across a port change on redirect", v)
	}

	// A hop to a host that isn't allowed is refused like a first request.
	ln, lerr := net.Listen("tcp", "127.0.0.2:0")
	if lerr != nil {
		t.Logf("cannot listen on 127.0.0.2 (%v); skipping the unlisted-hop case", lerr)
		return
	}
	hidden := &invP2OutRecorder{}
	hidden.ts = &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hidden.mu.Lock()
		hidden.reqs = append(hidden.reqs, r)
		hidden.mu.Unlock()
	})}}
	hidden.ts.Start()
	defer hidden.ts.Close()
	bounce := invP2OutNewRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, hidden.ts.URL+"/internal", http.StatusFound)
	})
	if code, _, err := invP2OutGet(cl.OutboundClient(false), bounce.ts.URL+"/go", nil); err == nil && code == 200 {
		t.Errorf("[P2-O2][RULE-26] a redirect to unlisted 127.0.0.2 was followed")
	}
	if n := hidden.count(); n != 0 {
		t.Errorf("[P2-O2][RULE-26] unlisted redirect target received %d requests; every hop is checked the same way", n)
	}
	if bounce.count() == 0 {
		t.Errorf("[P2-O2][RULE-23] the allowed first hop received no request")
	}
}

// ---------------------------------------------------------------------------
// O3 / O4: notification channels
// ---------------------------------------------------------------------------

// invP2OutPostChannel posts a channel. The request body shape isn't fixed by
// SCHEMA yet, so the target is given both as a top-level field and inside
// "config"; the handler may read either.
func invP2OutPostChannel(r *invStoreRig, kind, field, target string) (int, string) {
	r.t.Helper()
	body := map[string]any{"kind": kind, "label": "invp2 " + kind, field: target, "config": map[string]any{field: target}, "events": []string{"backup_failure"}}
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", r.ts.URL+"/api/v1/me/notifications/channels", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.tok)
	resp, err := r.ts.Client().Do(req)
	if err != nil {
		r.t.Fatalf("POST channel: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestInvP2OutChannelSchemes: shoutrrr sends only to vendor-fixed hosts;
// generic:// and every other shoutrrr scheme are refused with 400 when the
// channel is added. An email channel (via the SetMailer seam) is accepted.
func TestInvP2OutChannelSchemes(t *testing.T) {
	r := invStoreNewRig(t)
	mailer := invP2OutSeam[invP2OutMailer](t, "P2-O3", "SetMailer(func(to, subject, body string) error)", r.srv)
	var mu sync.Mutex
	var sent []string
	mailer.SetMailer(func(to, subject, body string) error {
		mu.Lock()
		sent = append(sent, to)
		mu.Unlock()
		return nil
	})

	// Coverage guard (rule 23): the route exists and accepts a channel kind that needs no network.
	code, body := invP2OutPostChannel(r, "email", "address", "sam@example.com")
	if code < 200 || code > 299 {
		t.Fatalf("[P2-O3][RULE-23] POST /api/v1/me/notifications/channels (email) -> %d %s; want 2xx (the refusals below would prove nothing)", code, body)
	}
	if w, ok := any(r.srv).(invP2OutWorker); ok {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		_ = w.RunJobsUntilIdle(ctx)
		cancel()
	}
	mu.Lock()
	nSent := len(sent)
	mu.Unlock()
	if nSent == 0 {
		t.Errorf("[P2-O3][RULE-23] adding an email channel sent no test message through the installed mailer")
	}
	before := r.count(`SELECT COUNT(*) FROM notification_channels WHERE user_id=?`, r.samID)

	rec := invP2OutNewRecorder(t, nil)
	host := strings.TrimPrefix(rec.ts.URL, "http://")
	for _, u := range []string{
		"generic://" + host + "/hook",
		"generic+http://" + host + "/hook",
		"generic+https://example.invalid/hook",
		"smtp://user:pass@" + host + "/?from=a@example.com&to=b@example.com",
		"mattermost://" + host + "/token",
		"rocketchat://" + host + "/token/channel",
		"zulip://bot@example.invalid:key@" + host + "/?stream=x",
	} {
		code, body := invP2OutPostChannel(r, "shoutrrr", "url", u)
		if code != 400 {
			scheme := u[:strings.Index(u, ":")]
			t.Errorf("[P2-O3][RULE-26] shoutrrr channel with scheme %s -> %d %s; want 400 (only telegram, discord, pushover, slack go through shoutrrr)", scheme, code, body)
		}
	}
	if after := r.count(`SELECT COUNT(*) FROM notification_channels WHERE user_id=?`, r.samID); after != before {
		t.Errorf("[P2-O3] refused channels left %d rows in notification_channels", after-before)
	}
	if n := rec.count(); n != 0 {
		t.Errorf("[P2-O3][RULE-26] a refused channel URL reached the loopback server %d times", n)
	}
}

// TestInvP2OutChannelErrorsDontEcho: a user-entered ntfy URL (sent by
// internal/outbound) that points at loopback is never reached, and what the
// person sees is exactly "delivery failed" — no address, status, body or
// dial error.
func TestInvP2OutChannelErrorsDontEcho(t *testing.T) {
	r := invStoreNewRig(t)
	if m, ok := any(r.srv).(invP2OutMailer); ok {
		m.SetMailer(func(to, subject, body string) error { return nil })
	}
	rec := invP2OutNewRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "SECRET-BODY-123")
	})
	target := "ntfy://127.0.0.1:" + rec.port() + "/invp2topic"
	code, body := invP2OutPostChannel(r, "shoutrrr", "url", target)
	if code == 404 || code == 405 {
		t.Fatalf("[P2-O4][RULE-23] POST /api/v1/me/notifications/channels -> %d; the route does not exist yet", code)
	}
	if w, ok := any(r.srv).(invP2OutWorker); ok {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		_ = w.RunJobsUntilIdle(ctx)
		cancel()
	}
	echoes := []string{"127.0.0.1", rec.port(), "SECRET-BODY", "connection refused", "500", "dial", "blocked", "lookup"}
	scan := func(where, s string) {
		t.Helper()
		for _, e := range echoes {
			if strings.Contains(s, e) {
				t.Errorf("[P2-O4][RULE-26] %s echoes %q: %s", where, e, s)
			}
		}
	}
	// The channel's own URL legitimately contains the address, so only error fields are scanned.
	if code >= 400 {
		scan(fmt.Sprintf("POST error response (%d)", code), body)
	} else {
		var lastErr string
		if err := r.db.QueryRow(`SELECT COALESCE(last_error,'') FROM notification_channels WHERE user_id=? AND kind='shoutrrr' ORDER BY created_utc DESC LIMIT 1`, r.samID).Scan(&lastErr); err != nil {
			t.Fatalf("[P2-O4] channel accepted (%d) but no notification_channels row: %v", code, err)
		}
		if lastErr != "delivery failed" {
			t.Errorf("[P2-O4][RULE-26] notification_channels.last_error = %q after a failed test delivery; want exactly \"delivery failed\"", lastErr)
		}
		gcode, glist := invStoreHTTP(t, r.ts.Client(), "GET", r.ts.URL+"/api/v1/me/notifications/channels", r.tok, nil)
		if gcode != 200 {
			t.Errorf("[P2-O4] GET /api/v1/me/notifications/channels -> %d", gcode)
		}
		scan("GET channels last_error", invP2OutLastErrors(glist))
	}
	if n := rec.count(); n != 0 {
		t.Errorf("[P2-O4][RULE-26] a user-entered ntfy URL reached the loopback server %d times", n)
	}
}

// invP2OutLastErrors collects every "last_error" / "error" string in a decoded response.
func invP2OutLastErrors(v any) string {
	var out []string
	var walk func(x any)
	walk = func(x any) {
		switch y := x.(type) {
		case map[string]any:
			for k, val := range y {
				if s, ok := val.(string); ok && (k == "last_error" || k == "error" || k == "status_message") {
					out = append(out, s)
				}
				walk(val)
			}
		case []any:
			for _, val := range y {
				walk(val)
			}
		}
	}
	walk(v)
	return strings.Join(out, " | ")
}

// TestInvP2OutNotifyRejectsPlaintextHTTPCredentials verifies SCHEMA §10.4:
// notification channels carrying credentials refuse plaintext http://.
func TestInvP2OutNotifyRejectsPlaintextHTTPCredentials(t *testing.T) {
	r := invStoreNewRig(t)
	bad := []map[string]any{
		{"kind": "shoutrrr", "label": "gotify-http-q", "url": "gotify://notify.example.com/?token=secret123&scheme=http"},
		{"kind": "shoutrrr", "label": "gotify-http-p", "url": "gotify://notify.example.com/secret123?scheme=http"},
		{"kind": "shoutrrr", "label": "matrix-http", "url": "matrix://user:secret123@matrix.example.com/room?scheme=http"},
		{"kind": "webhook", "label": "hook-http-user", "url": "http://user:secret123@hooks.example.com/cb"},
	}
	for _, b := range bad {
		code, body := invStoreHTTP(t, r.ts.Client(), "POST", r.ts.URL+"/api/v1/me/notifications/channels", r.tok, b)
		if code != 400 {
			t.Errorf("[§10.4] POST %s -> %d %v, want 400 (credentials over plaintext http)", b["label"], code, body)
		}
	}
	good := []map[string]any{
		{"kind": "shoutrrr", "label": "gotify-https", "url": "gotify://notify.example.com/?token=secret123"},
		{"kind": "shoutrrr", "label": "matrix-https", "url": "matrix://user:secret123@matrix.example.com/room"},
	}
	for _, g := range good {
		code, body := invStoreHTTP(t, r.ts.Client(), "POST", r.ts.URL+"/api/v1/me/notifications/channels", r.tok, g)
		if code != 201 {
			t.Errorf("[§10.4] valid https channel %s -> %d %v, want 201", g["label"], code, body)
		}
	}
}
