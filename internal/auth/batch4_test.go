package auth

import (
	"fmt"
	"testing"
	"time"
)

func TestReplayCacheRejectsReplayExpiresAndBounds(t *testing.T) {
	base := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	rc := NewReplayCache(base)

	if err := rc.CheckAndMark("ev1", base.Unix(), base); err != nil {
		t.Fatalf("first CheckAndMark: %v", err)
	}
	if err := rc.CheckAndMark("ev1", base.Unix(), base.Add(10*time.Second)); err == nil {
		t.Fatalf("expected replay rejection")
	}
	// After replay window expires, sweep allows reuse.
	later := base.Add(nip98ReplayWindow + time.Second)
	if err := rc.CheckAndMark("ev1", base.Unix(), later); err != nil {
		t.Fatalf("expected expired entry cleared, got %v", err)
	}
	// Fill to capacity and verify fail-closed rejection.
	rc2 := NewReplayCache(base)
	for i := 0; i < maxReplayEntries; i++ {
		rc2.seen[fmt.Sprintf("k%d", i)] = base.Unix() + 60
	}
	if err := rc2.CheckAndMark("overflow", base.Unix(), base); err == nil {
		t.Fatalf("expected replay cache full rejection")
	}
}
