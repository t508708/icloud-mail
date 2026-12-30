package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestResolveEffectiveCreationPolicyThreeTierPriorityAndMaturity(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	fakeDB := newCanaryFakeDB(now)
	fakeDB.setAccount(10, true, now.Add(-100*time.Hour)) // mature healthy
	fakeDB.setAccount(11, true, now.Add(-24*time.Hour))  // young <72h
	fakeDB.setAccount(12, true, now.Add(-100*time.Hour)) // canary override

	s := fakeDB.newStore()
	defer s.Close()

	// Tier 0: neither mature default nor canary configured -> zero DB queries, conservative 23/h.
	fakeDB.resetQueryCount()
	p, err := s.ResolveEffectiveCreationPolicy(context.Background(), 10, now)
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy (unconfigured): %v", err)
	}
	if !p.IsDefault() || p.ProfileName() != "conservative" || fakeDB.getQueryCount() != 0 {
		t.Fatalf("expected conservative zero-DB fallback, got policy=%+v queries=%d", p, fakeDB.getQueryCount())
	}

	// Tier 1: mature optimal default applies to mature healthy accounts, while <72h young accounts stay conservative.
	mature := domain.DefaultMatureCreationCadencePolicy()
	canary, err := domain.ParseCreationPolicySpec("27+4@88s", true)
	if err != nil {
		t.Fatalf("ParseCreationPolicySpec: %v", err)
	}
	s.SetDefaultMatureCreationPolicy(&mature)
	s.SetCreationCanaryPolicies(map[int64]domain.CreationCadencePolicy{12: canary})

	p10, err := s.ResolveEffectiveCreationPolicy(context.Background(), 10, now)
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy(#10): %v", err)
	}
	if p10.HourlyLimit() != 30 || p10.EffectiveDailyLimit() != 720 || p10.ProfileName() != "mature_optimal" {
		t.Fatalf("#10 expected mature_optimal 30/h (720/d), got %+v", p10)
	}

	p11, err := s.ResolveEffectiveCreationPolicy(context.Background(), 11, now)
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy(#11): %v", err)
	}
	if !p11.IsDefault() || p11.ProfileName() != "conservative" {
		t.Fatalf("#11 (<72h) must stay conservative 23/h, got %+v", p11)
	}

	// Tier 2: explicit per-account canary overrides mature default.
	p12, err := s.ResolveEffectiveCreationPolicy(context.Background(), 12, now)
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy(#12): %v", err)
	}
	if p12.HourlyLimit() != 31 || p12.EffectiveDailyLimit() != 744 || p12.ProfileName() != "canary" {
		t.Fatalf("#12 expected canary 31/h (744/d), got %+v", p12)
	}
}

func TestGate5CooldownDistinguishesRealThrottleFromObserveOnly(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	fakeDB := newCanaryFakeDB(now)
	fakeDB.setAccount(20, true, now.Add(-120*time.Hour))
	fakeDB.setAccount(21, true, now.Add(-120*time.Hour))

	// Account #20: real throttle 24h01m ago whose 1h cooldown expired 23h01m ago -> must recover at 24h, not 25h.
	fakeDB.channelCooldown[fakeChannelKey{accountID: 20, channel: domain.AutoLoginChannelAppleAccount}] = &fakeCooldownRow{
		untilAt:         timestamp(now.Add(-23*time.Hour - time.Minute)),
		throttleCount:   1,
		lastThrottledAt: timestamp(now.Add(-24*time.Hour - time.Minute)),
	}
	// Account #21: observe-only cooldown (last_throttled_at=0) whose until_at expired 23h ago -> stays protected for 24h.
	fakeDB.channelCooldown[fakeChannelKey{accountID: 21, channel: domain.AutoLoginChannelAppleAccount}] = &fakeCooldownRow{
		untilAt:         timestamp(now.Add(-23 * time.Hour)),
		throttleCount:   0,
		lastThrottledAt: 0,
	}

	s := fakeDB.newStore()
	defer s.Close()
	mature := domain.DefaultMatureCreationCadencePolicy()
	s.SetDefaultMatureCreationPolicy(&mature)

	p20, err := s.ResolveEffectiveCreationPolicy(context.Background(), 20, now)
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy(#20): %v", err)
	}
	if p20.HourlyLimit() != 30 {
		t.Fatalf("#20 real throttle >24h ago must recover to 30/h (not 25h), got %+v", p20)
	}

	p21, err := s.ResolveEffectiveCreationPolicy(context.Background(), 21, now)
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy(#21): %v", err)
	}
	if !p21.IsDefault() {
		t.Fatalf("#21 observe-only cooldown expired 23h ago must remain conservative for 24h, got %+v", p21)
	}

	// Still blocked if a real throttle happened 23h59m ago, or if cooldown until_at is still in the future.
	fakeDB.channelCooldown[fakeChannelKey{accountID: 20, channel: domain.AutoLoginChannelAppleAccount}].lastThrottledAt =
		timestamp(now.Add(-23*time.Hour - 59*time.Minute))
	p20Blocked, err := s.ResolveEffectiveCreationPolicy(context.Background(), 20, now)
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy(#20 blocked): %v", err)
	}
	if !p20Blocked.IsDefault() {
		t.Fatalf("#20 real throttle <24h ago must stay conservative, got %+v", p20Blocked)
	}

	// Regression for [P1]: old auto-throttle (>24h ago) followed by a recent manual
	// RecordObservedAppleChannelCooldown whose 1h cooldown already expired MUST still
	// hold conservative 23/h for 24h from last_observed_at.
	fakeDB.setAccount(22, true, now.Add(-120*time.Hour))
	fakeDB.channelCooldown[fakeChannelKey{accountID: 22, channel: domain.AutoLoginChannelAppleAccount}] = &fakeCooldownRow{
		untilAt:         timestamp(now.Add(-29 * time.Hour)),
		throttleCount:   1,
		lastThrottledAt: timestamp(now.Add(-30 * time.Hour)),
	}
	fakeDB.setNow(now.Add(-2 * time.Hour))
	if err := s.RecordObservedAppleChannelCooldown(context.Background(), 22, domain.AutoLoginChannelAppleAccount, now.Add(-time.Hour)); err != nil {
		t.Fatalf("RecordObservedAppleChannelCooldown(#22): %v", err)
	}
	fakeDB.setNow(now)
	p22Blocked, err := s.ResolveEffectiveCreationPolicy(context.Background(), 22, now)
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy(#22): %v", err)
	}
	if !p22Blocked.IsDefault() {
		t.Fatalf("#22 recent manual observe cooldown after stale auto-throttle must hold conservative 23/h, got %+v", p22Blocked)
	}
	// Once 24h01m elapses after last_observed_at, #22 recovers smoothly.
	p22Recovered, err := s.ResolveEffectiveCreationPolicy(context.Background(), 22, now.Add(22*time.Hour+time.Minute))
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy(#22 recovered): %v", err)
	}
	if p22Recovered.HourlyLimit() != 30 {
		t.Fatalf("#22 must recover to 30/h once >24h past last_observed_at, got %+v", p22Recovered)
	}
}

func TestEnrichAccountPacingBatchConstantQueriesNoNPlusOne(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var queryCount int

	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			queryCount++
			switch {
			case strings.Contains(q, "FROM accounts a LEFT JOIN account_warmup_exemptions"):
				return &stubRows{
					cols: []string{"id", "enabled", "created_at", "exempt"},
					data: [][]driver.Value{
						{int64(1), true, timestamp(now.Add(-120 * time.Hour)), false}, // mature standard -> 30/h (120s)
						{int64(2), true, timestamp(now.Add(-24 * time.Hour)), false},  // young <72h not exempt -> conservative 23/h (157s)
						{int64(3), true, timestamp(now.Add(-120 * time.Hour)), false}, // mature single-throttle -> waived 1.0x (157s)
						{int64(4), true, timestamp(now.Add(-120 * time.Hour)), false}, // mature but recent cooldown -> conservative 23/h (157s)
						{int64(5), true, timestamp(now.Add(-24 * time.Hour)), true},   // young <72h warmup-exempt -> 30/h (120s)
					},
				}, nil
			case strings.Contains(q, "FROM account_risk_states WHERE account_id = ANY"):
				return &stubRows{
					cols: []string{"account_id", "state", "frozen_until", "auto_disabled"},
					data: [][]driver.Value{
						{int64(1), "healthy", nil, false},
						{int64(3), "healthy", nil, false},
						{int64(4), "healthy", nil, false},
						{int64(5), "healthy", nil, false},
					},
				}, nil
			case strings.Contains(q, "FROM account_self_heal WHERE account_id = ANY"):
				return &stubRows{
					cols: []string{"account_id", "state"},
					data: [][]driver.Value{
						{int64(1), "healthy"},
						{int64(3), "healthy"},
						{int64(4), "healthy"},
						{int64(5), "healthy"},
					},
				}, nil
			case strings.Contains(q, "FROM apple_creation_cooldowns WHERE account_id = ANY"):
				return &stubRows{
					cols: []string{"account_id"},
					data: [][]driver.Value{{int64(4)}},
				}, nil
			default:
				t.Fatalf("unexpected query in batch enrichment: %s", q)
				return &stubRows{}, nil
			}
		},
	}

	s := newStore(sql.OpenDB(stubConnector{conn: conn}))
	s.now = func() time.Time { return now }
	defer s.Close()

	mature := domain.DefaultMatureCreationCadencePolicy()
	s.SetDefaultMatureCreationPolicy(&mature)

	rows := []domain.AccountPacing{
		{AccountID: 1, Mode: "auto", PacingTier: "standard", IntervalMultiplier: 1, HealthScore: 95, RecommendedIntervalSeconds: 157},
		{AccountID: 2, Mode: "auto", PacingTier: "standard", IntervalMultiplier: 1, HealthScore: 95, RecommendedIntervalSeconds: 157},
		{AccountID: 3, Mode: "auto", PacingTier: "cautious", ReasonCode: "apple_throttle", IntervalMultiplier: 1.5, HealthScore: 80, Last24h: domain.PacingWindow{ThrottleCount: 1}, RecommendedIntervalSeconds: 235},
		{AccountID: 4, Mode: "auto", PacingTier: "standard", IntervalMultiplier: 1, HealthScore: 95, RecommendedIntervalSeconds: 157},
		{AccountID: 5, Mode: "auto", PacingTier: "standard", IntervalMultiplier: 1, HealthScore: 95, RecommendedIntervalSeconds: 157},
	}

	got := s.EnrichAccountPacingBatch(context.Background(), rows, now)
	if queryCount != 4 {
		t.Fatalf("expected O(1) 4 batched SQL queries for 5 accounts, got %d", queryCount)
	}
	if got[0].RecommendedIntervalSeconds != 120 {
		t.Fatalf("account #1 mature standard interval = %d, want 120", got[0].RecommendedIntervalSeconds)
	}
	if got[1].RecommendedIntervalSeconds != 157 {
		t.Fatalf("account #2 young <72h interval = %d, want 157", got[1].RecommendedIntervalSeconds)
	}
	if got[2].IntervalMultiplier != 1 || got[2].RecommendedIntervalSeconds != 157 {
		t.Fatalf("account #3 mature single-throttle expected mult=1 sec=157, got mult=%.2f sec=%d", got[2].IntervalMultiplier, got[2].RecommendedIntervalSeconds)
	}
	if got[3].RecommendedIntervalSeconds != 157 {
		t.Fatalf("account #4 cooldown-blocked interval = %d, want 157", got[3].RecommendedIntervalSeconds)
	}
	if got[4].RecommendedIntervalSeconds != 120 {
		t.Fatalf("account #5 young warmup-exempt interval = %d, want 120", got[4].RecommendedIntervalSeconds)
	}
}

func TestSingleThrottleWaivesSecondary15xSlowdownOnlyForEligibleMatureAccounts(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	base := time.Hour / time.Duration(domain.AppleCreationHourlyLimit) // conservative 23/h base interval
	want1x := domain.PacingInterval(base, 1.0)
	want15x := domain.PacingInterval(base, 1.5)
	want25x := domain.PacingInterval(base, 2.5)
	want1xSec := int(math.Ceil(max(float64(domain.AppleCreationMinInterval), float64(base)) / float64(time.Second)))

	t.Run("mature healthy account with single throttle gets 1.0x conservative without 1.5x stacking", func(t *testing.T) {
		fakeDB := newCanaryFakeDB(now)
		fakeDB.setAccount(30, true, now.Add(-120*time.Hour))
		// Stable sync history yields HealthScore = 80 + 10 - 15 = 75 >= 70.
		fakeDB.pacingEvents = append(fakeDB.pacingEvents,
			fakePacingEvent{accountID: 30, kind: "sync_success", observedAt: timestamp(now.Add(-6 * time.Hour)), eventCount: 10},
			fakePacingEvent{accountID: 30, kind: "throttle", observedAt: timestamp(now.Add(-2 * time.Hour)), eventCount: 1},
		)
		s := fakeDB.newStore()
		defer s.Close()
		mature := domain.DefaultMatureCreationCadencePolicy()
		s.SetDefaultMatureCreationPolicy(&mature)

		// Policy itself drops to conservative 23/h due to Gate 2 (cautious).
		pol, err := s.ResolveEffectiveCreationPolicy(context.Background(), 30, now)
		if err != nil {
			t.Fatalf("ResolveEffectiveCreationPolicy: %v", err)
		}
		if !pol.IsDefault() {
			t.Fatalf("expected conservative 23/h after throttle, got %+v", pol)
		}

		// AccountPacingInterval waives secondary 1.5x stacking -> stays at 1.0x conservative (~23/h, not ~15.3/h).
		gotInterval, _, err := s.AccountPacingInterval(context.Background(), 30, base, now)
		if err != nil {
			t.Fatalf("AccountPacingInterval: %v", err)
		}
		if gotInterval != want1x {
			t.Fatalf("interval = %v, want 1.0x (%v)", gotInterval, want1x)
		}

		// EnrichAccountPacingForPolicy aligns API interval_multiplier and recommended_interval_seconds.
		rawPacing, err := s.GetAccountPacing(context.Background(), 30, now)
		if err != nil {
			t.Fatalf("GetAccountPacing: %v", err)
		}
		enriched := s.EnrichAccountPacingForPolicy(context.Background(), rawPacing, now)
		if enriched.IntervalMultiplier != 1 || enriched.RecommendedIntervalSeconds != want1xSec {
			t.Fatalf("enriched = (mult=%.2f, sec=%d), want (1.00, %d)",
				enriched.IntervalMultiplier, enriched.RecommendedIntervalSeconds, want1xSec)
		}
	})

	t.Run("non-exempt scenarios preserve 1.5x or 2.5x protective slowdown", func(t *testing.T) {
		cases := []struct {
			name   string
			setup  func(db *canaryFakeDB, s *Store)
			want   time.Duration
			acctID int64
		}{
			{
				name:   "young_account_under_72h_keeps_1.5x",
				acctID: 31,
				setup: func(db *canaryFakeDB, s *Store) {
					db.setAccount(31, true, now.Add(-24*time.Hour))
					db.pacingEvents = append(db.pacingEvents,
						fakePacingEvent{accountID: 31, kind: "sync_success", observedAt: timestamp(now.Add(-6 * time.Hour)), eventCount: 10},
						fakePacingEvent{accountID: 31, kind: "throttle", observedAt: timestamp(now.Add(-time.Hour)), eventCount: 1},
					)
					mature := domain.DefaultMatureCreationCadencePolicy()
					s.SetDefaultMatureCreationPolicy(&mature)
				},
				want: want15x,
			},
			{
				name:   "second_throttle_escalates_to_2.5x",
				acctID: 32,
				setup: func(db *canaryFakeDB, s *Store) {
					db.setAccount(32, true, now.Add(-120*time.Hour))
					db.pacingEvents = append(db.pacingEvents,
						fakePacingEvent{accountID: 32, kind: "sync_success", observedAt: timestamp(now.Add(-6 * time.Hour)), eventCount: 10},
						fakePacingEvent{accountID: 32, kind: "throttle", observedAt: timestamp(now.Add(-3 * time.Hour)), eventCount: 1},
						fakePacingEvent{accountID: 32, kind: "throttle", observedAt: timestamp(now.Add(-time.Hour)), eventCount: 1},
					)
					mature := domain.DefaultMatureCreationCadencePolicy()
					s.SetDefaultMatureCreationPolicy(&mature)
				},
				want: want25x,
			},
			{
				name:   "single_throttle_plus_challenge_keeps_1.5x",
				acctID: 33,
				setup: func(db *canaryFakeDB, s *Store) {
					db.setAccount(33, true, now.Add(-120*time.Hour))
					db.pacingEvents = append(db.pacingEvents,
						fakePacingEvent{accountID: 33, kind: "sync_success", observedAt: timestamp(now.Add(-6 * time.Hour)), eventCount: 10},
						fakePacingEvent{accountID: 33, kind: "throttle", observedAt: timestamp(now.Add(-2 * time.Hour)), eventCount: 1},
						fakePacingEvent{accountID: 33, kind: "challenge", observedAt: timestamp(now.Add(-time.Hour)), eventCount: 1},
					)
					mature := domain.DefaultMatureCreationCadencePolicy()
					s.SetDefaultMatureCreationPolicy(&mature)
				},
				want: want15x,
			},
			{
				name:   "pinned_cautious_never_waived",
				acctID: 34,
				setup: func(db *canaryFakeDB, s *Store) {
					db.setAccount(34, true, now.Add(-120*time.Hour))
					db.pacingModes[34] = "pinned_cautious"
					db.pacingEvents = append(db.pacingEvents,
						fakePacingEvent{accountID: 34, kind: "sync_success", observedAt: timestamp(now.Add(-6 * time.Hour)), eventCount: 10},
						fakePacingEvent{accountID: 34, kind: "throttle", observedAt: timestamp(now.Add(-time.Hour)), eventCount: 1},
					)
					mature := domain.DefaultMatureCreationCadencePolicy()
					s.SetDefaultMatureCreationPolicy(&mature)
				},
				want: want15x,
			},
			{
				name:   "active_account_cooldown_keeps_2.5x",
				acctID: 35,
				setup: func(db *canaryFakeDB, s *Store) {
					db.setAccount(35, true, now.Add(-120*time.Hour))
					db.cooldowns[35] = &fakeCooldownRow{untilAt: timestamp(now.Add(30 * time.Minute)), throttleCount: 1, lastThrottledAt: timestamp(now.Add(-30 * time.Minute))}
					db.pacingEvents = append(db.pacingEvents,
						fakePacingEvent{accountID: 35, kind: "sync_success", observedAt: timestamp(now.Add(-6 * time.Hour)), eventCount: 10},
						fakePacingEvent{accountID: 35, kind: "throttle", observedAt: timestamp(now.Add(-30 * time.Minute)), eventCount: 1},
					)
					mature := domain.DefaultMatureCreationCadencePolicy()
					s.SetDefaultMatureCreationPolicy(&mature)
				},
				want: want25x,
			},
			{
				name:   "low_health_score_under_70_keeps_1.5x",
				acctID: 37,
				setup: func(db *canaryFakeDB, s *Store) {
					db.setAccount(37, true, now.Add(-120*time.Hour))
					// No positive history: 80 - 15 = 65 < 70 must NOT be waived.
					db.pacingEvents = append(db.pacingEvents, fakePacingEvent{
						accountID: 37, kind: "throttle", observedAt: timestamp(now.Add(-time.Hour)), eventCount: 1,
					})
					mature := domain.DefaultMatureCreationCadencePolicy()
					s.SetDefaultMatureCreationPolicy(&mature)
				},
				want: want15x,
			},
			{
				name:   "no_mature_policy_configured_keeps_1.5x",
				acctID: 36,
				setup: func(db *canaryFakeDB, _ *Store) {
					db.setAccount(36, true, now.Add(-120*time.Hour))
					db.pacingEvents = append(db.pacingEvents,
						fakePacingEvent{accountID: 36, kind: "sync_success", observedAt: timestamp(now.Add(-6 * time.Hour)), eventCount: 10},
						fakePacingEvent{accountID: 36, kind: "throttle", observedAt: timestamp(now.Add(-time.Hour)), eventCount: 1},
					)
				},
				want: want15x,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fakeDB := newCanaryFakeDB(now)
				s := fakeDB.newStore()
				defer s.Close()
				tc.setup(fakeDB, s)
				got, _, err := s.AccountPacingInterval(context.Background(), tc.acctID, base, now)
				if err != nil {
					t.Fatalf("AccountPacingInterval: %v", err)
				}
				if got != tc.want {
					t.Fatalf("interval = %v, want %v", got, tc.want)
				}
			})
		}
	})
}

func TestBuildAccountPacingQueryIndexFriendlyAndSafeRenewalExemption(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	singleSQL, singleArgs := buildAccountPacingQuery(42, now)
	if strings.Contains(singleSQL, "CAST(? AS BIGINT)=0") {
		t.Fatalf("single-account pacing query must not contain CAST(? AS BIGINT)=0 OR predicate: %s", singleSQL)
	}
	for _, want := range []string{
		"AND e.account_id = ?",
		"AND account_id = ?",
		"WHERE a.id = ?",
		"WHERE events_for_challenge=1 AND challenges_for_event=1",
		"AND ((status IN ('consumed','failed','expired') AND resolved_at IS NOT NULL AND resolved_at<=?)",
		"OR (status IN ('pending','expired') AND expires_at<=?)))",
	} {
		if !strings.Contains(singleSQL, want) {
			t.Fatalf("single-account pacing SQL missing %q: %s", want, singleSQL)
		}
	}
	if got, want := strings.Count(singleSQL, "?"), len(singleArgs); got != want {
		t.Fatalf("placeholder count = %d, args len = %d", got, want)
	}

	allSQL, allArgs := buildAccountPacingQuery(0, now)
	if strings.Contains(allSQL, "CAST(? AS BIGINT)=0") || strings.Contains(allSQL, "WHERE a.id = ?") {
		t.Fatalf("all-account pacing SQL must omit per-account filter: %s", allSQL)
	}
	if got, want := strings.Count(allSQL, "?"), len(allArgs); got != want {
		t.Fatalf("all-account placeholder count = %d, args len = %d", got, want)
	}
}

func TestEnrollNewPoolCandidatesCursorBatchingAndDirtyRetention(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var cursors []int64
	var insertBatches int

	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_accounts p") && !strings.Contains(q, "FROM aliases al"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(q, "SELECT al.id FROM aliases al"):
				cursor := args[0].Value.(int64)
				cursors = append(cursors, cursor)
				// Return 20 full batches of 500 IDs to hit maxBatches cap.
				rows := make([][]driver.Value, poolEnrollBatchSize)
				for i := range poolEnrollBatchSize {
					rows[i] = []driver.Value{cursor + int64(i) + 1}
				}
				return &stubRows{cols: []string{"id"}, data: rows}, nil
			case strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM aliases al"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "INSERT INTO pool_members") {
				insertBatches++
				ids, ok := args[1].Value.([]int64)
				if !ok || len(ids) != poolEnrollBatchSize {
					t.Fatalf("expected []int64 batch of %d, got %T (len=%d)", poolEnrollBatchSize, args[1].Value, len(ids))
				}
			}
			return driver.RowsAffected(poolEnrollBatchSize), nil
		},
	}

	s := newStore(sql.OpenDB(stubConnector{conn: conn}))
	s.now = func() time.Time { return now }
	defer s.Close()

	if err := s.enrollNewPoolCandidates(context.Background()); err != nil {
		t.Fatalf("enrollNewPoolCandidates: %v", err)
	}
	if len(cursors) != 20 || insertBatches != 20 {
		t.Fatalf("expected 20 cursor batches and 20 inserts, got cursors=%d inserts=%d", len(cursors), insertBatches)
	}
	if cursors[0] != 0 || cursors[1] != 500 || cursors[19] != 9500 {
		t.Fatalf("unexpected monotonic cursors: first=%d second=%d last=%d", cursors[0], cursors[1], cursors[19])
	}
	if !s.poolEnrollDirty.Load() {
		t.Fatal("when more candidates remain after 20 batches, poolEnrollDirty must remain true")
	}
}

func TestRenewAccountLeasesBatchSortsDedupsChunksAndLocksInOrder(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var chunkIDs [][]int64
	var seenSQL string

	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			seenSQL = q
			ids, ok := args[5].Value.([]int64)
			if !ok {
				t.Fatalf("expected []int64 as $6, got %T", args[5].Value)
			}
			copied := append([]int64(nil), ids...)
			chunkIDs = append(chunkIDs, copied)

			var payload []AccountLeaseRenewal
			if err := json.Unmarshal([]byte(args[2].Value.(string)), &payload); err != nil {
				t.Fatalf("unmarshal jsonb payload: %v", err)
			}
			if len(payload) != len(ids) {
				t.Fatalf("jsonb payload len=%d != ids len=%d", len(payload), len(ids))
			}
			rows := make([][]driver.Value, len(ids))
			until := deviceFirstMillis(now.Add(time.Minute))
			for i, id := range ids {
				if payload[i].ID != id {
					t.Fatalf("mismatched order at %d: payload=%d ids=%d", i, payload[i].ID, id)
				}
				rows[i] = []driver.Value{id, until}
			}
			return &stubRows{cols: []string{"account_id", "lease_until"}, data: rows}, nil
		},
	}

	s := newStore(sql.OpenDB(stubConnector{conn: conn}))
	s.now = func() time.Time { return now }
	defer s.Close()

	// Build 75 unsorted renewals with 5 duplicate account IDs -> 70 unique IDs -> 2 chunks (50 + 20).
	batch := make([]AccountLeaseRenewal, 0, 75)
	for i := int64(70); i >= 1; i-- {
		batch = append(batch, AccountLeaseRenewal{ID: i, Epoch: 1, Enabled: true})
	}
	for i := int64(1); i <= 5; i++ {
		batch = append(batch, AccountLeaseRenewal{ID: i, Epoch: 2, Enabled: true})
	}

	renewed, err := s.RenewAccountLeasesBatch(context.Background(), "owner-a", batch, time.Minute)
	if err != nil {
		t.Fatalf("RenewAccountLeasesBatch: %v", err)
	}
	if len(renewed) != 70 {
		t.Fatalf("renewed count = %d, want 70", len(renewed))
	}
	if len(chunkIDs) != 2 || len(chunkIDs[0]) != 50 || len(chunkIDs[1]) != 20 {
		t.Fatalf("expected 2 chunks (50, 20), got %d chunks (%v)", len(chunkIDs), []int{len(chunkIDs[0]), len(chunkIDs[1])})
	}
	if chunkIDs[0][0] != 1 || chunkIDs[0][49] != 50 || chunkIDs[1][0] != 51 || chunkIDs[1][19] != 70 {
		t.Fatalf("chunks not sorted strictly ascending: first=%d..%d second=%d..%d",
			chunkIDs[0][0], chunkIDs[0][49], chunkIDs[1][0], chunkIDs[1][19])
	}
	for _, want := range []string{
		"WITH locked AS (",
		"ORDER BY l.account_id FOR UPDATE OF l",
		"LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id",
		"LEFT JOIN account_mail_transports mt ON mt.account_id=a.id",
	} {
		if !strings.Contains(seenSQL, want) {
			t.Fatalf("RenewAccountLeasesBatch SQL missing %q: %s", want, seenSQL)
		}
	}
	if strings.Contains(seenSQL, "(SELECT updated_at FROM account_mailbox_settings") ||
		strings.Contains(seenSQL, "(SELECT updated_at FROM account_mail_transports") {
		t.Fatalf("RenewAccountLeasesBatch SQL still contains scalar subqueries: %s", seenSQL)
	}
}
