package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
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

func TestDefaultDataDir(t *testing.T) {
	t.Setenv("TIMESTAMP_DATA_DIR", "")
	t.Setenv("TIMESTAMP_DATA", "")
	if got, want := defaultDataDir(), config.Default().DataDir; got != want {
		t.Fatalf("unset: got %q, want %q", got, want)
	}
	t.Setenv("TIMESTAMP_DATA", "/alt/data")
	if got := defaultDataDir(); got != "/alt/data" {
		t.Fatalf("TIMESTAMP_DATA fallback: got %q, want /alt/data", got)
	}
	t.Setenv("TIMESTAMP_DATA_DIR", "/primary/data")
	if got := defaultDataDir(); got != "/primary/data" {
		t.Fatalf("TIMESTAMP_DATA_DIR precedence: got %q, want /primary/data", got)
	}
}

func TestReadPasswordFromStdin(t *testing.T) {
	got, err := readPasswordFromStdin(strings.NewReader("s3cret-pass\r\nextra"))
	if err != nil {
		t.Fatalf("CRLF line: %v", err)
	}
	if got != "s3cret-pass" {
		t.Fatalf("CRLF line: got %q, want %q", got, "s3cret-pass")
	}
	got, err = readPasswordFromStdin(strings.NewReader("no-newline"))
	if err != nil {
		t.Fatalf("EOF without newline: %v", err)
	}
	if got != "no-newline" {
		t.Fatalf("EOF without newline: got %q, want %q", got, "no-newline")
	}
	if _, err := readPasswordFromStdin(strings.NewReader("")); err == nil {
		t.Fatal("empty reader: want error, got nil")
	}
}

func withStdin(t *testing.T, content string) {
	t.Helper()
	orig := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	if _, err := w.WriteString(content); err != nil {
		_ = w.Close()
		_ = r.Close()
		t.Fatalf("write pipe: %v", err)
	}
	_ = w.Close()
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = orig
		_ = r.Close()
	})
}

func TestRunBootstrapPasswordStdinAndTitle(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")

	// Reject conflicting --password and --password-stdin.
	withStdin(t, "pw-stdin\n")
	if code := runBootstrap([]string{
		"--data", dataDir,
		"--username", "sam",
		"--password", "pw-flag",
		"--password-stdin",
	}); code == 0 {
		t.Fatal("expected non-zero exit when both --password and --password-stdin are set")
	}

	// Reject empty stdin password.
	withStdin(t, "\r\n")
	if code := runBootstrap([]string{
		"--data", dataDir,
		"--username", "sam",
		"--password-stdin",
	}); code == 0 {
		t.Fatal("expected non-zero exit for empty stdin password")
	}

	// Valid bootstrap with --password-stdin and --title.
	withStdin(t, "strong-test-pass\r\n")
	if code := runBootstrap([]string{
		"--data", dataDir,
		"--username", "sam",
		"--display-name", "Sam",
		"--archive", "my-family",
		"--title", "My Family",
		"--password-stdin",
	}); code != 0 {
		t.Fatalf("bootstrap failed with code %d", code)
	}

	sqlDB, err := db.Open(config.Config{DataDir: dataDir}.DBPath())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer sqlDB.Close()

	var slug, title string
	if err := sqlDB.QueryRow(`SELECT slug, title FROM archives WHERE slug = 'my-family'`).Scan(&slug, &title); err != nil {
		t.Fatalf("query archive: %v", err)
	}
	if slug != "my-family" || title != "My Family" {
		t.Fatalf("archive = (%q, %q), want (%q, %q)", slug, title, "my-family", "My Family")
	}

	authSvc := auth.NewService(sqlDB)
	if _, err := authSvc.LoginPassword(context.Background(), "sam", "strong-test-pass"); err != nil {
		t.Fatalf("login with stdin password failed: %v", err)
	}
}

func TestRunReclaimPasswordStdin(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	withStdin(t, "initial-password\n")
	if code := runBootstrap([]string{
		"--data", dataDir,
		"--username", "sam",
		"--archive", "",
		"--password-stdin",
	}); code != 0 {
		t.Fatalf("bootstrap failed with code %d", code)
	}

	sqlDB, err := db.Open(config.Config{DataDir: dataDir}.DBPath())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	authSvc := auth.NewService(sqlDB)
	oldSess, err := authSvc.LoginPassword(context.Background(), "sam", "initial-password")
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("initial login: %v", err)
	}
	_ = sqlDB.Close()

	// Reject conflicting flags.
	withStdin(t, "new-password\n")
	if code := runReclaim([]string{"sam", "--data", dataDir, "--password", "flag-pw", "--password-stdin"}); code == 0 {
		t.Fatal("expected non-zero exit when both --password and --password-stdin are set")
	}
	withStdin(t, "new-password\n")
	if code := runReclaim([]string{"sam", "--data", dataDir, "--password-prompt", "--password-stdin"}); code == 0 {
		t.Fatal("expected non-zero exit when both --password-prompt and --password-stdin are set")
	}

	// Reject empty stdin password.
	withStdin(t, "\n")
	if code := runReclaim([]string{"sam", "--data", dataDir, "--password-stdin"}); code == 0 {
		t.Fatal("expected non-zero exit for empty stdin password")
	}

	// Valid reclaim via --password-stdin.
	withStdin(t, "rotated-password\r\n")
	if code := runReclaim([]string{"sam", "--data", dataDir, "--password-stdin", "--enable"}); code != 0 {
		t.Fatalf("reclaim failed with code %d", code)
	}

	sqlDB, err = db.Open(config.Config{DataDir: dataDir}.DBPath())
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer sqlDB.Close()
	authSvc = auth.NewService(sqlDB)

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8765/api/v1/me/profile", nil)
	req.Header.Set("Authorization", "Bearer "+oldSess.Token)
	if _, err := authSvc.AuthenticateRequest(context.Background(), req, "http://127.0.0.1:8765/api/v1/me/profile", nil); err == nil {
		t.Fatal("expected prior session token to be revoked after reclaim")
	}
	if _, err := authSvc.LoginPassword(context.Background(), "sam", "rotated-password"); err != nil {
		t.Fatalf("login with rotated password failed: %v", err)
	}
}
