package main

import (
	"testing"

	"github.com/homebrew-gh/timestamp/internal/config"
)

func TestEnvOr(t *testing.T) {
	t.Setenv("TIMESTAMP_TEST_ENVOR", "")
	if got := envOr("TIMESTAMP_TEST_ENVOR", "fallback"); got != "fallback" {
		t.Errorf("empty env: got %q, want %q", got, "fallback")
	}
	t.Setenv("TIMESTAMP_TEST_ENVOR", "   \t  ")
	if got := envOr("TIMESTAMP_TEST_ENVOR", "fallback"); got != "fallback" {
		t.Errorf("whitespace env: got %q, want %q", got, "fallback")
	}
	t.Setenv("TIMESTAMP_TEST_ENVOR", "  /data  ")
	if got := envOr("TIMESTAMP_TEST_ENVOR", "fallback"); got != "/data" {
		t.Errorf("trimmed env: got %q, want %q", got, "/data")
	}
}

func TestServeDefaultsFromEnv(t *testing.T) {
	for _, k := range []string{
		"TIMESTAMP_DATA_DIR",
		"TIMESTAMP_DATA",
		"TIMESTAMP_LISTEN",
		"TIMESTAMP_PUBLIC_URL",
		"TIMESTAMP_ALSO_URLS",
		"TIMESTAMP_TRUST_PROXY",
		"TIMESTAMP_TRUSTED_PROXIES",
	} {
		t.Setenv(k, "")
	}

	def := config.Default()
	got := serveDefaultsFromEnv()
	if got.DataDir != def.DataDir || got.ListenAddr != def.ListenAddr || got.PublicURL != def.PublicURL || got.AlsoURLs != "" || got.TrustProxy != false || got.TrustedProxies != "127.0.0.1/32,::1/128" {
		t.Fatalf("unset env defaults = %+v, want matching config.Default() (%+v)", got, def)
	}

	// TIMESTAMP_DATA acts as fallback alias when TIMESTAMP_DATA_DIR is unset.
	t.Setenv("TIMESTAMP_DATA", "/alt/data")
	if got := serveDefaultsFromEnv(); got.DataDir != "/alt/data" {
		t.Errorf("TIMESTAMP_DATA fallback = %q, want /alt/data", got.DataDir)
	}

	t.Setenv("TIMESTAMP_DATA_DIR", "/srv/timestamp")
	t.Setenv("TIMESTAMP_LISTEN", "0.0.0.0:9000")
	t.Setenv("TIMESTAMP_PUBLIC_URL", "https://time.example.com")
	t.Setenv("TIMESTAMP_ALSO_URLS", "https://timestamp.local,http://abc.onion")
	t.Setenv("TIMESTAMP_TRUST_PROXY", "true")
	t.Setenv("TIMESTAMP_TRUSTED_PROXIES", "10.0.0.0/8,172.16.0.0/12")

	got = serveDefaultsFromEnv()
	if got.DataDir != "/srv/timestamp" {
		t.Errorf("DataDir = %q, want /srv/timestamp", got.DataDir)
	}
	if got.ListenAddr != "0.0.0.0:9000" {
		t.Errorf("ListenAddr = %q, want 0.0.0.0:9000", got.ListenAddr)
	}
	if got.PublicURL != "https://time.example.com" {
		t.Errorf("PublicURL = %q, want https://time.example.com", got.PublicURL)
	}
	if got.AlsoURLs != "https://timestamp.local,http://abc.onion" {
		t.Errorf("AlsoURLs = %q, want https://timestamp.local,http://abc.onion", got.AlsoURLs)
	}
	if !got.TrustProxy {
		t.Errorf("TrustProxy = false, want true")
	}
	if got.TrustedProxies != "10.0.0.0/8,172.16.0.0/12" {
		t.Errorf("TrustedProxies = %q, want 10.0.0.0/8,172.16.0.0/12", got.TrustedProxies)
	}
}

func TestParseAlsoURLs(t *testing.T) {
	urls, err := parseAlsoURLs(" https://timestamp.local/ , http://abc123.onion , ")
	if err != nil {
		t.Fatalf("parseAlsoURLs valid: %v", err)
	}
	if len(urls) != 2 || urls[0] != "https://timestamp.local" || urls[1] != "http://abc123.onion" {
		t.Fatalf("parseAlsoURLs valid = %#v", urls)
	}
	for _, bad := range []string{"not-a-url", "ftp://example.com", "https://", "//example.com"} {
		if _, err := parseAlsoURLs(bad); err == nil {
			t.Errorf("parseAlsoURLs(%q) = nil error, want error", bad)
		}
	}
}
