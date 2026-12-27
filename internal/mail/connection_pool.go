package mail

import (
	"container/list"
	"context"
	"errors"
	"net"
	"sort"
	"sync"
	"syscall"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

const (
	minPooledAccounts          = 256
	maxPooledAccountsCap       = 4096
	pooledAccountsNofilePct    = 35
	poolAcquireStaleCheckLimit = 4
	poolAcquireEvictScanLimit  = 32
	pooledConnectionTTL        = 10 * time.Minute
	poolReapMinInterval        = 50 * time.Millisecond
	poolReapMaxInterval        = 30 * time.Second
	poolReapFastMinInterval    = 5 * time.Millisecond
	latencySamples             = 256
)

func dynamicMaxPooledAccounts() int {
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil || rl.Cur == 0 {
		return minPooledAccounts
	}
	if rl.Cur >= uint64(maxPooledAccountsCap)*100/pooledAccountsNofilePct+1 {
		return maxPooledAccountsCap
	}
	target := int(rl.Cur) * pooledAccountsNofilePct / 100
	if target < minPooledAccounts {
		return minPooledAccounts
	}
	if target > maxPooledAccountsCap {
		return maxPooledAccountsCap
	}
	return target
}

var ErrConnectionPoolBusy = connectionPoolBusyError{}

// Capacity pressure uses the synchronizer's existing bounded transport retry.
type connectionPoolBusyError struct{}

func (connectionPoolBusyError) Error() string   { return "IMAP session capacity exhausted" }
func (connectionPoolBusyError) Timeout() bool   { return false }
func (connectionPoolBusyError) Temporary() bool { return true }

type StageLatency struct {
	DialAuthP50         float64 `json:"dial_auth_p50"`
	DialAuthP95         float64 `json:"dial_auth_p95"`
	IncrementalFetchP50 float64 `json:"incremental_fetch_p50"`
	IncrementalFetchP95 float64 `json:"incremental_fetch_p95"`
}

type ConnectionMetrics struct {
	TotalAcquires uint64       `json:"total_acquires"`
	ReuseHits     uint64       `json:"conn_reuse_hits"`
	FreshDials    uint64       `json:"conn_fresh_dials"`
	ReuseRatePct  float64      `json:"conn_reuse_hit_rate_pct"`
	StageLatency  StageLatency `json:"stage_latency_ms"`
}

type connectionPool struct {
	mu                  sync.Mutex
	wg                  sync.WaitGroup
	sessions            map[int64]*activeConnection
	lru                 *list.List
	idleLRU             *list.List
	idleElems           map[*activeConnection]*list.Element
	reaperStarted       bool
	reapInterval        time.Duration
	stopCh              chan struct{}
	reapResetCh         chan struct{}
	maxAccounts         int
	computedMaxAccounts int
	ttl                 time.Duration
	closed              bool
	metrics             ConnectionMetrics
	dial                []float64
	fetch               []float64
	dialSeq, fetchSeq   int
}

func (p *connectionPool) initLocked() {
	if p.sessions == nil {
		p.sessions = make(map[int64]*activeConnection)
	}
	if p.lru == nil {
		p.lru = list.New()
	}
	if p.idleLRU == nil {
		p.idleLRU = list.New()
	}
	if p.idleElems == nil {
		p.idleElems = make(map[*activeConnection]*list.Element)
	}
}

func (p *connectionPool) capacityLocked() int {
	if p.maxAccounts > 0 {
		return p.maxAccounts
	}
	if p.computedMaxAccounts <= 0 {
		p.computedMaxAccounts = dynamicMaxPooledAccounts()
	}
	return p.computedMaxAccounts
}

func (p *connectionPool) ttlLocked() time.Duration {
	if p.ttl > 0 {
		return p.ttl
	}
	return pooledConnectionTTL
}

func poolReapInterval(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		ttl = pooledConnectionTTL
	}
	interval := ttl / 2
	// 兼容单测动态设置的极短 TTL（例如 20ms），避免 50ms 下限拉长过期检测。
	if ttl < 2*poolReapMinInterval {
		if interval < poolReapFastMinInterval {
			return poolReapFastMinInterval
		}
		return interval
	}
	if interval < poolReapMinInterval {
		return poolReapMinInterval
	}
	if interval > poolReapMaxInterval {
		return poolReapMaxInterval
	}
	return interval
}

func (p *connectionPool) removeIdleLocked(s *activeConnection) {
	if s == nil || p.idleElems == nil {
		return
	}
	if elem, ok := p.idleElems[s]; ok {
		if p.idleLRU != nil {
			p.idleLRU.Remove(elem)
		}
		delete(p.idleElems, s)
	}
}

func (p *connectionPool) markIdleFrontLocked(s *activeConnection) {
	if s == nil || p.idleLRU == nil || p.idleElems == nil || p.sessions[s.accountID] != s {
		return
	}
	if elem, ok := p.idleElems[s]; ok {
		p.idleLRU.MoveToFront(elem)
		return
	}
	p.idleElems[s] = p.idleLRU.PushFront(s)
}

func (p *connectionPool) markIdleBackLocked(s *activeConnection) {
	if s == nil || p.idleLRU == nil || p.idleElems == nil || p.sessions[s.accountID] != s {
		return
	}
	if _, ok := p.idleElems[s]; ok {
		return
	}
	p.idleElems[s] = p.idleLRU.PushBack(s)
}

func (p *connectionPool) syncIdleLocked(s *activeConnection) {
	if s == nil || p.sessions[s.accountID] != s {
		p.removeIdleLocked(s)
		return
	}
	s.mu.Lock()
	idle := !s.closed && s.pinned.Load() == 0 && !s.watching && len(s.slot) == 0
	s.mu.Unlock()
	if idle {
		p.markIdleFrontLocked(s)
	} else {
		p.removeIdleLocked(s)
	}
}

func (p *connectionPool) removeLocked(s *activeConnection) {
	if s == nil {
		return
	}
	if p.sessions[s.accountID] == s {
		delete(p.sessions, s.accountID)
	}
	if s.lruElem != nil && p.lru != nil {
		p.lru.Remove(s.lruElem)
		s.lruElem = nil
	}
	p.removeIdleLocked(s)
}

func (p *connectionPool) touchLocked(s *activeConnection) {
	if s == nil || s.lruElem == nil || p.lru == nil {
		return
	}
	if p.sessions[s.accountID] == s {
		p.lru.MoveToFront(s.lruElem)
	}
}

func (p *connectionPool) findEvictableLocked() *activeConnection {
	// 优先从 idleLRU 队尾 O(1) 弹出空闲会话，弹出前二次校验实时状态。
	if p.idleLRU != nil {
		for elem := p.idleLRU.Back(); elem != nil; {
			prev := elem.Prev()
			s := elem.Value.(*activeConnection)
			s.mu.Lock()
			evictable := s.closed || (s.pinned.Load() == 0 && !s.watching && len(s.slot) == 0)
			s.mu.Unlock()
			if evictable {
				return s
			}
			// 会话已转为活跃/watching/占槽，从 idleLRU 摘除并继续。
			p.removeIdleLocked(s)
			elem = prev
		}
	}
	// 最多 32 步有界后备检查，兜底极少数脱离 watching 后尚未归还 idleLRU 的会话。
	scanned := 0
	for elem := p.lru.Back(); elem != nil && scanned < poolAcquireEvictScanLimit; elem = elem.Prev() {
		s := elem.Value.(*activeConnection)
		s.mu.Lock()
		evictable := s.closed || (s.pinned.Load() == 0 && !s.watching && len(s.slot) == 0)
		s.mu.Unlock()
		if evictable {
			return s
		}
		scanned++
	}
	return nil
}

func (p *connectionPool) ensureReaperLocked(ttl time.Duration) {
	wantInterval := poolReapInterval(ttl)
	if p.reaperStarted {
		if wantInterval < p.reapInterval {
			p.reapInterval = wantInterval
			if p.reapResetCh != nil {
				select {
				case p.reapResetCh <- struct{}{}:
				default:
				}
			}
		}
		return
	}
	p.reaperStarted = true
	p.reapInterval = wantInterval
	p.stopCh = make(chan struct{})
	p.reapResetCh = make(chan struct{}, 1)
	stopCh := p.stopCh
	resetCh := p.reapResetCh
	p.wg.Add(1)
	go p.reapLoop(stopCh, resetCh, wantInterval)
}

func (p *connectionPool) reapLoop(stopCh <-chan struct{}, resetCh <-chan struct{}, interval time.Duration) {
	defer func() {
		p.mu.Lock()
		p.reaperStarted = false
		p.reapResetCh = nil
		p.mu.Unlock()
		p.wg.Done()
	}()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	currentInterval := interval
	for {
		select {
		case <-stopCh:
			return
		case <-resetCh:
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				return
			}
			nextInterval := poolReapInterval(p.ttlLocked())
			p.reapInterval = nextInterval
			p.mu.Unlock()
			if nextInterval != currentInterval {
				currentInterval = nextInterval
				tick.Reset(currentInterval)
			}
		case <-tick.C:
			p.reapExpired()
			p.mu.Lock()
			if !p.closed {
				nextInterval := poolReapInterval(p.ttlLocked())
				p.reapInterval = nextInterval
				if nextInterval != currentInterval {
					currentInterval = nextInterval
					tick.Reset(currentInterval)
				}
			}
			p.mu.Unlock()
		}
	}
}

func (p *connectionPool) reapExpired() {
	var retired []*activeConnection
	p.mu.Lock()
	if p.closed || p.lru == nil {
		p.mu.Unlock()
		return
	}
	ttl := p.ttlLocked()
	now := time.Now()
	if p.idleLRU != nil {
		nonExpiredStreak := 0
		for elem := p.idleLRU.Back(); elem != nil; {
			prev := elem.Prev()
			s := elem.Value.(*activeConnection)
			s.mu.Lock()
			closed := s.closed
			idle := !closed && s.pinned.Load() == 0 && !s.watching && len(s.slot) == 0
			stale := closed || (idle && now.Sub(s.lastUsed) >= ttl)
			s.mu.Unlock()
			if stale {
				p.removeLocked(s)
				retired = append(retired, s)
				nonExpiredStreak = 0
			} else if !idle {
				p.removeIdleLocked(s)
			} else {
				nonExpiredStreak++
				if nonExpiredStreak >= poolAcquireStaleCheckLimit {
					break
				}
			}
			elem = prev
		}
	}
	// 有界兜底检查最多 32 个 lru 队尾会话：回收脱离 watching 后已过期的会话或补入 idleLRU。
	checked := 0
	for elem := p.lru.Back(); elem != nil && checked < poolAcquireEvictScanLimit; checked++ {
		prev := elem.Prev()
		s := elem.Value.(*activeConnection)
		if _, tracked := p.idleElems[s]; !tracked {
			s.mu.Lock()
			closed := s.closed
			idle := !closed && s.pinned.Load() == 0 && !s.watching && len(s.slot) == 0
			stale := closed || (idle && now.Sub(s.lastUsed) >= ttl)
			s.mu.Unlock()
			if stale {
				p.removeLocked(s)
				retired = append(retired, s)
			} else if idle {
				p.markIdleBackLocked(s)
			}
		}
		elem = prev
	}
	p.mu.Unlock()
	for _, s := range retired {
		s.close()
	}
}

func (p *connectionPool) lease(id int64) (*activeConnection, func(), error) {
	s, err := p.acquire(id, true)
	if err != nil {
		return nil, nil, err
	}
	return s, sync.OnceFunc(func() {
		p.mu.Lock()
		remaining := s.pinned.Add(-1)
		p.touchLocked(s)
		if p.sessions[s.accountID] == s {
			if remaining == 0 {
				p.syncIdleLocked(s)
			} else {
				p.removeIdleLocked(s)
			}
		}
		p.mu.Unlock()
	}), nil
}

func (p *connectionPool) acquire(id int64, pin bool) (*activeConnection, error) {
	var retired []*activeConnection
	p.mu.Lock()
	defer func() {
		p.mu.Unlock()
		for _, s := range retired {
			s.close()
		}
	}()
	if p.closed {
		return nil, context.Canceled
	}
	p.initLocked()
	ttl := p.ttlLocked()
	p.ensureReaperLocked(ttl)
	now := time.Now()
	// O(1) bounded LRU tail sweep: inspect at most 4 oldest sessions per acquire.
	checked := 0
	for elem := p.lru.Back(); elem != nil && checked < poolAcquireStaleCheckLimit; checked++ {
		prev := elem.Prev()
		s := elem.Value.(*activeConnection)
		s.mu.Lock()
		idle := s.pinned.Load() == 0 && !s.watching && len(s.slot) == 0
		stale := s.closed || (idle && now.Sub(s.lastUsed) >= ttl)
		s.mu.Unlock()
		if stale {
			p.removeLocked(s)
			retired = append(retired, s)
		}
		elem = prev
	}
	if s := p.sessions[id]; s != nil {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			p.removeLocked(s)
			retired = append(retired, s)
		} else {
			if pin {
				s.pinned.Add(1)
				p.removeIdleLocked(s)
			} else {
				p.syncIdleLocked(s)
			}
			p.touchLocked(s)
			return s, nil
		}
	}
	if len(p.sessions) >= p.capacityLocked() {
		victim := p.findEvictableLocked()
		if victim == nil {
			return nil, ErrConnectionPoolBusy
		}
		p.removeLocked(victim)
		retired = append(retired, victim)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &activeConnection{
		ctx:         ctx,
		cancel:      cancel,
		accountID:   id,
		slot:        make(chan struct{}, 1),
		preemptIdle: make(chan struct{}, 1),
		events:      make(chan struct{}, 1),
		lastUsed:    now,
	}
	if pin {
		s.pinned.Add(1)
	}
	p.sessions[id] = s
	s.lruElem = p.lru.PushFront(s)
	if !pin {
		p.markIdleFrontLocked(s)
	}
	return s, nil
}

func (f *Fetcher) EvictAccountConnection(id int64) {
	if f == nil {
		return
	}
	p := &f.connections
	p.mu.Lock()
	s := p.sessions[id]
	if s != nil {
		p.removeLocked(s)
	}
	p.mu.Unlock()
	if s != nil {
		s.close()
	}
}

// EvictAllConnections closes and removes every pooled IMAP session (for
// example when the process-wide fallback proxy changes at runtime).
func (f *Fetcher) EvictAllConnections() {
	if f == nil {
		return
	}
	p := &f.connections
	p.mu.Lock()
	sessions := p.sessions
	if !p.closed {
		p.sessions = make(map[int64]*activeConnection)
		p.lru = list.New()
		p.idleLRU = list.New()
		p.idleElems = make(map[*activeConnection]*list.Element)
	} else {
		p.sessions = nil
		p.lru = nil
		p.idleLRU = nil
		p.idleElems = nil
	}
	for _, s := range sessions {
		s.lruElem = nil
	}
	p.mu.Unlock()
	for _, s := range sessions {
		s.close()
	}
}

// EvictAllIdleConnections closes and removes all active pooled IMAP sessions
// (including IDLE watchers) idempotently, e.g. when PanicStop activates.
func (f *Fetcher) EvictAllIdleConnections() {
	f.EvictAllConnections()
}

func (p *connectionPool) close() {
	p.mu.Lock()
	p.closed = true
	stopCh := p.stopCh
	p.stopCh = nil
	sessions := p.sessions
	p.sessions = nil
	p.lru = nil
	p.idleLRU = nil
	p.idleElems = nil
	for _, s := range sessions {
		s.lruElem = nil
	}
	p.mu.Unlock()
	if stopCh != nil {
		close(stopCh)
	}
	for _, s := range sessions {
		s.close()
	}
	p.wg.Wait()
}

func (p *connectionPool) hit() {
	p.mu.Lock()
	p.metrics.ReuseHits++
	p.mu.Unlock()
}

func (p *connectionPool) observeStage(dial bool, duration time.Duration) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	samples, seq := &p.fetch, &p.fetchSeq
	if dial {
		samples, seq = &p.dial, &p.dialSeq
	}
	ms := float64(duration) / float64(time.Millisecond)
	if len(*samples) < latencySamples {
		*samples = append(*samples, ms)
	} else {
		(*samples)[*seq%latencySamples] = ms
	}
	*seq++
}

func (f *Fetcher) ConnectionMetrics() ConnectionMetrics {
	p := &f.connections
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.metrics
	m.TotalAcquires = m.ReuseHits + m.FreshDials
	if m.TotalAcquires > 0 {
		m.ReuseRatePct = float64(m.ReuseHits) * 100 / float64(m.TotalAcquires)
	}
	percentiles := func(values []float64) (float64, float64) {
		if len(values) == 0 {
			return 0, 0
		}
		values = append([]float64(nil), values...)
		sort.Float64s(values)
		return values[(len(values)*50+99)/100-1], values[(len(values)*95+99)/100-1]
	}
	m.StageLatency.DialAuthP50, m.StageLatency.DialAuthP95 = percentiles(p.dial)
	m.StageLatency.IncrementalFetchP50, m.StageLatency.IncrementalFetchP95 = percentiles(p.fetch)
	return m
}

func acquireArchiveConnection(ctx context.Context, accountID int64, address, host, username, password string, settings fetchSettings) (*imapclient.Client, bool, func(bool), error) {
	lease, err := acquireArchiveLease(ctx, accountID, address, host, username, password, settings)
	if err != nil {
		return nil, false, nil, err
	}
	return lease.client, lease.reused, lease.release, nil
}

type archiveConnectionLease struct {
	client  *imapclient.Client
	session *activeConnection
	reused  bool
	release func(bool)
}

func resolveGuardAccountID(ctx context.Context, accountID int64, settings fetchSettings) int64 {
	if route, ok := ctx.Value(nativeRouteKey{}).(nativeRoute); ok && settings.nativeAuth != nil &&
		route.ownerID > 0 && route.ownerID == settings.nativeAuth.AccountID {
		return route.ownerID
	}
	if settings.nativeAuth != nil && settings.nativeAuth.AccountID > 0 {
		return settings.nativeAuth.AccountID
	}
	return accountID
}

func acquireArchiveLease(ctx context.Context, accountID int64, address, host, username, password string, settings fetchSettings) (*archiveConnectionLease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	guardAccountID := resolveGuardAccountID(ctx, accountID, settings)
	if route, ok := ctx.Value(nativeRouteKey{}).(nativeRoute); ok && settings.nativeAuth != nil &&
		route.ownerID > 0 && route.ownerID == settings.nativeAuth.AccountID {
		if route.receiverID > 0 && accountID == route.ownerID {
			accountID = -route.receiverID
		}
		if selected := NativeIMAPHostForRegion(host, route.region); selected != host {
			_, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			host, address = selected, net.JoinHostPort(selected, port)
		}
	}
	if settings.egressGuard != nil {
		if err := settings.egressGuard(ctx, guardAccountID); err != nil {
			return nil, err
		}
	}
	if ownerID, ok := ctx.Value(activeConnectionKey{}).(int64); settings.activeRecent && ok && ownerID != accountID {
		return nil, errors.New("active IMAP connection account mismatch")
	}
	unpin := func() {}
	if settings.pool != nil {
		var err error
		settings.connection, unpin, err = settings.pool.lease(accountID)
		if err != nil {
			return nil, err
		}
	}
	// Native attestation, IMAP capability negotiation, and fast ATOKEN
	// authentication have separate budgets. Leave room for sidecar ADI
	// cold-start queueing plus the existing background-observer handoff.
	setupBudget := settings.timeout
	if settings.nativeAuth != nil {
		setupBudget = max(settings.timeout*3, nativeIMAPSetupMinBudget)
	} else if retry := archiveTLSRetryTimeout(host, settings.timeout); retry > 0 {
		// Leave room for both TLS attempts and the remaining setup work.
		setupBudget += settings.timeout + retry
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		leaseCtx, cancel := context.WithCancelCause(ctx)
		stopOwner := func() bool { return true }
		if settings.connection != nil {
			stopOwner = context.AfterFunc(settings.connection.ctx, func() { cancel(context.Canceled) })
		}
		// Start setupBudget only after session.slot is acquired so queueing behind
		// an active lease or IDLE preemption never burns the dial/auth budget.
		var timerMu sync.Mutex
		var timer *time.Timer
		var timedOut chan struct{}
		timerStopped := false
		startSetupBudget := sync.OnceFunc(func() {
			timerMu.Lock()
			defer timerMu.Unlock()
			if timerStopped || leaseCtx.Err() != nil {
				return
			}
			ch := make(chan struct{})
			timedOut = ch
			timer = time.AfterFunc(setupBudget, func() {
				cancel(context.DeadlineExceeded)
				close(ch)
			})
		})
		stopSetupBudget := func() {
			timerMu.Lock()
			timerStopped = true
			t := timer
			ch := timedOut
			timerMu.Unlock()
			if t != nil && !t.Stop() {
				<-ch
			}
		}
		attemptSettings := settings
		attemptSettings.onSlotAcquired = startSetupBudget
		client, reused, release, err := leaseArchiveConnection(leaseCtx, accountID, address, host, username, password, attemptSettings)
		stopSetupBudget()
		if cause := context.Cause(leaseCtx); cause != nil {
			if err == nil {
				release(false)
			}
			err = cause
		}
		if err == nil {
			cleanup := sync.OnceFunc(func() { unpin(); stopOwner(); cancel(context.Canceled) })
			return &archiveConnectionLease{
				client:  client,
				session: settings.connection,
				reused:  reused,
				release: func(healthy bool) { release(healthy); cleanup() },
			}, nil
		}
		stopOwner()
		cancel(context.Canceled)
		lastErr = err
		if attempt == 0 && errors.Is(err, errStaleIdleSession) && ctx.Err() == nil &&
			(settings.connection == nil || settings.connection.ctx.Err() == nil) {
			continue
		}
		break
	}
	unpin()
	return nil, lastErr
}

// Only the slot owner may change IDLE or issue protocol commands.
func (s *activeConnection) stopIdle() error {
	return s.stopIdleWithin(0)
}

func (s *activeConnection) stopIdleWithin(timeout time.Duration) (err error) {
	s.mu.Lock()
	idle, conn := s.idle, s.conn
	if timeout <= 0 {
		timeout = s.idleTimeout
	}
	s.idle = nil
	s.listening = false
	s.mu.Unlock()
	if conn != nil {
		conn.disableIdle()
	}
	if idle == nil {
		return nil
	}
	if conn != nil && timeout > 0 {
		if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}
		// An unsolicited response can make the decoder reset the socket deadline.
		closed := make(chan struct{})
		timer := time.AfterFunc(timeout, func() { _ = conn.Close(); close(closed) })
		defer func() {
			if !timer.Stop() {
				<-closed
				err = context.DeadlineExceeded
			}
		}()
	}
	if err := idle.Close(); err != nil {
		return err
	}
	return idle.Wait()
}

func (s *activeConnection) startIdle(client *imapclient.Client, timeout time.Duration) error {
	s.mu.Lock()
	skip := s.closed || !s.watching || s.idle != nil
	s.mu.Unlock()
	if skip {
		return nil
	}
	if !client.Caps().Has(imap.CapIdle) && !client.Caps().Has(imap.CapIMAP4rev2) {
		return ErrIdleUnsupported
	}
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = client.Close(); close(stopped) })
	s.mu.Lock()
	s.listening = true
	s.mu.Unlock()
	idle, err := client.Idle()
	if !stop() {
		<-stopped
		s.mu.Lock()
		s.listening = false
		s.mu.Unlock()
		return ctx.Err()
	}
	if err == nil {
		s.mu.Lock()
		if s.closed || !s.watching || s.client != client {
			s.listening = false
			s.mu.Unlock()
			closeCtx, closeCancel := context.WithTimeout(s.ctx, timeout)
			defer closeCancel()
			closeStopped := make(chan struct{})
			closeStop := context.AfterFunc(closeCtx, func() { _ = client.Close(); close(closeStopped) })
			closeErr := idle.Close()
			waitErr := idle.Wait()
			if !closeStop() {
				<-closeStopped
				return closeCtx.Err()
			}
			if closeErr != nil {
				return closeErr
			}
			return waitErr
		}
		s.idle = idle
		s.idleTimeout = timeout
		s.listening = true
		if s.conn != nil {
			_ = s.conn.enableIdle()
		}
		s.mu.Unlock()
	} else {
		s.mu.Lock()
		s.listening = false
		s.mu.Unlock()
	}
	return err
}
