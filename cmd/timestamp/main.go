package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/api"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/homebrew-gh/timestamp/internal/mcpserver"
	"github.com/homebrew-gh/timestamp/internal/secrets"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"
)

var version = "0.1.0-dev"

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

type serveEnvDefaults struct {
	DataDir        string
	ListenAddr     string
	PublicURL      string
	AlsoURLs       string
	TrustProxy     bool
	TrustedProxies string
}

func defaultDataDir() string {
	return envOr("TIMESTAMP_DATA_DIR", envOr("TIMESTAMP_DATA", config.Default().DataDir))
}

func serveDefaultsFromEnv() serveEnvDefaults {
	def := config.Default()
	return serveEnvDefaults{
		DataDir:        defaultDataDir(),
		ListenAddr:     envOr("TIMESTAMP_LISTEN", def.ListenAddr),
		PublicURL:      envOr("TIMESTAMP_PUBLIC_URL", def.PublicURL),
		AlsoURLs:       envOr("TIMESTAMP_ALSO_URLS", ""),
		TrustProxy:     strings.EqualFold(strings.TrimSpace(os.Getenv("TIMESTAMP_TRUST_PROXY")), "true"),
		TrustedProxies: envOr("TIMESTAMP_TRUSTED_PROXIES", "127.0.0.1/32,::1/128"),
	}
}

func parseAlsoURLs(raw string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		s := strings.TrimRight(strings.TrimSpace(part), "/")
		if s == "" {
			continue
		}
		u, err := url.Parse(s)
		if err != nil || !u.IsAbs() || u.Host == "" || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
			return nil, fmt.Errorf("invalid URL %q (want absolute http:// or https:// URL)", s)
		}
		out = append(out, s)
	}
	return out, nil
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	switch os.Args[1] {
	case "version":
		fmt.Printf("timestamp %s\n", version)
	case "serve":
		os.Exit(runServe(os.Args[2:]))
	case "bootstrap":
		os.Exit(runBootstrap(os.Args[2:]))
	case "check":
		os.Exit(runCheck(os.Args[2:]))
	case "reindex":
		os.Exit(runReindex(os.Args[2:]))
	case "backup":
		os.Exit(runBackup(os.Args[2:]))
	case "restore":
		os.Exit(runRestore(os.Args[2:]))
	case "reclaim":
		os.Exit(runReclaim(os.Args[2:]))
	case "secrets":
		os.Exit(runSecrets(os.Args[2:]))
	case "mcp":
		os.Exit(runMCP(os.Args[2:]))
	case "theme":
		os.Exit(runTheme(os.Args[2:]))
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `TimeStamp — self-hosted personal & family archive

Usage:
  timestamp <command> [flags]

Commands:
  serve      Run the TimeStamp HTTP API server and scheduled backup loop
  bootstrap  Create the first admin account (and optional initial archive)
  reclaim    Restore access to an unclaimed user after archives-only DB recovery
  check      Verify single-filesystem layout, server.key, and SQLite migrations
  reindex    Rebuild SQLite index tables from archive folders on disk
  backup     Write a VACUUM INTO SQLite backup copy to <data>/backups/
  restore    Restore timestamp.db from a backup snapshot and reconcile disk
  secrets    Manage encryption keys (rotate-key)
  mcp        Serve MCP tools on stdio for a local agent (key in TIMESTAMP_TOKEN)
  theme      Build and check a theme against demo data (theme serve|check <folder>)
  version    Print version`)
}

func requireExistingDataDir(absData string) error {
	fi, err := os.Stat(absData)
	if err != nil {
		return fmt.Errorf("data directory %q does not exist (run 'timestamp bootstrap' first): %w", absData, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("data path %q is not a directory", absData)
	}
	return nil
}

func runServe(args []string) int {
	reordered := reorderFlagsFirst(args, map[string]bool{
		"data":                   true,
		"timezone":               true,
		"listen":                 true,
		"public-url":             true,
		"also-urls":              true,
		"trusted-proxies":        true,
		"transcribe-url":         true,
		"transcribe-model":       true,
		"ots-calendars":          true,
		"outbound-allowed-hosts": true,
		"embed-url":              true,
		"embed-model":            true,
		"embed-query-prefix":     true,
		"embed-doc-prefix":       true,
		"embed-min-score":        true,
		"embed-margin":           true,
	})
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	envDef := serveDefaultsFromEnv()
	dataDir := fs.String("data", envDef.DataDir, "path to TimeStamp data directory (env: TIMESTAMP_DATA_DIR)")
	listen := fs.String("listen", envDef.ListenAddr, "HTTP listen address (env: TIMESTAMP_LISTEN)")
	publicURL := fs.String("public-url", envDef.PublicURL, "canonical public base URL for NIP-98 verification and cookies (env: TIMESTAMP_PUBLIC_URL)")
	alsoURLsCSV := fs.String("also-urls", envDef.AlsoURLs, "comma-separated additional public URLs accepted for CSRF Origin and NIP-98 u checks (env: TIMESTAMP_ALSO_URLS)")
	trustProxy := fs.Bool("trust-proxy", envDef.TrustProxy, "trust X-Forwarded-For and X-Forwarded-Proto from --trusted-proxies (env: TIMESTAMP_TRUST_PROXY)")
	trustedProxiesCSV := fs.String("trusted-proxies", envDef.TrustedProxies, "comma-separated proxy IPs/CIDRs trusted when --trust-proxy is enabled (env: TIMESTAMP_TRUSTED_PROXIES)")
	transcribeURL := fs.String("transcribe-url", os.Getenv("TRANSCRIBE_URL"), "OpenAI-compatible transcription URL")
	defaultTxModel := strings.TrimSpace(os.Getenv("TRANSCRIBE_MODEL"))
	if defaultTxModel == "" {
		defaultTxModel = config.DefaultTranscribeModel
	}
	transcribeModel := fs.String("transcribe-model", defaultTxModel, "model name sent to OpenAI-compatible transcription endpoint")
	transcribeLocal := fs.Bool("transcribe-local", os.Getenv("TRANSCRIBE_LOCAL") == "true", "treat transcription URL as local regardless of hostname")
	allowRemoteTx := fs.Bool("allow-remote-transcription", os.Getenv("ALLOW_REMOTE_TRANSCRIPTION") == "true", "allow remote transcription for explicitly opted-in entries/archives")
	otsEnabled := fs.Bool("ots", os.Getenv("OTS_ENABLED") == "true", "enable OpenTimestamps sealing/upgrading")
	otsCalendarsCSV := fs.String("ots-calendars", os.Getenv("OTS_CALENDARS"), "comma-separated OTS calendar URLs")
	allowedHostsCSV := fs.String("outbound-allowed-hosts", os.Getenv("OUTBOUND_ALLOWED_HOSTS"), "comma-separated hosts/CIDRs allowed for admin outbound integrations")
	timezone := fs.String("timezone", os.Getenv("TIMESTAMP_TIMEZONE"), "home time zone (IANA name, e.g. America/New_York) for entry dates and the day's weather and news; default the machine's own")
	embedURL := fs.String("embed-url", os.Getenv("EMBED_URL"), "OpenAI-compatible embeddings URL for search by meaning; its host must be in --outbound-allowed-hosts")
	defaultEmbedModel := strings.TrimSpace(os.Getenv("EMBED_MODEL"))
	if defaultEmbedModel == "" {
		defaultEmbedModel = config.DefaultEmbedModel
	}
	embedModel := fs.String("embed-model", defaultEmbedModel, "embedding model name")
	embedQueryPrefix := fs.String("embed-query-prefix", os.Getenv("EMBED_QUERY_PREFIX"), "text put before search queries (default: the model's own)")
	embedDocPrefix := fs.String("embed-doc-prefix", os.Getenv("EMBED_DOC_PREFIX"), "text put before entry passages (default: the model's own)")
	embedMinScore := fs.String("embed-min-score", os.Getenv("EMBED_MIN_SCORE"), "similarity floor for search by meaning (default 0.45)")
	embedMargin := fs.String("embed-margin", os.Getenv("EMBED_MARGIN"), "keep meaning matches within this much of the best one; 0 turns it off (default 0.08)")
	_ = fs.Parse(reordered)
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
	var queryPrefixPtr, docPrefixPtr *string
	if _, env := os.LookupEnv("EMBED_QUERY_PREFIX"); env || setFlags["embed-query-prefix"] {
		queryPrefixPtr = embedQueryPrefix
	}
	if _, env := os.LookupEnv("EMBED_DOC_PREFIX"); env || setFlags["embed-doc-prefix"] {
		docPrefixPtr = embedDocPrefix
	}
	var minScorePtr *float64
	if raw := strings.TrimSpace(*embedMinScore); raw != "" {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil || f < -1 || f > 1 {
			fmt.Fprintf(os.Stderr, "invalid --embed-min-score %q: want a number from -1 to 1\n", raw)
			return 1
		}
		minScorePtr = &f
	}
	homeZone := strings.TrimSpace(*timezone)
	if homeZone == "" {
		homeZone = config.SystemTimezone()
	} else if err := config.CheckTimezone(homeZone); err != nil {
		fmt.Fprintf(os.Stderr, "invalid --timezone: %v\n", err)
		return 1
	}
	var marginPtr *float64
	if raw := strings.TrimSpace(*embedMargin); raw != "" {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil || f < 0 || f > 2 {
			fmt.Fprintf(os.Stderr, "invalid --embed-margin %q: want a number from 0 to 2\n", raw)
			return 1
		}
		marginPtr = &f
	}

	absData, err := config.ResolveDataDir(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "data dir error: %v\n", err)
		return 1
	}
	if err := requireExistingDataDir(absData); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	alsoURLs, err := parseAlsoURLs(*alsoURLsCSV)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid --also-urls: %v\n", err)
		return 1
	}
	var trustedList []string
	for _, item := range strings.Split(*trustedProxiesCSV, ",") {
		if s := strings.TrimSpace(item); s != "" {
			trustedList = append(trustedList, s)
		}
	}
	otsCalendars := config.NormalizeOTSCalendars(splitCSVList(*otsCalendarsCSV))
	if *otsEnabled && len(otsCalendars) == 0 {
		otsCalendars = append([]string(nil), config.DefaultOTSCalendars...)
	}
	txModel := strings.TrimSpace(*transcribeModel)
	if txModel == "" {
		txModel = config.DefaultTranscribeModel
	}
	smtpPort := 0
	if rawPort := strings.TrimSpace(os.Getenv("SMTP_PORT")); rawPort != "" {
		if p, err := strconv.Atoi(rawPort); err == nil && p > 0 && p <= 65535 {
			smtpPort = p
		} else {
			fmt.Fprintf(os.Stderr, "invalid SMTP_PORT %q: want 1-65535\n", rawPort)
			return 1
		}
	}
	cfg := config.Config{
		DataDir:                  absData,
		Timezone:                 homeZone,
		ListenAddr:               *listen,
		PublicURL:                *publicURL,
		AlsoURLs:                 alsoURLs,
		TrustProxy:               *trustProxy,
		TrustedProxies:           trustedList,
		TranscribeURL:            strings.TrimSpace(*transcribeURL),
		TranscribeModel:          txModel,
		TranscribeLocal:          *transcribeLocal,
		AllowRemoteTranscription: *allowRemoteTx,
		OTSEnabled:               *otsEnabled,
		OTSCalendars:             otsCalendars,
		OutboundAllowedHosts:     splitCSVList(*allowedHostsCSV),
		SMTPHost:                 strings.TrimSpace(os.Getenv("SMTP_HOST")),
		SMTPPort:                 smtpPort,
		SMTPUser:                 os.Getenv("SMTP_USER"),
		SMTPPass:                 os.Getenv("SMTP_PASS"),
		SMTPFrom:                 strings.TrimSpace(os.Getenv("SMTP_FROM")),
		EmbedURL:                 strings.TrimSpace(*embedURL),
		EmbedModel:               strings.TrimSpace(*embedModel),
		EmbedQueryPrefix:         queryPrefixPtr,
		EmbedDocPrefix:           docPrefixPtr,
		EmbedMinScore:            minScorePtr,
		EmbedMargin:              marginPtr,
	}
	if err := config.EnsureLayout(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "layout error: %v\n", err)
		return 1
	}
	if err := config.CheckSingleFilesystem(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "filesystem check failed: %v\n", err)
		return 1
	}

	dataLock, err := archive.AcquireDataDirLock(cfg.DataDir, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lock error: %v\n", err)
		return 1
	}
	defer dataLock.Release()

	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "db error: %v\n", err)
		return 1
	}
	defer sqlDB.Close()

	authSvc := auth.NewService(sqlDB)
	handler := api.NewServer(cfg, sqlDB, authSvc)

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	handler.StartWorker(ctx)

	// Wall-clock backup: check immediately at startup, then hourly if >24h old (keep 14).
	if p, ran, bErr := db.BackupIfStale(ctx, sqlDB, cfg.BackupsDir(), time.Now().UTC(), 24*time.Hour, 14); bErr != nil {
		fmt.Fprintf(os.Stderr, "startup backup warning: %v\n", bErr)
	} else if ran {
		fmt.Printf("startup backup written: %s\n", p)
	}
	var backupWg sync.WaitGroup
	backupWg.Add(1)
	go func() {
		defer backupWg.Done()
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if _, _, bErr := db.BackupIfStale(ctx, sqlDB, cfg.BackupsDir(), now.UTC(), 24*time.Hour, 14); bErr != nil {
					fmt.Fprintf(os.Stderr, "scheduled backup error: %v\n", bErr)
				}
			}
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("TimeStamp server listening on http://%s (data: %s, time zone: %s)\n", cfg.ListenAddr, cfg.DataDir, cfg.Timezone)
		errCh <- srv.ListenAndServe()
	}()

	exitCode := 0
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "server error: %v\n", err)
			exitCode = 1
		}
	}
	stop()
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	backupWg.Wait()
	_ = handler.Close()
	return exitCode
}

func runBootstrap(args []string) int {
	reordered := reorderFlagsFirst(args, map[string]bool{
		"data": true, "username": true, "display-name": true, "email": true,
		"password": true, "npub": true, "archive": true, "title": true,
	})
	fs := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	dataDir := fs.String("data", defaultDataDir(), "path to TimeStamp data directory")
	username := fs.String("username", "", "admin username")
	display := fs.String("display-name", "", "admin display name")
	email := fs.String("email", "", "admin email")
	password := fs.String("password", "", "admin password")
	passwordStdin := fs.Bool("password-stdin", false, "read admin password from stdin")
	npub := fs.String("npub", "", "admin Nostr npub or hex pubkey")
	archSlug := fs.String("archive", "family", "initial archive slug to create (empty to skip)")
	archTitle := fs.String("title", "", "initial archive display title (defaults to archive slug)")
	_ = fs.Parse(reordered)

	passwordFlagSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "password" {
			passwordFlagSet = true
		}
	})
	if passwordFlagSet && *passwordStdin {
		fmt.Fprintln(os.Stderr, "bootstrap error: cannot combine --password and --password-stdin")
		return 1
	}
	if *passwordStdin {
		pw, err := readPasswordFromStdin(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read password: %v\n", err)
			return 1
		}
		if pw == "" {
			fmt.Fprintln(os.Stderr, "bootstrap error: password cannot be empty")
			return 1
		}
		*password = pw
	}

	slug := strings.TrimSpace(*archSlug)
	if slug != "" && (strings.ContainsAny(slug, `/\`) || slug == "." || slug == ".." || strings.Contains(slug, "..")) {
		fmt.Fprintf(os.Stderr, "invalid archive slug %q\n", slug)
		return 1
	}
	title := strings.TrimSpace(*archTitle)
	if title == "" {
		title = slug
	}

	absData, err := config.ResolveDataDir(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "data dir error: %v\n", err)
		return 1
	}
	cfg := config.Config{DataDir: absData}
	if err := config.EnsureLayout(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "layout error: %v\n", err)
		return 1
	}
	if err := config.CheckSingleFilesystem(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "filesystem check failed: %v\n", err)
		return 1
	}
	dataLock, err := archive.AcquireDataDirLock(cfg.DataDir, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lock error: %v\n", err)
		return 1
	}
	defer dataLock.Release()

	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "db error: %v\n", err)
		return 1
	}
	defer sqlDB.Close()
	if _, _, err := secrets.RecoverAndLoadKeys(cfg.DataDir, sqlDB); err != nil {
		fmt.Fprintf(os.Stderr, "server key error: %v\n", err)
		return 1
	}

	authSvc := auth.NewService(sqlDB)
	sess, err := authSvc.BootstrapAdmin(context.Background(), *username, *display, *email, *password, *npub)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bootstrap error: %v\n", err)
		return 1
	}
	if slug != "" {
		archPath, err := archive.SafeJoinInside(cfg.ArchivesDir(), slug)
		if err != nil {
			fmt.Fprintf(os.Stderr, "invalid archive slug %q: %v\n", slug, err)
			return 1
		}
		if _, statErr := os.Stat(archPath); statErr == nil {
			fmt.Fprintf(os.Stderr, "archive directory %q already exists\n", archPath)
			return 1
		}
		id, err := uuid.NewV7()
		if err != nil {
			fmt.Fprintf(os.Stderr, "uuid error: %v\n", err)
			return 1
		}
		nowStr := time.Now().UTC().Format(time.RFC3339)
		createdDir, err := archive.InitArchive(cfg.DataDir, archive.ArchiveManifest{
			ID:                  id.String(),
			Slug:                slug,
			Title:               title,
			Kind:                "family",
			WorldContextEnabled: true,
			CreatedUTC:          nowStr,
			Members:             []archive.ArchiveMember{{Username: sess.User.Username, Role: "owner"}},
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "init archive error: %v\n", err)
			return 1
		}
		tx, err := sqlDB.BeginTx(context.Background(), nil)
		if err != nil {
			_ = os.RemoveAll(createdDir)
			fmt.Fprintf(os.Stderr, "db error: %v\n", err)
			return 1
		}
		if _, err := tx.Exec(
			`INSERT INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc) VALUES (?, ?, ?, 'family', ?, 1, ?)`,
			id.String(), slug, title, filepath.ToSlash(filepath.Join("archives", slug)), nowStr,
		); err != nil {
			_ = tx.Rollback()
			_ = os.RemoveAll(createdDir)
			fmt.Fprintf(os.Stderr, "insert archive error: %v\n", err)
			return 1
		}
		if _, err := tx.Exec(
			`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, 'owner')`,
			id.String(), sess.User.ID,
		); err != nil {
			_ = tx.Rollback()
			_ = os.RemoveAll(createdDir)
			fmt.Fprintf(os.Stderr, "insert archive member error: %v\n", err)
			return 1
		}
		if err := tx.Commit(); err != nil {
			_ = os.RemoveAll(createdDir)
			fmt.Fprintf(os.Stderr, "commit archive error: %v\n", err)
			return 1
		}
	}
	fmt.Printf("bootstrapped admin %q (id=%s)\n", sess.User.Username, sess.User.ID)
	return 0
}

func runCheck(args []string) int {
	reordered := reorderFlagsFirst(args, map[string]bool{"data": true})
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	dataDir := fs.String("data", defaultDataDir(), "path to TimeStamp data directory")
	_ = fs.Parse(reordered)

	absData, err := config.ResolveDataDir(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "data dir error: %v\n", err)
		return 1
	}
	if err := requireExistingDataDir(absData); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	*dataDir = absData
	if err := config.EnsureLayout(*dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "layout error: %v\n", err)
		return 1
	}
	if err := config.CheckSingleFilesystem(*dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "filesystem check failed: %v\n", err)
		return 1
	}
	cfg := config.Config{DataDir: absData}

	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "db error: %v\n", err)
		return 1
	}
	if _, rep, err := secrets.RecoverAndLoadKeys(*dataDir, sqlDB); err != nil {
		_ = sqlDB.Close()
		fmt.Fprintf(os.Stderr, "server key error: %v\n", err)
		return 1
	} else if rep.Warning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", rep.Warning)
	}
	_ = sqlDB.Close()
	fmt.Printf("ok: %s verified (single filesystem, server.key, schema v0.1)\n", *dataDir)
	return 0
}

func runReindex(args []string) int {
	reordered := reorderFlagsFirst(args, map[string]bool{"data": true})
	fs := flag.NewFlagSet("reindex", flag.ExitOnError)
	dataDir := fs.String("data", defaultDataDir(), "path to TimeStamp data directory")
	_ = fs.Parse(reordered)

	absData, err := config.ResolveDataDir(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "data dir error: %v\n", err)
		return 1
	}
	if err := requireExistingDataDir(absData); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	*dataDir = absData
	if err := config.EnsureLayout(*dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "layout error: %v\n", err)
		return 1
	}
	if err := config.CheckSingleFilesystem(*dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "filesystem check failed: %v\n", err)
		return 1
	}
	cfg := config.Config{DataDir: *dataDir}
	dataLock, err := archive.AcquireDataDirLock(*dataDir, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lock error: %v\n", err)
		return 1
	}
	defer dataLock.Release()

	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "db error: %v\n", err)
		return 1
	}
	defer sqlDB.Close()
	if _, rep, err := secrets.RecoverAndLoadKeys(*dataDir, sqlDB); err != nil {
		fmt.Fprintf(os.Stderr, "server key error: %v\n", err)
		return 1
	} else if rep.Warning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", rep.Warning)
	}

	rep, err := archive.Reindex(context.Background(), *dataDir, sqlDB)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reindex failed: %v\n", err)
		return 1
	}
	for _, w := range rep.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	fmt.Printf("reindexed %d archive(s), %d entries, %d revisions, %d entities, %d shared events (%d unclaimed users created, %d orphan shared_from nulled, %d temp files cleaned)\n",
		rep.Archives, rep.Entries, rep.Revisions, rep.Entities, rep.SharedEvents,
		rep.UnclaimedUsersCreated, rep.OrphanSharedFromNulled, rep.TempFilesCleaned)
	return 0
}

func runBackup(args []string) int {
	reordered := reorderFlagsFirst(args, map[string]bool{"data": true})
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	dataDir := fs.String("data", defaultDataDir(), "path to TimeStamp data directory")
	_ = fs.Parse(reordered)

	absData, err := config.ResolveDataDir(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "data dir error: %v\n", err)
		return 1
	}
	if err := requireExistingDataDir(absData); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	cfg := config.Config{DataDir: absData}

	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "db error: %v\n", err)
		return 1
	}
	defer sqlDB.Close()

	outPath, err := db.Backup(context.Background(), sqlDB, cfg.BackupsDir(), time.Now().UTC())
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup failed: %v\n", err)
		return 1
	}
	fmt.Printf("backup written: %s\n", outPath)
	return 0
}

// reorderFlagsFirst reorders flags before positional arguments so Go's flag package
// accepts flags both before and after positional arguments (Must-Fix B8).
func reorderFlagsFirst(args []string, valueFlags map[string]bool) []string {
	var flagsOut, posOut []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posOut = append(posOut, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flagsOut = append(flagsOut, a)
			if !strings.Contains(a, "=") {
				name := strings.TrimLeft(a, "-")
				if valueFlags[name] && i+1 < len(args) {
					i++
					flagsOut = append(flagsOut, args[i])
				}
			}
			continue
		}
		posOut = append(posOut, a)
	}
	return append(flagsOut, posOut...)
}

func readPasswordFromStdin(r io.Reader) (string, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func readPasswordNoEcho() (string, error) {
	fd := int(os.Stdin.Fd())
	if oldState, err := unix.IoctlGetTermios(fd, unix.TCGETS); err == nil {
		newState := *oldState
		newState.Lflag &^= unix.ECHO
		if err := unix.IoctlSetTermios(fd, unix.TCSETS, &newState); err == nil {
			defer func() {
				_ = unix.IoctlSetTermios(fd, unix.TCSETS, oldState)
				fmt.Fprintln(os.Stderr)
			}()
		}
	}
	return readPasswordFromStdin(os.Stdin)
}

func runReclaim(args []string) int {
	reordered := reorderFlagsFirst(args, map[string]bool{
		"data":     true,
		"username": true,
		"password": true,
		"npub":     true,
	})
	fs := flag.NewFlagSet("reclaim", flag.ExitOnError)
	dataDir := fs.String("data", defaultDataDir(), "path to TimeStamp data directory")
	username := fs.String("username", "", "username to reclaim")
	password := fs.String("password", "", "new password for account")
	passwordPrompt := fs.Bool("password-prompt", false, "read new password from stdin without echo")
	passwordStdin := fs.Bool("password-stdin", false, "read new password from stdin")
	npub := fs.String("npub", "", "Nostr npub or hex pubkey to attach")
	grantAdmin := fs.Bool("admin", false, "grant admin role to reclaimed user")
	allowEnable := fs.Bool("enable", false, "re-enable a disabled account")
	_ = fs.Parse(reordered)

	if *username == "" && fs.NArg() > 0 {
		*username = fs.Arg(0)
	}
	if strings.TrimSpace(*username) == "" {
		fmt.Fprintln(os.Stderr, "usage: timestamp reclaim <username> [--data ...] [--password-prompt | --password-stdin | --password ...] [--npub ...] [--admin] [--enable]")
		return 2
	}
	passwordFlagSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "password" {
			passwordFlagSet = true
		}
	})
	if *passwordStdin && (passwordFlagSet || *passwordPrompt) {
		fmt.Fprintln(os.Stderr, "reclaim failed: cannot combine --password-stdin with --password or --password-prompt")
		return 1
	}
	if *passwordStdin {
		pw, err := readPasswordFromStdin(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read password: %v\n", err)
			return 1
		}
		if pw == "" {
			fmt.Fprintln(os.Stderr, "reclaim failed: password cannot be empty")
			return 1
		}
		*password = pw
	} else if *passwordPrompt && *password == "" {
		fmt.Fprint(os.Stderr, "New password: ")
		pw, err := readPasswordNoEcho()
		if err != nil {
			fmt.Fprintf(os.Stderr, "read password: %v\n", err)
			return 1
		}
		*password = pw
	}
	if (passwordFlagSet || *passwordPrompt || *passwordStdin) && *password == "" {
		fmt.Fprintln(os.Stderr, "reclaim failed: password cannot be empty")
		return 1
	}

	absData, err := config.ResolveDataDir(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "data dir error: %v\n", err)
		return 1
	}
	if err := requireExistingDataDir(absData); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	cfg := config.Config{DataDir: absData}
	dataLock, err := archive.AcquireDataDirLock(cfg.DataDir, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lock error: %v\n", err)
		return 1
	}
	defer dataLock.Release()

	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "db error: %v\n", err)
		return 1
	}
	defer sqlDB.Close()
	if _, rep, err := secrets.RecoverAndLoadKeys(cfg.DataDir, sqlDB); err != nil {
		fmt.Fprintf(os.Stderr, "server key error: %v\n", err)
		return 1
	} else if rep.Warning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", rep.Warning)
	}

	authSvc := auth.NewService(sqlDB)
	u, err := authSvc.ReclaimUser(context.Background(), *username, *password, *npub, *grantAdmin, *allowEnable)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reclaim failed: %v\n", err)
		return 1
	}
	fmt.Printf("reclaimed user %q (id=%s, role=%s, status=%s)\n", u.Username, u.ID, u.Role, u.Status)
	return 0
}

func runRestore(args []string) int {
	reordered := reorderFlagsFirst(args, map[string]bool{"data": true})
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	dataDir := fs.String("data", defaultDataDir(), "path to TimeStamp data directory")
	_ = fs.Parse(reordered)

	if fs.NArg() == 0 || strings.TrimSpace(fs.Arg(0)) == "" {
		fmt.Fprintln(os.Stderr, "usage: timestamp restore <backup-file> [--data ...]")
		return 2
	}
	backupPath := fs.Arg(0)

	absData, err := config.ResolveDataDir(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "data dir error: %v\n", err)
		return 1
	}
	if err := requireExistingDataDir(absData); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	*dataDir = absData
	if err := config.EnsureLayout(*dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "layout error: %v\n", err)
		return 1
	}
	if err := config.CheckSingleFilesystem(*dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "filesystem check failed: %v\n", err)
		return 1
	}

	cfg := config.Config{DataDir: *dataDir}
	dataLock, err := archive.AcquireDataDirLock(*dataDir, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lock error: %v\n", err)
		return 1
	}
	defer dataLock.Release()

	if err := db.Restore(backupPath, cfg.DBPath()); err != nil {
		fmt.Fprintf(os.Stderr, "restore failed: %v\n", err)
		return 1
	}
	if themesZip := db.CompanionThemesBackupPath(backupPath); themesZip != "" {
		if err := db.RestoreThemes(themesZip, *dataDir); err != nil {
			fmt.Fprintf(os.Stderr, "restore themes failed: %v\n", err)
			return 1
		}
	}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "reopen restored db: %v\n", err)
		return 1
	}
	defer sqlDB.Close()
	if _, rep, err := secrets.RecoverAndLoadKeys(*dataDir, sqlDB); err != nil {
		fmt.Fprintf(os.Stderr, "server key error: %v\n", err)
		return 1
	} else if rep.Warning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", rep.Warning)
	}

	// Must-Fix B5: run full disk->DB reindex and rotate sync_epoch so post-backup entities,
	// hard deletes, soft deletes, and sync cursors are all reconciled accurately.
	rep, err := archive.Reindex(context.Background(), *dataDir, sqlDB)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reindex restored db failed: %v\n", err)
		return 1
	}
	if _, err := db.RotateSyncEpoch(context.Background(), sqlDB); err != nil {
		fmt.Fprintf(os.Stderr, "rotate sync_epoch failed: %v\n", err)
		return 1
	}
	for _, w := range rep.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	fmt.Printf("restored %s -> %s (%d entries, %d entities, %d shared events)\n", backupPath, cfg.DBPath(), rep.Entries, rep.Entities, rep.SharedEvents)
	return 0
}

func runSecrets(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: timestamp secrets rotate-key [--data <dir>]")
		return 2
	}
	sub := ""
	rest := make([]string, 0, len(args))
	if !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		rest = args[1:]
	} else {
		rest = args
	}

	reordered := reorderFlagsFirst(rest, map[string]bool{"data": true})
	fs := flag.NewFlagSet("secrets", flag.ExitOnError)
	dataDir := fs.String("data", defaultDataDir(), "path to TimeStamp data directory")
	_ = fs.Parse(reordered)

	if sub == "" && fs.NArg() > 0 {
		sub = fs.Arg(0)
	}
	if sub != "rotate-key" {
		fmt.Fprintf(os.Stderr, "unknown secrets subcommand %q (usage: timestamp secrets rotate-key --data <dir>)\n", sub)
		return 2
	}

	absData, err := config.ResolveDataDir(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "data dir error: %v\n", err)
		return 1
	}
	if err := requireExistingDataDir(absData); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	secretsDir := filepath.Join(absData, "secrets")
	fi, err := os.Stat(secretsDir)
	if err != nil || !fi.IsDir() {
		fmt.Fprintf(os.Stderr, "secrets directory %q does not exist\n", secretsDir)
		return 1
	}
	dataLock, err := archive.AcquireDataDirLock(absData, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lock error: %v\n", err)
		return 1
	}
	defer dataLock.Release()

	cfg := config.Config{DataDir: absData}
	if _, err := os.Stat(cfg.DBPath()); err != nil {
		fmt.Fprintf(os.Stderr, "database %q does not exist: %v\n", cfg.DBPath(), err)
		return 1
	}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "db error: %v\n", err)
		return 1
	}
	defer sqlDB.Close()

	if err := secrets.RotateKey(absData, sqlDB); err != nil {
		fmt.Fprintf(os.Stderr, "rotate-key failed: %v\n", err)
		return 1
	}
	fmt.Printf("ok: rotated server.key in %s\n", absData)
	return 0
}

func splitCSVList(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// runMCP serves the MCP tools on stdio (SCHEMA §11.4). It never opens a data
// folder: every tool call goes over HTTP to --server with TIMESTAMP_TOKEN.
func runMCP(args []string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	server := fs.String("server", "http://127.0.0.1:8765", "TimeStamp server base URL")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	tok := strings.TrimSpace(os.Getenv("TIMESTAMP_TOKEN"))
	if tok == "" {
		fmt.Fprintln(os.Stderr, "timestamp mcp:", mcpserver.ErrNoToken)
		return 2
	}
	api := &mcpserver.API{Base: strings.TrimRight(*server, "/"), Token: tok, Client: &http.Client{Timeout: 5 * time.Minute}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := mcpserver.New(api, version).Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "timestamp mcp:", err)
		return 1
	}
	return 0
}
