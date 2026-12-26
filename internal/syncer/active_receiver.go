package syncer

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"icloud-api/internal/domain"
	mailfetch "icloud-api/internal/mail"
	"icloud-api/internal/store"
)

// ActiveReceiver shares a bounded account-wide receive worker between all
// authenticated alias readers. HTTP cancellation never cancels shared work.
type ActiveReceiver struct {
	manager           *Manager
	watch             MailboxWatchFunc
	ctx               context.Context
	mu                sync.Mutex
	workers           map[int64]*activeReceiverWorker
	wg                sync.WaitGroup
	closed            bool
	idleTTL           time.Duration
	freshness         time.Duration
	fallbackFreshness time.Duration
	retryMinimum      time.Duration
	maxWorkers        int
	syncAccount       func(context.Context, int64) error
}

type activeReceiverWorker struct {
	account    domain.Account
	identity   [32]byte
	ctx        context.Context
	cancel     context.CancelFunc
	wake       chan struct{}
	changed    chan struct{}
	done       chan struct{}
	lastAccess time.Time
	lastSync   time.Time
	generation uint64
	committed  uint64
	connected  bool
	err        error
	nextTry    time.Time
	closed     bool
}

func NewActiveReceiver(ctx context.Context, manager *Manager, watch MailboxWatchFunc) *ActiveReceiver {
	return &ActiveReceiver{ctx: ctx, manager: manager, watch: watch,
		workers: make(map[int64]*activeReceiverWorker), idleTTL: 10 * time.Minute,
		// A live socket is not proof of prompt delivery: Apple can omit or delay
		// EXISTS. Bound observation age on demand even while IDLE is connected.
		freshness: 5 * time.Second, fallbackFreshness: 5 * time.Second,
		retryMinimum: 2 * time.Second, maxWorkers: 128, syncAccount: manager.SyncActiveAccount}
}

func (r *ActiveReceiver) Close() {
	r.mu.Lock()
	r.closed = true
	for _, w := range r.workers {
		w.cancel()
	}
	r.mu.Unlock()
	r.wg.Wait()
}

// CancelAccount immediately stops any active worker for accountID (for example
// when its egress proxy or credentials are evicted).
func (r *ActiveReceiver) CancelAccount(accountID int64) {
	if r == nil || accountID < 1 {
		return
	}
	r.mu.Lock()
	w := r.workers[accountID]
	if w != nil {
		w.cancel()
	}
	r.mu.Unlock()
}

// Healthy reports whether an active on-demand receiver currently has a live
// IMAP notification connection and has completed at least one clean sync.
func (r *ActiveReceiver) Healthy(accountID int64) bool {
	if r == nil || accountID < 1 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || (r.ctx != nil && r.ctx.Err() != nil) {
		return false
	}
	w := r.workers[accountID]
	return w != nil && !w.closed && w.ctx.Err() == nil && w.connected && w.err == nil && !w.lastSync.IsZero()
}

func (r *ActiveReceiver) SyncAlias(ctx context.Context, aliasID int64) error {
	repo, ok := r.manager.repo.(aliasDemandRepository)
	if !ok {
		return errors.New("active receiver persistence unavailable")
	}
	a, err := repo.GetAlias(ctx, aliasID)
	if err != nil {
		return err
	}
	account, err := r.manager.repo.GetAccount(ctx, a.AccountID)
	if err != nil {
		return err
	}
	if !a.Enabled || !account.Enabled {
		return store.ErrAccountDisabled
	}
	transport, err := accountMailTransport(ctx, r.manager.repo, account.ID)
	if err != nil {
		return err
	}
	if transport == store.MailTransportWebmail || r.manager.NativeMailFallback(ctx, account) {
		return r.manager.SyncAliasOnDemand(ctx, aliasID)
	}
	if r.manager.isSelfHealIsolated(ctx, account.ID) {
		r.stopIsolatedAccount(account.ID)
		return ErrAccountQuarantined
	}
	if err := r.manager.allowSelfHealSync(ctx, account.ID); err != nil {
		r.stopIsolatedAccount(account.ID)
		return err
	}
	if !r.manager.isValidSelfHealProbe(ctx, account.ID) && domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
		return domain.ErrIMAPAuthenticationPaused
	}
	identity, err := nativeMailIdentity(ctx, r.manager.repo, r.manager.cipher, account)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if r.closed || r.ctx.Err() != nil {
		r.mu.Unlock()
		return context.Canceled
	}
	w := r.workers[account.ID]
	if w != nil && w.identity != identity {
		w.cancel()
		// The old owner's close callback targets the account. Let it finish
		// before another worker opens a connection for the same account.
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-w.done:
		}
		r.mu.Lock()
		if err := ctx.Err(); err != nil {
			r.mu.Unlock()
			return err
		}
		if r.closed || r.ctx.Err() != nil {
			r.mu.Unlock()
			return context.Canceled
		}
		w = r.workers[account.ID]
		if w != nil && w.identity != identity {
			r.mu.Unlock()
			return ErrSyncDeferred
		}
	}
	if w == nil {
		if len(r.workers) >= r.maxWorkers {
			r.mu.Unlock()
			return ErrSyncDeferred
		}
		workerCtx, cancel := context.WithCancel(r.ctx)
		w = &activeReceiverWorker{account: account, identity: identity, ctx: workerCtx, cancel: cancel,
			wake: make(chan struct{}, 1), changed: make(chan struct{}), done: make(chan struct{}), generation: 1}
		r.workers[account.ID] = w
		r.wg.Add(1)
		go r.run(w)
	}
	w.lastAccess = time.Now()
	freshness := r.fallbackFreshness
	if w.connected {
		freshness = r.freshness
	}
	if w.committed == w.generation && (w.lastSync.IsZero() || time.Since(w.lastSync) >= freshness || a.CreatedAt.After(w.lastSync)) {
		w.generation++
	}
	// Wait for the generation observed on admission, not a moving target when
	// unrelated messages keep arriving during the shared read.
	required := w.generation
	select {
	case w.wake <- struct{}{}:
	default:
	}
	for {
		if w.err != nil && (errors.Is(w.err, ErrAccountQuarantined) || w.closed || time.Now().Before(w.nextTry)) {
			err := w.err
			r.mu.Unlock()
			return err
		}
		if w.closed {
			r.mu.Unlock()
			if r.manager.isSelfHealIsolated(ctx, account.ID) {
				return ErrAccountQuarantined
			}
			return ErrSyncDeferred
		}
		if w.err == nil && w.committed >= required && !w.lastSync.IsZero() {
			r.mu.Unlock()
			return nil
		}
		changed := w.changed
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-w.ctx.Done():
			if r.manager.isSelfHealIsolated(ctx, account.ID) {
				return ErrAccountQuarantined
			}
			return ErrSyncDeferred
		case <-changed:
		}
		r.mu.Lock()
	}
}

func (r *ActiveReceiver) stopIsolatedAccount(accountID int64) {
	r.mu.Lock()
	w := r.workers[accountID]
	if w != nil {
		w.cancel()
	}
	r.mu.Unlock()
	if w == nil {
		r.manager.evictMailConnection(accountID)
	}
}

func (r *ActiveReceiver) notify(w *activeReceiverWorker, connected bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if w.closed || w.ctx.Err() != nil || r.workers[w.account.ID] != w {
		return
	}
	w.connected = connected
	w.generation++
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (r *ActiveReceiver) watchAccount(w *activeReceiverWorker) {
	if r.watch == nil || !isIMAPReceiveMode(w.account.ReceiveMode) {
		return
	}
	if r.manager.isSelfHealIsolated(w.ctx, w.account.ID) {
		w.cancel()
		return
	}
	// Let the initial demand sync establish and reuse the hot IMAP session
	// (and discover ATOKEN support for native accounts) before opening IDLE,
	// preventing cold-start session.slot contention between watch and first sync.
	r.mu.Lock()
	for w.committed == 0 && !w.closed {
		changed := w.changed
		r.mu.Unlock()
		select {
		case <-w.ctx.Done():
			return
		case <-changed:
		}
		r.mu.Lock()
	}
	closed := w.closed
	r.mu.Unlock()
	if closed {
		return
	}
	retry := 30 * time.Second
	for w.ctx.Err() == nil {
		if r.manager.isSelfHealIsolated(w.ctx, w.account.ID) {
			w.cancel()
			return
		}
		if r.manager.NativeMailFallback(w.ctx, w.account) {
			return
		}
		transport, err := accountMailTransport(w.ctx, r.manager.repo, w.account.ID)
		if err != nil || transport != store.MailTransportIMAP && transport != store.MailTransportNative {
			return
		}
		password, err := r.manager.decryptAccountPassword(w.account)
		if err != nil {
			return
		}
		started := time.Now()
		watchCtx := withNativeRoute(w.ctx, r.manager.repo, r.manager.cipher, w.account, nil)
		err = r.watch(mailfetch.WithActiveMailboxWatch(watchCtx), w.account, password, func() { r.notify(w, true) })
		password = ""
		if w.ctx.Err() != nil {
			return
		}
		r.notify(w, false)
		if errors.Is(err, ErrAccountQuarantined) || r.manager.isSelfHealIsolated(w.ctx, w.account.ID) {
			w.cancel()
			return
		}
		if err != nil && (errors.Is(err, domain.ErrNativeMailUnavailable) || errors.Is(err, mailfetch.ErrIdleUnsupported) ||
			(domain.NormalizeReceiveMode(w.account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(err.Error())) ||
			(!r.manager.selfHealManaged() && domain.IsIMAPAuthenticationFailure(err.Error()))) {
			return
		}
		r.manager.logger.Warn("活跃主号通知连接中断，将退避重连", "account_id", w.account.ID,
			"operation", "active_mail_watch_retry", "retry_after_seconds", int(retry.Seconds()))
		if !waitForInterval(w.ctx, retry+time.Duration(rand.Int64N(int64(retry/4)+1))) {
			return
		}
		if time.Since(started) > 10*time.Minute {
			retry = 30 * time.Second
		} else {
			retry = min(2*retry, 5*time.Minute)
		}
	}
}

func (r *ActiveReceiver) run(w *activeReceiverWorker) {
	defer r.wg.Done()
	defer func() {
		r.mu.Lock()
		w.closed = true
		if r.workers[w.account.ID] == w {
			delete(r.workers, w.account.ID)
		}
		close(w.changed)
		close(w.done)
		r.mu.Unlock()
	}()
	receiveCtx := w.ctx
	if owner, ok := r.manager.fetcher.(interface {
		OpenActiveAccount(context.Context, int64) (context.Context, func())
	}); ok {
		var closeConnection func()
		receiveCtx, closeConnection = owner.OpenActiveAccount(w.ctx, w.account.ID)
		defer closeConnection()
	} else {
		defer r.manager.evictMailConnection(w.account.ID)
	}
	watchDone := make(chan struct{})
	go func() { defer close(watchDone); r.watchAccount(w) }()
	defer func() {
		w.cancel()
		<-watchDone
	}()
	tick := time.NewTicker(min(15*time.Second, r.idleTTL/2))
	defer tick.Stop()
	failures := 0
	for w.ctx.Err() == nil {
		r.mu.Lock()
		if time.Since(w.lastAccess) >= r.idleTTL {
			r.mu.Unlock()
			return
		}
		pending := w.generation != w.committed
		delay := time.Until(w.nextTry)
		generation := w.generation
		r.mu.Unlock()
		if pending && delay <= 0 {
			started := time.Now()
			ctx, cancel := context.WithTimeout(receiveCtx, r.manager.syncTimeout)
			err := r.syncAccount(ctx, w.account.ID)
			cancel()
			isolated := err != nil && !errors.Is(err, ErrSyncPending) && w.ctx.Err() == nil &&
				(errors.Is(err, ErrAccountQuarantined) || r.manager.isSelfHealIsolated(w.ctx, w.account.ID))
			r.mu.Lock()
			if err == nil {
				w.err = nil
				w.committed = generation
				w.lastSync = started
				w.nextTry = time.Time{}
				failures = 0
			} else if errors.Is(err, ErrSyncPending) {
				// Eight batches committed cleanly and more remain; unblock readers
				// to inspect newly archived mail while immediately continuing.
				w.err = nil
				w.committed = generation
				w.lastSync = started
				w.nextTry = time.Time{}
				w.generation++
				failures = 0
			} else {
				w.err = err
				failures++
				staticAuthFailed := domain.NormalizeReceiveMode(w.account.ReceiveMode) != domain.ReceiveModeNative &&
					(domain.IsIMAPAuthenticationFailure(err.Error()) || errors.Is(err, domain.ErrIMAPAuthenticationPaused))
				backoff := min(r.retryMinimum*time.Duration(1<<min(failures-1, 4)), 30*time.Second)
				if staticAuthFailed || domain.IsIMAPAuthenticationFailure(err.Error()) || errors.Is(err, ErrAccountQuarantined) {
					backoff = r.idleTTL
				}
				w.nextTry = time.Now().Add(backoff + time.Duration(rand.Int64N(int64(backoff/4)+1)))
				close(w.changed)
				w.changed = make(chan struct{})
				r.mu.Unlock()
				if isolated || staticAuthFailed {
					return
				}
				continue
			}
			close(w.changed)
			w.changed = make(chan struct{})
			r.mu.Unlock()
			continue
		}
		if !pending {
			delay = r.idleTTL
		}
		timer := time.NewTimer(max(delay, time.Millisecond))
		select {
		case <-w.ctx.Done():
			timer.Stop()
			return
		case <-w.wake:
		case <-timer.C:
		case <-tick.C:
			if r.manager.isSelfHealIsolated(w.ctx, w.account.ID) {
				timer.Stop()
				return
			}
			account, err := r.manager.repo.GetAccount(w.ctx, w.account.ID)
			if errors.Is(err, store.ErrNotFound) {
				timer.Stop()
				return
			}
			if err == nil {
				if r.manager.NativeMailFallback(w.ctx, account) {
					timer.Stop()
					return
				}
				transport, transportErr := accountMailTransport(w.ctx, r.manager.repo, account.ID)
				identity, identityErr := nativeMailIdentity(w.ctx, r.manager.repo, r.manager.cipher, account)
				if !account.Enabled || mailboxWatchIdentity(account) != mailboxWatchIdentity(w.account) ||
					identityErr == nil && identity != w.identity ||
					domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(account.LastSyncError) || errors.Is(transportErr, ErrReceiveModeUnconfigured) ||
					transportErr == nil && transport != store.MailTransportIMAP && transport != store.MailTransportNative {
					timer.Stop()
					return
				}
			}
		}
		timer.Stop()
	}
}

type activeReceiveContextKey struct{}

type activeAccountFetcher interface {
	FetchActiveIncremental(context.Context, domain.Account, string, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error)
}

func (m *Manager) SyncActiveAccount(ctx context.Context, accountID int64) error {
	ctx = context.WithValue(ctx, activeReceiveContextKey{}, true)
	for batch := 0; batch < 8; batch++ {
		err := m.SyncAccountFromNotification(ctx, accountID)
		if !errors.Is(err, ErrSyncPending) {
			return err
		}
		if account, loadErr := m.repo.GetAccount(ctx, accountID); loadErr == nil && m.NativeMailFallback(ctx, account) {
			// Managed Webmail gateway reads are head-first HTTP fetches; release active
			// readers immediately once the newest batch is archived instead of chaining
			// 8 sequential back-history HTTP pages.
			return nil
		}
	}
	return ErrSyncPending
}
