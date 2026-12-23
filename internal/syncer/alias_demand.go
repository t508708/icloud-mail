package syncer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type aliasDemandRepository interface {
	GetAlias(context.Context, int64) (domain.Alias, error)
	GetAliasIMAPSyncState(context.Context, int64) (domain.IMAPSyncState, error)
	ApplyAliasMailboxSync(context.Context, time.Time, domain.Alias, domain.MailboxSyncResult, time.Time) error
}

type aliasDemandFetcher interface {
	FetchAliasIncremental(context.Context, domain.Account, string, domain.Alias, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error)
}

type aliasDemandFlight struct {
	done     chan struct{}
	err      error
	finished time.Time
	cancel   context.CancelFunc
	waiters  int
}

const aliasDemandSyncReuseInterval = 2 * time.Second

// SyncAliasOnDemand shares a bounded receive run between concurrent readers.
// Only a caught-up result may be reused for the next two seconds.
func (m *Manager) SyncAliasOnDemand(ctx context.Context, aliasID int64) error {
	if aliasID < 1 || ctx == nil {
		return errors.New("alias demand requires an ID and context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.demandMu.Lock()
	if m.stopping.Load() {
		m.demandMu.Unlock()
		return context.Canceled
	}
	var cached time.Time
	if flight := m.demandFlights[aliasID]; flight != nil {
		if flight.finished.IsZero() {
			flight.waiters++
			m.demandMu.Unlock()
			return m.waitAliasDemand(ctx, aliasID, flight)
		}
		if time.Since(flight.finished) < aliasDemandSyncReuseInterval {
			cached = flight.finished
		}
	}
	if m.demandFlights == nil {
		m.demandFlights = make(map[int64]*aliasDemandFlight)
	}
	if len(m.demandFlights) >= 1024 {
		for id, flight := range m.demandFlights {
			if !flight.finished.IsZero() && time.Since(flight.finished) >= aliasDemandSyncReuseInterval {
				delete(m.demandFlights, id)
			}
		}
	}
	if len(m.demandFlights) >= 4096 && m.demandFlights[aliasID] == nil {
		m.demandMu.Unlock()
		return ErrSyncDeferred
	}
	// Reserve capacity before starting a goroutine, including time spent waiting
	// for the account or the global fetch slot.
	select {
	case m.demandSlots <- struct{}{}:
	default:
		m.demandMu.Unlock()
		return ErrSyncDeferred
	}
	sharedCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.syncTimeout)
	flight := &aliasDemandFlight{done: make(chan struct{}), cancel: cancel, waiters: 1}
	m.demandFlights[aliasID] = flight
	m.demandJobs.Add(1)
	m.demandMu.Unlock()

	go func() {
		defer m.demandJobs.Done()
		defer cancel()
		err := errors.New("alias demand worker interrupted")
		defer func() {
			if recover() != nil {
				err = errors.New("alias demand worker interrupted")
			}
			m.demandMu.Lock()
			flight.err = err
			flight.cancel = nil
			if err == nil && sharedCtx.Err() == nil {
				flight.finished = cached
				if cached.IsZero() {
					flight.finished = time.Now()
				}
			} else if m.demandFlights[aliasID] == flight {
				delete(m.demandFlights, aliasID)
			}
			// Readers can use the committed pages. Leave no freshness entry
			// so the next request continues immediately from the saved cursor.
			if errors.Is(err, ErrSyncPending) {
				flight.err = nil
			}
			<-m.demandSlots
			close(flight.done)
			m.demandMu.Unlock()
		}()
		if cached.IsZero() {
			err = m.syncAliasDemand(sharedCtx, aliasID)
		} else {
			err = m.checkCachedAliasDemand(sharedCtx, aliasID)
		}
	}()
	return m.waitAliasDemand(ctx, aliasID, flight)
}

func (m *Manager) waitAliasDemand(ctx context.Context, aliasID int64, flight *aliasDemandFlight) error {
	select {
	case <-ctx.Done():
		m.demandMu.Lock()
		flight.waiters--
		if flight.waiters == 0 && flight.cancel != nil {
			delete(m.demandFlights, aliasID)
			flight.cancel()
		}
		m.demandMu.Unlock()
		return ctx.Err()
	case <-flight.done:
		return flight.err
	}
}

// A cached fetch must still respect a disabled receiver or a new isolation.
func (m *Manager) checkCachedAliasDemand(ctx context.Context, aliasID int64) error {
	repo, ok := m.repo.(aliasDemandRepository)
	if !ok {
		return errors.New("alias demand persistence unavailable")
	}
	alias, err := repo.GetAlias(ctx, aliasID)
	if err != nil {
		return err
	}
	if !alias.Enabled {
		return store.ErrAccountDisabled
	}
	account, err := m.repo.GetAccount(ctx, alias.AccountID)
	if err != nil {
		return err
	}
	if !account.Enabled {
		return store.ErrAccountDisabled
	}
	if _, err := accountMailTransport(ctx, m.repo, alias.AccountID); err != nil {
		return err
	}
	return m.allowSelfHealSync(ctx, alias.AccountID)
}

func (m *Manager) stopDemandFlights() {
	m.demandMu.Lock()
	m.stopping.Store(true)
	for _, flight := range m.demandFlights {
		if flight.cancel != nil {
			flight.cancel()
		}
	}
	m.demandMu.Unlock()
	m.demandJobs.Wait()
}

func (m *Manager) syncAliasDemand(ctx context.Context, aliasID int64) (retErr error) {
	failedOperation := "load_alias"
	var accountID int64
	var transport string
	var sensitive []string
	defer func() {
		if retErr == nil || m == nil || m.logger == nil || errors.Is(retErr, context.Canceled) || errors.Is(retErr, ErrSyncPending) {
			return
		}
		m.logger.Warn("单邮箱按需获取失败", "account_id", accountID, "alias_id", aliasID, "transport", transport,
			"request_id", domain.MailboxRequestID(ctx), "operation", "alias_demand_sync",
			"failed_operation", failedOperation,
			"error_context", redactSyncLogText(retErr.Error(), sensitive...))
	}()
	repo, ok := m.repo.(aliasDemandRepository)
	if !ok {
		return errors.New("alias demand persistence unavailable")
	}
	alias, err := repo.GetAlias(ctx, aliasID)
	if err != nil {
		return err
	}
	if !alias.Enabled {
		return store.ErrAccountDisabled
	}
	accountID = alias.AccountID
	sensitive = append(sensitive, alias.Address, alias.CredentialCiphertext, alias.APIKeyPrefix)
	failedOperation = "wait_for_account"
	ctx, cancel := context.WithTimeout(ctx, m.syncTimeout)
	defer cancel()
	drained := false
	oldPending := false
	batch := func() error {
		failedOperation = "load_account"
		account, err := m.repo.GetAccount(ctx, alias.AccountID)
		if err != nil {
			return err
		}
		sensitive = append(sensitive, account.Email, account.IMAPUsername, account.PasswordCiphertext)
		current, err := repo.GetAlias(ctx, aliasID)
		if err != nil {
			return err
		}
		if !account.Enabled || !current.Enabled || current.AccountID != account.ID {
			return store.ErrAccountDisabled
		}
		if err := m.allowSelfHealSync(ctx, account.ID); err != nil {
			return err
		}
		if !drained {
			oldPending = m.drainBeforeReceiveLocked(ctx, account.ID)
			drained = true
		}
		transport, err = accountMailTransport(ctx, m.repo, account.ID)
		if err != nil {
			return err
		}
		if sharedRepo, ok := m.repo.(sharedReceiverRepository); ok && account.ReceiverID != nil {
			receiver, err := sharedRepo.GetMailReceiver(ctx, *account.ReceiverID)
			if err != nil {
				return err
			}
			if receiver.Shared {
				return m.syncSharedReceiver(withNativeRoute(ctx, m.repo, m.cipher, account, &receiver), account, receiver)
			}
		}
		useWebMail := transport == store.MailTransportWebmail || m.NativeMailFallback(ctx, account)
		if !useWebMail && domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
			return domain.ErrIMAPAuthenticationPaused
		}
		failedOperation = "wait_for_fetch_interval"
		if err := m.waitForFetchInterval(ctx, account.ID); err != nil {
			return err
		}
		failedOperation = "load_mailbox_state"
		state, err := repo.GetAliasIMAPSyncState(ctx, aliasID)
		var previous *domain.IMAPSyncState
		if err == nil {
			previous = &state
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		allPositions, err := m.repo.ListMailboxSnapshotPositions(ctx, account.ID)
		if err != nil {
			return err
		}
		positions := make(map[int64]domain.MailboxSnapshotPosition)
		if position, exists := allPositions[aliasID]; exists {
			positions[aliasID] = position
		}
		knownAliases, err := m.repo.ListEnabledAliasesByAccount(ctx, account.ID)
		if err != nil {
			return err
		}
		var result domain.MailboxSyncResult
		failedOperation = "fetch"
		if useWebMail {
			if m.webMailFetcher == nil {
				return errors.New("web mail receiver unavailable")
			}
			result, err = m.webMailFetcher(ctx, account, current, knownAliases)
		} else {
			fetcher, ok := m.fetcher.(aliasDemandFetcher)
			if !ok {
				return errors.New("alias demand fetcher unavailable")
			}
			failedOperation = "decrypt_credentials"
			password, decryptErr := m.decryptAccountPassword(account)
			if decryptErr != nil {
				return fmt.Errorf("decrypt demand mailbox credentials: %w", decryptErr)
			}
			sensitive = append(sensitive, password)
			failedOperation = "fetch"
			fetchCtx := m.archiveFetchContext(ctx, account)
			result, err = fetcher.FetchAliasIncremental(fetchCtx, account, password, current, knownAliases, previous, positions)
			password = ""
			if err != nil && m.useNativeMailFallback(fetchCtx, account, err) {
				useWebMail = true
				result, err = m.fetchNativeGatewayAlias(ctx, account, current, knownAliases)
			}
		}
		if err != nil {
			if useWebMail || domain.IsIMAPAuthenticationFailure(err.Error()) || store.SelfHealErrorCode(err.Error()) != "" {
				failures := newFailureRecorder(m, ctx, account.ID, account.UpdatedAt)
				failures.account = &account
				defer failures.close()
				failures.record(err)
			}
			return err
		}
		failedOperation = "publish"
		if observed, ok := m.repo.(interface {
			ApplyObservedAliasMailboxSync(context.Context, domain.Account, domain.Alias, domain.MailboxSyncResult, time.Time, bool) error
		}); ok {
			err = observed.ApplyObservedAliasMailboxSync(ctx, account, current, result, time.Now().UTC(), useWebMail)
		} else if useWebMail {
			webRepo, ok := m.repo.(webMailRepository)
			if !ok {
				return errors.New("web mail persistence unavailable")
			}
			err = webRepo.ApplyAliasWebMailboxSync(ctx, account.UpdatedAt, current, result, time.Now().UTC())
		} else {
			err = repo.ApplyAliasMailboxSync(ctx, account.UpdatedAt, current, result, time.Now().UTC())
		}
		if err != nil {
			if errors.Is(err, store.ErrAliasMailboxSyncStale) {
				return ErrSyncDeferred
			}
			return err
		}
		if result.AfterPublish != nil {
			if err := result.AfterPublish(ctx); err != nil {
				return err
			}
		}
		if len(result.ArchivedMessages) > 0 {
			m.logger.Debug("单邮箱按需获取完成", "account_id", account.ID, "alias_id", aliasID, "operation", "alias_demand_sync", "transport", transport, "message_count", len(result.ArchivedMessages), "has_more", result.HasMore)
		}
		if result.HasMore {
			return ErrSyncPending
		}
		return nil
	}
	return m.WithAccountIMAPSlot(ctx, alias.AccountID, func() error {
		if err := runReceiveBatches(ctx, batch); err != nil {
			return err
		}
		if oldPending {
			return ErrSyncPending
		}
		return nil
	})
}
