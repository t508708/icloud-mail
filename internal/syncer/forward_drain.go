package syncer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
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

func cleanupArchivedMIMEPaths(messages []domain.ArchivedMessage) {
	for _, message := range messages {
		if path := strings.TrimSpace(message.RawMIMEPath); path != "" {
			_ = os.Remove(path)
		}
	}
}

func cleanupPendingMIMEPaths(pending []mail.SharedPendingMessage) {
	for _, message := range pending {
		if path := strings.TrimSpace(message.RawMIMEPath); path != "" {
			_ = os.Remove(path)
		}
	}
}

func forwardDrainAuthKey(accountID int64, receiver domain.MailReceiver) [32]byte {
	raw := fmt.Sprintf(
		"%d\x00%d\x00%d\x00%s\x00%d\x00%s\x00%s",
		accountID,
		receiver.ID,
		receiver.SourceVersion,
		receiver.IMAPHost,
		receiver.IMAPPort,
		receiver.IMAPUsername,
		receiver.PasswordCiphertext,
	)
	return sha256.Sum256([]byte(raw))
}

func (m *Manager) isForwardDrainAuthPaused(accountID int64, receiver domain.MailReceiver, now time.Time) bool {
	if receiver.ReceiverType == domain.ReceiveModeNative {
		return false
	}
	key := forwardDrainAuthKey(accountID, receiver)
	m.forwardDrainAuthMu.Lock()
	defer m.forwardDrainAuthMu.Unlock()
	until, ok := m.forwardDrainAuthPaused[key]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(m.forwardDrainAuthPaused, key)
		return false
	}
	return true
}

func (m *Manager) recordForwardDrainAuthPause(accountID int64, receiver domain.MailReceiver, now time.Time) {
	if receiver.ReceiverType == domain.ReceiveModeNative {
		return
	}
	key := forwardDrainAuthKey(accountID, receiver)
	m.forwardDrainAuthMu.Lock()
	defer m.forwardDrainAuthMu.Unlock()
	if m.forwardDrainAuthPaused == nil {
		m.forwardDrainAuthPaused = make(map[[32]byte]time.Time)
	}
	if len(m.forwardDrainAuthPaused) >= 4096 {
		for existingKey, until := range m.forwardDrainAuthPaused {
			if !now.Before(until) {
				delete(m.forwardDrainAuthPaused, existingKey)
			}
		}
		if len(m.forwardDrainAuthPaused) >= 4096 {
			for existingKey := range m.forwardDrainAuthPaused {
				delete(m.forwardDrainAuthPaused, existingKey)
				break
			}
		}
	}
	m.forwardDrainAuthPaused[key] = now.Add(forwardDrainAuthPauseWindow)
}

// SyncForwardDrains runs bounded batches for the old receivers. IMAP old routes
// use the IMAP slot; Webmail old routes use WithAccountWebMailLock outside
// imapLocks/syncSlots so EnsureHMEConnection cannot deadlock or starve slots.
func (m *Manager) SyncForwardDrains(ctx context.Context, accountID int64) error {
	if m.accountLocked(ctx, accountID) {
		return ErrAccountQuarantined
	}
	repo, ok := m.repo.(forwardDrainRepository)
	if !ok {
		return nil
	}
	routes, err := repo.ListForwardRoutes(ctx, accountID)
	if err != nil || len(routes) == 0 {
		return err
	}
	now := time.Now()
	type drainTarget struct {
		route    domain.ForwardRoute
		receiver domain.MailReceiver
	}
	var imapTargets []drainTarget
	var webmailTargets []drainTarget
	var failures []error
	for _, route := range routes {
		if !eligibleForwardDrain(route, accountID, now) {
			continue
		}
		receiver, err := repo.GetMailReceiver(ctx, *route.ReceiverID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if receiver.ReceiverType == domain.ReceiveModeWebmail {
			webmailTargets = append(webmailTargets, drainTarget{route: route, receiver: receiver})
		} else {
			imapTargets = append(imapTargets, drainTarget{route: route, receiver: receiver})
		}
	}
	if len(imapTargets) == 0 && len(webmailTargets) == 0 {
		return errors.Join(failures...)
	}
	if len(imapTargets) > 0 {
		waitCtx, cancelWait := m.withTimeout(ctx, m.syncTimeout)
		imapErr := m.WithAccountIMAPSlot(waitCtx, accountID, func() error {
			cancelWait()
			workCtx, cancelWork := m.withTimeout(ctx, m.syncTimeout)
			defer cancelWork()
			var account domain.Account
			var imapFailures []error
			for _, target := range imapTargets {
				if !eligibleForwardDrain(target.route, accountID, time.Now()) {
					continue
				}
				if err := workCtx.Err(); err != nil {
					return err
				}
				if account.ID == 0 {
					var loadErr error
					account, loadErr = m.repo.GetAccount(workCtx, accountID)
					if loadErr != nil {
						return loadErr
					}
					if !account.Enabled {
						return store.ErrAccountDisabled
					}
				}
				err := runReceiveBatches(workCtx, func() error {
					return m.WithReceiverLock(workCtx, *target.route.ReceiverID, func() error {
						if !eligibleForwardDrain(target.route, accountID, time.Now()) {
							return nil
						}
						return m.syncForwardDrainRoute(workCtx, repo, account, target.route)
					})
				})
				if err != nil {
					imapFailures = append(imapFailures, err)
				}
			}
			return errors.Join(imapFailures...)
		})
		cancelWait()
		if imapErr != nil {
			failures = append(failures, imapErr)
		}
	}
	if len(webmailTargets) > 0 {
		waitCtx, cancelWait := m.withTimeout(ctx, m.syncTimeout)
		webErr := m.WithAccountWebMailLock(waitCtx, accountID, func() error {
			cancelWait()
			workCtx, cancelWork := m.withTimeout(ctx, m.syncTimeout)
			defer cancelWork()
			account, loadErr := m.repo.GetAccount(workCtx, accountID)
			if loadErr != nil {
				return loadErr
			}
			if !account.Enabled {
				return store.ErrAccountDisabled
			}
			if prepErr := m.prepareWebMailSession(workCtx, account.ID); prepErr != nil {
				return prepErr
			}
			var webFailures []error
			for _, target := range webmailTargets {
				if !eligibleForwardDrain(target.route, accountID, time.Now()) {
					continue
				}
				if err := workCtx.Err(); err != nil {
					return err
				}
				err := runReceiveBatches(workCtx, func() error {
					if !eligibleForwardDrain(target.route, accountID, time.Now()) {
						return nil
					}
					return m.syncForwardDrainRoute(workCtx, repo, account, target.route)
				})
				if err != nil {
					webFailures = append(webFailures, err)
				}
			}
			return errors.Join(webFailures...)
		})
		cancelWait()
		if webErr != nil {
			failures = append(failures, webErr)
		}
	}
	return errors.Join(failures...)
}

func eligibleForwardDrain(route domain.ForwardRoute, accountID int64, now time.Time) bool {
	return route.AccountID == accountID && route.State == store.ForwardRouteDraining &&
		route.ReceiverID != nil && route.DrainUntil != nil && now.Before(*route.DrainUntil)
}

func (m *Manager) logForwardDrainError(accountID int64, err error) {
	if err != nil && !errors.Is(err, ErrSyncPending) {
		m.logger.Warn("旧转发收件暂未完成", "account_id", accountID, "operation", "forward_drain", "error", redactSyncErrorMessage(err.Error()))
	}
}

// A failure on an old route does not stop delivery from the current receiver.
func (m *Manager) drainBeforeReceiveUnlocked(ctx context.Context, accountID int64) (pending bool) {
	err := m.SyncForwardDrains(ctx, accountID)
	m.logForwardDrainError(accountID, err)
	return errors.Is(err, ErrSyncPending)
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
	published := false
	defer func() {
		if !published {
			cleanupArchivedMIMEPaths(result.ArchivedMessages)
		}
	}()
	switch receiver.ReceiverType {
	case domain.ReceiveModeIMAP, domain.ReceiveModeNative:
		if m.fetcher == nil {
			return ErrForwardDrainUnavailable
		}
		if m.isForwardDrainAuthPaused(account.ID, receiver, time.Now()) {
			return domain.ErrIMAPAuthenticationPaused
		}
		if receiver.ReceiverType == domain.ReceiveModeNative && (receiver.OwnerAccountID == nil || *receiver.OwnerAccountID < 1 || !receiver.Shared && *receiver.OwnerAccountID != account.ID) {
			return errors.New("forward drain native owner mismatch")
		}
		pinned, err := pinSharedReceiverAccount(ctx, m.repo, receiver, account)
		if err != nil {
			return err
		}
		password, err := m.decryptReceiverPassword(receiver)
		if err != nil {
			return errors.New("forward drain credentials unavailable")
		}
		// Preserve the original account identity for cursor/result ownership and
		// apply the old source's connection settings to the pinned transport carrier.
		// Never pass current-source snapshot positions.
		pinned.ReceiverID = route.ReceiverID
		pinned.ReceiveMode = receiver.ReceiverType
		pinned.IMAPHost, pinned.IMAPPort = receiver.IMAPHost, receiver.IMAPPort
		pinned.IMAPUsername, pinned.PasswordCiphertext = receiver.IMAPUsername, receiver.PasswordCiphertext
		ctx = withNativeRoute(ctx, m.repo, m.cipher, pinned, &receiver)
		if receiver.Shared {
			var (
				batch    mail.SharedReceiverBatch
				fetchErr error
			)
			if drainFetcher, ok := m.fetcher.(interface {
				FetchSharedReceiverDrain(context.Context, domain.MailReceiver, domain.Account, string, []domain.Alias, *domain.IMAPSyncState) (mail.SharedReceiverBatch, error)
			}); ok {
				batch, fetchErr = drainFetcher.FetchSharedReceiverDrain(ctx, receiver, pinned, password, aliases, previous)
			} else if fetcher, ok := m.fetcher.(sharedReceiverFetcher); ok {
				batch, fetchErr = fetcher.FetchSharedReceiver(ctx, receiver, pinned, password, aliases, previous)
			} else {
				return ErrForwardDrainUnavailable
			}
			defer cleanupPendingMIMEPaths(batch.Pending)
			err = fetchErr
			result.State, result.Reset, result.HasMore = batch.State, batch.Reset, batch.HasMore
			result.AfterPublish = batch.AfterPublish
			result.State.AccountID = account.ID
			result.ArchivedMessages = batch.Messages
		} else {
			result, err = m.fetcher.FetchIncremental(ctx, pinned, password, aliases, previous, nil)
		}
		password = ""
		if err != nil {
			if receiver.ReceiverType != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(err.Error()) {
				m.recordForwardDrainAuthPause(account.ID, receiver, time.Now())
				return fmt.Errorf("forward drain IMAP authentication failed: %w", domain.ErrIMAPAuthenticationPaused)
			}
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
	published = true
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
