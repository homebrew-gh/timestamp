package jobs

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/db"
)

func setupJobsTestDB(t *testing.T) *sql.DB {
	t.Helper()
	sqlDB, err := db.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB
}

func TestWorkerRetryBackoffUnknownAndExpiredLease(t *testing.T) {
	sqlDB := setupJobsTestDB(t)
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	w := NewWorker(sqlDB, "w1")
	w.SetNowForTest(func() time.Time { return now })

	past := now.Add(-time.Minute).Format(time.RFC3339)
	future := now.Add(time.Hour).Format(time.RFC3339)

	// 1. Expired running job at max_attempts -> fails with exact message.
	_, err := sqlDB.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, leased_by, lease_expires_utc, created_utc)
		 VALUES ('j-exp', 'noop', '{}', 'running', 5, 5, ?, 'dead', ?, ?)`, past, past, past)
	if err != nil {
		t.Fatal(err)
	}
	// 2. Active lease held by another worker -> untouched.
	_, err = sqlDB.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, leased_by, lease_expires_utc, created_utc)
		 VALUES ('j-held', 'noop', '{}', 'running', 1, 5, ?, 'other', ?, ?)`, past, future, past)
	if err != nil {
		t.Fatal(err)
	}
	// 3. Unknown job kind -> fails at once.
	_, err = sqlDB.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES ('j-unk', 'does_not_exist', '{}', 'queued', 0, 5, ?, ?)`, past, past)
	if err != nil {
		t.Fatal(err)
	}
	// 4. Transient error -> requeues with 30s backoff.
	_, err = sqlDB.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES ('j-retry', 'transient', '{}', 'queued', 0, 5, ?, ?)`, past, past)
	if err != nil {
		t.Fatal(err)
	}
	w.Register("transient", func(ctx context.Context, j Job) error {
		return Transient(errors.New("temporary blip"))
	})

	if err := w.RunUntilIdle(context.Background()); err != nil {
		t.Fatalf("RunUntilIdle: %v", err)
	}

	var status, leasedBy, lastErr, runAfter string
	if err := sqlDB.QueryRow(`SELECT status, COALESCE(last_error,'') FROM jobs WHERE id='j-exp'`).Scan(&status, &lastErr); err != nil || status != "failed" || lastErr != "lease expired after max_attempts" {
		t.Fatalf("expired job = %q %q err=%v", status, lastErr, err)
	}
	if err := sqlDB.QueryRow(`SELECT status, COALESCE(leased_by,'') FROM jobs WHERE id='j-held'`).Scan(&status, &leasedBy); err != nil || status != "running" || leasedBy != "other" {
		t.Fatalf("held job = %q %q err=%v", status, leasedBy, err)
	}
	if err := sqlDB.QueryRow(`SELECT status, COALESCE(last_error,'') FROM jobs WHERE id='j-unk'`).Scan(&status, &lastErr); err != nil || status != "failed" || lastErr == "" {
		t.Fatalf("unknown job = %q %q err=%v", status, lastErr, err)
	}
	if err := sqlDB.QueryRow(`SELECT status, run_after_utc, COALESCE(last_error,'') FROM jobs WHERE id='j-retry'`).Scan(&status, &runAfter, &lastErr); err != nil || status != "queued" || runAfter != now.Add(30*time.Second).Format(time.RFC3339) {
		t.Fatalf("retry job = %q runAfter=%q lastErr=%q err=%v", status, runAfter, lastErr, err)
	}
}

func TestWorkerDeferDoesNotConsumeAttempts(t *testing.T) {
	sqlDB := setupJobsTestDB(t)
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	w := NewWorker(sqlDB, "w1")
	w.SetNowForTest(func() time.Time { return now })

	past := now.Add(-time.Minute).Format(time.RFC3339)
	if _, err := sqlDB.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES ('j-def', 'wait', '{}', 'queued', 0, 2, ?, ?)`, past, past,
	); err != nil {
		t.Fatal(err)
	}
	w.Register("wait", func(ctx context.Context, j Job) error {
		return Defer(time.Hour, "waiting for Bitcoin confirmation")
	})

	for i := 0; i < 10; i++ {
		if err := w.RunUntilIdle(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
		var status string
		var attempts int
		var runAfter, lastErr string
		if err := sqlDB.QueryRow(`SELECT status, attempts, run_after_utc, COALESCE(last_error,'') FROM jobs WHERE id='j-def'`).
			Scan(&status, &attempts, &runAfter, &lastErr); err != nil {
			t.Fatal(err)
		}
		if status != "queued" || attempts != 0 || lastErr != "waiting for Bitcoin confirmation" {
			t.Fatalf("pass %d: status=%q attempts=%d lastErr=%q", i, status, attempts, lastErr)
		}
		wantRun := now.Add(time.Hour).Format(time.RFC3339)
		if runAfter != wantRun {
			t.Fatalf("pass %d: run_after_utc=%q want %q", i, runAfter, wantRun)
		}
		now = now.Add(time.Hour)
	}
}
