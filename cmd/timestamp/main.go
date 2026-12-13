package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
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
  serve      Run the TimeStamp HTTP API server and nightly backup loop
  bootstrap  Create the first admin account (and optional initial archive)
  check      Verify single-filesystem layout, server.key, and SQLite migrations
  reindex    Rebuild SQLite index tables from archive folders on disk
  backup     Write a VACUUM INTO SQLite backup copy to <data>/backups/
  version    Print version`)
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dataDir := fs.String("data", config.Default().DataDir, "path to TimeStamp data directory")
	listen := fs.String("listen", config.Default().ListenAddr, "HTTP listen address")
	_ = fs.Parse(args)

	cfg := config.Config{DataDir: *dataDir, ListenAddr: *listen}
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
	handler := api.NewServer(cfg, sqlDB, authSvc)

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Nightly VACUUM INTO backup ticker.
	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if _, bErr := db.Backup(ctx, sqlDB, cfg.BackupsDir(), now.UTC()); bErr != nil {
					fmt.Fprintf(os.Stderr, "nightly backup error: %v\n", bErr)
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
