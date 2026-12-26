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
			if err := session.renewIdle(ctx, guardAccountID, settings); err != nil {
				return err
			}
		}
	}
}

const (
	idleKeepaliveReadHorizon = 29 * time.Minute
	activeIdleRenewInterval  = 24 * time.Second
)

var idleGuardCheckInterval = 10 * time.Second

type idleDeadlineConn struct {
	net.Conn
	mu     sync.Mutex
	idling bool
}

func (c *idleDeadlineConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.idling && !t.IsZero() {
		// go-imap/v2 beta.8 sets a 30s respReadTimeout at the top of readResponse()
		// before blocking for unilateral IDLE pushes. Stretch short read deadlines
		// while idling to 29m (above go-imap's 28m IDLE restart cycle).
		if until := time.Until(t); until > 0 && until <= time.Minute {
			return c.Conn.SetReadDeadline(time.Now().Add(idleKeepaliveReadHorizon))
		}
	}
	return c.Conn.SetReadDeadline(t)
}

func (c *idleDeadlineConn) enableIdle() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.idling = true
	return c.Conn.SetReadDeadline(time.Now().Add(idleKeepaliveReadHorizon))
}

func (c *idleDeadlineConn) disableIdle() {
	c.mu.Lock()
	c.idling = false
	c.mu.Unlock()
}
