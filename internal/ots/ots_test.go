package ots

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOTSStampAndUpgradeRoundTrip(t *testing.T) {
	digest := sha256.Sum256([]byte(`{"id":"e1","title":"hello"}`))
	digHex := hex.EncodeToString(digest[:])

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/digest":
			w.WriteHeader(http.StatusOK)
			p := BuildTestPendingProof(digest, srvURL)
			parsed, err := Parse(p)
			if err != nil {
				t.Fatalf("Parse pending: %v", err)
			}
			_, _ = w.Write(parsed.Ops)
		case r.Method == http.MethodGet && r.URL.Path == "/timestamp/"+digHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(BuildTestBitcoinAttestation(850123))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	p, rawOTS, err := Stamp(context.Background(), srv.Client(), []string{srvURL}, digest)
	if err != nil {
		t.Fatalf("Stamp: %v", err)
	}
	info, err := p.Inspect()
	if err != nil || info.Status != "pending" || len(info.PendingCalendar) != 1 {
		t.Fatalf("Inspect pending: info=%+v err=%v", info, err)
	}

	upgraded, block, changed, err := Upgrade(context.Background(), srv.Client(), rawOTS)
	if err != nil || !changed || block == nil || *block != 850123 {
		t.Fatalf("Upgrade: changed=%v block=%v err=%v", changed, block, err)
	}
	upProof, err := Parse(upgraded)
	if err != nil {
		t.Fatalf("Parse upgraded: %v", err)
	}
	upInfo, err := upProof.Inspect()
	if err != nil || upInfo.Status != "verified" || upInfo.BTCBlock == nil || *upInfo.BTCBlock != 850123 {
		t.Fatalf("Inspect upgraded: %+v err=%v", upInfo, err)
	}
	if !strings.Contains(string(upgraded), "OpenTimestamps") {
		t.Fatalf("missing OTS magic")
	}
}

func TestOTSMultiCalendarPrefixOpsAndErrorDistinction(t *testing.T) {
	digest := sha256.Sum256([]byte(`{"id":"e2","title":"multi"}`))
	nonce := []byte{0xde, 0xad, 0xbe, 0xef}
	prefixed := sha256.Sum256(append(append([]byte(nil), digest[:]...), nonce...))
	prefHex := hex.EncodeToString(prefixed[:])
	digHex := hex.EncodeToString(digest[:])

	var calAAnchored atomic.Bool
	var calAFail503 atomic.Bool
	var calAURL, calBURL string

	calA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/digest":
			// Prefix ops: opAppend(nonce), opSHA256, PendingAttestation(calA)
			p, err := Parse(BuildTestPendingProof(prefixed, calAURL))
			if err != nil {
				t.Fatal(err)
			}
			var ops bytes.Buffer
			ops.WriteByte(opAppend)
			writeVarBytes(&ops, nonce)
			ops.WriteByte(opSHA256)
			ops.Write(p.Ops)
			_, _ = w.Write(ops.Bytes())
		case r.Method == http.MethodGet && r.URL.Path == "/timestamp/"+prefHex:
			if calAFail503.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if !calAAnchored.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(BuildTestBitcoinAttestation(860000))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer calA.Close()
	calAURL = calA.URL

	calB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/digest":
			p, _ := Parse(BuildTestPendingProof(digest, calBURL))
			_, _ = w.Write(p.Ops)
		case r.Method == http.MethodGet && r.URL.Path == "/timestamp/"+digHex:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer calB.Close()
	calBURL = calB.URL

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer down.Close()

	p, rawOTS, err := Stamp(context.Background(), calA.Client(), []string{calAURL, down.URL, calBURL}, digest)
	if err != nil {
		t.Fatalf("Stamp: %v", err)
	}
	info, err := p.Inspect()
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if len(info.PendingCalendar) != 2 {
		t.Fatalf("got %d pending calendars, want 2: %v", len(info.PendingCalendar), info.PendingCalendar)
	}

	// While unanchored -> ErrNotUpgradedYet.
	_, _, _, err = Upgrade(context.Background(), calA.Client(), rawOTS)
	if !errors.Is(err, ErrNotUpgradedYet) {
		t.Fatalf("Upgrade unanchored err = %v, want ErrNotUpgradedYet", err)
	}

	// Once A anchors, Upgrade succeeds and produces a valid proof (no 0xff 0xff).
	calAAnchored.Store(true)
	upgraded, block, changed, err := Upgrade(context.Background(), calA.Client(), rawOTS)
	if err != nil || !changed || block == nil || *block != 860000 {
		t.Fatalf("Upgrade anchored: changed=%v block=%v err=%v", changed, block, err)
	}
	upP, err := Parse(upgraded)
	if err != nil {
		t.Fatalf("Parse upgraded: %v", err)
	}
	if bytes.Contains(upP.Ops, []byte{opFork, opFork}) {
		t.Fatalf("upgraded proof contains invalid consecutive 0xff 0xff fork bytes")
	}
	upInfo, err := upP.Inspect()
	if err != nil || upInfo.Status != "verified" || upInfo.BTCBlock == nil || *upInfo.BTCBlock != 860000 {
		t.Fatalf("Inspect upgraded: %+v err=%v", upInfo, err)
	}
}

func TestOTSParserRejectsHexlifyAmplificationAndDeepForks(t *testing.T) {
	var dig [32]byte
	// 30 consecutive opHexlify would turn 32 bytes into 32 GiB without a cap.
	hexOps := append(bytes.Repeat([]byte{opHexlify}, 30), BuildTestBitcoinAttestation(100)...)
	p := &Proof{Digest: dig, Ops: hexOps}
	if _, err := p.Inspect(); !errors.Is(err, ErrInvalidOTS) {
		t.Errorf("30x opHexlify Inspect err = %v, want ErrInvalidOTS", err)
	}

	// Deep opFork chain exceeding maxOTSDepth.
	forkOps := append(bytes.Repeat([]byte{opFork}, 200), BuildTestBitcoinAttestation(100)...)
	p2 := &Proof{Digest: dig, Ops: forkOps}
	if _, err := p2.Inspect(); !errors.Is(err, ErrInvalidOTS) {
		t.Errorf("200x opFork Inspect err = %v, want ErrInvalidOTS", err)
	}
	if _, err := mergeOpTrees([][]byte{forkOps, BuildTestBitcoinAttestation(100)}); !errors.Is(err, ErrInvalidOTS) {
		t.Errorf("200x opFork mergeOpTrees err = %v, want ErrInvalidOTS", err)
	}

	// opAppend pushing curMsg over cap.
	var big bytes.Buffer
	big.WriteByte(opAppend)
	writeVarBytes(&big, bytes.Repeat([]byte{'x'}, 5000))
	big.Write(BuildTestBitcoinAttestation(100))
	p3 := &Proof{Digest: dig, Ops: big.Bytes()}
	if _, err := p3.Inspect(); !errors.Is(err, ErrInvalidOTS) {
		t.Errorf("oversized opAppend Inspect err = %v, want ErrInvalidOTS", err)
	}
}

func TestOTSUpgradeRejectsMalformedCalendarURL(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var dig [32]byte
	badURLs := []string{
		srv.URL + "/internal?foo=bar",
		strings.Replace(srv.URL, "http://", "http://user@", 1),
		srv.URL + "/a/../b",
		"file:///etc/passwd",
		srv.URL + "#frag",
	}
	for _, u := range badURLs {
		raw := BuildTestPendingProof(dig, u)
		_, _, _, err := Upgrade(context.Background(), srv.Client(), raw)
		if !errors.Is(err, ErrInvalidOTS) {
			t.Errorf("Upgrade(%q) err = %v, want ErrInvalidOTS", u, err)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("Upgrade contacted malformed calendar URL %d times, want 0", hits.Load())
	}
}
