package httpserver

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	aliasDemandMinimumInterval  = 2 * time.Second
	pickupConcurrentLimit       = 16
	pickupAccountLimit          = 2
	pickupRateMaxEntries        = 65536
	sharedPickupBurst           = 2
	sharedPickupConcurrentLimit = 512
	sharedPickupWaitingLimit    = 384
	sharedPickupQueueLimit      = 512
	sharedPickupQueueTimeout    = 2 * time.Second

	pickupAdmissionHeldSlotKey   = "_pickup_admission_held_slot"
	pickupAdmissionHeldWaiterKey = "_pickup_admission_held_waiter"
	pickupExecHandleKey          = "_pickup_exec_handle"
)

type aliasDemandRateState struct {
	inFlight bool
	readers  int
	waiters  int
	nextAt   time.Time
	waiting  bool
	credit   time.Duration
	refilled time.Time
}

type pickupAdmissionGate struct {
	shared       bool
	dynamicExec  *AdaptiveLimiter
	dynamicWait  *WaiterLimiter
	slots        chan struct{}
	waiters      chan struct{}
	tickets      chan struct{}
	waitTickets  chan struct{}
	rate         *windowLimiter
	queueTimeout time.Duration
}

func isPickupAdmissionPath(path string) bool {
	switch path {
	case "/api/v1/otp", "/api/v1/inbox", "/inbox/view", "/api/v1/mail/latest",
		"/api/v1/mail/recent", "/api/v1/mail/recent/",
		"/api/v1/pool/leases/:leaseID/code",
		"/api/v1/pool/intents", "/api/v1/pool/intents/:intent_id":
		return true
	default:
		return false
	}
}

func isPickupQueryWaitingPath(path string) bool {
	return path == "/api/v1/pool/leases/:leaseID/code" ||
		path == "/api/v1/otp" ||
		path == "/api/v1/pool/intents/:intent_id"
}

func (s *Server) setPickupAdmissionGate(gate *pickupAdmissionGate) {
	if s == nil {
		return
	}
	s.pickupGateMu.Lock()
	s.pickupGate = gate
	s.pickupGateMu.Unlock()
}

func (s *Server) currentPickupAdmissionGate() *pickupAdmissionGate {
	if s == nil {
		return nil
	}
	s.pickupGateMu.RLock()
	gate := s.pickupGate
	s.pickupGateMu.RUnlock()
	if gate != nil {
		return gate
	}
	s.pickupGateMu.Lock()
	defer s.pickupGateMu.Unlock()
	if s.pickupGate == nil {
		if s.sharedMailboxReceiver {
			s.pickupGate = s.sharedGate()
		} else {
			s.pickupGate = newStandardPickupAdmissionGate(pickupConcurrentLimit)
		}
	}
	return s.pickupGate
}

func newStandardPickupAdmissionGate(concurrentLimit int) *pickupAdmissionGate {
	return &pickupAdmissionGate{
		shared: false,
		slots:  make(chan struct{}, max(1, concurrentLimit)),
		rate:   newWindowLimiter(100, time.Second),
	}
}

func newSharedPickupAdmissionGate(concurrentLimit, waitingLimit, queueLimit int, queueTimeout time.Duration) *pickupAdmissionGate {
	return &pickupAdmissionGate{
		shared:       true,
		slots:        make(chan struct{}, max(1, concurrentLimit)),
		waiters:      make(chan struct{}, max(1, waitingLimit)),
		tickets:      make(chan struct{}, max(1, concurrentLimit+queueLimit)),
		waitTickets:  make(chan struct{}, max(1, waitingLimit+queueLimit/2)),
		queueTimeout: queueTimeout,
	}
}

// Admission runs before credential locks and database authentication. Shared
// readers wait briefly for capacity without multiplying upstream connections.
func (s *Server) pickupAdmission() gin.HandlerFunc {
	if s.sharedMailboxReceiver {
		return s.sharedPickupAdmission()
	}
	gate := newStandardPickupAdmissionGate(pickupConcurrentLimit)
	s.setPickupAdmissionGate(gate)
	return func(c *gin.Context) {
		if !isPickupAdmissionPath(c.FullPath()) {
			c.Next()
			return
		}
		c.Header("Cache-Control", "no-store")
		if retry := gate.rate.allowAt("pickup", s.now()); retry > 0 {
			if !s.markSilentPickupRateLimit(c, "global_rate", retry) {
				s.rejectMailboxPickup(c, "global_rate", "取件请求较多，请按 Retry-After 重试", retry)
				return
			}
		}
		select {
		case gate.slots <- struct{}{}:
			c.Set(pickupAdmissionHeldSlotKey, true)
			defer func() {
				c.Set(pickupAdmissionHeldSlotKey, false)
				<-gate.slots
			}()
		default:
			s.rejectMailboxPickup(c, "global_concurrency", "取件服务繁忙，请稍后重试", time.Second)
			return
		}
		c.Next()
	}
}

func (s *Server) sharedGate() *pickupAdmissionGate {
	if s.pickupExecution == nil {
		return newSharedPickupAdmissionGate(sharedPickupConcurrentLimit, sharedPickupWaitingLimit, sharedPickupQueueLimit, sharedPickupQueueTimeout)
	}
	return &pickupAdmissionGate{shared: true, dynamicExec: s.pickupExecution, dynamicWait: s.pickupWaiters, queueTimeout: sharedPickupQueueTimeout}
}

func (s *Server) sharedPickupAdmission() gin.HandlerFunc {
	gate := s.sharedGate()
	s.setPickupAdmissionGate(gate)
	return s.sharedPickupAdmissionHandler(gate)
}

func (s *Server) sharedPickupAdmissionWithCapacity(concurrentLimit, waitingLimit, queueLimit int, queueTimeout time.Duration) gin.HandlerFunc {
	gate := newSharedPickupAdmissionGate(concurrentLimit, waitingLimit, queueLimit, queueTimeout)
	s.setPickupAdmissionGate(gate)
	return s.sharedPickupAdmissionHandler(gate)
}

func (s *Server) sharedPickupAdmissionHandler(gate *pickupAdmissionGate) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isPickupAdmissionPath(c.FullPath()) {
			c.Next()
			return
		}
		c.Header("Cache-Control", "no-store")
		// POST /api/v1/pool/intents carries wait_seconds in its JSON body; defer
		// admission to poolCreateIntent so it always acquires waiter -> slot in the
		// same global order as GET waiting routes instead of slot -> waiter.
		if c.FullPath() == "/api/v1/pool/intents" && c.Request.Method == http.MethodPost {
			c.Next()
			return
		}
		wait, _ := strconv.Atoi(c.Query("wait_seconds"))
		waiting := isPickupQueryWaitingPath(c.FullPath()) && wait > 0
		release, ok := s.acquireGateAdmission(c, gate, true, waiting)
		if !ok {
			return
		}
		defer release()
		c.Next()
	}
}

func (s *Server) acquireGateAdmission(c *gin.Context, gate *pickupAdmissionGate, needSlot, needWaiter bool) (func(), bool) {
	if gate == nil || (!needSlot && !needWaiter) {
		return func() {}, true
	}
	if gate.dynamicExec != nil {
		var releaseWaiter func()
		var h *pickupExecHandle
		if needWaiter && gate.dynamicWait != nil {
			r, ok := gate.dynamicWait.Acquire(c.Request.Context())
			if !ok {
				s.rejectMailboxPickup(c, "wait_concurrency", "等待新码请求较多，请稍后重试", time.Second)
				return nil, false
			}
			releaseWaiter = r
			c.Set(pickupAdmissionHeldWaiterKey, true)
		}
		if needSlot {
			execCtx, cancel := context.WithTimeout(c.Request.Context(), max(gate.queueTimeout, 3*time.Second))
			r, ok, reason := gate.dynamicExec.Acquire(execCtx, c.ClientIP())
			cancel()
			if !ok {
				if releaseWaiter != nil {
					releaseWaiter()
					c.Set(pickupAdmissionHeldWaiterKey, false)
				}
				if c.Request.Context().Err() != nil {
					c.Abort()
					return nil, false
				}
				if reason == "client_concurrency" {
					s.rejectMailboxPickup(c, "global_concurrency", "取件服务繁忙，请稍后重试", time.Second)
				} else {
					s.rejectMailboxPickup(c, "global_queue", "取件服务繁忙，请稍后重试", time.Second)
				}
				return nil, false
			}
			h = &pickupExecHandle{release: r, activeStart: time.Now()}
			c.Set(pickupExecHandleKey, h)
			c.Set(pickupAdmissionHeldSlotKey, true)
		}
		return sync.OnceFunc(func() {
			if h != nil {
				h.finish(gate.dynamicExec)
				c.Set(pickupAdmissionHeldSlotKey, false)
			}
			if releaseWaiter != nil {
				releaseWaiter()
				c.Set(pickupAdmissionHeldWaiterKey, false)
			}
		}), true
	}
	if !gate.shared {
		if !needSlot {
			return func() {}, true
		}
		select {
		case gate.slots <- struct{}{}:
			c.Set(pickupAdmissionHeldSlotKey, true)
			return sync.OnceFunc(func() {
				c.Set(pickupAdmissionHeldSlotKey, false)
				<-gate.slots
			}), true
		default:
			s.rejectMailboxPickup(c, "global_concurrency", "取件服务繁忙，请稍后重试", time.Second)
			return nil, false
		}
	}

	var releases []func()
	rollback := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}

	if needWaiter {
		// Reserve ingress capacity as well as execution slots. A flood of
		// queued long waits must not crowd out ordinary reads before admission.
		select {
		case gate.waitTickets <- struct{}{}:
			releases = append(releases, func() { <-gate.waitTickets })
		default:
			rollback()
			s.rejectMailboxPickup(c, "wait_queue", "等待新码请求较多，请稍后重试", time.Second)
			return nil, false
		}
	}
	if needSlot {
		select {
		case gate.tickets <- struct{}{}:
			releases = append(releases, func() { <-gate.tickets })
		default:
			rollback()
			s.rejectMailboxPickup(c, "global_queue", "取件等待队列已满，请稍后重试", time.Second)
			return nil, false
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), gate.queueTimeout)
	defer cancel()
	acquire := func(semaphore chan struct{}, reason string) bool {
		select {
		case semaphore <- struct{}{}:
			if ctx.Err() == nil {
				return true
			}
			<-semaphore
		case <-ctx.Done():
		}
		if c.Request.Context().Err() == nil {
			s.rejectMailboxPickup(c, reason, "取件服务繁忙，请稍后重试", time.Second)
		} else {
			c.Abort()
		}
		return false
	}
	// Long waits cannot consume the capacity reserved for ordinary reads.
	if needWaiter {
		if !acquire(gate.waiters, "wait_concurrency") {
			rollback()
			return nil, false
		}
		c.Set(pickupAdmissionHeldWaiterKey, true)
		releases = append(releases, func() {
			c.Set(pickupAdmissionHeldWaiterKey, false)
			<-gate.waiters
		})
	}
	if needSlot {
		if !acquire(gate.slots, "global_concurrency") {
			rollback()
			return nil, false
		}
		c.Set(pickupAdmissionHeldSlotKey, true)
		releases = append(releases, func() {
			c.Set(pickupAdmissionHeldSlotKey, false)
			<-gate.slots
		})
	}
	if c.Request.Context().Err() != nil {
		rollback()
		c.Abort()
		return nil, false
	}
	return sync.OnceFunc(rollback), true
}

// The outer defer owns the current permit, even after multiple wakeups.
type pickupExecHandle struct {
	mu          sync.Mutex
	release     func()
	activeStart time.Time
	finished    bool
}

func (h *pickupExecHandle) endSegmentLocked(l *AdaptiveLimiter) {
	if h.release == nil {
		return
	}
	elapsed := time.Since(h.activeStart)
	h.release()
	h.release = nil
	l.ObserveLatency(elapsed)
}

func (h *pickupExecHandle) finish(l *AdaptiveLimiter) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.finished = true
	h.endSegmentLocked(l)
}

func (h *pickupExecHandle) suspend(l *AdaptiveLimiter) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.endSegmentLocked(l)
}

func (s *Server) suspendPickupExecutionSlot(c *gin.Context) func(context.Context) bool {
	v, _ := c.Get(pickupExecHandleKey)
	h, _ := v.(*pickupExecHandle)
	if h == nil || s == nil || s.pickupExecution == nil || !c.GetBool(pickupAdmissionHeldSlotKey) {
		return func(context.Context) bool { return true }
	}
	h.suspend(s.pickupExecution)
	c.Set(pickupAdmissionHeldSlotKey, false)
	return func(ctx context.Context) bool {
		h.mu.Lock()
		if h.finished || h.release != nil {
			active := !h.finished
			h.mu.Unlock()
			return active
		}
		h.mu.Unlock()
		release, ok, _ := s.pickupExecution.Acquire(ctx, c.ClientIP())
		if !ok {
			return false
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.finished || h.release != nil {
			release()
			return !h.finished
		}
		h.release, h.activeStart = release, time.Now()
		c.Set(pickupAdmissionHeldSlotKey, true)
		return true
	}
}

func (s *Server) pickupResumeTimeout() time.Duration {
	queueTimeout := sharedPickupQueueTimeout
	if gate := s.currentPickupAdmissionGate(); gate != nil && gate.queueTimeout > 0 {
		queueTimeout = gate.queueTimeout
	}
	return max(queueTimeout, 3*time.Second)
}

func (s *Server) tryResumePickupExecutionSlot(c *gin.Context, resume func(context.Context) bool, timeout time.Duration) bool {
	ctx := c.Request.Context()
	if ctx.Err() != nil {
		return false
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	ok := resume(execCtx)
	cancel()
	return ok
}

func (s *Server) resumePickupExecutionSlot(c *gin.Context, resume func(context.Context) bool) bool {
	if s.tryResumePickupExecutionSlot(c, resume, s.pickupResumeTimeout()) {
		return true
	}
	if c.Request.Context().Err() == nil {
		s.rejectMailboxPickup(c, "global_queue", "取件服务繁忙，请稍后重试", time.Second)
	}
	return false
}

// acquirePickupAdmission ensures pickup requests (including POST /api/v1/pool/intents
// whose wait_seconds lives in the JSON body) reserve any missing gate quota in a single
// consistent waiter -> slot order without double-acquiring slots already held by middleware.
func (s *Server) acquirePickupAdmission(c *gin.Context, waiting bool) (func(), bool) {
	gate := s.currentPickupAdmissionGate()
	if gate == nil {
		return func() {}, true
	}
	heldSlot := c.GetBool(pickupAdmissionHeldSlotKey)
	heldWaiter := c.GetBool(pickupAdmissionHeldWaiterKey)
	needSlot := !heldSlot
	needWaiter := waiting && gate.shared && !heldWaiter
	if !needSlot && !needWaiter {
		return func() {}, true
	}
	return s.acquireGateAdmission(c, gate, needSlot, needWaiter)
}

// acquirePickupWaitAdmission ensures long-polling waitPoolIntent requests enter
// the same pickupAdmission concurrency gate as poolLeaseCode without double-acquiring.
func (s *Server) acquirePickupWaitAdmission(c *gin.Context) (func(), bool) {
	return s.acquirePickupAdmission(c, true)
}

func (s *Server) rejectMailboxPickup(c *gin.Context, reason, message string, retry time.Duration) {
	retry = max(retry, time.Millisecond)
	c.Header("Retry-After", strconv.FormatInt(int64((retry+time.Second-1)/time.Second), 10))
	c.Header("X-Retry-After-Ms", strconv.FormatInt(int64((retry+time.Millisecond-1)/time.Millisecond), 10))
	c.Header("X-RateLimit-Reason", reason)
	c.Set("pickup_limit_reason", reason)
	status, code := http.StatusServiceUnavailable, "PICKUP_BUSY"
	if reason == "mailbox_rate" || reason == "mailbox_cooldown" || reason == "global_rate" {
		status, code = http.StatusTooManyRequests, "RATE_LIMITED"
	}
	s.writeAPIError(c, status, code, message)
	c.Abort()
}

// Call only after authentication. Shared receivers separate HTTP burst credit
// from upstream work; legacy fetches retain their completion-based cooldown.
func (s *Server) beginMailboxPickup(c *gin.Context, accountID, aliasID int64) (func(), bool) {
	return s.beginScopedMailboxPickupMode(c, accountID, aliasID, "", false)
}

func (s *Server) beginMailboxPickupMode(c *gin.Context, accountID, aliasID int64, waiting bool) (func(), bool) {
	return s.beginScopedMailboxPickupMode(c, accountID, aliasID, "", waiting)
}

func (s *Server) tryBeginMailboxPickupMode(c *gin.Context, accountID, aliasID int64, waiting bool) (func(), string, time.Duration, bool) {
	release, reason, _, retry, ok := s.tryBeginScopedMailboxPickupMode(c, accountID, aliasID, "", waiting)
	return release, reason, retry, ok
}

const pickupShardCapacity = pickupRateMaxEntries / 64

type aliasDemandShard struct {
	mu                    sync.Mutex
	aliasDemandRate       map[int64]aliasDemandRateState
	aliasScopedDemandRate map[string]aliasDemandRateState
	pickupRateCleanupAt   time.Time
}

type accountPickupShard struct {
	mu     sync.Mutex
	active map[int64]int
}

func (a *accountPickupShard) reserve(id int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active[id] >= pickupAccountLimit {
		return false
	}
	if a.active == nil {
		a.active = make(map[int64]int)
	}
	a.active[id]++
	return true
}

func (a *accountPickupShard) release(id int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.active[id]--
	if a.active[id] == 0 {
		delete(a.active, id)
	}
}

// Both maps share one cleanup clock and one capacity budget. Caller holds the mutex.
func (s *aliasDemandShard) cleanupMailboxPickupRatesLocked(now time.Time) {
	if now.Before(s.pickupRateCleanupAt) && len(s.aliasDemandRate)+len(s.aliasScopedDemandRate) < pickupShardCapacity {
		return
	}
	for id, state := range s.aliasDemandRate {
		if !state.inFlight && !state.waiting && !now.Before(state.nextAt) {
			delete(s.aliasDemandRate, id)
		}
	}
	for key, state := range s.aliasScopedDemandRate {
		if !state.inFlight && !state.waiting && !now.Before(state.nextAt) {
			delete(s.aliasScopedDemandRate, key)
		}
	}
	s.pickupRateCleanupAt = now.Add(time.Second)
}

// beginScopedMailboxPickupMode isolates HTTP refresh rate buckets per scope
// (empty scope uses the unscoped per-alias bucket; non-empty scopes such as a
// shared project token or public inbox viewer keep callers from starving each
// other with 429s) while upstream IMAP work remains coalesced per primary account.
func (s *Server) beginScopedMailboxPickupMode(c *gin.Context, accountID, aliasID int64, scope string, waiting bool) (func(), bool) {
	release, reason, message, retry, ok := s.tryBeginScopedMailboxPickupMode(c, accountID, aliasID, scope, waiting)
	if ok {
		return release, true
	}
	if s.markSilentPickupRateLimit(c, reason, retry) {
		return func() {}, true
	}
	s.rejectMailboxPickup(c, reason, message, retry)
	return nil, false
}

func (s *Server) tryBeginScopedMailboxPickupMode(c *gin.Context, accountID, aliasID int64, scope string, waiting bool) (func(), string, string, time.Duration, bool) {
	if publicSilentRateLimited(c) {
		return func() {}, "", "", 0, true
	}
	now := s.now()
	scoped := scope != ""
	scopeKey := ""
	if scoped {
		scopeKey = strconv.FormatInt(aliasID, 10) + "|" + scope
	}
	sh := &s.aliasDemandShards[uint64(aliasID)&63]
	sh.mu.Lock()
	if sh.aliasDemandRate == nil {
		sh.aliasDemandRate = make(map[int64]aliasDemandRateState)
	}
	if scoped && sh.aliasScopedDemandRate == nil {
		sh.aliasScopedDemandRate = make(map[string]aliasDemandRateState)
	}
	sh.cleanupMailboxPickupRatesLocked(now)
	var state aliasDemandRateState
	var exists bool
	if scoped {
		state, exists = sh.aliasScopedDemandRate[scopeKey]
	} else {
		state, exists = sh.aliasDemandRate[aliasID]
	}
	totalEntries := len(sh.aliasDemandRate) + len(sh.aliasScopedDemandRate)
	if s.sharedMailboxReceiver {
		return sh.tryBeginSharedMailboxPickupLocked(aliasID, scopeKey, waiting, now, state, exists, totalEntries)
	}
	message := ""
	reason := ""
	retry := aliasDemandMinimumInterval
	switch {
	case state.inFlight:
		reason, message = "mailbox_inflight", "同一邮箱正在取件，请等待本次请求完成"
	case now.Before(state.nextAt):
		reason, message = "mailbox_cooldown", "此邮箱取件冷却中，请按剩余时间重试"
		retry = state.nextAt.Sub(now)
	case !exists && totalEntries >= pickupShardCapacity:
		reason, message = "mailbox_capacity", "取件邮箱较多，请稍后重试"
	}
	if message != "" {
		sh.mu.Unlock()
		return nil, reason, message, retry, false
	}
	// inFlight protects the reservation while the account shard is locked separately.
	sh.setMailboxPickupStateLocked(aliasID, scopeKey, aliasDemandRateState{inFlight: true})
	sh.mu.Unlock()
	account := &s.accountPickupShards[uint64(accountID)&63]
	if !account.reserve(accountID) {
		sh.mu.Lock()
		if exists {
			sh.setMailboxPickupStateLocked(aliasID, scopeKey, state)
		} else if scoped {
			delete(sh.aliasScopedDemandRate, scopeKey)
		} else {
			delete(sh.aliasDemandRate, aliasID)
		}
		sh.mu.Unlock()
		return nil, "account_concurrency", "此主号取件请求已满，请稍后重试", retry, false
	}
	return sync.OnceFunc(func() {
		finished := s.now()
		account.release(accountID)
		sh.mu.Lock()
		defer sh.mu.Unlock()
		// Rejections above do not mutate the state. The cooldown is anchored to
		// this completed pickup, so repeated refreshes cannot push it forward.
		sh.setMailboxPickupStateLocked(aliasID, scopeKey, aliasDemandRateState{nextAt: finished.Add(aliasDemandMinimumInterval)})
	}), "", "", 0, true
}

// Called with the alias shard locked; every path releases it. Rejected attempts
// never spend credit or change its refill anchor. Only admissions mutate it.
func (s *aliasDemandShard) tryBeginSharedMailboxPickupLocked(
	aliasID int64,
	scopeKey string,
	waiting bool,
	now time.Time,
	state aliasDemandRateState,
	exists bool,
	totalEntries int,
) (func(), string, string, time.Duration, bool) {
	const capacity = sharedPickupBurst * aliasDemandMinimumInterval
	if !exists {
		state.credit, state.refilled = capacity, now
	}
	if now.After(state.refilled) {
		state.credit = min(capacity, state.credit+now.Sub(state.refilled))
		state.refilled = now
	}
	reason, message := "", ""
	retry := time.Second
	switch {
	case !exists && totalEntries >= pickupShardCapacity:
		reason, message = "mailbox_capacity", "取件邮箱较多，请稍后重试"
	case state.credit < aliasDemandMinimumInterval:
		reason, message = "mailbox_rate", "此邮箱短时刷新较多，请按剩余时间重试"
		retry = aliasDemandMinimumInterval - state.credit
	}
	if reason != "" {
		s.mu.Unlock()
		return nil, reason, message, retry, false
	}
	state.credit -= aliasDemandMinimumInterval
	state.nextAt = state.refilled.Add(capacity - state.credit)
	if waiting {
		state.waiters++
		state.waiting = true
	} else {
		state.readers++
		state.inFlight = true
	}
	s.setMailboxPickupStateLocked(aliasID, scopeKey, state)
	s.mu.Unlock()
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		current := s.getMailboxPickupStateLocked(aliasID, scopeKey)
		if waiting {
			current.waiters--
			current.waiting = current.waiters > 0
		} else {
			current.readers--
			current.inFlight = current.readers > 0
		}
		// Waiting, failures and cancellation do not restart a completion timer.
		s.setMailboxPickupStateLocked(aliasID, scopeKey, current)
	}), "", "", 0, true
}

func (s *aliasDemandShard) getMailboxPickupStateLocked(aliasID int64, scopeKey string) aliasDemandRateState {
	if scopeKey != "" {
		return s.aliasScopedDemandRate[scopeKey]
	}
	return s.aliasDemandRate[aliasID]
}

func (s *aliasDemandShard) setMailboxPickupStateLocked(aliasID int64, scopeKey string, state aliasDemandRateState) {
	if scopeKey != "" {
		s.aliasScopedDemandRate[scopeKey] = state
		return
	}
	s.aliasDemandRate[aliasID] = state
}
