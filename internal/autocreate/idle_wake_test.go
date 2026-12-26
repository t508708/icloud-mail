package autocreate

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type idleWakeTestRepo struct {
	mu           sync.Mutex
	dueCalls     atomic.Int64
	nextCalls    atomic.Int64
	schedules    []domain.AliasCreationSchedule
	hasNext      bool
	nextAt       time.Time
	wakeCh       chan struct{}
	dueHitSignal chan int64
}

func (r *idleWakeTestRepo) GetAliasCreationSchedule(context.Context, int64) (domain.AliasCreationSchedule, error) {
	return domain.AliasCreationSchedule{}, nil
}

func (r *idleWakeTestRepo) ListDueAliasCreationSchedules(_ context.Context, dueAt time.Time) ([]domain.AliasCreationSchedule, error) {
	n := r.dueCalls.Add(1)
	if r.dueHitSignal != nil {
		select {
		case r.dueHitSignal <- n:
		default:
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.schedules) == 0 {
		return nil, nil
	}
	var due []domain.AliasCreationSchedule
	for _, s := range r.schedules {
		if s.Enabled && s.NextRunAt != nil && !s.NextRunAt.After(dueAt) {
			due = append(due, s)
		}
	}
	return due, nil
}

func (r *idleWakeTestRepo) NextAliasCreationScheduleAt(_ context.Context, after time.Time) (time.Time, bool, error) {
	r.nextCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.schedules) > 0 {
		var earliest time.Time
		found := false
		for _, s := range r.schedules {
			if !s.Enabled || s.NextRunAt == nil {
				continue
			}
			if !after.IsZero() && !s.NextRunAt.After(after) {
				continue
			}
			if !found || s.NextRunAt.Before(earliest) {
				earliest = *s.NextRunAt
				found = true
			}
		}
		return earliest, found, nil
	}
	if !r.hasNext {
		return time.Time{}, false, nil
	}
	if !after.IsZero() && !r.nextAt.After(after) {
		return time.Time{}, false, nil
	}
	return r.nextAt, true, nil
}

func (r *idleWakeTestRepo) AliasCreationScheduleWake() <-chan struct{} {
	return r.wakeCh
}

func (r *idleWakeTestRepo) EnableAliasCreation(context.Context, int64, []time.Time, time.Time) error {
	return nil
}

func (r *idleWakeTestRepo) DisableAliasCreation(context.Context, int64, time.Time) error {
	return nil
}

func (r *idleWakeTestRepo) StopAliasCreationIfFull(context.Context, int64, time.Time) (bool, error) {
	return false, nil
}

func (r *idleWakeTestRepo) RescheduleAliasCreation(context.Context, int64, time.Time, []time.Time, time.Time) (bool, error) {
	return false, nil
}

func (r *idleWakeTestRepo) ClaimAliasCreation(context.Context, int64, time.Time, []time.Time, time.Time) (bool, error) {
	return false, nil
}

func (r *idleWakeTestRepo) RecordAliasCreationSuccess(context.Context, int64, time.Time, string) error {
	return nil
}

func (r *idleWakeTestRepo) RecordAliasCreationFailure(context.Context, int64, time.Time, string) error {
	return nil
}

func TestManagerRunIdleZeroScanAndInstantWake(t *testing.T) {
	repo := &idleWakeTestRepo{
		wakeCh:       make(chan struct{}, 1),
		dueHitSignal: make(chan int64, 8),
	}
	mgr, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		return domain.Alias{}, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	mgr.pollInterval = 20 * time.Millisecond
	mgr.idlePollInterval = time.Hour

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.Run(ctx)
	}()

	// Initial pass runs immediately.
	select {
	case n := <-repo.dueHitSignal:
		if n != 1 {
			t.Fatalf("first due call = %d, want 1", n)
		}
	case <-time.After(time.Second):
		t.Fatal("manager did not execute initial pass")
	}

	// Empty schedule table sleeps at idlePollInterval -> zero extra polls during 120ms (>5x pollInterval).
	select {
	case n := <-repo.dueHitSignal:
		t.Fatalf("unexpected idle poll #%d when no schedules are enabled", n)
	case <-time.After(120 * time.Millisecond):
	}

	// Repo wake signal immediately triggers a scan.
	repo.wakeCh <- struct{}{}
	select {
	case n := <-repo.dueHitSignal:
		if n != 2 {
			t.Fatalf("second due call = %d, want 2", n)
		}
	case <-time.After(time.Second):
		t.Fatal("repo wake signal did not wake manager promptly")
	}

	// Future schedule aligns wake time precisely instead of sleeping for idlePollInterval.
	repo.mu.Lock()
	repo.hasNext = true
	repo.nextAt = time.Now().UTC().Add(60 * time.Millisecond)
	repo.mu.Unlock()
	mgr.Wake()
	select {
	case <-repo.dueHitSignal: // wake #3 sees future schedule and schedules ~60ms timer
	case <-time.After(time.Second):
		t.Fatal("mgr.Wake did not wake manager")
	}
	select {
	case n := <-repo.dueHitSignal:
		if n < 4 {
			t.Fatalf("expected scheduled due call #4, got %d", n)
		}
	case <-time.After(time.Second):
		t.Fatal("manager did not wake at nextAt schedule deadline")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("manager Run did not exit on cancel")
	}
}

func TestManagerBackoffDoesNotDelayFutureAccountSchedule(t *testing.T) {
	now := time.Now().UTC()
	dueA := now.Add(-time.Second)
	futureB := now.Add(70 * time.Millisecond)

	repo := &idleWakeTestRepo{
		wakeCh: make(chan struct{}, 1),
		schedules: []domain.AliasCreationSchedule{
			{AccountID: 1, Enabled: true, NextRunAt: &dueA},
			{AccountID: 2, Enabled: true, NextRunAt: &futureB},
		},
	}

	bStarted := make(chan struct{}, 1)
	mgr, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		return domain.Alias{}, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	mgr.pollInterval = 15 * time.Millisecond
	mgr.idlePollInterval = 5 * time.Minute
	mgr.SetCreationGuard(func(_ context.Context, accountID int64) error {
		if accountID == 2 {
			select {
			case bStarted <- struct{}{}:
			default:
			}
			repo.mu.Lock()
			repo.schedules[1].Enabled = false
			repo.mu.Unlock()
		}
		return nil
	})
	// Put account 1 in a long precheck backoff (~3m); account 2 must still fire at ~70ms.
	mgr.backoffMu.Lock()
	if mgr.precheckBackoff == nil {
		mgr.precheckBackoff = make(map[int64]precheckBackoffEntry)
	}
	mgr.precheckBackoff[1] = precheckBackoffEntry{
		failures: 4,
		until:    now.Add(3 * time.Minute),
	}
	mgr.backoffMu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.Run(ctx)
	}()

	select {
	case <-bStarted:
	case <-time.After(1 * time.Second):
		t.Fatal("account 2 future schedule was blocked by account 1 precheck backoff")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("manager Run did not exit on cancel")
	}
}

func TestManagerBusyWorkerDoesNotDelayFutureAccountSchedule(t *testing.T) {
	now := time.Now().UTC()
	dueA := now.Add(-time.Second)
	futureC := now.Add(70 * time.Millisecond)

	repo := &idleWakeTestRepo{
		wakeCh: make(chan struct{}, 1),
		schedules: []domain.AliasCreationSchedule{
			{AccountID: 1, Enabled: true, NextRunAt: &dueA},
			{AccountID: 3, Enabled: true, NextRunAt: &futureC},
		},
	}

	releaseA := make(chan struct{})
	aEntered := make(chan struct{}, 1)
	cStarted := make(chan struct{}, 1)

	mgr, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		return domain.Alias{}, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	mgr.pollInterval = 15 * time.Millisecond
	mgr.idlePollInterval = 5 * time.Minute
	mgr.SetCreationGuard(func(_ context.Context, accountID int64) error {
		if accountID == 1 {
			select {
			case aEntered <- struct{}{}:
			default:
			}
			<-releaseA
			repo.mu.Lock()
			repo.schedules[0].Enabled = false
			repo.mu.Unlock()
		}
		if accountID == 3 {
			select {
			case cStarted <- struct{}{}:
			default:
			}
			repo.mu.Lock()
			repo.schedules[1].Enabled = false
			repo.mu.Unlock()
		}
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.Run(ctx)
	}()

	select {
	case <-aEntered:
	case <-time.After(time.Second):
		t.Fatal("account 1 worker did not start")
	}
	select {
	case <-cStarted:
	case <-time.After(1 * time.Second):
		close(releaseA)
		t.Fatal("account 3 future schedule was delayed by busy account 1 worker")
	}
	close(releaseA)

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("manager Run did not exit on cancel")
	}
}
