package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/api"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

const version = "0.1.0-dev"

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
  version    Print version`)
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dataDir := fs.String("data", config.Default().DataDir, "path to TimeStamp data directory")
	listen := fs.String("listen", config.Default().ListenAddr, "HTTP listen address")
	publicURL := fs.String("public-url", config.Default().PublicURL, "canonical public base URL for NIP-98 verification and cookies")
	trustProxy := fs.Bool("trust-proxy", false, "trust X-Forwarded-Proto and X-Forwarded-Host headers from a reverse proxy")
	_ = fs.Parse(args)

	cfg := config.Config{DataDir: *dataDir, ListenAddr: *listen, PublicURL: *publicURL, TrustProxy: *trustProxy}
	if err := config.EnsureLayout(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "layout error: %v\n", err)
		return 1
	}
	if err := config.CheckSingleFilesystem(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "filesystem check failed: %v\n", err)
		return 1
	}
	if _, err := config.EnsureServerKey(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "server key error: %v\n", err)
		return 1
	}

	dataLock, err := archive.AcquireDataDirLock(cfg.DataDir, false)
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

	// Wall-clock backup: check immediately at startup, then hourly if >24h old (keep 14).
	if p, ran, bErr := db.BackupIfStale(ctx, sqlDB, cfg.BackupsDir(), time.Now().UTC(), 24*time.Hour, 14); bErr != nil {
		fmt.Fprintf(os.Stderr, "startup backup warning: %v\n", bErr)
	} else if ran {
		fmt.Printf("startup backup written: %s\n", p)
	}
	go func() {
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
		fmt.Printf("TimeStamp server listening on http://%s (data: %s)\n", cfg.ListenAddr, cfg.DataDir)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		return 0
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "server error: %v\n", err)
			return 1
		}
		return 0
	}
}

func runBootstrap(args []string) int {
	fs := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	dataDir := fs.String("data", config.Default().DataDir, "path to TimeStamp data directory")
	username := fs.String("username", "", "admin username")
	display := fs.String("display-name", "", "admin display name")
	email := fs.String("email", "", "admin email")
	password := fs.String("password", "", "admin password")
	npub := fs.String("npub", "", "admin Nostr npub or hex pubkey")
	archSlug := fs.String("archive", "family", "initial archive slug to create (empty to skip)")
	_ = fs.Parse(args)

	cfg := config.Config{DataDir: *dataDir}
	if err := config.EnsureLayout(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "layout error: %v\n", err)
		return 1
	}
	if err := config.CheckSingleFilesystem(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "filesystem check failed: %v\n", err)
		return 1
	}
	if _, err := config.EnsureServerKey(cfg.DataDir); err != nil {
		fmt.Fprintf(os.Stderr, "server key error: %v\n", err)
		return 1
	}
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "db error: %v\n", err)
		return 1
	}
	defer sqlDB.Close()

	authSvc := auth.NewService(sqlDB)
	sess, err := authSvc.BootstrapAdmin(context.Background(), *username, *display, *email, *password, *npub)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bootstrap error: %v\n", err)
		return 1
	}
	if *archSlug != "" {
		id, _ := uuid.NewV7()
		nowStr := time.Now().UTC().Format(time.RFC3339)
		_, _ = sqlDB.Exec(
			`INSERT INTO archives (id, slug, title, kind, disk_dir, world_context_enabled, created_utc) VALUES (?, ?, ?, 'family', ?, 1, ?)`,
			id.String(), *archSlug, *archSlug, filepath.ToSlash(filepath.Join("archives", *archSlug)), nowStr,
		)
		_, _ = sqlDB.Exec(
			`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, 'owner')`,
			id.String(), sess.User.ID,
		)
		_, _ = archive.InitArchive(cfg.DataDir, archive.ArchiveManifest{
			ID:                  id.String(),
			Slug:                *archSlug,
			Title:               *archSlug,
			Kind:                "family",
			WorldContextEnabled: true,
			CreatedUTC:          nowStr,
			Members:             []archive.ArchiveMember{{Username: sess.User.Username, Role: "owner"}},
		})
	}
	fmt.Printf("bootstrapped admin %q (id=%s)\n", sess.User.Username, sess.User.ID)
	return 0
}

func runCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	dataDir := fs.String("data", config.Default().DataDir, "path to TimeStamp data directory")
	_ = fs.Parse(args)

	if err := config.EnsureLayout(*dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "layout error: %v\n", err)
		return 1
	}
	if err := config.CheckSingleFilesystem(*dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "filesystem check failed: %v\n", err)
		return 1
	}
	if _, err := config.EnsureServerKey(*dataDir); err != nil {
		fmt.Fprintf(os.Stderr, "server key error: %v\n", err)
		return 1
	}
	cfg := config.Config{DataDir: *dataDir}
	dataLock, err := archive.AcquireDataDirLock(*dataDir, false)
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
	_ = sqlDB.Close()
	fmt.Printf("ok: %s verified (single filesystem, server.key, schema v0.1)\n", *dataDir)
	return 0
}

func runReindex(args []string) int {
	fs := flag.NewFlagSet("reindex", flag.ExitOnError)
	dataDir := fs.String("data", config.Default().DataDir, "path to TimeStamp data directory")
	_ = fs.Parse(args)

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
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	dataDir := fs.String("data", config.Default().DataDir, "path to TimeStamp data directory")
	_ = fs.Parse(args)

	cfg := config.Config{DataDir: *dataDir}
	dataLock, err := archive.AcquireDataDirLock(*dataDir, false)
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

	outPath, err := db.Backup(context.Background(), sqlDB, cfg.BackupsDir(), time.Now().UTC())
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup failed: %v\n", err)
		return 1
	}
	fmt.Printf("backup written: %s\n", outPath)
	return 0
}

// extractFirstPositional removes the first non-flag argument from args while preserving flag pairs.
func extractFirstPositional(args []string) (pos string, flagArgs []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if pos == "" && !strings.HasPrefix(a, "-") {
			pos = a
			continue
		}
		flagArgs = append(flagArgs, a)
	}
	return pos, flagArgs
}

func runReclaim(args []string) int {
	posUser, flagArgs := extractFirstPositional(args)
	fs := flag.NewFlagSet("reclaim", flag.ExitOnError)
	dataDir := fs.String("data", config.Default().DataDir, "path to TimeStamp data directory")
	username := fs.String("username", posUser, "username to reclaim")
	password := fs.String("password", "", "new password for account")
	passwordPrompt := fs.Bool("password-prompt", false, "read new password from stdin")
	npub := fs.String("npub", "", "Nostr npub or hex pubkey to attach")
	grantAdmin := fs.Bool("admin", false, "grant admin role to reclaimed user")
	_ = fs.Parse(flagArgs)

	if *username == "" && fs.NArg() > 0 {
		*username = fs.Arg(0)
	}
	if strings.TrimSpace(*username) == "" {
		fmt.Fprintln(os.Stderr, "usage: timestamp reclaim <username> [--data ...] [--password-prompt | --password ...] [--npub ...] [--admin]")
		return 2
	}
	if *passwordPrompt && *password == "" {
		fmt.Fprint(os.Stderr, "New password: ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && len(line) == 0 {
			fmt.Fprintf(os.Stderr, "read password: %v\n", err)
			return 1
		}
		*password = strings.TrimRight(line, "\r\n")
	}

	cfg := config.Config{DataDir: *dataDir}
	dataLock, err := archive.AcquireDataDirLock(*dataDir, false)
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
	u, err := authSvc.ReclaimUser(context.Background(), *username, *password, *npub, *grantAdmin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reclaim failed: %v\n", err)
		return 1
	}
	fmt.Printf("reclaimed user %q (id=%s, role=%s, status=%s)\n", u.Username, u.ID, u.Role, u.Status)
	return 0
}

func runRestore(args []string) int {
	posPath, flagArgs := extractFirstPositional(args)
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	dataDir := fs.String("data", config.Default().DataDir, "path to TimeStamp data directory")
	_ = fs.Parse(flagArgs)

	backupPath := posPath
	if backupPath == "" && fs.NArg() > 0 {
		backupPath = fs.Arg(0)
	}
	if strings.TrimSpace(backupPath) == "" {
		fmt.Fprintln(os.Stderr, "usage: timestamp restore <backup-file> [--data ...]")
		return 2
	}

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
	sqlDB, err := db.Open(cfg.DBPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "reopen restored db: %v\n", err)
		return 1
	}
	defer sqlDB.Close()

	rep, err := archive.ReconcileStartup(context.Background(), *dataDir, sqlDB, archive.NewEntryLocker())
	if err != nil {
		fmt.Fprintf(os.Stderr, "reconcile restored db failed: %v\n", err)
		return 1
	}
	fmt.Printf("restored %s -> %s (%d folders moved, %d entries synced)\n", backupPath, cfg.DBPath(), rep.FoldersMoved, rep.EntriesSynced)
	return 0
}
