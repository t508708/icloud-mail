package autocreate

import (
	"context"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type stubWarmupProvider struct {
	status domain.AccountWarmupStatus
	err    error
}

func (p *stubWarmupProvider) AccountWarmupStatus(context.Context, int64) (domain.AccountWarmupStatus, error) {
	if p.err != nil {
		return domain.AccountWarmupStatus{}, p.err
	}
	return p.status, nil
}

type warmupTestRepo struct {
	Repository
	claimed            int
	rescheduled        int
	successes          int
	failures           int
	throttles          int
	lastClaimedPlanned []time.Time
	lastRescheduled    []time.Time
	recentCount        int
	recentErr          error
	useRecentCounter   bool
}

func (r *warmupTestRepo) StopAliasCreationIfFull(context.Context, int64, time.Time) (bool, error) {
	return false, nil
}

func (r *warmupTestRepo) RescheduleAliasCreation(_ context.Context, _ int64, _ time.Time, planned []time.Time, _ time.Time) (bool, error) {
	r.rescheduled++
	r.lastRescheduled = append([]time.Time(nil), planned...)
	return true, nil
}

func (r *warmupTestRepo) ClaimAliasCreation(_ context.Context, _ int64, _ time.Time, planned []time.Time, _ time.Time) (bool, error) {
	r.claimed++
	r.lastClaimedPlanned = append([]time.Time(nil), planned...)
	return true, nil
}

func (r *warmupTestRepo) RecordAliasCreationSuccess(context.Context, int64, time.Time, string) error {
	r.successes++
	return nil
}

func (r *warmupTestRepo) RecordAliasCreationFailure(context.Context, int64, time.Time, string) error {
	r.failures++
	return nil
}

func (r *warmupTestRepo) RecordAccountPacingThrottle(context.Context, int64, time.Time) error {
	r.throttles++
	return nil
}

type warmupTestRepoWithCounter struct {
	*warmupTestRepo
}

func (r *warmupTestRepoWithCounter) CountRecentAliasCreations(context.Context, int64, time.Time, time.Time) (int, error) {
	if r.recentErr != nil {
		return 0, r.recentErr
	}
	return r.recentCount, nil
}

func TestWarmupStage0ThrottlesTo4PerHour(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	now := base
	repo := &warmupTestRepo{}
	creatorCalls := 0
	manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		creatorCalls++
		return domain.Alias{ID: int64(creatorCalls), Address: "a@icloud.com"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return now }
	manager.SetWarmupProvider(&stubWarmupProvider{
		status: domain.AccountWarmupStatus{
			AccountID:   10,
			Stage:       domain.WarmupStageColdStart,
			StageLabel:  domain.WarmupStageLabelColdStart,
			HourlyLimit: 4,
			Exempt:      false,
		},
	})

	// 1) Too soon since LastAttemptedAt (3m < 15m): defer without error or pacing pollution.
	lastAttempt := base.Add(-3 * time.Minute)
	due := base
	sched := domain.AliasCreationSchedule{
		AccountID:       10,
		Enabled:         true,
		NextRunAt:       &due,
		LastAttemptedAt: &lastAttempt,
		PlannedAt:       []time.Time{due, due.Add(150 * time.Second), due.Add(300 * time.Second)},
	}
	manager.processDue(context.Background(), sched)
	if repo.claimed != 0 || creatorCalls != 0 || repo.failures != 0 || repo.throttles != 0 {
		t.Fatalf("expected silent defer, got claimed=%d creator=%d failures=%d throttles=%d", repo.claimed, creatorCalls, repo.failures, repo.throttles)
	}
	wantDeferred := lastAttempt.Add(15 * time.Minute)
	if repo.rescheduled != 1 || len(repo.lastRescheduled) == 0 || !repo.lastRescheduled[0].Equal(wantDeferred) {
		t.Fatalf("expected defer to %v, got rescheduled=%d planned=%v", wantDeferred, repo.rescheduled, repo.lastRescheduled)
	}

	// 2) Run 4 attempts spaced 15 minutes apart (10:00, 10:15, 10:30, 10:45).
	// Verify planAfterClaim schedules next slot 15m ahead each time.
	currentPlanned := []time.Time{
		base,
		base.Add(150 * time.Second),
		base.Add(300 * time.Second),
		base.Add(450 * time.Second),
		base.Add(600 * time.Second),
		base.Add(750 * time.Second),
	}
	var lastRun *time.Time
	for i := 0; i < 4; i++ {
		now = currentPlanned[0]
		nextDue := currentPlanned[0]
		s := domain.AliasCreationSchedule{
			AccountID:       10,
			Enabled:         true,
			NextRunAt:       &nextDue,
			LastAttemptedAt: lastRun,
			PlannedAt:       currentPlanned,
		}
		manager.processDue(context.Background(), s)
		if creatorCalls != i+1 {
			t.Fatalf("step %d: expected creatorCalls=%d, got %d", i, i+1, creatorCalls)
		}
		wantNext := now.Add(15 * time.Minute)
		if len(repo.lastClaimedPlanned) == 0 || !repo.lastClaimedPlanned[0].Equal(wantNext) {
			t.Fatalf("step %d: expected next planned %v, got %v", i, wantNext, repo.lastClaimedPlanned)
		}
		ts := now
		lastRun = &ts
		currentPlanned = repo.lastClaimedPlanned
	}

	// 3) Before 11:00 (e.g. 10:59:30), even if LastAttemptedAt is nil, hourly cap (4) defers to 11:00:00.
	now = base.Add(59*time.Minute + 30*time.Second)
	earlyDue := now
	repo.rescheduled = 0
	manager.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID: 10,
		Enabled:   true,
		NextRunAt: &earlyDue,
		PlannedAt: []time.Time{earlyDue, earlyDue.Add(150 * time.Second)},
	})
	if creatorCalls != 4 {
		t.Fatalf("hourly limit 4 must prevent 5th creation within hour, got %d", creatorCalls)
	}
	wantWindowRelease := base.Add(time.Hour)
	if repo.rescheduled != 1 || len(repo.lastRescheduled) == 0 || !repo.lastRescheduled[0].Equal(wantWindowRelease) {
		t.Fatalf("expected defer to window release %v, got rescheduled=%d planned=%v", wantWindowRelease, repo.rescheduled, repo.lastRescheduled)
	}

	// 4) Exactly at 11:00:00 (oldest entry falls out of (now-1h, now]), 5th creation proceeds.
	now = wantWindowRelease
	due5 := now
	manager.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID:       10,
		Enabled:         true,
		NextRunAt:       &due5,
		LastAttemptedAt: lastRun,
		PlannedAt:       []time.Time{due5, due5.Add(150 * time.Second)},
	})
	if creatorCalls != 5 {
		t.Fatalf("expected 5th creation at %v once window rolled over, got %d", now, creatorCalls)
	}
}

func TestWarmupStage1ThrottlesTo12PerHourAndHonorsRepoCounter(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	now := base
	inner := &warmupTestRepo{recentCount: 3}
	repo := &warmupTestRepoWithCounter{warmupTestRepo: inner}
	creatorCalls := 0
	manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		creatorCalls++
		return domain.Alias{ID: int64(creatorCalls), Address: "b@icloud.com"}, nil
	}, nil, WithWarmupProvider(&stubWarmupProvider{
		status: domain.AccountWarmupStatus{
			AccountID:   20,
			Stage:       domain.WarmupStageRamping,
			StageLabel:  domain.WarmupStageLabelRamping,
			HourlyLimit: 12,
			Exempt:      false,
		},
	}))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return now }

	// Within 5m gap (2m30s elapsed): defer to LastAttemptedAt + 5m.
	lastAttempt := base.Add(-150 * time.Second)
	due := base
	manager.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID:       20,
		Enabled:         true,
		NextRunAt:       &due,
		LastAttemptedAt: &lastAttempt,
		PlannedAt:       []time.Time{due, due.Add(150 * time.Second)},
	})
	if creatorCalls != 0 || inner.rescheduled != 1 || !inner.lastRescheduled[0].Equal(lastAttempt.Add(5*time.Minute)) {
		t.Fatalf("expected stage1 5m defer, calls=%d rescheduled=%d planned=%v", creatorCalls, inner.rescheduled, inner.lastRescheduled)
	}

	// After 5m gap: executes and plans next slot 5m later.
	now = lastAttempt.Add(5 * time.Minute)
	due = now
	manager.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID:       20,
		Enabled:         true,
		NextRunAt:       &due,
		LastAttemptedAt: &lastAttempt,
		PlannedAt:       []time.Time{due, due.Add(150 * time.Second), due.Add(300 * time.Second)},
	})
	if creatorCalls != 1 {
		t.Fatalf("expected stage1 execution after 5m, got %d", creatorCalls)
	}
	if len(inner.lastClaimedPlanned) == 0 || !inner.lastClaimedPlanned[0].Equal(now.Add(5*time.Minute)) {
		t.Fatalf("expected next slot at +5m (%v), got %v", now.Add(5*time.Minute), inner.lastClaimedPlanned)
	}

	// Simulate restart with persisted hourly count already at 12: must defer by warmupGap (5m).
	inner.recentCount = 12
	inner.rescheduled = 0
	now = now.Add(10 * time.Minute)
	due = now
	manager.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID: 20,
		Enabled:   true,
		NextRunAt: &due,
		PlannedAt: []time.Time{due, due.Add(150 * time.Second)},
	})
	if creatorCalls != 1 {
		t.Fatalf("expected persisted hourly cap to prevent burst, got calls=%d", creatorCalls)
	}
	if inner.rescheduled != 1 || !inner.lastRescheduled[0].Equal(now.Add(5*time.Minute)) {
		t.Fatalf("expected defer to +5m (%v), got rescheduled=%d planned=%v", now.Add(5*time.Minute), inner.rescheduled, inner.lastRescheduled)
	}
}

func TestWarmupStage2GraduatesToFullSpeedImmediately(t *testing.T) {
	base := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	now := base
	repo := &warmupTestRepo{}
	provider := &stubWarmupProvider{
		status: domain.AccountWarmupStatus{
			AccountID:   30,
			Stage:       domain.WarmupStageColdStart,
			StageLabel:  domain.WarmupStageLabelColdStart,
			HourlyLimit: 4,
			Exempt:      false,
		},
	}
	creatorCalls := 0
	manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		creatorCalls++
		return domain.Alias{ID: int64(creatorCalls), Address: "c@icloud.com"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return now }
	manager.SetWarmupProvider(provider)

	// First run in Stage 0 shifts next slot to +15m while keeping original ~155s relative gaps.
	due1 := base
	manager.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID: 30,
		Enabled:   true,
		NextRunAt: &due1,
		PlannedAt: []time.Time{due1, due1.Add(155 * time.Second), due1.Add(310 * time.Second)},
	})
	if creatorCalls != 1 {
		t.Fatalf("expected 1st run in stage0, got %d", creatorCalls)
	}
	stage0Next := repo.lastClaimedPlanned
	if !stage0Next[0].Equal(base.Add(15 * time.Minute)) {
		t.Fatalf("expected stage0 next at +15m, got %v", stage0Next[0])
	}

	// Graduate to Stage 2 (23/h): next run immediately restores full-speed ~155s spacing.
	provider.status = domain.AccountWarmupStatus{
		AccountID:   30,
		Stage:       domain.WarmupStageSteady,
		StageLabel:  domain.WarmupStageLabelSteady,
		HourlyLimit: CreationsPerCycle,
		Exempt:      false,
	}
	now = stage0Next[0]
	due2 := now
	lastRun := base
	manager.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID:       30,
		Enabled:         true,
		NextRunAt:       &due2,
		LastAttemptedAt: &lastRun,
		PlannedAt:       stage0Next,
	})
	if creatorCalls != 2 {
		t.Fatalf("expected 2nd run after graduation, got %d", creatorCalls)
	}
	gotGap := repo.lastClaimedPlanned[0].Sub(now)
	if gotGap != 155*time.Second {
		t.Fatalf("expected immediate full-speed gap 155s after graduation, got %v", gotGap)
	}
}

func TestWarmupSteadyStageDoesNotCapMature30Policy(t *testing.T) {
	mature := domain.DefaultMatureCreationCadencePolicy()
	// Graduated non-exempt steady account with legacy 23/h warmup status must NOT
	// throttle a 30/h mature cadence policy.
	if limit, gap, active := warmupGapForStatusForPolicy(domain.AccountWarmupStatus{
		AccountID:   77,
		Stage:       domain.WarmupStageSteady,
		StageLabel:  domain.WarmupStageLabelSteady,
		HourlyLimit: 23,
		Exempt:      false,
	}, mature); active || limit != 0 || gap != 0 {
		t.Fatalf("steady stage must not throttle 30/h mature policy, got limit=%d gap=%v active=%v", limit, gap, active)
	}

	// Stage 0 (4/h) and Stage 1 (12/h) must still actively throttle 30/h policy.
	if limit, gap, active := warmupGapForStatusForPolicy(domain.AccountWarmupStatus{
		AccountID:   96,
		Stage:       domain.WarmupStageColdStart,
		StageLabel:  domain.WarmupStageLabelColdStart,
		HourlyLimit: 4,
		Exempt:      false,
	}, mature); !active || limit != 4 || gap != 15*time.Minute {
		t.Fatalf("stage 0 cold_start should throttle at 4/h (15m), got limit=%d gap=%v active=%v", limit, gap, active)
	}
	if limit, gap, active := warmupGapForStatusForPolicy(domain.AccountWarmupStatus{
		AccountID:   96,
		Stage:       domain.WarmupStageRamping,
		StageLabel:  domain.WarmupStageLabelRamping,
		HourlyLimit: 12,
		Exempt:      false,
	}, mature); !active || limit != 12 || gap != 5*time.Minute {
		t.Fatalf("stage 1 ramping should throttle at 12/h (5m), got limit=%d gap=%v active=%v", limit, gap, active)
	}
}

func TestWarmupExemptBypassesThrottling(t *testing.T) {
	base := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	repo := &warmupTestRepo{}
	creatorCalls := 0
	manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		creatorCalls++
		return domain.Alias{ID: int64(creatorCalls), Address: "d@icloud.com"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return base }
	manager.SetWarmupProvider(&stubWarmupProvider{
		status: domain.AccountWarmupStatus{
			AccountID:    40,
			Stage:        domain.WarmupStageColdStart,
			StageLabel:   domain.WarmupStageLabelExempt,
			HourlyLimit:  4,
			Exempt:       true,
			ExemptReason: "aged account",
		},
	})

	lastRun := base.Add(-150 * time.Second)
	due := base
	manager.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID:       40,
		Enabled:         true,
		NextRunAt:       &due,
		LastAttemptedAt: &lastRun,
		PlannedAt:       []time.Time{due, due.Add(150 * time.Second)},
	})
	if creatorCalls != 1 || repo.rescheduled != 0 {
		t.Fatalf("exempt account should run at full speed without defer, calls=%d rescheduled=%d", creatorCalls, repo.rescheduled)
	}
	if gotGap := repo.lastClaimedPlanned[0].Sub(base); gotGap != 150*time.Second {
		t.Fatalf("exempt account should keep normal 150s spacing, got %v", gotGap)
	}
}

func TestWarmupNilProviderAndErrorFallback(t *testing.T) {
	base := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)

	// 1) nil provider keeps exact existing full-speed behavior.
	repoNil := &warmupTestRepo{}
	callsNil := 0
	mgrNil, err := New(repoNil, func(context.Context, int64) (domain.Alias, error) {
		callsNil++
		return domain.Alias{ID: 1, Address: "e@icloud.com"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	mgrNil.clock = func() time.Time { return base }
	lastRun := base.Add(-140 * time.Second)
	due := base
	mgrNil.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID:       50,
		Enabled:         true,
		NextRunAt:       &due,
		LastAttemptedAt: &lastRun,
		PlannedAt:       []time.Time{due, due.Add(140 * time.Second)},
	})
	if callsNil != 1 || repoNil.rescheduled != 0 || repoNil.lastClaimedPlanned[0].Sub(base) != 140*time.Second {
		t.Fatalf("nil provider should preserve standard cadence: calls=%d rescheduled=%d next=%v", callsNil, repoNil.rescheduled, repoNil.lastClaimedPlanned)
	}

	// 2) Provider error logs warning and safely falls back without blocking or panicking.
	repoErr := &warmupTestRepoWithCounter{warmupTestRepo: &warmupTestRepo{recentErr: errors.New("db down")}}
	callsErr := 0
	mgrErr, err := New(repoErr, func(context.Context, int64) (domain.Alias, error) {
		callsErr++
		return domain.Alias{ID: 2, Address: "f@icloud.com"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	mgrErr.clock = func() time.Time { return base }
	mgrErr.SetWarmupProvider(&stubWarmupProvider{err: errors.New("warmup lookup unavailable")})
	mgrErr.processDue(context.Background(), domain.AliasCreationSchedule{
		AccountID:       51,
		Enabled:         true,
		NextRunAt:       &due,
		LastAttemptedAt: &lastRun,
		PlannedAt:       []time.Time{due, due.Add(140 * time.Second)},
	})
	if callsErr != 1 || repoErr.failures != 0 || repoErr.throttles != 0 {
		t.Fatalf("provider error must safely fall back to standard cadence: calls=%d failures=%d throttles=%d", callsErr, repoErr.failures, repoErr.throttles)
	}
}
