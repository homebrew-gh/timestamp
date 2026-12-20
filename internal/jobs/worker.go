package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"time"
)

const (
	DefaultLeaseDuration = 2 * time.Minute
	MaxRetryDelay        = 1 * time.Hour
	BaseRetryDelay       = 30 * time.Second
)

// Job represents a single claimed background job row.
type Job struct {
	ID          string
	Kind        string
	DedupeKey   sql.NullString
	PayloadJSON string
	Attempts    int
	MaxAttempts int
	CreatedUTC  string
}

// PermanentError wraps an error that must not be retried (job immediately fails).
type PermanentError struct {
	Err error
}

func (e *PermanentError) Error() string {
	if e.Err == nil {
		return "permanent job error"
	}
	return e.Err.Error()
}

func (e *PermanentError) Unwrap() error { return e.Err }

// Permanent wraps err as non-retryable.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &PermanentError{Err: err}
}

// Transient wraps err as retryable with exponential backoff.
type TransientError struct {
	Err error
}

func (e *TransientError) Error() string {
	if e.Err == nil {
		return "transient job error"
	}
	return e.Err.Error()
}

func (e *TransientError) Unwrap() error { return e.Err }

// Transient wraps err as retryable.
func Transient(err error) error {
	if err == nil {
		return nil
	}
	return &TransientError{Err: err}
}

// DeferError reschedules a job for Delay without counting this run against max_attempts.
type DeferError struct {
	Delay time.Duration
	Msg   string
}

func (e *DeferError) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return "job deferred"
}

// Defer reschedules the current job for now + delay without consuming an attempt.
func Defer(delay time.Duration, msg string) error {
	return &DeferError{Delay: delay, Msg: msg}
}

// ErrLeaseLost is returned when another worker reclaimed the job or the lease expired.
var ErrLeaseLost = errors.New("job lease lost")

// Handler processes one claimed job. Handlers that perform slow work must renew/verify
// leases or use CommitFencedTx inside CommitFenced so lost leases never commit stale writes.
type Handler func(ctx context.Context, j Job) error

// Worker polls and executes queued jobs using lease fencing (SCHEMA.md §10.2).
type Worker struct {
	db       *sql.DB
	id       string
	lease    time.Duration
	now      func() time.Time
	mu       sync.RWMutex
	handlers map[string]Handler
}

// NewWorker creates a Worker identified by workerID (or hostname-pid if empty).
func NewWorker(sqlDB *sql.DB, workerID string) *Worker {
	if workerID == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "timestamp"
		}
		workerID = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	return &Worker{
		db:       sqlDB,
		id:       workerID,
		lease:    DefaultLeaseDuration,
		now:      func() time.Time { return time.Now().UTC() },
		handlers: make(map[string]Handler),
	}
}

// WorkerID returns this worker's lease owner string.
func (w *Worker) WorkerID() string { return w.id }

// Register adds a job handler for kind.
func (w *Worker) Register(kind string, h Handler) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handlers[kind] = h
}

// SetNowForTest overrides wall clock (package/unit tests).
func (w *Worker) SetNowForTest(fn func() time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if fn != nil {
		w.now = fn
	}
}

// SetLeaseDurationForTest overrides the lease length.
func (w *Worker) SetLeaseDurationForTest(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if d > 0 {
		w.lease = d
	}
}

// ClaimNext runs one short write transaction to fail expired max-attempt jobs and claim
// the oldest eligible job (SCHEMA.md §10.2). Returns (nil, nil) if none is eligible now.
func (w *Worker) ClaimNext(ctx context.Context) (*Job, error) {
	now := w.now().UTC()
	nowStr := now.Format(time.RFC3339)
	leaseExpStr := now.Add(w.lease).Format(time.RFC3339)

	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Expired leases that have reached max_attempts fail immediately (SCHEMA.md §10.2).
	if _, err := tx.ExecContext(ctx,
		`UPDATE jobs
		    SET status = 'failed',
		        leased_by = NULL,
		        lease_expires_utc = NULL,
		        last_error = 'lease expired after max_attempts'
		  WHERE status = 'running' AND lease_expires_utc <= ? AND attempts >= max_attempts`,
		nowStr,
	); err != nil {
		return nil, err
	}

	var j Job
	err = tx.QueryRowContext(ctx,
		`SELECT id, kind, dedupe_key, payload_json, attempts, max_attempts, created_utc
		   FROM jobs
		  WHERE (status = 'queued' AND run_after_utc <= ?)
		     OR (status = 'running' AND lease_expires_utc <= ? AND attempts < max_attempts)
		  ORDER BY run_after_utc ASC, created_utc ASC, id ASC
		  LIMIT 1`,
		nowStr, nowStr,
	).Scan(&j.ID, &j.Kind, &j.DedupeKey, &j.PayloadJSON, &j.Attempts, &j.MaxAttempts, &j.CreatedUTC)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE jobs
		    SET status = 'running',
		        attempts = attempts + 1,
		        leased_by = ?,
		        lease_expires_utc = ?
		  WHERE id = ?
		    AND ((status = 'queued' AND run_after_utc <= ?) OR (status = 'running' AND lease_expires_utc <= ?))`,
		w.id, leaseExpStr, j.ID, nowStr, nowStr,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	j.Attempts++
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &j, nil
}

// VerifyLease checks inside a transaction (or DB connection) whether this worker still holds j's active lease.
func (w *Worker) VerifyLeaseTx(ctx context.Context, tx *sql.Tx, jobID string) bool {
	nowStr := w.now().UTC().Format(time.RFC3339)
	var cnt int
	err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE id = ? AND status = 'running' AND leased_by = ? AND lease_expires_utc > ?`,
		jobID, w.id, nowStr,
	).Scan(&cnt)
	return err == nil && cnt == 1
}

// FinishFencedDoneTx marks the job done inside tx ONLY if this worker still holds its running lease.
// Returns ErrLeaseLost if 0 rows matched so the caller rolls back tx and restores disk state.
func (w *Worker) FinishFencedDoneTx(ctx context.Context, tx *sql.Tx, jobID string) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE jobs SET status = 'done', leased_by = NULL, lease_expires_utc = NULL, last_error = NULL
		  WHERE id = ? AND status = 'running' AND leased_by = ?`,
		jobID, w.id,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrLeaseLost
	}
	return nil
}

// RunOne executes a single job, managing lease heartbeat and final retry/done/fail transition.
func (w *Worker) RunOne(ctx context.Context, j Job) error {
	w.mu.RLock()
	h, ok := w.handlers[j.Kind]
	leaseDur := w.lease
	w.mu.RUnlock()

	if !ok {
		_, err := w.db.ExecContext(ctx,
			`UPDATE jobs SET status = 'failed', leased_by = NULL, lease_expires_utc = NULL, last_error = ?
			  WHERE id = ? AND status = 'running' AND leased_by = ?`,
			fmt.Sprintf("unknown job kind %q", j.Kind), j.ID, w.id,
		)
		return err
	}

	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	interval := leaseDur / 3
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-jobCtx.Done():
				return
			case <-t.C:
				newExp := w.now().UTC().Add(leaseDur).Format(time.RFC3339)
				res, err := w.db.ExecContext(jobCtx,
					`UPDATE jobs SET lease_expires_utc = ? WHERE id = ? AND status = 'running' AND leased_by = ?`,
					newExp, j.ID, w.id,
				)
				if err != nil {
					continue
				}
				if n, _ := res.RowsAffected(); n == 0 {
					cancel()
					return
				}
			}
		}
	}()

	runErr := h(jobCtx, j)
	cancel()
	<-hbDone

	// Finalize job status with a short detached context so graceful shutdown does not strand running jobs.
	finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer finCancel()

	if runErr == nil {
		// Handler may have already committed done via FinishFencedDoneTx; if still running, finalize here.
		_, err := w.db.ExecContext(finCtx,
			`UPDATE jobs SET status = 'done', leased_by = NULL, lease_expires_utc = NULL, last_error = NULL
			  WHERE id = ? AND status = 'running' AND leased_by = ?`,
			j.ID, w.id,
		)
		return err
	}

	if errors.Is(runErr, ErrLeaseLost) {
		return nil
	}

	if ctx.Err() != nil && errors.Is(runErr, context.Canceled) {
		nowStr := w.now().UTC().Format(time.RFC3339)
		_, err := w.db.ExecContext(finCtx,
			`UPDATE jobs
			    SET status = 'queued',
			        attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END,
			        run_after_utc = ?,
			        leased_by = NULL,
			        lease_expires_utc = NULL
			  WHERE id = ? AND status = 'running' AND leased_by = ?`,
			nowStr, j.ID, w.id,
		)
		return err
	}

	var def *DeferError
	if errors.As(runErr, &def) {
		delay := def.Delay
		if delay < 0 {
			delay = 0
		}
		nextRun := w.now().UTC().Add(delay).Format(time.RFC3339)
		msg := def.Error()
		if len(msg) > 1000 {
			msg = msg[:1000]
		}
		_, err := w.db.ExecContext(finCtx,
			`UPDATE jobs
			    SET status = 'queued',
			        attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END,
			        run_after_utc = ?,
			        leased_by = NULL,
			        lease_expires_utc = NULL,
			        last_error = ?
			  WHERE id = ? AND status = 'running' AND leased_by = ?`,
			nextRun, msg, j.ID, w.id,
		)
		return err
	}

	var perm *PermanentError
	isPerm := errors.As(runErr, &perm)
	errMsg := runErr.Error()
	if len(errMsg) > 1000 {
		errMsg = errMsg[:1000]
	}

	if isPerm || j.Attempts >= j.MaxAttempts {
		_, err := w.db.ExecContext(finCtx,
			`UPDATE jobs SET status = 'failed', leased_by = NULL, lease_expires_utc = NULL, last_error = ?
			  WHERE id = ? AND status = 'running' AND leased_by = ?`,
			errMsg, j.ID, w.id,
		)
		return err
	}

	delay := BackoffDelay(j.Attempts)
	nextRun := w.now().UTC().Add(delay).Format(time.RFC3339)
	_, err := w.db.ExecContext(finCtx,
		`UPDATE jobs SET status = 'queued', run_after_utc = ?, leased_by = NULL, lease_expires_utc = NULL, last_error = ?
		  WHERE id = ? AND status = 'running' AND leased_by = ?`,
		nextRun, errMsg, j.ID, w.id,
	)
	return err
}

// BackoffDelay computes SCHEMA.md §10.2 backoff: min(30s * 2^(attempts-1), 1h).
func BackoffDelay(attempts int) time.Duration {
	if attempts <= 1 {
		return BaseRetryDelay
	}
	pow := math.Pow(2, float64(attempts-1))
	d := time.Duration(float64(BaseRetryDelay) * pow)
	if d <= 0 || d > MaxRetryDelay {
		return MaxRetryDelay
	}
	return d
}

// RunUntilIdle processes eligible jobs sequentially until ClaimNext returns nil (SCHEMA.md §10.8).
func (w *Worker) RunUntilIdle(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		j, err := w.ClaimNext(ctx)
		if err != nil {
			return err
		}
		if j == nil {
			return nil
		}
		if err := w.RunOne(ctx, *j); err != nil {
			return err
		}
	}
}

// RunLoop polls until ctx is cancelled, draining eligible jobs on each tick.
func (w *Worker) RunLoop(ctx context.Context, pollInterval time.Duration) {
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		_ = w.RunUntilIdle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
