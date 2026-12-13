package auth

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/db"
)

func TestMustFix04_ConcurrentBootstrapCreatesSingleAdmin(t *testing.T) {
	sqlDB, err := db.Open(filepath.Join(t.TempDir(), "timestamp.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	svc := NewService(sqlDB)
	ctx := context.Background()

	const workers = 8
	var okCount atomic.Int32
	var conflictCount atomic.Int32
	var otherErr error
	var mu sync.Mutex

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			uname := "admin" + string(rune('a'+idx))
			_, bErr := svc.BootstrapAdmin(ctx, uname, uname, "", "password1234", "")
			switch {
			case bErr == nil:
				okCount.Add(1)
			case errors.Is(bErr, ErrConflict):
				conflictCount.Add(1)
			default:
				mu.Lock()
				if otherErr == nil {
					otherErr = bErr
				}
				mu.Unlock()
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if otherErr != nil {
		t.Fatalf("unexpected non-conflict error during concurrent bootstrap: %v", otherErr)
	}
	if okCount.Load() != 1 || conflictCount.Load() != workers-1 {
		t.Fatalf("expected exactly 1 admin created and %d conflicts, got ok=%d conflict=%d", workers-1, okCount.Load(), conflictCount.Load())
	}

	var totalUsers int
	if err := sqlDB.QueryRow(`SELECT count(*) FROM users`).Scan(&totalUsers); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if totalUsers != 1 {
		t.Fatalf("expected 1 user row in db, got %d", totalUsers)
	}
}
