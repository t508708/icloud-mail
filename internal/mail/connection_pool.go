package mail

import (
	"context"
	"errors"
	"net"
	"sort"
	"sync"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

const maxPooledAccounts = 128
const pooledConnectionTTL = 10 * time.Minute
const latencySamples = 256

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
	mu                sync.Mutex
	wg                sync.WaitGroup
	sessions          map[int64]*activeConnection
	closed            bool
	metrics           ConnectionMetrics
	dial              []float64
	fetch             []float64
	dialSeq, fetchSeq int
}

func (p *connectionPool) lease(id int64) (*activeConnection, func(), error) {
	s, err := p.acquire(id, true)
	if err != nil {
		return nil, nil, err
	}
	return s, sync.OnceFunc(func() {
		p.mu.Lock()
		s.pinned.Add(-1)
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
	if p.sessions == nil {
		p.sessions = make(map[int64]*activeConnection)
	}
	now := time.Now()
	var oldest *activeConnection
	var oldestUse time.Time
	for key, s := range p.sessions {
		s.mu.Lock()
		idle := s.pinned.Load() == 0 && !s.watching && len(s.slot) == 0
		lastUsed := s.lastUsed
		stale := s.closed || idle && now.Sub(lastUsed) >= pooledConnectionTTL
		s.mu.Unlock()
		if stale {
			retired = append(retired, s)
			delete(p.sessions, key)
		} else if idle && (oldest == nil || lastUsed.Before(oldestUse)) {
			oldest, oldestUse = s, lastUsed
		}
	}
	if s := p.sessions[id]; s != nil {
		if pin {
			s.pinned.Add(1)
		}
		return s, nil
	}
	if len(p.sessions) >= maxPooledAccounts {
		if oldest == nil {
			return nil, ErrConnectionPoolBusy
		}
		delete(p.sessions, oldest.accountID)
		retired = append(retired, oldest)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &activeConnection{
		ctx:         ctx,
		cancel:      cancel,
		accountID:   id,
		slot:        make(chan struct{}, 1),
		preemptIdle: make(chan struct{}, 1),
		events:      make(chan struct{}, 1),
		lastUsed:    time.Now(),
	}
	if pin {
		s.pinned.Add(1)
	}
	p.sessions[id] = s
	// No keepalive traffic is generated for unwatched sessions. Expire them
	// even when there are no further calls into the pool.
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		tick := time.NewTicker(pooledConnectionTTL)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				p.mu.Lock()
				if p.sessions[id] != s {
					p.mu.Unlock()
					return
				}
				s.mu.Lock()
				stale := s.pinned.Load() == 0 && !s.watching && len(s.slot) == 0 && time.Since(s.lastUsed) >= pooledConnectionTTL
				s.mu.Unlock()
				if stale {
					delete(p.sessions, id)
				}
				p.mu.Unlock()
				if stale {
					s.close()
					return
				}
			}
		}
	}()
	return s, nil
}

func (f *Fetcher) EvictAccountConnection(id int64) {
	if f == nil {
		return
	}
	p := &f.connections
	p.mu.Lock()
	s := p.sessions[id]
	delete(p.sessions, id)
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
	} else {
		p.sessions = nil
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
	sessions := p.sessions
	p.sessions = nil
	p.mu.Unlock()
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
	leaseCtx, cancel := context.WithCancelCause(ctx)
	stopOwner := func() bool { return true }
	if settings.connection != nil {
		stopOwner = context.AfterFunc(settings.connection.ctx, func() { cancel(context.Canceled) })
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
	settings.onSlotAcquired = startSetupBudget
	client, reused, release, err := leaseArchiveConnection(leaseCtx, accountID, address, host, username, password, settings)
	stopSetupBudget()
	cleanup := sync.OnceFunc(func() { unpin(); stopOwner(); cancel(context.Canceled) })
	if cause := context.Cause(leaseCtx); cause != nil {
		if err == nil {
			release(false)
		}
		err = cause
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	return &archiveConnectionLease{client: client, session: settings.connection, reused: reused,
		release: func(healthy bool) { release(healthy); cleanup() }}, nil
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
