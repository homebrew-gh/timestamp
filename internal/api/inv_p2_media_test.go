package api

// Phase 2 target tests for media streaming (SCHEMA.md §10.6, INVARIANTS.md
// rules 8, 21, 23 and 27). Local media can't be created through the API until
// uploads exist, so these tests plant it on disk the way an attach would leave
// it (entry.json media item + file + entry.state.json derived paths), restart
// so the startup reconcile indexes it, and prove the media_assets rows exist
// before testing the routes. Today every test fails at its first owner request
// because the /api/v1/media routes are not registered.
//
// Every top-level identifier here starts with invP2Media / TestInvP2Media.
// The raw-request and comparison helpers (invP2UpSend, invP2UpSame, …) are
// shared with inv_p2_uploads_test.go.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	// invP2MediaMissingID has the shape of a server-assigned media ID and is never planted.
	invP2MediaMissingID = "0195a8b3-dead-7000-8000-00000000beef"
	invP2MediaCSP       = "sandbox; default-src 'none'"
	invP2MediaNoStore   = "private, no-store"
	invP2MediaNoCache   = "private, no-cache"
	invP2MediaDownload  = `attachment; filename="media"`
)

// invP2MediaRoutes are the five media routes plus the bad-parameter variant.
var invP2MediaRoutes = []string{"/original", "/proxy", "/thumb", "/thumb?w=999", "/words.json", "/captions.vtt"}

type invP2MediaEnv struct {
	t     *testing.T
	r     *invStoreRig
	alex  string // contributor in family
	bob   string // contributor in family
	carol string // member of otherarch only: an outsider to family
}

// invP2MediaItem is one planted media item and its files.
type invP2MediaItem struct {
	name    string
	entryID string
	mediaID string
	ext     string
	mime    string
	data    []byte
	derived map[string][]byte // route -> bytes, for each derived file planted
}

func invP2MediaSetup(t *testing.T) *invP2MediaEnv {
	t.Helper()
	r := invStoreNewRig(t)
	e := &invP2MediaEnv{t: t, r: r}
	var code int
	if code, e.alex = r.inviteMember("alex"); e.alex == "" {
		t.Fatalf("setup: invite alex -> %d", code)
	}
	if code, e.bob = r.inviteMember("bob"); e.bob == "" {
		t.Fatalf("setup: invite bob -> %d", code)
	}
	code, res := r.doRoot(r.tok, "POST", "/api/v1/archives", map[string]any{"slug": "otherarch", "title": "Other", "kind": "family"})
	r.mustOK("create archive otherarch", code, res, 201)
	code, inv := r.doRoot(r.tok, "POST", "/api/v1/archives/otherarch/invitations", map[string]any{"role": "contributor", "email": "carol@example.com"})
	r.mustOK("invite carol", code, inv, 201)
	code, acc := r.doRoot("", "POST", "/api/v1/invitations/accept", map[string]any{
		"token": inv["token"], "username": "carol", "display_name": "carol", "password": "carol-secret-pass-123",
	})
	r.mustOK("accept carol", code, acc, 201)
	sess, _ := acc["session"].(map[string]any)
	e.carol, _ = sess["token"].(string)
	if e.carol == "" {
		t.Fatalf("setup: carol got no session token: %v", acc)
	}
	return e
}

// newEntry creates an entry through the API as tok and returns its ID.
func (e *invP2MediaEnv) newEntry(tok, visibility, typ, title string) string {
	e.t.Helper()
	code, res := e.r.doAs(tok, "POST", "/entries", invStoreEntry(map[string]any{"type": typ, "visibility": visibility, "title": title}))
	if code != 201 {
		e.t.Fatalf("setup: create %s entry %q -> %d %v", visibility, title, code, res)
	}
	return res["id"].(string)
}

// invP2MediaMP4 is the start of an ISO BMFF file (ftyp box), enough for magic-byte detection.
func invP2MediaMP4(tag byte) []byte {
	b := []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 2, 0, 'i', 's', 'o', 'm', 'm', 'p', '4', '1'}
	return append(b, bytes.Repeat([]byte{tag}, 64)...)
}

// invP2MediaDerived builds a full set of derived files (proxy, thumbnails, words, captions).
func invP2MediaDerived(t *testing.T, seed uint8) map[string][]byte {
	return map[string][]byte{
		"/proxy":        invP2MediaMP4(seed),
		"/thumb":        invP2UpJPEG(t, seed+1),
		"/thumb?w=1080": invP2UpJPEG(t, seed+2),
		"/words.json":   []byte(fmt.Sprintf(`[{"word":"hello","start":0.0,"end":0.4},{"word":"w%d","start":0.5,"end":0.9}]`, seed)),
		"/captions.vtt": []byte(fmt.Sprintf("WEBVTT\n\n00:00.000 --> 00:01.000\nhello %d\n", seed)),
	}
}

var invP2MediaDerivedFiles = map[string]string{
	"/proxy":        "proxy.mp4",
	"/thumb":        "thumb_400.jpg",
	"/thumb?w=1080": "thumb_1080.jpg",
	"/words.json":   "transcript.words.json",
	"/captions.vtt": "captions.vtt",
}

// plant writes its original file (and derived files) into its entry folder,
// adds the media item to entry.json and the derived paths to
// entry.state.json, then applies edit to entry.json. It does not restart.
func (e *invP2MediaEnv) plant(it *invP2MediaItem, edit func(m map[string]any)) {
	e.t.Helper()
	dir := e.r.entryDir(it.entryID)
	mdir := filepath.Join(dir, "media", it.mediaID)
	if err := os.MkdirAll(mdir, 0o755); err != nil {
		e.t.Fatal(err)
	}
	orig := "media/" + it.mediaID + "/original." + it.ext
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(orig)), it.data, 0o644); err != nil {
		e.t.Fatal(err)
	}
	invStoreEditJSON(e.t, filepath.Join(dir, "entry.json"), func(m map[string]any) {
		m["media"] = []any{map[string]any{
			"id": it.mediaID, "role": "primary", "origin": "local", "external_ref": nil,
			"original_relpath": orig, "mime": it.mime, "bytes": len(it.data), "sha256": invP2UpSHA(it.data),
			"duration_sec": nil, "width": nil, "height": nil, "capture_note": nil,
		}}
		if edit != nil {
			edit(m)
		}
	})
	if len(it.derived) == 0 {
		return
	}
	rel := func(route string) any {
		if _, ok := it.derived[route]; !ok {
			return nil
		}
		p := "media/" + it.mediaID + "/" + invP2MediaDerivedFiles[route]
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(p)), it.derived[route], 0o644); err != nil {
			e.t.Fatal(err)
		}
		return p
	}
	ms := map[string]any{
		"proxy_relpath":      rel("/proxy"),
		"thumb_400_relpath":  rel("/thumb"),
		"thumb_1080_relpath": rel("/thumb?w=1080"),
		"transcript": map[string]any{
			"status": "ready", "model": "test-model",
			"words_relpath": rel("/words.json"), "vtt_relpath": rel("/captions.vtt"),
		},
	}
	if _, ok := it.derived["/words.json"]; !ok {
		ms["transcript"] = map[string]any{"status": "none", "model": nil, "words_relpath": nil, "vtt_relpath": nil}
	}
	sp := filepath.Join(dir, "entry.state.json")
	if _, err := os.Stat(sp); err != nil {
		b, _ := json.MarshalIndent(map[string]any{
			"entry_id": it.entryID, "for_revision": 1, "media": map[string]any{it.mediaID: ms},
			"ots":        map[string]any{"status": "none", "stamped_sha256": "", "proof_relpath": nil, "btc_block": nil, "verified_utc": nil},
			"world_pins": []any{},
		}, "", "  ")
		if err := os.WriteFile(sp, b, 0o644); err != nil {
			e.t.Fatal(err)
		}
		return
	}
	invStoreEditJSON(e.t, sp, func(m map[string]any) {
		media, _ := m["media"].(map[string]any)
		if media == nil {
			media = map[string]any{}
		}
		media[it.mediaID] = ms
		m["media"] = media
	})
}

// restartAndGuard restarts (startup reconcile) and proves every planted item
// is indexed with its derived paths. A failure here is a setup problem (the
// planting didn't index), not the media feature.
func (e *invP2MediaEnv) restartAndGuard(items ...*invP2MediaItem) {
	e.t.Helper()
	if w := e.r.restart(); len(w) > 0 {
		e.t.Logf("startup warnings after planting media: %v", w)
	}
	for _, it := range items {
		var entryID string
		var orig, proxy, t400, t1080, words, vtt *string
		err := e.r.db.QueryRow(`SELECT entry_id, original_relpath, proxy_relpath, thumb_400_relpath, thumb_1080_relpath, words_relpath, vtt_relpath FROM media_assets WHERE id = ?`, it.mediaID).
			Scan(&entryID, &orig, &proxy, &t400, &t1080, &words, &vtt)
		if err != nil || entryID != it.entryID {
			e.t.Fatalf("[SETUP, not the feature] [RULE-23] planted media %s (%s) is not indexed in media_assets after restart (entry %q, err %v); the test can't prove anything", it.name, it.mediaID, entryID, err)
		}
		if orig == nil || *orig != "media/"+it.mediaID+"/original."+it.ext {
			e.t.Fatalf("[SETUP, not the feature] planted media %s: media_assets.original_relpath = %v", it.name, orig)
		}
		got := map[string]*string{"/proxy": proxy, "/thumb": t400, "/thumb?w=1080": t1080, "/words.json": words, "/captions.vtt": vtt}
		for route := range invP2MediaDerivedFiles {
			_, want := it.derived[route]
			if want != (got[route] != nil) {
				e.t.Fatalf("[SETUP, not the feature] planted media %s: media_assets path for %s is %v, planted %v", it.name, route, got[route], want)
			}
		}
	}
}

func (e *invP2MediaEnv) get(tok, mediaID, route string, hdr map[string]string) invP2UpResp {
	e.t.Helper()
	return invP2UpSend(e.t, e.r.ts.Client(), "GET", e.r.ts.URL+"/api/v1/media/"+mediaID+route, tok, hdr, nil)
}

// checkHeaders asserts the §10.6 headers every media response carries.
func invP2MediaCheckHeaders(t *testing.T, what string, res invP2UpResp, wantCache string) {
	t.Helper()
	if v := res.hdr.Get("X-Content-Type-Options"); v != "nosniff" {
		t.Errorf("[P2-M2] [§10.6] %s: X-Content-Type-Options %q, want nosniff", what, v)
	}
	if v := res.hdr.Get("Content-Security-Policy"); v != invP2MediaCSP {
		t.Errorf("[P2-M2] [§10.6] %s: Content-Security-Policy %q, want %q", what, v, invP2MediaCSP)
	}
	vary := map[string]bool{}
	for _, v := range res.hdr.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			vary[strings.ToLower(strings.TrimSpace(part))] = true
		}
	}
	if !vary["authorization"] || !vary["cookie"] {
		t.Errorf("[P2-M1] [§10.6] %s: Vary %q, want it to include Authorization and Cookie", what, res.hdr.Values("Vary"))
	}
	cc := strings.Join(res.hdr.Values("Cache-Control"), ", ")
	if strings.Contains(strings.ToLower(cc), "public") {
		t.Errorf("[P2-M1] [RULE-27] %s: Cache-Control %q contains public", what, cc)
	}
	if wantCache != "" && cc != wantCache {
		t.Errorf("[P2-M1] [§10.6] %s: Cache-Control %q, want %q", what, cc, wantCache)
	}
}

// wantBytes asserts a 200 with exactly want as the body.
func invP2MediaWantBytes(t *testing.T, tag, what string, res invP2UpResp, want []byte) bool {
	t.Helper()
	if res.code != 200 || !bytes.Equal(res.body, want) {
		t.Errorf("%s %s -> %s (%d bytes), want 200 with the %d planted bytes", tag, what, res, len(res.body), len(want))
		return false
	}
	return true
}

// TestInvP2MediaOwnerHeadersAndRange: the visible case serves exact bytes with
// nosniff, the sandbox CSP, Vary and the right never-public Cache-Control, and
// honours Range.
func TestInvP2MediaOwnerHeadersAndRange(t *testing.T) {
	e := invP2MediaSetup(t)
	fam := &invP2MediaItem{name: "family photo", entryID: e.newEntry(e.r.tok, "family", "photo", "fam"), mediaID: "0195a8b3-6000-7000-8000-000000000601",
		ext: "jpg", mime: "image/jpeg", data: invP2UpJPEG(t, 61), derived: map[string][]byte{"/thumb": invP2UpJPEG(t, 62), "/thumb?w=1080": invP2UpJPEG(t, 63)}}
	priv := &invP2MediaItem{name: "private photo", entryID: e.newEntry(e.r.tok, "private", "photo", "priv"), mediaID: "0195a8b3-6000-7000-8000-000000000602",
		ext: "jpg", mime: "image/jpeg", data: invP2UpJPEG(t, 64)}
	e.plant(fam, nil)
	e.plant(priv, nil)
	e.restartAndGuard(fam, priv)

	res := e.get(e.r.tok, fam.mediaID, "/original", nil)
	if res.code != 200 {
		t.Fatalf("[P2-M1] [§10.6] [RULE-23] owner GET /api/v1/media/{id}/original of a family photo -> %s, want 200 with the planted bytes", res)
	}
	invP2MediaWantBytes(t, "[§10.6]", "owner GET family /original", res, fam.data)
	invP2MediaCheckHeaders(t, "owner GET family /original", res, invP2MediaNoCache)
	if ct := res.hdr.Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("[P2-M3] owner GET family /original: Content-Type %q, want image/jpeg", ct)
	}
	if ar := res.hdr.Get("Accept-Ranges"); ar != "bytes" {
		t.Errorf("[§8 media] owner GET /original: Accept-Ranges %q, want bytes", ar)
	}

	for _, route := range []string{"/thumb", "/thumb?w=400", "/thumb?w=1080"} {
		want := fam.derived["/thumb"]
		if route == "/thumb?w=1080" {
			want = fam.derived["/thumb?w=1080"]
		}
		res := e.get(e.r.tok, fam.mediaID, route, nil)
		invP2MediaWantBytes(t, "[§10.6]", "owner GET family "+route, res, want)
		invP2MediaCheckHeaders(t, "owner GET family "+route, res, invP2MediaNoCache)
	}

	alexRes := e.get(e.alex, fam.mediaID, "/original", nil)
	invP2MediaWantBytes(t, "[§10.6] [RULE-23]", "member alex GET family /original", alexRes, fam.data)
	invP2MediaCheckHeaders(t, "member alex GET family /original", alexRes, invP2MediaNoCache)

	pres := e.get(e.r.tok, priv.mediaID, "/original", nil)
	invP2MediaWantBytes(t, "[§10.6]", "owner GET private /original", pres, priv.data)
	invP2MediaCheckHeaders(t, "owner GET private /original", pres, invP2MediaNoStore)

	rg := e.get(e.r.tok, fam.mediaID, "/original", map[string]string{"Range": "bytes=0-3"})
	wantCR := "bytes 0-3/" + strconv.Itoa(len(fam.data))
	if rg.code != 206 || rg.hdr.Get("Content-Range") != wantCR || !bytes.Equal(rg.body, fam.data[:4]) {
		t.Errorf("[§10.6] owner GET /original Range bytes=0-3 -> %d Content-Range %q body %x, want 206 %q %x", rg.code, rg.hdr.Get("Content-Range"), rg.body, wantCR, fam.data[:4])
	}
	invP2MediaCheckHeaders(t, "owner ranged GET family /original", rg, invP2MediaNoCache)
	prg := e.get(e.r.tok, priv.mediaID, "/original", map[string]string{"Range": "bytes=0-3"})
	if prg.code != 206 || !bytes.Equal(prg.body, priv.data[:4]) {
		t.Errorf("[§10.6] owner GET private /original Range bytes=0-3 -> %d body %x, want 206 %x", prg.code, prg.body, priv.data[:4])
	}
	invP2MediaCheckHeaders(t, "owner ranged GET private /original", prg, invP2MediaNoStore)
	bad := e.get(e.r.tok, fam.mediaID, "/original", map[string]string{"Range": "bytes=" + strconv.Itoa(len(fam.data)+10) + "-"})
	if bad.code != 416 {
		t.Errorf("[§10.6] owner GET /original with an unsatisfiable Range -> %s, want 416", bad)
	}
	invP2MediaCheckHeaders(t, "owner unsatisfiable-range GET family /original", bad, "")
}

// TestInvP2MediaHiddenEqualsMissing: every media route answers exactly as
// reading the entry would, with one byte-identical 404 (rules 8, 21, 27),
// authorization before parameters, and "not generated" = missing.
func TestInvP2MediaHiddenEqualsMissing(t *testing.T) {
	e := invP2MediaSetup(t)
	priv := &invP2MediaItem{name: "sam's private video", entryID: e.newEntry(e.r.tok, "private", "video", "priv"), mediaID: "0195a8b3-7000-7000-8000-000000000701",
		ext: "mp4", mime: "video/mp4", data: invP2MediaMP4(71), derived: invP2MediaDerived(t, 71)}
	fam := &invP2MediaItem{name: "sam's family video", entryID: e.newEntry(e.r.tok, "family", "video", "fam"), mediaID: "0195a8b3-7000-7000-8000-000000000702",
		ext: "mp4", mime: "video/mp4", data: invP2MediaMP4(72), derived: invP2MediaDerived(t, 72)}
	fc := &invP2MediaItem{name: "sam's fail-closed family video", entryID: e.newEntry(e.r.tok, "family", "video", "fc"), mediaID: "0195a8b3-7000-7000-8000-000000000703",
		ext: "mp4", mime: "video/mp4", data: invP2MediaMP4(73), derived: invP2MediaDerived(t, 73)}
	thumbsOnly := &invP2MediaItem{name: "sam's family photo with thumbnails, no proxy or transcript", entryID: e.newEntry(e.r.tok, "family", "photo", "thumbs"), mediaID: "0195a8b3-7000-7000-8000-000000000704",
		ext: "jpg", mime: "image/jpeg", data: invP2UpJPEG(t, 74), derived: map[string][]byte{"/thumb": invP2UpJPEG(t, 75), "/thumb?w=1080": invP2UpJPEG(t, 76)}}
	e.plant(priv, nil)
	e.plant(fam, nil)
	// An unlock the server can't parse: owner-only everywhere (SCHEMA §6, rule 21).
	e.plant(fc, func(m map[string]any) { m["unlock"] = map[string]any{"at_utc": "01/01/2099 00:00"} })
	e.plant(thumbsOnly, nil)
	e.restartAndGuard(priv, fam, fc, thumbsOnly)

	// Setup guard: the fail-closed entry really is owner-only through the entry routes today.
	if code, _ := e.r.do("GET", "/entries/"+fc.entryID, nil); code != 200 {
		t.Fatalf("[SETUP, not the feature] owner GET of the fail-closed entry -> %d, want 200", code)
	}
	c1, b1 := e.r.doAs(e.alex, "GET", "/entries/"+fc.entryID, nil)
	c2, b2 := e.r.doAs(e.alex, "GET", "/entries/"+invPrivFakeEntryID, nil)
	if c1 != c2 || fmt.Sprint(b1) != fmt.Sprint(b2) {
		t.Fatalf("[SETUP, not the feature] alex GET of the fail-closed entry -> %d %v, missing -> %d %v; the planted unlock didn't make it owner-only", c1, b1, c2, b2)
	}

	// Coverage guard (rule 23): the owner gets every route of every target, so
	// "everything 404s" can't pass the parity checks below.
	first := e.get(e.r.tok, fam.mediaID, "/original", nil)
	if first.code != 200 {
		t.Fatalf("[RULE-23] [P2-M1] owner GET /api/v1/media/{id}/original of a visible family video -> %s, want 200; the hidden==missing checks would pass vacuously", first)
	}
	owner := []struct {
		it    *invP2MediaItem
		cache string
	}{{priv, invP2MediaNoStore}, {fam, invP2MediaNoCache}, {fc, invP2MediaNoStore}}
	visible := 0
	for _, o := range owner {
		for _, route := range append([]string{"/thumb?w=400", "/thumb?w=1080"}, invP2MediaRoutes...) {
			res := e.get(e.r.tok, o.it.mediaID, route, nil)
			what := "owner sam GET " + route + " of " + o.it.name
			switch route {
			case "/thumb?w=999":
				if res.code != 400 {
					t.Errorf("[§10.6] %s -> %s, want 400 (authorized, then a bad parameter)", what, res)
				}
			case "/original":
				if invP2MediaWantBytes(t, "[RULE-23] [§10.6]", what, res, o.it.data) {
					visible++
				}
			case "/thumb?w=400":
				if invP2MediaWantBytes(t, "[RULE-23] [§10.6]", what, res, o.it.derived["/thumb"]) {
					visible++
				}
			default:
				if invP2MediaWantBytes(t, "[RULE-23] [§10.6]", what, res, o.it.derived[route]) {
					visible++
				}
			}
			invP2MediaCheckHeaders(t, what, res, o.cache)
		}
	}
	if visible < 3*7 {
		t.Errorf("[RULE-23] only %d of %d owner media requests were served; the parity checks below prove nothing without them", visible, 3*7)
	}

	// The one 404, as each caller sees a media ID that doesn't exist.
	callers := map[string]string{"alex (contributor)": e.alex, "carol (non-member)": e.carol, "sam (owner)": e.r.tok}
	missing := map[string]map[string]invP2UpResp{}
	for name, tok := range callers {
		missing[name] = map[string]invP2UpResp{}
		for _, route := range invP2MediaRoutes {
			res := e.get(tok, invP2MediaMissingID, route, nil)
			missing[name][route] = res
			if !invP2UpIsNotFound(res) {
				t.Errorf("[RULE-8] [§10.6] %s GET %s of a missing media ID -> %s, want 404 {\"error\":\"not found\"}", name, route, res)
			}
		}
	}

	type cell struct {
		caller  string
		it      *invP2MediaItem
		finding string
	}
	cells := []cell{
		{"alex (contributor)", priv, "[RULE-8]"},
		{"carol (non-member)", priv, "[RULE-8]"},
		{"carol (non-member)", fam, "[RULE-8]"},
		{"carol (non-member)", thumbsOnly, "[RULE-8]"},
		{"alex (contributor)", fc, "[RULE-21]"},
		{"carol (non-member)", fc, "[RULE-21]"},
	}
	ran := 0
	for _, c := range cells {
		for _, route := range invP2MediaRoutes {
			hidden := e.get(callers[c.caller], c.it.mediaID, route, nil)
			if ok, diff := invP2UpSame(hidden, missing[c.caller][route]); !ok {
				t.Errorf("%s [RULE-27] %s GET %s of %s differs from a missing media ID: %s", c.finding, c.caller, route, c.it.name, diff)
			}
			ran++
		}
	}
	if want := len(cells) * len(invP2MediaRoutes); ran < want {
		t.Errorf("[RULE-23] media hidden==missing sweep ran %d cells, its tables list %d", ran, want)
	}

	// Visible family media without a proxy or transcript: those routes are the
	// same 404 as missing; /thumb works; /thumb?w=999 is 400.
	alexMissing := missing["alex (contributor)"]
	if res := e.get(e.alex, thumbsOnly.mediaID, "/thumb", nil); !invP2MediaWantBytes(t, "[RULE-23] [§10.6]", "alex GET /thumb of "+thumbsOnly.name, res, thumbsOnly.derived["/thumb"]) {
		t.Errorf("[RULE-23] the not-generated checks below need the visible /thumb to work")
	}
	if res := e.get(e.alex, thumbsOnly.mediaID, "/thumb?w=999", nil); res.code != 400 {
		t.Errorf("[§10.6] alex GET /thumb?w=999 of visible family media -> %s, want 400 (authorization first, then the parameter)", res)
	}
	for _, route := range []string{"/proxy", "/words.json", "/captions.vtt"} {
		res := e.get(e.alex, thumbsOnly.mediaID, route, nil)
		if ok, diff := invP2UpSame(res, alexMissing[route]); !ok {
			t.Errorf("[RULE-8] [§10.6] alex GET %s of visible media with no such file generated differs from a missing media ID: %s", route, diff)
		}
	}
	for _, route := range invP2MediaRoutes {
		res := e.get(e.alex, fam.mediaID, route, nil)
		if route == "/thumb?w=999" {
			if res.code != 400 {
				t.Errorf("[§10.6] alex GET /thumb?w=999 of %s -> %s, want 400", fam.name, res)
			}
			continue
		}
		want := fam.data
		if route != "/original" {
			want = fam.derived[route]
		}
		invP2MediaWantBytes(t, "[RULE-23] [§10.6]", "alex GET "+route+" of "+fam.name, res, want)
	}
}

// TestInvP2MediaTypeFromBytes: the served type comes from the file's bytes and
// must agree with its extension; the stored mime is never trusted (M3).
func TestInvP2MediaTypeFromBytes(t *testing.T) {
	e := invP2MediaSetup(t)
	jpg := invP2UpJPEG(t, 81)
	items := []struct {
		it     *invP2MediaItem
		inline string // expected Content-Type when served inline; "" means a download
		why    string
	}{
		{&invP2MediaItem{name: "HTML named original.jpg", mediaID: "0195a8b3-8000-7000-8000-000000000801", ext: "jpg", mime: "image/jpeg",
			data: []byte("<html><script>alert(1)</script></html>")}, "", "bytes are HTML"},
		{&invP2MediaItem{name: "SVG named original.jpg", mediaID: "0195a8b3-8000-7000-8000-000000000802", ext: "jpg", mime: "image/jpeg",
			data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)}, "", "bytes are SVG"},
		{&invP2MediaItem{name: "real JPEG", mediaID: "0195a8b3-8000-7000-8000-000000000803", ext: "jpg", mime: "image/jpeg",
			data: jpg}, "image/jpeg", "JPEG bytes, .jpg"},
		{&invP2MediaItem{name: "real JPEG with stored mime text/html", mediaID: "0195a8b3-8000-7000-8000-000000000804", ext: "jpg", mime: "text/html",
			data: invP2UpJPEG(t, 82)}, "image/jpeg", "the stored mime is never trusted"},
		{&invP2MediaItem{name: "real JPEG named original.png", mediaID: "0195a8b3-8000-7000-8000-000000000805", ext: "png", mime: "image/png",
			data: invP2UpJPEG(t, 83)}, "", "bytes and extension disagree"},
	}
	var planted []*invP2MediaItem
	for i, c := range items {
		c.it.entryID = e.newEntry(e.r.tok, "family", "photo", fmt.Sprintf("type-%d", i))
		e.plant(c.it, nil)
		planted = append(planted, c.it)
	}
	e.restartAndGuard(planted...)

	for i, c := range items {
		res := e.get(e.r.tok, c.it.mediaID, "/original", nil)
		what := "owner GET /original of " + c.it.name
		if i == 0 && res.code != 200 {
			t.Fatalf("[P2-M3] [RULE-23] %s -> %s, want 200 served as a download (application/octet-stream, %s)", what, res, invP2MediaDownload)
		}
		invP2MediaWantBytes(t, "[P2-M3] [RULE-23]", what, res, c.it.data)
		invP2MediaCheckHeaders(t, what, res, invP2MediaNoCache)
		ct, cd := res.hdr.Get("Content-Type"), res.hdr.Get("Content-Disposition")
		if c.inline == "" {
			if ct != "application/octet-stream" || cd != invP2MediaDownload {
				t.Errorf("[P2-M3] [RULE-27] %s (%s): Content-Type %q Content-Disposition %q, want application/octet-stream and %s", what, c.why, ct, cd, invP2MediaDownload)
			}
		} else {
			if ct != c.inline || strings.Contains(strings.ToLower(cd), "attachment") {
				t.Errorf("[P2-M3] [RULE-27] %s (%s): Content-Type %q Content-Disposition %q, want %s served inline", what, c.why, ct, cd, c.inline)
			}
		}
		if strings.Contains(strings.ToLower(ct), "html") || strings.Contains(strings.ToLower(ct), "svg") || strings.Contains(strings.ToLower(ct), "xml") {
			t.Errorf("[P2-M3] [RULE-27] %s: served as %q; scriptable types are never served", what, ct)
		}
	}
}

// TestInvP2MediaEncryptedOriginalOnly: for an encrypted entry the owner gets
// the ciphertext original only; derived routes are the same 404 as missing even
// when derived files exist; nobody else gets anything (rules 8, 27).
func TestInvP2MediaEncryptedOriginalOnly(t *testing.T) {
	e := invP2MediaSetup(t)
	cipher := append([]byte("age-encryption.org/v1\n-> scrypt c2FsdHNhbHRzYWx0 18\nAAAA\n--- BBBB\n"), bytes.Repeat([]byte{0x9c}, 96)...)
	enc := &invP2MediaItem{name: "alex's encrypted private entry", entryID: e.newEntry(e.alex, "private", "photo", "enc"), mediaID: "0195a8b3-9000-7000-8000-000000000901",
		ext: "age", mime: "image/jpeg", data: cipher, derived: invP2MediaDerived(t, 91)}
	payload := []byte("age-encryption.org/v1\n-> scrypt payload\n--- CCCC\n\x01\x02\x03")
	e.plant(enc, func(m map[string]any) {
		m["encryption"] = map[string]any{"mode": "age-scrypt-v1", "payload_relpath": "payload.json.age", "payload_sha256": invP2UpSHA(payload)}
		m["title"] = nil
		m["body"] = nil
	})
	if err := os.WriteFile(filepath.Join(e.r.entryDir(enc.entryID), "payload.json.age"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	e.restartAndGuard(enc)
	var mode string
	_ = e.r.db.QueryRow(`SELECT encryption_mode FROM entries WHERE id = ?`, enc.entryID).Scan(&mode)
	if mode != "age-scrypt-v1" {
		t.Fatalf("[SETUP, not the feature] planted encrypted entry indexed with encryption_mode %q, want age-scrypt-v1", mode)
	}
	if code, res := e.r.doAs(e.alex, "GET", "/entries/"+enc.entryID, nil); code != 200 {
		t.Fatalf("[SETUP, not the feature] owner alex GET of the encrypted entry -> %d %v, want 200", code, res)
	}

	res := e.get(e.alex, enc.mediaID, "/original", nil)
	if res.code != 200 {
		t.Fatalf("[RULE-23] [§10.6] owner GET /api/v1/media/{id}/original of an encrypted entry -> %s, want 200 with the ciphertext", res)
	}
	invP2MediaWantBytes(t, "[§10.6]", "owner GET /original of the encrypted entry", res, cipher)
	invP2MediaCheckHeaders(t, "owner GET /original of the encrypted entry", res, invP2MediaNoStore)
	if ct, cd := res.hdr.Get("Content-Type"), res.hdr.Get("Content-Disposition"); ct != "application/octet-stream" || cd != invP2MediaDownload {
		t.Errorf("[P2-M3] owner GET /original of the encrypted entry: Content-Type %q Content-Disposition %q, want application/octet-stream and %s (age isn't in the type table; the stored mime image/jpeg is never trusted)", ct, cd, invP2MediaDownload)
	}

	callers := []struct{ name, tok string }{{"alex (owner)", e.alex}, {"sam (admin, archive owner)", e.r.tok}, {"bob (contributor)", e.bob}}
	ran := 0
	for _, c := range callers {
		for _, route := range append([]string{"/thumb?w=1080"}, invP2MediaRoutes...) {
			if c.tok == e.alex && route == "/original" {
				continue
			}
			got := e.get(c.tok, enc.mediaID, route, nil)
			missing := e.get(c.tok, invP2MediaMissingID, route, nil)
			if !invP2UpIsNotFound(missing) {
				t.Errorf("[RULE-8] [§10.6] %s GET %s of a missing media ID -> %s, want 404 {\"error\":\"not found\"}", c.name, route, missing)
			}
			if ok, diff := invP2UpSame(got, missing); !ok {
				t.Errorf("[RULE-8] [RULE-27] [§10.6] %s GET %s of the encrypted entry's media differs from a missing media ID: %s", c.name, route, diff)
			}
			ran++
		}
	}
	if want := len(callers)*(len(invP2MediaRoutes)+1) - 1; ran < want {
		t.Errorf("[RULE-23] encrypted-media sweep ran %d cells, its tables list %d", ran, want)
	}
}

// TestInvP2MediaCrossArchiveTokenBypass: a token restricted to one archive
// must receive byte-identical 404 for media belonging to another archive that
// the same user belongs to (SCHEMA §10.6, INVARIANTS rules 8, 27).
func TestInvP2MediaCrossArchiveTokenBypass(t *testing.T) {
	e := invP2MediaSetup(t)
	var famArchID, otherArchID string
	if err := e.r.db.QueryRow(`SELECT id FROM archives WHERE slug = 'family'`).Scan(&famArchID); err != nil {
		t.Fatal(err)
	}
	if err := e.r.db.QueryRow(`SELECT id FROM archives WHERE slug = 'otherarch'`).Scan(&otherArchID); err != nil {
		t.Fatal(err)
	}
	code, res := e.r.doRoot(e.r.tok, "POST", "/api/v1/archives/otherarch/entries", invStoreEntry(map[string]any{"type": "video", "visibility": "family", "title": "other media"}))
	e.r.mustOK("create entry in otherarch", code, res, 201)
	entryID := res["id"].(string)
	var relpath string
	if err := e.r.db.QueryRow(`SELECT manifest_relpath FROM entries WHERE id = ?`, entryID).Scan(&relpath); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(filepath.Join(e.r.dataDir, "archives", "otherarch", filepath.FromSlash(relpath)))
	it := &invP2MediaItem{
		name:    "otherarch family video",
		entryID: entryID,
		mediaID: "0195a8b3-9000-7000-8000-000000000955",
		ext:     "mp4",
		mime:    "video/mp4",
		data:    invP2MediaMP4(41),
		derived: invP2MediaDerived(t, 42),
	}
	mdir := filepath.Join(dir, "media", it.mediaID)
	if err := os.MkdirAll(mdir, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "media/" + it.mediaID + "/original." + it.ext
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(orig)), it.data, 0o644); err != nil {
		t.Fatal(err)
	}
	invStoreEditJSON(t, filepath.Join(dir, "entry.json"), func(m map[string]any) {
		m["media"] = []any{map[string]any{
			"id": it.mediaID, "role": "primary", "origin": "local", "external_ref": nil,
			"original_relpath": orig, "mime": it.mime, "bytes": len(it.data), "sha256": invP2UpSHA(it.data),
			"duration_sec": nil, "width": nil, "height": nil, "capture_note": nil,
		}}
	})
	rel := func(route string) any {
		p := "media/" + it.mediaID + "/" + invP2MediaDerivedFiles[route]
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(p)), it.derived[route], 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	invStoreEditJSON(t, filepath.Join(dir, "entry.state.json"), func(st map[string]any) {
		st["media"] = map[string]any{
			it.mediaID: map[string]any{
				"proxy_relpath":      rel("/proxy"),
				"thumb_400_relpath":  rel("/thumb"),
				"thumb_1080_relpath": rel("/thumb?w=1080"),
				"transcript": map[string]any{
					"status":        "ready",
					"model":         "test",
					"text":          "hello",
					"words_relpath": rel("/words.json"),
					"vtt_relpath":   rel("/captions.vtt"),
				},
			},
		}
	})
	e.restartAndGuard(it)

	mint := func(archID, label string) string {
		t.Helper()
		c, m := e.r.doRoot(e.r.tok, "POST", "/api/v1/auth/tokens", map[string]any{
			"kind":                 "api",
			"label":                label,
			"scopes":               []string{"read"},
			"archive_ids":          []string{archID},
			"allowed_visibilities": []string{"family", "public", "private"},
		})
		e.r.mustOK("mint token "+label, c, m, 201)
		return m["token"].(string)
	}
	famTok := mint(famArchID, "family-only")
	otherTok := mint(otherArchID, "other-only")

	for _, route := range []string{"/original", "/proxy", "/thumb", "/thumb?w=1080", "/words.json", "/captions.vtt"} {
		okRes := e.get(otherTok, it.mediaID, route, nil)
		if okRes.code != 200 {
			t.Fatalf("[RULE-23] token scoped to otherarch GET %s -> %s, want 200", route, okRes)
		}
		got := e.get(famTok, it.mediaID, route, nil)
		missing := e.get(famTok, invP2MediaMissingID, route, nil)
		if !invP2UpIsNotFound(missing) {
			t.Fatalf("[RULE-8] missing media GET %s -> %s, want 404 not found", route, missing)
		}
		if ok, diff := invP2UpSame(got, missing); !ok {
			t.Errorf("[RULE-27][§10.6] family-only token GET %s of otherarch media leaked: %s", route, diff)
		}
	}
}
