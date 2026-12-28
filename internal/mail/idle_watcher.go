package mail

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	imapv2 "github.com/emersion/go-imap/v2"
	"icloud-api/internal/domain"
)

// ErrIdleUnsupported indicates that the server cannot maintain an IDLE watch.
var ErrIdleUnsupported = errors.New("imap IDLE is unsupported")

type activeMailboxWatchKey struct{}

// WithActiveMailboxWatch marks an on-demand ActiveReceiver watch so short IDLE
// renewals keep middleboxes/SLBs alive only while an account is actively awake.
func WithActiveMailboxWatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, activeMailboxWatchKey{}, true)
}

func isActiveMailboxWatch(ctx context.Context) bool {
	active, _ := ctx.Value(activeMailboxWatchKey{}).(bool)
	return active
}

// WatchMailbox subscribes to the same authenticated session used by fetches.
// Reconnect backoff belongs to the caller; FETCH leases suspend and resume IDLE.
func (f *Fetcher) WatchMailbox(ctx context.Context, account domain.Account, password string, notify func()) error {
	settings := f.settings()
	var err error
	account, settings, err = f.resolveIMAPSettings(ctx, account, password, settings)
	if err != nil {
		return err
	}
	return f.watchMailboxResolved(ctx, account, password, settings, notify)
}

func (f *Fetcher) watchMailboxResolved(ctx context.Context, account domain.Account, password string, settings fetchSettings, notify func()) (retErr error) {
	if settings.nativeAuth != nil {
		defer func() { retErr = redactNativeError(retErr, settings.nativeSensitive.list()...) }()
	}
	defer func() {
		if ctx.Err() != nil {
			retErr = ctx.Err()
		}
	}()
	host, address, username, err := accountEndpoint(account)
	if err != nil {
		return err
	}
	// Ensure cold IDLE dials share the Fetcher's egress pacer with a redacted
	// egress key derived from the resolved proxy/direct route inside acquireArchiveLease.
	if settings.egressPacer == nil && f != nil {
		settings.egressPacer = f.currentEgressPacer()
	}
	settings.forIdleWatch = true
	lease, err := acquireArchiveLease(ctx, account.ID, address, host, username, password, settings)
	if err != nil {
		return err
	}
	client, session, release := lease.client, lease.session, lease.release
	setupCtx, setupCancel := context.WithTimeout(ctx, settings.timeout)
	setupDone := make(chan struct{})
	stopSetup := context.AfterFunc(setupCtx, func() { _ = client.Close(); close(setupDone) })
	defer setupCancel()
	setupFinished := false
	finishSetup := func() {
		if !setupFinished {
			if !stopSetup() {
				<-setupDone
			}
			setupFinished = true
		}
	}
	defer finishSetup()
	session.mu.Lock()
	if session.watching {
		session.mu.Unlock()
		finishSetup()
		setupCancel()
		release(true)
		return ErrConnectionPoolBusy
	}
	session.mu.Unlock()
	if _, err := client.Select("INBOX", &imapv2.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		release(false)
		return fmt.Errorf("select INBOX: %w", err)
	}
	if !client.Caps().Has(imapv2.CapIdle) && !client.Caps().Has(imapv2.CapIMAP4rev2) {
		finishSetup()
		setupCancel()
		release(true)
		return ErrIdleUnsupported
	}
	finishSetup()
	if setupCtx.Err() != nil {
		release(false)
		return setupCtx.Err()
	}
	setupCancel()
	session.mu.Lock()
	session.watching = true
	session.mu.Unlock()
	defer session.detachWatcher(settings.timeout)
	release(true)
	// Cover mail arriving during SELECT or the transition into IDLE.
	select {
	case session.events <- struct{}{}:
	default:
	}
	guardAccountID := resolveGuardAccountID(ctx, account.ID, settings)
	var renew <-chan time.Time
	if isActiveMailboxWatch(ctx) {
		tick := time.NewTicker(activeIdleRenewInterval)
		defer tick.Stop()
		renew = tick.C
	}
	var guardCheck <-chan time.Time
	if !isActiveMailboxWatch(ctx) && settings.egressGuard != nil && idleGuardCheckInterval > 0 {
		tick := time.NewTicker(idleGuardCheckInterval)
		defer tick.Stop()
		guardCheck = tick.C
	}
	var resumeTimer *time.Timer
	var resumeCh <-chan time.Time
	defer func() {
		if resumeTimer != nil {
			resumeTimer.Stop()
		}
	}()
	scheduleResume := func() {
		if resumeTimer != nil {
			resumeTimer.Stop()
		}
		resumeTimer = time.NewTimer(idlePreemptResumeDelay)
		resumeCh = resumeTimer.C
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-session.ctx.Done():
			return context.Canceled
		case <-client.Closed():
			return errors.New("IMAP notification session disconnected")
		case <-session.events:
			if notify != nil && ctx.Err() == nil {
				notify()
			}
		case <-session.preemptIdle:
			preempted, err := session.preemptIdleNow(ctx, settings.timeout)
			if err != nil {
				return err
			}
			if preempted {
				scheduleResume()
			}
		case <-resumeCh:
			resumeCh = nil
			needRetry, err := session.resumeIdleIfUnclaimed(ctx, guardAccountID, settings)
			if err != nil {
				return err
			}
			if needRetry {
				scheduleResume()
			}
		case <-guardCheck:
			if settings.egressGuard != nil {
				if err := settings.egressGuard(ctx, guardAccountID); err != nil {
					session.close()
					return err
				}
			}
		case <-renew:
			if settings.egressGuard != nil {
				if err := settings.egressGuard(ctx, guardAccountID); err != nil {
					session.close()
					return err
				}
			}
			preempted, err := session.renewIdleWithPreempt(ctx, guardAccountID, settings)
			if err != nil {
				return err
			}
			if preempted {
				scheduleResume()
			}
		}
	}
}

// preemptIdleNow sends DONE and immediately releases session.slot when a demand
// fetch requests preemption while this watcher holds an idle session.
func (s *activeConnection) preemptIdleNow(ctx context.Context, timeout time.Duration) (bool, error) {
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	default:
		// Another caller already holds session.slot and manages IDLE transitions.
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	watching := s.watching
	idling := s.idle != nil
	client := s.client
	s.mu.Unlock()
	if !watching || client == nil {
		return false, nil
	}
	if !idling {
		return true, nil
	}
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan struct{})
	stop := context.AfterFunc(commandCtx, func() { _ = client.Close(); close(done) })
	err := s.stopIdleWithin(timeout)
	if !stop() {
		<-done
		err = commandCtx.Err()
	}
	if err != nil {
		_ = client.Close()
		s.forgetClient(client)
		return false, err
	}
	return true, nil
}

// resumeIdleIfUnclaimed restores IDLE if a preempting demand fetch was canceled
// before acquiring session.slot and left the watcher out of IDLE.
func (s *activeConnection) resumeIdleIfUnclaimed(ctx context.Context, guardAccountID int64, settings fetchSettings) (bool, error) {
	if settings.egressGuard != nil {
		if err := settings.egressGuard(ctx, guardAccountID); err != nil {
			s.close()
			return false, err
		}
	}
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	default:
		// A demand fetch owns the slot and will re-enter IDLE on release.
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.hasPreemptIdle() {
		return true, nil
	}
	s.mu.Lock()
	watching := s.watching
	idling := s.idle != nil
	client := s.client
	s.mu.Unlock()
	if !watching || idling || client == nil {
		return false, nil
	}
	if err := s.startIdle(client, settings.timeout); err != nil {
		_ = client.Close()
		s.forgetClient(client)
		return false, err
	}
	return false, nil
}

// renewIdleWithPreempt renews IDLE under RFC 2177 cadence while immediately
// yielding session.slot without restarting IDLE if a demand fetch is waiting.
func (s *activeConnection) renewIdleWithPreempt(ctx context.Context, guardAccountID int64, settings fetchSettings) (bool, error) {
	if settings.egressGuard != nil {
		if err := settings.egressGuard(ctx, guardAccountID); err != nil {
			s.close()
			return false, err
		}
	}
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	default:
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	watching := s.watching
	client := s.client
	s.mu.Unlock()
	if !watching || client == nil {
		return false, nil
	}
	commandCtx, cancel := context.WithTimeout(ctx, settings.timeout)
	defer cancel()
	done := make(chan struct{})
	stop := context.AfterFunc(commandCtx, func() { _ = client.Close(); close(done) })
	err := s.stopIdleWithin(settings.timeout)
	preempted := false
	if err == nil {
		if s.hasPreemptIdle() {
			preempted = true
		} else {
			err = s.startIdle(client, settings.timeout)
		}
	}
	if !stop() {
		<-done
		err = commandCtx.Err()
	}
	if err != nil {
		_ = client.Close()
		s.forgetClient(client)
		return false, err
	}
	if !preempted && settings.pool != nil {
		settings.pool.hit()
	}
	return preempted, nil
}

const (
	idleKeepaliveReadHorizon = 29 * time.Minute
)

var (
	activeIdleRenewInterval = 2 * time.Minute
	idleGuardCheckInterval  = 10 * time.Second
	idlePreemptResumeDelay  = time.Second
)

type idleDeadlineConn struct {
	net.Conn
	mu            sync.Mutex
	idling        bool
	activeTimeout time.Duration
}

func (c *idleDeadlineConn) setActiveTimeout(d time.Duration) {
	if c == nil {
		return
	}
	if d < 0 {
		d = 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.activeTimeout = d
	if !c.idling {
		if d > 0 {
			_ = c.Conn.SetDeadline(time.Now().Add(d))
		} else {
			_ = c.Conn.SetDeadline(time.Time{})
		}
	}
}

func (c *idleDeadlineConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	if !c.idling && c.activeTimeout > 0 {
		_ = c.Conn.SetReadDeadline(time.Now().Add(c.activeTimeout))
	}
	c.mu.Unlock()
	return c.Conn.Read(p)
}

func (c *idleDeadlineConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	if !c.idling && c.activeTimeout > 0 {
		_ = c.Conn.SetWriteDeadline(time.Now().Add(c.activeTimeout))
	}
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *idleDeadlineConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.idling {
		// go-imap/v2 sets a short 30s respReadTimeout at the top of readResponse()
		// and clears read deadlines on exit. Keep the 29m keepalive horizon intact
		// throughout IDLE so neither short deadlines nor zero resets drop the guard.
		if t.IsZero() {
			return c.Conn.SetReadDeadline(time.Now().Add(idleKeepaliveReadHorizon))
		}
		if until := time.Until(t); until > 0 && until <= time.Minute {
			return c.Conn.SetReadDeadline(time.Now().Add(idleKeepaliveReadHorizon))
		}
	}
	if !c.idling && c.activeTimeout > 0 {
		if t.IsZero() || time.Until(t) > c.activeTimeout {
			return c.Conn.SetReadDeadline(time.Now().Add(c.activeTimeout))
		}
	}
	return c.Conn.SetReadDeadline(t)
}

func (c *idleDeadlineConn) enableIdle() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.idling = true
	c.activeTimeout = 0
	_ = c.Conn.SetWriteDeadline(time.Time{})
	return c.Conn.SetReadDeadline(time.Now().Add(idleKeepaliveReadHorizon))
}

func (c *idleDeadlineConn) disableIdle() {
	c.mu.Lock()
	c.idling = false
	c.mu.Unlock()
}
