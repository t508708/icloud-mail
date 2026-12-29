package autocreate

import (
	"context"
	"errors"
	"io"
	"log/slog"
	mathrand "math/rand/v2"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type budgetPrecheckTestRepo struct {
	*canaryPolicyTestRepo
	budgetReadyFn func(ctx context.Context, accountID int64, channels domain.CreationChannelAvailability, preferred string, webOnly bool, now time.Time) (time.Time, error)
	failures      int
	lastError     string
	budgetCalls   int
}

func newBudgetPrecheckTestRepo() *budgetPrecheckTestRepo {
	return &budgetPrecheckTestRepo{
		canaryPolicyTestRepo: newCanaryPolicyTestRepo(),
	}
}

func (r *budgetPrecheckTestRepo) NextAppleCreationBudgetReadyAt(
	ctx context.Context,
	accountID int64,
	channels domain.CreationChannelAvailability,
	preferredChannel string,
	webOnly bool,
	now time.Time,
) (time.Time, error) {
	r.mu.Lock()
	r.budgetCalls++
	fn := r.budgetReadyFn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, accountID, channels, preferredChannel, webOnly, now)
	}
	return time.Time{}, nil
}

func (r *budgetPrecheckTestRepo) RecordAliasCreationFailure(_ context.Context, accountID int64, _ time.Time, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures++
	r.lastError = reason
	if s, ok := r.schedules[accountID]; ok {
		s.LastError = reason
		r.schedules[accountID] = s
	}
	return nil
}

func TestGeneratePlanForPolicy_RespectsChannelMinGapAndHalfHourWindows(t *testing.T) {
	anchor := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	policies := []struct {
		name             string
		policy           domain.CreationCadencePolicy
		strictSoftBuffer bool
	}{
		{name: "mature_optimal_26_4", policy: domain.DefaultMatureCreationCadencePolicy(), strictSoftBuffer: true},
		{name: "canary_27_4_88s", policy: mustParsePolicySpec(t, "27+4@88s"), strictSoftBuffer: true},
		{name: "canary_27_4_fractional_default_gap", policy: mustParsePolicySpec(t, "27+4"), strictSoftBuffer: true},
		{name: "canary_27_4_tight_111s", policy: mustParsePolicySpec(t, "27+4@111s"), strictSoftBuffer: false},
		{name: "canary_25_4_paired_120s", policy: mustParsePolicySpec(t, "25+4@120s"), strictSoftBuffer: false},
		{name: "canary_25_4_paired_soft_115s", policy: mustParsePolicySpec(t, "25+4@115s"), strictSoftBuffer: true},
		{name: "conservative_23", policy: domain.DefaultCreationCadencePolicy(), strictSoftBuffer: true},
	}

	for _, tc := range policies {
		t.Run(tc.name, func(t *testing.T) {
			channels := scheduledSlotChannels(tc.policy)
			for seed := uint64(1); seed <= 40; seed++ {
				rng := mathrand.New(mathrand.NewPCG(seed, seed*17+3))
				planned, err := generatePlanForPolicy(anchor, rng, tc.policy)
				if err != nil {
					t.Fatalf("seed %d: generatePlanForPolicy failed: %v", seed, err)
				}
				if len(planned) != tc.policy.HourlyLimit() {
					t.Fatalf("seed %d: len(planned)=%d, want %d", seed, len(planned), tc.policy.HourlyLimit())
				}
				if gotSpan := planned[len(planned)-1].Sub(anchor); gotSpan != CycleDuration {
					t.Fatalf("seed %d: total span=%v, want %v", seed, gotSpan, CycleDuration)
				}

				gaps := make([]time.Duration, len(planned))
				prev := anchor
				for i, ts := range planned {
					gaps[i] = ts.Sub(prev)
					prev = ts
					minRequired := tc.policy.EffectiveMinInterval()
					if tc.strictSoftBuffer {
						minRequired += 2 * time.Second
					}
					if gaps[i] < minRequired {
						t.Fatalf("seed %d slot %d: gap=%v < %v", seed, i, gaps[i], minRequired)
					}
					if tc.policy.ChannelMinGap > 0 {
						prevSlot := (i - 1 + len(planned)) % len(planned)
						chanRequired := tc.policy.ChannelMinGap
						if tc.strictSoftBuffer {
							chanRequired += 4 * time.Second
						}
						if channels[i] == channels[prevSlot] && gaps[i] < chanRequired {
							t.Fatalf("seed %d slot %d (%s): same-channel gap=%v < %v",
								seed, i, channels[i], gaps[i], chanRequired)
						}
					}
				}

				if tc.policy.AccountHalfHour > 0 {
					span, ok := channelHalfHourMinSpan(gaps, channels, domain.AutoLoginChannelAppleAccount, tc.policy.AccountHalfHour)
					if !ok || span < 30*time.Minute {
						t.Fatalf("seed %d: apple_account half-hour span=%v (ok=%v) < 30m", seed, span, ok)
					}
				}
				if tc.policy.WebHalfHour > 0 {
					span, ok := channelHalfHourMinSpan(gaps, channels, domain.AutoLoginChannelICloudWeb, tc.policy.WebHalfHour)
					if !ok || span < 30*time.Minute {
						t.Fatalf("seed %d: icloud_web half-hour span=%v (ok=%v) < 30m", seed, span, ok)
					}
				}
			}
		})
	}
}

func TestProcessDue_BudgetPrecheckDefersWithoutClaimOrErrorPollution(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 10, 0, 0, time.UTC)
	repo := newBudgetPrecheckTestRepo()
	mature := domain.DefaultMatureCreationCadencePolicy()

	plan := make([]time.Time, mature.HourlyLimit())
	for i := range plan {
		plan[i] = now.Add(time.Duration(i) * 2 * time.Minute)
	}
	if err := repo.EnableAliasCreation(context.Background(), 77, plan, now); err != nil {
		t.Fatalf("EnableAliasCreation: %v", err)
	}

	readyAt := now.Add(12 * time.Second)
	var observedChannel string
	var observedWebOnly bool
	repo.budgetReadyFn = func(_ context.Context, _ int64, _ domain.CreationChannelAvailability, preferred string, webOnly bool, _ time.Time) (time.Time, error) {
		observedChannel = preferred
		observedWebOnly = webOnly
		return readyAt, nil
	}

	creatorCalls := 0
	m, err := New(
		repo,
		func(context.Context, int64) (domain.Alias, error) {
			creatorCalls++
			return domain.Alias{ID: 1, Address: "a@icloud.com"}, nil
		},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithChannelAvailability(func(context.Context, int64) (domain.CreationChannelAvailability, error) {
			return domain.CreationChannelAvailability{AppleAccount: true, ICloudWeb: true}, nil
		}),
		WithCreationPolicyResolver(func(context.Context, int64, time.Time) (domain.CreationCadencePolicy, error) {
			return mature, nil
		}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	m.clock = func() time.Time { return now }

	sched, err := repo.GetAliasCreationSchedule(context.Background(), 77)
	if err != nil {
		t.Fatalf("GetAliasCreationSchedule: %v", err)
	}
	m.processDue(context.Background(), sched)

	if creatorCalls != 0 {
		t.Fatalf("expected 0 creator calls when budget precheck defers, got %d", creatorCalls)
	}
	if repo.claims != 0 {
		t.Fatalf("expected 0 schedule claims when budget precheck defers, got %d", repo.claims)
	}
	if repo.failures != 0 || repo.lastError != "" {
		t.Fatalf("expected zero failure/lastError pollution, got failures=%d lastError=%q", repo.failures, repo.lastError)
	}
	if observedChannel != domain.AutoLoginChannelAppleAccount || observedWebOnly {
		t.Fatalf("unexpected precheck args: channel=%q webOnly=%v", observedChannel, observedWebOnly)
	}

	updated, err := repo.GetAliasCreationSchedule(context.Background(), 77)
	if err != nil {
		t.Fatalf("GetAliasCreationSchedule after defer: %v", err)
	}
	wantNext := readyAt.Add(time.Second)
	if updated.NextRunAt == nil || !updated.NextRunAt.UTC().Equal(wantNext) {
		t.Fatalf("deferred NextRunAt = %v, want %v", updated.NextRunAt, wantNext)
	}
	if len(updated.PlannedAt) != len(plan) {
		t.Fatalf("deferred plan length changed from %d to %d (would shift slot index)", len(plan), len(updated.PlannedAt))
	}

	// Once budget is ready (returns zero), the exact same slot proceeds normally.
	now = wantNext
	repo.budgetReadyFn = func(_ context.Context, _ int64, _ domain.CreationChannelAvailability, _ string, _ bool, _ time.Time) (time.Time, error) {
		return time.Time{}, nil
	}
	m.processDue(context.Background(), updated)
	if creatorCalls != 1 {
		t.Fatalf("expected creator to run once ready, got %d calls", creatorCalls)
	}
	if repo.claims != 1 {
		t.Fatalf("expected 1 schedule claim once ready, got %d", repo.claims)
	}
}

func TestProcessDue_BudgetPrecheckErrorAppliesBackoffWithoutCallingCreator(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 10, 0, 0, time.UTC)
	repo := newBudgetPrecheckTestRepo()
	plan := []time.Time{now, now.Add(2 * time.Minute)}
	if err := repo.EnableAliasCreation(context.Background(), 88, plan, now); err != nil {
		t.Fatalf("EnableAliasCreation: %v", err)
	}
	repo.budgetReadyFn = func(context.Context, int64, domain.CreationChannelAvailability, string, bool, time.Time) (time.Time, error) {
		return time.Time{}, errors.New("temporary db read failure")
	}

	creatorCalls := 0
	m, err := New(
		repo,
		func(context.Context, int64) (domain.Alias, error) {
			creatorCalls++
			return domain.Alias{ID: 1, Address: "a@icloud.com"}, nil
		},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithChannelAvailability(func(context.Context, int64) (domain.CreationChannelAvailability, error) {
			return domain.CreationChannelAvailability{AppleAccount: true, ICloudWeb: true}, nil
		}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	m.clock = func() time.Time { return now }

	sched, _ := repo.GetAliasCreationSchedule(context.Background(), 88)
	m.processDue(context.Background(), sched)

	if creatorCalls != 0 || repo.claims != 0 || repo.failures != 0 {
		t.Fatalf("expected no claim/creator/failure on precheck error, got creator=%d claims=%d failures=%d",
			creatorCalls, repo.claims, repo.failures)
	}
	if _, backoff := m.precheckBackoff[88]; !backoff {
		t.Fatalf("expected precheck backoff to be recorded on budget read error")
	}
}

func mustParsePolicySpec(t *testing.T, spec string) domain.CreationCadencePolicy {
	t.Helper()
	p, err := domain.ParseCreationPolicySpec(spec, true)
	if err != nil {
		t.Fatalf("ParseCreationPolicySpec(%q): %v", spec, err)
	}
	return p
}
