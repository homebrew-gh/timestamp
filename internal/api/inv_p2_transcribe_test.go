package api

// Phase 2 transcription-privacy invariants (INVARIANTS.md rules 2, 23 and 26;
// SCHEMA.md §10.5, §10.2 and the §10.8 test seams).
//
// Failing-first target tests. The "remote" transcription service is a fake
// OpenAI-compatible endpoint on 127.0.0.1, addressed as http://localhost:<port>
// so it classifies as REMOTE (a hostname, §10.5) while
// AllowOutboundHostForTest lets the dial through. Audio is planted on disk
// (local media can't be attached through the API yet).
//
// Every top-level identifier starts with invP2Tx / TestInvP2Tx.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type invP2TxTranscription interface {
	SetTranscription(url string, local, allowRemote bool)
}

type invP2TxLocalCheck interface {
	TranscribeEndpointIsLocal(rawURL string, localFlag bool) bool
}

type invP2TxAllow interface {
	AllowOutboundHostForTest(hostOrCIDR string)
}

type invP2TxWorker interface {
	RunJobsUntilIdle(ctx context.Context) error
}

type invP2TxSeams struct {
	tr    invP2TxTranscription
	allow invP2TxAllow
	run   invP2TxWorker
}

func invP2TxSeamsOf(t *testing.T, tag string, s *Server) invP2TxSeams {
	t.Helper()
	var out invP2TxSeams
	var ok bool
	if out.tr, ok = any(s).(invP2TxTranscription); !ok {
		t.Fatalf("[%s] Server lacks test seam SetTranscription(url string, local, allowRemote bool) (SCHEMA §10.8)", tag)
	}
	if out.allow, ok = any(s).(invP2TxAllow); !ok {
		t.Fatalf("[%s] Server lacks test seam AllowOutboundHostForTest(hostOrCIDR string) (SCHEMA §10.8)", tag)
	}
	if out.run, ok = any(s).(invP2TxWorker); !ok {
		t.Fatalf("[%s] Server lacks test seam RunJobsUntilIdle(ctx) error (SCHEMA §10.8)", tag)
	}
	return out
}

// configure applies the transcription config and lets the dial reach the fake server.
func (s invP2TxSeams) configure(rawURL string, local, allowRemote bool) {
	for _, h := range []string{"localhost", "127.0.0.1", "::1"} {
		s.allow.AllowOutboundHostForTest(h)
	}
	s.tr.SetTranscription(rawURL, local, allowRemote)
}

func (s invP2TxSeams) runIdle(t *testing.T, tag string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := s.run.RunJobsUntilIdle(ctx); err != nil {
		t.Fatalf("[%s] RunJobsUntilIdle: %v", tag, err)
	}
}

// ---------------------------------------------------------------------------
// Fake transcription server
// ---------------------------------------------------------------------------

type invP2TxReq struct {
	path, contentType string
	body              []byte
}

type invP2TxServer struct {
	ts   *httptest.Server
	mu   sync.Mutex
	reqs []invP2TxReq
}

func invP2TxNewServer(t *testing.T) *invP2TxServer {
	t.Helper()
	s := &invP2TxServer{}
	s.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.reqs = append(s.reqs, invP2TxReq{path: r.URL.Path, contentType: r.Header.Get("Content-Type"), body: b})
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"hello","language":"en","duration":1.0,`+
			`"words":[{"word":"hello","start":0.0,"end":0.5}],`+
			`"segments":[{"id":0,"start":0.0,"end":0.5,"text":"hello","words":[{"word":"hello","start":0.0,"end":0.5}]}]}`)
	}))
	t.Cleanup(s.ts.Close)
	return s
}

func (s *invP2TxServer) port() string {
	u, _ := url.Parse(s.ts.URL)
	return u.Port()
}

func (s *invP2TxServer) remoteURL() string {
	return "http://localhost:" + s.port() + "/v1/audio/transcriptions"
}

func (s *invP2TxServer) localURL() string {
	return "http://127.0.0.1:" + s.port() + "/v1/audio/transcriptions"
}

func (s *invP2TxServer) all() []invP2TxReq {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]invP2TxReq(nil), s.reqs...)
}

// sentMarkers returns, for each request, which planted entry's audio it carried.
func (s *invP2TxServer) sentMarkers(entries []invP2TxEntry) map[string]int {
	out := map[string]int{}
	for _, rq := range s.all() {
		for _, e := range entries {
			if bytes.Contains(rq.body, []byte(e.Marker)) {
				out[e.Label]++
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Planting
// ---------------------------------------------------------------------------

type invP2TxEntry struct {
	ID, MediaID, Marker, Label string
	Secrets                    []string // title, body, caption, location, tag: must never be sent
}

// invP2TxWAV is a valid 8 kHz mono PCM WAV whose sample data starts with marker.
func invP2TxWAV(marker string) []byte {
	data := append([]byte(marker), make([]byte, 800)...)
	if len(data)%2 == 1 {
		data = append(data, 0)
	}
	var b bytes.Buffer
	le := binary.LittleEndian
	b.WriteString("RIFF")
	_ = binary.Write(&b, le, uint32(36+len(data)))
	b.WriteString("WAVEfmt ")
	_ = binary.Write(&b, le, uint32(16))
	_ = binary.Write(&b, le, uint16(1))
	_ = binary.Write(&b, le, uint16(1))
	_ = binary.Write(&b, le, uint32(8000))
	_ = binary.Write(&b, le, uint32(16000))
	_ = binary.Write(&b, le, uint16(2))
	_ = binary.Write(&b, le, uint16(16))
	b.WriteString("data")
	_ = binary.Write(&b, le, uint32(len(data)))
	b.Write(data)
	return b.Bytes()
}

// invP2TxPlant creates an entry with distinctive authored text and one local
// WAV whose transcript is pending (its proxy already exists, so only a
// whisper job is due). entryOptIn writes the owner's per-entry opt-in.
func invP2TxPlant(t *testing.T, r *invStoreRig, vis, label string, n int, entryOptIn bool, entryMut func(dir string, m map[string]any)) invP2TxEntry {
	t.Helper()
	e := invP2TxEntry{Label: label, MediaID: fmt.Sprintf("0195a8b3-7a00-7000-8000-%012x", n), Marker: "AUDIO-MARK-" + label}
	e.Secrets = []string{"TITLE-TX-" + label, "BODY-TX-" + label, "CAPTION-TX-" + label, "LOC-TX-" + label, "tag-tx-" + strings.ToLower(label)}
	e.ID = r.mustCreate(map[string]any{
		"visibility": vis, "title": e.Secrets[0], "body": e.Secrets[1], "caption": e.Secrets[2],
		"location": map[string]any{"label": e.Secrets[3]}, "tags": []string{e.Secrets[4]},
	})
	dir := r.entryDir(e.ID)
	wav := invP2TxWAV(e.Marker)
	sum := sha256.Sum256(wav)
	orig := "media/" + e.MediaID + "/original.wav"
	proxy := "media/" + e.MediaID + "/proxy.wav"
	if err := os.MkdirAll(filepath.Join(dir, "media", e.MediaID), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{orig, proxy} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), wav, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	invStoreEditJSON(t, filepath.Join(dir, "entry.json"), func(m map[string]any) {
		cur, _ := m["media"].([]any)
		m["media"] = append(cur, map[string]any{
			"id": e.MediaID, "role": "primary", "origin": "local", "external_ref": nil, "original_relpath": orig,
			"mime": "audio/wav", "bytes": len(wav), "sha256": hex.EncodeToString(sum[:]),
			"duration_sec": 0.05, "width": nil, "height": nil, "capture_note": nil,
		})
		if entryMut != nil {
			entryMut(dir, m)
		}
	})
	invStoreEditJSON(t, filepath.Join(dir, "entry.state.json"), func(st map[string]any) {
		media, ok := st["media"].(map[string]any)
		if !ok {
			media = map[string]any{}
			st["media"] = media
		}
		media[e.MediaID] = map[string]any{
			"proxy_relpath": proxy, "thumb_400_relpath": nil, "thumb_1080_relpath": nil,
			"transcript": map[string]any{"status": "pending", "model": nil, "words_relpath": nil, "vtt_relpath": nil},
		}
		if entryOptIn {
			st["allow_remote_transcription"] = true
		}
	})
	return e
}

func invP2TxEncrypt(t *testing.T) func(dir string, m map[string]any) {
	return func(dir string, m map[string]any) {
		m["encryption"] = map[string]any{"mode": "age-scrypt-v1", "payload_relpath": "payload.json.age", "payload_sha256": strings.Repeat("0", 64)}
		if err := os.WriteFile(filepath.Join(dir, "payload.json.age"), []byte("age-encryption.org/v1 ciphertext"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func invP2TxArchiveOptIn(t *testing.T, r *invStoreRig) {
	t.Helper()
	invStoreEditJSON(t, filepath.Join(r.archDir(), "archive.json"), func(m map[string]any) {
		m["allow_remote_transcription"] = true
	})
}

func invP2TxHasOptIn(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return invP2TxFindOptIn(m)
}

// invP2TxFindOptIn reports whether "allow_remote_transcription": true appears at any depth.
func invP2TxFindOptIn(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if k == "allow_remote_transcription" && val == true {
				return true
			}
			if invP2TxFindOptIn(val) {
				return true
			}
		}
	case []any:
		for _, val := range x {
			if invP2TxFindOptIn(val) {
				return true
			}
		}
	}
	return false
}

func invP2TxStatus(r *invStoreRig, mediaID string) string {
	var s string
	_ = r.db.QueryRow(`SELECT transcript_status FROM media_assets WHERE id=?`, mediaID).Scan(&s)
	return s
}

func invP2TxJobStatus(r *invStoreRig, e invP2TxEntry) string {
	var s string
	_ = r.db.QueryRow(`SELECT status FROM jobs WHERE dedupe_key=? ORDER BY created_utc DESC, rowid DESC LIMIT 1`, "whisper:"+e.ID+":"+e.MediaID).Scan(&s)
	return s
}

// requireQueued is the rule-23 guard: each entry has a queued whisper job before the run.
func invP2TxRequireQueued(t *testing.T, tag string, r *invStoreRig, entries ...invP2TxEntry) {
	t.Helper()
	for _, e := range entries {
		if c := r.count(`SELECT COUNT(*) FROM jobs WHERE dedupe_key=? AND status='queued'`, "whisper:"+e.ID+":"+e.MediaID); c != 1 {
			t.Fatalf("[%s][RULE-23] setup: entry %s has %d queued whisper jobs after restart, want 1 (needs the §10.2 sweep for transcript status pending)", tag, e.Label, c)
		}
	}
}

var invP2TxUsernameRe = regexp.MustCompile(`\bsam\b`)
var invP2TxFilenameRe = regexp.MustCompile(`^audio\.[a-z0-9]+$`)

// invP2TxCheckBodies: what is sent is the audio, a generic file name and at
// most a language hint — never IDs, authored text or the username.
func invP2TxCheckBodies(t *testing.T, tag string, srv *invP2TxServer, all []invP2TxEntry) {
	t.Helper()
	for i, rq := range srv.all() {
		for _, e := range all {
			for _, s := range append([]string{e.ID}, e.Secrets...) {
				if bytes.Contains(rq.body, []byte(s)) {
					t.Errorf("[%s][RULE-26] transcription request %d contains %q (entry %s); only audio, a generic file name and a language hint may be sent", tag, i, s, e.Label)
				}
			}
		}
		if invP2TxUsernameRe.Match(rq.body) {
			t.Errorf("[%s][RULE-26] transcription request %d contains the owner's username", tag, i)
		}
		mt, params, err := mime.ParseMediaType(rq.contentType)
		if err != nil || mt != "multipart/form-data" {
			t.Errorf("[%s] transcription request %d has Content-Type %q; want multipart/form-data (OpenAI-compatible)", tag, i, rq.contentType)
			continue
		}
		mr := multipart.NewReader(bytes.NewReader(rq.body), params["boundary"])
		files := 0
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			if fn := p.FileName(); fn != "" {
				files++
				if !invP2TxFilenameRe.MatchString(fn) {
					t.Errorf("[%s][RULE-26] transcription request %d uploads file name %q; want a generic audio.<ext>", tag, i, fn)
				}
			}
		}
		if files != 1 {
			t.Errorf("[%s] transcription request %d has %d file parts, want 1", tag, i, files)
		}
	}
}

// ---------------------------------------------------------------------------
// T2: local or remote is decided from config, never DNS
// ---------------------------------------------------------------------------

// TestInvP2TxEndpointLocalClassification: only a literal loopback IP (or
// TRANSCRIBE_LOCAL=true) is local; every hostname, localhost included, is remote.
func TestInvP2TxEndpointLocalClassification(t *testing.T) {
	r := invStoreNewRig(t)
	c, ok := any(r.srv).(invP2TxLocalCheck)
	if !ok {
		t.Fatalf("[P2-T2] Server lacks test seam TranscribeEndpointIsLocal(rawURL string, localFlag bool) bool (SCHEMA §10.8)")
	}
	cases := []struct {
		u    string
		want bool
	}{
		{"http://127.0.0.1:9/x", true},
		{"http://[::1]:9/x", true},
		{"http://127.5.6.7/x", true},
		{"https://127.0.0.1/v1/audio/transcriptions", true},
		{"http://localhost:9/x", false},
		{"http://localhost./x", false},
		{"http://LOCALHOST:9/x", false},
		{"http://10.0.0.5/x", false},
		{"http://192.168.1.10:9000/x", false},
		{"http://169.254.169.254/x", false},
		{"https://example.com", false},
		{"http://127.0.0.1.nip.io/x", false},
		{"http://127.1/x", false},
		{"http://0x7f000001/x", false},
		{"http://whisper:9000/x", false},
	}
	nTrue := 0
	for _, tc := range cases {
		if got := c.TranscribeEndpointIsLocal(tc.u, false); got != tc.want {
			t.Errorf("[P2-T2][RULE-26] TranscribeEndpointIsLocal(%q, false) = %v, want %v (local only for a literal loopback IP)", tc.u, got, tc.want)
		} else if got {
			nTrue++
		}
		if !c.TranscribeEndpointIsLocal(tc.u, true) {
			t.Errorf("[P2-T2] TranscribeEndpointIsLocal(%q, true) = false; TRANSCRIBE_LOCAL=true makes any URL local", tc.u)
		}
	}
	if nTrue == 0 {
		t.Errorf("[P2-T2][RULE-23] no case classified as local; the table proves nothing")
	}
}

// ---------------------------------------------------------------------------
// T1: the remote gate
// ---------------------------------------------------------------------------

// TestInvP2TxRemoteGate: a remote endpoint gets audio only with the server
// switch AND the right owner's opt-in (entry opt-in for private, archive
// opt-in for family); a literal-loopback endpoint is local and needs neither;
// encrypted entries are never sent. Gated-out jobs end done with status none.
func TestInvP2TxRemoteGate(t *testing.T) {
	t.Run("switch_off", func(t *testing.T) {
		r := invStoreNewRig(t)
		srv := invP2TxNewServer(t)
		a := invP2TxPlant(t, r, "private", "OFFA", 0x10, false, nil)
		b := invP2TxPlant(t, r, "private", "OFFB", 0x11, true, nil)
		c := invP2TxPlant(t, r, "family", "OFFC", 0x12, false, nil)
		invP2TxArchiveOptIn(t, r)
		r.restart()
		s := invP2TxSeamsOf(t, "P2-T1", r.srv)
		invP2TxRequireQueued(t, "P2-T1", r, a, b, c)
		s.configure(srv.remoteURL(), false, false)
		s.runIdle(t, "P2-T1")
		if n := len(srv.all()); n != 0 {
			t.Errorf("[P2-T1][RULE-26] ALLOW_REMOTE_TRANSCRIPTION=false but the remote endpoint received %d requests (sent: %v)", n, srv.sentMarkers([]invP2TxEntry{a, b, c}))
		}
		for _, e := range []invP2TxEntry{a, b, c} {
			if st := invP2TxStatus(r, e.MediaID); st != "none" {
				t.Errorf("[P2-T1] %s: transcript status %q after a gated-out job, want \"none\"", e.Label, st)
			}
			if js := invP2TxJobStatus(r, e); js != "done" {
				t.Errorf("[P2-T1] %s: whisper job ended %q, want \"done\"", e.Label, js)
			}
		}
	})

	t.Run("switch_on_entry_opt_in", func(t *testing.T) {
		r := invStoreNewRig(t)
		srv := invP2TxNewServer(t)
		a := invP2TxPlant(t, r, "private", "ONA", 0x20, false, nil)              // private, no opt-in
		b := invP2TxPlant(t, r, "private", "ONB", 0x21, true, nil)               // private, owner opted in
		c := invP2TxPlant(t, r, "family", "ONC", 0x22, false, nil)               // family, archive not opted in
		d := invP2TxPlant(t, r, "family", "OND", 0x23, true, nil)                // family, entry opt-in doesn't count
		g := invP2TxPlant(t, r, "private", "ONG", 0x24, true, nil)               // encrypted after queueing
		h := invP2TxPlant(t, r, "private", "ONH", 0x25, true, invP2TxEncrypt(t)) // encrypted from the start
		all := []invP2TxEntry{a, b, c, d, g, h}
		r.restart()
		s := invP2TxSeamsOf(t, "P2-T1", r.srv)
		invP2TxRequireQueued(t, "P2-T1", r, a, b, c, d, g)
		if !invP2TxHasOptIn(t, filepath.Join(r.entryDir(b.ID), "entry.state.json")) {
			t.Fatalf("[P2-T1][RULE-4] restart dropped allow_remote_transcription from %s's entry.state.json", b.Label)
		}
		if c := r.count(`SELECT COUNT(*) FROM jobs WHERE dedupe_key=?`, "whisper:"+h.ID+":"+h.MediaID); c != 0 {
			t.Errorf("[P2-T1][RULE-25] an encrypted entry got a whisper job")
		}
		// Encrypt g after its job was queued; the worker must notice at send time.
		invStoreEditJSON(t, filepath.Join(r.entryDir(g.ID), "entry.json"), func(m map[string]any) { invP2TxEncrypt(t)(r.entryDir(g.ID), m) })
		r.restart()
		if n := r.count(`SELECT COUNT(*) FROM entries WHERE id=? AND encryption_mode='age-scrypt-v1'`, g.ID); n != 1 {
			t.Fatalf("[RULE-23] setup: %s is not indexed as encrypted after the on-disk edit", g.Label)
		}
		s = invP2TxSeamsOf(t, "P2-T1", r.srv)
		s.configure(srv.remoteURL(), false, true)
		s.runIdle(t, "P2-T1")

		sent := srv.sentMarkers(all)
		if sent[b.Label] != 1 {
			t.Errorf("[P2-T1][RULE-23] the opted-in private entry was sent %d times, want 1 (switch on + owner opt-in); the zero-request checks need this", sent[b.Label])
		}
		for _, e := range []invP2TxEntry{a, c, d, g, h} {
			if sent[e.Label] != 0 {
				t.Errorf("[P2-T1][RULE-26] %s was sent to the remote endpoint %d times without the right opt-in", e.Label, sent[e.Label])
			}
		}
		if n := len(srv.all()); n != sent[b.Label] {
			t.Errorf("[P2-T1][RULE-26] remote endpoint received %d requests, want exactly %d", n, sent[b.Label])
		}
		for _, e := range []invP2TxEntry{a, c, d} {
			if st := invP2TxStatus(r, e.MediaID); st != "none" {
				t.Errorf("[P2-T1] %s: transcript status %q, want \"none\"", e.Label, st)
			}
			if js := invP2TxJobStatus(r, e); js != "done" {
				t.Errorf("[P2-T1] %s: whisper job ended %q, want \"done\"", e.Label, js)
			}
		}
		if st := invP2TxStatus(r, b.MediaID); st != "ready" {
			t.Errorf("[P2-T1] %s: transcript status %q after a successful remote transcription, want \"ready\"", b.Label, st)
		}
		if st := invP2TxStatus(r, g.MediaID); st != "skipped_encrypted" {
			t.Errorf("[P2-T1][RULE-25] %s (encrypted after queueing): transcript status %q, want \"skipped_encrypted\"", g.Label, st)
		}
		if st := invP2TxStatus(r, h.MediaID); st == "ready" {
			t.Errorf("[P2-T1][RULE-25] %s (encrypted): transcript status ready", h.Label)
		}
		invP2TxCheckBodies(t, "P2-T1", srv, all)
		if n := r.assertLiveEqualsRebuilt("P2-T1"); n != 0 {
			t.Errorf("[P2-T1][RULE-2] live != rebuilt after transcription (%d rows differ); results must be in entry.state.json", n)
		}
	})

	t.Run("archive_opt_in", func(t *testing.T) {
		r := invStoreNewRig(t)
		srv := invP2TxNewServer(t)
		a := invP2TxPlant(t, r, "private", "ARA", 0x30, false, nil) // archive opt-in never covers private
		c := invP2TxPlant(t, r, "family", "ARC", 0x31, false, nil)
		invP2TxArchiveOptIn(t, r)
		r.restart()
		s := invP2TxSeamsOf(t, "P2-T1", r.srv)
		if !invP2TxHasOptIn(t, filepath.Join(r.archDir(), "archive.json")) {
			t.Fatalf("[P2-T1][RULE-4] restart dropped allow_remote_transcription from archive.json")
		}
		invP2TxRequireQueued(t, "P2-T1", r, a, c)
		s.configure(srv.remoteURL(), false, true)
		s.runIdle(t, "P2-T1")
		sent := srv.sentMarkers([]invP2TxEntry{a, c})
		if sent[c.Label] != 1 {
			t.Errorf("[P2-T1][RULE-23] the family entry in an opted-in archive was sent %d times, want 1", sent[c.Label])
		}
		if sent[a.Label] != 0 {
			t.Errorf("[P2-T1][RULE-26] a private entry was sent %d times on the archive's opt-in alone; that never covers private entries", sent[a.Label])
		}
		if st := invP2TxStatus(r, a.MediaID); st != "none" {
			t.Errorf("[P2-T1] %s: transcript status %q, want \"none\"", a.Label, st)
		}
		invP2TxCheckBodies(t, "P2-T1", srv, []invP2TxEntry{a, c})
	})

	t.Run("literal_loopback_is_local", func(t *testing.T) {
		r := invStoreNewRig(t)
		srv := invP2TxNewServer(t)
		a := invP2TxPlant(t, r, "private", "LOCA", 0x40, false, nil)
		r.restart()
		s := invP2TxSeamsOf(t, "P2-T2", r.srv)
		invP2TxRequireQueued(t, "P2-T2", r, a)
		s.configure(srv.localURL(), false, false)
		s.runIdle(t, "P2-T2")
		if sent := srv.sentMarkers([]invP2TxEntry{a}); sent[a.Label] != 1 {
			t.Errorf("[P2-T2][RULE-23] a private entry without opt-in was sent %d times to a literal-loopback (local) endpoint, want 1", sent[a.Label])
		}
		if st := invP2TxStatus(r, a.MediaID); st != "ready" {
			t.Errorf("[P2-T2] %s: transcript status %q after local transcription, want \"ready\"", a.Label, st)
		}
		invP2TxCheckBodies(t, "P2-T2", srv, []invP2TxEntry{a})
	})
}

// ---------------------------------------------------------------------------
// T3: checked when sending
// ---------------------------------------------------------------------------

// TestInvP2TxSendTimeCheck: a whisper job queued while the entry was family
// (archive opted in) sends nothing if the owner narrows it to private before
// the worker runs; the status becomes none and the job is done.
func TestInvP2TxSendTimeCheck(t *testing.T) {
	r := invStoreNewRig(t)
	srv := invP2TxNewServer(t)
	c := invP2TxPlant(t, r, "family", "STC", 0x50, false, nil) // control: stays family
	f := invP2TxPlant(t, r, "family", "STF", 0x51, false, nil) // narrowed before sending
	invP2TxArchiveOptIn(t, r)
	r.restart()
	s := invP2TxSeamsOf(t, "P2-T3", r.srv)
	invP2TxRequireQueued(t, "P2-T3", r, c, f)

	code, res := r.do("PATCH", "/entries/"+f.ID, map[string]any{"expected_revision": 1, "visibility": "private"})
	r.mustOK("narrow to private", code, res, 200)
	var vis string
	_ = r.db.QueryRow(`SELECT visibility FROM entries WHERE id=?`, f.ID).Scan(&vis)
	if vis != "private" {
		t.Fatalf("[RULE-23] setup: narrowing left visibility %q", vis)
	}

	s.configure(srv.remoteURL(), false, true)
	s.runIdle(t, "P2-T3")
	sent := srv.sentMarkers([]invP2TxEntry{c, f})
	if sent[c.Label] != 1 {
		t.Errorf("[P2-T3][RULE-23] the control family entry was sent %d times, want 1", sent[c.Label])
	}
	if sent[f.Label] != 0 {
		t.Errorf("[P2-T3][RULE-26] the entry narrowed to private after queueing was sent %d times; the gate is checked under the entry lock immediately before sending", sent[f.Label])
	}
	if st := invP2TxStatus(r, f.MediaID); st != "none" {
		t.Errorf("[P2-T3] narrowed entry: transcript status %q, want \"none\"", st)
	}
	if js := invP2TxJobStatus(r, f); js != "done" {
		t.Errorf("[P2-T3] narrowed entry: whisper job ended %q, want \"done\"", js)
	}
}

// ---------------------------------------------------------------------------
// T4: the per-entry opt-in is never copied to a shared copy
// ---------------------------------------------------------------------------

// TestInvP2TxOptInNotInheritedByShare: sharing (and re-sharing) a private
// entry whose owner opted in never writes allow_remote_transcription into the
// shared copy's entry.state.json.
func TestInvP2TxOptInNotInheritedByShare(t *testing.T) {
	r := invStoreNewRig(t)
	src := r.mustCreate(map[string]any{"visibility": "private", "title": "t4 source"})
	srcState := filepath.Join(r.entryDir(src), "entry.state.json")
	optIn := func() {
		invStoreEditJSON(t, srcState, func(st map[string]any) { st["allow_remote_transcription"] = true })
	}
	optIn()

	code, res := r.do("POST", "/entries/"+src+"/share", map[string]any{"expected_revision": 1})
	r.mustOK("share", code, res, 201)
	cp, _ := res["id"].(string)
	if !invP2TxHasOptIn(t, srcState) {
		t.Fatalf("[P2-T4][RULE-23] the source lost its opt-in during the share; the check below would be vacuous")
	}
	if invP2TxHasOptIn(t, filepath.Join(r.entryDir(cp), "entry.state.json")) {
		t.Errorf("[P2-T4][RULE-26] the shared copy's entry.state.json has allow_remote_transcription true; the owner's opt-in is never copied")
	}

	// Re-share after a new revision of the source (ReviseSharedCopy).
	code, res = r.do("PATCH", "/entries/"+src, map[string]any{"expected_revision": 1, "title": "t4 source v2"})
	r.mustOK("revise source", code, res, 200)
	optIn()
	code, res = r.do("POST", "/entries/"+src+"/share", map[string]any{"expected_revision": 2})
	r.mustOK("re-share", code, res, 200, 201)
	var copies []string
	rows, err := r.db.Query(`SELECT id FROM entries WHERE shared_from_entry_id=?`, src)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		copies = append(copies, id)
	}
	rows.Close()
	sort.Strings(copies)
	if len(copies) == 0 {
		t.Fatalf("[P2-T4][RULE-23] no shared copy indexed for the source")
	}
	for _, id := range copies {
		if invP2TxHasOptIn(t, filepath.Join(r.entryDir(id), "entry.state.json")) {
			t.Errorf("[P2-T4][RULE-26] after a re-share, copy %s's entry.state.json has allow_remote_transcription true", id)
		}
	}
}
