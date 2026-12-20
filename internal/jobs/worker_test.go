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

func TestWorkerRunOneShutdownFinalization(t *testing.T) {
	sqlDB := setupJobsTestDB(t)
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	w := NewWorker(sqlDB, "w1")
	w.SetNowForTest(func() time.Time { return now })
	past := now.Add(-time.Minute).Format(time.RFC3339)

	// Case 1: ctx cancelled right before handler returns nil -> still marked done.
	if _, err := sqlDB.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES ('j-shut-done', 'done_on_cancel', '{}', 'queued', 0, 3, ?, ?)`, past, past,
	); err != nil {
		t.Fatal(err)
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	w.Register("done_on_cancel", func(ctx context.Context, j Job) error {
		cancel1()
		return nil
	})
	j1, err := w.ClaimNext(context.Background())
	if err != nil || j1 == nil || j1.ID != "j-shut-done" {
		t.Fatalf("ClaimNext j1 = %+v err=%v", j1, err)
	}
	if err := w.RunOne(ctx1, *j1); err != nil {
		t.Fatalf("RunOne done_on_cancel: %v", err)
	}
	var st1 string
	var lb1 sql.NullString
	if err := sqlDB.QueryRow(`SELECT status, leased_by FROM jobs WHERE id = 'j-shut-done'`).Scan(&st1, &lb1); err != nil {
		t.Fatal(err)
	}
	if st1 != "done" || lb1.Valid {
		t.Fatalf("expected done with NULL leased_by, got status=%q leased_by=%v", st1, lb1)
	}

	// Case 2: ctx cancelled mid-job returning ctx.Err() -> requeued without burning attempts.
	if _, err := sqlDB.Exec(
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES ('j-shut-requeue', 'cancel_mid', '{}', 'queued', 0, 3, ?, ?)`, past, past,
	); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	w.Register("cancel_mid", func(ctx context.Context, j Job) error {
		cancel2()
		return ctx.Err()
	})
	j2, err := w.ClaimNext(context.Background())
	if err != nil || j2 == nil || j2.ID != "j-shut-requeue" {
		t.Fatalf("ClaimNext j2 = %+v err=%v", j2, err)
	}
	if err := w.RunOne(ctx2, *j2); err != nil {
		t.Fatalf("RunOne cancel_mid: %v", err)
	}
	var st2, runAfter2 string
	var att2 int
	var lb2 sql.NullString
	if err := sqlDB.QueryRow(`SELECT status, attempts, run_after_utc, leased_by FROM jobs WHERE id = 'j-shut-requeue'`).Scan(&st2, &att2, &runAfter2, &lb2); err != nil {
		t.Fatal(err)
	}
	if st2 != "queued" || att2 != 0 || lb2.Valid || runAfter2 != now.Format(time.RFC3339) {
		t.Fatalf("expected requeued with attempts=0, NULL leased_by, run_after=%s; got status=%q attempts=%d leased_by=%v run_after=%q",
			now.Format(time.RFC3339), st2, att2, lb2, runAfter2)
	}
}
