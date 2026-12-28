package syncer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/domain"
)

type MailboxEventRepository interface {
	ListEnabledAccounts(context.Context) ([]domain.Account, error)
}

type MailboxWatchFunc func(context.Context, domain.Account, string, func()) error
type MailboxEventSyncFunc func(context.Context, int64) error

type mailboxEventSource struct {
	account  domain.Account
	owner    domain.Account
	receiver *domain.MailReceiver
	identity [32]byte
}

func (s mailboxEventSource) key() int64 {
	if s.receiver != nil && s.receiver.Shared {
		return -s.receiver.ID
	}
	return s.account.ID
}

type mailboxWatchState struct {
	connected    atomic.Bool
	synced       atomic.Bool
	isolatedExit atomic.Bool
	evict        sync.Once
}

// MailboxEvents coordinates notifications per enabled account. The fetcher
// lends its authenticated session to reads under the account/global limits.
type MailboxEvents struct {
	manager                 *Manager
	repo                    MailboxEventRepository
	cipher                  CredentialCipher
	DecryptAccountPassword  func(accountID int64, ct string) (string, error)
	DecryptReceiverPassword func(receiverID int64, ct string) (string, error)
	watch                   MailboxWatchFunc
	syncAccount             MailboxEventSyncFunc
	logger                  *slog.Logger
	reconcileInterval       time.Duration
	retryMinimum            time.Duration
	retryMaximum            time.Duration
	eventCooldown           time.Duration
	statesMu                sync.RWMutex
	states                  map[int64]*mailboxWatchState
	nativeFallback          func(context.Context, domain.Account) bool
	evictConnection         func(int64)
}

func (m *MailboxEvents) SetAccountLockManager(manager *Manager) { m.manager = manager }

func (m *MailboxEvents) SetNativeMailFallback(fallback func(context.Context, domain.Account) bool) {
	m.nativeFallback = fallback
}

func (m *MailboxEvents) SetConnectionEvictor(evict func(int64)) {
	m.evictConnection = evict
}

func (m *MailboxEvents) evictAccountConnection(accountID int64) {
	if m != nil && m.evictConnection != nil && accountID != 0 {
		m.evictConnection(accountID)
	}
}

func (m *MailboxEvents) retireConnection(id int64, state *mailboxWatchState) {
	m.statesMu.RLock()
	current := m.states[id] == state
	m.statesMu.RUnlock()
	if current {
		state.evict.Do(func() { m.evictAccountConnection(id) })
	}
}

func NewMailboxEvents(repo MailboxEventRepository, cipher CredentialCipher, watch MailboxWatchFunc, syncAccount MailboxEventSyncFunc, logger *slog.Logger) *MailboxEvents {
	if logger == nil {
		logger = slog.Default()
	}
	return &MailboxEvents{repo: repo, cipher: cipher, watch: watch, syncAccount: syncAccount, logger: logger,
		states:            make(map[int64]*mailboxWatchState),
		reconcileInterval: 30 * time.Second, retryMinimum: time.Minute, retryMaximum: 5 * time.Minute, eventCooldown: 10 * time.Second}
}

func mailboxWatchIdentity(account domain.Account) [32]byte {
	proxyIdentity := ""
	if account.Proxy != nil {
		proxyIdentity = fmt.Sprintf("%t\x00%d\x00%s\x00%s", account.Proxy.Enabled, account.Proxy.Revision, account.Proxy.EndpointCiphertext, account.Proxy.UpstreamCiphertext)
	}
	receiverID := int64(0)
	if account.ReceiverID != nil {
		receiverID = *account.ReceiverID
	}
	return sha256.Sum256([]byte(fmt.Sprintf("%#v", []any{account.ReceiveMode, account.LoginID(), receiverID, account.MailboxConfigVersion, account.MailTransportVersion, account.IMAPHost, account.IMAPPort, account.IMAPUsername, account.Email, account.PasswordCiphertext, proxyIdentity})))
}

func (m *MailboxEvents) source(ctx context.Context, account domain.Account) (mailboxEventSource, error) {
	source := mailboxEventSource{account: account}
	identityAccount := account
	if account.ReceiverID != nil {
		repo, ok := m.repo.(interface {
			GetMailReceiver(context.Context, int64) (domain.MailReceiver, error)
		})
		if !ok {
			return source, errors.New("mail receiver repository unavailable")
		}
		receiver, err := repo.GetMailReceiver(ctx, *account.ReceiverID)
		if err != nil {
			return source, err
		}
		if receiver.ID < 1 || receiver.ID != *account.ReceiverID || receiver.SourceVersion < 1 || !receiver.Enabled || !isIMAPReceiveMode(receiver.ReceiverType) {
			return source, ErrReceiveModeUnconfigured
		}
		source.receiver = &receiver
		if receiver.ReceiverType == domain.ReceiveModeNative {
			owners, ok := m.repo.(interface {
				GetAccount(context.Context, int64) (domain.Account, error)
			})
			if !ok || receiver.OwnerAccountID == nil || *receiver.OwnerAccountID < 1 {
				return source, errors.New("native receiver owner is unavailable")
			}
			identityAccount, err = owners.GetAccount(ctx, *receiver.OwnerAccountID)
			if err != nil {
				return source, err
			}
			if identityAccount.ID != *receiver.OwnerAccountID || !identityAccount.Enabled || identityAccount.LoginID() == "" ||
				isAccountSelfHealIsolated(ctx, m.repo, identityAccount.ID) {
				return source, ErrAccountQuarantined
			}
			identityAccount.ReceiveMode = domain.ReceiveModeNative
		} else if receiver.Shared {
			// A shared password source pins its egress proxy deterministically
			// to the receiver owner (or lowest-ID enabled member) rather than
			// drifting across whichever bound member triggered reconciliation.
			pinned, pinErr := pinSharedReceiverAccount(ctx, m.repo, receiver, domain.Account{
				ID:          -receiver.ID,
				Enabled:     true,
				ReceiveMode: receiver.ReceiverType,
			})
			if pinErr != nil {
				return source, pinErr
			}
			pinned.ID = -receiver.ID
			pinned.Enabled = true
			pinned.ReceiveMode = receiver.ReceiverType
			identityAccount = pinned
		}
		identityAccount.IMAPHost, identityAccount.IMAPPort = receiver.IMAPHost, receiver.IMAPPort
		identityAccount.IMAPUsername = receiver.IMAPUsername
		if identityAccount.IMAPUsername == "" {
			identityAccount.IMAPUsername = receiver.Email
		}
		identityAccount.PasswordCiphertext = receiver.PasswordCiphertext
	}
	if m.nativeFallback != nil && m.nativeFallback(ctx, identityAccount) {
		return source, domain.ErrNativeMailUnavailable
	}
	identity, err := nativeMailIdentity(ctx, m.repo, m.cipher, identityAccount)
	if err != nil {
		return source, err
	}
	if source.receiver != nil {
		r := source.receiver
		ownerID := int64(0)
		if r.OwnerAccountID != nil {
			ownerID = *r.OwnerAccountID
		}
		identity = sha256.Sum256([]byte(fmt.Sprintf("%x:%#v", identity, []any{r.ID, r.Shared, r.SourceVersion, r.ReceiverType, ownerID})))
	}
	source.identity = identity
	source.owner = identityAccount
	return source, nil
}

// Healthy means notifications are connected and the initial catch-up succeeded.
// API cache reads can then avoid opening another upstream connection per poll.
func (m *MailboxEvents) Healthy(accountID int64) bool {
	m.statesMu.RLock()
	state := m.states[accountID]
	m.statesMu.RUnlock()
	return state != nil && state.connected.Load() && state.synced.Load()
}

func (m *MailboxEvents) Run(ctx context.Context) {
	type worker struct {
		identity  [32]byte
		accountID int64
		cancel    context.CancelFunc
		done      chan struct{}
		state     *mailboxWatchState
	}
	workers := map[int64]worker{}
	isolatedAccounts := map[int64]struct{}{}
	defer func() {
		for _, w := range workers {
			w.cancel()
		}
		for _, w := range workers {
			<-w.done
		}
		m.statesMu.Lock()
		clear(m.states)
		m.statesMu.Unlock()
	}()
	reconcile := func() {
		accounts, err := m.repo.ListEnabledAccounts(ctx)
		if err != nil {
			if ctx.Err() == nil {
				m.logger.Warn("读取邮件通知订阅配置失败，稍后重试")
			}
			return
		}
		_, selfHealManaged := m.repo.(selfHealRepository)
		next := make(map[int64]mailboxEventSource, len(accounts))
		bindings := make(map[int64]int64, len(accounts))
		nowIsolated := make(map[int64]struct{})
		for _, account := range accounts {
			if account.Enabled && isIMAPReceiveMode(account.ReceiveMode) && !m.manager.accountLocked(ctx, account.ID) {
				if m.nativeFallback != nil && m.nativeFallback(ctx, account) {
					continue
				}
				transport, err := accountMailTransport(ctx, m.repo, account.ID)
				if err != nil || !isIMAPReceiveMode(transport) {
					continue
				}
				source, err := m.source(ctx, account)
				id := source.key()
				if isAccountSelfHealIsolated(ctx, m.repo, account.ID) || errors.Is(err, ErrAccountQuarantined) {
					nowIsolated[id] = struct{}{}
					continue
				}
				if err != nil {
					continue
				}
				if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
					continue
				}
				bindings[account.ID] = id
				if previous, exists := next[id]; !exists || account.ID < previous.account.ID {
					next[id] = source
				}
			}
		}
		for id := range isolatedAccounts {
			if _, stillIsolated := nowIsolated[id]; !stillIsolated {
				delete(isolatedAccounts, id)
			}
		}
		for id, w := range workers {
			source, exists := next[id]
			workerExited := false
			if selfHealManaged && w.state != nil && w.state.isolatedExit.Load() {
				select {
				case <-w.done:
					workerExited = true
				default:
				}
			}
			if workerExited || !exists || w.identity != source.identity || w.accountID != source.account.ID {
				w.cancel()
				<-w.done
				m.retireConnection(id, w.state)
				if _, iso := nowIsolated[id]; iso && !exists {
					isolatedAccounts[id] = struct{}{}
				}
				delete(workers, id)
				m.statesMu.Lock()
				delete(m.states, id)
				m.statesMu.Unlock()
			}
		}
		for id := range nowIsolated {
			if _, active := next[id]; active {
				continue
			}
			if _, alreadyEvicted := isolatedAccounts[id]; !alreadyEvicted {
				isolatedAccounts[id] = struct{}{}
				m.evictAccountConnection(id)
			}
		}
		for id, source := range next {
			if _, exists := workers[id]; exists {
				continue
			}
			workerCtx, cancel := context.WithCancel(ctx)
			state := &mailboxWatchState{}
			w := worker{identity: source.identity, accountID: source.account.ID, cancel: cancel, done: make(chan struct{}), state: state}
			workers[id] = w
			m.statesMu.Lock()
			m.states[id] = state
			m.statesMu.Unlock()
			go func() { defer close(w.done); m.runSource(workerCtx, source, state) }()
		}
		m.statesMu.Lock()
		clear(m.states)
		for id, w := range workers {
			m.states[id] = w.state
		}
		for accountID, id := range bindings {
			if w, exists := workers[id]; exists {
				m.states[accountID] = w.state
			}
		}
		m.statesMu.Unlock()
	}
	ticker := time.NewTicker(m.reconcileInterval)
	defer ticker.Stop()
	reconcile()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reconcile()
		}
	}
}

func (m *MailboxEvents) runAccount(ctx context.Context, account domain.Account, state *mailboxWatchState) {
	source, err := m.source(ctx, account)
	if err != nil {
		return
	}
	m.runSource(ctx, source, state)
}

func (m *MailboxEvents) runSource(ctx context.Context, source mailboxEventSource, state *mailboxWatchState) {
	account := source.account
	ctx, done := m.manager.trackAccountWork(ctx, account.ID)
	defer done()
	if m.manager.accountLocked(ctx, account.ID) {
		return
	}
	isolated := func() bool {
		return isAccountSelfHealIsolated(ctx, m.repo, account.ID) ||
			source.receiver != nil && source.receiver.ReceiverType == domain.ReceiveModeNative &&
				isAccountSelfHealIsolated(ctx, m.repo, source.owner.ID)
	}
	if !isIMAPReceiveMode(account.ReceiveMode) {
		return
	}
	transport, err := accountMailTransport(ctx, m.repo, account.ID)
	if err != nil || !isIMAPReceiveMode(transport) {
		return
	}
	parent := ctx
	ctx, cancel := context.WithCancel(parent)
	notifications := make(chan struct{}, 1)
	notify := func() {
		select {
		case notifications <- struct{}{}:
		default:
		}
	}
	var background sync.WaitGroup
	background.Add(1)
	go func() {
		defer background.Done()
		var lastAttempt time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-notifications:
			}
			if delay := m.eventCooldown - time.Since(lastAttempt); delay > 0 && !waitForInterval(ctx, delay) {
				return
			}
			lastAttempt = time.Now()
			for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
				if isolated() {
					state.isolatedExit.Store(true)
					cancel()
					return
				}
				err := m.syncAccount(ctx, account.ID)
				state.synced.Store(err == nil)
				if err == nil || ctx.Err() != nil {
					break
				}
				if errors.Is(err, ErrSyncDeferred) {
					break
				}
				if errors.Is(err, ErrAccountQuarantined) || isolated() {
					state.isolatedExit.Store(true)
					cancel()
					return
				}
				if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(err.Error()) {
					cancel()
					return
				}
				if _, selfHealManaged := m.repo.(selfHealRepository); !selfHealManaged && domain.IsIMAPAuthenticationFailure(err.Error()) {
					cancel()
					return
				}
				m.logger.Warn("通知触发的邮件同步未完成，将退避重试并保留低频补偿", "account_id", account.ID, "attempt", attempt+1)
				if attempt < 2 && !waitForInterval(ctx, m.retryMinimum*time.Duration(attempt+1)) {
					return
				}
			}
		}
	}()
	defer func() {
		state.connected.Store(false)
		cancel()
		background.Wait()
		// Reconcile joins this worker before publishing another state.
		if state.isolatedExit.Load() && parent.Err() == nil {
			m.retireConnection(source.key(), state)
		}
	}()
	retry := m.retryMinimum
	for ctx.Err() == nil {
		if isolated() {
			state.isolatedExit.Store(true)
			return
		}
		var password string
		var err error
		if source.receiver != nil {
			password, err = decryptReceiverPasswordWith(m.cipher, m.DecryptReceiverPassword, *source.receiver)
		} else {
			password, err = decryptAccountPasswordWith(m.cipher, m.DecryptAccountPassword, account)
		}
		if err != nil {
			m.logger.Warn("邮件通知订阅凭据读取失败", "account_id", account.ID)
			if !waitForInterval(ctx, m.retryMaximum) {
				return
			}
			continue
		}
		state.synced.Store(false)
		started := time.Now()
		notifyConnected := func() {
			if ctx.Err() != nil {
				return
			}
			state.connected.Store(true)
			notify()
		}
		watchAccount := account
		if source.receiver != nil && source.receiver.Shared {
			watchAccount = source.owner
		}
		if m.manager.accountLocked(ctx, watchAccount.ID) || m.manager.accountLocked(ctx, account.ID) {
			return
		}
		watchCtx := withNativeRoute(ctx, m.repo, m.cipher, watchAccount, source.receiver)
		watchErr := m.watch(watchCtx, watchAccount, password, notifyConnected)
		state.connected.Store(false)
		password = ""
		if isAppleLock(watchErr) {
			m.manager.reportLocked(ctx, watchAccount.ID, watchErr)
			return
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(watchErr, ErrAccountQuarantined) || isolated() {
			state.isolatedExit.Store(true)
			return
		}
		if errors.Is(watchErr, domain.ErrNativeMailUnavailable) {
			return
		}
		if watchErr != nil && domain.IsIMAPAuthenticationFailure(watchErr.Error()) {
			// Persist the failure through the manager's normal account error path once.
			syncErr := m.syncAccount(ctx, account.ID)
			if errors.Is(syncErr, ErrAccountQuarantined) || isolated() {
				state.isolatedExit.Store(true)
				return
			}
			watchMode := domain.NormalizeReceiveMode(account.ReceiveMode)
			if source.receiver != nil {
				watchMode = domain.NormalizeReceiveMode(source.receiver.ReceiverType)
			}
			// Never replay static IMAP passwords in a reconnect loop after an
			// authentication failure, even when self-heal tracking is enabled.
			if watchMode != domain.ReceiveModeNative {
				return
			}
			if _, selfHealManaged := m.repo.(selfHealRepository); !selfHealManaged {
				return
			}
		}
		if isolated() {
			state.isolatedExit.Store(true)
			return
		}
		// An unsupported/disconnected watcher must still have a bounded fallback.
		// The normal manager's long interval is not sufficient during an outage.
		notify()
		m.logger.Warn("IMAP 通知连接已断开或暂不可用，低频同步后重连", "account_id", account.ID, "retry_after_seconds", int(retry.Seconds()))
		if !waitForInterval(ctx, retry) {
			return
		}
		if time.Since(started) > 10*time.Minute {
			retry = m.retryMinimum
		} else {
			retry = min(retry*2, m.retryMaximum)
		}
	}
}
