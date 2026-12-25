package autocreate

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type precheckBackoffRepo struct {
	mu          sync.Mutex
	schedules   []domain.AliasCreationSchedule
	failStopIDs map[int64]bool
	stopCalls   map[int64]int
	claimedIDs  []int64
}

func (r *precheckBackoffRepo) GetAliasCreationSchedule(_ context.Context, accountID int64) (domain.AliasCreationSchedule, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.schedules {
		if s.AccountID == accountID {
			return s, nil
		}
	}
	return domain.AliasCreationSchedule{AccountID: accountID}, nil
}

func (r *precheckBackoffRepo) ListDueAliasCreationSchedules(_ context.Context, _ time.Time) ([]domain.AliasCreationSchedule, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.AliasCreationSchedule, len(r.schedules))
	copy(out, r.schedules)
	return out, nil
}

func (r *precheckBackoffRepo) EnableAliasCreation(context.Context, int64, []time.Time, time.Time) error {
	return nil
}
func (r *precheckBackoffRepo) DisableAliasCreation(context.Context, int64, time.Time) error {
	return nil
}

func (r *precheckBackoffRepo) StopAliasCreationIfFull(_ context.Context, accountID int64, _ time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopCalls == nil {
		r.stopCalls = make(map[int64]int)
	}
	r.stopCalls[accountID]++
	if r.failStopIDs[accountID] {
		return false, errors.New("db precheck failure")
	}
	return false, nil
}

func (r *precheckBackoffRepo) RescheduleAliasCreation(context.Context, int64, time.Time, []time.Time, time.Time) (bool, error) {
	return true, nil
}

func (r *precheckBackoffRepo) ClaimAliasCreation(_ context.Context, accountID int64, _ time.Time, _ []time.Time, _ time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claimedIDs = append(r.claimedIDs, accountID)
	for i := range r.schedules {
		if r.schedules[i].AccountID == accountID {
			future := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
			r.schedules[i].NextRunAt = &future
		}
	}
	return true, nil
}

func (r *precheckBackoffRepo) RecordAliasCreationSuccess(context.Context, int64, time.Time, string) error {
	return nil
}
func (r *precheckBackoffRepo) RecordAliasCreationFailure(context.Context, int64, time.Time, string) error {
	return nil
}

func TestPrecheckFailureAppliesExponentialBackoffAndDoesNotStarveHealthyAccounts(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	currentTime := now
	due := now.Add(-5 * time.Second)

	repo := &precheckBackoffRepo{
		failStopIDs: map[int64]bool{1: true, 2: true, 3: true},
		schedules: []domain.AliasCreationSchedule{
			{AccountID: 1, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due}},
			{AccountID: 2, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due}},
			{AccountID: 3, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due}},
			{AccountID: 4, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due}},
		},
	}
	var created atomic.Int64
	m, err := New(repo, func(_ context.Context, accountID int64) (domain.Alias, error) {
		created.Store(accountID)
		return domain.Alias{ID: 100, AccountID: accountID, Address: "ok@icloud.com"}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.clock = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return currentTime
	}

	// First dispatch: bad accounts 1, 2, 3 fail precheck and enter 10s backoff; concurrency=3.
	m.dispatchDue(context.Background())
	m.workerWG.Wait()

	// Second dispatch 1 second later: bad accounts 1, 2, 3 must be skipped by backoff,
	// freeing worker slots so healthy account 4 runs immediately.
	mu.Lock()
	currentTime = currentTime.Add(time.Second)
	mu.Unlock()
	m.dispatchDue(context.Background())
	m.workerWG.Wait()

	if created.Load() != 4 {
		t.Fatalf("expected healthy account 4 to be processed without starvation, got %d", created.Load())
	}
	repo.mu.Lock()
	calls1 := repo.stopCalls[1]
	repo.mu.Unlock()
	if calls1 != 1 {
		t.Fatalf("expected failing account 1 to be skipped during backoff, got %d calls", calls1)
	}

	// Advance past first 10s backoff -> account 1 retried once, then enters 20s backoff.
	mu.Lock()
	currentTime = currentTime.Add(11 * time.Second)
	mu.Unlock()
	m.dispatchDue(context.Background())
	m.workerWG.Wait()

	// 15 seconds later (< 20s second backoff) -> still skipped.
	mu.Lock()
	currentTime = currentTime.Add(15 * time.Second)
	mu.Unlock()
	m.dispatchDue(context.Background())
	m.workerWG.Wait()

	repo.mu.Lock()
	calls1After := repo.stopCalls[1]
	repo.mu.Unlock()
	if calls1After != 2 {
		t.Fatalf("expected exponential 20s backoff on second failure (total 2 calls), got %d", calls1After)
	}
}
