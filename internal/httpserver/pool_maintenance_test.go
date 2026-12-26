package httpserver

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPoolMaintenanceWaitCalculation(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		nextExpiry  time.Time
		hasExpiry   bool
		lastSkipped int
		lastErr     error
		want        time.Duration
	}{
		{
			name:      "no_active_lease_uses_idle_60s",
			hasExpiry: false,
			want:      60 * time.Second,
		},
		{
			name:       "lease_expiring_soon_clamped_to_min_5s",
			nextExpiry: now.Add(2 * time.Second),
			hasExpiry:  true,
			want:       5 * time.Second,
		},
		{
			name:       "lease_already_expired_clamped_to_min_5s",
			nextExpiry: now.Add(-10 * time.Second),
			hasExpiry:  true,
			want:       5 * time.Second,
		},
		{
			name:       "lease_within_window_uses_exact_remaining_ttl",
			nextExpiry: now.Add(18 * time.Second),
			hasExpiry:  true,
			want:       18 * time.Second,
		},
		{
			name:       "lease_far_in_future_clamped_to_max_60s",
			nextExpiry: now.Add(30 * time.Minute),
			hasExpiry:  true,
			want:       60 * time.Second,
		},
		{
			name:        "skipped_leases_retry_at_min_5s",
			nextExpiry:  now.Add(45 * time.Second),
			hasExpiry:   true,
			lastSkipped: 2,
			want:        5 * time.Second,
		},
		{
			name:       "refresh_error_retries_at_min_5s",
			nextExpiry: now.Add(45 * time.Second),
			hasExpiry:  true,
			lastErr:    errors.New("db busy"),
			want:       5 * time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := computePoolMaintenanceWait(now, tc.nextExpiry, tc.hasExpiry, tc.lastSkipped, tc.lastErr); got != tc.want {
				t.Fatalf("wait = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPoolMaintenanceDynamicWakeAndIdleZeroScan(t *testing.T) {
	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	srv := &Server{
		now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curNow
		},
	}

	wakeCh := make(chan struct{}, 1)
	var refreshCount atomic.Int64
	var sweepCount atomic.Int64
	refreshed := make(chan int64, 8)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.runPoolRefreshLoop(
			ctx,
			wakeCh,
			func(context.Context) (int, error) {
				n := refreshCount.Add(1)
				refreshed <- n
				return 0, nil
			},
			func(context.Context) (time.Time, bool, error) {
				// No active leases -> scheduler must sleep 60s unless explicitly woken.
				return time.Time{}, false, nil
			},
			func(context.Context, time.Time) {
				sweepCount.Add(1)
			},
		)
	}()

	// Initial startup pass runs immediately.
	select {
	case n := <-refreshed:
		if n != 1 {
			t.Fatalf("first refresh count = %d, want 1", n)
		}
	case <-time.After(time.Second):
		t.Fatal("initial pool maintenance pass did not run")
	}

	// During idle period with no leases and no wake events, no extra scans fire.
	select {
	case n := <-refreshed:
		t.Fatalf("unexpected idle pool refresh #%d without wake event", n)
	case <-time.After(150 * time.Millisecond):
	}
	if sweepCount.Load() != 1 {
		t.Fatalf("startup sweepCount = %d, want 1", sweepCount.Load())
	}

	// Event wake immediately triggers a second pass, while intermediate sweep stays throttled (<10m).
	wakeCh <- struct{}{}
	select {
	case n := <-refreshed:
		if n != 2 {
			t.Fatalf("second refresh count = %d, want 2", n)
		}
	case <-time.After(time.Second):
		t.Fatal("wakeCh did not wake pool maintenance loop promptly")
	}
	if sweepCount.Load() != 1 {
		t.Fatalf("intermediate sweep ran too early: count=%d, want 1", sweepCount.Load())
	}

	// Advancing clock by 10m and waking triggers the next intermediate sweep.
	clockMu.Lock()
	curNow = curNow.Add(10 * time.Minute)
	clockMu.Unlock()
	wakeCh <- struct{}{}
	select {
	case n := <-refreshed:
		if n != 3 {
			t.Fatalf("third refresh count = %d, want 3", n)
		}
	case <-time.After(time.Second):
		t.Fatal("third wakeCh pass did not run")
	}
	// Wait briefly for post-refresh sweep to execute before asserting.
	deadline := time.Now().Add(time.Second)
	for sweepCount.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if sweepCount.Load() != 2 {
		t.Fatalf("expected second intermediate sweep after 10m, got %d", sweepCount.Load())
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runPoolRefreshLoop did not exit after context cancellation")
	}
}
