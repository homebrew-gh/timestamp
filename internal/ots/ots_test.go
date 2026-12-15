package ots

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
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
