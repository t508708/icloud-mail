package mail

import (
	"container/list"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	imapclient "github.com/emersion/go-imap/v2/imapclient"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

const (
	nativeIMAPFastWindow = 5 * time.Second
	cnICloudIMAPHost     = "imap.mail.icloud.com.cn"
)

var errStaleIdleSession = errors.New("stale idle archive session")

func nativeIMAPHostRegion(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	switch {
	case strings.HasSuffix(host, ".icloud.com.cn"):
		return "cn"
	case strings.HasSuffix(host, ".icloud.com"), strings.HasSuffix(host, ".mail.me.com"):
		return "global"
	default:
		return ""
	}
}

// NativeIMAPHostForRegion keeps the discovered host when it matches the
// authoritative partition and uses the partition default when it conflicts.
func NativeIMAPHostForRegion(host, region string) string {
	hostRegion := nativeIMAPHostRegion(host)
	if region = domain.NormalizeAuthoritativeRegion(region); region != "" &&
		(strings.TrimSpace(host) == "" || hostRegion != "" && hostRegion != region) {
		if region == "cn" {
			return cnICloudIMAPHost
		}
		return domain.DefaultIMAPHost
	}
	return host
}

// cnFallbackIMAPEndpoint is intentionally disabled: global and CN iCloud
// partitions must never automatically replay credentials across partitions.
func cnFallbackIMAPEndpoint(_, _ string, _ bool) (string, string, bool) {
	return "", "", false
}

type activeConnectionKey struct{}

type nativeRouteKey struct{}
type nativeRoute struct {
	ownerID, receiverID int64
	region              string
}

// WithNativeRoute keeps the credential owner separate from the shared socket.
func WithNativeRoute(ctx context.Context, ownerID, receiverID int64, region string) context.Context {
	return context.WithValue(ctx, nativeRouteKey{}, nativeRoute{ownerID, receiverID, region})
}

// One account owns one authenticated connection. A single slot coordinates
// command batches with IDLE; pool capacity and idle expiry bound its lifetime.
type activeConnection struct {
	ctx         context.Context
	cancel      context.CancelFunc
	accountID   int64
	pinned      atomic.Int32
	slot        chan struct{}
	preemptIdle chan struct{}
	mu          sync.Mutex
	client      *imapclient.Client
	identity    [32]byte
	tlsCache    *netproxy.AppleUTLSSessionCache
	closed      bool
	conn        *idleDeadlineConn
	idle        *imapclient.IdleCommand
	idleTimeout time.Duration
	events      chan struct{}
	watching    bool
	listening   bool
	lastUsed    time.Time
	lruElem     *list.Element // guarded by connectionPool.mu
}

func (s *activeConnection) notifyPreemptIdle() {
	if s == nil || s.preemptIdle == nil {
		return
	}
	select {
	case s.preemptIdle <- struct{}{}:
	default:
	}
}

func (s *activeConnection) hasPreemptIdle() bool {
	if s == nil || s.preemptIdle == nil {
		return false
	}
	return len(s.preemptIdle) > 0
}

func (s *activeConnection) drainPreemptIdle() {
	if s == nil || s.preemptIdle == nil {
		return
	}
	for {
		select {
		case <-s.preemptIdle:
		default:
			return
		}
	}
}

func (f *Fetcher) OpenActiveAccount(ctx context.Context, accountID int64) (context.Context, func()) {
	lifetime, cancel := context.WithCancel(ctx)
	// The worker owns an account lifetime, not a particular socket generation.
	evict := sync.OnceFunc(func() { f.EvictAccountConnection(accountID) })
	stop := context.AfterFunc(lifetime, evict)
	return context.WithValue(lifetime, activeConnectionKey{}, accountID), func() {
		cancel()
		stop()
		evict()
	}
}

func (s *activeConnection) close() {
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Lock()
	s.closed = true
	s.listening = false
	client := s.client
	s.client = nil
	s.tlsCache = nil
	s.mu.Unlock()
	if client != nil {
		_ = client.Close()
	}
}

func (s *activeConnection) publishClient(client *imapclient.Client) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		return false
	}
	s.client = client
	return true
}

func (s *activeConnection) forgetClient(client *imapclient.Client) {
	s.mu.Lock()
	if s.client == client {
		s.client, s.conn = nil, nil
	}
	s.mu.Unlock()
}

func (s *activeConnection) setActiveTimeout(client *imapclient.Client, d time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var conn *idleDeadlineConn
	if client == nil || s.client == client {
		conn = s.conn
	}
	s.mu.Unlock()
	conn.setActiveTimeout(d)
}

// Join cancellation before handing the socket back or switching endpoints.
func watchArchiveClient(ctx context.Context, client *imapclient.Client) func() bool {
	cancelled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = client.Close(); close(cancelled) })
	return sync.OnceValue(func() bool {
		if stop() {
			return true
		}
		<-cancelled
		return false
	})
}

type archiveIMAPDial func(context.Context, string, string, fetchSettings) (*imapclient.Client, error)

var archiveIMAPDialer archiveIMAPDial = dialArchiveIMAP

// release(false) discards a failed or cancelled connection. SELECT is still
// repeated on every batch to refresh UIDVALIDITY/UIDNEXT and the mailbox view.
func leaseArchiveConnection(ctx context.Context, accountID int64, address, host, username, password string, settings fetchSettings) (*imapclient.Client, bool, func(bool), error) {
	return leaseArchiveConnectionWithDial(ctx, accountID, address, host, username, password, settings, archiveIMAPDialer)
}

func leaseArchiveConnectionWithDial(ctx context.Context, accountID int64, address, host, username, password string, settings fetchSettings, dial archiveIMAPDial) (*imapclient.Client, bool, func(bool), error) {
	session := settings.connection
	if session != nil && session.accountID != accountID {
		return nil, false, nil, errors.New("active IMAP connection account mismatch")
	}
	unlock := func() {}
	var client *imapclient.Client
	proxyIdentity := ""
	if proxy := settings.effectiveProxy(host); proxy != nil {
		proxyIdentity = proxy.Endpoint + "\x00" + proxy.Upstream
	}
	identity := sha256.Sum256([]byte(fmt.Sprintf("%q", []string{address, host, username, password, proxyIdentity})))
	if settings.nativeAuth != nil {
		auth := settings.nativeAuth
		identity = sha256.Sum256([]byte(fmt.Sprintf("%q:%d:%d", []string{address, host, username, auth.DSID, auth.MMEAuthToken, auth.MailToken, auth.AppleLoginID, auth.SessionIdentity, proxyIdentity}, auth.AccountID, auth.ProxyRevision)))
	}
	if session != nil {
		select {
		case session.slot <- struct{}{}:
		default:
			if !settings.forIdleWatch {
				session.notifyPreemptIdle()
			}
			select {
			case session.slot <- struct{}{}:
			case <-ctx.Done():
				return nil, false, nil, ctx.Err()
			case <-session.ctx.Done():
				return nil, false, nil, session.ctx.Err()
			}
		}
		if !settings.forIdleWatch {
			session.drainPreemptIdle()
		}
		unlock = func() { <-session.slot }
		session.mu.Lock()
		if session.closed || ctx.Err() != nil || session.ctx.Err() != nil {
			session.mu.Unlock()
			unlock()
			return nil, false, nil, context.Canceled
		}
		client = session.client
		var discarded *imapclient.Client
		if client != nil {
			select {
			case <-client.Closed():
				discarded = client
				session.client = nil
				client = nil
			default:
			}
		}
		if session.identity != identity {
			session.client = nil
			session.tlsCache = nil
			if client != nil {
				discarded = client
				client = nil
			}
		}
		if client == nil {
			if session.tlsCache == nil {
				session.tlsCache = netproxy.NewAppleUTLSSessionCache(4)
			}
			settings.tlsSessionCache = session.tlsCache
		}
		session.mu.Unlock()
		if discarded != nil {
			_ = discarded.Close()
			_ = session.stopIdle()
		}
	}
	// Pace cold connections strictly AFTER confirming client == nil and strictly
	// BEFORE onSlotAcquired() starts the setupBudget countdown, so pacer queueing
	// never burns setupBudget and hot connection reuse pays zero pacing cost.
	var pacedEgressKey string
	if client == nil && settings.egressPacer != nil {
		egressKey, isProxy := resolveIMAPEgressKey(host, settings)
		pacedEgressKey = egressKey
		waitCtx := ctx
		var cancelWait context.CancelFunc
		var stopWaitOwner func() bool
		if session != nil && session.ctx != nil {
			waitCtx, cancelWait = context.WithCancel(ctx)
			stopWaitOwner = context.AfterFunc(session.ctx, cancelWait)
		}
		waitErr := settings.egressPacer.Wait(waitCtx, egressKey, isProxy)
		if stopWaitOwner != nil {
			if !stopWaitOwner() && ctx.Err() == nil && session.ctx.Err() != nil {
				waitErr = session.ctx.Err()
			}
			cancelWait()
		}
		if waitErr != nil {
			unlock()
			return nil, false, nil, waitErr
		}
	}
	if settings.onSlotAcquired != nil {
		settings.onSlotAcquired()
	}
	reused := client != nil
	var attestedNativeAuth NativeIMAPAuth
	if client == nil {
		if settings.nativeAuth != nil {
			var err error
			attestedNativeAuth, err = attestNativeIMAPAuth(ctx, settings.timeout, *settings.nativeAuth, settings.nativeSensitive)
			if err != nil {
				unlock()
				return nil, false, nil, err
			}
		}
		started := time.Now()
		defer func() { settings.pool.observeStage(true, time.Since(started)) }()
		var err error
		client, err = dial(ctx, address, host, settings)
		if err != nil {
			if settings.egressPacer != nil && pacedEgressKey != "" && isUpstreamThrottleError(err) {
				settings.egressPacer.ObserveThrottle(pacedEgressKey, 0)
			}
			unlock()
			return nil, false, nil, fmt.Errorf("connect IMAP %s: %w", address, err)
		}
	}
	stop := watchArchiveClient(ctx, client)
	release := func(healthy bool) {
		if !stop() {
			healthy = false
		}
		if session != nil {
			session.mu.Lock()
			watching := session.watching
			session.mu.Unlock()
			if healthy && watching && !session.hasPreemptIdle() {
				healthy = session.startIdle(client, settings.timeout) == nil
			}
			session.mu.Lock()
			healthy = healthy && !session.closed && session.ctx.Err() == nil && ctx.Err() == nil
			if healthy {
				session.client, session.identity = client, identity
				session.lastUsed = time.Now()
			} else if session.client == client {
				session.client, session.conn = nil, nil
			}
			session.mu.Unlock()
		}
		if !healthy || session == nil {
			_ = client.Close()
		}
		unlock()
	}
	if session != nil {
		// Publish before authentication so owner cancellation can close setup too.
		if !session.publishClient(client) {
			release(false)
			return nil, false, nil, context.Canceled
		}
		if err := session.stopIdleWithin(settings.timeout); err != nil {
			if !reused || ctx.Err() != nil || session.ctx.Err() != nil {
				release(false)
				return nil, false, nil, fmt.Errorf("stop IMAP IDLE: %w", err)
			}
			stoppedCleanly := stop()
			session.forgetClient(client)
			release(false)
			if !stoppedCleanly || ctx.Err() != nil || session.ctx.Err() != nil {
				return nil, false, nil, fmt.Errorf("stop IMAP IDLE: %w", err)
			}
			return nil, false, nil, fmt.Errorf("%w: %w", errStaleIdleSession, err)
		}
	}
	if !reused {
		domain.ReportMailboxSyncProgress(ctx, domain.MailboxSyncPhaseAuthenticating, 10)
		var err error
		if settings.nativeAuth != nil {
			authCreds := attestedNativeAuth
			prepared, prepErr := prepareNativeIMAPAuth(ctx, client, settings.timeout, authCreds, settings.nativeSensitive)
			if prepErr != nil {
				err = prepErr
			} else {
				fastWindow := min(settings.timeout, nativeIMAPFastWindow)
				if fastWindow <= 0 {
					fastWindow = nativeIMAPFastWindow
				}
				authDone := make(chan error, 1)
				go func() {
					authDone <- authenticatePreparedNativeIMAP(client, prepared)
				}()
				timer := time.NewTimer(fastWindow)
				select {
				case err = <-authDone:
					timer.Stop()
				case <-ctx.Done():
					timer.Stop()
					release(false)
					<-authDone
					return nil, false, nil, ctx.Err()
				case <-timer.C:
					// Hand off this already-connected ATOKEN attempt to a bounded background observer
					// (e.g., CN iCloud IMAP tarpits rejected ATOKEN for ~34s before replying NO).
					// Foreground falls back promptly in memory; persistent DB denial is ONLY written
					// when Apple returns an explicit authentication rejection or unsupported mechanism.
					if !stop() {
						release(false)
						<-authDone
						return nil, false, nil, ctx.Err()
					}
					if session != nil {
						session.forgetClient(client)
					}
					unlock()
					denyFn := settings.nativeDeny
					hasAlternateToken := authCreds.selectedToken == "" && authCreds.MailToken != "" && authCreds.MMEAuthToken != "" && authCreds.MailToken != authCreds.MMEAuthToken
					if hasAlternateToken {
						denyFn = nil
					}
					if !settings.nativeObservers.start(func(lifetime context.Context) {
						observeNativeIMAP(lifetime, client, authDone, denyFn)
					}) {
						_ = client.Close()
						<-authDone
					}
					return nil, false, nil, fmt.Errorf("%w: native IMAP authentication exceeded %s fast window", domain.ErrNativeMailUnavailable, fastWindow)
				}
			}
		} else {
			err = client.Login(username, password).Wait()
		}
		if err != nil {
			if settings.egressPacer != nil && pacedEgressKey != "" && isUpstreamThrottleError(err) {
				settings.egressPacer.ObserveThrottle(pacedEgressKey, 0)
			}
			release(false)
			if ctx.Err() != nil {
				return nil, false, nil, ctx.Err()
			}
			if settings.nativeAuth != nil && nativeAuthenticationFailed(err) {
				next, retry, refreshErr := nextNativeIMAPAuth(ctx, settings)
				if refreshErr != nil {
					return nil, false, nil, refreshErr
				}
				if retry {
					account := nativeAuthAccount(domain.Account{}, *next.nativeAuth)
					nextHost, nextAddress, nextUsername, endpointErr := accountEndpoint(account)
					if endpointErr != nil {
						return nil, false, nil, endpointErr
					}
					// Never replay credentials across global <-> CN partition boundaries.
					origRegion := nativeIMAPHostRegion(host)
					nextRegion := nativeIMAPHostRegion(nextHost)
					if origRegion != "" && nextRegion != "" && origRegion != nextRegion {
						nextHost, nextAddress = host, address
					}
					return leaseArchiveConnectionWithDial(ctx, accountID, nextAddress, nextHost, nextUsername, "", next, dial)
				}
			}
			err = finishNativeIMAPDenial(ctx, settings, err)
			return nil, false, nil, fmt.Errorf("login IMAP account: %w", err)
		}
	}
	if !reused && settings.egressPacer != nil && pacedEgressKey != "" {
		settings.egressPacer.ObserveSuccess(pacedEgressKey)
	}
	if reused && settings.pool != nil {
		settings.pool.hit()
	}
	return client, reused, release, nil
}
