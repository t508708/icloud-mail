package syncer

import (
	"context"
	"errors"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

// forwardDrainRepository commits archived mail and the receiver cursor together.
// ApplyForwardDrain must guard route/receiver revisions and alias ownership,
// namespace archive identities by source, and leave account cursors untouched.
type forwardDrainRepository interface {
	ListForwardRoutes(context.Context, int64) ([]domain.ForwardRoute, error)
	GetMailReceiver(context.Context, int64) (domain.MailReceiver, error)
	GetForwardDrainState(context.Context, int64, int64, int64) (*domain.IMAPSyncState, error)
	ApplyForwardDrain(context.Context, domain.ForwardRoute, domain.MailReceiver, *domain.IMAPSyncState, []domain.Alias, domain.MailboxSyncResult, time.Time) error
}

// ForwardDrainWebMailFetcher reads the supplied old receiver using owner.ID's
// session. owner.ReceiverID is projected onto that receiver, not the current
// binding. Implementations must not resolve a receiver from the current binding.
// Results belong to owner.ID; persistence assigns source-specific archive IDs.
type ForwardDrainWebMailFetcher func(ctx context.Context, receiver domain.MailReceiver, owner domain.Account, aliases []domain.Alias) (domain.MailboxSyncResult, error)

// SetForwardDrainWebMailFetcher installs the old-source reader before workers start.
func (m *Manager) SetForwardDrainWebMailFetcher(fetch ForwardDrainWebMailFetcher) {
	m.forwardDrainWebMailFetcher = fetch
}

var ErrForwardDrainUnavailable = errors.New("forward drain source support unavailable")

// SyncForwardDrains runs bounded batches for the old receivers. It uses the
// account lock and connection budget, including when the new source is Webmail.
func (m *Manager) SyncForwardDrains(ctx context.Context, accountID int64) error {
	repo, ok := m.repo.(forwardDrainRepository)
	if !ok {
		return nil
	}
	routes, err := repo.ListForwardRoutes(ctx, accountID)
	if err != nil {
		return err
	}
	eligible := false
	for _, route := range routes {
		if eligibleForwardDrain(route, accountID, time.Now()) {
			eligible = true
			break
		}
	}
	if !eligible {
		return nil
	}
	waitCtx, cancelWait := m.withTimeout(ctx, m.syncTimeout)
	defer cancelWait()
	return m.WithAccountIMAPSlot(waitCtx, accountID, func() error {
		// Queueing has finished. Derive work from the caller, not waitCtx,
		// so time spent waiting for a connection never consumes read time.
		cancelWait()
		workCtx, cancelWork := m.withTimeout(ctx, m.syncTimeout)
		defer cancelWork()
		return m.syncForwardDrainsLocked(workCtx, accountID)
	})
}

func eligibleForwardDrain(route domain.ForwardRoute, accountID int64, now time.Time) bool {
	return route.AccountID == accountID && route.State == store.ForwardRouteDraining &&
		route.ReceiverID != nil && route.DrainUntil != nil && now.Before(*route.DrainUntil)
}

func (m *Manager) logForwardDrainError(accountID int64, err error) {
	if err != nil {
		m.logger.Warn("旧转发收件暂未完成", "account_id", accountID, "operation", "forward_drain")
	}
}

// A failure on an old route does not stop delivery from the current receiver.
func (m *Manager) drainBeforeReceiveLocked(ctx context.Context, accountID int64) (pending bool) {
	err := m.syncForwardDrainsLocked(ctx, accountID)
	m.logForwardDrainError(accountID, err)
	return errors.Is(err, ErrSyncPending)
}

func (m *Manager) syncForwardDrainsLocked(ctx context.Context, accountID int64) error {
	repo, ok := m.repo.(forwardDrainRepository)
	if !ok {
		return nil
	}
	routes, err := repo.ListForwardRoutes(ctx, accountID)
	if err != nil || len(routes) == 0 {
		return err
	}
	var account domain.Account
	var failures []error
	for _, route := range routes {
		if !eligibleForwardDrain(route, accountID, time.Now()) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if account.ID == 0 {
			account, err = m.repo.GetAccount(ctx, accountID)
			if err != nil {
				return err
			}
			if !account.Enabled {
				return store.ErrAccountDisabled
			}
		}
		err := runReceiveBatches(ctx, func() error {
			return m.WithReceiverLock(ctx, *route.ReceiverID, func() error {
				if !eligibleForwardDrain(route, accountID, time.Now()) {
					return nil
				}
				return m.syncForwardDrainRoute(ctx, repo, account, route)
			})
		})
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (m *Manager) syncForwardDrainRoute(ctx context.Context, repo forwardDrainRepository, account domain.Account, route domain.ForwardRoute) error {
	receiver, err := repo.GetMailReceiver(ctx, *route.ReceiverID)
	if err != nil {
		return err
	}
	if receiver.ID != *route.ReceiverID {
		return errors.New("forward drain receiver mismatch")
	}
	if !receiver.Enabled {
		return ErrSyncDeferred
	}
	aliases, err := m.repo.ListEnabledAliasesByAccount(ctx, account.ID)
	if err != nil {
		return err
	}
	for _, alias := range aliases {
		if alias.AccountID != account.ID {
			return errors.New("forward drain alias account mismatch")
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	previous, err := repo.GetForwardDrainState(ctx, account.ID, receiver.ID, receiver.SourceVersion)
	if err != nil {
		return err
	}
	var result domain.MailboxSyncResult
	switch receiver.ReceiverType {
	case domain.ReceiveModeIMAP, domain.ReceiveModeNative:
		if m.fetcher == nil {
			return ErrForwardDrainUnavailable
		}
		if receiver.ReceiverType == domain.ReceiveModeNative && (receiver.OwnerAccountID == nil || *receiver.OwnerAccountID < 1 || !receiver.Shared && *receiver.OwnerAccountID != account.ID) {
			return errors.New("forward drain native owner mismatch")
		}
		account, err = nativeReceiverOwnerAccount(ctx, m.repo, receiver, account)
		if err != nil {
			return err
		}
		password, err := m.decryptReceiverPassword(receiver)
		if err != nil {
			return errors.New("forward drain credentials unavailable")
		}
		// Preserve the original account identity and use only the old source's
		// connection settings. Never pass current-source snapshot positions.
		account.ReceiverID = route.ReceiverID
		account.ReceiveMode = receiver.ReceiverType
		account.IMAPHost, account.IMAPPort = receiver.IMAPHost, receiver.IMAPPort
		account.IMAPUsername, account.PasswordCiphertext = receiver.IMAPUsername, receiver.PasswordCiphertext
		ctx = withNativeRoute(ctx, m.repo, m.cipher, account, &receiver)
		if receiver.ReceiverType == domain.ReceiveModeNative && receiver.Shared {
			fetcher, ok := m.fetcher.(sharedReceiverFetcher)
			if !ok {
				return ErrForwardDrainUnavailable
			}
			batch, fetchErr := fetcher.FetchSharedReceiver(ctx, receiver, account, "", aliases, previous)
			err = fetchErr
			result.State, result.Reset, result.HasMore = batch.State, batch.Reset, batch.HasMore
			result.AfterPublish = batch.AfterPublish
			result.State.AccountID = account.ID
			result.ArchivedMessages = batch.Messages
		} else {
			result, err = m.fetcher.FetchIncremental(ctx, account, password, aliases, previous, nil)
		}
		password = ""
		if err != nil {
			return errors.New("forward drain IMAP read failed")
		}
	case domain.ReceiveModeWebmail:
		if m.forwardDrainWebMailFetcher == nil {
			return ErrForwardDrainUnavailable
		}
		if receiver.OwnerAccountID == nil || *receiver.OwnerAccountID != account.ID {
			return errors.New("forward drain Webmail owner mismatch")
		}
		owner := account
		owner.ReceiverID = route.ReceiverID
		owner.ReceiveMode = domain.ReceiveModeWebmail
		result, err = m.forwardDrainWebMailFetcher(ctx, receiver, owner, aliases)
		if err != nil {
			return errors.New("forward drain Webmail read failed")
		}
	default:
		return ErrForwardDrainUnavailable
	}
	if result.State.AccountID != account.ID {
		return errors.New("forward drain result account mismatch")
	}
	allowed := make(map[int64]bool, len(aliases))
	for _, alias := range aliases {
		allowed[alias.ID] = true
	}
	for _, message := range result.ArchivedMessages {
		if message.AccountID != account.ID {
			return errors.New("forward drain message account mismatch")
		}
		for _, aliasID := range message.AliasIDs {
			if !allowed[aliasID] {
				return errors.New("forward drain message alias mismatch")
			}
		}
	}
	// Keep Reset as the old upstream generation observation used to establish
	// or replace its receiver cursor. Drain persistence never resets account
	// snapshots; compatibility projections are excluded from this publication.
	result.LegacySnapshotUpdates = nil
	if err := repo.ApplyForwardDrain(ctx, route, receiver, previous, aliases, result, time.Now()); err != nil {
		return err
	}
	if result.AfterPublish != nil {
		if err := result.AfterPublish(ctx); err != nil {
			return err
		}
	}
	if result.HasMore {
		return ErrSyncPending
	}
	return nil
}
