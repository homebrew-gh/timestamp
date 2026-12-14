package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/db"
)

func TestRereviewC10_Argon2SemaphoreTimeoutReturnsServiceBusy(t *testing.T) {
	origTimeout := Argon2WaitTimeout
	Argon2WaitTimeout = 25 * time.Millisecond
	t.Cleanup(func() { Argon2WaitTimeout = origTimeout })

	// Saturate all argon2 concurrency slots.
	for i := 0; i < cap(argon2Sem); i++ {
		argon2Sem <- struct{}{}
	}
	defer func() {
		for i := 0; i < cap(argon2Sem); i++ {
			<-argon2Sem
		}
	}()

	if _, err := HashPassword("valid-password-123"); !errors.Is(err, ErrServiceBusy) {
		t.Fatalf("HashPassword under saturated sem expected ErrServiceBusy, got %v", err)
	}
	if _, err := VerifyPasswordChecked("valid-password-123", dummyPasswordHash); !errors.Is(err, ErrServiceBusy) {
		t.Fatalf("VerifyPasswordChecked under saturated sem expected ErrServiceBusy, got %v", err)
	}

	sqlDB, err := db.Open(t.TempDir() + "/timestamp.db")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()
	svc := NewService(sqlDB)
	if _, err := svc.LoginPassword(t.Context(), "sam", "wrong-password"); !errors.Is(err, ErrServiceBusy) {
		t.Fatalf("LoginPassword under saturated sem expected ErrServiceBusy, got %v", err)
	}
}
