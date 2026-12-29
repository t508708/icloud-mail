package syncer

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"icloud-api/internal/domain"
	mailfetch "icloud-api/internal/mail"
	"icloud-api/internal/store"
)

type manualDemandSyncKey struct{}
type waitDemandSyncKey struct{}

// WithManualDemandSync marks a context as an explicit administrator-triggered
// inbox sync so ActiveReceiver uses a short click-debounce window instead of
// waiting out the long IDLE freshness window. Security/quarantine/egress guards
// remain strictly enforced.
func WithManualDemandSync(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, manualDemandSyncKey{}, true)
}

func isManualDemandSync(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(manualDemandSyncKey{}).(bool)
	return v
}

// WithWaitDemandSync marks a context as an active public wait-poll request
// (wait_seconds > 0) so ActiveReceiver caps the IDLE freshness cooldown to
// waitDemandMinInterval instead of stalling behind 45s~120s windows.
func WithWaitDemandSync(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, waitDemandSyncKey{}, true)
}

func isWaitDemandSync(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(waitDemandSyncKey{}).(bool)
	return v
}

const (
	manualDemandMinInterval        = 3 * time.Second
	waitDemandMinInterval          = 8 * time.Second
	defaultActiveFreshness         = 105 * time.Second
	defaultActiveFallbackFreshness = 8 * time.Second
	defaultActiveArmWindow         = 90 * time.Second
	maxActiveArmWindow             = 5 * time.Minute
	maxPendingArms                 = 4096
	pendingArmMaxTTL               = 90 * time.Second

	armedEarlyFreshness           = 15 * time.Second
	armedEarlyMissedPushFreshness = 10 * time.Second
	armedMidFreshness             = 25 * time.Second
	armedLateFreshness            = 45 * time.Second

	idleWindowMin = 90 * time.Second
	idleWindowMax = 120 * time.Second

	testCustomFreshnessThreshold = 5 * time.Second

	aliasMetaCacheMaxEntries      = 16384
	aliasMetaCacheTTL             = 30 * time.Second
	aliasMetaCacheSweepCooldown   = time.Second
	aliasMetaCacheEvictBatch      = 256
	aliasMetaCacheSampleScanLimit = 1024

	activeWorkerFullCheckInterval     = 3 * time.Minute
	activeWorkerSelfHealCheckInterval = 60 * time.Second

	watchHealthySessionThreshold = 60 * time.Second
	watchNormalReconnectDelay    = 5 * time.Second
	watchFastFailInitialRetry    = 15 * time.Second
	watchFastFailMaxRetry        = 2 * time.Minute

	prewarmLookupTimeout  = 5 * time.Second
	maxPrewarmConcurrency = 8

	minActiveWorkers       = 256
	maxActiveWorkers       = 8192
	fallbackActiveWorkers  = 512
	activeWorkersNofilePct = 35
)

type activeSyncMode uint8

const (
	activeSyncModeFallback activeSyncMode = iota
	activeSyncModeArmedOTP
	activeSyncModeIdleConnected
)

type pendingArmEntry struct {
	armedUntil time.Time
	expiresAt  time.Time
}

type mailboxScopeVersioner interface {
	MailboxScopeVersion(aliasID, accountID int64) (global, aliasVer, accountVer uint64, listening bool)
}

type accountScopeInvalidator interface {
	InvalidateAccountScope(accountID int64)
}

type aliasMetaEntry struct {
	aliasID        int64
	accountID      int64
	aliasCreatedAt time.Time
	enabled        bool
	transport      string
	identity       [32]byte
	globalVer      uint64
	aliasVer       uint64
	accountVer     uint64
	verifiedAt     time.Time
}

type aliasMetaCache struct {
	mu            sync.RWMutex
	entries       map[int64]aliasMetaEntry
	byAccount     map[int64]map[int64]struct{}
	lastFullSweep time.Time
	maxEntries    int
	evictBatch    int
	fullSweeps    int
}

func (c *aliasMetaCache) capacityLocked() int {
	if c.maxEntries > 0 {
		return c.maxEntries
	}
	return aliasMetaCacheMaxEntries
}

func (c *aliasMetaCache) evictBatchLocked() int {
	if c.evictBatch > 0 {
		return c.evictBatch
	}
	return aliasMetaCacheEvictBatch
}

func (c *aliasMetaCache) get(aliasID int64) (aliasMetaEntry, bool) {
	c.mu.RLock()
	entry, ok := c.entries[aliasID]
	c.mu.RUnlock()
	return entry, ok
}

func (c *aliasMetaCache) set(entry aliasMetaEntry, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[int64]aliasMetaEntry)
		c.byAccount = make(map[int64]map[int64]struct{})
	}
	if prev, exists := c.entries[entry.aliasID]; exists {
		if prev.accountID != entry.accountID {
			c.unlinkAccountLocked(prev.accountID, prev.aliasID)
		}
	} else if len(c.entries) >= c.capacityLocked() {
		c.evictLocked(now)
	}
	c.entries[entry.aliasID] = entry
	set := c.byAccount[entry.accountID]
	if set == nil {
		set = make(map[int64]struct{})
		c.byAccount[entry.accountID] = set
	}
	set[entry.aliasID] = struct{}{}
}

func (c *aliasMetaCache) deleteAlias(aliasID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if prev, exists := c.entries[aliasID]; exists {
		delete(c.entries, aliasID)
		c.unlinkAccountLocked(prev.accountID, aliasID)
	}
}

func (c *aliasMetaCache) invalidateAccount(accountID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	aliases := c.byAccount[accountID]
	for aliasID := range aliases {
		delete(c.entries, aliasID)
	}
	delete(c.byAccount, accountID)
}

func (c *aliasMetaCache) clear() {
	c.mu.Lock()
	c.entries = nil
	c.byAccount = nil
	c.lastFullSweep = time.Time{}
	c.mu.Unlock()
}

func (c *aliasMetaCache) unlinkAccountLocked(accountID, aliasID int64) {
	if aliases := c.byAccount[accountID]; aliases != nil {
		delete(aliases, aliasID)
		if len(aliases) == 0 {
			delete(c.byAccount, accountID)
		}
	}
}

type aliasMetaEvictCandidate struct {
	id         int64
	accountID  int64
	verifiedAt time.Time
}

func (c *aliasMetaCache) evictLocked(now time.Time) {
	limit := c.capacityLocked()
	if c.lastFullSweep.IsZero() || now.Sub(c.lastFullSweep) >= aliasMetaCacheSweepCooldown {
		c.lastFullSweep = now
		c.fullSweeps++
		for id, e := range c.entries {
			if now.Sub(e.verifiedAt) >= aliasMetaCacheTTL {
				delete(c.entries, id)
				c.unlinkAccountLocked(e.accountID, id)
			}
		}
		if len(c.entries) < limit {
			return
		}
	}

	batch := min(c.evictBatchLocked(), len(c.entries))
	if batch < 1 {
		return
	}
	targetLen := max(limit-batch, 0)

	sampleLimit := min(aliasMetaCacheSampleScanLimit, len(c.entries))
	candidates := make([]aliasMetaEvictCandidate, 0, min(sampleLimit, batch*4))
	scanned := 0
	for id, e := range c.entries {
		if now.Sub(e.verifiedAt) >= aliasMetaCacheTTL {
			delete(c.entries, id)
			c.unlinkAccountLocked(e.accountID, id)
			if len(c.entries) <= targetLen {
				return
			}
		} else {
			candidates = append(candidates, aliasMetaEvictCandidate{
				id:         id,
				accountID:  e.accountID,
				verifiedAt: e.verifiedAt,
			})
		}
		scanned++
		if scanned >= sampleLimit {
			break
		}
	}
	if len(c.entries) <= targetLen || len(candidates) == 0 {
		return
	}
	slices.SortFunc(candidates, func(a, b aliasMetaEvictCandidate) int {
		if a.verifiedAt.Before(b.verifiedAt) {
			return -1
		}
		if a.verifiedAt.After(b.verifiedAt) {
			return 1
		}
		if a.id < b.id {
			return -1
		}
		if a.id > b.id {
			return 1
		}
		return 0
	})
	need := len(c.entries) - targetLen
	if need > len(candidates) {
		need = len(candidates)
	}
	for i := 0; i < need; i++ {
		cand := candidates[i]
		if _, exists := c.entries[cand.id]; exists {
			delete(c.entries, cand.id)
			c.unlinkAccountLocked(cand.accountID, cand.id)
		}
	}
}

func dynamicMaxActiveWorkers() int {
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil || rl.Cur == 0 {
		return fallbackActiveWorkers
	}
	if rl.Cur >= uint64(maxActiveWorkers)*100/activeWorkersNofilePct+1 {
		return maxActiveWorkers
	}
	target := int(rl.Cur) * activeWorkersNofilePct / 100
	if target < minActiveWorkers {
		return minActiveWorkers
	}
	if target > maxActiveWorkers {
		return maxActiveWorkers
	}
	return target
}

func workerIdleWindow(accountID int64) time.Duration {
	span := uint64(idleWindowMax - idleWindowMin + 1)
	h := uint64(accountID) + 0x9e3779b97f4a7c15
	h = (h ^ (h >> 30)) * 0xbf58476d1ce4e5b9
	h = (h ^ (h >> 27)) * 0x94d049bb133111eb
	h ^= h >> 31
	return idleWindowMin + time.Duration(h%span)
}

// ActiveReceiver shares a bounded account-wide receive worker between all
// authenticated alias readers. HTTP cancellation never cancels shared work.
type ActiveReceiver struct {
	manager           *Manager
	watch             MailboxWatchFunc
	ctx               context.Context
	mu                sync.Mutex
	workers           map[int64]*activeReceiverWorker
	pendingArms       map[int64]pendingArmEntry
	prewarming        map[int64]struct{}
	prewarmSem        chan struct{}
	prewarmCtx        context.Context
	prewarmCancel     context.CancelFunc
	aliasMeta         aliasMetaCache
	wg                sync.WaitGroup
	closed            bool
	idleTTL           time.Duration
	freshness         time.Duration
	fallbackFreshness time.Duration
	retryMinimum      time.Duration
	tickInterval      time.Duration
	maxWorkers        int
	syncAccount       func(context.Context, int64) error
	nowFn             func() time.Time
	watchWaitFn       func(context.Context, time.Duration) bool
}

type activeReceiverWorker struct {
	account             domain.Account
	identity            [32]byte
	ctx                 context.Context
	cancel              context.CancelFunc
	wake                chan struct{}
	changed             chan struct{}
	done                chan struct{}
	lastAccess          time.Time
	lastSync            time.Time
	lastManualSync      time.Time
	generation          uint64
	committed           uint64
	connected           bool
	err                 error
	nextTry             time.Time
	closed              bool
	armedUntil          time.Time
	armedAt             time.Time
	missedPushCount     int
	idleWindow          time.Duration
	lastSyncMode        activeSyncMode
	lastWakeByPush      bool
	pendingWakeByPush   bool
	lastScopeGlobalVer  uint64
	lastScopeAccountVer uint64
	lastScopeValid      bool
	lastFullCheckAt     time.Time
	lastSelfHealCheckAt time.Time
}

func NewActiveReceiver(ctx context.Context, manager *Manager, watch MailboxWatchFunc) *ActiveReceiver {
	return &ActiveReceiver{
		ctx:         ctx,
		manager:     manager,
		watch:       watch,
		workers:     make(map[int64]*activeReceiverWorker),
		pendingArms: make(map[int64]pendingArmEntry),
		idleTTL:     10 * time.Minute,
		// Three-state fallback window: IDLE connected uses per-worker 90s~120s
		// idleWindow, armed OTP windows step 15s->25s->45s (10s if >=2 missed
		// pushes), and disconnected fallback uses 8s.
		freshness:         defaultActiveFreshness,
		fallbackFreshness: defaultActiveFallbackFreshness,
		retryMinimum:      2 * time.Second,
		maxWorkers:        dynamicMaxActiveWorkers(),
		syncAccount:       manager.SyncActiveAccount,
	}
}

func (r *ActiveReceiver) now() time.Time {
	if r != nil && r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func (r *ActiveReceiver) Close() {
	r.mu.Lock()
	r.closed = true
	if r.prewarmCancel != nil {
		r.prewarmCancel()
	}
	for _, w := range r.workers {
		w.cancel()
	}
	r.pendingArms = nil
	r.mu.Unlock()
	r.aliasMeta.clear()
	r.wg.Wait()
}

// CancelAccount immediately stops any active worker for accountID (for example
// when its egress proxy or credentials are evicted).
func (r *ActiveReceiver) CancelAccount(accountID int64) {
	if r == nil || accountID < 1 {
		return
	}
	r.invalidateAliasMetaByAccount(accountID)
	r.mu.Lock()
	delete(r.pendingArms, accountID)
	w := r.workers[accountID]
	if w != nil {
		w.cancel()
	}
	r.mu.Unlock()
}

// ArmAccount transitions accountID into the armed OTP fallback window for
// window duration (default 90s, max 5m). If no worker exists yet, the pending
// arm is recorded (bounded to 90s TTL and 4096 entries) and adopted when the
// worker first starts.
func (r *ActiveReceiver) ArmAccount(accountID int64, window time.Duration) {
	if r == nil || accountID < 1 || r.manager.accountLocked(r.ctx, accountID) {
		return
	}
	if window <= 0 {
		window = defaultActiveArmWindow
	}
	if window > maxActiveArmWindow {
		window = maxActiveArmWindow
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	now := r.now()
	deadline := now.Add(window)
	if w := r.workers[accountID]; w != nil && !w.closed && (w.ctx == nil || w.ctx.Err() == nil) {
		if w.armedUntil.IsZero() || !now.Before(w.armedUntil) ||
			(!w.armedAt.IsZero() && !now.Before(w.armedAt.Add(defaultActiveArmWindow))) {
			w.armedAt = now
		}
		if deadline.After(w.armedUntil) {
			w.armedUntil = deadline
		}
		delete(r.pendingArms, accountID)
		return
	}
	if r.pendingArms == nil {
		r.pendingArms = make(map[int64]pendingArmEntry)
	}
	expiresAt := now.Add(pendingArmMaxTTL)
	if existing, ok := r.pendingArms[accountID]; ok {
		if now.Before(existing.expiresAt) && existing.armedUntil.After(deadline) {
			deadline = existing.armedUntil
		}
		r.pendingArms[accountID] = pendingArmEntry{armedUntil: deadline, expiresAt: expiresAt}
		return
	}
	if len(r.pendingArms) >= maxPendingArms {
		for id, entry := range r.pendingArms {
			if !now.Before(entry.expiresAt) || !now.Before(entry.armedUntil) {
				delete(r.pendingArms, id)
			}
		}
		if len(r.pendingArms) >= maxPendingArms {
			var oldestID int64
			var oldestExp time.Time
			first := true
			for id, entry := range r.pendingArms {
				if first || entry.expiresAt.Before(oldestExp) {
					oldestID = id
					oldestExp = entry.expiresAt
					first = false
				}
			}
			if !first {
				delete(r.pendingArms, oldestID)
			}
		}
	}
	r.pendingArms[accountID] = pendingArmEntry{armedUntil: deadline, expiresAt: expiresAt}
}

func (r *ActiveReceiver) startWorkerLocked(
	account domain.Account,
	identity [32]byte,
	now time.Time,
	initScopeGlobalVer, initScopeAccountVer uint64,
	initScopeValid bool,
	initCheckAt time.Time,
) *activeReceiverWorker {
	if r.workers == nil {
		r.workers = make(map[int64]*activeReceiverWorker)
	}
	maxWorkers := r.maxWorkers
	if maxWorkers <= 0 {
		maxWorkers = dynamicMaxActiveWorkers()
	}
	if len(r.workers) >= maxWorkers {
		return nil
	}
	parentCtx := r.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	workerCtx, cancel := context.WithCancel(parentCtx)
	checkAt := initCheckAt
	if checkAt.IsZero() {
		checkAt = now
	}
	w := &activeReceiverWorker{
		account:             account,
		identity:            identity,
		ctx:                 workerCtx,
		cancel:              cancel,
		wake:                make(chan struct{}, 1),
		changed:             make(chan struct{}),
		done:                make(chan struct{}),
		generation:          1,
		idleWindow:          workerIdleWindow(account.ID),
		lastScopeGlobalVer:  initScopeGlobalVer,
		lastScopeAccountVer: initScopeAccountVer,
		lastScopeValid:      initScopeValid,
		lastFullCheckAt:     checkAt,
		lastSelfHealCheckAt: checkAt,
	}
	if pa, ok := r.pendingArms[account.ID]; ok {
		delete(r.pendingArms, account.ID)
		if now.Before(pa.expiresAt) && now.Before(pa.armedUntil) {
			w.armedAt = now
			w.armedUntil = pa.armedUntil
		}
	}
	r.workers[account.ID] = w
	r.wg.Add(1)
	go r.run(w)
	return w
}

// PrewarmAccount asynchronously starts the account-wide receive worker for
// accountID when no worker is active yet. It never blocks the caller, deduplicates
// concurrent prewarm requests per account, and bounds background lookups.
func (r *ActiveReceiver) PrewarmAccount(accountID int64) {
	if r == nil || accountID < 1 || r.manager.accountLocked(r.ctx, accountID) {
		return
	}
	r.mu.Lock()
	if r.closed || r.ctx == nil || r.ctx.Err() != nil || r.manager == nil || r.manager.repo == nil {
		r.mu.Unlock()
		return
	}
	if r.workers[accountID] != nil {
		r.mu.Unlock()
		return
	}
	if _, ok := r.prewarming[accountID]; ok {
		r.mu.Unlock()
		return
	}
	sem := r.prewarmSem
	if sem == nil {
		maxWorkers := r.maxWorkers
		if maxWorkers <= 0 {
			maxWorkers = dynamicMaxActiveWorkers()
		}
		sem = make(chan struct{}, min(maxPrewarmConcurrency, max(1, maxWorkers)))
		r.prewarmSem = sem
	}
	select {
	case sem <- struct{}{}:
	default:
		r.mu.Unlock()
		return
	}
	if r.prewarming == nil {
		r.prewarming = make(map[int64]struct{})
	}
	r.prewarming[accountID] = struct{}{}
	if r.prewarmCtx == nil {
		r.prewarmCtx, r.prewarmCancel = context.WithCancel(r.ctx)
	}
	parentCtx := r.prewarmCtx
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer func() {
			r.mu.Lock()
			delete(r.prewarming, accountID)
			r.mu.Unlock()
			<-sem
			r.wg.Done()
		}()

		lookupCtx, cancel := context.WithTimeout(parentCtx, prewarmLookupTimeout)
		defer cancel()

		account, err := r.manager.repo.GetAccount(lookupCtx, accountID)
		if err != nil || !account.Enabled {
			return
		}
		if !isIMAPReceiveMode(account.ReceiveMode) {
			return
		}
		transport, err := accountMailTransport(lookupCtx, r.manager.repo, account.ID)
		if err != nil || !isIMAPReceiveMode(transport) {
			return
		}
		if r.manager.NativeMailFallback(lookupCtx, account) {
			return
		}
		if r.manager.isSelfHealIsolated(lookupCtx, account.ID) {
			return
		}
		if err := r.manager.allowSelfHealSync(lookupCtx, account.ID); err != nil {
			return
		}
		if !r.manager.isValidSelfHealProbe(lookupCtx, account.ID) &&
			domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative &&
			domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
			return
		}
		identity, err := nativeMailIdentity(lookupCtx, r.manager.repo, r.manager.cipher, account)
		if err != nil {
			return
		}

		r.mu.Lock()
		if r.closed || r.ctx == nil || r.ctx.Err() != nil {
			r.mu.Unlock()
			return
		}
		if r.workers[account.ID] != nil {
			r.mu.Unlock()
			return
		}
		now := r.now()
		w := r.startWorkerLocked(account, identity, now, 0, 0, false, now)
		if w != nil {
			w.lastAccess = now
		}
		r.mu.Unlock()
	}()
}

func (r *ActiveReceiver) currentSyncModeLocked(w *activeReceiverWorker, now time.Time) activeSyncMode {
	if w == nil || !w.connected {
		return activeSyncModeFallback
	}
	if !w.armedUntil.IsZero() && now.Before(w.armedUntil) {
		return activeSyncModeArmedOTP
	}
	return activeSyncModeIdleConnected
}

func (r *ActiveReceiver) effectiveFreshnessLocked(w *activeReceiverWorker, now time.Time) time.Duration {
	if w == nil || !w.connected {
		if r.fallbackFreshness > 0 {
			return r.fallbackFreshness
		}
		return defaultActiveFallbackFreshness
	}
	if r.freshness > 0 && r.freshness < testCustomFreshnessThreshold {
		return r.freshness
	}
	if !w.armedUntil.IsZero() && now.Before(w.armedUntil) {
		elapsed := time.Duration(0)
		if !w.armedAt.IsZero() && now.After(w.armedAt) {
			elapsed = now.Sub(w.armedAt)
		}
		switch {
		case elapsed < 30*time.Second:
			if w.missedPushCount >= 2 {
				return armedEarlyMissedPushFreshness
			}
			return armedEarlyFreshness
		case elapsed < 60*time.Second:
			return armedMidFreshness
		default:
			return armedLateFreshness
		}
	}
	if w.idleWindow > 0 {
		return w.idleWindow
	}
	return workerIdleWindow(w.account.ID)
}

func (r *ActiveReceiver) invalidateAliasMetaByAccount(accountID int64) {
	if r == nil || accountID < 1 {
		return
	}
	r.aliasMeta.invalidateAccount(accountID)
}

func (r *ActiveReceiver) invalidateRepoAccountScope(accountID int64) {
	if r == nil || r.manager == nil || r.manager.repo == nil || accountID < 1 {
		return
	}
	if invalidator, ok := r.manager.repo.(accountScopeInvalidator); ok {
		invalidator.InvalidateAccountScope(accountID)
	}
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
	return w != nil && !w.closed && (w.ctx == nil || w.ctx.Err() == nil) && w.connected && w.err == nil && !w.lastSync.IsZero()
}

func (r *ActiveReceiver) SyncAlias(ctx context.Context, aliasID int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	repo, ok := r.manager.repo.(aliasDemandRepository)
	if !ok {
		return errors.New("active receiver persistence unavailable")
	}

	manualDemand := isManualDemandSync(ctx)
	waitDemand := isWaitDemandSync(ctx)
	versioner, hasVersioner := r.manager.repo.(mailboxScopeVersioner)
	if hasVersioner {
		if entry, hit := r.aliasMeta.get(aliasID); hit {
			if r.manager.accountLocked(ctx, entry.accountID) {
				return ErrAccountQuarantined
			}
			now := r.now()
			if now.Sub(entry.verifiedAt) < aliasMetaCacheTTL &&
				entry.enabled && entry.transport != store.MailTransportWebmail {
				gVer, aVer, accVer, listening := versioner.MailboxScopeVersion(aliasID, entry.accountID)
				if listening && gVer == entry.globalVer && aVer == entry.aliasVer && accVer == entry.accountVer {
					r.mu.Lock()
					if r.closed || (r.ctx != nil && r.ctx.Err() != nil) {
						r.mu.Unlock()
						return context.Canceled
					}
					w := r.workers[entry.accountID]
					if w != nil && !w.closed && (w.ctx == nil || w.ctx.Err() == nil) &&
						w.identity == entry.identity && w.connected && w.err == nil &&
						!w.lastSync.IsZero() && w.committed == w.generation &&
						!entry.aliasCreatedAt.After(w.lastSync) {
						freshWindow := r.effectiveFreshnessLocked(w, now)
						if manualDemand {
							if freshWindow > manualDemandMinInterval {
								freshWindow = manualDemandMinInterval
							}
							withinManualCooldown := now.Sub(w.lastSync) < freshWindow ||
								(!w.lastManualSync.IsZero() && now.Sub(w.lastManualSync) < manualDemandMinInterval)
							if withinManualCooldown {
								w.lastAccess = now
								r.mu.Unlock()
								return nil
							}
						} else {
							if waitDemand && freshWindow > waitDemandMinInterval {
								freshWindow = waitDemandMinInterval
							}
							if now.Sub(w.lastSync) < freshWindow {
								w.lastAccess = now
								r.mu.Unlock()
								return nil
							}
						}
					}
					r.mu.Unlock()
				}
			}
		}
	}

	var (
		preGlobal, preAliasVer   uint64
		preListening             bool
		preGlobal2, preAliasVer2 uint64
		preAccountVer            uint64
		preListening2            bool
	)
	if hasVersioner {
		preGlobal, preAliasVer, _, preListening = versioner.MailboxScopeVersion(aliasID, 0)
	}

	a, err := repo.GetAlias(ctx, aliasID)
	if err != nil {
		return err
	}
	if hasVersioner {
		preGlobal2, preAliasVer2, preAccountVer, preListening2 = versioner.MailboxScopeVersion(aliasID, a.AccountID)
	}
	if r.manager.accountLocked(ctx, a.AccountID) {
		return ErrAccountQuarantined
	}
	account, err := r.manager.repo.GetAccount(ctx, a.AccountID)
	if err != nil {
		return err
	}
	if !a.Enabled || !account.Enabled {
		r.aliasMeta.deleteAlias(aliasID)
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

	var (
		initScopeGlobalVer  uint64
		initScopeAccountVer uint64
		initScopeValid      bool
		initCheckAt         time.Time
	)
	if hasVersioner && preListening2 {
		postGlobal, postAliasVer, postAccountVer, postListening := versioner.MailboxScopeVersion(aliasID, account.ID)
		if postListening && preGlobal2 == postGlobal && preAccountVer == postAccountVer {
			initCheckAt = r.now()
			initScopeGlobalVer = postGlobal
			initScopeAccountVer = postAccountVer
			initScopeValid = true
			if preListening &&
				preGlobal == postGlobal && preAliasVer == postAliasVer &&
				preAliasVer2 == postAliasVer {
				r.aliasMeta.set(aliasMetaEntry{
					aliasID:        aliasID,
					accountID:      account.ID,
					aliasCreatedAt: a.CreatedAt,
					enabled:        true,
					transport:      transport,
					identity:       identity,
					globalVer:      postGlobal,
					aliasVer:       postAliasVer,
					accountVer:     postAccountVer,
					verifiedAt:     initCheckAt,
				}, initCheckAt)
			}
		}
	}

	r.mu.Lock()
	if r.closed || (r.ctx != nil && r.ctx.Err() != nil) {
		r.mu.Unlock()
		return context.Canceled
	}
	if r.workers == nil {
		r.workers = make(map[int64]*activeReceiverWorker)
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
		if r.closed || (r.ctx != nil && r.ctx.Err() != nil) {
			r.mu.Unlock()
			return context.Canceled
		}
		w = r.workers[account.ID]
		if w != nil && w.identity != identity {
			r.mu.Unlock()
			return ErrSyncDeferred
		}
	}
	now := r.now()
	if w == nil {
		w = r.startWorkerLocked(account, identity, now, initScopeGlobalVer, initScopeAccountVer, initScopeValid, initCheckAt)
		if w == nil {
			r.mu.Unlock()
			return ErrSyncDeferred
		}
	}
	w.lastAccess = now
	freshness := r.effectiveFreshnessLocked(w, now)
	if waitDemand && freshness > waitDemandMinInterval {
		freshness = waitDemandMinInterval
	}
	shouldTrigger := w.lastSync.IsZero() || now.Sub(w.lastSync) >= freshness || a.CreatedAt.After(w.lastSync)
	if !shouldTrigger && manualDemand {
		manualWindow := min(freshness, manualDemandMinInterval)
		if now.Sub(w.lastSync) >= manualWindow && (w.lastManualSync.IsZero() || now.Sub(w.lastManualSync) >= manualDemandMinInterval) {
			shouldTrigger = true
		}
	}
	if w.committed == w.generation && shouldTrigger {
		w.pendingWakeByPush = false
		if manualDemand {
			w.lastManualSync = now
		}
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
		if w.err != nil && (errors.Is(w.err, ErrAccountQuarantined) || w.closed || r.now().Before(w.nextTry)) {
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
	r.invalidateAliasMetaByAccount(accountID)
	r.invalidateRepoAccountScope(accountID)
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
	if connected {
		w.missedPushCount = 0
		w.pendingWakeByPush = true
		w.lastWakeByPush = true
	} else {
		w.pendingWakeByPush = false
	}
	w.generation++
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (r *ActiveReceiver) waitWatchRetry(ctx context.Context, interval time.Duration) bool {
	if r != nil && r.watchWaitFn != nil {
		return r.watchWaitFn(ctx, interval)
	}
	return waitForInterval(ctx, interval)
}

func (r *ActiveReceiver) watchAccount(w *activeReceiverWorker) {
	if r.watch == nil || !isIMAPReceiveMode(w.account.ReceiveMode) {
		return
	}
	if r.manager.accountLocked(w.ctx, w.account.ID) || r.manager.isSelfHealIsolated(w.ctx, w.account.ID) {
		r.invalidateAliasMetaByAccount(w.account.ID)
		r.invalidateRepoAccountScope(w.account.ID)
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
	fastFailRetry := watchFastFailInitialRetry
	for w.ctx.Err() == nil {
		if r.manager.accountLocked(w.ctx, w.account.ID) || r.manager.isSelfHealIsolated(w.ctx, w.account.ID) {
			r.invalidateAliasMetaByAccount(w.account.ID)
			r.invalidateRepoAccountScope(w.account.ID)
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
		started := r.now()
		watchCtx := withNativeRoute(w.ctx, r.manager.repo, r.manager.cipher, w.account, nil)
		err = r.watch(mailfetch.WithActiveMailboxWatch(watchCtx), w.account, password, func() { r.notify(w, true) })
		if isAppleLock(err) {
			r.manager.reportLocked(w.ctx, w.account.ID, err)
			return
		}
		password = ""
		sessionDuration := r.now().Sub(started)
		if w.ctx.Err() != nil {
			return
		}
		r.notify(w, false)
		if errors.Is(err, ErrAccountQuarantined) || r.manager.isSelfHealIsolated(w.ctx, w.account.ID) {
			r.invalidateAliasMetaByAccount(w.account.ID)
			r.invalidateRepoAccountScope(w.account.ID)
			w.cancel()
			return
		}
		if errors.Is(err, mailfetch.ErrEgressPaced) {
			pacedDelay := 2*time.Second + time.Duration(rand.Int64N(int64(time.Second)+1))
			if !r.waitWatchRetry(w.ctx, pacedDelay) {
				return
			}
			continue
		}
		if err != nil && (errors.Is(err, domain.ErrNativeMailUnavailable) || errors.Is(err, mailfetch.ErrIdleUnsupported) ||
			(domain.NormalizeReceiveMode(w.account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(err.Error())) ||
			(!r.manager.selfHealManaged() && domain.IsIMAPAuthenticationFailure(err.Error()))) {
			return
		}
		var baseDelay time.Duration
		if sessionDuration >= watchHealthySessionThreshold {
			baseDelay = watchNormalReconnectDelay
			fastFailRetry = watchFastFailInitialRetry
		} else {
			baseDelay = fastFailRetry
			fastFailRetry = min(2*fastFailRetry, watchFastFailMaxRetry)
		}
		r.manager.logger.Warn("活跃主号通知连接中断，将退避重连", "account_id", w.account.ID,
			"operation", "active_mail_watch_retry",
			"session_duration_ms", sessionDuration.Milliseconds(),
			"reason", safeWatchDisconnectReason(err),
			"retry_after_seconds", int(baseDelay.Seconds()))
		if !r.waitWatchRetry(w.ctx, baseDelay+time.Duration(rand.Int64N(int64(baseDelay/4)+1))) {
			return
		}
	}
}

// safeWatchDisconnectReason maps watch/IDLE disconnect errors to a fixed,
// sanitized token so logs never leak raw upstream payloads, credentials, or
// proxy URLs.
func safeWatchDisconnectReason(err error) string {
	if err == nil {
		return "closed"
	}
	if errors.Is(err, context.Canceled) {
		return "context_canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "eof"
	}
	if errors.Is(err, net.ErrClosed) {
		return "conn_closed"
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return "conn_reset"
	}
	if errors.Is(err, syscall.EPIPE) {
		return "broken_pipe"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	msg := err.Error()
	if domain.IsIMAPAuthenticationFailure(msg) {
		return "auth_rejected"
	}
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "timed out"):
		return "timeout"
	case strings.Contains(lower, "connection reset") || strings.Contains(lower, "broken pipe") || strings.Contains(lower, "use of closed network connection"):
		return "network_reset"
	case strings.Contains(lower, "eof"):
		return "eof"
	default:
		return "upstream_error"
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
	if r.manager.accountLocked(w.ctx, w.account.ID) {
		w.cancel()
		return
	}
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
	idleTTL := r.idleTTL
	if idleTTL <= 0 {
		idleTTL = 10 * time.Minute
	}
	tickInterval := r.tickInterval
	if tickInterval <= 0 {
		tickInterval = min(15*time.Second, max(idleTTL/2, time.Millisecond))
	}
	tick := time.NewTicker(tickInterval)
	defer tick.Stop()
	versioner, hasVersioner := r.manager.repo.(mailboxScopeVersioner)
	failures := 0
	lastSyncErrored := false
	for w.ctx.Err() == nil {
		r.mu.Lock()
		now := r.now()
		if !w.lastAccess.IsZero() && now.Sub(w.lastAccess) >= idleTTL {
			r.mu.Unlock()
			return
		}
		pending := w.generation != w.committed
		delay := w.nextTry.Sub(now)
		generation := w.generation
		wakeByPush := w.pendingWakeByPush
		hadPriorSync := !w.lastSync.IsZero()
		syncMode := r.currentSyncModeLocked(w, now)
		if pending && delay <= 0 {
			w.pendingWakeByPush = false
			w.lastWakeByPush = wakeByPush
			w.lastSyncMode = syncMode
		}
		r.mu.Unlock()
		if pending && delay <= 0 {
			started := r.now()
			outcome := &activeReceiveOutcome{}
			syncParent := context.WithValue(receiveCtx, activeReceiveOutcomeKey{}, outcome)
			ctx, cancel := context.WithTimeout(syncParent, r.manager.syncTimeout)
			err := r.syncAccount(ctx, w.account.ID)
			cancel()
			isolated := err != nil && !errors.Is(err, ErrSyncPending) && !errors.Is(err, mailfetch.ErrEgressPaced) && w.ctx.Err() == nil &&
				(errors.Is(err, ErrAccountQuarantined) || r.manager.isSelfHealIsolated(w.ctx, w.account.ID))
			if isolated {
				r.invalidateAliasMetaByAccount(w.account.ID)
				r.invalidateRepoAccountScope(w.account.ID)
			}
			r.mu.Lock()
			if err == nil {
				w.err = nil
				w.committed = generation
				w.lastSync = started
				w.nextTry = time.Time{}
				failures = 0
				lastSyncErrored = false
				if wakeByPush {
					w.missedPushCount = 0
				} else if hadPriorSync && syncMode == activeSyncModeArmedOTP && outcome.hasNewMail.Load() && !w.pendingWakeByPush {
					w.missedPushCount++
				}
			} else if errors.Is(err, ErrSyncPending) {
				// Eight batches committed cleanly and more remain; unblock readers
				// to inspect newly archived mail while immediately continuing.
				w.err = nil
				w.committed = generation
				w.lastSync = started
				w.nextTry = time.Time{}
				w.generation++
				failures = 0
				lastSyncErrored = false
				if wakeByPush {
					w.missedPushCount = 0
				} else if hadPriorSync && syncMode == activeSyncModeArmedOTP && !w.pendingWakeByPush {
					w.missedPushCount++
				}
			} else if errors.Is(err, mailfetch.ErrEgressPaced) {
				w.err = err
				// Local egress pacing is not an upstream fault: keep failures
				// unchanged and retry quickly with bounded jitter.
				backoff := time.Second + time.Duration(rand.Int64N(int64(500*time.Millisecond)+1))
				w.nextTry = r.now().Add(backoff)
				close(w.changed)
				w.changed = make(chan struct{})
				r.mu.Unlock()
				continue
			} else {
				w.err = err
				failures++
				lastSyncErrored = true
				staticAuthFailed := domain.NormalizeReceiveMode(w.account.ReceiveMode) != domain.ReceiveModeNative &&
					(domain.IsIMAPAuthenticationFailure(err.Error()) || errors.Is(err, domain.ErrIMAPAuthenticationPaused))
				retryMin := r.retryMinimum
				if retryMin <= 0 {
					retryMin = 2 * time.Second
				}
				backoff := min(retryMin*time.Duration(1<<min(failures-1, 4)), 30*time.Second)
				if staticAuthFailed || domain.IsIMAPAuthenticationFailure(err.Error()) || errors.Is(err, ErrAccountQuarantined) {
					backoff = idleTTL
				}
				w.nextTry = r.now().Add(backoff + time.Duration(rand.Int64N(int64(backoff/4)+1)))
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
			delay = idleTTL
		}
		timer := time.NewTimer(max(delay, time.Millisecond))
		select {
		case <-w.ctx.Done():
			timer.Stop()
			return
		case <-w.wake:
		case <-timer.C:
		case <-tick.C:
			tickNow := r.now()
			versionUnchanged := false
			var (
				preGVer   uint64
				preAccVer uint64
				preListen bool
			)
			if hasVersioner {
				preGVer, _, preAccVer, preListen = versioner.MailboxScopeVersion(0, w.account.ID)
				if preListen && w.lastScopeValid && preGVer == w.lastScopeGlobalVer && preAccVer == w.lastScopeAccountVer {
					versionUnchanged = true
				}
			}

			needSelfHealCheck := !versionUnchanged || lastSyncErrored || w.lastSelfHealCheckAt.IsZero() || tickNow.Sub(w.lastSelfHealCheckAt) >= activeWorkerSelfHealCheckInterval
			if needSelfHealCheck {
				if r.manager.isSelfHealIsolated(w.ctx, w.account.ID) {
					r.invalidateAliasMetaByAccount(w.account.ID)
					r.invalidateRepoAccountScope(w.account.ID)
					timer.Stop()
					return
				}
				w.lastSelfHealCheckAt = tickNow
				lastSyncErrored = false
			}

			needFullCheck := !versionUnchanged || w.lastFullCheckAt.IsZero() || tickNow.Sub(w.lastFullCheckAt) >= activeWorkerFullCheckInterval
			if !needFullCheck {
				break
			}

			account, err := r.manager.repo.GetAccount(w.ctx, w.account.ID)
			if errors.Is(err, store.ErrNotFound) {
				r.invalidateAliasMetaByAccount(w.account.ID)
				timer.Stop()
				return
			}
			if err == nil {
				if r.manager.NativeMailFallback(w.ctx, account) {
					r.invalidateAliasMetaByAccount(w.account.ID)
					timer.Stop()
					return
				}
				transport, transportErr := accountMailTransport(w.ctx, r.manager.repo, account.ID)
				identity, identityErr := nativeMailIdentity(w.ctx, r.manager.repo, r.manager.cipher, account)
				if !account.Enabled || mailboxWatchIdentity(account) != mailboxWatchIdentity(w.account) ||
					identityErr == nil && identity != w.identity ||
					domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(account.LastSyncError) || errors.Is(transportErr, ErrReceiveModeUnconfigured) ||
					transportErr == nil && transport != store.MailTransportIMAP && transport != store.MailTransportNative {
					r.invalidateAliasMetaByAccount(w.account.ID)
					timer.Stop()
					return
				}
				w.lastFullCheckAt = tickNow
				if hasVersioner && preListen {
					postGVer, _, postAccVer, postListen := versioner.MailboxScopeVersion(0, w.account.ID)
					if postListen && postGVer == preGVer && postAccVer == preAccVer {
						w.lastScopeGlobalVer = postGVer
						w.lastScopeAccountVer = postAccVer
						w.lastScopeValid = true
					} else {
						w.lastScopeValid = false
					}
				} else {
					w.lastScopeValid = false
				}
			} else {
				w.lastScopeValid = false
			}
		}
		timer.Stop()
	}
}

type activeReceiveContextKey struct{}
type activeReceiveOutcomeKey struct{}

type activeReceiveOutcome struct {
	hasNewMail atomic.Bool
}

func markActiveSyncNewMail(ctx context.Context) {
	if outcome, ok := ctx.Value(activeReceiveOutcomeKey{}).(*activeReceiveOutcome); ok && outcome != nil {
		outcome.hasNewMail.Store(true)
	}
}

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
		markActiveSyncNewMail(ctx)
		if account, loadErr := m.repo.GetAccount(ctx, accountID); loadErr == nil && m.NativeMailFallback(ctx, account) {
			// Managed Webmail gateway reads are head-first HTTP fetches; release active
			// readers immediately once the newest batch is archived instead of chaining
			// 8 sequential back-history HTTP pages.
			return nil
		}
	}
	return ErrSyncPending
}
