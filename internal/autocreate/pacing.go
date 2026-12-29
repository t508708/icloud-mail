package autocreate

import (
	"context"
	"errors"
	"net/http"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

type pacingRepository interface {
	AccountPacingInterval(context.Context, int64, time.Duration, time.Time) (time.Duration, *time.Time, error)
}

func (m *Manager) observePacing503(ctx context.Context, id int64, err error) {
	var upstream *apple.Error
	var observed interface{ PacingObserved() bool }
	if !errors.As(err, &upstream) || upstream.StatusCode != http.StatusServiceUnavailable || apple.IsRateLimited(err) || errors.As(err, &observed) && observed.PacingObserved() {
		return
	}
	if repo, ok := m.repo.(interface {
		RecordAccountPacingThrottle(context.Context, int64, time.Time) error
	}); ok {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), terminalStatePersistTimeout)
		defer cancel()
		if err := repo.RecordAccountPacingThrottle(persistCtx, id, m.now()); err != nil {
			m.logger.Warn("record account pacing observation failed", "account_id", id, "error", err)
		}
	}
}

func (m *Manager) pacingInterval(ctx context.Context, id int64, now time.Time) (time.Duration, *time.Time, error) {
	return m.pacingIntervalForPolicy(ctx, id, now, m.effectivePolicy(ctx, id, now))
}

func (m *Manager) pacingIntervalForPolicy(ctx context.Context, id int64, now time.Time, policy domain.CreationCadencePolicy) (time.Duration, *time.Time, error) {
	return m.pacingIntervalForBasePolicy(ctx, id, policy.EffectiveMinInterval(), now, policy)
}

func (m *Manager) pacingIntervalForBase(ctx context.Context, id int64, base time.Duration, now time.Time) (time.Duration, *time.Time, error) {
	return m.pacingIntervalForBasePolicy(ctx, id, base, now, m.effectivePolicy(ctx, id, now))
}

func (m *Manager) pacingIntervalForBasePolicy(ctx context.Context, id int64, base time.Duration, now time.Time, policy domain.CreationCadencePolicy) (time.Duration, *time.Time, error) {
	floor := policy.EffectiveMinInterval()
	if repo, ok := m.repo.(pacingRepository); ok {
		interval, until, err := repo.AccountPacingInterval(ctx, id, base, now)
		// Round to whole seconds and retain the account policy's hard floor.
		interval = (interval + time.Second - 1) / time.Second * time.Second
		return max(floor, interval), until, err
	}
	return floor, nil, nil
}

func (m *Manager) deferForPacing(ctx context.Context, schedule domain.AliasCreationSchedule, now time.Time) (bool, error) {
	return m.deferForPacingForPolicy(ctx, schedule, now, m.effectivePolicy(ctx, schedule.AccountID, now))
}

func (m *Manager) deferForPacingForPolicy(ctx context.Context, schedule domain.AliasCreationSchedule, now time.Time, policy domain.CreationCadencePolicy) (bool, error) {
	interval, until, err := m.pacingIntervalForPolicy(ctx, schedule.AccountID, now, policy)
	if err != nil {
		return true, err
	}
	earliest := now
	if schedule.LastAttemptedAt != nil {
		earliest = schedule.LastAttemptedAt.Add(interval)
	}
	if until != nil && until.After(earliest) {
		earliest = *until
	}
	if !now.Before(earliest) {
		return false, nil
	}
	planned, err := m.shiftCurrentPlanFor(schedule, *schedule.NextRunAt, earliest, policy)
	if err != nil {
		return true, err
	}
	_, err = m.repo.RescheduleAliasCreation(ctx, schedule.AccountID, *schedule.NextRunAt, planned, now)
	return true, err
}
