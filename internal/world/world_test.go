package world

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

type panicAdapter struct{}

func (panicAdapter) Name() string { return "panicker" }
func (panicAdapter) Capture(context.Context, *http.Client, map[string]any, string) ([]archive.WorldItemManifest, error) {
	panic("boom")
}

type slowAdapter struct{}

func (slowAdapter) Name() string { return "slow" }
func (slowAdapter) Capture(ctx context.Context, _ *http.Client, _ map[string]any, _ string) ([]archive.WorldItemManifest, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRunAdapterIsolatedRecoversPanicsAndTimeouts(t *testing.T) {
	res := RunAdapterIsolated(context.Background(), panicAdapter{}, http.DefaultClient, nil, "2026-05-01", time.Second)
	if res.Err == nil {
		t.Fatalf("expected error from panicked adapter")
	}

	res2 := RunAdapterIsolated(context.Background(), slowAdapter{}, http.DefaultClient, nil, "2026-05-01", 25*time.Millisecond)
	if !errors.Is(res2.Err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded from slow adapter, got %v", res2.Err)
	}
}
