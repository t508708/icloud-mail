package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

// SyncAccountWithTimeout bounds queueing and mailbox work separately so a busy
// account or IMAP slot does not consume the mailbox operation's full budget.
func (m *Manager) SyncAccountWithTimeout(ctx context.Context, accountID int64) error {
	return m.syncAccountWithTrigger(ctx, accountID, domain.MailboxSyncTriggerManual)
}

func (m *Manager) SyncAccountFromNotification(ctx context.Context, accountID int64) error {
	return m.syncAccountWithTrigger(ctx, accountID, domain.MailboxSyncTriggerNotification)
}

type currentMailRouteKind uint8

const (
	mailRouteIMAP currentMailRouteKind = iota
	mailRouteSharedWebmail
	mailRouteWebmail
	mailRouteNativeFallback
)

type fallbackToNativeGatewayError struct {
	account domain.Account
	aliases []domain.Alias
}

func (e *fallbackToNativeGatewayError) Error() string {
	return "native mail fallback requires lock-free webmail path"
}

func (m *Manager) classifyCurrentMailRoute(ctx context.Context, accountID int64) (currentMailRouteKind, domain.Account, *domain.MailReceiver, error) {
	account, err := m.repo.GetAccount(ctx, accountID)
	if err != nil {
		return mailRouteIMAP, domain.Account{}, nil, err
	}
	if sharedRepo, ok := m.repo.(sharedReceiverRepository); ok && account.ReceiverID != nil {
		receiver, err := sharedRepo.GetMailReceiver(ctx, *account.ReceiverID)
		if err != nil {
			return mailRouteIMAP, account, nil, err
		}
		if receiver.Shared {
			if receiver.ReceiverType == domain.ReceiveModeWebmail {
				return mailRouteSharedWebmail, account, &receiver, nil
			}
			return mailRouteIMAP, account, &receiver, nil
		}
	}
	transport, err := accountMailTransport(ctx, m.repo, accountID)
	if err != nil {
		return mailRouteIMAP, account, nil, err
	}
	if transport == store.MailTransportWebmail {
		return mailRouteWebmail, account, nil, nil
	}
	if m.NativeMailFallback(ctx, account) {
		return mailRouteNativeFallback, account, nil, nil
	}
	return mailRouteIMAP, account, nil, nil
}

func (m *Manager) resetManualSelfHeal(ctx context.Context, accountID int64) {
	if m.accountLocked(ctx, accountID) {
		return
	}
	if resetter, ok := m.repo.(interface {
		ResetAccountSelfHeal(context.Context, int64, string, time.Time) error
	}); ok {
		if resetErr := resetter.ResetAccountSelfHeal(ctx, accountID, "manual_sync_succeeded", time.Now().UTC()); resetErr != nil {
			slog.WarnContext(ctx, "manual_sync_self_heal_reset_failed",
				slog.Int64("account_id", accountID),
				slog.String("error", resetErr.Error()))
		}
	}
}

type preparedAccountSyncBase struct {
	account  domain.Account
	aliases  []domain.Alias
	failures *failureRecorder
}

func (p *preparedAccountSyncBase) finish(ctx context.Context, syncErr error) {
	if p == nil || p.failures == nil {
		return
	}
	if syncErr != nil && !errors.Is(syncErr, ErrSyncPending) && !errors.Is(syncErr, ErrSyncDeferred) &&
		!isEgressPacedError(syncErr) && !retryWindowInterrupted(ctx, syncErr) {
		p.failures.record(syncErr)
	}
	p.failures.close()
}

func (m *Manager) prepareAccountSyncBase(
	ctx context.Context,
	accountID int64,
	prefetched *fallbackToNativeGatewayError,
	onStage func(string),
) (*preparedAccountSyncBase, error) {
	if m.accountLocked(ctx, accountID) {
		return nil, ErrAccountQuarantined
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var (
		account domain.Account
		enabled []domain.Alias
		err     error
	)
	if prefetched != nil {
		account = prefetched.account
		enabled = prefetched.aliases
	} else {
		if onStage != nil {
			onStage("load_account")
		}
		account, err = m.repo.GetAccount(ctx, accountID)
		if err != nil {
			return nil, err
		}
	}
	if !account.Enabled {
		m.evictMailConnection(accountID)
		return nil, store.ErrAccountDisabled
	}
	failures := newFailureRecorder(m, ctx, accountID, account.UpdatedAt)
	failures.account = &account
	if prefetched == nil {
		if onStage != nil {
			onStage("load_enabled_aliases")
		}
		enabled, err = m.repo.ListEnabledAliasesByAccount(ctx, accountID)
		if err != nil {
			if !errors.Is(err, ErrSyncPending) && !errors.Is(err, ErrSyncDeferred) &&
				!isEgressPacedError(err) && !retryWindowInterrupted(ctx, err) {
				failures.record(err)
			}
			failures.close()
			return nil, err
		}
	}
	return &preparedAccountSyncBase{
		account:  account,
		aliases:  enabled,
		failures: failures,
	}, nil
}

func normalizeWebMailSyncResult(accountID int64, result *domain.MailboxSyncResult, now time.Time) {
	result.State.AccountID = accountID
	if result.State.UIDValidity == 0 {
		result.State.UIDValidity = 1
	}
	if result.State.UpdatedAt.IsZero() {
		result.State.UpdatedAt = now
	}
}

func (m *Manager) publishWebMailAccountResult(
	ctx context.Context,
	account domain.Account,
	aliases []domain.Alias,
	result domain.MailboxSyncResult,
	allowLegacyFallback bool,
) error {
	now := time.Now().UTC()
	if allowLegacyFallback {
		normalizeWebMailSyncResult(account.ID, &result, now)
	}
	var err error
	if repo, ok := m.repo.(interface {
		ApplyAccountWebMailboxSync(context.Context, domain.Account, []domain.Alias, domain.MailboxSyncResult, time.Time) error
	}); ok {
		err = repo.ApplyAccountWebMailboxSync(ctx, account, aliases, result, now)
	} else if allowLegacyFallback {
		result.Reset = true
		err = m.repo.ApplyMailboxSync(ctx, account.ID, account.UpdatedAt, aliases, result, now)
	} else {
		return errors.New("managed account mail persistence unavailable")
	}
	if err != nil {
		return err
	}
	if len(result.ArchivedMessages) > 0 {
		markActiveSyncNewMail(ctx)
	}
	if result.AfterPublish != nil {
		return result.AfterPublish(ctx)
	}
	return nil
}

func (m *Manager) publishWebMailAliasResult(
	ctx context.Context,
	account domain.Account,
	alias domain.Alias,
	result domain.MailboxSyncResult,
	allowLegacyFallback bool,
) error {
	now := time.Now().UTC()
	if allowLegacyFallback {
		normalizeWebMailSyncResult(account.ID, &result, now)
	}
	var err error
	if observed, ok := m.repo.(interface {
		ApplyObservedAliasMailboxSync(context.Context, domain.Account, domain.Alias, domain.MailboxSyncResult, time.Time, bool) error
	}); ok {
		err = observed.ApplyObservedAliasMailboxSync(ctx, account, alias, result, now, true)
	} else if webRepo, ok := m.repo.(webMailRepository); ok {
		err = webRepo.ApplyAliasWebMailboxSync(ctx, account.UpdatedAt, alias, result, now)
	} else if allowLegacyFallback {
		result.Reset = true
		err = m.repo.ApplyMailboxSync(ctx, account.ID, account.UpdatedAt, []domain.Alias{alias}, result, now)
	} else {
		return errors.New("managed native mail persistence unavailable")
	}
	if err != nil {
		return err
	}
	if len(result.ArchivedMessages) > 0 {
		markActiveSyncNewMail(ctx)
	}
	if result.AfterPublish != nil {
		return result.AfterPublish(ctx)
	}
	return nil
}

func (m *Manager) syncNativeGatewayWithLifecycle(
	ctx context.Context,
	accountID int64,
	trigger domain.MailboxSyncTrigger,
	flow syncFlowSnapshot,
	manual bool,
	prefetched *fallbackToNativeGatewayError,
) (syncErr error) {
	defer func() {
		if !isEgressPacedError(syncErr) {
			m.observePacingFailure(ctx, accountID, syncErr)
		}
	}()
	if manual {
		defer func() {
			if syncErr == nil {
				m.resetManualSelfHeal(ctx, accountID)
			}
		}()
	} else if err := m.allowSelfHealSync(ctx, accountID); err != nil {
		return err
	}
	failedOperation := "load_account"
	sensitiveValues := make([]string, 0, 4)
	defer func() {
		if errors.Is(syncErr, ErrSyncDeferred) {
			m.logSyncDeferred(ctx, accountID, trigger, flow, failedOperation)
			return
		}
		if syncErr != nil && !errors.Is(syncErr, ErrSyncPending) && !errors.Is(syncErr, ErrSyncDeferred) &&
			retryWindowInterrupted(ctx, syncErr) {
			m.logSyncDeferred(ctx, accountID, trigger, flow, failedOperation)
			return
		}
		m.logSyncFailure(ctx, accountID, trigger, flow, failedOperation, syncErr, sensitiveValues...)
	}()
	base, err := m.prepareAccountSyncBase(ctx, accountID, prefetched, func(stage string) {
		failedOperation = stage
	})
	if err != nil {
		return err
	}
	defer func() { base.finish(ctx, syncErr) }()
	sensitiveValues = append(sensitiveValues, base.account.Email, base.account.PasswordCiphertext)
	for _, alias := range base.aliases {
		sensitiveValues = append(sensitiveValues, alias.Address)
	}
	failedOperation = "sync_native_webmail"
	return m.syncNativeGatewayAccount(ctx, base.account, base.aliases)
}

func (m *Manager) executeAccountSync(
	ctx context.Context,
	waitCtx context.Context,
	accountID int64,
	trigger domain.MailboxSyncTrigger,
	seed syncFlowSeed,
	waiting syncFlowSnapshot,
	cancelWait func(),
	useSyncTimeout bool,
) (retErr error) {
	ctx, done := m.trackAccountWork(ctx, accountID)
	defer done()
	if m.accountLocked(ctx, accountID) {
		return ErrAccountQuarantined
	}
	defer func() { m.reportLocked(ctx, accountID, retErr) }()
	manual := trigger == domain.MailboxSyncTriggerManual && netproxy.ManualEgress(ctx)
	if !manual {
		if err := m.allowSelfHealSync(ctx, accountID); err != nil {
			m.observePacingFailure(ctx, accountID, err)
			return err
		}
	}
	if trigger != domain.MailboxSyncTriggerAutomatic {
		drainCtx := ctx
		var cancelDrain context.CancelFunc
		if useSyncTimeout {
			drainCtx, cancelDrain = m.withTimeout(ctx, m.syncTimeout)
		}
		m.drainBeforeReceiveUnlocked(drainCtx, accountID)
		if cancelDrain != nil {
			cancelDrain()
		}
	}

	kind, account, receiver, routeErr := m.classifyCurrentMailRoute(ctx, accountID)
	if routeErr == nil {
		switch kind {
		case mailRouteSharedWebmail:
			if !account.Enabled {
				m.evictMailConnection(accountID)
				return store.ErrAccountDisabled
			}
			if cancelWait != nil {
				cancelWait()
			}
			flow := m.beginProgress(accountID, trigger, domain.MailboxSyncPhasePreparing, 3, seed)
			if trigger == domain.MailboxSyncTriggerManual {
				m.logSyncBatchStarted(ctx, accountID, trigger, flow)
			}
			syncCtx := ctx
			var cancelSync context.CancelFunc
			if useSyncTimeout {
				syncCtx, cancelSync = m.withTimeout(ctx, m.syncTimeout)
				defer cancelSync()
			}
			err := m.syncSharedWebMailReceiver(syncCtx, account, *receiver, manual)
			m.observePacingFailure(syncCtx, accountID, err)
			if err == nil && manual {
				m.resetManualSelfHeal(syncCtx, accountID)
			}
			return err

		case mailRouteWebmail:
			if !m.isValidSelfHealProbe(ctx, accountID) {
				return ErrSyncDeferred
			}
			started := false
			err := m.WithAccountWebMailLock(waitCtx, accountID, func() error {
				if cancelWait != nil {
					cancelWait()
				}
				flow := m.beginProgress(accountID, trigger, domain.MailboxSyncPhasePreparing, 3, seed)
				started = true
				if trigger == domain.MailboxSyncTriggerManual {
					m.logSyncBatchStarted(ctx, accountID, trigger, flow)
				}
				syncCtx := ctx
				var cancelSync context.CancelFunc
				if useSyncTimeout {
					syncCtx, cancelSync = m.withTimeout(ctx, m.syncTimeout)
					defer cancelSync()
				}
				probeErr := m.syncWebMailSelfHealProbeLocked(syncCtx, accountID)
				m.observePacingFailure(syncCtx, accountID, probeErr)
				if probeErr == nil && manual {
					m.resetManualSelfHeal(syncCtx, accountID)
				}
				return probeErr
			})
			if err != nil && !started {
				m.logSyncFailure(ctx, accountID, trigger, waiting, "wait_sync_resources", err)
			}
			return err

		case mailRouteNativeFallback:
			started := false
			err := m.WithAccountWebMailLock(waitCtx, accountID, func() error {
				if cancelWait != nil {
					cancelWait()
				}
				flow := m.beginProgress(accountID, trigger, domain.MailboxSyncPhasePreparing, 3, seed)
				started = true
				if trigger == domain.MailboxSyncTriggerManual {
					m.logSyncBatchStarted(ctx, accountID, trigger, flow)
				}
				syncCtx := ctx
				var cancelSync context.CancelFunc
				if useSyncTimeout {
					syncCtx, cancelSync = m.withTimeout(ctx, m.syncTimeout)
					defer cancelSync()
				}
				return m.syncNativeGatewayWithLifecycle(syncCtx, accountID, trigger, flow, manual, nil)
			})
			if err != nil && !started {
				m.logSyncFailure(ctx, accountID, trigger, waiting, "wait_sync_resources", err)
			}
			return err
		}
	}

	started := false
	var lastFlow syncFlowSnapshot
	err := m.WithAccountIMAPSlot(waitCtx, accountID, func() error {
		if cancelWait != nil {
			cancelWait()
		}
		flow := m.beginProgress(
			accountID,
			trigger,
			domain.MailboxSyncPhasePreparing,
			3,
			seed,
		)
		lastFlow = flow
		started = true
		if trigger == domain.MailboxSyncTriggerManual {
			m.logSyncBatchStarted(ctx, accountID, trigger, flow)
		}
		syncCtx := ctx
		var cancelSync context.CancelFunc
		if useSyncTimeout {
			syncCtx, cancelSync = m.withTimeout(ctx, m.syncTimeout)
			defer cancelSync()
		}
		return m.syncAccountLocked(syncCtx, accountID, trigger, flow)
	})
	if err != nil && !started {
		m.logSyncFailure(ctx, accountID, trigger, waiting, "wait_sync_resources", err)
		return err
	}
	var fbNative *fallbackToNativeGatewayError
	if errors.As(err, &fbNative) {
		return m.WithAccountWebMailLock(ctx, accountID, func() error {
			syncCtx := ctx
			var cancelSync context.CancelFunc
			if useSyncTimeout {
				syncCtx, cancelSync = m.withTimeout(ctx, m.syncTimeout)
				defer cancelSync()
			}
			return m.syncNativeGatewayWithLifecycle(syncCtx, accountID, trigger, lastFlow, manual, fbNative)
		})
	}
	var fbShared *fallbackToSharedWebMailError
	if errors.As(err, &fbShared) {
		syncCtx := ctx
		var cancelSync context.CancelFunc
		if useSyncTimeout {
			syncCtx, cancelSync = m.withTimeout(ctx, m.syncTimeout)
			defer cancelSync()
		}
		sharedErr := m.syncSharedWebMailReceiver(syncCtx, fbShared.account, fbShared.receiver, fbShared.manual)
		m.observePacingFailure(syncCtx, accountID, sharedErr)
		if sharedErr == nil && manual {
			m.resetManualSelfHeal(syncCtx, accountID)
		}
		return sharedErr
	}
	return err
}

func (m *Manager) syncAccountWithTrigger(ctx context.Context, accountID int64, trigger domain.MailboxSyncTrigger) error {
	seed := m.newSyncFlowSeed()
	waiting := m.ensureProgress(
		accountID,
		trigger,
		domain.MailboxSyncPhaseWaiting,
		2,
		seed,
	)
	m.logSyncFlow(
		ctx,
		slog.LevelDebug,
		"邮件同步正在等待执行资源",
		accountID,
		trigger,
		"waiting",
		waiting,
		slog.String("wait_for", "account_lock_and_global_imap_slot"),
	)
	defer m.finishProgress(accountID, trigger)
	waitCtx, cancelWait := m.withTimeout(ctx, m.syncTimeout)
	defer cancelWait()
	return m.executeAccountSync(ctx, waitCtx, accountID, trigger, seed, waiting, cancelWait, true)
}

// QueueAccountSync starts a deduplicated manual sync outside the HTTP request
// lifetime. Pending batches continue until the account catches up or the
// worker context ends.
func (m *Manager) QueueAccountSync(ctx context.Context, accountID int64) error {
	if m.accountLocked(ctx, accountID) {
		return ErrAccountQuarantined
	}
	if ctx == nil {
		return errors.New("manual sync context must not be nil")
	}
	if accountID < 1 {
		return errors.New("manual sync account ID must be positive")
	}
	if !netproxy.ManualEgress(ctx) {
		if err := m.allowSelfHealSync(ctx, accountID); err != nil {
			return err
		}
	}
	if _, err := accountMailTransport(ctx, m.repo, accountID); err != nil {
		return err
	}

	m.manualMu.Lock()
	if m.stopping.Load() {
		m.manualMu.Unlock()
		return context.Canceled
	}
	if _, exists := m.manualJobs[accountID]; exists {
		m.manualMu.Unlock()
		return ErrSyncQueued
	}
	if err := ctx.Err(); err != nil {
		m.manualMu.Unlock()
		return err
	}
	seed := m.newSyncFlowSeed()
	m.manualJobs[accountID] = seed
	m.manualMu.Unlock()
	queued := m.ensureProgress(
		accountID,
		domain.MailboxSyncTriggerManual,
		domain.MailboxSyncPhaseQueued,
		0,
		seed,
	)
	m.logSyncFlow(
		ctx,
		slog.LevelInfo,
		"邮件同步已排队",
		accountID,
		domain.MailboxSyncTriggerManual,
		"run_queued",
		queued,
	)

	go m.runQueuedAccountSync(ctx, accountID, seed)
	return ErrSyncQueued
}

func (m *Manager) runQueuedAccountSync(ctx context.Context, accountID int64, seed syncFlowSeed) {
	defer m.finishManualJob(accountID)
	defer m.finishProgress(accountID, domain.MailboxSyncTriggerManual)
	batches := 0
	for {
		syncErr := m.syncQueuedAccount(ctx, accountID, seed)
		if errors.Is(syncErr, ErrSyncPending) {
			batches++
			if batches >= 128 {
				if flow, active := m.currentSyncFlow(accountID, domain.MailboxSyncTriggerManual); active {
					m.logSyncDeferred(ctx, accountID, domain.MailboxSyncTriggerManual, flow, "continue_batch_limit")
				}
				return
			}
			continue
		}
		return
	}
}

// syncQueuedAccount waits for the account and global IMAP slot until the
// worker context is canceled. Once both resources are held, mailbox work gets
// its own bounded timeout so a slow server cannot block shutdown forever.
func (m *Manager) syncQueuedAccount(ctx context.Context, accountID int64, seed syncFlowSeed) error {
	waiting := m.ensureProgress(
		accountID,
		domain.MailboxSyncTriggerManual,
		domain.MailboxSyncPhaseWaiting,
		2,
		seed,
	)
	m.logSyncFlow(
		ctx,
		slog.LevelDebug,
		"邮件同步正在等待执行资源",
		accountID,
		domain.MailboxSyncTriggerManual,
		"waiting",
		waiting,
		slog.String("wait_for", "account_lock_and_global_imap_slot"),
	)
	return m.executeAccountSync(ctx, ctx, accountID, domain.MailboxSyncTriggerManual, seed, waiting, nil, true)
}

func (m *Manager) finishManualJob(accountID int64) {
	m.manualMu.Lock()
	delete(m.manualJobs, accountID)
	m.closeManualDoneLocked()
	m.manualMu.Unlock()
}

func (m *Manager) closeManualDoneLocked() {
	if !m.stopping.Load() || len(m.manualJobs) != 0 || m.manualDoneClosed {
		return
	}
	close(m.manualDone)
	m.manualDoneClosed = true
}

func (m *Manager) waitForManualJobs() {
	m.manualMu.Lock()
	if !m.stopping.Load() {
		m.manualMu.Unlock()
		return
	}
	done := m.manualDone
	m.manualMu.Unlock()
	<-done
}

func (m *Manager) SyncAccount(ctx context.Context, accountID int64) error {
	if m.accountLocked(ctx, accountID) {
		return ErrAccountQuarantined
	}
	seed := m.newSyncFlowSeed()
	waiting := m.ensureProgress(
		accountID,
		domain.MailboxSyncTriggerManual,
		domain.MailboxSyncPhaseWaiting,
		2,
		seed,
	)
	m.logSyncFlow(
		ctx,
		slog.LevelDebug,
		"邮件同步正在等待执行资源",
		accountID,
		domain.MailboxSyncTriggerManual,
		"waiting",
		waiting,
		slog.String("wait_for", "account_lock_and_global_imap_slot"),
	)
	defer m.finishProgress(accountID, domain.MailboxSyncTriggerManual)
	return m.executeAccountSync(ctx, ctx, accountID, domain.MailboxSyncTriggerManual, seed, waiting, nil, false)
}

// WithAccountIMAPSlot serializes work for one account and includes it in the
// global IMAP connection limit. Keeping this acquisition order prevents a
// worker holding a global slot while it waits for another operation on the
// same account.
func (m *Manager) WithAccountIMAPSlot(ctx context.Context, accountID int64, operation func() error) error {
	if operation == nil {
		return errors.New("account IMAP operation must not be nil")
	}
	release, err := m.acquireIMAPAccountUntil(ctx, nil, accountID)
	if err != nil {
		return err
	}
	defer release()
	releaseSlot, err := m.acquireSyncSlot(ctx)
	if err != nil {
		return err
	}
	defer releaseSlot()
	if err := ctx.Err(); err != nil {
		return err
	}
	return operation()
}

func (m *Manager) syncAccountLocked(
	ctx context.Context,
	accountID int64,
	trigger domain.MailboxSyncTrigger,
	flow syncFlowSnapshot,
) (syncErr error) {
	isHandoffError := func(err error) bool {
		var fbNative *fallbackToNativeGatewayError
		var fbShared *fallbackToSharedWebMailError
		return errors.As(err, &fbNative) || errors.As(err, &fbShared)
	}
	if m.accountLocked(ctx, accountID) {
		return ErrAccountQuarantined
	}
	defer func() {
		if !isHandoffError(syncErr) && !isEgressPacedError(syncErr) {
			m.observePacingFailure(ctx, accountID, syncErr)
		}
	}()
	manual := trigger == domain.MailboxSyncTriggerManual && netproxy.ManualEgress(ctx)
	if manual {
		defer func() {
			if syncErr != nil {
				return
			}
			m.resetManualSelfHeal(ctx, accountID)
		}()
	} else if err := m.allowSelfHealSync(ctx, accountID); err != nil {
		return err
	}
	if repository, ok := m.repo.(sharedReceiverRepository); ok {
		account, err := m.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if account.ReceiverID != nil {
			receiver, err := repository.GetMailReceiver(ctx, *account.ReceiverID)
			if err != nil {
				return err
			}
			if receiver.Shared {
				if !account.Enabled {
					m.evictMailConnection(accountID)
					return store.ErrAccountDisabled
				}
				if receiver.ReceiverType == domain.ReceiveModeWebmail {
					return &fallbackToSharedWebMailError{account: account, receiver: receiver, manual: manual}
				}
				return m.syncSharedReceiverForTarget(withNativeRoute(ctx, m.repo, m.cipher, account, &receiver), account, receiver, manual)
			}
		}
	}
	transport, err := accountMailTransport(ctx, m.repo, accountID)
	if err != nil {
		return err
	}
	if transport == "webmail" {
		return ErrSyncDeferred
	}
	failedOperation := "check_context"
	sensitiveValues := make([]string, 0, 4)
	defer func() {
		if isHandoffError(syncErr) {
			return
		}
		if errors.Is(syncErr, ErrSyncDeferred) {
			m.logSyncDeferred(ctx, accountID, trigger, flow, failedOperation)
			return
		}
		if syncErr != nil && !errors.Is(syncErr, ErrSyncPending) && !errors.Is(syncErr, ErrSyncDeferred) &&
			retryWindowInterrupted(ctx, syncErr) {
			m.logSyncDeferred(ctx, accountID, trigger, flow, failedOperation)
			return
		}
		m.logSyncFailure(ctx, accountID, trigger, flow, failedOperation, syncErr, sensitiveValues...)
	}()
	if err := ctx.Err(); err != nil {
		return err
	}

	failedOperation = "load_account"
	account, err := m.repo.GetAccount(ctx, accountID)
	if err != nil {
		return err
	}
	sensitiveValues = append(sensitiveValues, account.Email, account.PasswordCiphertext)
	failedOperation = "validate_account_enabled"
	if !account.Enabled {
		m.evictMailConnection(accountID)
		return store.ErrAccountDisabled
	}
	if !manual && !m.isValidSelfHealProbe(ctx, accountID) && domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
		return domain.ErrIMAPAuthenticationPaused
	}
	m.logSyncFlow(
		ctx,
		slog.LevelDebug,
		"已读取邮件同步账号配置",
		accountID,
		trigger,
		"account_loaded",
		flow,
	)
	failures := newFailureRecorder(m, ctx, accountID, account.UpdatedAt)
	failures.account = &account
	defer failures.close()
	defer func() {
		if syncErr != nil && !isHandoffError(syncErr) && !errors.Is(syncErr, ErrSyncPending) && !errors.Is(syncErr, ErrSyncDeferred) &&
			!isEgressPacedError(syncErr) && !retryWindowInterrupted(ctx, syncErr) {
			failures.record(syncErr)
		}
	}()

	failedOperation = "load_enabled_aliases"
	enabled, err := m.repo.ListEnabledAliasesByAccount(ctx, accountID)
	if err != nil {
		return err
	}
	for _, alias := range enabled {
		sensitiveValues = append(sensitiveValues, alias.Address)
	}
	if m.NativeMailFallback(ctx, account) {
		return &fallbackToNativeGatewayError{account: account, aliases: enabled}
	}
	failedOperation = "load_legacy_snapshot_positions"
	snapshotPositions, err := m.repo.ListMailboxSnapshotPositions(ctx, accountID)
	if err != nil {
		return fmt.Errorf("读取旧版邮件快照位置: %w", err)
	}
	failedOperation = "load_incremental_cursor"
	state, err := m.repo.GetIMAPSyncState(ctx, accountID)
	var previousState *domain.IMAPSyncState
	switch {
	case err == nil:
		previousState = &state
	case errors.Is(err, store.ErrNotFound):
		// A missing state is the expected first-sync path.
	default:
		return fmt.Errorf("读取 IMAP 增量游标: %w", err)
	}
	preparedAttrs := []slog.Attr{
		slog.Int("enabled_alias_count", len(enabled)),
		slog.Bool("has_previous_cursor", previousState != nil),
	}
	if previousState != nil {
		preparedAttrs = append(
			preparedAttrs,
			slog.Uint64("uid_validity", uint64(previousState.UIDValidity)),
			slog.Uint64("cursor_uid", uint64(previousState.LastUID)),
		)
	}
	m.logSyncFlow(
		ctx,
		slog.LevelDebug,
		"邮件同步范围准备完成",
		accountID,
		trigger,
		"prepared",
		flow,
		preparedAttrs...,
	)

	failedOperation = "decrypt_credentials"
	password, err := m.decryptAccountPassword(account)
	if err != nil {
		return fmt.Errorf("解密 IMAP 凭据: %w", err)
	}
	sensitiveValues = append(sensitiveValues, password)
	fetchCtx := domain.WithMailboxSyncProgressReporter(ctx, func(update domain.MailboxSyncProgressUpdate) {
		m.reportProgress(accountID, trigger, update)
	})
	if err := m.waitForFetchInterval(fetchCtx, accountID); err != nil {
		return err
	}
	failedOperation = "fetch_incremental"
	fetch := m.fetcher.FetchIncremental
	active, _ := ctx.Value(activeReceiveContextKey{}).(bool)
	if active {
		bounded, ok := m.fetcher.(activeAccountFetcher)
		if !ok {
			return errors.New("active account fetcher unavailable")
		}
		fetch = bounded.FetchActiveIncremental
	}
	fetchCtx = m.archiveFetchContext(fetchCtx, account)
	result, err := fetch(fetchCtx, account, password, enabled, previousState, snapshotPositions)
	password = ""
	if err != nil {
		if m.useNativeMailFallback(fetchCtx, account, err) {
			return &fallbackToNativeGatewayError{account: account, aliases: enabled}
		}
		wrapped := fmt.Errorf("fetch IMAP mailbox increment: %w", err)
		if isTransientIMAPTransportError(err) {
			return &transientIMAPSyncError{cause: wrapped}
		}
		return wrapped
	}
	// Only open a background flow log when the fetch has work to report.
	reportBatch := trigger == domain.MailboxSyncTriggerManual || flow.batch > 1 || result.HasMore ||
		result.Reset || result.RecoveryBoundaryUID != 0 || len(result.ArchivedMessages) > 0 || len(result.LegacySnapshotUpdates) > 0
	if reportBatch && trigger != domain.MailboxSyncTriggerManual {
		m.logSyncBatchStarted(ctx, accountID, trigger, flow)
	}
	saving, ok := m.reportCursorProgress(accountID, trigger, previousState, result)
	if !ok {
		saving = flow
		saving.stage = domain.MailboxSyncPhaseSaving
	}
	m.logSyncFlow(
		ctx,
		slog.LevelDebug,
		"正在保存同步结果",
		accountID,
		trigger,
		"stage_started",
		saving,
		slog.Int("result_count", len(result.ArchivedMessages)),
		slog.Uint64("cursor_uid", uint64(result.State.LastUID)),
		slog.Uint64("target_uid", uint64(result.TargetUID)),
		slog.Bool("has_more", result.HasMore),
		slog.Bool("cursor_reset", result.Reset),
	)
	failedOperation = "save_result"
	now := time.Now().UTC()
	var publishErr error
	if repo, ok := m.repo.(interface {
		ApplyObservedMailboxSync(context.Context, domain.Account, []domain.Alias, domain.MailboxSyncResult, time.Time) error
	}); ok {
		publishErr = repo.ApplyObservedMailboxSync(ctx, account, enabled, result, now)
	} else {
		publishErr = m.repo.ApplyMailboxSync(ctx, accountID, account.UpdatedAt, enabled, result, now)
	}
	if errors.Is(publishErr, store.ErrAliasMailboxSyncStale) {
		return ErrSyncDeferred
	}
	if err := publishErr; err != nil {
		return fmt.Errorf("批量保存 IMAP 同步结果: %w", err)
	}
	committed, committedOK := domain.IMAPSyncState{}, false
	if active {
		// A concurrent credential/alias edit can discard publication. Never mark
		// that observation fresh merely because the compatibility store returned nil.
		state, err := m.repo.GetIMAPSyncState(ctx, accountID)
		if err != nil {
			return err
		}
		if state.UIDValidity != result.State.UIDValidity || state.LastUID < result.State.LastUID || state.UpdatedAt.Before(result.State.UpdatedAt) {
			return ErrSyncDeferred
		}
		committed, committedOK = state, true
	}
	cursorAdvanced := previousState == nil || result.Reset || result.State.UIDValidity != previousState.UIDValidity || result.State.LastUID > previousState.LastUID
	if cursorAdvanced && result.AfterPublish != nil {
		if !committedOK {
			state, err := m.repo.GetIMAPSyncState(ctx, accountID)
			switch {
			case err == nil:
				committed, committedOK = state, true
			case errors.Is(err, store.ErrNotFound):
				committedOK = false
			default:
				return err
			}
		}
		persisted := committedOK &&
			committed.UIDValidity == result.State.UIDValidity &&
			committed.LastUID >= result.State.LastUID &&
			(result.State.UpdatedAt.IsZero() || !committed.UpdatedAt.Before(result.State.UpdatedAt)) &&
			(previousState == nil ||
				committed.UIDValidity != previousState.UIDValidity ||
				committed.LastUID > previousState.LastUID ||
				(result.Reset && committed.UpdatedAt.After(previousState.UpdatedAt)))
		if persisted {
			if err := result.AfterPublish(ctx); err != nil {
				return err
			}
		}
	}
	if active && cursorAdvanced {
		newMail := (previousState == nil && (committed.LastUID > 0 || result.State.LastUID > 0)) ||
			(previousState != nil && (committed.UIDValidity != previousState.UIDValidity ||
				committed.LastUID > previousState.LastUID ||
				result.State.UIDValidity != previousState.UIDValidity ||
				result.State.LastUID > previousState.LastUID)) ||
			len(result.ArchivedMessages) > 0
		if newMail {
			markActiveSyncNewMail(ctx)
		}
	}
	if active && reportBatch {
		m.logger.Info("主号共享增量收件完成", "operation", "active_mail_sync", "account_id", accountID,
			"message_count", len(result.ArchivedMessages), "cursor_uid", result.State.LastUID,
			"has_more", result.HasMore, "recovery_boundary_uid", result.RecoveryBoundaryUID,
			"connection_reused", result.ConnectionReused,
			"connection_setup_ms", result.ConnectionSetupDuration.Milliseconds(),
			"mailbox_read_ms", result.MailboxReadDuration.Milliseconds())
	}
	m.logSyncFlow(
		ctx,
		slog.LevelDebug,
		"邮件同步批次已保存",
		accountID,
		trigger,
		"batch_saved",
		saving,
		slog.Int("result_count", len(result.ArchivedMessages)),
		slog.Uint64("cursor_uid", uint64(result.State.LastUID)),
		slog.Uint64("target_uid", uint64(result.TargetUID)),
		slog.Bool("has_more", result.HasMore),
	)
	if result.HasMore {
		if !result.Reset && previousState != nil && previousState.UIDValidity == result.State.UIDValidity && result.State.LastUID <= previousState.LastUID {
			m.logSyncFlow(
				ctx,
				slog.LevelWarn,
				"邮件同步批次未推进 UID 游标，暂停本轮续跑",
				accountID,
				trigger,
				"batch_no_progress",
				saving,
				slog.Uint64("uid_validity", uint64(result.State.UIDValidity)),
				slog.Uint64("cursor_uid", uint64(result.State.LastUID)),
			)
			return ErrSyncDeferred
		}
		m.logSyncFlow(
			ctx,
			slog.LevelInfo,
			"邮件同步批次完成，仍有邮件等待后续批次",
			accountID,
			trigger,
			"batch_completed",
			saving,
			slog.Int("next_batch", saving.batch+1),
			slog.Uint64("cursor_uid", uint64(result.State.LastUID)),
			slog.Uint64("target_uid", uint64(result.TargetUID)),
		)
		return ErrSyncPending
	}
	failedOperation = "complete_run"
	m.reportProgress(accountID, trigger, domain.MailboxSyncProgressUpdate{
		Phase:   domain.MailboxSyncPhaseSaving,
		Percent: 100,
	})
	if !reportBatch {
		return nil
	}
	completed, ok := m.currentSyncFlow(accountID, trigger)
	if !ok {
		completed = saving
		completed.percent = 100
	}
	completed.stage = domain.MailboxSyncPhase("completed")
	m.logSyncFlow(
		ctx,
		slog.LevelInfo,
		"邮件同步完成",
		accountID,
		trigger,
		"run_completed",
		completed,
		slog.Int("result_count", len(result.ArchivedMessages)),
		slog.Uint64("cursor_uid", uint64(result.State.LastUID)),
		slog.Uint64("target_uid", uint64(result.TargetUID)),
	)
	return nil
}

type transientIMAPSyncError struct {
	cause error
}

func (e *transientIMAPSyncError) Error() string { return e.cause.Error() }

func (e *transientIMAPSyncError) Unwrap() error { return e.cause }

func isTransientIMAPSyncFailure(err error) bool {
	var transient *transientIMAPSyncError
	return errors.As(err, &transient)
}

func isTransientIMAPTransportError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) {
		return true
	}
	var networkError net.Error
	if errors.As(err, &networkError) && (networkError.Timeout() || networkError.Temporary()) {
		return true
	}
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		message := strings.ToLower(strings.TrimSpace(cause.Error()))
		switch message {
		case "imap: connection closed", "imap: connection closed during command execution":
			return true
		}
		if strings.Contains(message, "imap: connection closed") ||
			strings.Contains(message, "unexpected eof") ||
			strings.Contains(message, "i/o timeout") ||
			strings.Contains(message, "connection timed out") ||
			strings.Contains(message, "operation timed out") ||
			strings.Contains(message, "connection reset") ||
			strings.Contains(message, "broken pipe") ||
			strings.Contains(message, "forcibly closed") ||
			strings.Contains(message, "connection was aborted") ||
			strings.Contains(message, "wsasend") ||
			strings.Contains(message, "wsarecv") {
			return true
		}
	}
	return false
}
