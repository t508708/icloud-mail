package publicimap

import (
	"context"
	"crypto/sha256"
	"errors"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	handshakeTimeout   = 10 * time.Second
	commandTimeout     = 30 * time.Second
	idleTimeout        = 30 * time.Minute
	demandInterval     = 20 * time.Second
	maxMailboxMessages = 10000
	maxSearchDepth     = 32
	maxSearchBytes     = 256 << 20
	maxHeaderBytes     = 256 << 10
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

func authKeys(host, address string) [2]string {
	digest := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(address))))
	return [2]string{"ip:" + host, "mail:" + string(digest[:])}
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
			// Keep the other half of this attempt and prefer retaining active penalties.
			var oldest, blocked string
			for k, e := range l.entries {
				if !now.Before(e.resetAt) {
					delete(l.entries, k)
					continue
				}
				if k == keys[0] || k == keys[1] {
					continue
				}
				candidate := &oldest
				if e.failures >= authFailureLimit {
					candidate = &blocked
				}
				if *candidate == "" || e.createdAt.Before(l.entries[*candidate].createdAt) {
					*candidate = k
				}
			}
			if len(l.entries) >= l.capacity {
				if oldest == "" {
					oldest = blocked
				}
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
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active >= b.maximum || b.ips[host] >= b.perIP {
		return false
	}
	b.active++
	b.ips[host]++
	return true
}

func (b *connectionBudget) release(host string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active--
	b.ips[host]--
	if b.ips[host] == 0 {
		delete(b.ips, host)
	}
}

type budgetListener struct {
	net.Listener
	budget *connectionBudget
}

func (l *budgetListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		host, _, err := net.SplitHostPort(conn.RemoteAddr().String())
		if err != nil {
			host = conn.RemoteAddr().String()
		}
		if !l.budget.acquire(host) {
			_ = conn.Close()
			continue
		}
		c := &budgetConn{Conn: conn, budget: l.budget, host: host}
		if err := c.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
			_ = c.Close()
			return nil, err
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
	next      map[int64]time.Time
	active    int
}

func (l *demandLimiter) wake(ctx context.Context, aliasID int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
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
		l.next[aliasID] = now.Add(demandInterval)
		l.mu.Unlock()
	}()
}
