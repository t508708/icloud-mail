package syncer

import (
	"context"
	"errors"
	"sort"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
	"icloud-api/internal/store"
)

type sharedReceiverRepository interface {
	GetMailReceiver(context.Context, int64) (domain.MailReceiver, error)
	ListAccountsByReceiver(context.Context, int64) ([]domain.Account, error)
	GetSharedReceiverState(context.Context, int64, int64) (*domain.IMAPSyncState, error)
	ApplySharedReceiverBatch(context.Context, domain.MailReceiver, []domain.Account, []domain.Alias, *domain.IMAPSyncState, mail.SharedReceiverBatch) error
}

type sharedReceiverFetcher interface {
	FetchSharedReceiver(context.Context, domain.MailReceiver, domain.Account, string, []domain.Alias, *domain.IMAPSyncState) (mail.SharedReceiverBatch, error)
}

type sharedReceiverAliasRepository interface {
	ListEnabledAliasesByReceiver(context.Context, int64) ([]domain.Alias, error)
}

type SharedWebMailFetcher func(context.Context, domain.MailReceiver, domain.Account, []domain.Alias, *domain.IMAPSyncState) (mail.SharedReceiverBatch, error)

// SetSharedWebMailFetcher installs a whole-source reader using the explicit
// session owner. An alias-filtered reader does not satisfy this contract.
func (m *Manager) SetSharedWebMailFetcher(fetch SharedWebMailFetcher) { m.sharedWebMailFetcher = fetch }

// WithReceiverLock serializes physical source reads and flag writes. Callers
// already own their global connection slot before entering this lock.
func (m *Manager) WithReceiverLock(ctx context.Context, receiverID int64, operation func() error) error {
	if receiverID < 1 || operation == nil {
		return errors.New("invalid receiver operation")
	}
	release, err := m.acquireIMAPAccountUntil(ctx, nil, -receiverID)
	if err != nil {
		return err
	}
	defer release()
	return operation()
}

func (m *Manager) recordSharedReceiverFailure(ctx context.Context, accounts []domain.Account, extraOwner *domain.Account, syncErr error) {
	if syncErr == nil || errors.Is(syncErr, ErrSyncPending) || errors.Is(syncErr, ErrSyncDeferred) ||
		errors.Is(syncErr, ErrAccountQuarantined) || errors.Is(syncErr, store.ErrAliasMailboxSyncStale) ||
		retryWindowInterrupted(ctx, syncErr) {
		return
	}
	byID := make(map[int64]domain.Account, len(accounts)+1)
	for _, item := range accounts {
		if item.Enabled && item.ID > 0 {
			byID[item.ID] = item
		}
	}
	if extraOwner != nil && extraOwner.Enabled && extraOwner.ID > 0 {
		if _, exists := byID[extraOwner.ID]; !exists {
			byID[extraOwner.ID] = *extraOwner
		}
	}
	ids := make([]int64, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		target := byID[id]
		failures := newFailureRecorder(m, ctx, target.ID, target.UpdatedAt)
		failures.account = &target
		failures.record(syncErr)
		failures.close()
	}
}

type fallbackToSharedWebMailError struct {
	account  domain.Account
	receiver domain.MailReceiver
	manual   bool
}

func (e *fallbackToSharedWebMailError) Error() string {
	return "shared webmail receiver requires lock-free webmail path"
}

func (m *Manager) syncSharedWebMailReceiver(ctx context.Context, account domain.Account, receiver domain.MailReceiver, manual bool) error {
	repo, ok := m.repo.(sharedReceiverRepository)
	if !ok {
		return errors.New("shared receiver repository unavailable")
	}
	return m.WithAccountWebMailLock(ctx, -receiver.ID, func() error {
		current, err := repo.GetMailReceiver(ctx, receiver.ID)
		if err != nil {
			return err
		}
		if !current.Shared || !current.Enabled || current.SourceVersion != receiver.SourceVersion {
			return ErrSyncDeferred
		}
		if current.ReceiverType != domain.ReceiveModeWebmail {
			return ErrSyncDeferred
		}
		accounts, err := repo.ListAccountsByReceiver(ctx, current.ID)
		if err != nil {
			return err
		}
		found := false
		for _, a := range accounts {
			if a.ID == account.ID && a.Enabled {
				found = true
				account = a
			}
		}
		if !found {
			return ErrSyncDeferred
		}
		if !manual {
			if err := m.allowSelfHealSync(ctx, account.ID); err != nil {
				return err
			}
		}
		probingTarget := !manual && m.isValidSelfHealProbe(ctx, account.ID)
		if !probingTarget && current.OwnerAccountID != nil && *current.OwnerAccountID > 0 && *current.OwnerAccountID != account.ID {
			if err := m.allowSelfHealSync(ctx, *current.OwnerAccountID); err != nil {
				return err
			}
		}
		var aliases []domain.Alias
		if aliasRepo, ok := m.repo.(sharedReceiverAliasRepository); ok {
			aliases, err = aliasRepo.ListEnabledAliasesByReceiver(ctx, current.ID)
			if err != nil {
				return err
			}
		} else {
			for _, a := range accounts {
				if !a.Enabled {
					continue
				}
				items, err := m.repo.ListEnabledAliasesByAccount(ctx, a.ID)
				if err != nil {
					return err
				}
				aliases = append(aliases, items...)
			}
		}
		previous, err := repo.GetSharedReceiverState(ctx, current.ID, current.SourceVersion)
		if err != nil {
			return err
		}
		if m.sharedWebMailFetcher == nil {
			return ErrSyncDeferred
		}
		owners, ok := m.repo.(interface {
			GetSharedWebmailReceiverOwner(context.Context, int64) (domain.Account, error)
		})
		if !ok {
			return errors.New("shared webmail owner repository unavailable")
		}
		var trackedOwner *domain.Account
		if current.OwnerAccountID != nil && *current.OwnerAccountID > 0 {
			if existing, loadErr := m.repo.GetAccount(ctx, *current.OwnerAccountID); loadErr == nil && existing.Enabled {
				trackedOwner = &existing
			}
		}
		owner, err := owners.GetSharedWebmailReceiverOwner(ctx, current.ID)
		if err != nil {
			m.recordSharedReceiverFailure(ctx, accounts, trackedOwner, err)
			return err
		}
		if current.OwnerAccountID != nil && *current.OwnerAccountID == owner.ID {
			trackedOwner = &owner
		}
		if m.accountLocked(ctx, owner.ID) {
			return ErrAccountQuarantined
		}
		if !probingTarget && owner.ID != account.ID {
			if err := m.allowSelfHealSync(ctx, owner.ID); err != nil {
				return err
			}
		}
		if err = m.waitForFetchInterval(ctx, -current.ID); err != nil {
			return err
		}
		if err = m.prepareWebMailSession(ctx, owner.ID); err != nil {
			err = m.reportLockedForAccount(ctx, owner.ID, err)
			m.recordSharedReceiverFailure(ctx, accounts, trackedOwner, err)
			return err
		}
		batch, err := m.sharedWebMailFetcher(ctx, current, owner, aliases, previous)
		published := false
		defer func() {
			if !published {
				cleanupArchivedMIMEPaths(batch.Messages)
				cleanupPendingMIMEPaths(batch.Pending)
			}
		}()
		if err != nil {
			err = m.reportLockedForAccount(ctx, owner.ID, err)
			m.recordSharedReceiverFailure(ctx, accounts, trackedOwner, err)
			return err
		}
		if err = repo.ApplySharedReceiverBatch(ctx, current, accounts, aliases, previous, batch); err != nil {
			if errors.Is(err, store.ErrAliasMailboxSyncStale) {
				return ErrSyncDeferred
			}
			return err
		}
		published = true
		if batch.AfterPublish != nil {
			if err := batch.AfterPublish(ctx); err != nil {
				return err
			}
		}
		if batch.HasMore {
			return ErrSyncPending
		}
		return nil
	})
}

func (m *Manager) syncSharedReceiver(ctx context.Context, account domain.Account, receiver domain.MailReceiver) error {
	return m.syncSharedReceiverForTarget(ctx, account, receiver, false)
}

func (m *Manager) syncSharedReceiverForTarget(ctx context.Context, account domain.Account, receiver domain.MailReceiver, manual bool) error {
	repo, ok := m.repo.(sharedReceiverRepository)
	if !ok {
		return errors.New("shared receiver repository unavailable")
	}
	return m.WithReceiverLock(ctx, receiver.ID, func() error {
		current, err := repo.GetMailReceiver(ctx, receiver.ID)
		if err != nil {
			return err
		}
		if !current.Shared || !current.Enabled || current.SourceVersion != receiver.SourceVersion {
			return ErrSyncDeferred
		}
		if current.ReceiverType == domain.ReceiveModeWebmail {
			return &fallbackToSharedWebMailError{account: account, receiver: current, manual: manual}
		}
		accounts, err := repo.ListAccountsByReceiver(ctx, current.ID)
		if err != nil {
			return err
		}
		var aliases []domain.Alias
		found := false
		for _, a := range accounts {
			if a.ID == account.ID && a.Enabled {
				found = true
				account = a
			}
		}
		if !found {
			return ErrSyncDeferred
		}
		if !manual {
			if err := m.allowSelfHealSync(ctx, account.ID); err != nil {
				return err
			}
		}
		probingTarget := !manual && m.isValidSelfHealProbe(ctx, account.ID)
		if !probingTarget && current.OwnerAccountID != nil && *current.OwnerAccountID > 0 && *current.OwnerAccountID != account.ID {
			if err := m.allowSelfHealSync(ctx, *current.OwnerAccountID); err != nil {
				return err
			}
		}
		if aliasRepo, ok := m.repo.(sharedReceiverAliasRepository); ok {
			aliases, err = aliasRepo.ListEnabledAliasesByReceiver(ctx, current.ID)
			if err != nil {
				return err
			}
		} else {
			for _, a := range accounts {
				if !a.Enabled {
					continue
				}
				items, err := m.repo.ListEnabledAliasesByAccount(ctx, a.ID)
				if err != nil {
					return err
				}
				aliases = append(aliases, items...)
			}
		}
		previous, err := repo.GetSharedReceiverState(ctx, current.ID, current.SourceVersion)
		if err != nil {
			return err
		}
		if !isIMAPReceiveMode(current.ReceiverType) {
			return ErrSyncDeferred
		}
		var trackedOwner *domain.Account
		if current.OwnerAccountID != nil && *current.OwnerAccountID > 0 {
			if existing, loadErr := m.repo.GetAccount(ctx, *current.OwnerAccountID); loadErr == nil && existing.Enabled {
				trackedOwner = &existing
			}
		}
		pinned, err := pinSharedReceiverAccount(ctx, m.repo, current, account)
		if err != nil {
			m.recordSharedReceiverFailure(ctx, accounts, trackedOwner, err)
			return err
		}
		fetcher, ok := m.fetcher.(sharedReceiverFetcher)
		if !ok {
			return errors.New("shared receiver fetcher unavailable")
		}
		password, err := m.decryptReceiverPassword(current)
		if err != nil {
			err = errors.New("shared receiver credentials unavailable")
			m.recordSharedReceiverFailure(ctx, accounts, trackedOwner, err)
			return err
		}
		if err = m.waitForFetchInterval(ctx, -current.ID); err != nil {
			return err
		}
		batch, err := fetcher.FetchSharedReceiver(ctx, current, pinned, password, aliases, previous)
		password = ""
		published := false
		defer func() {
			if !published {
				cleanupArchivedMIMEPaths(batch.Messages)
				cleanupPendingMIMEPaths(batch.Pending)
			}
		}()
		if err != nil {
			m.recordSharedReceiverFailure(ctx, accounts, trackedOwner, err)
			return err
		}
		if err = repo.ApplySharedReceiverBatch(ctx, current, accounts, aliases, previous, batch); err != nil {
			if errors.Is(err, store.ErrAliasMailboxSyncStale) {
				return ErrSyncDeferred
			}
			return err
		}
		published = true
		if batch.AfterPublish != nil {
			if err := batch.AfterPublish(ctx); err != nil {
				return err
			}
		}
		if batch.HasMore {
			return ErrSyncPending
		}
		return nil
	})
}
