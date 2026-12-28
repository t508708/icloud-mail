package syncer

import (
	"context"
	"errors"

	"icloud-api/internal/domain"
)

func (m *Manager) syncWebMailSelfHealProbeLocked(ctx context.Context, accountID int64) (syncErr error) {
	if m.accountLocked(ctx, accountID) {
		return ErrAccountQuarantined
	}
	base, err := m.prepareAccountSyncBase(ctx, accountID, nil, nil)
	if err != nil {
		return err
	}
	defer func() { base.finish(ctx, syncErr) }()

	if err := m.waitForFetchInterval(ctx, accountID); err != nil {
		return err
	}
	if err := m.prepareWebMailSession(ctx, base.account.ID); err != nil {
		return err
	}
	if m.accountWebMailFetcher != nil {
		result, err := m.accountWebMailFetcher(ctx, base.account, base.aliases)
		if err != nil {
			return err
		}
		return m.publishWebMailAccountResult(ctx, base.account, base.aliases, result, true)
	}
	if m.webMailFetcher == nil {
		return errors.New("web mail receiver unavailable")
	}
	if len(base.aliases) > 0 {
		target := base.aliases[0]
		result, err := m.webMailFetcher(ctx, base.account, target, base.aliases)
		if err != nil {
			return err
		}
		return m.publishWebMailAliasResult(ctx, base.account, target, result, true)
	}
	probeAlias := domain.Alias{AccountID: base.account.ID, Address: base.account.Email, Enabled: true}
	result, err := m.webMailFetcher(ctx, base.account, probeAlias, nil)
	if err != nil {
		return err
	}
	result.ArchivedMessages = nil
	result.LegacySnapshotUpdates = nil
	return m.publishWebMailAccountResult(ctx, base.account, nil, result, true)
}
