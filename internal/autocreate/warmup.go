package autocreate

import (
	"context"
	"time"

	"icloud-api/internal/domain"
)

// WarmupLimitProvider resolves an account's automatic creation warmup status.
// It applies strictly to background automatic scheduling and never restricts
// manual alias creation.
type WarmupLimitProvider interface {
	AccountWarmupStatus(ctx context.Context, accountID int64) (domain.AccountWarmupStatus, error)
}

type recentCreationCounter interface {
	CountRecentAliasCreations(ctx context.Context, accountID int64, since, now time.Time) (int, error)
}

// WithWarmupProvider configures an optional WarmupLimitProvider on Manager.
func WithWarmupProvider(provider WarmupLimitProvider) Option {
	return func(m *Manager) error {
		m.SetWarmupProvider(provider)
		return nil
	}
}

// SetWarmupProvider attaches or clears the optional account warmup provider
// without changing the New constructor signature.
func (m *Manager) SetWarmupProvider(provider WarmupLimitProvider) {
	if m == nil {
		return
	}
	m.warmupMu.Lock()
	m.warmupProvider = provider
	m.warmupMu.Unlock()
}

func (m *Manager) getWarmupProvider() WarmupLimitProvider {
	if m == nil {
		return nil
	}
	m.warmupMu.RLock()
	provider := m.warmupProvider
	m.warmupMu.RUnlock()
	return provider
}

func warmupGapForStatus(status domain.AccountWarmupStatus) (hourlyLimit int, gap time.Duration, active bool) {
	if status.Exempt || status.HourlyLimit <= 0 || status.HourlyLimit >= CreationsPerCycle {
		return 0, 0, false
	}
	gap = max(MinimumInterval, time.Hour/time.Duration(status.HourlyLimit))
	return status.HourlyLimit, gap, true
}

func (m *Manager) resolveWarmupLimit(ctx context.Context, accountID int64) (hourlyLimit int, gap time.Duration, active bool) {
	provider := m.getWarmupProvider()
	if provider == nil {
		return 0, 0, false
	}
	status, err := provider.AccountWarmupStatus(ctx, accountID)
	if err != nil {
		if m.logger != nil {
			m.logger.Warn("read account warmup status failed, falling back to standard cadence",
				"account_id", accountID,
				"error", err,
			)
		}
		return 0, 0, false
	}
	return warmupGapForStatus(status)
}

func (m *Manager) clearWarmupWindow(accountID int64) {
	if m == nil || accountID < 1 {
		return
	}
	m.warmupMu.Lock()
	delete(m.warmupRecent, accountID)
	m.warmupMu.Unlock()
}

func (m *Manager) recordWarmupCreation(accountID int64, at time.Time) {
	if m == nil || accountID < 1 {
		return
	}
	at = at.UTC()
	cutoff := at.Add(-time.Hour)
	m.warmupMu.Lock()
	defer m.warmupMu.Unlock()
	if m.warmupRecent == nil {
		m.warmupRecent = make(map[int64][]time.Time)
	}
	existing := m.warmupRecent[accountID]
	kept := existing[:0]
	for _, ts := range existing {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, at)
	m.warmupRecent[accountID] = kept
}

func (m *Manager) recentWarmupWindow(accountID int64, now time.Time) (count int, oldest time.Time) {
	if m == nil || accountID < 1 {
		return 0, time.Time{}
	}
	cutoff := now.UTC().Add(-time.Hour)
	m.warmupMu.Lock()
	defer m.warmupMu.Unlock()
	existing := m.warmupRecent[accountID]
	if len(existing) == 0 {
		return 0, time.Time{}
	}
	kept := existing[:0]
	for _, ts := range existing {
		if ts.After(cutoff) {
			kept = append(kept, ts)
			if oldest.IsZero() || ts.Before(oldest) {
				oldest = ts
			}
		}
	}
	if len(kept) == 0 {
		delete(m.warmupRecent, accountID)
		return 0, time.Time{}
	}
	m.warmupRecent[accountID] = kept
	return len(kept), oldest
}

// applyWarmupToPlan shifts a claimed schedule's next deadline forward when the
// account is in an active warmup stage while preserving the relative jitter
// spacing of remaining slots so graduation/exemption restores full speed
// immediately without a stretched tail.
func (m *Manager) applyWarmupToPlan(ctx context.Context, accountID int64, planned []time.Time, attemptedAt time.Time) {
	if len(planned) == 0 {
		return
	}
	_, gap, active := m.resolveWarmupLimit(ctx, accountID)
	if !active || gap <= MinimumInterval {
		return
	}
	earliest := attemptedAt.UTC().Add(gap)
	if planned[0].Before(earliest) {
		shift := earliest.Sub(planned[0])
		for i := range planned {
			planned[i] = planned[i].Add(shift)
		}
	}
}

func (m *Manager) deferForWarmup(ctx context.Context, schedule domain.AliasCreationSchedule, now time.Time) (bool, error) {
	hourlyLimit, gap, active := m.resolveWarmupLimit(ctx, schedule.AccountID)
	if !active {
		m.clearWarmupWindow(schedule.AccountID)
		return false, nil
	}
	nowUTC := now.UTC()
	var earliest time.Time
	if schedule.LastAttemptedAt != nil {
		gapEarliest := schedule.LastAttemptedAt.UTC().Add(gap)
		if gapEarliest.After(nowUTC) {
			earliest = gapEarliest
		}
	}
	memCount, oldestMem := m.recentWarmupWindow(schedule.AccountID, nowUTC)
	recentCount := memCount
	if counter, ok := m.repo.(recentCreationCounter); ok {
		since := nowUTC.Add(-time.Hour).Add(time.Nanosecond)
		dbCount, err := counter.CountRecentAliasCreations(ctx, schedule.AccountID, since, nowUTC)
		if err != nil {
			if m.logger != nil {
				m.logger.Warn("count recent alias creations for warmup failed, using in-memory window",
					"account_id", schedule.AccountID,
					"error", err,
				)
			}
		} else if dbCount > recentCount {
			recentCount = dbCount
		}
	}
	if recentCount >= hourlyLimit {
		var windowEarliest time.Time
		if memCount >= hourlyLimit && !oldestMem.IsZero() {
			windowEarliest = oldestMem.UTC().Add(time.Hour)
		} else {
			windowEarliest = nowUTC.Add(gap)
		}
		if windowEarliest.After(earliest) {
			earliest = windowEarliest
		}
	}
	if earliest.IsZero() || !nowUTC.Before(earliest) {
		return false, nil
	}
	expected := schedule.NextRunAt.UTC()
	planned, err := m.shiftCurrentPlan(schedule, expected, earliest)
	if err != nil {
		return true, err
	}
	if _, err := m.repo.RescheduleAliasCreation(ctx, schedule.AccountID, expected, planned, nowUTC); err != nil {
		return true, err
	}
	if m.logger != nil && len(planned) > 0 {
		m.logger.Debug("deferred automatic alias creation slot for account warmup",
			"account_id", schedule.AccountID,
			"hourly_limit", hourlyLimit,
			"warmup_gap", gap.String(),
			"next_run_at", planned[0].UTC().Format(time.RFC3339),
		)
	}
	return true, nil
}
