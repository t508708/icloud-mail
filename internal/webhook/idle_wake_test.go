package webhook

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/store"
)

type idleWakeOutboxRepo struct {
	mu          sync.Mutex
	claimCalls  atomic.Int64
	hasNext     bool
	nextAt      time.Time
	wakeCh      chan struct{}
	claimSignal chan int64
}

func (r *idleWakeOutboxRepo) ClaimDueWebhookDeliveries(context.Context, int) ([]store.PoolWebhookPayloadSource, error) {
	n := r.claimCalls.Add(1)
	if r.claimSignal != nil {
		select {
		case r.claimSignal <- n:
		default:
		}
	}
	return nil, nil
}

func (r *idleWakeOutboxRepo) NextDueWebhookDeliveryAt(context.Context) (time.Time, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nextAt, r.hasNext, nil
}

func (r *idleWakeOutboxRepo) WebhookDeliveryWake() <-chan struct{} {
	return r.wakeCh
}

func (r *idleWakeOutboxRepo) VerifyWebhookStillAuthorized(context.Context, store.PoolWebhookDelivery) (bool, string, error) {
	return true, "", nil
}

func (r *idleWakeOutboxRepo) CancelWebhookDelivery(context.Context, int64, string, string) error {
	return nil
}

func (r *idleWakeOutboxRepo) CompleteWebhookDelivery(context.Context, int64, string, bool, int, string, time.Duration, int) error {
	return nil
}

func TestDispatcherIdleZeroScanAndInstantWake(t *testing.T) {
	repo := &idleWakeOutboxRepo{
		wakeCh:      make(chan struct{}, 1),
		claimSignal: make(chan int64, 8),
	}
	d := NewDispatcher(repo, Config{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		AllowInsecureTest: true,
	})
	d.pollInterval = 20 * time.Millisecond
	d.idlePollInterval = time.Hour

	ctx, cancel := context.WithCancel(context.Background())
	d.Start(ctx)
	defer func() {
		cancel()
		d.Stop()
	}()

	// Initial startup drain runs once.
	select {
	case n := <-repo.claimSignal:
		if n != 1 {
			t.Fatalf("first claim call = %d, want 1", n)
		}
	case <-time.After(time.Second):
		t.Fatal("dispatcher did not run initial claim")
	}

	// Empty queue must remain completely silent (0 scans over 120ms, >5x pollInterval).
	select {
	case n := <-repo.claimSignal:
		t.Fatalf("unexpected idle claim #%d on empty webhook outbox", n)
	case <-time.After(120 * time.Millisecond):
	}

	// Store-level wake channel wakes dispatcher immediately.
	repo.wakeCh <- struct{}{}
	select {
	case n := <-repo.claimSignal:
		if n != 2 {
			t.Fatalf("second claim call = %d, want 2", n)
		}
	case <-time.After(time.Second):
		t.Fatal("WebhookDeliveryWake did not wake dispatcher promptly")
	}

	// Future retry deadline wakes precisely around next_retry_at.
	repo.mu.Lock()
	repo.hasNext = true
	repo.nextAt = time.Now().UTC().Add(120 * time.Millisecond)
	repo.mu.Unlock()
	d.Wake()
	select {
	case <-repo.claimSignal: // call #3 schedules timer for ~120ms
	case <-time.After(time.Second):
		t.Fatal("d.Wake did not wake dispatcher")
	}
	select {
	case n := <-repo.claimSignal:
		if n < 4 {
			t.Fatalf("expected timed retry claim #4, got %d", n)
		}
	case <-time.After(time.Second):
		t.Fatal("dispatcher did not wake at next_retry_at deadline")
	}
}

func TestDispatcherSkippedDueRowFallsBackToPollInterval(t *testing.T) {
	repo := &idleWakeOutboxRepo{
		hasNext: true,
		nextAt:  time.Now().UTC().Add(-5 * time.Second),
		wakeCh:  make(chan struct{}, 1),
	}
	d := NewDispatcher(repo, Config{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		AllowInsecureTest: true,
	})
	if got := d.nextPollWait(context.Background(), nil, 0, 0); got != defaultPollInterval {
		t.Fatalf("nextPollWait with unclaimable overdue row = %v, want %v (no 100ms spin)", got, defaultPollInterval)
	}
}
