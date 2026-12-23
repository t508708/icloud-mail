package store

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGovernanceSummaryCacheReusesSuccessAndRefreshesExpired(t *testing.T) {
	var cache governanceSummaryCache[int]
	var calls atomic.Int64
	fetch := func(context.Context) (int, error) { return int(calls.Add(1)), nil }
	for i := 0; i < 2; i++ {
		value, err := cache.load(context.Background(), fetch)
		if err != nil || value != 1 {
			t.Fatalf("cached value = %d, error = %v", value, err)
		}
	}
	cache.mu.Lock()
	cache.expires = time.Now().Add(-governanceSummaryMaxAge)
	cache.mu.Unlock()
	value, err := cache.load(context.Background(), fetch)
	if err != nil || value != 2 || calls.Load() != 2 {
		t.Fatalf("refreshed value = %d, calls = %d, error = %v", value, calls.Load(), err)
	}
}

func TestGovernanceSummaryCacheSharesConcurrentRefresh(t *testing.T) {
	var cache governanceSummaryCache[int]
	var calls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	releaseRefresh := sync.OnceFunc(func() { close(release) })
	defer releaseRefresh()
	fetch := func(ctx context.Context) (int, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return 42, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var readers sync.WaitGroup
	for i := 0; i < 16; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			value, err := cache.load(ctx, fetch)
			if err != nil || value != 42 {
				t.Errorf("shared value = %d, error = %v", value, err)
			}
		}()
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("refresh did not start")
	}
	releaseRefresh()
	readers.Wait()
	if calls.Load() != 1 {
		t.Fatalf("refresh calls = %d, want 1", calls.Load())
	}
}

func TestGovernanceSummaryCacheCancellationLeavesRefreshAvailable(t *testing.T) {
	var cache governanceSummaryCache[int]
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	releaseRefresh := sync.OnceFunc(func() { close(release) })
	defer releaseRefresh()
	fetch := func(ctx context.Context) (int, error) {
		started <- ctx
		select {
		case <-release:
			return 42, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := cache.load(ctx, fetch)
		result <- err
	}()
	var refreshCtx context.Context
	select {
	case refreshCtx = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not start")
	}
	deadline, ok := refreshCtx.Deadline()
	if !ok || time.Until(deadline) > governanceRefreshBudget {
		t.Errorf("refresh deadline = %v, present = %v", deadline, ok)
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled caller error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled caller kept waiting")
	}
	if err := refreshCtx.Err(); err != nil {
		t.Fatalf("caller cancellation stopped shared refresh: %v", err)
	}
	cache.mu.Lock()
	flight := cache.flight
	cache.mu.Unlock()
	if flight == nil {
		t.Fatal("shared refresh disappeared before completion")
	}
	releaseRefresh()
	select {
	case <-flight.done:
	case <-time.After(5 * time.Second):
		t.Fatal("shared refresh did not finish")
	}
	value, err := cache.load(context.Background(), func(context.Context) (int, error) {
		t.Error("completed shared refresh was discarded")
		return 0, nil
	})
	if err != nil || value != 42 {
		t.Fatalf("completed shared value = %d, error = %v", value, err)
	}
}

func TestGovernanceSummaryCacheReturnsRecentValueDuringRefresh(t *testing.T) {
	cache := governanceSummaryCache[int]{value: 7, expires: time.Now().Add(-time.Second)}
	started := make(chan struct{})
	release := make(chan struct{})
	releaseRefresh := sync.OnceFunc(func() { close(release) })
	defer releaseRefresh()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	value, err := cache.load(ctx, func(ctx context.Context) (int, error) {
		close(started)
		select {
		case <-release:
			return 42, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	})
	if err != nil || value != 7 {
		t.Fatalf("value during refresh = %d, error = %v", value, err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("background refresh did not start")
	}
	cache.mu.Lock()
	flight := cache.flight
	cache.mu.Unlock()
	releaseRefresh()
	select {
	case <-flight.done:
	case <-ctx.Done():
		t.Fatal("background refresh did not finish")
	}
	value, err = cache.load(ctx, func(context.Context) (int, error) {
		t.Error("refreshed value was discarded")
		return 0, nil
	})
	if err != nil || value != 42 {
		t.Fatalf("value after refresh = %d, error = %v", value, err)
	}
}

func TestGovernanceSummaryCacheDoesNotCacheErrors(t *testing.T) {
	var cache governanceSummaryCache[int]
	wantErr := errors.New("read failed")
	_, err := cache.load(context.Background(), func(context.Context) (int, error) {
		return 7, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("first error = %v", err)
	}
	value, err := cache.load(context.Background(), func(context.Context) (int, error) {
		return 42, nil
	})
	if err != nil || value != 42 {
		t.Fatalf("retry value = %d, error = %v", value, err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = cache.load(canceled, func(context.Context) (int, error) {
		t.Error("canceled caller started a refresh")
		return 0, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled cache hit error = %v", err)
	}
}

func TestGovernanceSummaryCacheStopsReusingOldValueAfterFailures(t *testing.T) {
	cache := governanceSummaryCache[int]{value: 7, expires: time.Now().Add(-time.Second)}
	wantErr := errors.New("read failed")
	finished := make(chan struct{})
	value, err := cache.load(context.Background(), func(context.Context) (int, error) {
		defer close(finished)
		return 0, wantErr
	})
	if err != nil || value != 7 {
		t.Fatalf("recent value = %d, error = %v", value, err)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("failed refresh did not finish")
	}
	cache.mu.Lock()
	flight := cache.flight
	cache.mu.Unlock()
	if flight != nil {
		select {
		case <-flight.done:
		case <-time.After(5 * time.Second):
			t.Fatal("failed refresh did not release readers")
		}
	}
	cache.mu.Lock()
	cache.expires = time.Now().Add(-governanceSummaryMaxAge)
	cache.mu.Unlock()
	_, err = cache.load(context.Background(), func(context.Context) (int, error) {
		return 0, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("old snapshot hid refresh failure: %v", err)
	}
}

func TestResourceGovernanceCachesAreIsolatedAndCloneArchiveTime(t *testing.T) {
	first, second := &Store{}, &Store{}
	firstCache := first.resourceGovernanceCache()
	secondCache := second.resourceGovernanceCache()
	if firstCache == secondCache || first.resourceGovernanceCache() != firstCache {
		t.Fatal("stores do not have stable separate caches")
	}
	at := time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC)
	firstCache.archive.value = ArchiveGovernanceSummary{Configured: true, OldestAvailableAt: &at}
	firstCache.archive.expires = time.Now().Add(governanceSummaryTTL)
	firstCache.pool.value = PublicPoolSLA{AvailableAliases: 12}
	firstCache.pool.expires = time.Now().Add(governanceSummaryTTL)
	secondCache.pool.value = PublicPoolSLA{AvailableAliases: 34}
	secondCache.pool.expires = time.Now().Add(governanceSummaryTTL)
	archive, err := first.ArchiveGovernance(context.Background())
	if err != nil || archive.OldestAvailableAt == nil {
		t.Fatalf("archive = %+v, error = %v", archive, err)
	}
	*archive.OldestAvailableAt = at.Add(time.Hour)
	again, err := first.ArchiveGovernance(context.Background())
	if err != nil || !again.OldestAvailableAt.Equal(at) {
		t.Fatalf("archive timestamp changed through returned pointer: %+v, error = %v", again, err)
	}
	for s, want := range map[*Store]int64{first: 12, second: 34} {
		pool, err := s.PublicPoolStatus(context.Background(), at)
		if err != nil || pool.AvailableAliases != want {
			t.Fatalf("pool available = %d, want %d, error = %v", pool.AvailableAliases, want, err)
		}
	}
}
