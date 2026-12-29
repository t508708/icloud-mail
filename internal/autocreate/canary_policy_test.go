package autocreate

import (
	"context"
	"database/sql"
	"errors"
	mathrand "math/rand/v2"
	"sort"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type canaryPolicyTestRepo struct {
	mu          sync.Mutex
	schedules   map[int64]domain.AliasCreationSchedule
	pacingFn    func(ctx context.Context, accountID int64, base time.Duration, now time.Time) (time.Duration, *time.Time, error)
	claims      int
	reschedules map[int64]int
	lastClaimed []time.Time
	lastResched []time.Time
}

func newCanaryPolicyTestRepo() *canaryPolicyTestRepo {
	return &canaryPolicyTestRepo{
		schedules:   make(map[int64]domain.AliasCreationSchedule),
		reschedules: make(map[int64]int),
	}
}

func (r *canaryPolicyTestRepo) GetAliasCreationSchedule(_ context.Context, accountID int64) (domain.AliasCreationSchedule, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.schedules[accountID]
	if !ok {
		return domain.AliasCreationSchedule{}, sql.ErrNoRows
	}
	return cloneSchedule(s), nil
}

func (r *canaryPolicyTestRepo) ListDueAliasCreationSchedules(context.Context, time.Time) ([]domain.AliasCreationSchedule, error) {
	return nil, nil
}

func (r *canaryPolicyTestRepo) ListAliasCreationSchedules(context.Context) ([]domain.AliasCreationSchedule, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]int64, 0, len(r.schedules))
	for id := range r.schedules {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]domain.AliasCreationSchedule, 0, len(ids))
	for _, id := range ids {
		out = append(out, cloneSchedule(r.schedules[id]))
	}
	return out, nil
}

func (r *canaryPolicyTestRepo) EnableAliasCreation(_ context.Context, accountID int64, planned []time.Time, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var next *time.Time
	if len(planned) > 0 {
		ts := planned[0].UTC()
		next = &ts
	}
	r.schedules[accountID] = domain.AliasCreationSchedule{
		AccountID: accountID,
		Enabled:   true,
		NextRunAt: next,
		PlannedAt: append([]time.Time(nil), planned...),
	}
	return nil
}

func (r *canaryPolicyTestRepo) DisableAliasCreation(_ context.Context, accountID int64, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.schedules[accountID]
	s.AccountID = accountID
	s.Enabled = false
	s.NextRunAt = nil
	s.PlannedAt = nil
	r.schedules[accountID] = s
	return nil
}

func (r *canaryPolicyTestRepo) StopAliasCreationIfFull(context.Context, int64, time.Time) (bool, error) {
	return false, nil
}

func (r *canaryPolicyTestRepo) RescheduleAliasCreation(_ context.Context, accountID int64, expectedNext time.Time, planned []time.Time, _ time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.schedules[accountID]
	if !ok || !s.Enabled || s.NextRunAt == nil || !s.NextRunAt.UTC().Equal(expectedNext.UTC()) {
		return false, nil
	}
	s.PlannedAt = append([]time.Time(nil), planned...)
	if len(planned) > 0 {
		ts := planned[0].UTC()
		s.NextRunAt = &ts
	} else {
		s.NextRunAt = nil
	}
	r.schedules[accountID] = s
	r.reschedules[accountID]++
	r.lastResched = append([]time.Time(nil), planned...)
	return true, nil
}

func (r *canaryPolicyTestRepo) ClaimAliasCreation(_ context.Context, accountID int64, expectedNext time.Time, planned []time.Time, attemptedAt time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.schedules[accountID]
	if !ok || !s.Enabled || s.NextRunAt == nil || !s.NextRunAt.UTC().Equal(expectedNext.UTC()) {
		return false, nil
	}
	ts := attemptedAt.UTC()
	s.LastAttemptedAt = &ts
	s.PlannedAt = append([]time.Time(nil), planned...)
	if len(planned) > 0 {
		next := planned[0].UTC()
		s.NextRunAt = &next
	} else {
		s.NextRunAt = nil
	}
	r.schedules[accountID] = s
	r.claims++
	r.lastClaimed = append([]time.Time(nil), planned...)
	return true, nil
}

func (r *canaryPolicyTestRepo) RecordAliasCreationSuccess(context.Context, int64, time.Time, string) error {
	return nil
}

func (r *canaryPolicyTestRepo) RecordAliasCreationFailure(context.Context, int64, time.Time, string) error {
	return nil
}

func (r *canaryPolicyTestRepo) AccountPacingInterval(ctx context.Context, accountID int64, base time.Duration, now time.Time) (time.Duration, *time.Time, error) {
	if r.pacingFn != nil {
		return r.pacingFn(ctx, accountID, base, now)
	}
	return base, nil, nil
}

func cloneSchedule(s domain.AliasCreationSchedule) domain.AliasCreationSchedule {
	out := s
	if s.NextRunAt != nil {
		ts := *s.NextRunAt
		out.NextRunAt = &ts
	}
	if s.LastAttemptedAt != nil {
		ts := *s.LastAttemptedAt
		out.LastAttemptedAt = &ts
	}
	out.PlannedAt = append([]time.Time(nil), s.PlannedAt...)
	return out
}

func TestCanaryGeneratePlan30And34Policies(t *testing.T) {
	specs, err := domain.ParseCreationCanarySpecs("81:26+4@90s,79:27+4@88s")
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs failed: %v", err)
	}
	anchor := time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)

	// Default policy must produce identical output to legacy generatePlan.
	for seed := uint64(1); seed <= 5; seed++ {
		want, err := generatePlan(anchor, seededRandom{rng: mathrand.New(mathrand.NewPCG(seed, seed*3+1))})
		if err != nil {
			t.Fatalf("generatePlan failed: %v", err)
		}
		got, err := generatePlanForPolicy(anchor, seededRandom{rng: mathrand.New(mathrand.NewPCG(seed, seed*3+1))}, domain.DefaultCreationCadencePolicy())
		if err != nil {
			t.Fatalf("generatePlanForPolicy(default) failed: %v", err)
		}
		if len(got) != len(want) {
			t.Fatalf("default plan length = %d, want %d", len(got), len(want))
		}
		for i := range want {
			if !got[i].Equal(want[i]) {
				t.Fatalf("seed %d slot %d mismatch: got %v, want %v", seed, i, got[i], want[i])
			}
		}
	}

	cases := []struct {
		name        string
		policy      domain.CreationCadencePolicy
		wantCount   int
		wantMinGap  time.Duration
		wantMaxGap  time.Duration
		wantAccount int
		wantWeb     int
		wantWebOnly int
	}{
		{
			name:        "30/h@90s (26+4)",
			policy:      specs[81],
			wantCount:   30,
			wantMinGap:  90 * time.Second,
			wantMaxGap:  180 * time.Second,
			wantAccount: 26,
			wantWeb:     4,
			wantWebOnly: 5,
		},
		{
			name:        "31/h@88s (27+4)",
			policy:      specs[79],
			wantCount:   31,
			wantMinGap:  88 * time.Second,
			wantMaxGap:  174 * time.Second,
			wantAccount: 27,
			wantWeb:     4,
			wantWebOnly: 5,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			globalMin := time.Hour
			globalMax := time.Duration(0)
			for seed := uint64(1); seed <= 20; seed++ {
				rng := seededRandom{rng: mathrand.New(mathrand.NewPCG(seed, seed*11+5))}
				planned, err := generatePlanForPolicy(anchor, rng, tc.policy)
				if err != nil {
					t.Fatalf("seed %d generatePlanForPolicy failed: %v", seed, err)
				}
				if len(planned) != tc.wantCount {
					t.Fatalf("len(planned) = %d, want %d", len(planned), tc.wantCount)
				}
				if !validPlanFor(planned, tc.wantMinGap) {
					t.Fatalf("seed %d plan failed validPlanFor(%v)", seed, tc.wantMinGap)
				}
				prev := anchor
				var total time.Duration
				for i, ts := range planned {
					gap := ts.Sub(prev)
					if gap < tc.wantMinGap {
						t.Fatalf("seed %d slot %d gap %v < %v", seed, i, gap, tc.wantMinGap)
					}
					if gap > tc.wantMaxGap {
						t.Fatalf("seed %d slot %d gap %v > %v", seed, i, gap, tc.wantMaxGap)
					}
					if gap < globalMin {
						globalMin = gap
					}
					if gap > globalMax {
						globalMax = gap
					}
					total += gap
					prev = ts
				}
				if total != CycleDuration {
					t.Fatalf("seed %d total duration = %v, want %v", seed, total, CycleDuration)
				}
			}
			if globalMax <= globalMin+10*time.Second {
				t.Fatalf("expected natural jitter spread, got %v..%v", globalMin, globalMax)
			}

			// Exact slot-to-channel distribution across a full cycle.
			acctSlots, webSlots, webOnlySlots := 0, 0, 0
			for slot := 0; slot < tc.wantCount; slot++ {
				ch := domain.ScheduledCreationChannel(domain.WithScheduledCreationSlotPolicy(context.Background(), slot, tc.policy))
				switch ch {
				case "apple_account":
					acctSlots++
				case "icloud_web":
					webSlots++
				default:
					t.Fatalf("unexpected channel %q at slot %d", ch, slot)
				}
				if domain.WebOnlyCreationSlotPolicy(slot, tc.policy) {
					webOnlySlots++
				}
			}
			if acctSlots != tc.wantAccount || webSlots != tc.wantWeb {
				t.Fatalf("slot distribution got %d account + %d web, want %d + %d", acctSlots, webSlots, tc.wantAccount, tc.wantWeb)
			}
			if webOnlySlots != tc.wantWebOnly {
				t.Fatalf("web-only slots got %d, want %d", webOnlySlots, tc.wantWebOnly)
			}
		})
	}
}

func TestCanaryProcessDueSlotRatioAndContextPolicy(t *testing.T) {
	specs, err := domain.ParseCreationCanarySpecs("79:27+4@88s")
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs failed: %v", err)
	}
	policy := specs[79]
	anchor := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	planned, err := generatePlanForPolicy(anchor, seededRandom{rng: mathrand.New(mathrand.NewPCG(7, 13))}, policy)
	if err != nil {
		t.Fatalf("generatePlanForPolicy failed: %v", err)
	}
	repo := newCanaryPolicyTestRepo()
	first := planned[0]
	repo.schedules[79] = domain.AliasCreationSchedule{
		AccountID: 79,
		Enabled:   true,
		NextRunAt: &first,
		PlannedAt: planned,
	}

	var now time.Time
	accountCalls, webCalls := 0, 0
	manager, err := New(repo, func(ctx context.Context, _ int64) (domain.Alias, error) {
		gotPolicy, ok := domain.EffectiveCreationPolicyFromContext(ctx)
		if !ok || gotPolicy != policy {
			t.Fatalf("creator ctx missing effective policy: ok=%v got=%+v", ok, gotPolicy)
		}
		switch domain.ScheduledCreationChannel(ctx) {
		case "apple_account":
			accountCalls++
		case "icloud_web":
			webCalls++
		default:
			t.Fatalf("unexpected channel %q", domain.ScheduledCreationChannel(ctx))
		}
		return domain.Alias{ID: 1, Address: "canary@icloud.com"}, nil
	}, nil, WithCreationPolicyResolver(func(_ context.Context, accountID int64, _ time.Time) (domain.CreationCadencePolicy, error) {
		if accountID == 79 {
			return policy, nil
		}
		return domain.DefaultCreationCadencePolicy(), nil
	}))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return now }

	for step := 0; step < 31; step++ {
		sched, err := repo.GetAliasCreationSchedule(context.Background(), 79)
		if err != nil {
			t.Fatalf("step %d GetAliasCreationSchedule failed: %v", step, err)
		}
		now = sched.NextRunAt.UTC()
		manager.processDue(context.Background(), sched)
	}
	if accountCalls != 27 || webCalls != 4 {
		t.Fatalf("31-slot cycle got %d apple_account + %d icloud_web, want 27 + 4", accountCalls, webCalls)
	}
	if repo.claims != 31 {
		t.Fatalf("expected 31 claims, got %d", repo.claims)
	}
}

func TestCanaryPacingRespects88sFloorWithoutClampingTo120s(t *testing.T) {
	specs, err := domain.ParseCreationCanarySpecs("79:27+4@88s")
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs failed: %v", err)
	}
	policy := specs[79]
	baseNow := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)

	repo := newCanaryPolicyTestRepo()
	// Normal 1.0x pacing returns base unchanged.
	repo.pacingFn = func(_ context.Context, _ int64, base time.Duration, _ time.Time) (time.Duration, *time.Time, error) {
		return base, nil, nil
	}
	creatorCalls := 0
	now := baseNow
	manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		creatorCalls++
		return domain.Alias{ID: 1, Address: "fast@icloud.com"}, nil
	}, nil, WithCreationPolicyResolver(func(_ context.Context, accountID int64, _ time.Time) (domain.CreationCadencePolicy, error) {
		if accountID == 79 {
			return policy, nil
		}
		return domain.DefaultCreationCadencePolicy(), nil
	}))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return now }

	gotInterval, _, err := manager.pacingInterval(context.Background(), 79, now)
	if err != nil {
		t.Fatalf("pacingInterval failed: %v", err)
	}
	if gotInterval != 88*time.Second {
		t.Fatalf("canary pacingInterval = %v, want 88s (must not clamp to 120s)", gotInterval)
	}
	gotBaseInterval, _, err := manager.pacingIntervalForBase(context.Background(), 79, 90*time.Second, now)
	if err != nil {
		t.Fatalf("pacingIntervalForBase failed: %v", err)
	}
	if gotBaseInterval != 90*time.Second {
		t.Fatalf("canary pacingIntervalForBase(90s) = %v, want 90s", gotBaseInterval)
	}
	// Non-canary account still enforces 120s floor.
	gotDefaultInterval, _, err := manager.pacingInterval(context.Background(), 100, now)
	if err != nil {
		t.Fatalf("default pacingInterval failed: %v", err)
	}
	if gotDefaultInterval != MinimumInterval {
		t.Fatalf("default pacingInterval = %v, want %v", gotDefaultInterval, MinimumInterval)
	}

	// Last attempt was 90s ago (>= 88s, < 120s): canary must execute without deferral!
	lastAttempt := now.Add(-90 * time.Second)
	nextSlot := now
	repo.schedules[79] = domain.AliasCreationSchedule{
		AccountID:       79,
		Enabled:         true,
		NextRunAt:       &nextSlot,
		LastAttemptedAt: &lastAttempt,
		PlannedAt:       []time.Time{nextSlot, nextSlot.Add(88 * time.Second), nextSlot.Add(180 * time.Second)},
	}
	manager.processDue(context.Background(), repo.schedules[79])
	if creatorCalls != 1 || repo.claims != 1 {
		t.Fatalf("canary slot at 90s gap should execute without 120s deferral, got creatorCalls=%d claims=%d reschedules=%d", creatorCalls, repo.claims, repo.reschedules[79])
	}
	// Remaining slot at +88s must NOT be pushed out to +120s.
	afterSched, _ := repo.GetAliasCreationSchedule(context.Background(), 79)
	if afterSched.NextRunAt == nil || afterSched.NextRunAt.Sub(now) != 88*time.Second {
		t.Fatalf("expected next slot at +88s, got %v", afterSched.NextRunAt)
	}

	// Last attempt was 80s ago (< 88s): must defer to LastAttemptedAt + 88s.
	now = baseNow.Add(10 * time.Minute)
	tooSoon := now.Add(-80 * time.Second)
	dueSoon := now
	repo.schedules[79] = domain.AliasCreationSchedule{
		AccountID:       79,
		Enabled:         true,
		NextRunAt:       &dueSoon,
		LastAttemptedAt: &tooSoon,
		PlannedAt:       []time.Time{dueSoon, dueSoon.Add(90 * time.Second)},
	}
	manager.processDue(context.Background(), repo.schedules[79])
	if creatorCalls != 1 {
		t.Fatalf("expected deferral when only 80s elapsed (< 88s), got creatorCalls=%d", creatorCalls)
	}
	deferredSched, _ := repo.GetAliasCreationSchedule(context.Background(), 79)
	wantEarliest := tooSoon.Add(88 * time.Second)
	if deferredSched.NextRunAt == nil || !deferredSched.NextRunAt.Equal(wantEarliest) {
		t.Fatalf("expected deferral to %v, got %v", wantEarliest, deferredSched.NextRunAt)
	}
}

func TestCanaryWithdrawalSmoothlyFallsBackTo23PerHour(t *testing.T) {
	specs, err := domain.ParseCreationCanarySpecs("79:27+4@88s")
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs failed: %v", err)
	}
	canaryPolicy := specs[79]
	anchor := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	canaryPlan, err := generatePlanForPolicy(anchor, seededRandom{rng: mathrand.New(mathrand.NewPCG(19, 29))}, canaryPolicy)
	if err != nil {
		t.Fatalf("generatePlanForPolicy failed: %v", err)
	}

	repo := newCanaryPolicyTestRepo()
	first := canaryPlan[0]
	repo.schedules[79] = domain.AliasCreationSchedule{
		AccountID: 79,
		Enabled:   true,
		NextRunAt: &first,
		PlannedAt: canaryPlan,
	}

	// Canary is withdrawn: resolver now returns default 23/h policy.
	canaryActive := false
	now := first
	manager, err := New(repo, func(ctx context.Context, _ int64) (domain.Alias, error) {
		p, ok := domain.EffectiveCreationPolicyFromContext(ctx)
		if !ok || !p.IsDefault() {
			t.Fatalf("expected default policy in ctx after withdrawal, got ok=%v policy=%+v", ok, p)
		}
		return domain.Alias{ID: 1, Address: "fallback@icloud.com"}, nil
	}, nil, WithCreationPolicyResolver(func(_ context.Context, _ int64, _ time.Time) (domain.CreationCadencePolicy, error) {
		if canaryActive {
			return canaryPolicy, nil
		}
		return domain.DefaultCreationCadencePolicy(), nil
	}))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return now }

	manager.processDue(context.Background(), repo.schedules[79])
	if repo.claims != 1 {
		t.Fatalf("expected claim to succeed, got %d", repo.claims)
	}
	afterSched, _ := repo.GetAliasCreationSchedule(context.Background(), 79)
	if len(afterSched.PlannedAt) != CreationsPerCycle {
		t.Fatalf("expected smooth rebuild to %d slots after canary withdrawal, got %d", CreationsPerCycle, len(afterSched.PlannedAt))
	}
	if !validPlanFor(afterSched.PlannedAt, MinimumInterval) {
		t.Fatalf("rebuilt 23/h plan violates %v minimum interval", MinimumInterval)
	}
	if afterSched.PlannedAt[0].Sub(now) < MinimumInterval {
		t.Fatalf("first rebuilt slot gap %v < %v", afterSched.PlannedAt[0].Sub(now), MinimumInterval)
	}

	// Fail-closed check: resolver error or invalid policy returns DefaultCreationCadencePolicy().
	manager.SetCreationPolicyResolver(func(context.Context, int64, time.Time) (domain.CreationCadencePolicy, error) {
		return domain.CreationCadencePolicy{}, errors.New("boom")
	})
	if got := manager.effectivePolicy(context.Background(), 79, now); !got.IsDefault() {
		t.Fatalf("resolver error must fail closed to default policy, got %+v", got)
	}
	manager.SetCreationPolicyResolver(func(context.Context, int64, time.Time) (domain.CreationCadencePolicy, error) {
		return domain.CreationCadencePolicy{AccountHourly: 99, WebHourly: 99, MinInterval: 10 * time.Second, Canary: true}, nil
	})
	if got := manager.effectivePolicy(context.Background(), 79, now); !got.IsDefault() {
		t.Fatalf("invalid policy must fail closed to default policy, got %+v", got)
	}
}

func TestCanaryRefreshCanarySchedulesBehavior(t *testing.T) {
	specs, err := domain.ParseCreationCanarySpecs("81:26+4@90s,79:27+4@88s")
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs failed: %v", err)
	}
	now := time.Date(2026, 12, 29, 5, 0, 0, 0, time.UTC)
	legacy23, err := generatePlan(now, seededRandom{rng: mathrand.New(mathrand.NewPCG(3, 5))})
	if err != nil {
		t.Fatalf("generatePlan failed: %v", err)
	}

	repo := newCanaryPolicyTestRepo()
	// Account 81: enabled legacy 23/h plan, last attempt 30s ago -> first slot must honor 90s min gap.
	next81 := now.Add(10 * time.Second)
	last81 := now.Add(-30 * time.Second)
	plan81 := append([]time.Time{next81}, legacy23[1:]...)
	repo.schedules[81] = domain.AliasCreationSchedule{
		AccountID:       81,
		Enabled:         true,
		NextRunAt:       &next81,
		LastAttemptedAt: &last81,
		PlannedAt:       plan81,
	}
	// Account 79: enabled legacy 23/h plan in a 30m cooldown -> cooldown start must be preserved.
	next79 := now.Add(30 * time.Minute)
	plan79, _ := generatePlan(next79, seededRandom{rng: mathrand.New(mathrand.NewPCG(9, 11))})
	plan79[0] = next79
	repo.schedules[79] = domain.AliasCreationSchedule{
		AccountID: 79,
		Enabled:   true,
		NextRunAt: &next79,
		PlannedAt: plan79,
	}
	// Account 88: disabled canary -> untouched.
	repo.schedules[88] = domain.AliasCreationSchedule{AccountID: 88, Enabled: false}
	// Account 99: non-whitelisted account -> untouched.
	next99 := legacy23[0]
	repo.schedules[99] = domain.AliasCreationSchedule{
		AccountID: 99,
		Enabled:   true,
		NextRunAt: &next99,
		PlannedAt: append([]time.Time(nil), legacy23...),
	}

	manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		return domain.Alias{ID: 1, Address: "ok@icloud.com"}, nil
	}, nil, WithCreationPolicyResolver(func(_ context.Context, accountID int64, _ time.Time) (domain.CreationCadencePolicy, error) {
		if p, ok := specs[accountID]; ok {
			return p, nil
		}
		return domain.DefaultCreationCadencePolicy(), nil
	}))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return now }

	if ScheduleCadenceVersion != "23-per-hour-steady-v6" {
		t.Fatalf("ScheduleCadenceVersion changed unexpectedly to %q", ScheduleCadenceVersion)
	}

	// Include duplicate ID and missing ID 999 to verify deduplication & sql.ErrNoRows tolerance.
	if err := manager.RefreshCanarySchedules(context.Background(), []int64{81, 79, 81, 88, 999}); err != nil {
		t.Fatalf("RefreshCanarySchedules failed: %v", err)
	}

	// Verify account 81 refreshed to 30 slots and first slot >= last81 + 90s.
	s81, _ := repo.GetAliasCreationSchedule(context.Background(), 81)
	if len(s81.PlannedAt) != 30 || !validPlanFor(s81.PlannedAt, 90*time.Second) {
		t.Fatalf("account 81 not refreshed to 30@90s: len=%d", len(s81.PlannedAt))
	}
	if wantFirst81 := last81.Add(90 * time.Second); !s81.PlannedAt[0].Equal(wantFirst81) {
		t.Fatalf("account 81 first slot = %v, want %v (respecting LastAttemptedAt+90s)", s81.PlannedAt[0], wantFirst81)
	}

	// Verify account 79 refreshed to 31 slots while preserving 30m cooldown start.
	s79, _ := repo.GetAliasCreationSchedule(context.Background(), 79)
	if len(s79.PlannedAt) != 31 || !validPlanFor(s79.PlannedAt, 88*time.Second) {
		t.Fatalf("account 79 not refreshed to 31@88s: len=%d", len(s79.PlannedAt))
	}
	if !s79.PlannedAt[0].Equal(next79) {
		t.Fatalf("account 79 cooldown start altered: got %v, want %v", s79.PlannedAt[0], next79)
	}

	// Verify disabled account 88 and non-whitelisted account 99 untouched.
	if repo.reschedules[88] != 0 || repo.reschedules[99] != 0 {
		t.Fatalf("unexpected reschedules on disabled/non-whitelisted accounts: 88=%d 99=%d", repo.reschedules[88], repo.reschedules[99])
	}
	s99, _ := repo.GetAliasCreationSchedule(context.Background(), 99)
	if len(s99.PlannedAt) != CreationsPerCycle {
		t.Fatalf("non-whitelisted account 99 plan altered: len=%d", len(s99.PlannedAt))
	}

	// Second call must be idempotent (no redundant reschedules).
	if err := manager.RefreshCanarySchedules(context.Background(), []int64{81, 79}); err != nil {
		t.Fatalf("second RefreshCanarySchedules failed: %v", err)
	}
	if repo.reschedules[81] != 1 || repo.reschedules[79] != 1 {
		t.Fatalf("RefreshCanarySchedules not idempotent: reschedules 81=%d 79=%d", repo.reschedules[81], repo.reschedules[79])
	}
}

func TestCanaryWarmupGapForStatusForPolicy(t *testing.T) {
	specs, err := domain.ParseCreationCanarySpecs("79:27+4@88s")
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs failed: %v", err)
	}
	policy := specs[79]

	// Active warmup below policy limit (e.g. 10/h) slows down normally.
	limit, gap, active := warmupGapForStatusForPolicy(domain.AccountWarmupStatus{HourlyLimit: 10}, policy)
	if !active || limit != 10 || gap != 6*time.Minute {
		t.Fatalf("warmup(10/h) got (%d, %v, %v), want (10, 6m, true)", limit, gap, active)
	}
	// Exempt account disables warmup immediately.
	if _, _, active := warmupGapForStatusForPolicy(domain.AccountWarmupStatus{Exempt: true, HourlyLimit: 10}, policy); active {
		t.Fatal("exempt warmup status must not be active")
	}
}

type localBudgetWaitTestErr struct{}

func (e localBudgetWaitTestErr) Error() string { return "APPLE_CREATION_BUDGET_WAIT" }

func (e localBudgetWaitTestErr) DiagnosticCode() string { return "APPLE_CREATION_BUDGET_WAIT" }

type remoteSideEffectBudgetWaitTestErr struct {
	localBudgetWaitTestErr
}

func (e remoteSideEffectBudgetWaitTestErr) RemoteSideEffectPossible() bool { return true }

type explicitRemoteSideEffectMarkerErr struct {
	possible bool
}

func (e explicitRemoteSideEffectMarkerErr) Error() string { return "remote side effect marker" }

func (e explicitRemoteSideEffectMarkerErr) RemoteSideEffectPossible() bool { return e.possible }

func TestHasRemoteSideEffectPossibleForLocalBudgetWait(t *testing.T) {
	now := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	repo := newCanaryPolicyTestRepo()
	manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
		return domain.Alias{}, nil
	}, nil)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	manager.clock = func() time.Time { return now }

	pureBudgetErr := localBudgetWaitTestErr{}
	if !isLocalCreationBudgetWaitError(pureBudgetErr) {
		t.Fatal("expected pure APPLE_CREATION_BUDGET_WAIT to match isLocalCreationBudgetWaitError")
	}

	// 1. Pure local budget wait at reserving without prior forwarding mutation -> false.
	flow := manager.newAliasCreationFlow(now)
	manager.logAliasCreationProgress(context.Background(), 96, &flow, domain.AliasCreationProgressUpdate{
		Phase:   domain.AliasCreationPhaseReserving,
		Percent: 60,
	})
	if flow.hasRemoteSideEffectPossibleForError(domain.AliasCreationPhaseReserving, pureBudgetErr) {
		t.Fatal("expected reserving + pure local APPLE_CREATION_BUDGET_WAIT to report remote_side_effect_possible=false")
	}

	// 2. Same pure local budget wait, but after initializing forwarding -> preserves true.
	flowWithForwarding := manager.newAliasCreationFlow(now)
	manager.logAliasCreationProgress(context.Background(), 96, &flowWithForwarding, domain.AliasCreationProgressUpdate{
		Phase:   domain.AliasCreationPhaseInitializingForwarding,
		Percent: 40,
	})
	manager.logAliasCreationProgress(context.Background(), 96, &flowWithForwarding, domain.AliasCreationProgressUpdate{
		Phase:   domain.AliasCreationPhaseReserving,
		Percent: 60,
	})
	if !flowWithForwarding.hasRemoteSideEffectPossibleForError(domain.AliasCreationPhaseReserving, pureBudgetErr) {
		t.Fatal("expected recorded forwarding mutation to keep remote_side_effect_possible=true")
	}

	// 3. Explicit RemoteSideEffectPossible()=true on the error must NOT be suppressed.
	explicitErr := remoteSideEffectBudgetWaitTestErr{}
	if isLocalCreationBudgetWaitError(explicitErr) {
		t.Fatal("error with RemoteSideEffectPossible()=true must not match isLocalCreationBudgetWaitError")
	}
	if !flow.hasRemoteSideEffectPossibleForError(domain.AliasCreationPhaseReserving, explicitErr) {
		t.Fatal("expected error with explicit RemoteSideEffectPossible()=true to report true")
	}
	joinedExplicitErr := errors.Join(pureBudgetErr, explicitRemoteSideEffectMarkerErr{possible: false}, explicitRemoteSideEffectMarkerErr{possible: true})
	if isLocalCreationBudgetWaitError(joinedExplicitErr) {
		t.Fatal("joined error carrying RemoteSideEffectPossible()=true must not match isLocalCreationBudgetWaitError")
	}
	if !flow.hasRemoteSideEffectPossibleForError(domain.AliasCreationPhaseReserving, joinedExplicitErr) {
		t.Fatal("expected joined error carrying RemoteSideEffectPossible()=true to report true")
	}

	// 4. Generic transport/unknown error at reserving remains conservatively true.
	if !flow.hasRemoteSideEffectPossibleForError(domain.AliasCreationPhaseReserving, errors.New("connection reset")) {
		t.Fatal("expected generic reserving error to remain conservatively true")
	}
}

// Hide ListAliasCreationSchedules on this wrapper so RefreshEffectiveSchedules exercises the
// production ListEnabledAccounts + ListAliasCreationSchedulesByAccountIDs path.
type productionPathRefreshRepo struct {
	mu          sync.Mutex
	base        *canaryPolicyTestRepo
	accounts    []domain.Account
	batchLookup int
}

func (r *productionPathRefreshRepo) GetAliasCreationSchedule(ctx context.Context, id int64) (domain.AliasCreationSchedule, error) {
	return r.base.GetAliasCreationSchedule(ctx, id)
}

func (r *productionPathRefreshRepo) ListDueAliasCreationSchedules(ctx context.Context, dueAt time.Time) ([]domain.AliasCreationSchedule, error) {
	return r.base.ListDueAliasCreationSchedules(ctx, dueAt)
}

func (r *productionPathRefreshRepo) EnableAliasCreation(ctx context.Context, id int64, planned []time.Time, now time.Time) error {
	return r.base.EnableAliasCreation(ctx, id, planned, now)
}

func (r *productionPathRefreshRepo) DisableAliasCreation(ctx context.Context, id int64, now time.Time) error {
	return r.base.DisableAliasCreation(ctx, id, now)
}

func (r *productionPathRefreshRepo) StopAliasCreationIfFull(ctx context.Context, id int64, now time.Time) (bool, error) {
	return r.base.StopAliasCreationIfFull(ctx, id, now)
}

func (r *productionPathRefreshRepo) RescheduleAliasCreation(ctx context.Context, id int64, expected time.Time, planned []time.Time, now time.Time) (bool, error) {
	return r.base.RescheduleAliasCreation(ctx, id, expected, planned, now)
}

func (r *productionPathRefreshRepo) ClaimAliasCreation(ctx context.Context, id int64, expected time.Time, planned []time.Time, attemptedAt time.Time) (bool, error) {
	return r.base.ClaimAliasCreation(ctx, id, expected, planned, attemptedAt)
}

func (r *productionPathRefreshRepo) RecordAliasCreationSuccess(ctx context.Context, id int64, attemptedAt time.Time, address string) error {
	return r.base.RecordAliasCreationSuccess(ctx, id, attemptedAt, address)
}

func (r *productionPathRefreshRepo) RecordAliasCreationFailure(ctx context.Context, id int64, attemptedAt time.Time, msg string) error {
	return r.base.RecordAliasCreationFailure(ctx, id, attemptedAt, msg)
}

func (r *productionPathRefreshRepo) AccountPacingInterval(ctx context.Context, id int64, base time.Duration, now time.Time) (time.Duration, *time.Time, error) {
	return r.base.AccountPacingInterval(ctx, id, base, now)
}

func (r *productionPathRefreshRepo) ListEnabledAccounts(context.Context) ([]domain.Account, error) {
	return append([]domain.Account(nil), r.accounts...), nil
}

func (r *productionPathRefreshRepo) ListAliasCreationSchedulesByAccountIDs(_ context.Context, ids []int64) (map[int64]domain.AliasCreationSchedule, error) {
	r.mu.Lock()
	r.batchLookup++
	r.mu.Unlock()
	r.base.mu.Lock()
	defer r.base.mu.Unlock()
	out := make(map[int64]domain.AliasCreationSchedule, len(ids))
	for _, id := range ids {
		if s, ok := r.base.schedules[id]; ok {
			out[id] = cloneSchedule(s)
		}
	}
	return out, nil
}

func TestRefreshEffectiveSchedulesAlignsMatureAndPreservesCooldown(t *testing.T) {
	specs, err := domain.ParseCreationCanarySpecs("101:26+4@90s")
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs failed: %v", err)
	}
	maturePolicy := specs[101]
	maturePolicy.Canary = false // Represents mature_optimal (non-canary 30/h@90s).

	now := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	legacy23, err := generatePlan(now, seededRandom{rng: mathrand.New(mathrand.NewPCG(5, 7))})
	if err != nil {
		t.Fatalf("generatePlan failed: %v", err)
	}
	mature30, err := generatePlanForPolicy(now, seededRandom{rng: mathrand.New(mathrand.NewPCG(11, 13))}, maturePolicy)
	if err != nil {
		t.Fatalf("generatePlanForPolicy failed: %v", err)
	}

	setupRepo := func() (*canaryPolicyTestRepo, time.Time, time.Time, time.Time, time.Time, time.Time, time.Time) {
		repo := newCanaryPolicyTestRepo()

		// 101: healthy mature account on old 23-slot plan, last attempt 30s ago, next in 20s
		// -> aligns to 30 slots with first >= last_attempted_at + 90s.
		next101 := now.Add(20 * time.Second)
		last101 := now.Add(-30 * time.Second)
		plan101 := append([]time.Time{next101}, legacy23[1:]...)
		repo.schedules[101] = domain.AliasCreationSchedule{
			AccountID:       101,
			Enabled:         true,
			NextRunAt:       &next101,
			LastAttemptedAt: &last101,
			PlannedAt:       plan101,
		}

		// 102: healthy mature account on old 23-slot plan whose next_run_at is already +3m
		// -> aligns to 30 slots without pulling next_run_at earlier.
		next102 := now.Add(3 * time.Minute)
		last102 := now.Add(-2 * time.Minute)
		plan102 := append([]time.Time{next102}, legacy23[1:]...)
		repo.schedules[102] = domain.AliasCreationSchedule{
			AccountID:       102,
			Enabled:         true,
			NextRunAt:       &next102,
			LastAttemptedAt: &last102,
			PlannedAt:       plan102,
		}

		// 103: active rate-limit cooldown via LastError -> untouched.
		next103 := now.Add(45 * time.Minute)
		plan103 := append([]time.Time{next103}, legacy23[1:]...)
		repo.schedules[103] = domain.AliasCreationSchedule{
			AccountID: 103,
			Enabled:   true,
			NextRunAt: &next103,
			LastError: aliasCreationErrorReason("APPLE_RATE_LIMITED"),
			PlannedAt: plan103,
		}

		// 104: active pacing CooldownUntil -> untouched.
		next104 := now.Add(50 * time.Minute)
		plan104 := append([]time.Time{next104}, legacy23[1:]...)
		repo.schedules[104] = domain.AliasCreationSchedule{
			AccountID: 104,
			Enabled:   true,
			NextRunAt: &next104,
			PlannedAt: plan104,
		}
		cooldown104 := now.Add(50 * time.Minute)
		repo.pacingFn = func(_ context.Context, accountID int64, base time.Duration, _ time.Time) (time.Duration, *time.Time, error) {
			if accountID == 104 {
				return base, &cooldown104, nil
			}
			return base, nil, nil
		}

		// 105: switching back from 30-slot plan to conservative 23/h -> aligns to 23 slots @ 120s
		// while preserving last_attempted_at + 120s.
		next105 := now.Add(40 * time.Second)
		last105 := now.Add(-30 * time.Second)
		plan105 := append([]time.Time{next105}, mature30[1:]...)
		repo.schedules[105] = domain.AliasCreationSchedule{
			AccountID:       105,
			Enabled:         true,
			NextRunAt:       &next105,
			LastAttemptedAt: &last105,
			PlannedAt:       plan105,
		}

		// 106: disabled schedule -> untouched.
		repo.schedules[106] = domain.AliasCreationSchedule{AccountID: 106, Enabled: false}

		return repo, last101, next102, next103, next104, last105, next105
	}

	resolver := func(_ context.Context, accountID int64, _ time.Time) (domain.CreationCadencePolicy, error) {
		switch accountID {
		case 101, 102, 103, 104:
			return maturePolicy, nil
		default:
			return domain.DefaultCreationCadencePolicy(), nil
		}
	}

	verify := func(t *testing.T, repo *canaryPolicyTestRepo, manager *Manager, last101, next102, next103, next104, last105 time.Time) {
		t.Helper()
		if err := manager.RefreshEffectiveSchedules(context.Background()); err != nil {
			t.Fatalf("RefreshEffectiveSchedules failed: %v", err)
		}

		// 101 aligned to 30 slots and honored last_attempted_at + 90s.
		s101, _ := repo.GetAliasCreationSchedule(context.Background(), 101)
		if len(s101.PlannedAt) != 30 || !validPlanFor(s101.PlannedAt, 90*time.Second) {
			t.Fatalf("account 101 not aligned to 30@90s: len=%d", len(s101.PlannedAt))
		}
		if want101 := last101.Add(90 * time.Second); !s101.PlannedAt[0].Equal(want101) {
			t.Fatalf("account 101 first slot = %v, want %v", s101.PlannedAt[0], want101)
		}

		// 102 aligned to 30 slots without pulling next_run_at earlier.
		s102, _ := repo.GetAliasCreationSchedule(context.Background(), 102)
		if len(s102.PlannedAt) != 30 || !validPlanFor(s102.PlannedAt, 90*time.Second) {
			t.Fatalf("account 102 not aligned to 30@90s: len=%d", len(s102.PlannedAt))
		}
		if !s102.PlannedAt[0].Equal(next102) {
			t.Fatalf("account 102 next_run_at pulled/changed: got %v, want %v", s102.PlannedAt[0], next102)
		}

		// 103 (rate-limit LastError) untouched.
		if repo.reschedules[103] != 0 {
			t.Fatalf("account 103 in rate-limit cooldown was rescheduled %d times", repo.reschedules[103])
		}
		s103, _ := repo.GetAliasCreationSchedule(context.Background(), 103)
		if len(s103.PlannedAt) != CreationsPerCycle || s103.NextRunAt == nil || !s103.NextRunAt.Equal(next103) {
			t.Fatalf("account 103 cooldown schedule altered: len=%d next=%v", len(s103.PlannedAt), s103.NextRunAt)
		}

		// 104 (pacing CooldownUntil) untouched.
		if repo.reschedules[104] != 0 {
			t.Fatalf("account 104 in pacing cooldown was rescheduled %d times", repo.reschedules[104])
		}
		s104, _ := repo.GetAliasCreationSchedule(context.Background(), 104)
		if len(s104.PlannedAt) != CreationsPerCycle || s104.NextRunAt == nil || !s104.NextRunAt.Equal(next104) {
			t.Fatalf("account 104 pacing cooldown schedule altered: len=%d next=%v", len(s104.PlannedAt), s104.NextRunAt)
		}

		// 105 bidirectionally aligned back to conservative 23@120s.
		s105, _ := repo.GetAliasCreationSchedule(context.Background(), 105)
		if len(s105.PlannedAt) != CreationsPerCycle || !validPlanFor(s105.PlannedAt, MinimumInterval) {
			t.Fatalf("account 105 not aligned back to 23@120s: len=%d", len(s105.PlannedAt))
		}
		if want105 := last105.Add(MinimumInterval); !s105.PlannedAt[0].Equal(want105) {
			t.Fatalf("account 105 first slot = %v, want %v", s105.PlannedAt[0], want105)
		}

		// 106 disabled untouched.
		if repo.reschedules[106] != 0 {
			t.Fatalf("disabled account 106 rescheduled %d times", repo.reschedules[106])
		}

		// Second call is strictly idempotent.
		if err := manager.RefreshEffectiveSchedules(context.Background()); err != nil {
			t.Fatalf("second RefreshEffectiveSchedules failed: %v", err)
		}
		if repo.reschedules[101] != 1 || repo.reschedules[102] != 1 || repo.reschedules[105] != 1 {
			t.Fatalf("RefreshEffectiveSchedules not idempotent: 101=%d 102=%d 105=%d",
				repo.reschedules[101], repo.reschedules[102], repo.reschedules[105])
		}
	}

	t.Run("ListAliasCreationSchedules", func(t *testing.T) {
		repo, last101, next102, next103, next104, last105, _ := setupRepo()
		manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
			return domain.Alias{ID: 1, Address: "ok@icloud.com"}, nil
		}, nil, WithCreationPolicyResolver(resolver))
		if err != nil {
			t.Fatalf("New failed: %v", err)
		}
		manager.clock = func() time.Time { return now }
		verify(t, repo, manager, last101, next102, next103, next104, last105)
	})

	t.Run("ListEnabledAccountsAndBatchSchedules", func(t *testing.T) {
		base, last101, next102, next103, next104, last105, _ := setupRepo()
		prodRepo := &productionPathRefreshRepo{
			base: base,
			accounts: []domain.Account{
				{ID: 101, Enabled: true},
				{ID: 102, Enabled: true},
				{ID: 103, Enabled: true},
				{ID: 104, Enabled: true},
				{ID: 105, Enabled: true},
				{ID: 106, Enabled: true},
			},
		}
		manager, err := New(prodRepo, func(context.Context, int64) (domain.Alias, error) {
			return domain.Alias{ID: 1, Address: "ok@icloud.com"}, nil
		}, nil, WithCreationPolicyResolver(resolver))
		if err != nil {
			t.Fatalf("New failed: %v", err)
		}
		manager.clock = func() time.Time { return now }
		verify(t, base, manager, last101, next102, next103, next104, last105)
		if prodRepo.batchLookup != 2 {
			t.Fatalf("expected 2 batch schedule lookups across 2 refresh calls, got %d", prodRepo.batchLookup)
		}
	})

	t.Run("InProgressSamePolicyCycleNotResetOnRestart", func(t *testing.T) {
		repo := newCanaryPolicyTestRepo()
		full30, err := generatePlanForPolicy(now, seededRandom{rng: mathrand.New(mathrand.NewPCG(41, 43))}, maturePolicy)
		if err != nil {
			t.Fatalf("generatePlanForPolicy: %v", err)
		}
		// Simulate restart midway through an active 30/h hour (12 slots already consumed, 18 remaining).
		remaining := append([]time.Time(nil), full30[12:]...)
		nextRun := remaining[0]
		lastAttempt := full30[11]
		repo.schedules[201] = domain.AliasCreationSchedule{
			AccountID:       201,
			Enabled:         true,
			NextRunAt:       &nextRun,
			LastAttemptedAt: &lastAttempt,
			PlannedAt:       remaining,
		}
		manager, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
			return domain.Alias{ID: 1, Address: "ok@icloud.com"}, nil
		}, nil, WithCreationPolicyResolver(func(_ context.Context, _ int64, _ time.Time) (domain.CreationCadencePolicy, error) {
			return maturePolicy, nil
		}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		manager.clock = func() time.Time { return nextRun.Add(-30 * time.Second) }
		if err := manager.RefreshEffectiveSchedules(context.Background()); err != nil {
			t.Fatalf("RefreshEffectiveSchedules: %v", err)
		}
		if repo.reschedules[201] != 0 {
			t.Fatalf("in-progress 30/h schedule should NOT be reset on restart, got %d reschedules", repo.reschedules[201])
		}
	})
}
