package syncer

import (
	"context"
	"testing"
	"time"
)

func TestRoundStartJitter_BoundsAndContextCancellation(t *testing.T) {
	seen := make(map[time.Duration]bool)
	for i := 0; i < 32; i++ {
		d := roundStartJitter(defaultRoundStartJitter)
		if d < 0 || d > defaultRoundStartJitter {
			t.Fatalf("roundStartJitter out of [0, %s]: got %s", defaultRoundStartJitter, d)
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Fatalf("expected randomized jitter samples, got %v", seen)
	}

	// Cancelled queueCtx aborts wait immediately.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if ok := waitRoundStartJitter(ctx, context.Background(), nil, time.Second); ok {
		t.Fatalf("expected false when queueCtx is canceled")
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("waitRoundStartJitter did not honor ctx.Done promptly: elapsed=%s", elapsed)
	}

	// Cancelled retryCtx also aborts wait immediately.
	rCtx, rCancel := context.WithCancel(context.Background())
	rCancel()
	if ok := waitRoundStartJitter(context.Background(), context.Background(), rCtx, time.Second); ok {
		t.Fatalf("expected false when retryCtx is canceled")
	}

	// Short delay succeeds when contexts remain active.
	if ok := waitRoundStartJitter(context.Background(), context.Background(), nil, 5*time.Millisecond); !ok {
		t.Fatalf("expected true for short active wait")
	}
}
