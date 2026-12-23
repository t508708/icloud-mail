package mail

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	imapv2 "github.com/emersion/go-imap/v2"
	imapclientv2 "github.com/emersion/go-imap/v2/imapclient"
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
	var renew <-chan time.Time
	if isActiveMailboxWatch(ctx) {
		tick := time.NewTicker(activeIdleRenewInterval)
		defer tick.Stop()
		renew = tick.C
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
		case <-renew:
			if err := session.renewIdle(ctx, settings); err != nil {
				return err
			}
		}
	}
}

type mailboxAuthenticationError struct{ error }

func (e *mailboxAuthenticationError) Unwrap() error { return e.error }

// Notifications are coalesced away from the decoder and delivered serially.
// The callback must return promptly; mailbox reads belong to another worker.
func watchIMAPConnection(ctx context.Context, conn net.Conn, username, password string, timeout time.Duration, notify func()) (resultErr error) {
	var renewInterval time.Duration
	if isActiveMailboxWatch(ctx) {
		renewInterval = activeIdleRenewInterval
	}
	return watchIMAPConnectionAuthenticated(ctx, conn, timeout, renewInterval, notify, func(client *imapclientv2.Client) error {
		return client.Login(username, password).Wait()
	})
}

const (
	idleKeepaliveReadHorizon = 29 * time.Minute
	activeIdleRenewInterval  = 24 * time.Second
)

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

func watchIMAPConnectionAuthenticated(ctx context.Context, conn net.Conn, timeout, renewInterval time.Duration, notify func(), authenticate func(*imapclientv2.Client) error) (resultErr error) {
	wrappedConn := &idleDeadlineConn{Conn: conn}
	watchCtx, cancelWatch := context.WithCancel(ctx)
	stopCancellation := context.AfterFunc(watchCtx, func() { _ = wrappedConn.Close() })
	setupCtx, cancelSetup := context.WithTimeout(watchCtx, timeout)
	stopSetupTimeout := context.AfterFunc(setupCtx, func() { _ = wrappedConn.Close() })
	events := make(chan struct{}, 1)
	enqueue := func() {
		select {
		case events <- struct{}{}:
		default:
		}
	}
	client := imapclientv2.New(wrappedConn, &imapclientv2.Options{UnilateralDataHandler: &imapclientv2.UnilateralDataHandler{
		Mailbox: func(data *imapclientv2.UnilateralDataMailbox) {
			if data != nil && data.NumMessages != nil {
				enqueue()
			}
		},
	}})
	var delivery sync.WaitGroup
	setupFinished := false
	defer func() {
		if ctx.Err() != nil {
			resultErr = ctx.Err()
		} else if !setupFinished && setupCtx.Err() != nil && !errors.Is(resultErr, domain.ErrNativeMailUnavailable) {
			resultErr = setupCtx.Err()
		}
		stopSetupTimeout()
		cancelSetup()
		stopCancellation()
		cancelWatch()
		_ = client.Close()
		delivery.Wait()
	}()
	// A context timer bounds all setup commands; the client resets socket read
	// deadlines internally, so setting a deadline on the connection is not enough.
	if err := authenticate(client); err != nil {
		return &mailboxAuthenticationError{fmt.Errorf("login IMAP account: %w", err)}
	}
	if _, err := client.Select("INBOX", &imapv2.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		return fmt.Errorf("select INBOX: %w", err)
	}
	if !client.Caps().Has(imapv2.CapIdle) && !client.Caps().Has(imapv2.CapIMAP4rev2) {
		return ErrIdleUnsupported
	}
	idle, err := client.Idle()
	if err != nil {
		return fmt.Errorf("start IMAP IDLE: %w", err)
	}
	if !stopSetupTimeout() || setupCtx.Err() != nil {
		_ = client.Close()
		_ = idle.Close()
		return context.DeadlineExceeded
	}
	setupFinished = true
	cancelSetup()
	_ = wrappedConn.enableIdle()
	enqueue() // Catch up once after startup/reconnect, including the SELECT gap.
	delivery.Add(1)
	go func() {
		defer delivery.Done()
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-events:
				if notify != nil && watchCtx.Err() == nil {
					notify()
				}
			}
		}
	}()
	for {
		idleWait := make(chan error, 1)
		go func(current *imapclientv2.IdleCommand) {
			idleWait <- current.Wait()
		}(idle)

		var renewCh <-chan time.Time
		var renewTimer *time.Timer
		if renewInterval > 0 {
			renewTimer = time.NewTimer(renewInterval)
			renewCh = renewTimer.C
		}
		stopRenewTimer := func() {
			if renewTimer != nil {
				renewTimer.Stop()
			}
		}

		select {
		case err = <-idleWait:
			stopRenewTimer()
			if err != nil {
				return fmt.Errorf("IMAP IDLE: %w", err)
			}
			return nil
		case <-watchCtx.Done():
			stopRenewTimer()
			_ = idle.Close()
			<-idleWait
			return watchCtx.Err()
		case <-renewCh:
			// Renew IDLE (DONE + IDLE) before 30s middlebox/SLB idle-TCP eviction
			// while ActiveReceiver is awake, reusing the authenticated TLS socket.
			wrappedConn.disableIdle()
			renewCtx, cancelRenew := context.WithTimeout(watchCtx, timeout)
			closedByRenew := make(chan struct{})
			stopRenew := context.AfterFunc(renewCtx, func() {
				_ = wrappedConn.Close()
				close(closedByRenew)
			})
			closeErr := idle.Close()
			waitErr := <-idleWait
			if closeErr == nil && waitErr == nil {
				idle, err = client.Idle()
			} else if closeErr != nil {
				err = closeErr
			} else {
				err = waitErr
			}
			timedOut := !stopRenew()
			cancelRenew()
			if timedOut {
				<-closedByRenew
				if watchCtx.Err() != nil {
					return watchCtx.Err()
				}
				return context.DeadlineExceeded
			}
			if err != nil {
				return fmt.Errorf("renew IMAP IDLE: %w", err)
			}
			_ = wrappedConn.enableIdle()
		}
	}
}
