package syncer

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"log/slog"
	"sync"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

const defaultRoundStartJitter = 1200 * time.Millisecond

var roundStartJitterMax = defaultRoundStartJitter

func roundStartJitter(maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return 0
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return maxJitter / 2
	}
	return time.Duration(binary.LittleEndian.Uint64(raw[:]) % uint64(maxJitter+1))
}

func waitRoundStartJitter(queueCtx, workCtx, retryCtx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return queueCtx.Err() == nil && workCtx.Err() == nil && (retryCtx == nil || retryCtx.Err() == nil)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	var retryDone <-chan struct{}
	if retryCtx != nil {
		retryDone = retryCtx.Done()
	}
	select {
	case <-timer.C:
		return queueCtx.Err() == nil && workCtx.Err() == nil && (retryCtx == nil || retryCtx.Err() == nil)
	case <-queueCtx.Done():
		return false
	case <-workCtx.Done():
		return false
	case <-retryDone:
		return false
	}
}

// syncAll runs one bounded batch for every account that can acquire its
// account lock and reports whether any account committed a pending batch.
func (m *Manager) syncAll(ctx context.Context) bool {
	return len(m.syncAllRound(ctx, nil)) > 0
}

type accountIDSet map[int64]struct{}

type syncAllRoundResult struct {
	pending   accountIDSet
	retryable accountIDSet
}

func mergeAccountIDSets(destination, source accountIDSet) accountIDSet {
	if len(source) == 0 {
		return destination
	}
	if destination == nil {
		destination = make(accountIDSet, len(source))
	}
	for accountID := range source {
		destination[accountID] = struct{}{}
	}
	return destination
}

func retryWindowExpired(queueCtx context.Context, err error) bool {
	return queueCtx.Err() == nil && errors.Is(err, errRetryWindowElapsed)
}

func resourceWaitExpired(queueCtx context.Context, err error) bool {
	return queueCtx.Err() == nil && errors.Is(err, context.DeadlineExceeded)
}

func retryWindowExpiredFromQueue(queueCtx, workCtx context.Context) bool {
	return queueCtx.Err() == nil && workCtx != nil &&
		errors.Is(context.Cause(workCtx), errRetryWindowElapsed)
}

func retryWindowExpiredFromContext(ctx context.Context) bool {
	return ctx != nil && errors.Is(context.Cause(ctx), errRetryWindowElapsed)
}

func retryWindowInterrupted(ctx context.Context, err error) bool {
	if !retryWindowExpiredFromContext(ctx) {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, errRetryWindowElapsed)
}

// syncAllRound processes at most one batch per eligible account. A previous
// continuation waits for its account lock with a bounded budget so manual and
// seen work neither lose the continuation nor cause a busy retry loop.
func (m *Manager) syncAllRound(ctx context.Context, continuations accountIDSet) accountIDSet {
	return m.syncAllRoundDetailed(ctx, continuations).pending
}

func (m *Manager) syncAllRoundDetailed(ctx context.Context, continuations accountIDSet) syncAllRoundResult {
	return m.syncAllRoundDetailedWithContexts(ctx, ctx, nil, continuations)
}

// syncAllRoundDetailedWithContexts keeps resource queueing separate from the
// context that bounds mailbox work. retryCtx is also used as an early-stop
// signal for a fast retry that is still waiting for a resource; that attempt
// is deferred to the normal poll instead of being reported as a sync failure.
func (m *Manager) syncAllRoundDetailedWithContexts(
	queueCtx context.Context,
	workCtx context.Context,
	retryCtx context.Context,
	continuations accountIDSet,
) syncAllRoundResult {
	result := syncAllRoundResult{
		pending:   make(accountIDSet),
		retryable: make(accountIDSet),
	}
	accounts, err := m.repo.ListEnabledAccounts(workCtx)
	if err != nil {
		if queueCtx.Err() == nil && retryWindowInterrupted(workCtx, err) {
			m.deferContinuations(queueCtx, continuations, "list_enabled_accounts")
			return result
		}
		m.logger.Error("读取待同步主号失败", "error", err)
		for accountID := range continuations {
			if flow, ok := m.currentSyncFlow(accountID, domain.MailboxSyncTriggerAutomatic); ok {
				m.logSyncFailure(
					queueCtx,
					accountID,
					domain.MailboxSyncTriggerAutomatic,
					flow,
					"list_enabled_accounts",
					err,
				)
			}
			m.finishProgress(accountID, domain.MailboxSyncTriggerAutomatic)
		}
		return result
	}
	ctx := queueCtx
	if continuations != nil {
		enabled := make(accountIDSet, len(accounts))
		for _, account := range accounts {
			enabled[account.ID] = struct{}{}
		}
		for accountID := range continuations {
			if _, ok := enabled[accountID]; !ok {
				if flow, active := m.currentSyncFlow(accountID, domain.MailboxSyncTriggerAutomatic); active {
					m.logSyncCancellation(
						ctx,
						accountID,
						domain.MailboxSyncTriggerAutomatic,
						flow,
						flow.stage,
						"account_no_longer_enabled",
						"账号已停用或已从自动同步列表移除",
					)
				}
				m.finishProgress(accountID, domain.MailboxSyncTriggerAutomatic)
			}
		}
	}
	var statusMu sync.Mutex
	markResult := func(accountID int64, syncErr error) {
		statusMu.Lock()
		defer statusMu.Unlock()
		switch {
		case errors.Is(syncErr, ErrSyncPending):
			result.pending[accountID] = struct{}{}
		case isTransientIMAPSyncFailure(syncErr):
			result.retryable[accountID] = struct{}{}
		}
	}
	var wg sync.WaitGroup
	drainSlots := make(chan struct{}, min(max(cap(m.syncSlots), 2), 8))
	spawnBackgroundDrain := func(accountID int64) {
		if continuations != nil {
			return
		}
		if _, ok := m.repo.(forwardDrainRepository); !ok {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case drainSlots <- struct{}{}:
				defer func() { <-drainSlots }()
			case <-queueCtx.Done():
				return
			case <-workCtx.Done():
				return
			}
			m.logForwardDrainError(accountID, m.SyncForwardDrains(workCtx, accountID))
		}()
	}
	sharedSources := make(map[int64]bool)
	dispatched := 0
	for _, account := range accounts {
		account := account
		if err := m.allowSelfHealSync(workCtx, account.ID); err != nil {
			m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
			continue
		}
		if continuations == nil && account.LastSyncStatus != domain.SyncStatusPending && !m.backgroundPacingAllows(workCtx, account) {
			continue
		}
		if !isIMAPReceiveMode(account.ReceiveMode) {
			spawnBackgroundDrain(account.ID)
			m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
			continue
		}
		if _, err := accountMailTransport(workCtx, m.repo, account.ID); errors.Is(err, ErrReceiveModeUnconfigured) {
			spawnBackgroundDrain(account.ID)
			m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
			continue
		}
		if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
			spawnBackgroundDrain(account.ID)
			if _, continuing := continuations[account.ID]; continuing {
				m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
			}
			continue
		}
		_, continuing := continuations[account.ID]
		if continuations != nil && !continuing {
			continue
		}
		if continuations == nil {
			continuing = account.LastSyncStatus == domain.SyncStatusPending
		}
		if repository, ok := m.repo.(sharedReceiverRepository); ok && account.ReceiverID != nil {
			receiver, err := repository.GetMailReceiver(workCtx, *account.ReceiverID)
			if err != nil {
				continue
			}
			if receiver.Shared {
				if sharedSources[receiver.ID] {
					spawnBackgroundDrain(account.ID)
					continue
				}
				sharedSources[receiver.ID] = true
			}
		}
		accountIndex := dispatched
		dispatched++
		wg.Add(1)
		go func() {
			defer wg.Done()

			var delay time.Duration
			if accountIndex > 0 {
				delay = roundStartJitter(roundStartJitterMax)
			}
			if !waitRoundStartJitter(queueCtx, workCtx, retryCtx, delay) {
				if continuing {
					m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
				}
				return
			}
			if continuations == nil {
				m.logForwardDrainError(account.ID, m.SyncForwardDrains(workCtx, account.ID))
			}

			seed := m.newSyncFlowSeed()
			if active, ok := m.currentSyncFlow(account.ID, domain.MailboxSyncTriggerAutomatic); ok {
				seed = syncFlowSeed{runID: active.runID, startedAt: active.startedAt}
			}
			if m.NativeMailFallback(workCtx, account) {
				var releaseWeb func()
				if continuing {
					lockCtx, cancelLock := m.withTimeout(queueCtx, m.syncTimeout)
					var err error
					releaseWeb, err = m.acquireWebMailAccountUntil(lockCtx, retryCtx, account.ID)
					if err == nil {
						err = lockCtx.Err()
					}
					cancelLock()
					if err != nil {
						if releaseWeb != nil {
							releaseWeb()
						}
						m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
						return
					}
				} else {
					var acquired bool
					releaseWeb, acquired = m.tryAcquireWebMailAccount(account.ID)
					if !acquired {
						return
					}
				}
				defer releaseWeb()
				if workCtx.Err() != nil {
					m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
					return
				}
				flow := m.beginProgress(account.ID, domain.MailboxSyncTriggerAutomatic, domain.MailboxSyncPhasePreparing, 3, seed)
				syncCtx, cancelSync := m.withTimeout(netproxy.WithBackgroundManagement(workCtx, ErrSyncDeferred), m.syncTimeout)
				defer cancelSync()
				syncErr := m.syncNativeGatewayWithLifecycle(syncCtx, account.ID, domain.MailboxSyncTriggerAutomatic, flow, false, nil)
				markResult(account.ID, syncErr)
				if !errors.Is(syncErr, ErrSyncPending) {
					m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
				}
				return
			}
			var release func()
			if continuing {
				waiting := m.ensureProgress(
					account.ID,
					domain.MailboxSyncTriggerAutomatic,
					domain.MailboxSyncPhaseWaiting,
					2,
					seed,
				)
				m.logSyncFlow(
					ctx,
					slog.LevelDebug,
					"邮件同步正在等待账号锁",
					account.ID,
					domain.MailboxSyncTriggerAutomatic,
					"waiting",
					waiting,
					slog.String("wait_for", "account_lock"),
				)
				lockCtx, cancelLock := m.withTimeout(queueCtx, m.syncTimeout)
				var err error
				release, err = m.acquireIMAPAccountUntil(lockCtx, retryCtx, account.ID)
				if err == nil {
					err = lockCtx.Err()
				}
				cancelLock()
				if err != nil {
					if release != nil {
						release()
					}
					if retryWindowExpired(queueCtx, err) {
						m.logSyncDeferred(
							ctx,
							account.ID,
							domain.MailboxSyncTriggerAutomatic,
							waiting,
							"wait_account_lock",
						)
						m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
						return
					}
					if resourceWaitExpired(queueCtx, err) {
						m.logSyncDeferredWithReason(
							ctx,
							account.ID,
							domain.MailboxSyncTriggerAutomatic,
							waiting,
							"wait_account_lock",
							"resource_wait_timeout",
						)
						m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
						return
					}
					m.logSyncFailure(
						ctx,
						account.ID,
						domain.MailboxSyncTriggerAutomatic,
						waiting,
						"wait_account_lock",
						err,
					)
					m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
					return
				}
			} else {
				var acquired bool
				release, acquired = m.tryAcquireIMAPAccount(account.ID)
				if !acquired {
					return
				}
			}
			defer release()
			waiting := m.ensureProgress(
				account.ID,
				domain.MailboxSyncTriggerAutomatic,
				domain.MailboxSyncPhaseWaiting,
				2,
				seed,
			)
			m.logSyncFlow(
				ctx,
				slog.LevelDebug,
				"邮件同步正在等待全局连接名额",
				account.ID,
				domain.MailboxSyncTriggerAutomatic,
				"waiting",
				waiting,
				slog.String("wait_for", "global_imap_slot"),
			)

			waitCtx, cancelWait := m.withTimeout(queueCtx, m.syncTimeout)
			defer cancelWait()
			releaseSlot, err := m.acquireSyncSlotUntil(waitCtx, retryCtx)
			if err != nil {
				if retryWindowExpired(queueCtx, err) {
					m.logSyncDeferred(
						ctx,
						account.ID,
						domain.MailboxSyncTriggerAutomatic,
						waiting,
						"wait_global_imap_slot",
					)
					m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
					return
				}
				if resourceWaitExpired(queueCtx, err) {
					m.logSyncDeferredWithReason(
						ctx,
						account.ID,
						domain.MailboxSyncTriggerAutomatic,
						waiting,
						"wait_global_imap_slot",
						"resource_wait_timeout",
					)
					m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
					return
				}
				m.logSyncFailure(
					ctx,
					account.ID,
					domain.MailboxSyncTriggerAutomatic,
					waiting,
					"wait_global_imap_slot",
					err,
				)
				m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
				markResult(account.ID, err)
				return
			}
			defer releaseSlot()
			if err := waitCtx.Err(); err != nil {
				if resourceWaitExpired(queueCtx, err) {
					m.logSyncDeferredWithReason(
						ctx,
						account.ID,
						domain.MailboxSyncTriggerAutomatic,
						waiting,
						"wait_global_imap_slot",
						"resource_wait_timeout",
					)
					m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
					return
				}
				m.logSyncFailure(
					ctx,
					account.ID,
					domain.MailboxSyncTriggerAutomatic,
					waiting,
					"wait_global_imap_slot",
					err,
				)
				m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
				markResult(account.ID, err)
				return
			}
			cancelWait()
			if err := workCtx.Err(); err != nil {
				if retryWindowExpiredFromQueue(queueCtx, workCtx) {
					m.logSyncDeferred(
						ctx,
						account.ID,
						domain.MailboxSyncTriggerAutomatic,
						waiting,
						"start_retry_sync",
					)
					m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
					return
				}
				m.logSyncFailure(
					ctx,
					account.ID,
					domain.MailboxSyncTriggerAutomatic,
					waiting,
					"start_sync",
					err,
				)
				m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
				markResult(account.ID, err)
				return
			}

			flow := m.beginProgress(
				account.ID,
				domain.MailboxSyncTriggerAutomatic,
				domain.MailboxSyncPhasePreparing,
				3,
				seed,
			)
			syncCtx, cancelSync := m.withTimeout(netproxy.WithBackgroundManagement(workCtx, ErrSyncDeferred), m.syncTimeout)
			syncErr := m.syncAccountLocked(syncCtx, account.ID, domain.MailboxSyncTriggerAutomatic, flow)
			cancelSync()
			var fbNative *fallbackToNativeGatewayError
			var fbShared *fallbackToSharedWebMailError
			if errors.As(syncErr, &fbNative) {
				releaseSlot()
				release()
				syncErr = m.WithAccountWebMailLock(workCtx, account.ID, func() error {
					webCtx, cancelWeb := m.withTimeout(netproxy.WithBackgroundManagement(workCtx, ErrSyncDeferred), m.syncTimeout)
					defer cancelWeb()
					return m.syncNativeGatewayWithLifecycle(webCtx, account.ID, domain.MailboxSyncTriggerAutomatic, flow, false, fbNative)
				})
			} else if errors.As(syncErr, &fbShared) {
				releaseSlot()
				release()
				webCtx, cancelWeb := m.withTimeout(netproxy.WithBackgroundManagement(workCtx, ErrSyncDeferred), m.syncTimeout)
				syncErr = m.syncSharedWebMailReceiver(webCtx, fbShared.account, fbShared.receiver, fbShared.manual)
				cancelWeb()
				m.observePacingFailure(workCtx, account.ID, syncErr)
			}
			markResult(account.ID, syncErr)
			if !errors.Is(syncErr, ErrSyncPending) {
				m.finishProgress(account.ID, domain.MailboxSyncTriggerAutomatic)
			}
		}()
	}
	wg.Wait()
	return result
}
