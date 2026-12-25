package syncer

import (
	"context"
	"errors"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func (m *Manager) syncWebMailSelfHealProbeLocked(ctx context.Context, accountID int64) (syncErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	account, err := m.repo.GetAccount(ctx, accountID)
	if err != nil {
		return err
	}
	if !account.Enabled {
		m.evictMailConnection(accountID)
		return store.ErrAccountDisabled
	}
	failures := newFailureRecorder(m, ctx, accountID, account.UpdatedAt)
	failures.account = &account
	defer failures.close()
	defer func() {
		if syncErr != nil && !errors.Is(syncErr, ErrSyncPending) && !errors.Is(syncErr, ErrSyncDeferred) &&
			!retryWindowInterrupted(ctx, syncErr) {
			failures.record(syncErr)
		}
	}()

	enabled, err := m.repo.ListEnabledAliasesByAccount(ctx, accountID)
	if err != nil {
		return err
	}
	if err := m.waitForFetchInterval(ctx, accountID); err != nil {
		return err
	}
	if err := m.prepareWebMailSession(ctx, account.ID); err != nil {
		return err
	}
	if m.accountWebMailFetcher != nil {
		result, err := m.accountWebMailFetcher(ctx, account, enabled)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		result.State.AccountID = account.ID
		if result.State.UIDValidity == 0 {
			result.State.UIDValidity = 1
		}
		if result.State.UpdatedAt.IsZero() {
			result.State.UpdatedAt = now
		}
		if repo, ok := m.repo.(interface {
			ApplyAccountWebMailboxSync(context.Context, domain.Account, []domain.Alias, domain.MailboxSyncResult, time.Time) error
		}); ok {
			err = repo.ApplyAccountWebMailboxSync(ctx, account, enabled, result, now)
		} else {
			result.Reset = true
			err = m.repo.ApplyMailboxSync(ctx, account.ID, account.UpdatedAt, enabled, result, now)
		}
		if err != nil {
			return err
		}
		if result.AfterPublish != nil {
			if err := result.AfterPublish(ctx); err != nil {
				return err
			}
		}
		return nil
	}
	if m.webMailFetcher == nil {
		return errors.New("web mail receiver unavailable")
	}
	now := time.Now().UTC()
	if len(enabled) > 0 {
		target := enabled[0]
		result, err := m.webMailFetcher(ctx, account, target, enabled)
		if err != nil {
			return err
		}
		result.State.AccountID = account.ID
		if result.State.UIDValidity == 0 {
			result.State.UIDValidity = 1
		}
		if result.State.UpdatedAt.IsZero() {
			result.State.UpdatedAt = now
		}
		if observed, ok := m.repo.(interface {
			ApplyObservedAliasMailboxSync(context.Context, domain.Account, domain.Alias, domain.MailboxSyncResult, time.Time, bool) error
		}); ok {
			err = observed.ApplyObservedAliasMailboxSync(ctx, account, target, result, now, true)
		} else if webRepo, ok := m.repo.(webMailRepository); ok {
			err = webRepo.ApplyAliasWebMailboxSync(ctx, account.UpdatedAt, target, result, now)
		} else {
			result.Reset = true
			err = m.repo.ApplyMailboxSync(ctx, account.ID, account.UpdatedAt, []domain.Alias{target}, result, now)
		}
		if err != nil {
			return err
		}
		if result.AfterPublish != nil {
			if err := result.AfterPublish(ctx); err != nil {
				return err
			}
		}
		return nil
	}
	probeAlias := domain.Alias{AccountID: account.ID, Address: account.Email, Enabled: true}
	result, err := m.webMailFetcher(ctx, account, probeAlias, nil)
	if err != nil {
		return err
	}
	result.ArchivedMessages = nil
	result.LegacySnapshotUpdates = nil
	result.State.AccountID = account.ID
	if result.State.UIDValidity == 0 {
		result.State.UIDValidity = 1
	}
	if result.State.UpdatedAt.IsZero() {
		result.State.UpdatedAt = now
	}
	if repo, ok := m.repo.(interface {
		ApplyAccountWebMailboxSync(context.Context, domain.Account, []domain.Alias, domain.MailboxSyncResult, time.Time) error
	}); ok {
		err = repo.ApplyAccountWebMailboxSync(ctx, account, nil, result, now)
	} else {
		result.Reset = true
		err = m.repo.ApplyMailboxSync(ctx, account.ID, account.UpdatedAt, nil, result, now)
	}
	if err != nil {
		return err
	}
	if result.AfterPublish != nil {
		if err := result.AfterPublish(ctx); err != nil {
			return err
		}
	}
	return nil
}
