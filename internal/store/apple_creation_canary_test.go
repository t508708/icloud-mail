package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type fakeAccountRow struct {
	id        int64
	email     string
	enabled   bool
	createdAt int64
	updatedAt int64
}

type fakeRiskStateRow struct {
	state        string
	frozenUntil  *time.Time
	autoDisabled bool
}

type fakeCooldownRow struct {
	untilAt         int64
	throttleCount   int64
	lastThrottledAt int64
	lastObservedAt  int64
}

func (r *fakeCooldownRow) blocksCandidate(args []driver.NamedValue) bool {
	nowNS := argInt64(args, 1)
	dayAgoNS := argInt64(args, 2)
	return r.untilAt > nowNS ||
		r.lastThrottledAt > dayAgoNS ||
		r.lastObservedAt > dayAgoNS ||
		(r.lastThrottledAt == 0 && r.lastObservedAt == 0 && r.untilAt > dayAgoNS)
}

type fakeChannelKey struct {
	accountID int64
	channel   string
}

type fakePacingEvent struct {
	accountID  int64
	kind       string
	observedAt int64
	eventCount int64
}

// canaryFakeDB is an in-memory SQL state machine backing stubConn for
// deterministic testing of canary policy resolution, rolling budget windows,
// observe-only ledgers, and deduplicated exponential pause backoff.
type canaryFakeDB struct {
	mu              sync.Mutex
	now             time.Time
	queryCount      int
	accounts        map[int64]*fakeAccountRow
	warmupExempt    map[int64]bool
	riskStates      map[int64]*fakeRiskStateRow
	selfHealStates  map[int64]string
	pacingModes     map[int64]string
	pacingResets    map[int64]int64
	pacingEvents    []fakePacingEvent
	attempts        map[int64]map[int64]struct{}
	probeAttempts   map[int64]map[int64]struct{}
	cooldowns       map[int64]*fakeCooldownRow
	channelAttempts map[fakeChannelKey]map[int64]struct{}
	channelCooldown map[fakeChannelKey]*fakeCooldownRow
}

func newCanaryFakeDB(now time.Time) *canaryFakeDB {
	return &canaryFakeDB{
		now:             now.UTC(),
		accounts:        make(map[int64]*fakeAccountRow),
		warmupExempt:    make(map[int64]bool),
		riskStates:      make(map[int64]*fakeRiskStateRow),
		selfHealStates:  make(map[int64]string),
		pacingModes:     make(map[int64]string),
		pacingResets:    make(map[int64]int64),
		attempts:        make(map[int64]map[int64]struct{}),
		probeAttempts:   make(map[int64]map[int64]struct{}),
		cooldowns:       make(map[int64]*fakeCooldownRow),
		channelAttempts: make(map[fakeChannelKey]map[int64]struct{}),
		channelCooldown: make(map[fakeChannelKey]*fakeCooldownRow),
	}
}

func (db *canaryFakeDB) setAccount(id int64, enabled bool, createdAt time.Time) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.accounts[id] = &fakeAccountRow{
		id:        id,
		email:     fmt.Sprintf("acct%d@icloud.com", id),
		enabled:   enabled,
		createdAt: timestamp(createdAt.UTC()),
		updatedAt: timestamp(db.now),
	}
}

func (db *canaryFakeDB) newStore() *Store {
	conn := &stubConn{
		queryFn: db.handleQuery,
		execFn:  db.handleExec,
	}
	s := newStubStore(conn, db.now)
	s.now = func() time.Time {
		db.mu.Lock()
		defer db.mu.Unlock()
		return db.now
	}
	return s
}

func (db *canaryFakeDB) setNow(t time.Time) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.now = t.UTC()
}

func (db *canaryFakeDB) getQueryCount() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.queryCount
}

func (db *canaryFakeDB) resetQueryCount() {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.queryCount = 0
}

func (db *canaryFakeDB) pacingEventTotal(accountID int64, kind string) int64 {
	db.mu.Lock()
	defer db.mu.Unlock()
	var total int64
	for _, ev := range db.pacingEvents {
		if ev.accountID == accountID && ev.kind == kind {
			total += ev.eventCount
		}
	}
	return total
}

func argInt64(args []driver.NamedValue, idx int) int64 {
	return args[idx].Value.(int64)
}

func argString(args []driver.NamedValue, idx int) string {
	return args[idx].Value.(string)
}

func windowStats(set map[int64]struct{}, afterNS int64, limit int) (count int64, oldest driver.Value, latest driver.Value) {
	if len(set) == 0 || limit <= 0 {
		return 0, nil, nil
	}
	ts := make([]int64, 0, len(set))
	for t := range set {
		if t > afterNS {
			ts = append(ts, t)
		}
	}
	if len(ts) == 0 {
		return 0, nil, nil
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i] > ts[j] })
	if len(ts) > limit {
		ts = ts[:limit]
	}
	return int64(len(ts)), ts[len(ts)-1], ts[0]
}

func (db *canaryFakeDB) handleQuery(query string, args []driver.NamedValue) (driver.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.queryCount++

	switch {
	case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
		id := argInt64(args, 0)
		acct, ok := db.accounts[id]
		if !ok {
			return &stubRows{cols: []string{"updated_at"}}, nil
		}
		return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{acct.updatedAt}}}, nil

	case strings.Contains(query, "SELECT enabled, created_at FROM accounts WHERE id ="):
		id := argInt64(args, 0)
		acct, ok := db.accounts[id]
		if !ok {
			return &stubRows{cols: []string{"enabled", "created_at"}}, nil
		}
		return &stubRows{cols: []string{"enabled", "created_at"}, data: [][]driver.Value{{acct.enabled, acct.createdAt}}}, nil

	case strings.Contains(query, "SELECT enabled FROM accounts WHERE id ="):
		id := argInt64(args, 0)
		acct, ok := db.accounts[id]
		if !ok {
			return &stubRows{cols: []string{"enabled"}}, nil
		}
		return &stubRows{cols: []string{"enabled"}, data: [][]driver.Value{{acct.enabled}}}, nil

	case strings.Contains(query, "SELECT exempt FROM account_warmup_exemptions WHERE account_id ="):
		id := argInt64(args, 0)
		exempt, ok := db.warmupExempt[id]
		if !ok {
			return &stubRows{cols: []string{"exempt"}}, nil
		}
		return &stubRows{cols: []string{"exempt"}, data: [][]driver.Value{{exempt}}}, nil

	case strings.Contains(query, "SELECT until_at, last_throttled_at, last_observed_at FROM apple_creation_cooldowns"):
		id := argInt64(args, 0)
		row, ok := db.cooldowns[id]
		if ok && row.blocksCandidate(args) {
			return &stubRows{
				cols: []string{"until_at", "last_throttled_at", "last_observed_at"},
				data: [][]driver.Value{{row.untilAt, row.lastThrottledAt, row.lastObservedAt}},
			}, nil
		}
		return &stubRows{cols: []string{"until_at", "last_throttled_at", "last_observed_at"}}, nil

	case strings.Contains(query, "SELECT until_at, last_throttled_at, last_observed_at FROM apple_creation_channel_cooldowns"):
		id := argInt64(args, 0)
		data := make([][]driver.Value, 0)
		for k, row := range db.channelCooldown {
			if k.accountID == id && row.blocksCandidate(args) {
				data = append(data, []driver.Value{row.untilAt, row.lastThrottledAt, row.lastObservedAt})
			}
		}
		return &stubRows{
			cols: []string{"until_at", "last_throttled_at", "last_observed_at"},
			data: data,
		}, nil

	case strings.Contains(query, "SELECT state, frozen_until, auto_disabled FROM account_risk_states"):
		id := argInt64(args, 0)
		rs, ok := db.riskStates[id]
		if !ok {
			return &stubRows{cols: []string{"state", "frozen_until", "auto_disabled"}}, nil
		}
		var frozen driver.Value
		if rs.frozenUntil != nil {
			frozen = *rs.frozenUntil
		}
		return &stubRows{
			cols: []string{"state", "frozen_until", "auto_disabled"},
			data: [][]driver.Value{{rs.state, frozen, rs.autoDisabled}},
		}, nil

	case strings.Contains(query, "SELECT state FROM account_self_heal WHERE account_id ="):
		id := argInt64(args, 0)
		state, ok := db.selfHealStates[id]
		if !ok {
			return &stubRows{cols: []string{"state"}}, nil
		}
		return &stubRows{cols: []string{"state"}, data: [][]driver.Value{{state}}}, nil

	case strings.Contains(query, "SELECT 1 FROM apple_creation_cooldowns WHERE account_id ="):
		id := argInt64(args, 0)
		row, ok := db.cooldowns[id]
		if ok && row.blocksCandidate(args) {
			return &stubRows{cols: []string{"one"}, data: [][]driver.Value{{int64(1)}}}, nil
		}
		return &stubRows{cols: []string{"one"}}, nil

	case strings.Contains(query, "SELECT 1 FROM apple_creation_channel_cooldowns WHERE account_id ="):
		id := argInt64(args, 0)
		for k, row := range db.channelCooldown {
			if k.accountID == id && row.blocksCandidate(args) {
				return &stubRows{cols: []string{"one"}, data: [][]driver.Value{{int64(1)}}}, nil
			}
		}
		return &stubRows{cols: []string{"one"}}, nil

	case strings.Contains(query, "WITH challenge_matches AS"):
		// Matches listAccountPacing / getAccountPacingTx.
		weekAgo := argInt64(args, 0)
		nowNS := argInt64(args, 1)
		id := argInt64(args, 2)
		dayAgo := argInt64(args, len(args)-2)
		acct, ok := db.accounts[id]
		if !ok {
			return &stubRows{cols: make([]string, 15)}, nil
		}
		mode := db.pacingModes[id]
		if mode == "" {
			mode = "auto"
		}
		reset := db.pacingResets[id]
		var coolUntil int64
		if cd, has := db.cooldowns[id]; has {
			coolUntil = cd.untilAt
		}
		var thDay, thWeek, chDay, chWeek, syncOKDay, syncOKWeek, syncFailDay, syncFailWeek int64
		for _, ev := range db.pacingEvents {
			if ev.accountID != id || ev.observedAt <= weekAgo || ev.observedAt > nowNS || ev.observedAt <= reset {
				continue
			}
			inDay := ev.observedAt > dayAgo
			switch ev.kind {
			case "throttle":
				thWeek += ev.eventCount
				if inDay {
					thDay += ev.eventCount
				}
			case "challenge":
				chWeek += ev.eventCount
				if inDay {
					chDay += ev.eventCount
				}
			case "sync_success":
				syncOKWeek += ev.eventCount
				if inDay {
					syncOKDay += ev.eventCount
				}
			case "sync_failure":
				syncFailWeek += ev.eventCount
				if inDay {
					syncFailDay += ev.eventCount
				}
			}
		}
		return &stubRows{
			cols: []string{
				"id", "email", "mode", "window_started_at", "until_at",
				"c_day", "c_week", "t_day", "t_week", "ch_day", "ch_week",
				"so_day", "so_week", "sf_day", "sf_week",
			},
			data: [][]driver.Value{{
				acct.id, acct.email, mode, reset, coolUntil,
				int64(0), int64(0), thDay, thWeek, chDay, chWeek,
				syncOKDay, syncOKWeek, syncFailDay, syncFailWeek,
			}},
		}, nil

	case strings.Contains(query, "SELECT until_at, last_throttled_at FROM apple_creation_cooldowns WHERE account_id ="):
		id := argInt64(args, 0)
		row, ok := db.cooldowns[id]
		if !ok {
			return &stubRows{cols: []string{"until_at", "last_throttled_at"}}, nil
		}
		return &stubRows{cols: []string{"until_at", "last_throttled_at"}, data: [][]driver.Value{{row.untilAt, row.lastThrottledAt}}}, nil

	case strings.Contains(query, "SELECT until_at FROM apple_creation_cooldowns WHERE account_id ="):
		id := argInt64(args, 0)
		row, ok := db.cooldowns[id]
		if !ok {
			return &stubRows{cols: []string{"until_at"}}, nil
		}
		return &stubRows{cols: []string{"until_at"}, data: [][]driver.Value{{row.untilAt}}}, nil

	case strings.Contains(query, "SELECT until_at, last_throttled_at FROM apple_creation_channel_cooldowns WHERE account_id ="):
		key := fakeChannelKey{accountID: argInt64(args, 0), channel: argString(args, 1)}
		row, ok := db.channelCooldown[key]
		if !ok {
			return &stubRows{cols: []string{"until_at", "last_throttled_at"}}, nil
		}
		return &stubRows{cols: []string{"until_at", "last_throttled_at"}, data: [][]driver.Value{{row.untilAt, row.lastThrottledAt}}}, nil

	case strings.Contains(query, "SELECT until_at FROM apple_creation_channel_cooldowns WHERE account_id ="):
		key := fakeChannelKey{accountID: argInt64(args, 0), channel: argString(args, 1)}
		row, ok := db.channelCooldown[key]
		if !ok {
			return &stubRows{cols: []string{"until_at"}}, nil
		}
		return &stubRows{cols: []string{"until_at"}, data: [][]driver.Value{{row.untilAt}}}, nil

	case strings.Contains(query, "FROM account_pacing_events") && strings.Contains(query, "SUM(event_count)"):
		id := argInt64(args, 0)
		afterNS := argInt64(args, 1)
		nowNS := argInt64(args, 2)
		var sum int64
		for _, ev := range db.pacingEvents {
			if ev.accountID == id && ev.kind == "throttle" && ev.observedAt > afterNS && ev.observedAt <= nowNS {
				sum += ev.eventCount
			}
		}
		return &stubRows{cols: []string{"sum"}, data: [][]driver.Value{{sum}}}, nil

	case strings.Contains(query, "FROM apple_creation_attempts") && strings.Contains(query, "MAX(attempted_at)"):
		id := argInt64(args, 0)
		afterNS := argInt64(args, 1)
		limit := int(argInt64(args, 2))
		cnt, oldest, latest := windowStats(db.attempts[id], afterNS, limit)
		return &stubRows{cols: []string{"c", "min", "max"}, data: [][]driver.Value{{cnt, oldest, latest}}}, nil

	case strings.Contains(query, "FROM apple_creation_attempts"):
		id := argInt64(args, 0)
		afterNS := argInt64(args, 1)
		limit := int(argInt64(args, 2))
		cnt, oldest, _ := windowStats(db.attempts[id], afterNS, limit)
		return &stubRows{cols: []string{"c", "min"}, data: [][]driver.Value{{cnt, oldest}}}, nil

	case strings.Contains(query, "FROM apple_creation_probe_attempts") && strings.Contains(query, "MAX(attempted_at)"):
		id := argInt64(args, 0)
		afterNS := argInt64(args, 1)
		limit := int(argInt64(args, 2))
		cnt, oldest, latest := windowStats(db.probeAttempts[id], afterNS, limit)
		return &stubRows{cols: []string{"c", "min", "max"}, data: [][]driver.Value{{cnt, oldest, latest}}}, nil

	case strings.Contains(query, "FROM apple_creation_probe_attempts"):
		id := argInt64(args, 0)
		afterNS := argInt64(args, 1)
		limit := int(argInt64(args, 2))
		cnt, oldest, _ := windowStats(db.probeAttempts[id], afterNS, limit)
		return &stubRows{cols: []string{"c", "min"}, data: [][]driver.Value{{cnt, oldest}}}, nil

	case strings.Contains(query, "FROM apple_creation_channel_attempts") && strings.Contains(query, "MAX(attempted_at)"):
		key := fakeChannelKey{accountID: argInt64(args, 0), channel: argString(args, 1)}
		afterNS := argInt64(args, 2)
		limit := int(argInt64(args, 3))
		cnt, oldest, latest := windowStats(db.channelAttempts[key], afterNS, limit)
		return &stubRows{cols: []string{"c", "min", "max"}, data: [][]driver.Value{{cnt, oldest, latest}}}, nil

	case strings.Contains(query, "FROM apple_creation_channel_attempts"):
		key := fakeChannelKey{accountID: argInt64(args, 0), channel: argString(args, 1)}
		afterNS := argInt64(args, 2)
		limit := int(argInt64(args, 3))
		cnt, oldest, _ := windowStats(db.channelAttempts[key], afterNS, limit)
		return &stubRows{cols: []string{"c", "min"}, data: [][]driver.Value{{cnt, oldest}}}, nil

	default:
		return nil, fmt.Errorf("unexpected query in canaryFakeDB: %s", query)
	}
}

func (db *canaryFakeDB) handleExec(query string, args []driver.NamedValue) (driver.Result, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	switch {
	case strings.Contains(query, "DELETE FROM apple_creation_attempts WHERE account_id =") && strings.Contains(query, "attempted_at <="):
		id := argInt64(args, 0)
		cutoff := argInt64(args, 1)
		for ts := range db.attempts[id] {
			if ts <= cutoff {
				delete(db.attempts[id], ts)
			}
		}
		return driver.RowsAffected(1), nil

	case strings.Contains(query, "DELETE FROM apple_creation_probe_attempts WHERE account_id ="):
		id := argInt64(args, 0)
		cutoff := argInt64(args, 1)
		for ts := range db.probeAttempts[id] {
			if ts <= cutoff {
				delete(db.probeAttempts[id], ts)
			}
		}
		return driver.RowsAffected(1), nil

	case strings.Contains(query, "INSERT INTO apple_creation_attempts("):
		id := argInt64(args, 0)
		ts := argInt64(args, 1)
		if db.attempts[id] == nil {
			db.attempts[id] = make(map[int64]struct{})
		}
		if _, exists := db.attempts[id][ts]; exists {
			if strings.Contains(query, "DO NOTHING") {
				return driver.RowsAffected(0), nil
			}
			return nil, fmt.Errorf("duplicate attempt (%d, %d)", id, ts)
		}
		db.attempts[id][ts] = struct{}{}
		return driver.RowsAffected(1), nil

	case strings.Contains(query, "INSERT INTO apple_creation_probe_attempts("):
		id := argInt64(args, 0)
		ts := argInt64(args, 1)
		if db.probeAttempts[id] == nil {
			db.probeAttempts[id] = make(map[int64]struct{})
		}
		db.probeAttempts[id][ts] = struct{}{}
		return driver.RowsAffected(1), nil

	case strings.Contains(query, "DELETE FROM apple_creation_channel_attempts WHERE account_id ="):
		key := fakeChannelKey{accountID: argInt64(args, 0), channel: argString(args, 1)}
		cutoff := argInt64(args, 2)
		for ts := range db.channelAttempts[key] {
			if ts <= cutoff {
				delete(db.channelAttempts[key], ts)
			}
		}
		return driver.RowsAffected(1), nil

	case strings.Contains(query, "INSERT INTO apple_creation_channel_attempts("):
		key := fakeChannelKey{accountID: argInt64(args, 0), channel: argString(args, 1)}
		ts := argInt64(args, 2)
		if db.channelAttempts[key] == nil {
			db.channelAttempts[key] = make(map[int64]struct{})
		}
		if _, exists := db.channelAttempts[key][ts]; exists {
			if strings.Contains(query, "DO NOTHING") {
				return driver.RowsAffected(0), nil
			}
			return nil, fmt.Errorf("duplicate channel attempt (%+v, %d)", key, ts)
		}
		db.channelAttempts[key][ts] = struct{}{}
		return driver.RowsAffected(1), nil

	case strings.Contains(query, "INSERT INTO apple_creation_cooldowns("):
		id := argInt64(args, 0)
		untilAt := argInt64(args, 1)
		isIncrement := strings.Contains(query, "throttle_count = apple_creation_cooldowns.throttle_count + 1")
		row := db.cooldowns[id]
		if isIncrement {
			lastAt := argInt64(args, 2)
			if row == nil {
				db.cooldowns[id] = &fakeCooldownRow{untilAt: untilAt, throttleCount: 1, lastThrottledAt: lastAt}
			} else {
				if untilAt > row.untilAt {
					row.untilAt = untilAt
				}
				row.throttleCount++
				row.lastThrottledAt = lastAt
			}
		} else {
			if row == nil {
				db.cooldowns[id] = &fakeCooldownRow{untilAt: untilAt}
			} else if untilAt > row.untilAt {
				row.untilAt = untilAt
			}
		}
		return driver.RowsAffected(1), nil

	case strings.Contains(query, "INSERT INTO apple_creation_channel_cooldowns("):
		key := fakeChannelKey{accountID: argInt64(args, 0), channel: argString(args, 1)}
		untilAt := argInt64(args, 2)
		isIncrement := strings.Contains(query, "throttle_count = apple_creation_channel_cooldowns.throttle_count + 1")
		row := db.channelCooldown[key]
		if isIncrement {
			lastAt := argInt64(args, 3)
			if row == nil {
				db.channelCooldown[key] = &fakeCooldownRow{untilAt: untilAt, throttleCount: 1, lastThrottledAt: lastAt}
			} else {
				if untilAt > row.untilAt {
					row.untilAt = untilAt
				}
				row.throttleCount++
				row.lastThrottledAt = lastAt
			}
		} else {
			var obsAt int64
			if len(args) > 3 {
				obsAt = argInt64(args, 3)
			}
			if row == nil {
				db.channelCooldown[key] = &fakeCooldownRow{untilAt: untilAt, lastObservedAt: obsAt}
			} else {
				if untilAt > row.untilAt {
					row.untilAt = untilAt
				}
				if obsAt > row.lastObservedAt {
					row.lastObservedAt = obsAt
				}
			}
		}
		return driver.RowsAffected(1), nil

	case strings.Contains(query, "DELETE FROM account_pacing_events"):
		id := argInt64(args, 0)
		cutoff := argInt64(args, 1)
		kept := db.pacingEvents[:0]
		for _, ev := range db.pacingEvents {
			if ev.accountID == id && ev.observedAt < cutoff {
				continue
			}
			kept = append(kept, ev)
		}
		db.pacingEvents = kept
		return driver.RowsAffected(1), nil

	case strings.Contains(query, "INSERT INTO account_pacing_events"):
		id := argInt64(args, 0)
		kind := argString(args, 1)
		obs := argInt64(args, 2)
		for i := range db.pacingEvents {
			if db.pacingEvents[i].accountID == id && db.pacingEvents[i].kind == kind && db.pacingEvents[i].observedAt == obs {
				db.pacingEvents[i].eventCount++
				return driver.RowsAffected(1), nil
			}
		}
		db.pacingEvents = append(db.pacingEvents, fakePacingEvent{
			accountID:  id,
			kind:       kind,
			observedAt: obs,
			eventCount: 1,
		})
		return driver.RowsAffected(1), nil

	default:
		return nil, fmt.Errorf("unexpected exec in canaryFakeDB: %s", query)
	}
}

func mustParseCanarySpecs(t *testing.T, raw string) map[int64]domain.CreationCadencePolicy {
	t.Helper()
	specs, err := domain.ParseCreationCanarySpecs(raw)
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs(%q): %v", raw, err)
	}
	return specs
}

// 1. Non-whitelisted accounts must resolve with zero DB queries and enforce default 23/h & 2m cadence.
func TestCreationCanaryPolicyNonWhitelistedDefaultsAndZeroQuery(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	db := newCanaryFakeDB(now)
	db.setAccount(10, true, now.Add(-100*time.Hour))
	s := db.newStore()
	defer s.db.Close()

	// Configure a canary for a different account (81), leaving 10 unconfigured.
	specs := mustParseCanarySpecs(t, "81:27+4@88s")
	s.SetCreationCanaryPolicies(specs)
	// Mutating caller map must not affect Store (deep copy).
	specs[10] = specs[81]

	db.resetQueryCount()
	got, err := s.ResolveEffectiveCreationPolicy(ctx, 10, now)
	if err != nil {
		t.Fatalf("ResolveEffectiveCreationPolicy: %v", err)
	}
	if !got.IsDefault() || got.HourlyLimit() != 23 {
		t.Fatalf("non-whitelisted account must get default 23/h policy, got %+v", got)
	}
	if db.getQueryCount() != 0 {
		t.Fatalf("non-whitelisted ResolveEffectiveCreationPolicy must make 0 DB queries, made %d", db.getQueryCount())
	}

	// Verify 23/h budget and 2m minimum interval on default account 10.
	base := now
	for i := 0; i < 23; i++ {
		ts := base.Add(time.Duration(i) * 2 * time.Minute)
		if err := s.ClaimAppleCreationAttempt(ctx, 10, ts); err != nil {
			t.Fatalf("default claim %d failed: %v", i, err)
		}
	}
	// 24th within the hour must be blocked until base + 1h.
	err = s.ClaimAppleCreationAttempt(ctx, 10, base.Add(46*time.Minute))
	var budgetErr *AppleCreationBudgetError
	if !errors.As(err, &budgetErr) {
		t.Fatalf("expected AppleCreationBudgetError on 24th claim, got %v", err)
	}
	if !budgetErr.Until.Equal(base.Add(time.Hour)) {
		t.Fatalf("expected wait until %v, got %v", base.Add(time.Hour), budgetErr.Until)
	}

	// Verify 2m min interval blocks at +90s for non-whitelisted account.
	db.setAccount(11, true, now.Add(-100*time.Hour))
	if err := s.ClaimAppleCreationAttempt(ctx, 11, base); err != nil {
		t.Fatalf("claim 11 first: %v", err)
	}
	err = s.ClaimAppleCreationAttempt(ctx, 11, base.Add(90*time.Second))
	if !errors.As(err, &budgetErr) || !budgetErr.Until.Equal(base.Add(2*time.Minute)) {
		t.Fatalf("expected 2m min-interval block for non-whitelisted account, got err=%v", err)
	}

	// Clearing policies via nil must fall back cleanly.
	s.SetCreationCanaryPolicies(nil)
	db.resetQueryCount()
	if p, err := s.ResolveEffectiveCreationPolicy(ctx, 81, now); err != nil || !p.IsDefault() || db.getQueryCount() != 0 {
		t.Fatalf("after clearing policies expected default with 0 queries, got p=%+v err=%v queries=%d", p, err, db.getQueryCount())
	}
}

// 2. All five dynamic anti-ban gates must fail closed to default when any single gate fails.
func TestCreationCanaryPolicyFiveAntiBanGatesFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	canarySpecs := mustParseCanarySpecs(t, "81:26+4@90s")
	wantCanary := canarySpecs[81]

	newHealthyStore := func() (*canaryFakeDB, *Store) {
		db := newCanaryFakeDB(now)
		db.setAccount(81, true, now.Add(-domain.MinCanaryAccountAge))
		s := db.newStore()
		s.SetCreationCanaryPolicies(canarySpecs)
		return db, s
	}

	t.Run("all_five_gates_pass_both_standalone_and_tx", func(t *testing.T) {
		db, s := newHealthyStore()
		defer s.db.Close()
		db.riskStates[81] = &fakeRiskStateRow{state: domain.RiskStateHealthy}
		db.selfHealStates[81] = "healthy"

		got, err := s.ResolveEffectiveCreationPolicy(ctx, 81, now)
		if err != nil {
			t.Fatalf("ResolveEffectiveCreationPolicy: %v", err)
		}
		if got != wantCanary {
			t.Fatalf("expected canary policy %+v, got %+v", wantCanary, got)
		}

		tx, err := s.beginAppleCreationBudgetTx(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer tx.Rollback()
		gotTx, err := s.resolveEffectiveCreationPolicyTx(ctx, tx, 81, now)
		if err != nil {
			t.Fatalf("resolveEffectiveCreationPolicyTx: %v", err)
		}
		if gotTx != wantCanary {
			t.Fatalf("expected tx canary policy %+v, got %+v", wantCanary, gotTx)
		}
	})

	cases := []struct {
		name  string
		setup func(db *canaryFakeDB)
	}{
		{
			name: "gate1_account_missing",
			setup: func(db *canaryFakeDB) {
				delete(db.accounts, 81)
			},
		},
		{
			name: "gate1_account_disabled",
			setup: func(db *canaryFakeDB) {
				db.accounts[81].enabled = false
			},
		},
		{
			name: "gate1_account_age_below_72h",
			setup: func(db *canaryFakeDB) {
				db.accounts[81].createdAt = timestamp(now.Add(-domain.MinCanaryAccountAge + time.Second))
			},
		},
		{
			name: "gate2_pacing_pinned_cautious",
			setup: func(db *canaryFakeDB) {
				db.pacingModes[81] = "pinned_cautious"
			},
		},
		{
			name: "gate2_pacing_cautious_from_recent_throttle",
			setup: func(db *canaryFakeDB) {
				db.pacingEvents = append(db.pacingEvents, fakePacingEvent{
					accountID:  81,
					kind:       "throttle",
					observedAt: timestamp(now.Add(-2 * time.Hour)),
					eventCount: 1,
				})
			},
		},
		{
			name: "gate2_pacing_cooldown_from_two_throttles",
			setup: func(db *canaryFakeDB) {
				db.pacingEvents = append(db.pacingEvents, fakePacingEvent{
					accountID:  81,
					kind:       "throttle",
					observedAt: timestamp(now.Add(-2 * time.Hour)),
					eventCount: 2,
				})
			},
		},
		{
			name: "gate3_risk_frozen_locked",
			setup: func(db *canaryFakeDB) {
				future := now.Add(2 * time.Hour)
				db.riskStates[81] = &fakeRiskStateRow{state: domain.RiskStateFrozenLocked, frozenUntil: &future}
			},
		},
		{
			name: "gate3_risk_healthy_but_frozen_until_future",
			setup: func(db *canaryFakeDB) {
				future := now.Add(time.Minute)
				db.riskStates[81] = &fakeRiskStateRow{state: domain.RiskStateHealthy, frozenUntil: &future}
			},
		},
		{
			name: "gate3_risk_auto_disabled",
			setup: func(db *canaryFakeDB) {
				db.riskStates[81] = &fakeRiskStateRow{state: domain.RiskStateHealthy, autoDisabled: true}
			},
		},
		{
			name: "gate4_self_heal_quarantined",
			setup: func(db *canaryFakeDB) {
				db.selfHealStates[81] = "quarantined"
			},
		},
		{
			name: "gate4_self_heal_probing",
			setup: func(db *canaryFakeDB) {
				db.selfHealStates[81] = "probing"
			},
		},
		{
			name: "gate5_account_cooldown_active",
			setup: func(db *canaryFakeDB) {
				db.cooldowns[81] = &fakeCooldownRow{untilAt: timestamp(now.Add(10 * time.Minute))}
			},
		},
		{
			name: "gate5_account_throttled_within_24h",
			setup: func(db *canaryFakeDB) {
				db.cooldowns[81] = &fakeCooldownRow{
					untilAt:         timestamp(now.Add(-2 * time.Hour)),
					throttleCount:   1,
					lastThrottledAt: timestamp(now.Add(-23 * time.Hour)),
				}
			},
		},
		{
			name: "gate5_channel_cooldown_active",
			setup: func(db *canaryFakeDB) {
				db.channelCooldown[fakeChannelKey{accountID: 81, channel: icloudWebCreationChannel}] = &fakeCooldownRow{
					untilAt: timestamp(now.Add(5 * time.Minute)),
				}
			},
		},
		{
			name: "gate5_channel_throttled_within_24h",
			setup: func(db *canaryFakeDB) {
				db.channelCooldown[fakeChannelKey{accountID: 81, channel: appleAccountCreationChannel}] = &fakeCooldownRow{
					untilAt:         timestamp(now.Add(-time.Hour)),
					throttleCount:   1,
					lastThrottledAt: timestamp(now.Add(-20 * time.Hour)),
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, s := newHealthyStore()
			defer s.db.Close()
			tc.setup(db)

			got, err := s.ResolveEffectiveCreationPolicy(ctx, 81, now)
			if err != nil {
				t.Fatalf("ResolveEffectiveCreationPolicy: %v", err)
			}
			if !got.IsDefault() {
				t.Fatalf("%s: expected fail-closed default policy, got %+v", tc.name, got)
			}

			tx, err := s.beginAppleCreationBudgetTx(ctx)
			if err != nil {
				t.Fatalf("begin tx: %v", err)
			}
			defer tx.Rollback()
			gotTx, err := s.resolveEffectiveCreationPolicyTx(ctx, tx, 81, now)
			if err != nil {
				t.Fatalf("resolveEffectiveCreationPolicyTx: %v", err)
			}
			if !gotTx.IsDefault() {
				t.Fatalf("%s: expected tx fail-closed default policy, got %+v", tc.name, gotTx)
			}
		})
	}

	t.Run("expired_cooldown_over_24h_ago_re_enables_canary", func(t *testing.T) {
		db, s := newHealthyStore()
		defer s.db.Close()
		past := now.Add(-25 * time.Hour)
		db.riskStates[81] = &fakeRiskStateRow{state: domain.RiskStateHealthy, frozenUntil: &past}
		db.cooldowns[81] = &fakeCooldownRow{
			untilAt:         timestamp(now.Add(-24 * time.Hour)),
			throttleCount:   2,
			lastThrottledAt: timestamp(now.Add(-24*time.Hour - time.Second)),
		}
		db.channelCooldown[fakeChannelKey{accountID: 81, channel: icloudWebCreationChannel}] = &fakeCooldownRow{
			untilAt:         timestamp(now.Add(-24 * time.Hour)),
			throttleCount:   1,
			lastThrottledAt: timestamp(now.Add(-25 * time.Hour)),
		}
		got, err := s.ResolveEffectiveCreationPolicy(ctx, 81, now)
		if err != nil {
			t.Fatalf("ResolveEffectiveCreationPolicy: %v", err)
		}
		if got != wantCanary {
			t.Fatalf("expected canary restored once >24h past throttle & cooldown expiry, got %+v", got)
		}
	})

	t.Run("observed_cooldown_expired_within_24h_keeps_conservative_fallback", func(t *testing.T) {
		_, s := newHealthyStore()
		defer s.db.Close()
		// Record an observe-only manual channel cooldown (last_throttled_at == 0).
		if err := s.RecordObservedAppleChannelCooldown(ctx, 81, icloudWebCreationChannel, now.Add(time.Hour)); err != nil {
			t.Fatalf("RecordObservedAppleChannelCooldown: %v", err)
		}
		// 2h later: cooldown itself expired 1h ago, but still within 24h -> must stay default.
		afterExpiry := now.Add(2 * time.Hour)
		got, err := s.ResolveEffectiveCreationPolicy(ctx, 81, afterExpiry)
		if err != nil {
			t.Fatalf("ResolveEffectiveCreationPolicy after expiry: %v", err)
		}
		if !got.IsDefault() {
			t.Fatalf("expected conservative default within 24h after observe-only cooldown expiry, got %+v", got)
		}
		// 25h later (24h after cooldown expiry): canary becomes eligible again.
		afterFullDay := now.Add(25 * time.Hour)
		got, err = s.ResolveEffectiveCreationPolicy(ctx, 81, afterFullDay)
		if err != nil {
			t.Fatalf("ResolveEffectiveCreationPolicy after 24h: %v", err)
		}
		if got != wantCanary {
			t.Fatalf("expected canary restored 24h after observe-only cooldown expiry, got %+v", got)
		}
	})

	t.Run("claim_rechecks_pacing_pinned_cautious_inside_tx_lock", func(t *testing.T) {
		db, s := newHealthyStore()
		defer s.db.Close()
		// First claim under healthy canary policy (90s interval).
		if err := s.ClaimAppleCreationAttempt(ctx, 81, now); err != nil {
			t.Fatalf("initial canary claim: %v", err)
		}
		// Simulate concurrent SetAccountPacing(pinned_cautious) taking effect before the next claim's lock check.
		db.pacingModes[81] = "pinned_cautious"
		var budgetErr *AppleCreationBudgetError
		err := s.ClaimAppleCreationAttempt(ctx, 81, now.Add(95*time.Second))
		if !errors.As(err, &budgetErr) || !budgetErr.Until.Equal(now.Add(2*time.Minute)) {
			t.Fatalf("expected locked tx re-check to downgrade to default 2m min interval, got err=%v", err)
		}
		// The default cap allows four web claims without the candidate half-hour restriction.
		for i := 0; i < 4; i++ {
			if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, icloudWebCreationChannel, now.Add(time.Duration(i)*2*time.Minute)); err != nil {
				t.Fatalf("default web claim %d under pinned_cautious: %v", i, err)
			}
		}
		if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, icloudWebCreationChannel, now.Add(10*time.Minute)); !errors.As(err, &budgetErr) {
			t.Fatalf("expected 5th web claim blocked by downgraded default 4/h cap under pinned_cautious, got err=%v", err)
		}
	})
}

// 3. Canary 30m rolling window and 100s ChannelMinGap must block before boundary and pass at boundary.
func TestCreationCanaryChannelHalfHourWindowAndMinGap(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	db := newCanaryFakeDB(now)
	db.setAccount(81, true, now.Add(-96*time.Hour))
	s := db.newStore()
	defer s.db.Close()

	s.SetCreationCanaryPolicies(mustParseCanarySpecs(t, "81:26+4@90s"))

	// Global budget uses canary 90s min interval (not default 120s).
	if err := s.ClaimAppleCreationAttempt(ctx, 81, now); err != nil {
		t.Fatalf("global claim 1: %v", err)
	}
	var budgetErr *AppleCreationBudgetError
	if err := s.ClaimAppleCreationAttempt(ctx, 81, now.Add(89*time.Second)); !errors.As(err, &budgetErr) || !budgetErr.Until.Equal(now.Add(90*time.Second)) {
		t.Fatalf("expected 90s global canary min-interval block, got err=%v", err)
	}
	if err := s.ClaimAppleCreationAttempt(ctx, 81, now.Add(90*time.Second)); err != nil {
		t.Fatalf("expected global claim allowed at +90s, got %v", err)
	}

	// Probe budget must keep original default limits (2m min interval) even for canary account.
	if err := s.ClaimAppleCreationProbe(ctx, 81, now); err != nil {
		t.Fatalf("probe claim 1: %v", err)
	}
	if err := s.ClaimAppleCreationProbe(ctx, 81, now.Add(90*time.Second)); !errors.As(err, &budgetErr) || !budgetErr.Until.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("probe must remain on default 2m interval, got err=%v", err)
	}

	// ChannelMinGap = 100s on icloud_web.
	t0 := now
	if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, icloudWebCreationChannel, t0); err != nil {
		t.Fatalf("web claim 1: %v", err)
	}
	if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, icloudWebCreationChannel, t0.Add(99*time.Second)); !errors.As(err, &budgetErr) {
		t.Fatalf("expected ChannelMinGap 100s block at +99s, got %v", err)
	} else if !budgetErr.Until.Equal(t0.Add(100 * time.Second)) {
		t.Fatalf("expected ChannelMinGap wait until %v, got %v", t0.Add(100*time.Second), budgetErr.Until)
	}

	// Claim #2 reaches the web half-hour limit.
	if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, icloudWebCreationChannel, t0.Add(100*time.Second)); err != nil {
		t.Fatalf("web claim 2 at +100s: %v", err)
	}
	if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, icloudWebCreationChannel, t0.Add(200*time.Second)); !errors.As(err, &budgetErr) || !budgetErr.Until.Equal(t0.Add(30*time.Minute)) {
		t.Fatalf("expected web claim 3 at +200s to wait until +30m: %v", err)
	}

	// Claim #4 at +10m (well past 100s min gap) must be blocked by 30m rolling window until t0+30m.
	if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, icloudWebCreationChannel, t0.Add(10*time.Minute)); !errors.As(err, &budgetErr) {
		t.Fatalf("expected 30m rolling window block on 4th web claim, got %v", err)
	} else if !budgetErr.Until.Equal(t0.Add(30 * time.Minute)) {
		t.Fatalf("expected 30m window wait until %v, got %v", t0.Add(30*time.Minute), budgetErr.Until)
	}

	// WebOnly context on canary must also enforce WebHalfHour=2.
	webOnlyCtx := domain.WithWebOnlyCreation(ctx)
	if err := s.ClaimAppleChannelCreationAttempt(webOnlyCtx, 81, icloudWebCreationChannel, t0.Add(29*time.Minute+59*time.Second)); !errors.As(err, &budgetErr) || !budgetErr.Until.Equal(t0.Add(30*time.Minute)) {
		t.Fatalf("expected web-only canary 30m window block at +29m59s, got err=%v", err)
	}

	// At t0 + 30m, oldest attempt leaves the 30m window and claim succeeds.
	if err := s.ClaimAppleChannelCreationAttempt(webOnlyCtx, 81, icloudWebCreationChannel, t0.Add(30*time.Minute)); err != nil {
		t.Fatalf("expected web claim to pass once 30m window rolls at +30m, got %v", err)
	}

	// Verify apple_account canary 30m cap and 100s ChannelMinGap.
	for i := 0; i < 14; i++ {
		ts := t0.Add(time.Duration(i) * 100 * time.Second)
		if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, appleAccountCreationChannel, ts); err != nil {
			t.Fatalf("apple_account canary claim %d failed: %v", i, err)
		}
	}
	// The 15th claim must wait until t0 + 30m.
	if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, appleAccountCreationChannel, t0.Add(14*100*time.Second)); !errors.As(err, &budgetErr) || !budgetErr.Until.Equal(t0.Add(30*time.Minute)) {
		t.Fatalf("expected apple_account 30m cap wait until %v, got err=%v", t0.Add(30*time.Minute), err)
	}
	if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, appleAccountCreationChannel, t0.Add(30*time.Minute)); err != nil {
		t.Fatalf("expected apple_account 15th claim to pass at +30m, got %v", err)
	}
}

// 4. ObserveAppleCreationAttempt and ObserveAppleChannelCreationAttempt are idempotent and visible to Claim*.
func TestObserveCreationAttemptsIdempotentAndVisibleToClaims(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	db := newCanaryFakeDB(now)
	db.setAccount(81, true, now.Add(-96*time.Hour))
	s := db.newStore()
	defer s.db.Close()
	s.SetCreationCanaryPolicies(mustParseCanarySpecs(t, "81:26+4@90s"))

	// Invalid inputs / non-budget channel are safe no-ops.
	if err := s.ObserveAppleCreationAttempt(ctx, 0, now); err != nil {
		t.Fatalf("invalid account observe should no-op: %v", err)
	}
	if err := s.ObserveAppleCreationAttempt(ctx, 81, time.Time{}); err != nil {
		t.Fatalf("zero time observe should no-op: %v", err)
	}
	if err := s.ObserveAppleChannelCreationAttempt(ctx, 81, "native", now); err != nil {
		t.Fatalf("unknown channel observe should no-op: %v", err)
	}

	// Observe global attempt twice at identical timestamp -> idempotent (1 row).
	if err := s.ObserveAppleCreationAttempt(ctx, 81, now); err != nil {
		t.Fatalf("ObserveAppleCreationAttempt 1: %v", err)
	}
	if err := s.ObserveAppleCreationAttempt(ctx, 81, now); err != nil {
		t.Fatalf("ObserveAppleCreationAttempt 2 (idempotent): %v", err)
	}
	if len(db.attempts[81]) != 1 {
		t.Fatalf("expected 1 deduplicated attempt row, got %d", len(db.attempts[81]))
	}
	// Subsequent ClaimAppleCreationAttempt must see observed timestamp and enforce minInterval=90s.
	var budgetErr *AppleCreationBudgetError
	if err := s.ClaimAppleCreationAttempt(ctx, 81, now.Add(45*time.Second)); !errors.As(err, &budgetErr) || !budgetErr.Until.Equal(now.Add(90*time.Second)) {
		t.Fatalf("expected ClaimAppleCreationAttempt to observe 90s min-interval from Observe*, got err=%v", err)
	}

	// Observe channel attempt twice at identical timestamp -> idempotent and visible to ClaimAppleChannelCreationAttempt.
	if err := s.ObserveAppleChannelCreationAttempt(ctx, 81, appleAccountCreationChannel, now); err != nil {
		t.Fatalf("ObserveAppleChannelCreationAttempt 1: %v", err)
	}
	if err := s.ObserveAppleChannelCreationAttempt(ctx, 81, appleAccountCreationChannel, now); err != nil {
		t.Fatalf("ObserveAppleChannelCreationAttempt 2 (idempotent): %v", err)
	}
	if len(db.channelAttempts[fakeChannelKey{accountID: 81, channel: appleAccountCreationChannel}]) != 1 {
		t.Fatalf("expected 1 deduplicated channel attempt row")
	}
	if err := s.ClaimAppleChannelCreationAttempt(ctx, 81, appleAccountCreationChannel, now.Add(60*time.Second)); !errors.As(err, &budgetErr) || !budgetErr.Until.Equal(now.Add(100*time.Second)) {
		t.Fatalf("expected ClaimAppleChannelCreationAttempt to enforce ChannelMinGap=100s from Observe*, got err=%v", err)
	}
}

// 5. RecordObservedAppleChannelCooldown advances until_at with zero pacing/throttle pollution,
// and a subsequent real PauseAppleChannelCreation still counts throttle_count=1.
func TestObserveChannelCooldownZeroPollutionAndRealPauseCountsFirst(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	db := newCanaryFakeDB(now)
	db.setAccount(81, true, now.Add(-96*time.Hour))
	s := db.newStore()
	defer s.db.Close()

	key := fakeChannelKey{accountID: 81, channel: icloudWebCreationChannel}
	observedUntil := now.Add(45 * time.Minute)
	if err := s.RecordObservedAppleChannelCooldown(ctx, 81, icloudWebCreationChannel, observedUntil); err != nil {
		t.Fatalf("RecordObservedAppleChannelCooldown 1: %v", err)
	}
	// Earlier deadline must not shorten existing cooldown.
	if err := s.RecordObservedAppleChannelCooldown(ctx, 81, icloudWebCreationChannel, now.Add(15*time.Minute)); err != nil {
		t.Fatalf("RecordObservedAppleChannelCooldown shorter: %v", err)
	}
	row := db.channelCooldown[key]
	if row == nil {
		t.Fatalf("expected channel cooldown row to exist")
	}
	if row.untilAt != timestamp(observedUntil) || row.throttleCount != 0 || row.lastThrottledAt != 0 {
		t.Fatalf("observed cooldown must advance only until_at with zero counters, got %+v", row)
	}
	if got := db.pacingEventTotal(81, "throttle"); got != 0 {
		t.Fatalf("observed cooldown must record 0 pacing throttle events, got %d", got)
	}

	// Real background throttle 2m later must NOT be misclassified as duplicate because last_throttled_at==0.
	tReal := now.Add(2 * time.Minute)
	db.setNow(tReal)
	if err := s.PauseAppleChannelCreation(ctx, 81, icloudWebCreationChannel, tReal.Add(30*time.Minute)); err != nil {
		t.Fatalf("PauseAppleChannelCreation after observed cooldown: %v", err)
	}
	row = db.channelCooldown[key]
	wantUntil := tReal.Add(time.Hour) // n=1 -> 1h backoff (> 30m requested and > observed 45m).
	if row.untilAt != timestamp(wantUntil) {
		t.Fatalf("expected first real pause backoff to %v, got %v", wantUntil, timeFromTimestamp(row.untilAt))
	}
	if row.throttleCount != 1 {
		t.Fatalf("expected throttle_count=1 after first real pause, got %d", row.throttleCount)
	}
	if row.lastThrottledAt != timestamp(tReal) {
		t.Fatalf("expected last_throttled_at=%v, got %v", tReal, timeFromTimestamp(row.lastThrottledAt))
	}
	if got := db.pacingEventTotal(81, "throttle"); got != 1 {
		t.Fatalf("expected 1 pacing throttle event after first real pause, got %d", got)
	}
}

// 6. Deduplicated 24h exponential backoff (1h -> 3h -> 6h) and 5m/active-cooldown duplicate suppression.
func TestPauseCreationExponentialBackoffAndDedup(t *testing.T) {
	ctx := context.Background()

	t.Run("account_pause_1h_3h_6h_and_dedup", func(t *testing.T) {
		t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
		db := newCanaryFakeDB(t0)
		db.setAccount(81, true, t0.Add(-96*time.Hour))
		s := db.newStore()
		defer s.db.Close()

		// 1st throttle -> 1h backoff, throttle_count=1.
		if err := s.PauseAppleCreation(ctx, 81, t0.Add(20*time.Minute)); err != nil {
			t.Fatalf("1st PauseAppleCreation: %v", err)
		}
		row := db.cooldowns[81]
		if row.untilAt != timestamp(t0.Add(time.Hour)) || row.throttleCount != 1 || db.pacingEventTotal(81, "throttle") != 1 {
			t.Fatalf("after 1st throttle: row=%+v events=%d", row, db.pacingEventTotal(81, "throttle"))
		}

		// Duplicate wave at +2m (within active cooldown & 5m window) with longer explicit deadline:
		// must extend until_at without incrementing throttle_count or recording another pacing event.
		db.setNow(t0.Add(2 * time.Minute))
		extendedUntil := t0.Add(90 * time.Minute)
		if err := s.PauseAppleCreation(ctx, 81, extendedUntil); err != nil {
			t.Fatalf("duplicate PauseAppleCreation: %v", err)
		}
		row = db.cooldowns[81]
		if row.untilAt != timestamp(extendedUntil) || row.throttleCount != 1 || row.lastThrottledAt != timestamp(t0) || db.pacingEventTotal(81, "throttle") != 1 {
			t.Fatalf("duplicate wave must only extend until_at: row=%+v events=%d", row, db.pacingEventTotal(81, "throttle"))
		}

		// 2nd distinct throttle after cooldown expires (+91m) -> n=2 -> 3h backoff, throttle_count=2.
		t2 := t0.Add(91 * time.Minute)
		db.setNow(t2)
		if err := s.PauseAppleCreation(ctx, 81, t2.Add(time.Hour)); err != nil {
			t.Fatalf("2nd PauseAppleCreation: %v", err)
		}
		row = db.cooldowns[81]
		if row.untilAt != timestamp(t2.Add(3*time.Hour)) || row.throttleCount != 2 || db.pacingEventTotal(81, "throttle") != 2 {
			t.Fatalf("after 2nd throttle expected 3h backoff: row=%+v events=%d", row, db.pacingEventTotal(81, "throttle"))
		}

		// 3rd distinct throttle after 3h cooldown expires -> n=3 -> 6h backoff, throttle_count=3.
		t3 := t2.Add(3*time.Hour + time.Minute)
		db.setNow(t3)
		if err := s.PauseAppleCreation(ctx, 81, t3.Add(time.Hour)); err != nil {
			t.Fatalf("3rd PauseAppleCreation: %v", err)
		}
		row = db.cooldowns[81]
		if row.untilAt != timestamp(t3.Add(6*time.Hour)) || row.throttleCount != 3 || db.pacingEventTotal(81, "throttle") != 3 {
			t.Fatalf("after 3rd throttle expected 6h backoff: row=%+v events=%d", row, db.pacingEventTotal(81, "throttle"))
		}

		// After >24h from all prior throttles, backoff resets to 1h while cumulative throttle_count keeps growing (for AccountROI).
		t4 := t3.Add(25 * time.Hour)
		db.setNow(t4)
		if err := s.PauseAppleCreation(ctx, 81, t4.Add(15*time.Minute)); err != nil {
			t.Fatalf("post-24h PauseAppleCreation: %v", err)
		}
		row = db.cooldowns[81]
		if row.untilAt != timestamp(t4.Add(time.Hour)) || row.throttleCount != 4 {
			t.Fatalf("post-24h expected 1h reset and cumulative throttle_count=4, got row=%+v", row)
		}
	})

	t.Run("channel_pause_1h_3h_6h_and_5m_dedup", func(t *testing.T) {
		t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
		db := newCanaryFakeDB(t0)
		db.setAccount(81, true, t0.Add(-96*time.Hour))
		s := db.newStore()
		defer s.db.Close()

		key := fakeChannelKey{accountID: 81, channel: appleAccountCreationChannel}
		// 1st channel throttle -> 1h.
		if err := s.PauseAppleChannelCreation(ctx, 81, appleAccountCreationChannel, t0.Add(time.Hour)); err != nil {
			t.Fatalf("1st PauseAppleChannelCreation: %v", err)
		}
		if row := db.channelCooldown[key]; row.untilAt != timestamp(t0.Add(time.Hour)) || row.throttleCount != 1 {
			t.Fatalf("1st channel pause mismatch: %+v", row)
		}

		// Simulate short/expired until_at but still within 5m of last_throttled_at -> still suppressed as duplicate!
		db.channelCooldown[key].untilAt = timestamp(t0.Add(time.Minute))
		db.setNow(t0.Add(4 * time.Minute))
		if err := s.PauseAppleChannelCreation(ctx, 81, appleAccountCreationChannel, t0.Add(30*time.Minute)); err != nil {
			t.Fatalf("5m dedup PauseAppleChannelCreation: %v", err)
		}
		if row := db.channelCooldown[key]; row.untilAt != timestamp(t0.Add(30*time.Minute)) || row.throttleCount != 1 || db.pacingEventTotal(81, "throttle") != 1 {
			t.Fatalf("5m window duplicate must not bump throttle_count/events: row=%+v events=%d", row, db.pacingEventTotal(81, "throttle"))
		}

		// 2nd distinct channel throttle (+31m) -> 3h.
		t2 := t0.Add(31 * time.Minute)
		db.setNow(t2)
		if err := s.PauseAppleChannelCreation(ctx, 81, appleAccountCreationChannel, t2.Add(time.Hour)); err != nil {
			t.Fatalf("2nd PauseAppleChannelCreation: %v", err)
		}
		if row := db.channelCooldown[key]; row.untilAt != timestamp(t2.Add(3*time.Hour)) || row.throttleCount != 2 {
			t.Fatalf("2nd channel pause expected 3h backoff & count=2: %+v", row)
		}

		// 3rd distinct channel throttle (+3h1m) -> 6h.
		t3 := t2.Add(3*time.Hour + time.Minute)
		db.setNow(t3)
		if err := s.PauseAppleChannelCreation(ctx, 81, appleAccountCreationChannel, t3.Add(time.Hour)); err != nil {
			t.Fatalf("3rd PauseAppleChannelCreation: %v", err)
		}
		if row := db.channelCooldown[key]; row.untilAt != timestamp(t3.Add(6*time.Hour)) || row.throttleCount != 3 {
			t.Fatalf("3rd channel pause expected 6h backoff & count=3: %+v", row)
		}
	})
}

func TestWarmupExemptionUnlocksGate1AndInspectPolicyReasons(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	db := newCanaryFakeDB(now)
	createdAt := now.Add(-28 * time.Hour)
	db.setAccount(96, true, createdAt)
	db.setAccount(78, true, now.Add(-105*time.Hour))
	s := db.newStore()
	defer s.db.Close()

	mature := domain.DefaultMatureCreationCadencePolicy()
	s.SetDefaultMatureCreationPolicy(&mature)
	ctx := context.Background()

	// 1. Young (<72h) and not exempt -> held back with young_account + createdAt+72h recoverAt.
	res, err := s.InspectEffectiveCreationPolicy(ctx, 96, now)
	if err != nil {
		t.Fatalf("InspectEffectiveCreationPolicy(young): %v", err)
	}
	wantUnlock := createdAt.Add(domain.MinCanaryAccountAge).UTC()
	if res.Policy.HourlyLimit() != 23 || res.Reason != CreationPolicyReasonYoungAccount || res.RecoverAt == nil || !res.RecoverAt.Equal(wantUnlock) {
		t.Fatalf("young account expected 23/h young_account recoverAt=%v, got %+v", wantUnlock, res)
	}

	// 2. Granting warmup exemption unlocks Gate 1 for healthy <72h account -> 30/h mature_optimal!
	db.mu.Lock()
	db.warmupExempt[96] = true
	db.mu.Unlock()
	res, err = s.InspectEffectiveCreationPolicy(ctx, 96, now)
	if err != nil {
		t.Fatalf("InspectEffectiveCreationPolicy(exempt): %v", err)
	}
	if res.Policy.HourlyLimit() != 30 || res.Reason != CreationPolicyReasonMatureOptimal || res.RecoverAt != nil {
		t.Fatalf("exempt healthy young account expected 30/h mature_optimal, got %+v", res)
	}

	// 3. Even when warmup-exempt, recent cooldown (Gate 5) MUST still hold back to 23/h with exact +24h recoverAt.
	throttledAt := now.Add(-13 * time.Hour)
	db.mu.Lock()
	db.channelCooldown[fakeChannelKey{accountID: 96, channel: appleAccountCreationChannel}] = &fakeCooldownRow{
		untilAt:         timestamp(throttledAt.Add(time.Hour)),
		throttleCount:   1,
		lastThrottledAt: timestamp(throttledAt),
	}
	db.mu.Unlock()
	res, err = s.InspectEffectiveCreationPolicy(ctx, 96, now)
	if err != nil {
		t.Fatalf("InspectEffectiveCreationPolicy(cooldown): %v", err)
	}
	wantCooldownRecover := throttledAt.Add(appleCreationDayWindow).UTC()
	if res.Policy.HourlyLimit() != 23 || res.Reason != CreationPolicyReasonRecentCooldown || res.RecoverAt == nil || !res.RecoverAt.Equal(wantCooldownRecover) {
		t.Fatalf("exempt account with recent cooldown expected 23/h recent_cooldown recoverAt=%v, got %+v", wantCooldownRecover, res)
	}

	// 4. Risk frozen & self-heal isolated return dedicated reasons on mature account #78.
	freezeUntil := now.Add(6 * time.Hour)
	db.mu.Lock()
	db.riskStates[78] = &fakeRiskStateRow{state: domain.RiskStateHealthy, frozenUntil: &freezeUntil}
	db.mu.Unlock()
	res, err = s.InspectEffectiveCreationPolicy(ctx, 78, now)
	if err != nil {
		t.Fatalf("InspectEffectiveCreationPolicy(risk): %v", err)
	}
	if res.Policy.HourlyLimit() != 23 || res.Reason != CreationPolicyReasonRiskBlocked || res.RecoverAt == nil || !res.RecoverAt.Equal(freezeUntil) {
		t.Fatalf("risk frozen account expected risk_blocked recoverAt=%v, got %+v", freezeUntil, res)
	}

	db.mu.Lock()
	delete(db.riskStates, 78)
	db.selfHealStates[78] = "isolated"
	db.mu.Unlock()
	res, err = s.InspectEffectiveCreationPolicy(ctx, 78, now)
	if err != nil {
		t.Fatalf("InspectEffectiveCreationPolicy(self_heal): %v", err)
	}
	if res.Policy.HourlyLimit() != 23 || res.Reason != CreationPolicyReasonSelfHealIsolated {
		t.Fatalf("self-heal isolated account expected self_heal_isolated, got %+v", res)
	}
}
