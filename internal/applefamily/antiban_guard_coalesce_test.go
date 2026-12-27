package applefamily

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
)

type testNetError struct {
	msg string
}

func (e testNetError) Error() string   { return e.msg }
func (e testNetError) Timeout() bool   { return true }
func (e testNetError) Temporary() bool { return true }

type coalescePersistRepo struct {
	*fakePhase2Repo
	saveCalls      atomic.Int32
	deleteCalls    atomic.Int32
	writeDelay     time.Duration
	activeWrites   atomic.Int32
	maxConcurrency atomic.Int32
	saveEvents     chan domain.EgressBreakerPersistedState
	deleteEvents   chan string
}

func newCoalescePersistRepo(writeDelay time.Duration) *coalescePersistRepo {
	return &coalescePersistRepo{
		fakePhase2Repo: newFakePhase2Repo(),
		writeDelay:     writeDelay,
		saveEvents:     make(chan domain.EgressBreakerPersistedState, 256),
		deleteEvents:   make(chan string, 64),
	}
}

func (r *coalescePersistRepo) trackWrite() func() {
	cur := r.activeWrites.Add(1)
	for {
		prev := r.maxConcurrency.Load()
		if cur <= prev || r.maxConcurrency.CompareAndSwap(prev, cur) {
			break
		}
	}
	if r.writeDelay > 0 {
		time.Sleep(r.writeDelay)
	}
	return func() {
		r.activeWrites.Add(-1)
	}
}

func (r *coalescePersistRepo) SaveEgressBreakerState(ctx context.Context, state domain.EgressBreakerPersistedState) error {
	done := r.trackWrite()
	defer done()
	r.saveCalls.Add(1)
	err := r.fakePhase2Repo.SaveEgressBreakerState(ctx, state)
	select {
	case r.saveEvents <- state:
	default:
	}
	return err
}

func (r *coalescePersistRepo) DeleteEgressBreakerState(ctx context.Context, egressKey string) error {
	done := r.trackWrite()
	defer done()
	r.deleteCalls.Add(1)
	err := r.fakePhase2Repo.DeleteEgressBreakerState(ctx, egressKey)
	select {
	case r.deleteEvents <- egressKey:
	default:
	}
	return err
}

func TestEgressBreakerPersistCoalescesHighFrequencyFailures(t *testing.T) {
	now := time.Date(2026, 12, 27, 17, 0, 0, 0, time.UTC)
	repo := newCoalescePersistRepo(0)
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	svc.breaker.now = func() time.Time { return now }
	// Raise failure threshold so 50 consecutive network failures increment state without opening the circuit.
	svc.breaker.threshold = 100
	defer func() {
		svc.stopEgressBreakerPersister()
		svc.Close()
	}()

	runtime.GC()
	time.Sleep(10 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()
	maxGoroutines := baseGoroutines

	id := EgressIdentity{Endpoint: "http://proxy-coalesce:8080"}
	fp := id.Fingerprint()

	// Burst 50 same-state failure increments within ~10ms.
	for i := 0; i < 50; i++ {
		permit, err := svc.breaker.Begin(id)
		if err != nil {
			t.Fatalf("Begin #%d: %v", i, err)
		}
		svc.breaker.Observe(permit, testNetError{msg: "i/o timeout"})
		if cur := runtime.NumGoroutine(); cur > maxGoroutines {
			maxGoroutines = cur
		}
	}

	// Goroutine burst must remain bounded (single flusher, not 50 spawned goroutines).
	if delta := maxGoroutines - baseGoroutines; delta > 12 {
		t.Fatalf("high-frequency breaker failures spawned too many goroutines: delta=%d (want <=12)", delta)
	}

	// First failure was a first-seen transition -> immediate save (~1 call).
	select {
	case <-repo.saveEvents:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for initial first-seen save")
	}

	// Wait past the 300ms debounce window for the coalesced tail save containing all 50 failures.
	deadline := time.Now().Add(2 * time.Second)
	var finalPersisted PersistedEgressState
	for time.Now().Before(deadline) {
		repo.fakePhase2Repo.mu.Lock()
		st, ok := repo.fakePhase2Repo.breakerStates[fp]
		repo.fakePhase2Repo.mu.Unlock()
		if ok && st.StateJSON != "" {
			var parsed PersistedEgressState
			if err := json.Unmarshal([]byte(st.StateJSON), &parsed); err == nil && len(parsed.Failures) == 50 {
				finalPersisted = parsed
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(finalPersisted.Failures) != 50 {
		t.Fatalf("expected final persisted failures count = 50, got %d (total saves=%d)", len(finalPersisted.Failures), repo.saveCalls.Load())
	}

	// 50 rapid failures must coalesce into very few PG writes (typically 2: first-seen + 300ms flush), not 50!
	if got := repo.saveCalls.Load(); got > 5 {
		t.Fatalf("expected 50 rapid failures to coalesce into <=5 DB writes, got %d", got)
	}
}

func TestEgressBreakerPersistTransitionFlushesImmediately(t *testing.T) {
	now := time.Date(2026, 12, 27, 17, 30, 0, 0, time.UTC)
	repo := newCoalescePersistRepo(0)
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	svc.breaker.now = func() time.Time { return now }
	svc.breaker.threshold = 100
	defer func() {
		svc.stopEgressBreakerPersister()
		svc.Close()
	}()

	id := EgressIdentity{Endpoint: "http://proxy-transition:8080", AccountID: 7}
	fp := id.Fingerprint()

	// 1. First-seen failure flushes immediately (<150ms, bypassing 300ms debounce).
	start := time.Now()
	p1, err := svc.breaker.Begin(id)
	if err != nil {
		t.Fatalf("Begin 1: %v", err)
	}
	svc.breaker.Observe(p1, testNetError{msg: "connection reset"})
	select {
	case <-repo.saveEvents:
	case <-time.After(150 * time.Millisecond):
		t.Fatal("first-seen transition did not flush immediately")
	}
	if elapsed := time.Since(start); elapsed >= 250*time.Millisecond {
		t.Fatalf("first-seen flush took %v, expected immediate (<250ms)", elapsed)
	}

	// 2. Enqueue a same-state failure (enters 300ms debounce), then immediately trip
	// shared risk cascade across 2 distinct accounts (openUntil nil -> non-nil,
	// trippedByRisk false -> true): transition must preempt debounce and flush immediately.
	p2, err := svc.breaker.Begin(id)
	if err != nil {
		t.Fatalf("Begin 2: %v", err)
	}
	svc.breaker.Observe(p2, testNetError{msg: "connection reset"})

	start = time.Now()
	svc.breaker.RecordRiskEvent(id, applenative.ErrAccountLocked)
	svc.breaker.RecordRiskEvent(EgressIdentity{Endpoint: id.Endpoint, AccountID: 8}, applenative.ErrAccountLocked)
	deadline := time.Now().Add(180 * time.Millisecond)
	trippedPersisted := false
	for time.Now().Before(deadline) {
		repo.fakePhase2Repo.mu.Lock()
		st, ok := repo.fakePhase2Repo.breakerStates[fp]
		repo.fakePhase2Repo.mu.Unlock()
		if ok && st.OpenUntil != nil && st.TrippedByRisk {
			trippedPersisted = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !trippedPersisted {
		t.Fatalf("risk trip transition did not flush immediately (elapsed=%v)", time.Since(start))
	}

	// 3. Reset deletion transition flushes immediately (<180ms).
	// Resetting a shared fingerprint deletes both the shared key and any per-account child keys concurrently.
	start = time.Now()
	svc.ResetEgressBreaker(fp, false)
	deleteTimer := time.NewTimer(180 * time.Millisecond)
	defer deleteTimer.Stop()
	for {
		select {
		case key := <-repo.deleteEvents:
			if key == fp {
				goto deletedSharedKey
			}
		case <-deleteTimer.C:
			t.Fatal("reset delete transition did not flush shared key immediately")
		}
	}
deletedSharedKey:
	if elapsed := time.Since(start); elapsed >= 250*time.Millisecond {
		t.Fatalf("delete transition flush took %v, expected immediate (<250ms)", elapsed)
	}
}

func TestEgressBreakerPersisterBoundedConcurrencyAndGracefulDrain(t *testing.T) {
	now := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	repo := newCoalescePersistRepo(25 * time.Millisecond)
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	svc.breaker.now = func() time.Time { return now }
	svc.breaker.threshold = 100
	defer svc.Close()

	// Enqueue 16 distinct keys simultaneously (each first-seen -> due immediately).
	const keyCount = 16
	var wg sync.WaitGroup
	keys := make([]string, keyCount)
	for i := 0; i < keyCount; i++ {
		id := EgressIdentity{Endpoint: fmt.Sprintf("http://proxy-conc-%d:8080", i)}
		keys[i] = id.Fingerprint()
		wg.Add(1)
		go func(eid EgressIdentity) {
			defer wg.Done()
			p, err := svc.breaker.Begin(eid)
			if err != nil {
				t.Errorf("Begin %v: %v", eid, err)
				return
			}
			svc.breaker.Observe(p, testNetError{msg: "connect refused"})
			// Also enqueue a debounced follow-up failure that must be drained cleanly on stop.
			p2, err := svc.breaker.Begin(eid)
			if err != nil {
				t.Errorf("Begin2 %v: %v", eid, err)
				return
			}
			svc.breaker.Observe(p2, testNetError{msg: "connect refused"})
		}(id)
	}
	wg.Wait()

	// Graceful stop must drain all pending dirty items (including those still in 300ms debounce).
	svc.stopEgressBreakerPersister()

	if maxConc := repo.maxConcurrency.Load(); maxConc > egressPersistMaxConcurrency {
		t.Fatalf("persister exceeded bounded concurrency %d: peak=%d", egressPersistMaxConcurrency, maxConc)
	}

	repo.fakePhase2Repo.mu.Lock()
	defer repo.fakePhase2Repo.mu.Unlock()
	for i, fp := range keys {
		st, ok := repo.fakePhase2Repo.breakerStates[fp]
		if !ok {
			t.Fatalf("key %d (%s) missing after graceful drain", i, fp)
		}
		var parsed PersistedEgressState
		if err := json.Unmarshal([]byte(st.StateJSON), &parsed); err != nil {
			t.Fatalf("unmarshal state for key %d: %v", i, err)
		}
		if len(parsed.Failures) != 2 {
			t.Fatalf("key %d final persisted failures = %d, want 2 (graceful drain must flush debounced tail)", i, len(parsed.Failures))
		}
	}
}
