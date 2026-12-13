package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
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
  check      Verify single-filesystem layout, server.key, and SQLite migrations
  reindex    Rebuild SQLite index tables from archive folders on disk
  backup     Write a VACUUM INTO SQLite backup copy to <data>/backups/
  version    Print version`)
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
