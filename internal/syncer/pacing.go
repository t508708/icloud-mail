package syncer

import (
	"context"
	"errors"
	"net/http"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/service"
)

type pacingRepository interface {
	AccountPacingInterval(context.Context, int64, time.Duration, time.Time) (time.Duration, *time.Time, error)
}

func (m *Manager) observePacingFailure(ctx context.Context, id int64, err error) {
	var upstream *apple.Error
	if !errors.As(err, &upstream) || (upstream.StatusCode != http.StatusTooManyRequests && upstream.StatusCode != http.StatusServiceUnavailable) {
		return
	}
	if repo, ok := m.repo.(interface {
		RecordAccountPacingThrottle(context.Context, int64, time.Time) error
	}); ok {
		now := time.Now().UTC()
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := repo.RecordAccountPacingThrottle(persistCtx, id, now); err != nil {
			m.logger.Warn("record account pacing observation failed", "account_id", id)
		}
	}
}

func (m *Manager) backgroundPollInterval() time.Duration {
	if _, ok := m.repo.(pacingRepository); ok {
		return service.PacingInterval(m.interval, .85)
	}
	return m.interval
}

func (m *Manager) backgroundPacingAllows(ctx context.Context, account domain.Account) bool {
	repo, ok := m.repo.(pacingRepository)
	if !ok {
		return true
	}
	now := time.Now().UTC()
	interval, _, err := repo.AccountPacingInterval(ctx, account.ID, m.interval, now)
	if err != nil {
		m.logger.Warn("read account pacing failed", "account_id", account.ID)
		return false
	}
	return account.LastSyncedAt == nil || !now.Before(account.LastSyncedAt.Add(interval))
}
