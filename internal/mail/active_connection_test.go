package mail

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	"icloud-api/internal/domain"
)

func TestNativeIMAPHostForRegion(t *testing.T) {
	for _, tc := range []struct{ host, region, want string }{
		{"", "cn", cnICloudIMAPHost},
		{"imap.mail.me.com", "cn", cnICloudIMAPHost},
		{"p12-imap.mail.icloud.com", "cn", cnICloudIMAPHost},
		{"p12-imap.mail.icloud.com.cn", "cn", "p12-imap.mail.icloud.com.cn"},
		{"p12-imap.mail.icloud.com.cn", "global", "imap.mail.me.com"},
		{"p12-imap.mail.icloud.com", "global", "p12-imap.mail.icloud.com"},
		{"p12-imap.mail.icloud.com.cn", "", "p12-imap.mail.icloud.com.cn"},
		{"mail.example.test", "cn", "mail.example.test"},
	} {
		if got := NativeIMAPHostForRegion(tc.host, tc.region); got != tc.want {
			t.Errorf("NativeIMAPHostForRegion(%q, %q) = %q, want %q", tc.host, tc.region, got, tc.want)
		}
	}
}

func TestArchiveNeverFallsBackAcrossRegionToCN(t *testing.T) {
	for _, native := range []bool{true, false} {
		t.Run(fmt.Sprintf("native=%t", native), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			session := &activeConnection{ctx: ctx, accountID: 1, slot: make(chan struct{}, 1)}
			defer session.close()
			settings := fetchSettings{timeout: 2 * time.Second, connection: session}
			host, command := "imap.mail.me.com", "LOGIN"
			refreshCalled := false
			if native {
				host, command = "p12-imap.mail.icloud.com", "AUTHENTICATE ATOKEN"
				settings.nativeAuth = &NativeIMAPAuth{
					AccountID: 1, DSID: "123", MailToken: "fixture-token",
					MachineID: "fixture-machine", OneTimePassword: "fixture-otp", ClientInfo: "fixture-client",
					LocalCache: true, Host: host, Port: 1993, Username: "fixture",
				}
				settings.nativeRefresh = func(context.Context) (NativeIMAPAuth, error) {
					refreshCalled = true
					return NativeIMAPAuth{
						AccountID: 1, DSID: "123", MailToken: "refreshed-token",
						MachineID: "fixture-machine", OneTimePassword: "fixture-otp-2", ClientInfo: "fixture-client",
						LocalCache: false, Host: host, Port: 1993, Username: "fixture",
					}, nil
				}
			}
			var hosts []string
			dial := func(_ context.Context, address, serverName string, _ fetchSettings) (*imapclient.Client, error) {
				hosts = append(hosts, serverName)
				if serverName == cnICloudIMAPHost {
					return nil, fmt.Errorf("global partition must never replay credentials to %s", cnICloudIMAPHost)
				}
				clientConn, server := net.Pipe()
				t.Cleanup(func() { _ = server.Close() })
				_ = server.SetDeadline(time.Now().Add(3 * time.Second))
				client := imapclient.New(clientConn, nil)
				attempt := len(hosts)
				go func() {
					const caps = "[CAPABILITY IMAP4rev1 SASL-IR AUTH=ATOKEN]"
					if _, err := fmt.Fprint(server, "* OK "+caps+" ready\r\n"); err != nil {
						return
					}
					line, err := bufio.NewReader(server).ReadString('\n')
					if err != nil {
						return
					}
					tag, body, ok := strings.Cut(line, " ")
					if !ok || !strings.HasPrefix(body, command+" ") {
						return
					}
					if native && attempt == 2 {
						_, _ = fmt.Fprintf(server, "%s OK %s accepted\r\n", tag, caps)
					} else {
						_, _ = fmt.Fprintf(server, "%s NO [AUTHENTICATIONFAILED] rejected\r\n", tag)
					}
				}()
				return client, nil
			}
			address := net.JoinHostPort(host, "1993")
			client, _, release, err := leaseArchiveConnectionWithDial(ctx, 1, address, host, "fixture", "fixture-password", settings, dial)
			if native {
				if err != nil {
					t.Fatalf("expected refreshed native auth on same partition to succeed, got %v", err)
				}
				if !refreshCalled {
					t.Fatalf("expected native auth failure to refresh token before failing")
				}
				release(true)
				if len(hosts) != 2 || hosts[0] != host || hosts[1] != host {
					t.Fatalf("expected same-partition retry on %s, got hosts=%v", host, hosts)
				}
				// Verify subsequent lease reuses the same-partition client.
				borrowed, reused, release2, err := leaseArchiveConnectionWithDial(ctx, 1, address, host, "fixture", "fixture-password", settings, dial)
				if err != nil {
					t.Fatalf("second lease failed: %v", err)
				}
				release2(false)
				if borrowed != client || !reused {
					t.Fatalf("expected reused client on second lease")
				}
			} else {
				if err == nil {
					release(false)
					t.Fatalf("expected password auth failure without CN fallback")
				}
				if len(hosts) != 1 || hosts[0] != host {
					t.Fatalf("expected single global attempt without CN replay, got hosts=%v", hosts)
				}
			}
		})
	}
}

type closeCountingConn struct {
	net.Conn
	closes atomic.Int32
}

func (c *closeCountingConn) Close() error {
	c.closes.Add(1)
	return c.Conn.Close()
}

func startStaleIdlePipeClient(t *testing.T) (*imapclient.Client, *idleDeadlineConn, *closeCountingConn) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { _ = serverConn.Close() })
	_ = serverConn.SetDeadline(time.Now().Add(4 * time.Second))

	idleReady := make(chan struct{})
	go func() {
		defer serverConn.Close()
		if _, err := fmt.Fprint(serverConn, "* PREAUTH [CAPABILITY IMAP4rev1 IDLE] ready\r\n"); err != nil {
			return
		}
		r := bufio.NewReader(serverConn)
		line, err := r.ReadString('\n')
		if err != nil || !strings.HasSuffix(line, " IDLE\r\n") {
			return
		}
		if _, err := fmt.Fprint(serverConn, "+ idling\r\n"); err != nil {
			return
		}
		close(idleReady)
		// Wait for DONE, then emit a truncated response line and drop the socket
		// so idle.Wait() fails with io.ErrUnexpectedEOF.
		_, _ = r.ReadString('\n')
		_, _ = fmt.Fprint(serverConn, "* 1")
	}()

	counted := &closeCountingConn{Conn: clientConn}
	wrapped := &idleDeadlineConn{Conn: counted}
	client := imapclient.New(wrapped, nil)
	return client, wrapped, counted
}

func startHealthyLoginPipeClient(t *testing.T) *imapclient.Client {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { _ = serverConn.Close() })
	_ = serverConn.SetDeadline(time.Now().Add(4 * time.Second))

	go func() {
		defer serverConn.Close()
		if _, err := fmt.Fprint(serverConn, "* OK [CAPABILITY IMAP4rev1 IDLE] ready\r\n"); err != nil {
			return
		}
		r := bufio.NewReader(serverConn)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			tag, body, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok {
				return
			}
			if strings.HasPrefix(body, "LOGIN ") {
				_, _ = fmt.Fprintf(serverConn, "%s OK [CAPABILITY IMAP4rev1 IDLE] logged in\r\n", tag)
				continue
			}
			_, _ = fmt.Fprintf(serverConn, "%s OK\r\n", tag)
		}
	}()

	return imapclient.New(&idleDeadlineConn{Conn: clientConn}, nil)
}

func seedStaleIdleSession(t *testing.T, f *Fetcher, accountID int64, address, host, username, password string) (*activeConnection, *imapclient.Client, *closeCountingConn) {
	t.Helper()
	staleClient, wrapped, counted := startStaleIdlePipeClient(t)
	session, err := f.connections.acquire(accountID, false)
	if err != nil {
		t.Fatalf("acquire pooled session: %v", err)
	}
	session.mu.Lock()
	session.client = staleClient
	session.conn = wrapped
	session.watching = true
	session.identity = sha256.Sum256([]byte(fmt.Sprintf("%q", []string{address, host, username, password, ""})))
	session.mu.Unlock()
	if err := session.startIdle(staleClient, 2*time.Second); err != nil {
		t.Fatalf("startIdle on stale client: %v", err)
	}
	return session, staleClient, counted
}

func TestAcquireArchiveLeaseStaleIdleReconnectsOnceCleanly(t *testing.T) {
	account := domain.Account{
		ID:           901,
		Enabled:      true,
		MailboxType:  domain.MailboxTypeCustom,
		IMAPHost:     "imap.example.test",
		IMAPPort:     993,
		IMAPUsername: "stale@example.test",
	}
	host, address, username, err := accountEndpoint(account)
	if err != nil {
		t.Fatalf("accountEndpoint: %v", err)
	}

	t.Run("unexpected_eof_discards_stale_and_reconnects_once", func(t *testing.T) {
		f := NewFetcher()
		defer f.Close()

		session, staleClient, counted := seedStaleIdleSession(t, f, account.ID, address, host, username, "secret")

		var dialCalls atomic.Int32
		var sawTLSCache atomic.Bool
		var freshClient *imapclient.Client
		prevDialer := archiveIMAPDialer
		archiveIMAPDialer = func(_ context.Context, _, _ string, s fetchSettings) (*imapclient.Client, error) {
			dialCalls.Add(1)
			if s.tlsSessionCache != nil {
				sawTLSCache.Store(true)
			}
			freshClient = startHealthyLoginPipeClient(t)
			return freshClient, nil
		}
		t.Cleanup(func() { archiveIMAPDialer = prevDialer })

		settings := f.settings()
		settings.timeout = 2 * time.Second
		pacer := NewEgressPacer(EgressPacerConfig{
			DirectMinInterval: time.Millisecond,
			DirectMaxJitter:   time.Millisecond,
			DirectBurst:       4,
			MaxWait:           time.Second,
		})
		settings.egressPacer = pacer

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		lease, err := acquireArchiveLease(ctx, account.ID, address, host, username, "secret", settings)
		if err != nil {
			t.Fatalf("acquireArchiveLease should transparently reconnect once on stale IDLE, got %v", err)
		}
		if lease.reused {
			lease.release(false)
			t.Fatal("expected freshly dialed connection, got reused=true")
		}
		if lease.client != freshClient || lease.client == staleClient {
			lease.release(false)
			t.Fatal("expected lease to return fresh client rather than stale client")
		}
		if got := dialCalls.Load(); got != 1 {
			lease.release(false)
			t.Fatalf("dialCalls = %d, want 1", got)
		}
		if !sawTLSCache.Load() {
			lease.release(false)
			t.Fatal("expected reconnect attempt to populate tlsSessionCache")
		}
		if got := pacer.BucketCount(); got != 1 {
			lease.release(false)
			t.Fatalf("egressPacer BucketCount = %d, want 1 (reconnect must pass through egressPacer)", got)
		}

		// Verify stale client was closed cleanly: go-imap's read loop closes the
		// underlying conn once in closeWithError on EOF, and release(false) calls
		// client.Close() exactly once (no double client.Close, no ghost close).
		select {
		case <-staleClient.Closed():
		case <-time.After(time.Second):
			lease.release(false)
			t.Fatal("stale client was not closed")
		}
		if got := counted.closes.Load(); got != 2 {
			lease.release(false)
			t.Fatalf("stale conn Close() count = %d, want 2 (1 readLoop EOF + 1 release(false), no double/ghost close)", got)
		}

		// Clear watching so release(true) stores the healthy client without needing IDLE negotiation.
		session.mu.Lock()
		session.watching = false
		session.mu.Unlock()
		lease.release(true)

		// Verify no slot or pin leak after release.
		select {
		case session.slot <- struct{}{}:
			<-session.slot
		default:
			t.Fatal("session.slot leaked after stale IDLE reconnect and release")
		}
		if pinned := session.pinned.Load(); pinned != 0 {
			t.Fatalf("session.pinned = %d after release, want 0", pinned)
		}
		session.mu.Lock()
		stored := session.client
		session.mu.Unlock()
		if stored != freshClient {
			t.Fatal("expected fresh client to be published on session")
		}
	})

	t.Run("second_failure_does_not_retry_infinitely", func(t *testing.T) {
		f := NewFetcher()
		defer f.Close()

		session, staleClient, counted := seedStaleIdleSession(t, f, 902, address, host, username, "secret")
		dialBoom := errors.New("upstream dial refused")
		var dialCalls atomic.Int32
		prevDialer := archiveIMAPDialer
		archiveIMAPDialer = func(_ context.Context, _, _ string, _ fetchSettings) (*imapclient.Client, error) {
			dialCalls.Add(1)
			return nil, dialBoom
		}
		t.Cleanup(func() { archiveIMAPDialer = prevDialer })

		settings := f.settings()
		settings.timeout = 2 * time.Second
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err := acquireArchiveLease(ctx, 902, address, host, username, "secret", settings)
		if !errors.Is(err, dialBoom) {
			t.Fatalf("expected dial error %v on retry failure, got %v", dialBoom, err)
		}
		if got := dialCalls.Load(); got != 1 {
			t.Fatalf("dialCalls = %d, want 1 (must not retry infinitely)", got)
		}
		select {
		case <-staleClient.Closed():
		case <-time.After(time.Second):
			t.Fatal("stale client was not closed on failed reconnect")
		}
		if got := counted.closes.Load(); got != 2 {
			t.Fatalf("stale conn Close() count = %d, want 2 (1 readLoop EOF + 1 release(false))", got)
		}
		select {
		case session.slot <- struct{}{}:
			<-session.slot
		default:
			t.Fatal("session.slot leaked after failed reconnect")
		}
		if pinned := session.pinned.Load(); pinned != 0 {
			t.Fatalf("session.pinned = %d after failed reconnect, want 0", pinned)
		}
		session.mu.Lock()
		stored := session.client
		session.mu.Unlock()
		if stored != nil {
			t.Fatal("expected session.client to remain nil after failed reconnect")
		}
	})

	t.Run("stale_idle_error_wraps_sentinel_and_eof", func(t *testing.T) {
		f := NewFetcher()
		defer f.Close()

		session, _, counted := seedStaleIdleSession(t, f, 903, address, host, username, "secret")
		settings := f.settings()
		settings.timeout = 2 * time.Second
		settings.connection = session

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _, _, err := leaseArchiveConnectionWithDial(ctx, 903, address, host, username, "secret", settings, func(context.Context, string, string, fetchSettings) (*imapclient.Client, error) {
			t.Fatal("leaseArchiveConnectionWithDial must not dial inline when stale IDLE fails")
			return nil, nil
		})
		if !errors.Is(err, errStaleIdleSession) {
			t.Fatalf("expected errStaleIdleSession, got %v", err)
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			t.Fatalf("expected wrapped EOF/ErrUnexpectedEOF, got %v", err)
		}
		if got := counted.closes.Load(); got != 2 {
			t.Fatalf("stale conn Close() count = %d, want 2 (1 readLoop EOF + 1 release(false))", got)
		}
		// Cancelling ctx afterwards must not trigger a ghost client.Close() from watchArchiveClient.
		cancel()
		time.Sleep(20 * time.Millisecond)
		if got := counted.closes.Load(); got != 2 {
			t.Fatalf("stale conn Close() count after ctx cancel = %d, want 2 (watchArchiveClient must be stopped)", got)
		}
		select {
		case session.slot <- struct{}{}:
			<-session.slot
		default:
			t.Fatal("session.slot leaked after errStaleIdleSession")
		}
	})

	t.Run("owner_cancel_does_not_return_stale_sentinel", func(t *testing.T) {
		f := NewFetcher()
		defer f.Close()

		session, _, _ := seedStaleIdleSession(t, f, 904, address, host, username, "secret")
		var dialCalls atomic.Int32
		prevDialer := archiveIMAPDialer
		archiveIMAPDialer = func(_ context.Context, _, _ string, _ fetchSettings) (*imapclient.Client, error) {
			dialCalls.Add(1)
			return startHealthyLoginPipeClient(t), nil
		}
		t.Cleanup(func() { archiveIMAPDialer = prevDialer })

		session.cancel()
		settings := f.settings()
		settings.timeout = 2 * time.Second
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err := acquireArchiveLease(ctx, 904, address, host, username, "secret", settings)
		if err == nil {
			t.Fatal("expected error when session owner ctx is cancelled")
		}
		if errors.Is(err, errStaleIdleSession) {
			t.Fatalf("cancelled owner must not return errStaleIdleSession: %v", err)
		}
		if got := dialCalls.Load(); got != 0 {
			t.Fatalf("dialCalls = %d, want 0 when session owner is cancelled", got)
		}
	})
}
