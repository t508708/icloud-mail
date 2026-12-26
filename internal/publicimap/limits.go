package publicimap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	handshakeTimeout     = 10 * time.Second
	commandTimeout       = 30 * time.Second
	writeTimeout         = 30 * time.Second
	idleTimeout          = 30 * time.Minute
	demandInterval       = 20 * time.Second
	maxMailboxMessages   = 10000
	maxSearchDepth       = 32
	maxSearchNodes       = 128
	maxSearchBytes       = 256 << 20
	maxSearchDecodeBytes = 4 << 20
	maxFetchExtractBytes = 16 << 20
	maxFetchScanBytes    = 64 << 20
	maxHeaderBytes       = 256 << 10
	maxFetchMIMEDepth    = 32
	maxFetchMIMEParts    = 4096
	maxFetchSections     = 64
)

type authWindow struct {
	failures           int
	resetAt, createdAt time.Time
}

const authFailureLimit = 20

type authFailureLimiter struct {
	mu       sync.Mutex
	capacity int
	entries  map[string]authWindow
}

func newAuthFailures(capacity int) *authFailureLimiter {
	return &authFailureLimiter{capacity: capacity, entries: make(map[string]authWindow)}
}

func normalizeRateLimitHost(host string) string {
	trimmed := strings.TrimSpace(host)
	trimmed = strings.TrimPrefix(trimmed, "[")
	trimmed = strings.TrimSuffix(trimmed, "]")
	if zone := strings.IndexByte(trimmed, '%'); zone >= 0 {
		trimmed = trimmed[:zone]
	}
	if addr, err := netip.ParseAddr(trimmed); err == nil {
		addr = addr.Unmap()
		if addr.Is6() {
			return netip.PrefixFrom(addr, 64).Masked().String()
		}
		return addr.String()
	}
	return strings.ToLower(trimmed)
}

func authKeys(host, address string) [2]string {
	bucket := normalizeRateLimitHost(host)
	digest := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(address))))
	return [2]string{
		"ip:" + bucket,
		"ipmail:" + bucket + ":" + hex.EncodeToString(digest[:]),
	}
}

func (l *authFailureLimiter) allowed(host, address string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, key := range authKeys(host, address) {
		if e, ok := l.entries[key]; ok && now.Before(e.resetAt) && e.failures >= authFailureLimit {
			return false
		}
	}
	return true
}

func (l *authFailureLimiter) reset(host, address string) {
	keys := authKeys(host, address)
	l.mu.Lock()
	defer l.mu.Unlock()
	// Only clear the per-account bucket; never reset the IP-wide aggregate bucket
	// so a single valid login cannot zero out ongoing IP brute-force counters.
	delete(l.entries, keys[1])
}

func (l *authFailureLimiter) record(host, address string, now time.Time) {
	if l.capacity <= 0 {
		return
	}
	keys := authKeys(host, address)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, key := range keys {
		e, exists := l.entries[key]
		if exists && now.Before(e.resetAt) {
			e.failures++
			l.entries[key] = e
			continue
		}
		delete(l.entries, key)
		if len(l.entries) >= l.capacity {
			// Reclaim expired entries first, then evict only non-blocked entries.
			// Never evict an active penalty block before its resetAt expires.
			var oldest string
			for k, e := range l.entries {
				if !now.Before(e.resetAt) {
					delete(l.entries, k)
					continue
				}
				if k == keys[0] || k == keys[1] {
					continue
				}
				if e.failures >= authFailureLimit {
					continue
				}
				if oldest == "" || e.createdAt.Before(l.entries[oldest].createdAt) {
					oldest = k
				}
			}
			if len(l.entries) >= l.capacity {
				if oldest == "" {
					continue
				}
				delete(l.entries, oldest)
			}
		}
		l.entries[key] = authWindow{failures: 1, createdAt: now, resetAt: now.Add(5 * time.Minute)}
	}
}

type connectionBudget struct {
	mu                     sync.Mutex
	maximum, perIP, active int
	ips                    map[string]int
}

func newConnectionBudget(maximum, perIP int) *connectionBudget {
	return &connectionBudget{maximum: maximum, perIP: perIP, ips: make(map[string]int)}
}

func (b *connectionBudget) acquire(host string) bool {
	bucket := normalizeRateLimitHost(host)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active >= b.maximum || b.ips[bucket] >= b.perIP {
		return false
	}
	b.active++
	b.ips[bucket]++
	return true
}

func (b *connectionBudget) release(host string) {
	bucket := normalizeRateLimitHost(host)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active > 0 {
		b.active--
	}
	if count := b.ips[bucket]; count <= 1 {
		delete(b.ips, bucket)
	} else {
		b.ips[bucket] = count - 1
	}
}

type budgetListener struct {
	net.Listener
	budget *connectionBudget
}

func isTransientAcceptError(err error) bool {
	if err == nil || errors.Is(err, net.ErrClosed) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && (netErr.Timeout() || netErr.Temporary()) {
		return true
	}
	return errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EMFILE) ||
		errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.EAGAIN) ||
		errors.Is(err, syscall.EINTR)
}

func (l *budgetListener) Accept() (net.Conn, error) {
	var tempDelay time.Duration
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			if isTransientAcceptError(err) {
				if tempDelay == 0 {
					tempDelay = 5 * time.Millisecond
				} else {
					tempDelay = min(tempDelay*2, time.Second)
				}
				time.Sleep(tempDelay)
				continue
			}
			return nil, err
		}
		tempDelay = 0
		host := ""
		if conn.RemoteAddr() != nil {
			var splitErr error
			host, _, splitErr = net.SplitHostPort(conn.RemoteAddr().String())
			if splitErr != nil {
				host = conn.RemoteAddr().String()
			}
		}
		host = normalizeRateLimitHost(host)
		if !l.budget.acquire(host) {
			_ = conn.Close()
			continue
		}
		c := &budgetConn{Conn: conn, budget: l.budget, host: host}
		if err := c.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
			_ = c.Close()
			continue
		}
		return c, nil
	}
}

type budgetConn struct {
	net.Conn
	budget    *connectionBudget
	host      string
	close     sync.Once
	readMu    sync.Mutex
	writeMu   sync.Mutex
	idleUntil time.Time
}

// go-imap sets the same 35-minute deadline for IDLE and the first byte of
// authenticated commands. Its IDLE reader and session callback race to start.
func (c *budgetConn) SetReadDeadline(deadline time.Time) error {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	limit := c.idleUntil
	if limit.IsZero() {
		limit = time.Now().Add(commandTimeout)
	}
	if deadline.IsZero() || deadline.After(limit) {
		deadline = limit
	}
	return c.Conn.SetReadDeadline(deadline)
}

func (c *budgetConn) setIdle(active bool) error {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if active {
		c.idleUntil = time.Now().Add(idleTimeout)
		return c.Conn.SetReadDeadline(c.idleUntil)
	}
	c.idleUntil = time.Time{}
	return c.Conn.SetReadDeadline(time.Now().Add(commandTimeout))
}

func (c *budgetConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	_ = c.Conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	c.writeMu.Unlock()
	n, err := c.Conn.Write(p)
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			_ = c.Close()
		}
	}
	return n, err
}

func (c *budgetConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err == nil {
		return n, nil
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		// A timed-out IDLE read otherwise becomes a recoverable command error.
		_ = c.Close()
	}
	return n, err
}

func (c *budgetConn) Close() error {
	err := c.Conn.Close()
	c.close.Do(func() { c.budget.release(c.host) })
	return err
}

// Share demand across sessions. A slow upstream must not delay local reads or DONE.
type demandLimiter struct {
	mu        sync.Mutex
	syncAlias func(context.Context, int64) error
	now       func() time.Time
	next      map[int64]time.Time
	active    int
}

func (l *demandLimiter) currentTime() time.Time {
	if l != nil && l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *demandLimiter) wake(ctx context.Context, aliasID int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.currentTime()
	fn := l.syncAlias
	if fn == nil || aliasID < 1 || ctx.Err() != nil || l.active >= 32 {
		return
	}
	if next, exists := l.next[aliasID]; exists && (next.IsZero() || now.Before(next)) {
		return
	}
	if l.next == nil {
		l.next = make(map[int64]time.Time)
	}
	if len(l.next) >= 4096 {
		for id, next := range l.next {
			if !next.IsZero() && !now.Before(next) {
				delete(l.next, id)
			}
		}
		if len(l.next) >= 4096 {
			return
		}
	}
	l.next[aliasID] = time.Time{}
	l.active++
	go func() {
		work, cancel := context.WithTimeout(ctx, demandInterval)
		defer cancel()
		_ = fn(work, aliasID)
		l.mu.Lock()
		l.active--
		l.next[aliasID] = l.currentTime().Add(demandInterval)
		l.mu.Unlock()
	}()
}
