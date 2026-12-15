package api

// Phase 2 target tests for tus uploads (SCHEMA.md §10.3, INVARIANTS.md rules
// 8, 23 and 27). They define the contract before the feature exists: today
// every one of them fails because the upload routes are not registered.
//
// Every top-level identifier here starts with invP2Up / TestInvP2Up so this
// file can live next to the other inv_* suites without collisions.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	// invP2UpMissingID has the shape of a server-assigned ID and is never created.
	invP2UpMissingID = "0195a8b2-7c4e-7f10-9a3b-1c8d4e5f6aff"
	invP2UpOtherSlug = "otherarch"
	invP2UpOffsetCT  = "application/offset+octet-stream"
	invP2UpTwoGiB    = int64(2) << 30
)

// invP2UpResp is one raw HTTP answer: status, every header, exact body bytes.
type invP2UpResp struct {
	code int
	hdr  http.Header
	body []byte
}

func (x invP2UpResp) String() string {
	b := string(x.body)
	if len(b) > 200 {
		b = b[:200] + "…"
	}
	return fmt.Sprintf("%d %q", x.code, strings.TrimSpace(b))
}

type invP2UpEnv struct {
	t     *testing.T
	r     *invStoreRig
	alex  string // contributor in family
	rita  string // reader in family
	carol string // contributor in otherarch only: an outsider to family
}

// invP2UpSetup boots the storage rig (sam owns "family") and adds alex
// (contributor), rita (reader), and carol, who belongs only to a second
// archive "otherarch" (also owned by sam).
func invP2UpSetup(t *testing.T) *invP2UpEnv {
	t.Helper()
	r := invStoreNewRig(t)
	e := &invP2UpEnv{t: t, r: r}
	e.alex = e.invite("family", "alex", "contributor")
	e.rita = e.invite("family", "rita", "reader")
	code, res := r.doRoot(r.tok, "POST", "/api/v1/archives", map[string]any{"slug": invP2UpOtherSlug, "title": "Other", "kind": "family"})
	r.mustOK("create archive "+invP2UpOtherSlug, code, res, 201)
	e.carol = e.invite(invP2UpOtherSlug, "carol", "contributor")
	return e
}

func (e *invP2UpEnv) invite(slug, name, role string) string {
	e.t.Helper()
	r := e.r
	code, inv := r.doRoot(r.tok, "POST", "/api/v1/archives/"+slug+"/invitations", map[string]any{"role": role, "email": name + "@example.com"})
	r.mustOK("invite "+name, code, inv, 201)
	code, acc := r.doRoot("", "POST", "/api/v1/invitations/accept", map[string]any{
		"token": inv["token"], "username": name, "display_name": name, "password": name + "-secret-pass-123",
	})
	r.mustOK("accept "+name, code, acc, 201)
	sess, _ := acc["session"].(map[string]any)
	tok, _ := sess["token"].(string)
	if tok == "" {
		e.t.Fatalf("setup: accept %s returned no session token: %v", name, acc)
	}
	return tok
}

// send issues one request with Tus-Resumable: 1.0.0 and the given headers.
func (e *invP2UpEnv) send(method, path, tok string, hdr map[string]string, body []byte) invP2UpResp {
	e.t.Helper()
	return invP2UpSend(e.t, e.r.ts.Client(), method, e.r.ts.URL+path, tok, hdr, body)
}

func invP2UpSend(t *testing.T, c *http.Client, method, fullURL, tok string, hdr map[string]string, body []byte) invP2UpResp {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, fullURL, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Tus-Resumable", "1.0.0")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, fullURL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return invP2UpResp{code: resp.StatusCode, hdr: resp.Header, body: b}
}

func invP2UpUploadsPath(slug string) string { return "/api/v1/archives/" + slug + "/uploads" }

// create POSTs a new upload. length "" sends no Upload-Length header.
func (e *invP2UpEnv) create(slug, tok, length, filename string) invP2UpResp {
	e.t.Helper()
	hdr := map[string]string{}
	if length != "" {
		hdr["Upload-Length"] = length
	}
	if filename != "" {
		hdr["Upload-Metadata"] = "filename " + base64.StdEncoding.EncodeToString([]byte(filename))
	}
	return e.send("POST", invP2UpUploadsPath(slug), tok, hdr, nil)
}

// idFromLocation checks Location is /api/v1/archives/{slug}/uploads/{id}
// (relative, or absolute on this server) and returns id.
func (e *invP2UpEnv) idFromLocation(tag, slug string, res invP2UpResp) string {
	e.t.Helper()
	loc := res.hdr.Get("Location")
	u, err := url.Parse(loc)
	if err != nil {
		e.t.Fatalf("%s POST upload Location %q does not parse: %v", tag, loc, err)
	}
	prefix := invP2UpUploadsPath(slug) + "/"
	id := strings.TrimPrefix(u.Path, prefix)
	if !strings.HasPrefix(u.Path, prefix) || id == "" || strings.Contains(id, "/") || u.RawQuery != "" {
		e.t.Fatalf("%s POST upload Location = %q, want %s{uploadId}", tag, loc, prefix)
	}
	if u.IsAbs() && u.Host != strings.TrimPrefix(strings.TrimPrefix(e.r.ts.URL, "http://"), "https://") {
		e.t.Fatalf("%s POST upload Location %q points at another host", tag, loc)
	}
	return id
}

// mustCreate POSTs an upload and fails with tag unless it is 201 with a valid Location.
func (e *invP2UpEnv) mustCreate(tag, slug, tok string, length int, filename string) string {
	e.t.Helper()
	res := e.create(slug, tok, strconv.Itoa(length), filename)
	if res.code == 507 {
		e.t.Fatalf("%s environment, not the feature: POST upload answered 507; the test data filesystem has less than 5 GiB free (SCHEMA §10.3 floor)", tag)
	}
	if res.code != 201 {
		e.t.Fatalf("%s [§10.3] POST %s Upload-Length %d -> %s, want 201 with Location", tag, invP2UpUploadsPath(slug), length, res)
	}
	return e.idFromLocation(tag, slug, res)
}

func (e *invP2UpEnv) patch(slug, tok, id string, offset string, ct string, body []byte) invP2UpResp {
	e.t.Helper()
	hdr := map[string]string{}
	if offset != "" {
		hdr["Upload-Offset"] = offset
	}
	if ct != "" {
		hdr["Content-Type"] = ct
	}
	return e.send("PATCH", invP2UpUploadsPath(slug)+"/"+id, tok, hdr, body)
}

func (e *invP2UpEnv) head(slug, tok, id string) invP2UpResp {
	e.t.Helper()
	return e.send("HEAD", invP2UpUploadsPath(slug)+"/"+id, tok, nil, nil)
}

// mustUpload creates an upload and sends all of data in one PATCH.
func (e *invP2UpEnv) mustUpload(tag, slug, tok, filename string, data []byte) string {
	e.t.Helper()
	id := e.mustCreate(tag, slug, tok, len(data), filename)
	res := e.patch(slug, tok, id, "0", invP2UpOffsetCT, data)
	if res.code != 204 || res.hdr.Get("Upload-Offset") != strconv.Itoa(len(data)) {
		e.t.Fatalf("%s [§10.3] PATCH %d bytes at offset 0 -> %s Upload-Offset %q, want 204 Upload-Offset %d", tag, len(data), res, res.hdr.Get("Upload-Offset"), len(data))
	}
	return id
}

// uploadRow reads the uploads row (status, received_bytes, relpath).
func (e *invP2UpEnv) uploadRow(id string) (status string, received int64, relpath string, ok bool) {
	err := e.r.db.QueryRow(`SELECT status, received_bytes, relpath FROM uploads WHERE id = ?`, id).Scan(&status, &received, &relpath)
	return status, received, relpath, err == nil
}

// stagingCandidates lists where the uploads.relpath of id may resolve (it is
// not fixed whether relpath is relative to the data dir or to staging/uploads).
func (e *invP2UpEnv) stagingCandidates(relpath string) []string {
	if relpath == "" {
		return nil
	}
	if filepath.IsAbs(relpath) {
		return []string{relpath}
	}
	rel := filepath.FromSlash(relpath)
	return []string{
		filepath.Join(e.r.absData, rel),
		filepath.Join(e.r.absData, "staging", "uploads", rel),
	}
}

// stagingFile returns the existing staging file of upload id, or "".
func (e *invP2UpEnv) stagingFile(id string) string {
	_, _, rel, ok := e.uploadRow(id)
	if !ok {
		return ""
	}
	for _, p := range e.stagingCandidates(rel) {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

// stagingHashes maps sha256 -> path for every file under staging/uploads.
func (e *invP2UpEnv) stagingHashes() map[string]string {
	out := map[string]string{}
	root := filepath.Join(e.r.absData, "staging", "uploads")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		out[invP2UpSHA(b)] = p
		return nil
	})
	return out
}

// archivesHash hashes every authored file under archives/: everything except
// entry.state.json and derived media files, which a background job may write
// at any moment (SCHEMA §10.2) without that being the request's doing.
func (e *invP2UpEnv) archivesHash() map[string]string {
	out := map[string]string{}
	root := filepath.Join(e.r.absData, "archives")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		base := d.Name()
		inMedia := strings.Contains(filepath.ToSlash(rel), "/media/")
		if base == "entry.state.json" || (inMedia && !strings.HasPrefix(base, "original.")) {
			return nil
		}
		b, _ := os.ReadFile(p)
		out[filepath.ToSlash(rel)] = invP2UpSHA(b)
		return nil
	})
	return out
}

func (e *invP2UpEnv) liveEntries() int {
	return e.r.count(`SELECT COUNT(*) FROM entries`)
}

// assertLiveEqualsRebuilt is the rig's live == rebuilt check, minus the
// `uploads` table, which SCHEMA §10.3 tags [db] ("never rebuilt from disk").
// (inv_store_rig_test.go's invStoreDBOnlyTables must list it too; until it
// does, this local exclusion keeps the comparison honest.)
func (e *invP2UpEnv) assertLiveEqualsRebuilt(id string) int {
	e.t.Helper()
	// Once the SCHEMA §10.8 job seam exists, let queued derivation settle first
	// so the comparison isn't racing a background write.
	if j, ok := any(e.r.srv).(interface {
		RunJobsUntilIdle(ctx context.Context) error
	}); ok {
		if err := j.RunJobsUntilIdle(context.Background()); err != nil {
			e.t.Logf("RunJobsUntilIdle before live == rebuilt: %v", err)
		}
	}
	live := invStoreSnapshot(e.t, e.r.db, false)
	delete(live, "uploads")
	fresh, rep := invStoreFreshReindex(e.t, e.r.absData)
	rebuilt := invStoreSnapshot(e.t, fresh, false)
	delete(rebuilt, "uploads")
	n := invStoreDiff(e.t, id, "LIVE", "REBUILT", live, rebuilt)
	if n > 0 {
		e.t.Logf("rebuild warnings: %v", rep.Warnings)
	}
	if len(live["media_assets"]) == 0 {
		e.t.Errorf("[%s] [RULE-23] live == rebuilt compared no media_assets rows; the attach scenario indexed nothing", id)
	}
	return n
}

func invP2UpSHA(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// invP2UpJPEG returns a small, valid baseline JPEG (FF D8 FF …).
func invP2UpJPEG(t *testing.T, seed uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: seed, G: uint8(x * 30), B: uint8(y * 30), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	b := buf.Bytes()
	if len(b) < 3 || b[0] != 0xFF || b[1] != 0xD8 || b[2] != 0xFF {
		t.Fatalf("setup: encoded JPEG does not start with FF D8 FF")
	}
	return b
}

// invP2UpSame reports whether two answers are byte-identical: status, body,
// and every header except Date.
func invP2UpSame(a, b invP2UpResp) (bool, string) {
	var diffs []string
	if a.code != b.code {
		diffs = append(diffs, fmt.Sprintf("status %d vs %d", a.code, b.code))
	}
	if !bytes.Equal(a.body, b.body) {
		diffs = append(diffs, fmt.Sprintf("body %q vs %q", invPrivTrunc(string(a.body)), invPrivTrunc(string(b.body))))
	}
	keys := map[string]bool{}
	for k := range a.hdr {
		keys[k] = true
	}
	for k := range b.hdr {
		keys[k] = true
	}
	var names []string
	for k := range keys {
		if k != "Date" {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	for _, k := range names {
		av, bv := strings.Join(a.hdr.Values(k), ", "), strings.Join(b.hdr.Values(k), ", ")
		if av != bv {
			diffs = append(diffs, fmt.Sprintf("header %s %q vs %q", k, av, bv))
		}
	}
	return len(diffs) == 0, strings.Join(diffs, "; ")
}

// invP2UpIsNotFound reports whether res is exactly 404 {"error":"not found"}.
func invP2UpIsNotFound(res invP2UpResp) bool {
	return res.code == 404 && invPrivExactError(string(res.body), "not found")
}

// TestInvP2UpProtocolExactCodes: tus 1.0.0 core + creation, with the exact
// status codes of the SCHEMA §10.3 table.
func TestInvP2UpProtocolExactCodes(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P2-U2]"

	res := e.create("family", e.r.tok, "10", "p.bin")
	if res.code != 201 {
		t.Fatalf("%s [§10.3] POST /api/v1/archives/family/uploads Upload-Length 10 -> %s, want 201 with Location /api/v1/archives/family/uploads/{id}", tag, res)
	}
	id := e.idFromLocation(tag, "family", res)

	h := e.head("family", e.r.tok, id)
	if h.code != 200 || h.hdr.Get("Upload-Offset") != "0" || h.hdr.Get("Upload-Length") != "10" || h.hdr.Get("Cache-Control") != "no-store" {
		t.Errorf("%s [§10.3] HEAD new upload -> %d Upload-Offset %q Upload-Length %q Cache-Control %q, want 200, 0, 10, no-store",
			tag, h.code, h.hdr.Get("Upload-Offset"), h.hdr.Get("Upload-Length"), h.hdr.Get("Cache-Control"))
	}

	headOffset := func(want string, after string) {
		t.Helper()
		h := e.head("family", e.r.tok, id)
		if h.code != 200 || h.hdr.Get("Upload-Offset") != want {
			t.Errorf("%s [§10.3] HEAD after %s -> %d Upload-Offset %q, want 200 and %s (nothing written)", tag, after, h.code, h.hdr.Get("Upload-Offset"), want)
		}
	}

	if p := e.patch("family", e.r.tok, id, "0", "application/json", []byte("0123456789")); p.code != 415 {
		t.Errorf("%s [§10.3] PATCH with Content-Type application/json -> %s, want 415", tag, p)
	}
	headOffset("0", "a 415 PATCH")
	if p := e.patch("family", e.r.tok, id, "0", "", []byte("0123456789")); p.code != 415 {
		t.Errorf("%s [§10.3] PATCH with no Content-Type -> %s, want 415", tag, p)
	}
	if p := e.patch("family", e.r.tok, id, "5", invP2UpOffsetCT, []byte("56789")); p.code != 409 {
		t.Errorf("%s [§10.3] PATCH Upload-Offset 5 on an empty upload -> %s, want 409", tag, p)
	}
	headOffset("0", "a 409 PATCH")
	if p := e.patch("family", e.r.tok, id, "", invP2UpOffsetCT, []byte("0123456789")); p.code != 409 {
		t.Errorf("%s [§10.3] PATCH with no Upload-Offset -> %s, want 409", tag, p)
	}
	headOffset("0", "a PATCH with no Upload-Offset")
	if p := e.patch("family", e.r.tok, id, "0", invP2UpOffsetCT, []byte("0123456789A")); p.code != 413 {
		t.Errorf("%s [§10.3] PATCH 11-byte body at offset 0 of a 10-byte upload -> %s, want 413", tag, p)
	}
	headOffset("0", "a 413 PATCH")
	if f := e.stagingFile(id); f != "" {
		if b, _ := os.ReadFile(f); len(b) != 0 {
			t.Errorf("%s [§10.3] refused PATCHes left %d bytes in the staging file %s, want 0 (nothing written)", tag, len(b), f)
		}
	}

	p := e.patch("family", e.r.tok, id, "0", invP2UpOffsetCT, []byte("0123456789"))
	if p.code != 204 || p.hdr.Get("Upload-Offset") != "10" {
		t.Errorf("%s [§10.3] PATCH 10 bytes at offset 0 -> %s Upload-Offset %q, want 204 and 10", tag, p, p.hdr.Get("Upload-Offset"))
	}
	headOffset("10", "the full PATCH")
	if st, recv, _, ok := e.uploadRow(id); !ok || st != "complete" || recv != 10 {
		t.Errorf("%s [§10.3] uploads row after the last byte: status %q received_bytes %d (found %v), want complete/10", tag, st, recv, ok)
	}
	if p := e.patch("family", e.r.tok, id, "10", invP2UpOffsetCT, []byte("x")); p.code != 413 {
		t.Errorf("%s [§10.3] PATCH 1 byte past Upload-Length on a complete upload -> %s, want 413", tag, p)
	}

	for _, bad := range []string{"-1", "abc", "1.5", "0x10", ""} {
		label := bad
		if bad == "" {
			label = "(missing)"
		}
		if res := e.create("family", e.r.tok, bad, ""); res.code != 400 {
			t.Errorf("%s [§10.3] POST Upload-Length %q -> %s, want 400", tag, label, res)
		}
	}
	if res := e.create("family", e.r.tok, strconv.FormatInt(invP2UpTwoGiB+1, 10), ""); res.code != 413 {
		t.Errorf("%s [§10.3] POST Upload-Length 2 GiB + 1 -> %s, want 413", tag, res)
	}

	// DELETE: 204, then the ID is the same 404 as one that never existed.
	del := e.mustCreate(tag, "family", e.r.tok, 3, "")
	if d := e.send("DELETE", invP2UpUploadsPath("family")+"/"+del, e.r.tok, nil, nil); d.code != 204 {
		t.Errorf("%s [§10.3] DELETE own upload -> %s, want 204", tag, d)
	}
	gone, missing := e.head("family", e.r.tok, del), e.head("family", e.r.tok, invP2UpMissingID)
	if ok, diff := invP2UpSame(gone, missing); !ok {
		t.Errorf("%s [RULE-8] HEAD of a deleted upload differs from a missing one: %s", tag, diff)
	}
	if g := e.send("GET", invP2UpUploadsPath("family")+"/"+invP2UpMissingID, e.r.tok, nil, nil); g.code == 200 {
		t.Errorf("%s [§10.3] GET on an upload URL -> 200; tus defines HEAD, PATCH and DELETE only", tag)
	}
	if !invP2UpIsNotFound(e.send("PATCH", invP2UpUploadsPath("family")+"/"+invP2UpMissingID, e.r.tok, map[string]string{"Upload-Offset": "0", "Content-Type": invP2UpOffsetCT}, []byte("x"))) {
		t.Errorf("%s [§10.3] PATCH of a missing upload is not exactly 404 {\"error\":\"not found\"}", tag)
	}
}

// TestInvP2UpWhoMayTouchAnUpload: only owners and contributors create; only
// the uploader in the upload's own archive may HEAD, PATCH or DELETE it, and
// everyone else gets the byte-identical 404 a missing ID gets (rule 8, 27).
func TestInvP2UpWhoMayTouchAnUpload(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P2-U2] [RULE-8] [RULE-27]"

	// Coverage guard first: sam's own upload works, so "everything 404s" fails.
	id := e.mustCreate(tag, "family", e.r.tok, 10, "p.bin")
	if p := e.patch("family", e.r.tok, id, "0", invP2UpOffsetCT, []byte("abcd")); p.code != 204 || p.hdr.Get("Upload-Offset") != "4" {
		t.Fatalf("%s [RULE-23] uploader's own PATCH 4 bytes -> %s Upload-Offset %q, want 204 and 4", tag, p, p.hdr.Get("Upload-Offset"))
	}
	if h := e.head("family", e.r.tok, id); h.code != 200 || h.hdr.Get("Upload-Offset") != "4" {
		t.Fatalf("%s [RULE-23] uploader's own HEAD -> %d Upload-Offset %q, want 200 and 4", tag, h.code, h.hdr.Get("Upload-Offset"))
	}
	stagingBefore := e.stagingFile(id)
	if stagingBefore == "" {
		t.Errorf("%s [§10.3] no staging file found for upload %s under the data dir (uploads.relpath)", tag, id)
	}

	// POST: reader 403, outsider 404 (the same as an archive that doesn't exist).
	if res := e.create("family", e.rita, "10", ""); res.code != 403 {
		t.Errorf("%s [§10.3] reader POST upload -> %s, want 403", tag, res)
	}
	if res := e.create("family", e.alex, "10", ""); res.code != 201 {
		t.Errorf("%s [§10.3] contributor POST upload -> %s, want 201", tag, res)
	}
	out, noArch := e.create("family", e.carol, "10", ""), e.create("no-such-archive", e.carol, "10", "")
	if !invP2UpIsNotFound(out) {
		t.Errorf("%s [§10.3] non-member POST upload -> %s, want 404 {\"error\":\"not found\"}", tag, out)
	}
	if ok, diff := invP2UpSame(out, noArch); !ok {
		t.Errorf("%s non-member POST to family differs from POST to a missing archive: %s", tag, diff)
	}

	// An upload sam made in another archive, addressed through family.
	otherID := e.mustCreate(tag, invP2UpOtherSlug, e.r.tok, 10, "o.bin")
	if h := e.head(invP2UpOtherSlug, e.r.tok, otherID); h.code != 200 {
		t.Fatalf("%s [RULE-23] HEAD of sam's upload in its own archive -> %d, want 200", tag, h.code)
	}

	type probe struct {
		caller, tok, slug, target, id string
	}
	probes := []probe{
		{"alex (contributor)", e.alex, "family", "sam's upload", id},
		{"rita (reader)", e.rita, "family", "sam's upload", id},
		{"carol (non-member)", e.carol, "family", "sam's upload", id},
		{"sam", e.r.tok, "family", "sam's upload from otherarch", otherID},
		{"carol (member of otherarch)", e.carol, invP2UpOtherSlug, "sam's family upload via otherarch", id},
	}
	methods := []struct {
		name string
		hdr  map[string]string
		body []byte
	}{
		{"HEAD", nil, nil},
		{"PATCH", map[string]string{"Upload-Offset": "4", "Content-Type": invP2UpOffsetCT}, []byte("ef")},
		{"PATCH-offset0", map[string]string{"Upload-Offset": "0", "Content-Type": invP2UpOffsetCT}, []byte("zz")},
		{"DELETE", nil, nil},
	}
	cells := 0
	for _, pr := range probes {
		for _, m := range methods {
			method := strings.TrimSuffix(m.name, "-offset0")
			hidden := e.send(method, invP2UpUploadsPath(pr.slug)+"/"+pr.id, pr.tok, m.hdr, m.body)
			missing := e.send(method, invP2UpUploadsPath(pr.slug)+"/"+invP2UpMissingID, pr.tok, m.hdr, m.body)
			if ok, diff := invP2UpSame(hidden, missing); !ok {
				t.Errorf("%s %s %s on %s differs from a missing upload ID: %s", tag, pr.caller, m.name, pr.target, diff)
			}
			if method != "HEAD" && !invP2UpIsNotFound(hidden) {
				t.Errorf("%s %s %s on %s -> %s, want 404 {\"error\":\"not found\"}", tag, pr.caller, m.name, pr.target, hidden)
			}
			if method == "HEAD" && hidden.code != 404 {
				t.Errorf("%s %s HEAD on %s -> %d, want 404", tag, pr.caller, pr.target, hidden.code)
			}
			cells++
		}
	}
	if want := len(probes) * len(methods); cells < want {
		t.Errorf("[RULE-23] upload ownership sweep ran %d cells, its tables list %d", cells, want)
	}

	// Nothing those callers sent changed sam's uploads.
	if h := e.head("family", e.r.tok, id); h.code != 200 || h.hdr.Get("Upload-Offset") != "4" {
		t.Errorf("%s after others' HEAD/PATCH/DELETE, sam's HEAD -> %d Upload-Offset %q, want 200 and 4 (unchanged)", tag, h.code, h.hdr.Get("Upload-Offset"))
	}
	if stagingBefore != "" {
		if b, err := os.ReadFile(stagingBefore); err != nil || string(b) != "abcd" {
			t.Errorf("%s after others' requests, sam's staging file holds %q (err %v), want \"abcd\"", tag, b, err)
		}
	}
	if h := e.head(invP2UpOtherSlug, e.r.tok, otherID); h.code != 200 || h.hdr.Get("Upload-Offset") != "0" {
		t.Errorf("%s after cross-archive requests, sam's otherarch upload HEAD -> %d Upload-Offset %q, want 200 and 0", tag, h.code, h.hdr.Get("Upload-Offset"))
	}
}

// TestInvP2UpOneWriterPerUpload: concurrent PATCHes at the same offset; exactly
// one wins, the rest get 409, and the file holds exactly the winner's bytes.
func TestInvP2UpOneWriterPerUpload(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P2-U1] [RULE-27]"
	const writers = 20
	for round := 0; round < 3; round++ {
		id := e.mustCreate(tag, "family", e.r.tok, 10, "w.bin")
		bodies := make([][]byte, writers)
		results := make([]invP2UpResp, writers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < writers; i++ {
			bodies[i] = []byte(fmt.Sprintf("writer-%03d", i))
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				results[i] = e.patch("family", e.r.tok, id, "0", invP2UpOffsetCT, bodies[i])
			}(i)
		}
		close(start)
		wg.Wait()
		winner := -1
		var ok, conflict, other int
		for i, res := range results {
			switch res.code {
			case 204:
				ok++
				winner = i
			case 409:
				conflict++
			default:
				other++
				t.Errorf("%s round %d: writer %d PATCH -> %s, want 204 or 409", tag, round, i, res)
			}
		}
		if ok != 1 || conflict != writers-1 || other != 0 {
			t.Errorf("%s round %d: %d concurrent PATCHes at offset 0 gave %d×204, %d×409, %d other; want exactly 1×204 and %d×409", tag, round, writers, ok, conflict, other, writers-1)
			continue
		}
		if h := e.head("family", e.r.tok, id); h.code != 200 || h.hdr.Get("Upload-Offset") != "10" {
			t.Errorf("%s round %d: HEAD after the race -> %d Upload-Offset %q, want 200 and 10", tag, round, h.code, h.hdr.Get("Upload-Offset"))
		}
		f := e.stagingFile(id)
		if f == "" {
			t.Errorf("%s round %d: no staging file found for upload %s (uploads.relpath)", tag, round, id)
			continue
		}
		got, _ := os.ReadFile(f)
		if !bytes.Equal(got, bodies[winner]) {
			t.Errorf("%s round %d: staging file holds %q, want exactly the 204 writer's %q", tag, round, got, bodies[winner])
		}
		var sha string
		_ = e.r.db.QueryRow(`SELECT COALESCE(sha256, '') FROM uploads WHERE id = ?`, id).Scan(&sha)
		if sha != invP2UpSHA(bodies[winner]) {
			t.Errorf("%s round %d: uploads.sha256 = %q, want the sha256 of the winner's bytes", tag, round, sha)
		}
	}
}

// TestInvP2UpQuota: 50 unattached uploads per uploader; the 51st is
// 413 {"error":"quota exceeded"}; the quota is per uploader.
func TestInvP2UpQuota(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P2-U2] [§10.3 quota]"
	var ids []string
	for i := 0; i < 50; i++ {
		ids = append(ids, e.mustCreate(fmt.Sprintf("%s upload %d of 50:", tag, i+1), "family", e.r.tok, 1, ""))
	}
	over := e.create("family", e.r.tok, "1", "")
	if over.code != 413 || !invPrivExactError(string(over.body), "quota exceeded") {
		t.Errorf("%s 51st unattached upload -> %s, want 413 {\"error\":\"quota exceeded\"}", tag, over)
	}
	if n := e.r.count(`SELECT COUNT(*) FROM uploads WHERE owner_user_id = ?`, e.r.samID); n != 50 {
		t.Errorf("%s sam has %d upload rows after the refused 51st, want 50", tag, n)
	}
	if res := e.create("family", e.alex, "1", ""); res.code != 201 {
		t.Errorf("%s another uploader's first upload -> %s, want 201 (quota is per uploader)", tag, res)
	}
	if d := e.send("DELETE", invP2UpUploadsPath("family")+"/"+ids[0], e.r.tok, nil, nil); d.code != 204 {
		t.Errorf("%s DELETE one of sam's uploads -> %s, want 204", tag, d)
	}
	if res := e.create("family", e.r.tok, "1", ""); res.code != 201 {
		t.Errorf("%s after deleting one, sam's next upload -> %s, want 201", tag, res)
	}
	if res := e.create("family", e.r.tok, "1", ""); res.code != 413 || !invPrivExactError(string(res.body), "quota exceeded") {
		t.Errorf("%s back at 50, the next upload -> %s, want 413 {\"error\":\"quota exceeded\"}", tag, res)
	}
}

// TestInvP2UpAttachOnceByRename: attaching moves the staged file into the
// entry by rename, stamps the server-filled media item, attaches only once,
// only for the uploader, never for a type mismatch, and DELETE afterwards
// leaves the media file alone. Live == rebuilt at the end.
func TestInvP2UpAttachOnceByRename(t *testing.T) {
	e := invP2UpSetup(t)
	const tag = "[P2-U3] [RULE-27]"
	jpg := invP2UpJPEG(t, 10)
	id := e.mustUpload(tag, "family", e.r.tok, "p.jpg", jpg)
	stagedAt := e.stagingFile(id)
	if stagedAt == "" {
		t.Errorf("%s no staging file found for complete upload %s (uploads.relpath)", tag, id)
	}
	if st, _, _, _ := e.uploadRow(id); st != "complete" {
		t.Errorf("%s uploads.status after the last byte = %q, want complete", tag, st)
	}

	attach := func(tok, uploadID, title string) invP2UpResp {
		b, _ := json.Marshal(invStoreEntry(map[string]any{
			"type": "photo", "visibility": "family", "title": title,
			"media": []any{map[string]any{"upload_id": uploadID, "role": "primary"}},
		}))
		return e.send("POST", "/api/v1/archives/family/entries", tok, map[string]string{"Content-Type": "application/json"}, b)
	}

	res := attach(e.r.tok, id, "attached photo")
	if res.code != 201 {
		t.Fatalf("%s POST entry with media [{upload_id, role: primary}] -> %s, want 201", tag, res)
	}
	var created map[string]any
	_ = json.Unmarshal(res.body, &created)
	entryID, _ := created["id"].(string)
	if entryID == "" {
		t.Fatalf("%s POST entry returned no id: %s", tag, res)
	}

	var man map[string]any
	_ = json.Unmarshal(invP2UpRead(t, filepath.Join(e.r.entryDir(entryID), "entry.json")), &man)
	media := invPrivList(man, "media")
	if len(media) != 1 {
		t.Fatalf("%s entry.json has %d media items, want 1", tag, len(media))
	}
	item, _ := media[0].(map[string]any)
	mid, _ := item["id"].(string)
	wantRel := "media/" + mid + "/original.jpg"
	if mid == "" || mid == id {
		t.Errorf("%s media id %q: want a new server-assigned ID, not empty or the upload ID", tag, mid)
	}
	if item["origin"] != "local" || item["external_ref"] != nil || item["original_relpath"] != wantRel {
		t.Errorf("%s media item origin %v external_ref %v original_relpath %v, want local, null, %s", tag, item["origin"], item["external_ref"], item["original_relpath"], wantRel)
	}
	if item["sha256"] != invP2UpSHA(jpg) {
		t.Errorf("%s media item sha256 %v, want sha256 of the uploaded bytes %s", tag, item["sha256"], invP2UpSHA(jpg))
	}
	if n, _ := item["bytes"].(float64); int(n) != len(jpg) {
		t.Errorf("%s media item bytes %v, want %d", tag, item["bytes"], len(jpg))
	}
	if item["mime"] != "image/jpeg" {
		t.Errorf("%s media item mime %v, want image/jpeg (detected from the bytes)", tag, item["mime"])
	}
	if _, has := item["upload_id"]; has {
		t.Errorf("%s the stamped media item still carries upload_id; the server fills in the file fields in its place (SCHEMA §8)", tag)
	}
	mediaPath := filepath.Join(e.r.entryDir(entryID), filepath.FromSlash(wantRel))
	if got, err := os.ReadFile(mediaPath); err != nil || !bytes.Equal(got, jpg) {
		t.Errorf("%s media file %s: err %v, equal to the upload %v", tag, mediaPath, err, bytes.Equal(got, jpg))
	}
	if stagedAt != "" {
		if _, err := os.Stat(stagedAt); !os.IsNotExist(err) {
			t.Errorf("%s staging file %s still exists after attach (err %v); attach must rename, never copy", tag, stagedAt, err)
		}
	}
	if p, ok := e.stagingHashes()[invP2UpSHA(jpg)]; ok {
		t.Errorf("%s a copy of the attached bytes is still in staging: %s", tag, p)
	}
	if st, _, _, ok := e.uploadRow(id); !ok || st != "attached" {
		t.Errorf("%s uploads.status after attach = %q (row found %v), want attached", tag, st, ok)
	}
	if n := e.r.count(`SELECT COUNT(*) FROM media_assets WHERE id = ? AND entry_id = ?`, mid, entryID); n != 1 {
		t.Errorf("%s media_assets has %d rows for the attached media, want 1", tag, n)
	}

	// A second attach of the same upload is the same 404 as a random upload ID.
	entriesBefore, treeBefore := e.liveEntries(), e.archivesHash()
	again, random := attach(e.r.tok, id, "second attach"), attach(e.r.tok, invP2UpMissingID, "second attach")
	if !invP2UpIsNotFound(again) {
		t.Errorf("%s attaching an already-attached upload -> %s, want 404 {\"error\":\"not found\"}", tag, again)
	}
	if ok, diff := invP2UpSame(again, random); !ok {
		t.Errorf("%s [RULE-8] second attach differs from attaching a missing upload ID: %s", tag, diff)
	}
	if n := e.liveEntries(); n != entriesBefore {
		t.Errorf("%s refused attaches created %d entries", tag, n-entriesBefore)
	}
	if d := invPrivTreeDiff(treeBefore, e.archivesHash()); len(d) > 0 {
		t.Errorf("%s refused attaches changed archives/: %v", tag, d)
	}

	// Another member can't attach sam's complete upload; sam still can afterwards.
	id2 := e.mustUpload(tag, "family", e.r.tok, "q.jpg", invP2UpJPEG(t, 20))
	entriesBefore, treeBefore = e.liveEntries(), e.archivesHash()
	theirs, rnd := attach(e.alex, id2, "alex tries"), attach(e.alex, invP2UpMissingID, "alex tries")
	if !invP2UpIsNotFound(theirs) {
		t.Errorf("%s [RULE-8] alex attaching sam's upload -> %s, want 404 {\"error\":\"not found\"}", tag, theirs)
	}
	if ok, diff := invP2UpSame(theirs, rnd); !ok {
		t.Errorf("%s [RULE-8] alex attaching sam's upload differs from a missing upload ID: %s", tag, diff)
	}
	if n := e.liveEntries(); n != entriesBefore {
		t.Errorf("%s alex's refused attach created %d entries", tag, n-entriesBefore)
	}
	if d := invPrivTreeDiff(treeBefore, e.archivesHash()); len(d) > 0 {
		t.Errorf("%s alex's refused attach changed archives/: %v", tag, d)
	}
	if st, _, _, _ := e.uploadRow(id2); st != "complete" {
		t.Errorf("%s after alex's refused attach, sam's upload status = %q, want complete", tag, st)
	}
	if r := attach(e.r.tok, id2, "sam attaches q"); r.code != 201 {
		t.Errorf("%s [RULE-23] sam attaching his own upload after alex's refusal -> %s, want 201", tag, r)
	}

	// A file named .jpg whose bytes are HTML is refused: nothing on disk changes.
	html := []byte("<html><script>alert(1)</script></html>")
	id3 := e.mustUpload("[P2-U3] [P2-M3]", "family", e.r.tok, "evil.jpg", html)
	entriesBefore, treeBefore = e.liveEntries(), e.archivesHash()
	bad := attach(e.r.tok, id3, "html as jpg")
	if bad.code < 400 || bad.code > 499 {
		t.Errorf("[P2-U3] [P2-M3] attaching an upload named .jpg whose bytes are HTML -> %s, want a 4xx refusal (detected type must match the extension)", bad)
	}
	if n := e.liveEntries(); n != entriesBefore {
		t.Errorf("[P2-U3] [P2-M3] the refused HTML-as-jpg attach created %d entries", n-entriesBefore)
	}
	if d := invPrivTreeDiff(treeBefore, e.archivesHash()); len(d) > 0 {
		t.Errorf("[P2-U3] [P2-M3] the refused HTML-as-jpg attach changed archives/: %v", d)
	}
	if st, _, _, _ := e.uploadRow(id3); st == "attached" {
		t.Errorf("[P2-U3] [P2-M3] the refused HTML-as-jpg upload is marked attached")
	}
	if e.stagingFile(id3) == "" {
		t.Errorf("[P2-U3] [P2-M3] the refused HTML-as-jpg upload's staging file is gone; a refused attach must not move it")
	}

	// DELETE of an attached upload removes only its row (U4).
	manBefore := invP2UpRead(t, filepath.Join(e.r.entryDir(entryID), "entry.json"))
	if d := e.send("DELETE", invP2UpUploadsPath("family")+"/"+id, e.r.tok, nil, nil); d.code != 204 {
		t.Errorf("[P2-U4] DELETE of an attached upload -> %s, want 204", d)
	}
	if got, err := os.ReadFile(mediaPath); err != nil || !bytes.Equal(got, jpg) {
		t.Errorf("[P2-U4] after DELETE of the attached upload, media file %s: err %v, unchanged %v; DELETE must never touch it", mediaPath, err, bytes.Equal(got, jpg))
	}
	if !bytes.Equal(manBefore, invP2UpRead(t, filepath.Join(e.r.entryDir(entryID), "entry.json"))) {
		t.Errorf("[P2-U4] DELETE of the attached upload changed entry.json")
	}
	if _, _, _, ok := e.uploadRow(id); ok {
		t.Errorf("[P2-U4] DELETE of the attached upload left its uploads row")
	}
	if n := e.r.count(`SELECT COUNT(*) FROM media_assets WHERE id = ?`, mid); n != 1 {
		t.Errorf("[P2-U4] after DELETE of the attached upload media_assets has %d rows for it, want 1", n)
	}

	if n := e.assertLiveEqualsRebuilt("P2-U3"); n > 0 {
		t.Errorf("%s [RULE-2] live != rebuilt after attaching uploads (%d differing rows)", tag, n)
	}
}

func invP2UpRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return b
}
