package autocreate

import (
	"context"
	"errors"
	mathrand "math/rand/v2"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

type seededRandom struct {
	rng *mathrand.Rand
}

type pausedCreationRisk struct{ until time.Time }

func (p pausedCreationRisk) Error() string                  { return "ACCOUNT_RISK_FROZEN" }
func (p pausedCreationRisk) AccountRiskResumeAt() time.Time { return p.until }

func TestProcessDueRiskDeadlinePreservesSchedule(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	until := now.Add(72 * time.Hour)
	for _, preexisting := range []bool{false, true} {
		repo := &warmupTestRepo{}
		blocked := preexisting
		manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
			blocked = true
			return domain.Alias{}, apple.ErrSignInRestricted
		}, nil, WithCreationGuard(func(context.Context, int64) error {
			if blocked {
				return pausedCreationRisk{until}
			}
			return nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		manager.clock = func() time.Time { return now }
		if cap(manager.workerSem) != 3 {
			t.Fatal("expected three creation workers")
		}
		schedule := domain.AliasCreationSchedule{AccountID: 42, Enabled: true, NextRunAt: &now, PlannedAt: []time.Time{now, now.Add(3 * time.Minute)}}
		manager.processDue(context.Background(), schedule)
		if repo.rescheduled != 1 || len(repo.lastRescheduled) == 0 || !repo.lastRescheduled[0].Equal(until) {
			t.Fatalf("preexisting=%v, schedule=%v", preexisting, repo.lastRescheduled)
		}
		if preexisting && repo.claimed != 0 || !preexisting && repo.claimed != 1 {
			t.Fatalf("preexisting=%v, claims=%d", preexisting, repo.claimed)
		}
	}
}

func (r seededRandom) IntN(n int) int { return r.rng.IntN(n) }

type fixedRandom struct{ value int }

func (r fixedRandom) IntN(int) int { return r.value }

type stubAutoCreateRepo struct {
	Repository
	claimed     int
	rescheduled int
	lastPlanned []time.Time
}

func (r *stubAutoCreateRepo) StopAliasCreationIfFull(context.Context, int64, time.Time) (bool, error) {
	return false, nil
}

func (r *stubAutoCreateRepo) RescheduleAliasCreation(_ context.Context, _ int64, _ time.Time, planned []time.Time, _ time.Time) (bool, error) {
	r.rescheduled++
	r.lastPlanned = append([]time.Time(nil), planned...)
	return true, nil
}

func (r *stubAutoCreateRepo) ClaimAliasCreation(context.Context, int64, time.Time, []time.Time, time.Time) (bool, error) {
	r.claimed++
	return true, nil
}

func TestGeneratePlanWideHumanLikeDistribution(t *testing.T) {
	anchor := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	globalMin := time.Hour
	globalMax := time.Duration(0)
	for seed := uint64(1); seed <= 25; seed++ {
		rng := seededRandom{rng: mathrand.New(mathrand.NewPCG(seed, seed*7+3))}
		planned, err := generatePlan(anchor, rng)
		if err != nil {
			t.Fatalf("seed %d generatePlan failed: %v", seed, err)
		}
		if len(planned) != CreationsPerCycle {
			t.Fatalf("len(planned) = %d, want %d", len(planned), CreationsPerCycle)
		}
		prev := anchor
		var sum time.Duration
		for i, ts := range planned {
			if !ts.After(prev) {
				t.Fatalf("seed %d slot %d not monotonic: %v <= %v", seed, i, ts, prev)
			}
			gap := ts.Sub(prev)
			if gap < MinimumInterval {
				t.Fatalf("seed %d slot %d gap %v < %v", seed, i, gap, MinimumInterval)
			}
			if gap > 230*time.Second {
				t.Fatalf("seed %d slot %d gap %v > 230s", seed, i, gap)
			}
			if gap < globalMin {
				globalMin = gap
			}
			if gap > globalMax {
				globalMax = gap
			}
			sum += gap
			prev = ts
		}
		if sum != CycleDuration {
			t.Fatalf("seed %d total duration = %v, want %v", seed, sum, CycleDuration)
		}
	}
	if globalMin >= 146*time.Second || globalMax <= 167*time.Second {
		t.Fatalf("expected wider human-like jitter beyond legacy 146s..167s, got %v..%v", globalMin, globalMax)
	}

	if _, err := generatePlan(anchor, fixedRandom{value: 0}); err != nil {
		t.Fatalf("fixed zero random failed: %v", err)
	}
	if _, err := generatePlan(anchor, fixedRandom{value: -1}); !errors.Is(err, errInvalidRandom) {
		t.Fatalf("expected errInvalidRandom, got %v", err)
	}
}

func TestProcessDueRespectsCreationGuard(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	repo := &stubAutoCreateRepo{}
	creatorCalls := 0
	manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		creatorCalls++
		return domain.Alias{Address: "x@icloud.com"}, nil
	}, nil, WithCreationGuard(func(context.Context, int64) error {
		return errors.New("ANTIBAN_PANIC_STOP")
	}))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return now }
	due := now.Add(-time.Second)
	schedule := domain.AliasCreationSchedule{
		AccountID: 42,
		Enabled:   true,
		NextRunAt: &due,
		PlannedAt: []time.Time{due, due.Add(3 * time.Minute)},
	}
	manager.processDue(context.Background(), schedule)
	if repo.claimed != 0 || creatorCalls != 0 {
		t.Fatalf("guard must prevent claim and creator, got claimed=%d creatorCalls=%d", repo.claimed, creatorCalls)
	}
	if repo.rescheduled != 1 || len(repo.lastPlanned) == 0 || !repo.lastPlanned[0].Equal(now.Add(creationGuardDeferDelay)) {
		t.Fatalf("expected defer to %v, got rescheduled=%d planned=%v", now.Add(creationGuardDeferDelay), repo.rescheduled, repo.lastPlanned)
	}
}

type stubSelfHealAutoCreateRepo struct {
	stubAutoCreateRepo
	selfHealState     string
	recordFailures    int
	restoredCount     int
	restoredClaimedAt time.Time
	restoredPrevAt    *time.Time
	disabledCount     int
}

func (r *stubSelfHealAutoCreateRepo) GetAccountSelfHealState(context.Context, int64) (string, error) {
	return r.selfHealState, nil
}

func (r *stubSelfHealAutoCreateRepo) RecordAliasCreationSuccess(context.Context, int64, time.Time, string) error {
	return nil
}

func (r *stubSelfHealAutoCreateRepo) RecordAliasCreationFailure(context.Context, int64, time.Time, string) error {
	r.recordFailures++
	return nil
}

func (r *stubSelfHealAutoCreateRepo) RestoreAliasCreationAttemptedAt(_ context.Context, _ int64, claimedAt time.Time, prev *time.Time, _ time.Time) (bool, error) {
	r.restoredCount++
	r.restoredClaimedAt = claimedAt
	r.restoredPrevAt = prev
	return true, nil
}

func (r *stubSelfHealAutoCreateRepo) DisableAliasCreation(context.Context, int64, time.Time) error {
	r.disabledCount++
	return nil
}

func TestProcessDueRestoresAttemptedAtOnCreatorSelfHealIsolation(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	due := now.Add(-time.Second)
	prevAttempt := now.Add(-15 * time.Minute)
	schedule := domain.AliasCreationSchedule{
		AccountID:       42,
		Enabled:         true,
		NextRunAt:       &due,
		PlannedAt:       []time.Time{due, due.Add(3 * time.Minute)},
		LastAttemptedAt: &prevAttempt,
	}

	repo := &stubSelfHealAutoCreateRepo{selfHealState: "healthy"}
	mgr, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		return domain.Alias{}, errors.New("ACCOUNT_SELF_HEAL_ISOLATED")
	}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mgr.clock = func() time.Time { return now }
	mgr.processDue(context.Background(), schedule)

	if repo.claimed != 1 {
		t.Fatalf("expected claim=1 before post-lock isolation check, got %d", repo.claimed)
	}
	if repo.restoredCount != 1 || !repo.restoredClaimedAt.Equal(now) || repo.restoredPrevAt == nil || !repo.restoredPrevAt.Equal(prevAttempt) {
		t.Fatalf("expected RestoreAliasCreationAttemptedAt to restore %v, got count=%d claimedAt=%v prev=%v", prevAttempt, repo.restoredCount, repo.restoredClaimedAt, repo.restoredPrevAt)
	}
	if repo.rescheduled != 1 || len(repo.lastPlanned) == 0 || !repo.lastPlanned[0].Equal(now.Add(creationGuardErrorDeferDelay)) {
		t.Fatalf("expected 10m guard defer to %v, got rescheduled=%d planned=%v", now.Add(creationGuardErrorDeferDelay), repo.rescheduled, repo.lastPlanned)
	}
	if repo.disabledCount != 0 {
		t.Fatalf("self-heal isolation must not disable alias creation schedule, got disabled=%d", repo.disabledCount)
	}
}

func TestProcessDueSelfHealIsolationDefersSlotAndAllowsHealthy(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	due := now.Add(-time.Second)
	schedule := domain.AliasCreationSchedule{
		AccountID: 42,
		Enabled:   true,
		NextRunAt: &due,
		PlannedAt: []time.Time{due, due.Add(3 * time.Minute)},
	}

	// 1. CreationGuard returning ErrSelfHealIsolated defers the slot by 5m.
	guardRepo := &stubAutoCreateRepo{}
	creatorCalls := 0
	guardMgr, err := New(guardRepo, func(context.Context, int64) (domain.Alias, error) {
		creatorCalls++
		return domain.Alias{Address: "x@icloud.com"}, nil
	}, nil, WithCreationGuard(func(context.Context, int64) error {
		return ErrSelfHealIsolated
	}))
	if err != nil {
		t.Fatalf("New guard manager: %v", err)
	}
	guardMgr.clock = func() time.Time { return now }
	guardMgr.processDue(context.Background(), schedule)
	if guardRepo.claimed != 0 || creatorCalls != 0 {
		t.Fatalf("ErrSelfHealIsolated must block claim and creator, got claimed=%d creatorCalls=%d", guardRepo.claimed, creatorCalls)
	}
	if guardRepo.rescheduled != 1 || len(guardRepo.lastPlanned) == 0 || !guardRepo.lastPlanned[0].Equal(now.Add(creationGuardDeferDelay)) {
		t.Fatalf("expected 5m defer to %v, got rescheduled=%d planned=%v", now.Add(creationGuardDeferDelay), guardRepo.rescheduled, guardRepo.lastPlanned)
	}

	// 2. Repo GetAccountSelfHealState isolates quarantined/probing/manual_required and allows healthy.
	for _, state := range []string{"quarantined", "probing", "manual_required"} {
		repo := &stubSelfHealAutoCreateRepo{selfHealState: state}
		calls := 0
		mgr, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
			calls++
			return domain.Alias{Address: "x@icloud.com"}, nil
		}, nil)
		if err != nil {
			t.Fatalf("New(%s): %v", state, err)
		}
		mgr.clock = func() time.Time { return now }
		mgr.processDue(context.Background(), schedule)
		if repo.claimed != 0 || calls != 0 {
			t.Fatalf("state=%s must defer without claim, got claimed=%d calls=%d", state, repo.claimed, calls)
		}
		if repo.rescheduled != 1 || len(repo.lastPlanned) == 0 || !repo.lastPlanned[0].Equal(now.Add(creationGuardDeferDelay)) {
			t.Fatalf("state=%s expected 5m defer, got rescheduled=%d planned=%v", state, repo.rescheduled, repo.lastPlanned)
		}
	}

	healthyRepo := &stubSelfHealAutoCreateRepo{selfHealState: "healthy"}
	healthyCalls := 0
	healthyMgr, err := New(healthyRepo, func(context.Context, int64) (domain.Alias, error) {
		healthyCalls++
		return domain.Alias{Address: "ok@icloud.com"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("New(healthy): %v", err)
	}
	healthyMgr.clock = func() time.Time { return now }
	healthyMgr.processDue(context.Background(), schedule)
	if healthyRepo.claimed != 1 || healthyCalls != 1 {
		t.Fatalf("healthy state must allow creation, got claimed=%d calls=%d", healthyRepo.claimed, healthyCalls)
	}
}
